package session

// P31-06 — identity signing and pinning over the transcript.
//
// §4.1 steps 3 and 4 of P31-03 are asymmetric signature exchanges:
//
//	step 3  agent  signs T with K2.priv  -> server verifies with the RECORD pub
//	step 4  server signs T with K1.priv  -> agent verifies with the PINNED pub
//
// Two rules from the doc are enforced here rather than left to the caller:
//
//  1. The unit of signature is the transcript, never a standalone blob. Sign and
//     Verify both take a Transcript value; there is no API that signs arbitrary
//     bytes. That makes "verify against a transcript that changed" the only
//     failure mode the caller can express, and it fails.
//  2. A peer's key is checked against the pin BEFORE its signature is used, and a
//     mismatch is a named, closed refusal. §11 E6: a changed K1 is
//     PEER_ADMITTED_DENIED on the wire and identity_fp_changed locally — never a
//     silent accept, never a "trust the new key and keep going".

import (
	"crypto/ed25519"
	"crypto/sha256"
	"crypto/subtle"
	"errors"
	"fmt"
)

var (
	// ErrTranscriptSignature reports a signature that does not verify over the
	// supplied transcript. It is the single error for "wrong key or wrong
	// transcript": distinguishing the two on the wire is an oracle (§8.3/D13).
	ErrTranscriptSignature = errors.New("session: signature does not verify over transcript")
	// ErrNoPin reports a peer key presented for a peer that holds no pin. Fail
	// closed instead of trusting on first use — pinning happens at peer-create
	// (D14), so "no pin here" is a configuration fault, not a first contact.
	ErrNoPin = errors.New("session: peer has no pinned key")
	// ErrPinnedKeyMismatch reports a peer key that differs from its pin. This is
	// §11 E6; the caller must refuse admission and log both fingerprints.
	ErrPinnedKeyMismatch = errors.New("session: peer key does not match its pin")
	// ErrNilKey reports missing key material where a key is required.
	ErrNilKey = errors.New("session: key material missing")
)

// Identity is a signing key pair with a stable label. §4.1: the agent holds
// K2 (minted per agent), the server holds K1 (per server).
type Identity struct {
	// ID is the principal this key belongs to: K2.id for an agent, the
	// server's unique id for a server.
	ID string
	// Pub is the Ed25519 public key, 32 bytes. This is what peers pin.
	Pub ed25519.PublicKey
	// Priv is the Ed25519 private key, 64 bytes. Never transmitted.
	Priv ed25519.PrivateKey
}

// NewIdentity derives an Identity from a 32-byte Ed25519 seed, so a caller with
// persisted seed material (K2.priv on disk) reconstructs the same identity
// across restarts instead of minting a new one.
func NewIdentity(id string, seed []byte) (Identity, error) {
	if id == "" {
		return Identity{}, fmt.Errorf("%w: identity has no id", ErrNilKey)
	}
	if len(seed) != ed25519.SeedSize {
		return Identity{}, fmt.Errorf("%w: seed is %d bytes, want %d",
			ErrNilKey, len(seed), ed25519.SeedSize)
	}
	priv := ed25519.NewKeyFromSeed(seed)
	pub, ok := priv.Public().(ed25519.PublicKey)
	if !ok {
		return Identity{}, errors.New("session: ed25519 public key has unexpected type")
	}
	return Identity{ID: id, Pub: pub, Priv: priv}, nil
}

// Fingerprint is the human-comparable value an operator pastes into a peer
// record (D14). SHA-256 over the public key; no secret material.
func (i Identity) Fingerprint() string {
	sum := sha256.Sum256(i.Pub)
	return fmt.Sprintf("%x", sum[:])
}

// Sign returns the Ed25519 signature over the transcript digest T.
//
// The signature covers T and nothing else, which is what makes it a binding to
// this handshake: T is itself a hash over the ids, both ephemerals and both
// nonces (§4.2), so a signature that verifies proves the signer saw exactly
// those seven values.
func (i Identity) Sign(t Transcript) ([]byte, error) {
	if len(i.Priv) != ed25519.PrivateKeySize {
		return nil, fmt.Errorf("%w: private key is %d bytes", ErrNilKey, len(i.Priv))
	}
	if !t.Built() {
		return nil, ErrTranscriptUnbuilt
	}
	return ed25519.Sign(i.Priv, t.Sum()), nil
}

// Verify checks sig over t with pub. It is the whole verification step for §4.1
// steps 3/4, minus the pin lookup which PinSet.VerifyPerPeer does first.
func Verify(pub ed25519.PublicKey, t Transcript, sig []byte) error {
	if len(pub) != ed25519.PublicKeySize {
		return fmt.Errorf("%w: public key is %d bytes", ErrNilKey, len(pub))
	}
	if !t.Built() {
		return ErrTranscriptUnbuilt
	}
	if !ed25519.Verify(pub, t.Sum(), sig) {
		return ErrTranscriptSignature
	}
	return nil
}

// PinSet is the peer-key pin table: peer id -> expected public key. It is the
// D14 "pinned-at-create" store in memory form. A peer absent from the set is
// refused (ErrNoPin), never trusted.
type PinSet struct {
	pins map[string]ed25519.PublicKey
}

// NewPinSet returns an empty pin set.
func NewPinSet() *PinSet { return &PinSet{pins: map[string]ed25519.PublicKey{}} }

// Pin records the expected key for a peer id. Re-pinning is allowed here
// because this type is the operator's store; the refusal for a key that does
// not match lives in VerifyPerPeer, where it cannot be bypassed by a caller
// that re-pins mid-handshake.
func (p *PinSet) Pin(peerID string, pub ed25519.PublicKey) error {
	if peerID == "" {
		return fmt.Errorf("%w: pin for empty peer id", ErrNilKey)
	}
	if len(pub) != ed25519.PublicKeySize {
		return fmt.Errorf("%w: public key is %d bytes", ErrNilKey, len(pub))
	}
	cp := make(ed25519.PublicKey, len(pub))
	copy(cp, pub)
	p.pins[peerID] = cp
	return nil
}

// Lookup returns the pinned key for peerID.
func (p *PinSet) Lookup(peerID string) (ed25519.PublicKey, error) {
	pub, ok := p.pins[peerID]
	if !ok {
		return nil, fmt.Errorf("%w: %s", ErrNoPin, peerID)
	}
	cp := make(ed25519.PublicKey, len(pub))
	copy(cp, pub)
	return cp, nil
}

// VerifyPerPeer is the fail-closed admission check: the presented key must equal
// the pin byte for byte, and the signature over T must verify with the PINNED
// key — not with the presented one. Verifying with the presented key would make
// the pin decorative: any peer could present a fresh key, sign with it, and pass.
func (p *PinSet) VerifyPerPeer(peerID string, presented ed25519.PublicKey, t Transcript, sig []byte) error {
	pinned, err := p.Lookup(peerID)
	if err != nil {
		return err
	}
	if len(presented) != ed25519.PublicKeySize {
		return fmt.Errorf("%w: presented key is %d bytes", ErrNilKey, len(presented))
	}
	if subtle.ConstantTimeCompare(pinned, presented) != 1 {
		return fmt.Errorf("%w: peer %s presented fp %s, pinned fp %s",
			ErrPinnedKeyMismatch, peerID, fingerprintOf(presented), fingerprintOf(pinned))
	}
	return Verify(pinned, t, sig)
}

// fingerprintOf is Identity.Fingerprint for a bare public key.
func fingerprintOf(pub ed25519.PublicKey) string {
	sum := sha256.Sum256(pub)
	return fmt.Sprintf("%x", sum[:])
}
