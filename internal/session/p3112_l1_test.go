package session

// P31-12 — L1 (server↔server) key schedule, transcript and signature cells.
//
// These are the cheap, deterministic half of the unit: no sockets, no servers.
// They exist because the L1 schedule has three properties that a single working
// handshake does NOT prove, and each fails silently if it is wrong:
//
//	1  T₁ is deterministic across ends and sensitive to EVERY field (§5.1). A
//	   field left out of the hash is a field a MITM can rewrite;
//	2  K4 reaches the key through the token bind (§5.1 line 225). A handshake
//	   that derived the same keys with a different credential is a handshake
//	   that does not bind the credential at all;
//	3  a signature over T₁ does not verify over a DIFFERENT T₁, and an
//	   L1 signature is not an L2 signature.

import (
	"bytes"
	"testing"
)

// p3112Value builds a deterministic 32-byte field.
func p3112Value(b byte) []byte {
	out := make([]byte, L1KeyLen)
	for i := range out {
		out[i] = b + byte(i)
	}
	return out
}

// p3112Input is a complete, valid transcript input; tests mutate one field at a
// time from this baseline so a difference can only come from that field.
func p3112Input() L1TranscriptInput {
	return L1TranscriptInput{
		FromID:  "srv-alpha",
		ToID:    "srv-bravo",
		FromPub: p3112Value(0x10),
		ToPub:   p3112Value(0x20),
		EphA:    p3112Value(0x30),
		EphB:    p3112Value(0x40),
		NonceA:  p3112Value(0x50),
		NonceB:  p3112Value(0x60),
		TokenFP: "00112233",
	}
}

// TestP3112_TranscriptIsDeterministic — two builds of the same input are the
// same digest. Without this the two ends could never agree, and every
// handshake would fail at the signature with no way to say why.
func TestP3112_TranscriptIsDeterministic(t *testing.T) {
	a, err := BuildL1Transcript(p3112Input())
	if err != nil {
		t.Fatalf("build: %v", err)
	}
	b, err := BuildL1Transcript(p3112Input())
	if err != nil {
		t.Fatalf("build again: %v", err)
	}
	if a.Hex() != b.Hex() {
		t.Fatalf("same input produced different digests: %s vs %s", a.Hex(), b.Hex())
	}
	if !a.Built() || (L1Transcript{}).Built() {
		t.Fatalf("Built() is wrong: built=%v zero=%v", a.Built(), (L1Transcript{}).Built())
	}
}

// TestP3112_TranscriptBindsEveryField mutates each of the nine §5.1 inputs and
// requires a different digest. A field omitted from the hash cannot fail this.
func TestP3112_TranscriptBindsEveryField(t *testing.T) {
	base, err := BuildL1Transcript(p3112Input())
	if err != nil {
		t.Fatalf("baseline: %v", err)
	}
	cases := []struct {
		name   string
		mutate func(*L1TranscriptInput)
	}{
		{"from_id", func(in *L1TranscriptInput) { in.FromID = "srv-alpha2" }},
		{"to_id", func(in *L1TranscriptInput) { in.ToID = "srv-bravo2" }},
		{"from_pub", func(in *L1TranscriptInput) { in.FromPub = p3112Value(0x11) }},
		{"to_pub", func(in *L1TranscriptInput) { in.ToPub = p3112Value(0x21) }},
		{"eph_a", func(in *L1TranscriptInput) { in.EphA = p3112Value(0x31) }},
		{"eph_b", func(in *L1TranscriptInput) { in.EphB = p3112Value(0x41) }},
		{"nonce_a", func(in *L1TranscriptInput) { in.NonceA = p3112Value(0x51) }},
		{"nonce_b", func(in *L1TranscriptInput) { in.NonceB = p3112Value(0x61) }},
		{"token_fp", func(in *L1TranscriptInput) { in.TokenFP = "00112234" }},
	}
	seen := map[string]string{base.Hex(): "baseline"}
	for _, c := range cases {
		in := p3112Input()
		c.mutate(&in)
		got, err := BuildL1Transcript(in)
		if err != nil {
			t.Fatalf("%s: build: %v", c.name, err)
		}
		if got.Hex() == base.Hex() {
			t.Fatalf("%s is NOT bound into T₁: changing it produced the baseline digest %s", c.name, base.Hex()[:16])
		}
		if other, dup := seen[got.Hex()]; dup {
			t.Fatalf("%s collides with %s (%s) — two different handshakes share a digest", c.name, other, got.Hex()[:16])
		}
		seen[got.Hex()] = c.name
	}
	t.Logf("all %d fields bound; %d distinct digests", len(cases), len(seen))
}

// TestP3112_TranscriptRefusesMalformedInput — every refusal is a named field
// error, never a silently short hash. A zero-length pub would hash as "absent"
// and two handshakes missing the same field would collide.
func TestP3112_TranscriptRefusesMalformedInput(t *testing.T) {
	cases := []struct {
		name   string
		mutate func(*L1TranscriptInput)
	}{
		{"empty from_id", func(in *L1TranscriptInput) { in.FromID = "" }},
		{"empty to_id", func(in *L1TranscriptInput) { in.ToID = "" }},
		{"short from_pub", func(in *L1TranscriptInput) { in.FromPub = in.FromPub[:16] }},
		{"short eph_b", func(in *L1TranscriptInput) { in.EphB = nil }},
		{"short nonce_a", func(in *L1TranscriptInput) { in.NonceA = in.NonceA[:31] }},
		{"empty token_fp", func(in *L1TranscriptInput) { in.TokenFP = "" }},
	}
	for _, c := range cases {
		in := p3112Input()
		c.mutate(&in)
		if _, err := BuildL1Transcript(in); err == nil {
			t.Fatalf("%s was accepted — a malformed field must be a refusal", c.name)
		}
	}
}

// TestP3112_TokenBindIsCredentialSensitive — §5.1 line 225. Two different K4
// values must produce different tk, and an empty K4 is a refusal rather than a
// bind over nothing.
func TestP3112_TokenBindIsCredentialSensitive(t *testing.T) {
	k := DefaultKDF()
	a, err := TokenBind(k, []byte("48-hex-credential-aaaaaaaaaaaaaaaaaaaaaaaa"))
	if err != nil {
		t.Fatalf("bind a: %v", err)
	}
	b, err := TokenBind(k, []byte("48-hex-credential-bbbbbbbbbbbbbbbbbbbbbbbb"))
	if err != nil {
		t.Fatalf("bind b: %v", err)
	}
	if len(a) != L1KeyLen || len(b) != L1KeyLen {
		t.Fatalf("tk width is %d/%d, want %d", len(a), len(b), L1KeyLen)
	}
	if bytes.Equal(a, b) {
		t.Fatal("two different credentials produced the same tk — the token is not bound into the key")
	}
	if _, err := TokenBind(k, nil); err == nil {
		t.Fatal("an empty K4 was accepted; the token bind has no secret to bind")
	}
	// Deterministic: the same credential on both ends must give the same tk,
	// or the two sides derive different keys and every frame fails the tag.
	again, err := TokenBind(k, []byte("48-hex-credential-aaaaaaaaaaaaaaaaaaaaaaaa"))
	if err != nil {
		t.Fatalf("bind a again: %v", err)
	}
	if !bytes.Equal(a, again) {
		t.Fatal("the same credential produced different tk on the same KDF")
	}
}

// TestP3112_DerivedKeysSeparateDirectionsAndCredentials — the two direction
// keys differ, the same inputs give the same keys, a different K4 gives
// different keys, and a different transcript gives different keys.
func TestP3112_DerivedKeysSeparateDirectionsAndCredentials(t *testing.T) {
	k := DefaultKDF()
	shared := p3112Value(0x70)
	tkA, _ := TokenBind(k, []byte("credential-one-32-bytes-long-pad"))
	tkB, _ := TokenBind(k, []byte("credential-two-32-bytes-long-pad"))
	nonceA, nonceB := p3112Value(0x50), p3112Value(0x60)
	salt := func(tk []byte) []byte {
		out := append([]byte{}, tk...)
		out = append(out, nonceA...)
		return append(out, nonceB...)
	}

	tr, err := BuildL1Transcript(p3112Input())
	if err != nil {
		t.Fatalf("transcript: %v", err)
	}
	keys, err := DeriveL1Keys(k, shared, salt(tkA), tr)
	if err != nil {
		t.Fatalf("derive: %v", err)
	}
	a2b, err := keys.DirectionKey(DirC2S)
	if err != nil {
		t.Fatalf("a2b: %v", err)
	}
	b2a, err := keys.DirectionKey(DirS2C)
	if err != nil {
		t.Fatalf("b2a: %v", err)
	}
	if bytes.Equal(a2b, b2a) {
		t.Fatal("k_a2b == k_b2a — the directions share a key, so a reflected frame authenticates")
	}

	// Same inputs → same keys (the two ends must agree).
	again, err := DeriveL1Keys(k, shared, salt(tkA), tr)
	if err != nil {
		t.Fatalf("derive again: %v", err)
	}
	againA2B, _ := again.DirectionKey(DirC2S)
	if !bytes.Equal(a2b, againA2B) {
		t.Fatal("identical inputs produced different keys — the two ends could never agree")
	}

	// Different credential → different keys.
	other, err := DeriveL1Keys(k, shared, salt(tkB), tr)
	if err != nil {
		t.Fatalf("derive with other credential: %v", err)
	}
	otherA2B, _ := other.DirectionKey(DirC2S)
	if bytes.Equal(a2b, otherA2B) {
		t.Fatal("a different K4 produced the same k_a2b — the credential does not reach the key schedule")
	}

	// Different transcript → different keys (D2: per-handshake separation).
	in := p3112Input()
	in.FromID = "srv-alpha-evil"
	tr2, err := BuildL1Transcript(in)
	if err != nil {
		t.Fatalf("transcript 2: %v", err)
	}
	third, err := DeriveL1Keys(k, shared, salt(tkA), tr2)
	if err != nil {
		t.Fatalf("derive with second transcript: %v", err)
	}
	thirdA2B, _ := third.DirectionKey(DirC2S)
	if bytes.Equal(a2b, thirdA2B) {
		t.Fatal("two different transcripts produced the same keys — a key could be transplanted across nominally separate handshakes")
	}
	// An empty Keys yields a ZERO-LENGTH direction key (DirectionKey returns a
	// copy of whatever is there, which is P31-06's behaviour and not this
	// unit's to change). The property that matters for L1 is the one layer up:
	// the AEAD refuses to build over it, so an un-derived key seals nothing.
	var emptyKeys Keys
	zero, zerr := emptyKeys.DirectionKey(DirC2S)
	if zerr != nil {
		t.Fatalf("DirectionKey on an empty Keys errored: %v", zerr)
	}
	if len(zero) != 0 {
		t.Fatalf("an empty Keys produced a %d-byte direction key", len(zero))
	}
	if _, serr := SealHello(&emptyKeys, 1, 1, DirC2S, []byte("payload")); serr == nil {
		t.Fatal("SealHello accepted an un-derived key — a link with no negotiated session could seal traffic")
	}
}

// TestP3112_SignatureIsOverThisTranscriptOnly — an L1 signature verifies over
// the T₁ it was made on and over nothing else, and the verifier refuses a short
// key rather than panicking inside ed25519.
func TestP3112_SignatureIsOverThisTranscriptOnly(t *testing.T) {
	ident, err := NewIdentity("srv-alpha", bytes.Repeat([]byte{0x5a}, 32))
	if err != nil {
		t.Fatalf("identity: %v", err)
	}
	tr, err := BuildL1Transcript(p3112Input())
	if err != nil {
		t.Fatalf("transcript: %v", err)
	}
	sig, err := ident.SignL1(tr)
	if err != nil {
		t.Fatalf("sign: %v", err)
	}
	if err := VerifyL1Signature(ident.Pub, tr, sig); err != nil {
		t.Fatalf("a signature over its own transcript did not verify: %v", err)
	}

	// A different transcript: to_id changed, which is exactly the field a MITM
	// redirecting A→C would have to change.
	in := p3112Input()
	in.ToID = "srv-charlie"
	tr2, err := BuildL1Transcript(in)
	if err != nil {
		t.Fatalf("transcript 2: %v", err)
	}
	if err := VerifyL1Signature(ident.Pub, tr2, sig); err == nil {
		t.Fatal("a signature over T₁ also verified over a DIFFERENT T₁ (to_id changed) — the transcript is not the signature subject")
	}

	// A different key: the pin is what makes this check meaningful.
	other, _ := NewIdentity("srv-bravo", bytes.Repeat([]byte{0x6b}, 32))
	if err := VerifyL1Signature(other.Pub, tr, sig); err == nil {
		t.Fatal("another identity's key verified the signature")
	}

	// Malformed inputs are refusals, not panics.
	if err := VerifyL1Signature(ident.Pub[:16], tr, sig); err == nil {
		t.Fatal("a 16-byte public key was accepted by the verifier")
	}
	if err := VerifyL1Signature(ident.Pub, L1Transcript{}, sig); err == nil {
		t.Fatal("an unbuilt transcript was accepted by the verifier")
	}
	if _, err := (Identity{}).SignL1(tr); err == nil {
		t.Fatal("an identity with no private key signed a transcript")
	}
	if _, err := ident.SignL1(L1Transcript{}); err == nil {
		t.Fatal("an unbuilt transcript was signed")
	}
}

// TestP3112_PeerFingerprintMatchesIdentityFingerprint — the listener holds raw
// bytes (identity_pub off the wire) while the pin store holds a string; if the
// two fingerprints were computed differently every pin would mismatch. One
// function, asserted by equality rather than by reading both bodies.
func TestP3112_PeerFingerprintMatchesIdentityFingerprint(t *testing.T) {
	ident, err := NewIdentity("srv-alpha", bytes.Repeat([]byte{0x11}, 32))
	if err != nil {
		t.Fatalf("identity: %v", err)
	}
	if got, want := PeerFingerprint(ident.Pub), ident.Fingerprint(); got != want {
		t.Fatalf("PeerFingerprint(%s) != Identity.Fingerprint(%s) — a pin written by one would never match the other", got, want)
	}
}

// TestP3112_FrameVocabularyIsDistinct — the four frame type strings are the
// §5.1 names and are mutually distinct. A typo here is a handshake that hangs
// on a deadline instead of failing with a reason.
func TestP3112_FrameVocabularyIsDistinct(t *testing.T) {
	want := map[string]string{
		L1FrameHello:  "peer_sec_hello",
		L1FrameAccept: "peer_sec_accept",
		L1FrameFinish: "peer_sec_finish",
		L1FrameReady:  "peer_sec_ready",
	}
	for got, expect := range want {
		if got != expect {
			t.Fatalf("frame type %q, want %q", got, expect)
		}
	}
	if L1Version != 2 {
		t.Fatalf("L1Version = %d, want 2 (the marker X-PROBE-Sec advertises)", L1Version)
	}
	if L1Domain != "probe/l1/v2" {
		t.Fatalf("L1Domain = %q, want probe/l1/v2", L1Domain)
	}
	if L1Domain == l2Domain {
		t.Fatal("the L1 and L2 domain separators are equal — an L1 signature would be an L2 signature")
	}
}
