package session

// P31-07 — K1 key material at rest, proved by reload rather than by generation.
//
// The three cells here are the acceptance conditions of the unit, one each:
//
//	TestP3107IdentityKeyPersistsAcrossReload   same public key after a reload
//	                                          (persistence, not generation)
//	TestP3107IdentityKeyOnDiskShape            the path, mode and byte count §3
//	                                          states, read off the filesystem
//	TestP3107CorruptKeyIsRefusedNotReplaced    a damaged key file is a named
//	                                          refusal, never a silent re-mint
//
// The third is the one that matters for the fleet. Minting over an unreadable
// key would change the server's identity at exactly the moment an operator is
// already dealing with a broken volume — every peer would see PEER_KEY_CHANGED
// (§11 E6) with no local evidence of why.

import (
	"crypto/ed25519"
	"errors"
	"os"
	"path/filepath"
	"testing"
)

// TestP3107IdentityKeyPersistsAcrossReload is the persistence cell: mint once,
// then reload from disk as a restart would, and require the SAME public key.
func TestP3107IdentityKeyPersistsAcrossReload(t *testing.T) {
	dir := t.TempDir()

	first, err := LoadOrCreateIdentity(dir, "srv-p3107")
	if err != nil {
		t.Fatalf("first load (mint): %v", err)
	}
	if len(first.Pub) != ed25519.PublicKeySize {
		t.Fatalf("minted public key is %d bytes, want %d", len(first.Pub), ed25519.PublicKeySize)
	}

	// A restart is a second call against the same directory with no shared
	// in-memory state: everything it can know comes from the file.
	second, err := LoadOrCreateIdentity(dir, "srv-p3107")
	if err != nil {
		t.Fatalf("second load (reload): %v", err)
	}

	if first.Fingerprint() != second.Fingerprint() {
		t.Fatalf("fingerprint changed across reload: %s != %s — the key was re-minted, not reloaded",
			first.Fingerprint(), second.Fingerprint())
	}
	if string(first.Pub) != string(second.Pub) {
		t.Fatalf("public key bytes changed across reload")
	}
	if string(first.Priv) != string(second.Priv) {
		t.Fatalf("private key bytes changed across reload")
	}
	// A third load pins that "same" is not "same object": the value is derived
	// from disk every time.
	third, err := LoadOrCreateIdentity(dir, "srv-p3107")
	if err != nil {
		t.Fatalf("third load: %v", err)
	}
	if third.Fingerprint() != first.Fingerprint() {
		t.Fatalf("third load disagrees with the first: %s != %s", third.Fingerprint(), first.Fingerprint())
	}
	t.Logf("K1 fp=%s stable across three loads of %s", first.Fingerprint()[:16], dir)
}

// TestP3107IdentityKeyOnDiskShape reads §3's stated shape off the filesystem:
// <store>/server_identity.key, 0600, a 32-byte seed, in a 0700 directory.
func TestP3107IdentityKeyOnDiskShape(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "store")
	ident, err := LoadOrCreateIdentity(dir, "srv-p3107")
	if err != nil {
		t.Fatalf("load: %v", err)
	}

	path := filepath.Join(dir, ServerIdentityFileName)
	fi, err := os.Stat(path)
	if err != nil {
		t.Fatalf("stat %s: %v", path, err)
	}
	if got := fi.Mode().Perm(); got != serverIdentityFileMode {
		t.Fatalf("key file mode = %04o, want %04o", got, serverIdentityFileMode)
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read %s: %v", path, err)
	}
	if len(raw) != ed25519.SeedSize {
		t.Fatalf("persisted material is %d bytes, want a %d-byte seed", len(raw), ed25519.SeedSize)
	}
	if string(raw) == string(ident.Priv) {
		t.Fatalf("the file holds the 64-byte private key material, not the seed")
	}
	if string(ed25519.NewKeyFromSeed(raw)) != string(ident.Priv) {
		t.Fatalf("the persisted seed does not derive the identity's private key")
	}

	di, err := os.Stat(dir)
	if err != nil {
		t.Fatalf("stat %s: %v", dir, err)
	}
	if got := di.Mode().Perm(); got != serverIdentityDirMode {
		t.Fatalf("key dir mode = %04o, want %04o", got, serverIdentityDirMode)
	}

	// Prove the negative: no temp file survives the atomic write.
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatalf("readdir: %v", err)
	}
	for _, e := range entries {
		if filepath.Ext(e.Name()) == ".tmp" {
			t.Fatalf("atomic write left %s behind", e.Name())
		}
	}
}

// TestP3107CorruptKeyIsRefusedNotReplaced is the fail-closed cell: a key file
// that cannot be a seed is refused by name, and the bytes on disk are left
// exactly as they were found (no re-mint, no repair, no silent rotation).
func TestP3107CorruptKeyIsRefusedNotReplaced(t *testing.T) {
	for _, tc := range []struct {
		name string
		body []byte
	}{
		{"truncated", make([]byte, 7)},
		{"oversized", make([]byte, 128)},
		{"empty", nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			path := filepath.Join(dir, ServerIdentityFileName)
			if err := os.WriteFile(path, tc.body, 0o600); err != nil {
				t.Fatalf("seed corrupt file: %v", err)
			}
			if _, err := LoadOrCreateIdentity(dir, "srv-p3107"); err == nil {
				t.Fatalf("a %s key file was accepted; expected a refusal", tc.name)
			} else if !errors.Is(err, ErrIdentityStore) {
				t.Fatalf("refusal is %v, want ErrIdentityStore", err)
			}
			after, err := os.ReadFile(path)
			if err != nil {
				t.Fatalf("reread: %v", err)
			}
			if string(after) != string(tc.body) {
				t.Fatalf("the refused file was rewritten: %d bytes -> %d bytes", len(tc.body), len(after))
			}
		})
	}
}

// TestP3107IdentityRequiresPrincipal pins that the key cannot exist without a
// label: an empty id is refused rather than persisted under "".
func TestP3107IdentityRequiresPrincipal(t *testing.T) {
	dir := t.TempDir()
	if _, err := LoadOrCreateIdentity(dir, ""); err == nil {
		t.Fatalf("an identity with no principal was accepted")
	}
	if _, err := os.Stat(filepath.Join(dir, ServerIdentityFileName)); !os.IsNotExist(err) {
		t.Fatalf("a key file exists after a refused mint: %v", err)
	}
}
