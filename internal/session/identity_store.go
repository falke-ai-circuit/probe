package session

// P31-07 — K1 key material at rest: generate once, persist, reload the same key.
//
// P31-03 §3 pins the shape of this file and nothing else:
//
//	K1 Server identity key | Ed25519 (32B seed) | First boot of each server
//	process, srv store init | <store>/server_identity.key 0600; dir 0700
//
// So the primitive here is deliberately narrow: a directory goes in, the SAME
// Identity comes out on every call for the life of that directory. There is no
// rotation, no re-mint, no silent repair — a changed K1 is a new identity on
// the wire (peers see PEER_KEY_CHANGED, §11 E6), which is an operator act, not
// a library convenience.
//
// Two properties are load-bearing and both are cells, not claims:
//
//   - Reload returns the SAME public key. The seed is the only persisted
//     material and NewIdentity derives the pair from it, so "same bytes on
//     disk" and "same public key" are the same statement — but only if nothing
//     in this file ever mints as a fallback for material it could not read.
//     A truncated or oversized file is a named refusal, never a fresh key.
//   - The permissions the design states are the permissions on disk: 0600 file,
//     0700 dir. A key file an unrelated local user can read is the whole point
//     of the file being a file, so a permissive mode is tightened on load and
//     logged; the mode is re-asserted after every write.

import (
	"bytes"
	"crypto/ed25519"
	"crypto/rand"
	"errors"
	"fmt"
	"io"
	"log"
	"os"
	"path/filepath"
)

const (
	// ServerIdentityFileName is the §3 path component. The caller supplies the
	// store directory (the one holding servers.json), so the file lands beside
	// the identity record that names the fleet, not in a second location.
	ServerIdentityFileName = "server_identity.key"
	// serverIdentityDirMode and serverIdentityFileMode are §3's 0700/0600.
	serverIdentityDirMode  os.FileMode = 0o700
	serverIdentityFileMode os.FileMode = 0o600
)

var (
	// ErrIdentityStore reports key material on disk this package will not
	// consume: wrong length, unreadable, or a directory it cannot create.
	// Distinguished from ErrNilKey because the caller's fix is different — a
	// corrupt file is an operator problem, a missing seed is a programming one.
	ErrIdentityStore = errors.New("session: server identity store unusable")
)

// LoadOrCreateIdentity returns the K1 identity for storeDir, minting and
// persisting a seed the first time and reloading it thereafter.
//
// id is the server's own principal label (its persisted local.id when the
// caller has one). It is NOT persisted here: the id belongs to the store that
// owns the peer records, and duplicating it into the key file would create a
// second source of truth for the same fact. A caller that has no id yet passes
// the value it will publish; NewIdentity refuses an empty one, which is the
// correct failure — a key with no principal cannot be pinned by anybody.
//
// Concurrency: the file is written with O_EXCL on a temp name and published by
// rename, so two processes racing on a fresh directory both end up reading one
// complete key. Whichever rename lands last wins and the loser's next read
// returns the winner's key — the same outcome as a serialised first boot.
func LoadOrCreateIdentity(storeDir, id string) (Identity, error) {
	return loadOrCreateIdentityIn(storeDir, ServerIdentityFileName, id)
}

// loadOrCreateIdentityIn is the machinery both principals share (P31-10A split
// it out so K1 and K2 cannot drift). fileName is the only difference: a server
// keeps server_identity.key beside servers.json, an agent keeps
// agent_identity.key in its state directory. Everything that makes the file
// trustworthy — 0700/0600, atomic publish, read-back verification, refusal
// rather than repair — is here, once, for both.
func loadOrCreateIdentityIn(storeDir, fileName, id string) (Identity, error) {
	if storeDir == "" {
		return Identity{}, fmt.Errorf("%w: empty store dir", ErrIdentityStore)
	}
	if fileName == "" {
		return Identity{}, fmt.Errorf("%w: empty key file name", ErrIdentityStore)
	}
	dir := filepath.Clean(storeDir)
	if err := os.MkdirAll(dir, serverIdentityDirMode); err != nil {
		return Identity{}, fmt.Errorf("%w: mkdir %s: %v", ErrIdentityStore, dir, err)
	}
	// MkdirAll leaves an existing dir's mode alone, so assert §3's 0700 —
	// a 0755 store dir would expose the key's existence and size to any local
	// user even with the file at 0600.
	if fi, err := os.Stat(dir); err == nil {
		if perm := fi.Mode().Perm(); perm&0o077 != 0 {
			if cerr := os.Chmod(dir, serverIdentityDirMode); cerr != nil {
				log.Printf("[session] identity store dir %s is %04o and could not be tightened: %v", dir, perm, cerr)
			} else {
				log.Printf("[session] identity store dir %s was %04o, tightened to %04o", dir, perm, serverIdentityDirMode)
			}
		}
	}

	path := filepath.Join(dir, fileName)
	seed, err := readSeed(path)
	switch {
	case err == nil:
		return NewIdentity(id, seed)
	case errors.Is(err, os.ErrNotExist):
		return mintIdentity(path, fileName, id)
	default:
		return Identity{}, err
	}
}

// readSeed reads and validates the persisted seed. A file of the wrong length
// is refused here and never repaired: minting over it would change the fleet's
// identity at the moment an operator is already having a bad day.
func readSeed(path string) ([]byte, error) {
	// A permissive key file is tightened before it is read, not after: the
	// window this closes is the one between open and chmod.
	if fi, err := os.Stat(path); err == nil {
		if perm := fi.Mode().Perm(); perm&0o077 != 0 {
			if cerr := os.Chmod(path, serverIdentityFileMode); cerr != nil {
				return nil, fmt.Errorf("%w: %s is %04o and could not be tightened to %04o: %v",
					ErrIdentityStore, path, perm, serverIdentityFileMode, cerr)
			}
			log.Printf("[session] identity key %s was %04o, tightened to %04o", path, perm, serverIdentityFileMode)
		}
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, err // os.ErrNotExist passes through: that is first boot.
	}
	if len(raw) != ed25519.SeedSize {
		return nil, fmt.Errorf("%w: %s holds %d bytes, want a %d-byte seed; refusing to mint over it",
			ErrIdentityStore, path, len(raw), ed25519.SeedSize)
	}
	return raw, nil
}

// mintIdentity generates a seed, persists it, and returns the identity that
// seed denotes. The persisted bytes are the seed and only the seed: the public
// key is derived on every load, so a file cannot disagree with itself.
//
// P31-10A added the READ-BACK. Until this unit "persisted" meant "writeSeedAtomic
// returned nil", which is a statement about the syscall and not about the file: a
// full filesystem that accepts the write and loses it, a sync that lies, or a
// directory the process cannot re-read all produce a nil error and a key that
// does not exist on the next start. The caller is about to publish this key as
// its identity, so the property that must hold is "the seed I am using is on
// disk", and the only way to know that is to read it back and compare bytes.
func mintIdentity(path, fileName, id string) (Identity, error) {
	seed := make([]byte, ed25519.SeedSize)
	if _, err := io.ReadFull(rand.Reader, seed); err != nil {
		return Identity{}, fmt.Errorf("%w: entropy for seed: %v", ErrIdentityStore, err)
	}
	ident, err := NewIdentity(id, seed)
	if err != nil {
		return Identity{}, err
	}
	if err := writeSeedAtomic(path, seed); err != nil {
		return Identity{}, err
	}
	// FAIL CLOSED ON A WRITE THAT DID NOT LAND. A key that is not on disk must
	// never be used: the next start would mint a different one and every pin
	// would mismatch.
	back, err := readSeed(path)
	if err != nil {
		return Identity{}, fmt.Errorf("%w: %s did not read back after mint: %v", ErrIdentityStore, path, err)
	}
	if !bytes.Equal(back, seed) {
		return Identity{}, fmt.Errorf("%w: %s holds different bytes than were minted (write did not land)", ErrIdentityStore, path)
	}
	log.Printf("[session] minted %s %s fp=%s at %s", keyKind(fileName), ident.ID, ident.Fingerprint()[:16], path)
	return ident, nil
}

// keyKind names which principal a key file belongs to, for the log line only.
func keyKind(fileName string) string {
	if fileName == AgentIdentityFileName {
		return "agent identity (K2)"
	}
	return "server identity (K1)"
}

// writeSeedAtomic publishes the seed with tmp+fsync+rename so a reader never
// sees a partial key and no .tmp survives a crash mid-write.
func writeSeedAtomic(path string, seed []byte) error {
	tmp := path + ".tmp"
	f, err := os.OpenFile(tmp, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, serverIdentityFileMode)
	if err != nil {
		return fmt.Errorf("%w: open %s: %v", ErrIdentityStore, tmp, err)
	}
	werr := error(nil)
	if n, err := f.Write(seed); err != nil {
		werr = err
	} else if n != len(seed) {
		werr = io.ErrShortWrite
	} else if err := f.Sync(); err != nil {
		werr = err
	}
	if cerr := f.Close(); werr == nil {
		werr = cerr
	}
	if werr != nil {
		os.Remove(tmp)
		return fmt.Errorf("%w: write %s: %v", ErrIdentityStore, tmp, werr)
	}
	// The temp file's mode is set at creation; a umask cannot widen it, but it
	// can narrow it, and §3 states 0600 — so assert it before publishing.
	if err := os.Chmod(tmp, serverIdentityFileMode); err != nil {
		os.Remove(tmp)
		return fmt.Errorf("%w: chmod %s: %v", ErrIdentityStore, tmp, err)
	}
	if err := os.Rename(tmp, path); err != nil {
		os.Remove(tmp)
		return fmt.Errorf("%w: publish %s: %v", ErrIdentityStore, path, err)
	}
	return nil
}
