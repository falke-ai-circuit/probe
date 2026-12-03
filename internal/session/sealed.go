package session

// P31-06 — the sealed-hello consumer: an AEAD hello bound to ONE channel, plus
// the seq ledger that names a replay on the same channel.
//
// This file exists because the previous scoping of this unit shipped
// confidentiality with no consumer able to express a replay. §4.1 step 5 of
// P31-03 defines traffic as `[12B nonce][ct‖tag]` with `AAD = chan_seq ‖ 1-byte
// dir` — but that AAD does not name the CHANNEL, so two sessions running the
// same key schedule would accept each other's frames. The AAD here is
//
//	"probe/l2/sealed/v1" ‖ channel_id(4, BE) ‖ seq(8, BE) ‖ dir(1)
//
// and channel_id comes from the live connection, never from the frame. A frame
// sealed for channel 7 therefore does not authenticate on channel 9: the AAD
// differs, so the GCM tag fails. That is the cross-channel replay refusal, and
// it is enforced by the cipher rather than by a comparison a future edit could
// delete.
//
// Two mechanisms, because they catch different things and the test exercises
// both:
//
//   - channel binding (AAD + channel_id from the socket) rejects a frame from a
//     DIFFERENT channel — the captured-and-replayed-on-B case;
//   - SeqLedger rejects a frame replayed on the SAME channel, where the AAD
//     matches and only the nonce/seq bookkeeping can tell first from second.
//
// A receiver needs both. Neither alone closes the replay.

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
)

const (
	// sealedDomain separates sealed-hello AAD from every other AEAD use.
	sealedDomain = "probe/l2/sealed/v1"
	// DirC2S and DirS2C are §4.1's one-byte direction markers. Binding the
	// direction into the AAD means an s2c frame cannot be reflected back as a
	// c2s frame even under the same key.
	DirC2S byte = 1
	DirS2C byte = 2
	// NonceSize and TagSize are AES-GCM's, fixed by the cipher.
	nonceSize = 12
	tagSize   = 16
)

var (
	// ErrSealedHelloRejected reports a sealed frame that did not authenticate
	// under (key, channel, seq, dir). One error for every cause — wrong
	// channel, tampered ciphertext, wrong key — because telling them apart to
	// a peer is an oracle (§8.3/D13). The local audit carries the channel and
	// seq; the wire carries one refusal.
	ErrSealedHelloRejected = errors.New("session: sealed hello did not authenticate")
	// ErrSeqReplay reports a frame whose seq is at or below what this direction
	// already consumed: the same bytes presented twice on the same channel.
	ErrSeqReplay = errors.New("session: seq already consumed on this channel")
	// ErrSeqGap reports a seq ahead of the expected next value. §11 E5: a gap
	// is a protocol fault, not packet loss — UIs never reorder or drop a
	// stream socket, so an unexplained jump is an injected or lost frame.
	ErrSeqGap = errors.New("session: seq gap on this channel")
)

// Keys is one session's per-direction key schedule (§4.2 D5: two keys, so
// nonce reuse across two writers is structurally impossible rather than
// probabilistically avoided).
type Keys struct {
	kdfName string
	c2s     []byte
	s2c     []byte
}

// DeriveKeys builds the two direction keys from the ECDH secret and T.
//
//	prk   = KDF.Extract(secret, salt)                  salt = cnonce ‖ snonce
//	k_c2s = KDF.Extract→Expand(prk, "probe/l2/v1 c2s" ‖ T, 32)
//	k_s2c = KDF.Extract→Expand(prk, "probe/l2/v1 s2c" ‖ T, 32)
//
// T is the key-separation input as well as the signature input (D2): two
// handshakes that differ in any id, ephemeral or nonce produce different keys,
// so a key derived on one link cannot be transplanted onto another principal's
// session even by a party holding the ECDH secret.
// L2LabelC2S and L2LabelS2C are the two L2 direction labels. They are
// constants, not inline literals, because P31-56 made the label the ONE thing
// DeriveKeys spells: three separate call sites spelling the same label is how a
// key schedule drifts.
const (
	L2LabelC2S = l2Domain + " c2s"
	L2LabelS2C = l2Domain + " s2c"
)

// DeriveRoleKey is the single spelling of "one HKDF role key". Every key this
// package derives from an ECDH secret — L2's two directions and L3's three
// payload roles (l3.go) — goes through here, so the extract/expand pair exists
// once and a label is never assembled from parts at a call site.
//
//	prk = KDF.Extract(shared, salt)
//	key = KDF.Expand(prk, label ‖ T, 32)
//
// Deriving the PRK per call (rather than passing it in) costs one HMAC per key
// and buys the invariant that matters more here: there is no prk in scope
// anywhere else for a caller to expand under a label of its own invention. The
// P31-12D design fixes the label as the ONLY role-separation input; a function
// that took a prk would invite a second one.
func DeriveRoleKey(k KDF, shared, salt []byte, t Transcript, label string) ([]byte, error) {
	if k == nil {
		return nil, fmt.Errorf("%w: nil kdf", ErrKDFInput)
	}
	if len(shared) == 0 {
		return nil, fmt.Errorf("%w: empty ecdh secret", ErrKDFInput)
	}
	if label == "" {
		return nil, fmt.Errorf("%w: empty role label", ErrKDFInput)
	}
	if !t.Built() {
		return nil, ErrTranscriptUnbuilt
	}
	prk, err := k.Extract(shared, salt)
	if err != nil {
		return nil, fmt.Errorf("derive prk: %w", err)
	}
	// T is the key-separation input as well as the signature input (D2): two
	// handshakes that differ in any id, ephemeral or nonce produce different
	// keys, so a key derived on one link cannot be transplanted onto another
	// principal's session even by a party holding the ECDH secret.
	out, err := k.Expand(prk, append([]byte(label), t.Sum()...), 32)
	if err != nil {
		return nil, fmt.Errorf("derive %q: %w", label, err)
	}
	return out, nil
}

// DeriveKeys builds the two direction keys from the ECDH secret and T. Two
// calls to DeriveRoleKey, one label each: the schedule is unchanged from
// P31-06, only its spelling moved.
func DeriveKeys(k KDF, shared, salt []byte, t Transcript) (*Keys, error) {
	c2s, err := DeriveRoleKey(k, shared, salt, t, L2LabelC2S)
	if err != nil {
		return nil, err
	}
	s2c, err := DeriveRoleKey(k, shared, salt, t, L2LabelS2C)
	if err != nil {
		return nil, err
	}
	return &Keys{kdfName: k.Name(), c2s: c2s, s2c: s2c}, nil
}

// KDFName reports which KDF produced these keys, so a log line or an audit row
// can distinguish the pinned default from a P31-10-injected crypto/hkdf.
func (k *Keys) KDFName() string { return k.kdfName }

// DirectionKey returns a copy of the key for dir (DirC2S / DirS2C).
func (k *Keys) DirectionKey(dir byte) ([]byte, error) {
	var src []byte
	switch dir {
	case DirC2S:
		src = k.c2s
	case DirS2C:
		src = k.s2c
	default:
		return nil, fmt.Errorf("%w: unknown direction %d", ErrNilKey, dir)
	}
	out := make([]byte, len(src))
	copy(out, src)
	return out, nil
}

// HelloAAD is the authenticated-but-not-encrypted context of a sealed frame:
// domain, channel, seq, direction. Exported so a test can demonstrate what the
// binding is worth by sealing with it removed (p3106_sealed_test.go).
func HelloAAD(channelID uint32, seq uint64, dir byte) []byte {
	aad := make([]byte, 0, len(sealedDomain)+4+8+1)
	aad = append(aad, sealedDomain...)
	var ch [4]byte
	binary.BigEndian.PutUint32(ch[:], channelID)
	aad = append(aad, ch[:]...)
	var sq [8]byte
	binary.BigEndian.PutUint64(sq[:], seq)
	aad = append(aad, sq[:]...)
	return append(aad, dir)
}

// gcmFor builds the AES-GCM AEAD for one direction key.
func gcmFor(key []byte) (cipher.AEAD, error) {
	if len(key) != 32 {
		return nil, fmt.Errorf("%w: aes-256 key is %d bytes, want 32", ErrNilKey, len(key))
	}
	block, err := aes.NewCipher(key)
	if err != nil {
		return nil, fmt.Errorf("create cipher: %w", err)
	}
	gcm, err := cipher.NewGCM(block)
	if err != nil {
		return nil, fmt.Errorf("create gcm: %w", err)
	}
	return gcm, nil
}

// SealHello seals a hello payload for exactly one (channel, seq, dir).
//
// Wire form: [12B nonce][ct‖tag], with the nonce random per frame. The AAD is
// not transmitted — it is reconstructed by the receiver from its own connection
// state, which is what makes the channel un-forgeable by the sender's frame.
func SealHello(k *Keys, channelID uint32, seq uint64, dir byte, plaintext []byte) ([]byte, error) {
	key, err := k.DirectionKey(dir)
	if err != nil {
		return nil, err
	}
	gcm, err := gcmFor(key)
	if err != nil {
		return nil, err
	}
	nonce := make([]byte, nonceSize)
	if _, err := io.ReadFull(rand.Reader, nonce); err != nil {
		return nil, fmt.Errorf("generate nonce: %w", err)
	}
	out := gcm.Seal(nil, nonce, plaintext, HelloAAD(channelID, seq, dir))
	frame := make([]byte, 0, nonceSize+len(out))
	frame = append(frame, nonce...)
	return append(frame, out...), nil
}

// OpenHello authenticates and decrypts a sealed hello received on channelID at
// seq for direction dir.
//
// channelID is supplied by the receiver from the live socket — the frame does
// not carry it, so a frame captured on another channel cannot name the channel
// it wants to be opened on.
func OpenHello(k *Keys, channelID uint32, seq uint64, dir byte, frame []byte) ([]byte, error) {
	key, err := k.DirectionKey(dir)
	if err != nil {
		return nil, err
	}
	gcm, err := gcmFor(key)
	if err != nil {
		return nil, err
	}
	if len(frame) < nonceSize+tagSize {
		return nil, fmt.Errorf("%w: frame is %d bytes, need at least %d",
			ErrSealedHelloRejected, len(frame), nonceSize+tagSize)
	}
	nonce := frame[:nonceSize]
	body := frame[nonceSize:]
	plain, err := gcm.Open(nil, nonce, body, HelloAAD(channelID, seq, dir))
	if err != nil {
		// Do not leak which of (key, channel, seq, dir, ciphertext) was wrong.
		return nil, fmt.Errorf("%w: channel %d seq %d dir %d: %v",
			ErrSealedHelloRejected, channelID, seq, dir, err)
	}
	return plain, nil
}

// SeqLedger is the per-(channel, direction) monotone seq state of §11 E5. One
// ledger per live channel; a replayed frame on the SAME channel is named here,
// because its AAD is valid and the cipher cannot tell first from second.
type SeqLedger struct {
	channelID uint32
	next      map[byte]uint64 // dir -> expected next seq
	consumed  map[byte]uint64 // dir -> last consumed seq
}

// NewSeqLedger starts a ledger for one channel. seq values begin at 1.
func NewSeqLedger(channelID uint32) *SeqLedger {
	return &SeqLedger{
		channelID: channelID,
		next:      map[byte]uint64{DirC2S: 1, DirS2C: 1},
		consumed:  map[byte]uint64{},
	}
}

// Check is the pre-open gate: it refuses a seq that is not the exact next value
// for this direction, distinguishing replay from gap.
func (l *SeqLedger) Check(dir byte, seq uint64) error {
	want, ok := l.next[dir]
	if !ok {
		return fmt.Errorf("%w: unknown direction %d", ErrNilKey, dir)
	}
	switch {
	case seq < want:
		return fmt.Errorf("%w: channel %d dir %d saw seq %d, already consumed %d",
			ErrSeqReplay, l.channelID, dir, seq, l.consumed[dir])
	case seq > want:
		return fmt.Errorf("%w: channel %d dir %d expected %d, got %d",
			ErrSeqGap, l.channelID, dir, want, seq)
	}
	return nil
}

// Commit advances the ledger after a frame authenticated. Split from Check so a
// frame that fails to open does not consume its seq — otherwise a forged frame
// with seq n+1 would wedge the channel by burning n+1.
func (l *SeqLedger) Commit(dir byte, seq uint64) {
	l.consumed[dir] = seq
	l.next[dir] = seq + 1
}

// OpenSealed is the receiver's whole path: ledger check, then authenticate and
// decrypt, then commit. A frame that does not authenticate never advances seq.
func (l *SeqLedger) OpenSealed(k *Keys, dir byte, seq uint64, frame []byte) ([]byte, error) {
	if err := l.Check(dir, seq); err != nil {
		return nil, err
	}
	plain, err := OpenHello(k, l.channelID, seq, dir, frame)
	if err != nil {
		return nil, err
	}
	l.Commit(dir, seq)
	return plain, nil
}
