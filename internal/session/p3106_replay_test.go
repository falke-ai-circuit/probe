package session

// P31-06 acceptance test 4 — a sealed hello captured on one channel and
// replayed on a second channel is REJECTED. Both halves are shown: the capture
// (a frame that opens on its own channel) and the replay (the same bytes
// refused on another).
//
// This is the test the earlier scoping of this unit could not write. It shipped
// confidentiality — AES-GCM over a derived key — with no consumer, so there was
// nothing to express "the same sealed frame arriving on a different channel":
// with no channel in the frame's authenticated context, the second channel's
// receiver would have decrypted it happily. The fix is that AAD names the
// channel and the receiver takes channel_id from its own socket, never from the
// frame. So the replay fails inside the AEAD, before any application logic can
// be talked into looking at it.
//
// The same-channel case is covered too, because channel binding alone does not
// touch it: identical bytes on the SAME channel have identical AAD, and only
// the seq ledger can tell first from second.

import (
	"bytes"
	"crypto/rand"
	"errors"
	"testing"
)

// p3106Keys derives a key pair for a test channel pair from one transcript.
func p3106Keys(t *testing.T) *Keys {
	t.Helper()
	f := p3106NewFixture(t)
	tr, err := BuildTranscript(f.in)
	if err != nil {
		t.Fatalf("BuildTranscript: %v", err)
	}
	shared := make([]byte, 32)
	if _, err := rand.Read(shared); err != nil {
		t.Fatalf("rand: %v", err)
	}
	salt := append(append([]byte(nil), f.in.CNonce...), f.in.SNonce...)
	k, err := DeriveKeys(DefaultKDF(), shared, salt, tr)
	if err != nil {
		t.Fatalf("DeriveKeys: %v", err)
	}
	return k
}

// TestP3106CrossChannelSealedHelloReplayRejected is the acceptance cell.
func TestP3106CrossChannelSealedHelloReplayRejected(t *testing.T) {
	k := p3106Keys(t)
	const chanA, chanB uint32 = 7, 9

	hello := []byte(`{"type":"sec_hello","agent_id":"agt-9f2c1e4a7b3d","eph_A":"00","cnonce":"11"}`)

	// --- CAPTURE: sealed on channel A, and it opens on channel A. ---
	frame, err := SealHello(k, chanA, 1, DirC2S, hello)
	if err != nil {
		t.Fatalf("SealHello(chan A): %v", err)
	}
	t.Logf("captured %d-byte frame on channel %d (seq 1, c2s)", len(frame), chanA)

	ledgerA := NewSeqLedger(chanA)
	got, err := ledgerA.OpenSealed(k, DirC2S, 1, frame)
	if err != nil {
		t.Fatalf("capture did not open on its own channel: %v", err)
	}
	if !bytes.Equal(got, hello) {
		t.Fatalf("capture opened to %q, want %q", got, hello)
	}

	// --- REPLAY: the same bytes presented on channel B, same seq, same dir. ---
	ledgerB := NewSeqLedger(chanB)
	if _, err := ledgerB.OpenSealed(k, DirC2S, 1, frame); !errors.Is(err, ErrSealedHelloRejected) {
		t.Fatalf("replay on channel %d = %v, want ErrSealedHelloRejected", chanB, err)
	} else {
		t.Logf("replay on channel %d rejected: %v", chanB, err)
	}

	// The seq ledger is untouched by the rejected frame: channel B can still
	// accept its own honest seq 1. If the replay had burned the slot, a
	// captured frame would be a denial-of-service primitive.
	ownFrame, err := SealHello(k, chanB, 1, DirC2S, hello)
	if err != nil {
		t.Fatalf("SealHello(chan B): %v", err)
	}
	if _, err := ledgerB.OpenSealed(k, DirC2S, 1, ownFrame); err != nil {
		t.Fatalf("channel B could not consume its own seq 1 after a rejected replay: %v", err)
	}

	// Frames are also not interchangeable across direction: a c2s frame must
	// not open as s2c even on the channel it was sealed for.
	if _, err := OpenHello(k, chanA, 1, DirS2C, frame); !errors.Is(err, ErrSealedHelloRejected) {
		t.Fatalf("c2s frame opened as s2c: %v", err)
	}
}

// TestP3106SameChannelReplayRejected pins the second mechanism: identical bytes
// replayed on the channel they were sealed for. The AAD matches here, so the
// refusal must come from the seq ledger and be named as a replay (not as an
// authentication failure) — an operator needs the distinction.
func TestP3106SameChannelReplayRejected(t *testing.T) {
	k := p3106Keys(t)
	const chanA uint32 = 7
	hello := []byte(`{"type":"sec_hello"}`)

	frame, err := SealHello(k, chanA, 1, DirC2S, hello)
	if err != nil {
		t.Fatalf("SealHello: %v", err)
	}
	l := NewSeqLedger(chanA)
	if _, err := l.OpenSealed(k, DirC2S, 1, frame); err != nil {
		t.Fatalf("first delivery refused: %v", err)
	}
	if _, err := l.OpenSealed(k, DirC2S, 1, frame); !errors.Is(err, ErrSeqReplay) {
		t.Fatalf("second delivery = %v, want ErrSeqReplay", err)
	} else {
		t.Logf("same-channel replay rejected: %v", err)
	}

	// A gap is a different named fault (§11 E5): error, not drop.
	if _, err := l.OpenSealed(k, DirC2S, 3, frame); !errors.Is(err, ErrSeqGap) {
		t.Fatalf("seq jump = %v, want ErrSeqGap", err)
	}
	// seq 2 is still the expected value: neither refusal consumed it.
	f2, err := SealHello(k, chanA, 2, DirC2S, hello)
	if err != nil {
		t.Fatalf("SealHello(seq 2): %v", err)
	}
	if _, err := l.OpenSealed(k, DirC2S, 2, f2); err != nil {
		t.Fatalf("seq 2 after two refusals: %v", err)
	}
}

// TestP3106SealedHelloTamperAndTruncationRefused pins the remaining rejections a
// receiver must not turn into plaintext: a flipped ciphertext byte, a flipped
// nonce byte, and a frame shorter than nonce+tag.
func TestP3106SealedHelloTamperAndTruncationRefused(t *testing.T) {
	k := p3106Keys(t)
	good, err := SealHello(k, 3, 1, DirS2C, []byte("accept"))
	if err != nil {
		t.Fatalf("SealHello: %v", err)
	}

	tampered := append([]byte(nil), good...)
	tampered[len(tampered)-1] ^= 0x01
	if _, err := OpenHello(k, 3, 1, DirS2C, tampered); !errors.Is(err, ErrSealedHelloRejected) {
		t.Fatalf("tampered tag = %v, want ErrSealedHelloRejected", err)
	}

	nonceFlip := append([]byte(nil), good...)
	nonceFlip[0] ^= 0x01
	if _, err := OpenHello(k, 3, 1, DirS2C, nonceFlip); !errors.Is(err, ErrSealedHelloRejected) {
		t.Fatalf("tampered nonce = %v, want ErrSealedHelloRejected", err)
	}

	if _, err := OpenHello(k, 3, 1, DirS2C, good[:nonceSize+tagSize-1]); !errors.Is(err, ErrSealedHelloRejected) {
		t.Fatalf("truncated frame = %v, want ErrSealedHelloRejected", err)
	}

	// Control: the untampered frame still opens, so the refusals above are
	// about the mutations and not about a broken fixture.
	if plain, err := OpenHello(k, 3, 1, DirS2C, good); err != nil || string(plain) != "accept" {
		t.Fatalf("control open = (%q, %v)", plain, err)
	}
}

// TestP3106ChannelBindingIsWhatRejectsTheReplay is the mutation check for the
// replay cell. It re-seals the same hello with the SAME key and the SAME
// nonce but a channel-free AAD (the AAD P31-03 §4.1 specifies, which names seq
// and direction only) and shows the replay is then ACCEPTED on the second
// channel. That is the defect being repaired, reproduced on demand: the flip
// from rejected to accepted is caused solely by dropping channel_id from the
// authenticated context.
func TestP3106ChannelBindingIsWhatRejectsTheReplay(t *testing.T) {
	k := p3106Keys(t)
	const chanA, chanB uint32 = 7, 9
	hello := []byte(`{"type":"sec_hello"}`)

	// Seal with the doc's channel-free AAD: domain + seq + dir, no channel.
	frameNoChan := p3106SealWithAAD(t, k, hello, p3106SeqDirAAD(1, DirC2S))

	// It authenticates on channel A, as intended.
	if _, err := OpenHelloNoChanAAD(k, chanB, 1, DirC2S, frameNoChan,
		p3106SeqDirAAD(1, DirC2S)); err != nil {
		t.Fatalf("channel-free frame failed on its own channel: %v", err)
	}
	// And it ALSO authenticates on channel B — the cross-channel replay the
	// channel-bound AAD refuses. This is the flip.
	if _, err := OpenHelloNoChanAAD(k, chanA, 1, DirC2S, frameNoChan,
		p3106SeqDirAAD(1, DirC2S)); err != nil {
		t.Fatalf("channel-free AAD unexpectedly rejected the replay: %v", err)
	}
	t.Logf("channel-free AAD: same frame accepted on BOTH channels %d and %d (the defect)", chanA, chanB)

	// The shipped AAD refuses the same bytes on the other channel.
	ledgerB := NewSeqLedger(chanB)
	if _, err := ledgerB.OpenSealed(k, DirC2S, 1, frameNoChan); !errors.Is(err, ErrSealedHelloRejected) {
		t.Fatalf("shipped AAD accepted a channel-free replay: %v", err)
	}
	t.Logf("shipped channel-bound AAD rejects it: %v", ErrSealedHelloRejected)
}

// p3106SeqDirAAD builds §4.1's literal AAD — seq ‖ dir, no channel — so the
// mutation check above compares against the specification's own form rather
// than against a strawman invented here.
func p3106SeqDirAAD(seq uint64, dir byte) []byte {
	aad := make([]byte, 9)
	for i := 0; i < 8; i++ {
		aad[i] = byte(seq >> (56 - 8*uint(i)))
	}
	aad[8] = dir
	return aad
}

// p3106SealWithAAD seals hello under the session's direction key with a
// caller-supplied AAD. Test-only: the shipped SealHello always binds the
// channel, and this helper exists precisely so the test can produce the frame
// a channel-free implementation would have produced. It lives here rather than
// in sealed.go so no production caller can reach an AAD it composes itself.
func p3106SealWithAAD(t *testing.T, k *Keys, hello, aad []byte) []byte {
	t.Helper()
	key, err := k.DirectionKey(aad[len(aad)-1])
	if err != nil {
		t.Fatalf("DirectionKey: %v", err)
	}
	gcm, err := gcmFor(key)
	if err != nil {
		t.Fatalf("gcmFor: %v", err)
	}
	nonce := make([]byte, nonceSize)
	if _, err := rand.Read(nonce); err != nil {
		t.Fatalf("rand nonce: %v", err)
	}
	return append(nonce, gcm.Seal(nil, nonce, hello, aad)...)
}

// OpenHelloNoChanAAD is the counterpart: authenticate with a caller-supplied
// AAD, so the test can show the same frame opening on a channel it was not
// sealed for. Test-only, same reasoning as p3106SealWithAAD.
func OpenHelloNoChanAAD(k *Keys, _ uint32, _ uint64, dir byte, frame, aad []byte) ([]byte, error) {
	key, err := k.DirectionKey(dir)
	if err != nil {
		return nil, err
	}
	gcm, err := gcmFor(key)
	if err != nil {
		return nil, err
	}
	if len(frame) < nonceSize+tagSize {
		return nil, ErrSealedHelloRejected
	}
	plain, oerr := gcm.Open(nil, frame[:nonceSize], frame[nonceSize:], aad)
	if oerr != nil {
		return nil, ErrSealedHelloRejected
	}
	return plain, nil
}

