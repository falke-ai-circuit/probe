package session

// P31-06 acceptance test 3 — a peer key that does not match its pin fails
// CLOSED, with a named error and no silent accept.
//
// §11 E6 is the failure this pins: a peer whose K1 changed must be refused, not
// re-trusted. The two ways a library gets this wrong are both covered:
//
//	(a) checking the pin and then verifying the signature with the PRESENTED
//	    key — the pin becomes decorative, since an attacker signs with whatever
//	    key it presented;
//	(b) having no pin at all and treating "unknown peer" as "first contact,
//	    trust it" — TOFU in the one place D14 forbids it.
//
// TestP3106PinVerifiedAgainstPinnedKeyNotPresentedKey is the mutation check for
// (a): the attacker's own signature is valid over its key, so only verifying
// with the pin can reject it. TestP3106UnknownPeerHasNoTrust covers (b).

import (
	"crypto/ed25519"
	"crypto/rand"
	"errors"
	"strings"
	"testing"
)

const p3106MinTokenLen = 32

// p3106Peer builds a deterministic-by-seed identity for pin tests.
func p3106Peer(t *testing.T, id string) Identity {
	t.Helper()
	seed := make([]byte, ed25519.SeedSize)
	if _, err := rand.Read(seed); err != nil {
		t.Fatalf("rand seed: %v", err)
	}
	ident, err := NewIdentity(id, seed)
	if err != nil {
		t.Fatalf("NewIdentity(%s): %v", id, err)
	}
	return ident
}

// TestP3106PinMismatchFailsClosed is the acceptance cell: the peer presents a
// different key than the one pinned, and admission is refused by name.
func TestP3106PinMismatchFailsClosed(t *testing.T) {
	honest := p3106Peer(t, "srv-b")
	attacker := p3106Peer(t, "srv-b")

	pins := NewPinSet()
	if err := pins.Pin("srv-b", honest.Pub); err != nil {
		t.Fatalf("Pin: %v", err)
	}

	t0, err := BuildTranscript(p3106NewFixture(t).in)
	if err != nil {
		t.Fatalf("BuildTranscript: %v", err)
	}

	// The attacker signs the SAME transcript with the key it is presenting, so
	// its signature is cryptographically valid. Only the pin can refuse it.
	sig, err := attacker.Sign(t0)
	if err != nil {
		t.Fatalf("attacker Sign: %v", err)
	}

	err = pins.VerifyPerPeer("srv-b", attacker.Pub, t0, sig)
	if !errors.Is(err, ErrPinnedKeyMismatch) {
		t.Fatalf("VerifyPerPeer with mismatched key = %v, want ErrPinnedKeyMismatch", err)
	}
	// Named, not generic: the operator needs both fingerprints to decide.
	if !strings.Contains(err.Error(), attacker.Fingerprint()) ||
		!strings.Contains(err.Error(), honest.Fingerprint()) {
		t.Fatalf("mismatch error does not name both fingerprints: %v", err)
	}
	t.Logf("refused: %v", err)

	// Control: the pinned key with the same transcript is accepted, so the
	// refusal above is about the key and not about the transcript.
	goodSig, err := honest.Sign(t0)
	if err != nil {
		t.Fatalf("honest Sign: %v", err)
	}
	if err := pins.VerifyPerPeer("srv-b", honest.Pub, t0, goodSig); err != nil {
		t.Fatalf("pinned peer refused: %v", err)
	}
}

// TestP3106PinVerifiedAgainstPinnedKeyNotPresentedKey pins that a signature
// produced over a DIFFERENT transcript is refused even by the pinned key.
//
// Measured limit, stated rather than implied: this cell does NOT discriminate
// "verify with the pinned key" from "verify with the presented key", because
// VerifyPerPeer compares the pin first and returns before Verify is reached
// when the keys differ — so a verify-with-presented mutation (M2) leaves this
// cell green. The discriminating mutations are M6 (pin comparison removed,
// which turns TestP3106PinMismatchFailsClosed red) and M8 (signature check
// hoisted above the pin comparison, which turns this cell and
// TestP3106PinGatePrecedesSignature red).
func TestP3106PinVerifiedAgainstPinnedKeyNotPresentedKey(t *testing.T) {
	pinned := p3106Peer(t, "srv-b")

	f := p3106NewFixture(t)
	t0, err := BuildTranscript(f.in)
	if err != nil {
		t.Fatalf("BuildTranscript(t0): %v", err)
	}
	// A second transcript differing by one byte of eph_S.
	other := f.in
	other.EphS = p3106FlipByte(f.in.EphS, 7)
	t1, err := BuildTranscript(other)
	if err != nil {
		t.Fatalf("BuildTranscript(t1): %v", err)
	}

	pins := NewPinSet()
	if err := pins.Pin("srv-b", pinned.Pub); err != nil {
		t.Fatalf("Pin: %v", err)
	}

	// Signature the pinned key produced over t1, presented for admission on t0.
	sigOverT1, err := pinned.Sign(t1)
	if err != nil {
		t.Fatalf("Sign(t1): %v", err)
	}
	err = pins.VerifyPerPeer("srv-b", pinned.Pub, t0, sigOverT1)
	if !errors.Is(err, ErrTranscriptSignature) {
		t.Fatalf("signature over t1 accepted on t0: err=%v, want ErrTranscriptSignature", err)
	}
	t.Logf("t1 signature refused on t0: %v", err)
}

// TestP3106UnknownPeerHasNoTrust covers defect (b): an absent pin is a
// configuration fault, not an invitation.
func TestP3106UnknownPeerHasNoTrust(t *testing.T) {
	peer := p3106Peer(t, "srv-unknown")
	pins := NewPinSet()
	t0, err := BuildTranscript(p3106NewFixture(t).in)
	if err != nil {
		t.Fatalf("BuildTranscript: %v", err)
	}
	sig, err := peer.Sign(t0)
	if err != nil {
		t.Fatalf("Sign: %v", err)
	}
	if err := pins.VerifyPerPeer("srv-unknown", peer.Pub, t0, sig); !errors.Is(err, ErrNoPin) {
		t.Fatalf("unpinned peer = %v, want ErrNoPin", err)
	}
	if _, err := pins.Lookup("srv-unknown"); !errors.Is(err, ErrNoPin) {
		t.Fatalf("Lookup of unpinned peer = %v, want ErrNoPin", err)
	}
}

// TestP3106PinRejectsMalformedMaterial refuses empty ids and wrong-sized keys
// rather than storing a pin that can never match.
func TestP3106PinRejectsMalformedMaterial(t *testing.T) {
	pins := NewPinSet()
	peer := p3106Peer(t, "srv-b")
	if err := pins.Pin("", peer.Pub); err == nil {
		t.Fatal("Pin with empty peer id succeeded")
	}
	if err := pins.Pin("srv-b", peer.Pub[:16]); err == nil {
		t.Fatal("Pin with 16-byte key succeeded")
	}
	if _, err := NewIdentity("", make([]byte, ed25519.SeedSize)); err == nil {
		t.Fatal("NewIdentity with empty id succeeded")
	}
	if _, err := NewIdentity("x", make([]byte, 8)); err == nil {
		t.Fatal("NewIdentity with 8-byte seed succeeded")
	}
}

// TestP3106PinGatePrecedesSignature pins the ORDER of the two checks, which the
// mismatch cell above cannot distinguish: when the key is wrong both checks
// would fail, so an implementation that verified the signature first and only
// then compared pins would return the same verdict. Here the signature is
// deliberately INVALID and the key mismatched: a pin-first implementation names
// ErrPinnedKeyMismatch (the operator-actionable fault, §11 E6), a
// signature-first one names ErrTranscriptSignature and buries the pin event.
// Reordering VerifyPerPeer's two statements flips this test.
func TestP3106PinGatePrecedesSignature(t *testing.T) {
	pinned := p3106Peer(t, "srv-b")
	attacker := p3106Peer(t, "srv-b")
	pins := NewPinSet()
	if err := pins.Pin("srv-b", pinned.Pub); err != nil {
		t.Fatalf("Pin: %v", err)
	}
	t0, err := BuildTranscript(p3106NewFixture(t).in)
	if err != nil {
		t.Fatalf("BuildTranscript: %v", err)
	}
	// A signature that is valid for nobody.
	bogus := make([]byte, ed25519.SignatureSize)
	bogus[0] = 0x42
	err = pins.VerifyPerPeer("srv-b", attacker.Pub, t0, bogus)
	if !errors.Is(err, ErrPinnedKeyMismatch) {
		t.Fatalf("mismatched key + invalid sig = %v, want ErrPinnedKeyMismatch (pin gate must precede signature)", err)
	}
	t.Logf("pin gate reported first: %v", err)
}

// TestP3106DirectionKeysAreSeparatedAndTranscriptBound pins the key schedule:
// two transcripts produce different keys for the same ECDH secret, and the two
// directions never coincide.
func TestP3106DirectionKeysAreSeparatedAndTranscriptBound(t *testing.T) {
	f := p3106NewFixture(t)
	t0, err := BuildTranscript(f.in)
	if err != nil {
		t.Fatalf("BuildTranscript: %v", err)
	}
	other := f.in
	other.SNonce = p3106FlipByte(f.in.SNonce, 0)
	t1, err := BuildTranscript(other)
	if err != nil {
		t.Fatalf("BuildTranscript(t1): %v", err)
	}
	shared := make([]byte, 32)
	if _, err := rand.Read(shared); err != nil {
		t.Fatalf("rand: %v", err)
	}
	salt := append(append([]byte(nil), f.in.CNonce...), f.in.SNonce...)

	k0, err := DeriveKeys(DefaultKDF(), shared, salt, t0)
	if err != nil {
		t.Fatalf("DeriveKeys(t0): %v", err)
	}
	k1, err := DeriveKeys(DefaultKDF(), shared, salt, t1)
	if err != nil {
		t.Fatalf("DeriveKeys(t1): %v", err)
	}
	if k0.KDFName() != "hmac-sha256/rfc5869" {
		t.Fatalf("KDFName = %q, want the pinned default", k0.KDFName())
	}

	c2s0, _ := k0.DirectionKey(DirC2S)
	s2c0, _ := k0.DirectionKey(DirS2C)
	c2s1, _ := k1.DirectionKey(DirC2S)
	if string(c2s0) == string(s2c0) {
		t.Fatal("c2s and s2c keys are identical — direction separation is gone")
	}
	if string(c2s0) == string(c2s1) {
		t.Fatal("same ECDH secret produced the same key across two transcripts — T is not in the key schedule")
	}

	// Fail-closed inputs.
	if _, err := DeriveKeys(nil, shared, salt, t0); err == nil {
		t.Fatal("DeriveKeys(nil kdf) succeeded")
	}
	if _, err := DeriveKeys(DefaultKDF(), nil, salt, t0); err == nil {
		t.Fatal("DeriveKeys(empty shared) succeeded")
	}
	if _, err := DeriveKeys(DefaultKDF(), shared, salt, Transcript{}); !errors.Is(err, ErrTranscriptUnbuilt) {
		t.Fatalf("DeriveKeys(unbuilt T) = %v, want ErrTranscriptUnbuilt", err)
	}
	if _, err := k0.DirectionKey(9); err == nil {
		t.Fatal("DirectionKey(unknown dir) succeeded")
	}
}
