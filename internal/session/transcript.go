package session

// P31-06 — the L2 handshake transcript T (P31-03 §4.2) as an immutable value.
//
// The point of this file: a signature is only a binding if the verifier can
// re-derive exactly the bytes that were signed. T is built once from the seven
// handshake values, hashed, and from then on the only thing a signer signs and
// a verifier checks is that 32-byte digest. Change any one handshake value
// after the fact — a different ephemeral, a different agent id, a different
// nonce — and T changes, so the signature fails. That is the property
// TestP3106Ed25519RejectsMutatedTranscript pins.
//
// Deviation from §4.2, stated rather than hidden: the doc writes T as a bare
// concatenation of the ids and the four 32-byte values. Bare concatenation of
// variable-length strings is ambiguous — ("ab","c") and ("a","bc") produce the
// same byte string, so two different handshakes would share a transcript. This
// implementation length-prefixes the three variable-length ids (u16 big
// endian) and writes the four 32-byte fields raw. The domain tag and field
// order are unchanged from §4.2. TestTranscriptFieldSplitCannotCollide
// demonstrates the ambiguity in the doc's literal form and the absence of it in
// this one, so the deviation is measured rather than asserted.

import (
	"crypto/sha256"
	"encoding/binary"
	"errors"
	"fmt"
)

const (
	// l2Domain is §4.2's domain separator, first bytes of T.
	l2Domain = "probe/l2/v1"
	// TranscriptSize is the size of T in bytes (SHA-256 output).
	TranscriptSize = sha256.Size
	// idMaxLen bounds an id field. A peer id longer than this is not a peer
	// id; refusing it keeps the length prefix unambiguous and the digest
	// computation bounded.
	idMaxLen = 1024
	// handshakeValueLen is the fixed width of each of eph_A, eph_S, cnonce,
	// snonce: a 32-byte X25519 public key or a 32-byte random nonce.
	handshakeValueLen = 32
)

var (
	// ErrTranscriptField reports a handshake value that cannot form a
	// transcript: an empty or oversized id, or a fixed-width field of the
	// wrong length. Fail closed — there is no lenient encoding.
	ErrTranscriptField = errors.New("session: transcript field invalid")
	// ErrTranscriptUnbuilt reports use of a zero-value Transcript. A zero
	// Transcript is not "the transcript of empty values"; it is a value that
	// was never derived, and verifying against it would check a signature
	// against a digest no handshake produced.
	ErrTranscriptUnbuilt = errors.New("session: transcript was never built")
)

// TranscriptInput is the seven values §4.2 hashes, as the handshake holds them.
type TranscriptInput struct {
	// MinterID is the server that minted the agent's key (K2.id namespace).
	MinterID string
	// AgentID is the minted agent id, K2.id.
	AgentID string
	// ServerID is the terminating server's unique id.
	ServerID string
	// EphA is the agent's ephemeral X25519 public key (32 bytes).
	EphA []byte
	// EphS is the server's ephemeral X25519 public key (32 bytes).
	EphS []byte
	// CNonce is the agent's 32-byte handshake nonce.
	CNonce []byte
	// SNonce is the server's 32-byte handshake nonce.
	SNonce []byte
}

// Transcript is the digest T, built once and thereafter immutable. The zero
// value is unusable by design (see ErrTranscriptUnbuilt).
type Transcript struct {
	sum   [TranscriptSize]byte
	built bool
}

// BuildTranscript validates the seven handshake values and derives T.
//
// The caller supplies the values exactly as they went on the wire; the order
// and encoding are fixed here so signer and verifier cannot disagree about
// what "the transcript" is.
func BuildTranscript(in TranscriptInput) (Transcript, error) {
	var t Transcript
	h := sha256.New()
	h.Write([]byte(l2Domain))
	for _, id := range []struct {
		name  string
		value string
	}{
		{"minter_id", in.MinterID},
		{"agent_id", in.AgentID},
		{"server_id", in.ServerID},
	} {
		if id.value == "" {
			return t, fmt.Errorf("%w: %s is empty", ErrTranscriptField, id.name)
		}
		if len(id.value) > idMaxLen {
			return t, fmt.Errorf("%w: %s is %d bytes, max %d",
				ErrTranscriptField, id.name, len(id.value), idMaxLen)
		}
		var prefix [2]byte
		binary.BigEndian.PutUint16(prefix[:], uint16(len(id.value)))
		h.Write(prefix[:])
		h.Write([]byte(id.value))
	}
	for _, f := range []struct {
		name  string
		value []byte
	}{
		{"eph_A", in.EphA},
		{"eph_S", in.EphS},
		{"cnonce", in.CNonce},
		{"snonce", in.SNonce},
	} {
		if len(f.value) != handshakeValueLen {
			return t, fmt.Errorf("%w: %s is %d bytes, want %d",
				ErrTranscriptField, f.name, len(f.value), handshakeValueLen)
		}
		h.Write(f.value)
	}
	copy(t.sum[:], h.Sum(nil))
	t.built = true
	return t, nil
}

// Sum returns a copy of the 32-byte digest T. A copy, not the internal array:
// a caller that could write into T could sign one transcript and present
// another.
func (t Transcript) Sum() []byte {
	out := make([]byte, TranscriptSize)
	copy(out, t.sum[:])
	return out
}

// Built reports whether this Transcript came from BuildTranscript. False means
// the zero value, which no verifier may accept.
func (t Transcript) Built() bool { return t.built }

// Equal reports whether two transcripts are the same digest. Both must be
// built; two unbuilt transcripts are equal to each other but are refused
// everywhere that matters, so this comparison is only used to detect drift
// between two derived values.
func (t Transcript) Equal(o Transcript) bool {
	if t.built != o.built {
		return false
	}
	return t.sum == o.sum
}

// Hex returns T as lowercase hex, for log lines and test assertions.
func (t Transcript) Hex() string { return fmt.Sprintf("%x", t.sum[:]) }
