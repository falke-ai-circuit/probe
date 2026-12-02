package session

// P31-06 acceptance test 2 — the Ed25519 signature is bound to the transcript,
// not to a standalone blob.
//
// The unit of signature is Transcript (see identity.go), so "sign a blob and
// optionally verify against T" is not expressible through this API. What the
// test can still do — and must — is mutate each of the seven handshake values
// AFTER signing and prove the signature fails for every one. That is the
// property that makes a captured signature useless to a relay: the relay can
// forward bytes, but it cannot change any id, ephemeral or nonce without
// invalidating the signature, and it cannot produce a signature of its own.
//
// Every subtest is one byte of T's input space. A signature scheme that hashed
// only, say, the agent id would pass all the id mutations and fail every
// ephemeral mutation — which is the exact defect this file is here to catch.

import (
	"bytes"
	"crypto/ed25519"
	"crypto/rand"
	"errors"
	"testing"
)

// p3106TranscriptFixture is one complete handshake input set. Mutation helpers
// below copy it and change exactly one value.
type p3106TranscriptFixture struct {
	in TranscriptInput
}

func p3106NewFixture(t *testing.T) p3106TranscriptFixture {
	t.Helper()
	f := p3106TranscriptFixture{in: TranscriptInput{
		MinterID: "srv-minter-a",
		AgentID:  "agt-9f2c1e4a7b3d",
		ServerID: "srv-terminating-b",
	}}
	for _, fld := range []*[]byte{&f.in.EphA, &f.in.EphS, &f.in.CNonce, &f.in.SNonce} {
		b := make([]byte, handshakeValueLen)
		if _, err := rand.Read(b); err != nil {
			t.Fatalf("rand: %v", err)
		}
		*fld = b
	}
	return f
}

// TestP3106Ed25519RejectsMutatedTranscript is the acceptance test: one signature
// over the untouched T, then 8 verifications against T rebuilt from a mutated
// input — the original (must verify) plus seven single-value mutations (all
// must fail).
//
// Mutation-check of the test itself: replacing Verify's `ed25519.Verify(pub,
// t.Sum(), sig)` with `ed25519.Verify(pub, t.Sum()[:16], sig)` still fails all
// mutations; replacing the transcript hash with a constant makes ALL EIGHT
// subtests pass, which is the flip this test is designed to catch.
func TestP3106Ed25519RejectsMutatedTranscript(t *testing.T) {
	f := p3106NewFixture(t)
	seed := make([]byte, ed25519.SeedSize)
	if _, err := rand.Read(seed); err != nil {
		t.Fatalf("rand seed: %v", err)
	}
	id, err := NewIdentity(f.in.AgentID, seed)
	if err != nil {
		t.Fatalf("NewIdentity: %v", err)
	}

	t0, err := BuildTranscript(f.in)
	if err != nil {
		t.Fatalf("BuildTranscript: %v", err)
	}
	sig, err := id.Sign(t0)
	if err != nil {
		t.Fatalf("Sign: %v", err)
	}
	if err := Verify(id.Pub, t0, sig); err != nil {
		t.Fatalf("baseline verify failed: %v", err)
	}

	// mutate returns a fixture with exactly one field changed.
	mutations := []struct {
		name string
		do   func(*TranscriptInput)
	}{
		{"minter_id", func(in *TranscriptInput) { in.MinterID = "srv-minter-z" }},
		{"agent_id", func(in *TranscriptInput) { in.AgentID = "agt-000000000000" }},
		{"server_id", func(in *TranscriptInput) { in.ServerID = "srv-terminating-q" }},
		{"eph_A", func(in *TranscriptInput) { in.EphA = p3106FlipByte(in.EphA, 0) }},
		{"eph_S", func(in *TranscriptInput) { in.EphS = p3106FlipByte(in.EphS, 0) }},
		{"cnonce", func(in *TranscriptInput) { in.CNonce = p3106FlipByte(in.CNonce, 31) }},
		{"snonce", func(in *TranscriptInput) { in.SNonce = p3106FlipByte(in.SNonce, 31) }},
	}

	for _, mut := range mutations {
		mut := mut
		t.Run(mut.name, func(t *testing.T) {
			raw := f.in
			// Copy the four byte slices so the mutation cannot reach the
			// baseline fixture through a shared backing array.
			raw.EphA = append([]byte(nil), f.in.EphA...)
			raw.EphS = append([]byte(nil), f.in.EphS...)
			raw.CNonce = append([]byte(nil), f.in.CNonce...)
			raw.SNonce = append([]byte(nil), f.in.SNonce...)
			mut.do(&raw)

			tm, err := BuildTranscript(raw)
			if err != nil {
				t.Fatalf("BuildTranscript after %s mutation: %v", mut.name, err)
			}
			if tm.Equal(t0) {
				t.Fatalf("%s mutation produced the SAME transcript %s — the field is not bound", mut.name, t0.Hex())
			}
			err = Verify(id.Pub, tm, sig)
			if !errors.Is(err, ErrTranscriptSignature) {
				t.Fatalf("%s mutation: Verify returned %v, want ErrTranscriptSignature", mut.name, err)
			}
			t.Logf("%s: T %s -> %s, verify rejected: %v", mut.name, t0.Hex()[:16], tm.Hex()[:16], err)
		})
	}
}

// TestP3106EmptyTranscriptIsNotVerifiable pins the zero-value refusal: an
// unbuilt Transcript must never act as "the transcript of nothing", or a
// caller who forgot to build it would verify a signature over the zero digest.
func TestP3106EmptyTranscriptIsNotVerifiable(t *testing.T) {
	var zero Transcript
	if zero.Built() {
		t.Fatal("zero Transcript reports Built()==true")
	}
	seed := make([]byte, ed25519.SeedSize)
	id, err := NewIdentity("x", seed)
	if err != nil {
		t.Fatalf("NewIdentity: %v", err)
	}
	if _, err := id.Sign(zero); !errors.Is(err, ErrTranscriptUnbuilt) {
		t.Fatalf("Sign(zero transcript) = %v, want ErrTranscriptUnbuilt", err)
	}
	if err := Verify(id.Pub, zero, make([]byte, ed25519.SignatureSize)); !errors.Is(err, ErrTranscriptUnbuilt) {
		t.Fatalf("Verify(zero transcript) = %v, want ErrTranscriptUnbuilt", err)
	}
}

// TestTranscriptRejectsMalformedFields pins the fail-closed encoding: an empty
// id and a 31-byte "ephemeral" are refused rather than hashed into a
// transcript that means something the protocol never defined.
func TestTranscriptRejectsMalformedFields(t *testing.T) {
	base := p3106NewFixture(t).in

	cases := []struct {
		name string
		do   func(*TranscriptInput)
	}{
		{"empty minter_id", func(in *TranscriptInput) { in.MinterID = "" }},
		{"empty agent_id", func(in *TranscriptInput) { in.AgentID = "" }},
		{"empty server_id", func(in *TranscriptInput) { in.ServerID = "" }},
		{"short eph_S", func(in *TranscriptInput) { in.EphS = in.EphS[:31] }},
		{"long cnonce", func(in *TranscriptInput) {
			in.CNonce = append(append([]byte(nil), in.CNonce...), 0)
		}},
		{"nil snonce", func(in *TranscriptInput) { in.SNonce = nil }},
	}
	for _, c := range cases {
		c := c
		t.Run(c.name, func(t *testing.T) {
			in := base
			in.EphA = append([]byte(nil), base.EphA...)
			in.EphS = append([]byte(nil), base.EphS...)
			in.CNonce = append([]byte(nil), base.CNonce...)
			in.SNonce = append([]byte(nil), base.SNonce...)
			c.do(&in)
			if _, err := BuildTranscript(in); !errors.Is(err, ErrTranscriptField) {
				t.Fatalf("%s: BuildTranscript = %v, want ErrTranscriptField", c.name, err)
			}
		})
	}
}

// TestTranscriptFieldSplitCannotCollide demonstrates the deviation from §4.2's
// literal T: bare concatenation of the ids lets ("ab","c") and ("a","bc") hash
// to the same transcript, which would let two different handshakes share a
// signature. This implementation length-prefixes the ids, so the two are
// distinct — asserted here rather than left to the reader's trust.
func TestTranscriptFieldSplitCannotCollide(t *testing.T) {
	shared := p3106NewFixture(t).in

	a := shared
	a.MinterID, a.AgentID = "ab", "c"
	b := shared
	b.MinterID, b.AgentID = "a", "bc"

	ta, err := BuildTranscript(a)
	if err != nil {
		t.Fatalf("BuildTranscript(a): %v", err)
	}
	tb, err := BuildTranscript(b)
	if err != nil {
		t.Fatalf("BuildTranscript(b): %v", err)
	}
	if ta.Equal(tb) {
		t.Fatalf("split collision: %s and %s produced the same transcript %s",
			`("ab","c")`, `("a","bc")`, ta.Hex())
	}

	// Show the naive encoding really is ambiguous, so the deviation is a
	// measured repair and not a preference: the doc's bare form concatenates
	// to identical bytes for these two inputs.
	naiveA := []byte("probe/l2/v1" + "ab" + "c" + a.ServerID)
	naiveB := []byte("probe/l2/v1" + "a" + "bc" + b.ServerID)
	if !bytes.Equal(naiveA, naiveB) {
		t.Fatal("naive concatenation is NOT ambiguous for this pair — the stated deviation has no basis")
	}
	t.Logf("naive concat collides (%d bytes identical); length-prefixed T differs: %s vs %s",
		len(naiveA), ta.Hex()[:16], tb.Hex()[:16])
}

// p3106FlipByte returns a copy of b with byte at index i XORed with 0xff.
func p3106FlipByte(b []byte, i int) []byte {
	out := append([]byte(nil), b...)
	out[i] ^= 0xff
	return out
}
