package session

// P31-56 — L3 payload sealing: the AEAD that binds an agent's PAYLOAD to
// (agent, channel, direction, origin, seq), implemented to the closed design in
// P31-12D.
//
// WHY THIS FILE EXISTS. internal/crypto/e2e.go:33 NewE2E derives its key as
// sha256(token) — one key for the whole fleet, no AAD, no sequence. Every
// payload on the wire is therefore sealed under a single token-derived key, and
// a relay holding the operator token can decrypt AND replay everything by
// construction. L2 (sealed.go) fixed the HANDSHAKE; nothing fixed the payloads.
// This is that fix.
//
// WHAT CHANGED, in one line: the key stops being the token and becomes the
// per-session X25519 secret the L2 handshake already computed, re-expanded
// under a ROLE label; and the frame stops being context-free and becomes bound
// to the receiver's own view of (agent, channel, dir, origin, seq).
//
// THREE KEYS, NOT TWO (P31-12D §1.2). `dir` in the AAD already stops
// reflection. What `dir` cannot stop is a relay ORIGINATING a server-ward-
// looking frame agent-ward: without a separate label it would have to hold
// k_s2c_agent to seal its own pongs and errors, and holding that key lets it
// mint frames indistinguishable from the server's. With k_s2c_relay it can mint
// frames that authenticate as RELAY-ORIGINATED and nothing else — a strictly
// weaker claim, and one it already has by owning the socket. Grade of the
// containment: a hostile relay can impersonate a relay to the agent; it can
// never impersonate the server, and impersonating the server is what would let
// it issue commands.
//
// There is deliberately NO k_c2s_relay. The relay authors no agent→server
// channel payloads: its control plane rides chanID 0 (internal/relay/mux.go
// MakeControlFrame) and is L1's business. An unused key with no consumer reads
// as wiring to a reviewer, so it is not derived at all.
//
// THE AAD IS NEVER TRANSMITTED. It is reconstructed by the receiver from its own
// state, which is what makes channel_id and origin un-forgeable by the frame
// rather than by a comparison a later edit could delete (sealed.go:14-18).

import (
	"crypto/rand"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
)

const (
	// l3Domain is L3's own domain separator. Third domain, third label — it is
	// NOT sealedDomain and NOT l2Domain, and p3156 cells assert the distinction
	// (the p3112_l1_test.go:339 pattern).
	l3Domain = "probe/l3/agent-payload/v1"

	// L3Origin* is the closed set of frame authors. `dir` says which way the
	// frame travels; `origin` says who wrote it. Both are needed: a relay→agent
	// frame and a server→agent frame travel the same direction.
	L3OriginServer byte = 1
	L3OriginRelay  byte = 2
	L3OriginAgent  byte = 3

	// l3FixedLen is the AAD width excluding the variable agent id: domain(25) +
	// u16 len(2) + channel(4) + dir(1) + origin(1) + seq(8).
	l3FixedLen = len(l3Domain) + 2 + 4 + 1 + 1 + 8

	// L3KeyLen is AES-256's key width; every role key is this long.
	L3KeyLen = 32

	// l3SeqLen is the cleartext seq prefix. See the DEVIATION note above
	// L3Overhead: the design's §2.2 budget of 28 bytes cannot coexist with
	// §3.2's ledger, which is defined on an OBSERVED seq.
	l3SeqLen = 8
	// L3Overhead is the per-frame wire overhead: seq(8) + nonce(12) + tag(16).
	L3Overhead = l3SeqLen + nonceSize + tagSize
)

// Role labels. Each label is spelled EXACTLY once, here, and DeriveRoleKeys is
// the only caller. The design fixes these strings; a call site assembling one
// from parts is the drift this constant set exists to prevent.
const (
	L3LabelC2SAgent  = l3Domain + " c2s agent"
	L3LabelS2CServer = l3Domain + " s2c server"
	L3LabelS2CRelay  = l3Domain + " s2c relay"
)

var (
	// ErrL3Rejected reports a payload frame that did not authenticate under
	// (key, agent, channel, dir, origin, seq). One error for every cause —
	// wrong key, wrong channel, tampered ciphertext, reflected frame — because
	// telling them apart to a peer is an oracle (sealed.go:56-60 precedent).
	ErrL3Rejected = errors.New("session: l3 payload did not authenticate")
	// ErrL3TooLarge reports a frame past the AEAD's practical bulk limit. It is
	// REFUSED rather than passed through unsealed: a silent plaintext carve-out
	// for big frames is the single most exploitable hole available (P31-12D
	// D-L3-09). The fix for large transfers is a STREAM mode, not a hole.
	ErrL3TooLarge = errors.New("session: l3 payload exceeds the sealed frame limit")
)

// L3MaxPayload is the plaintext budget one sealed frame may carry. AES-GCM's
// own limit is far higher; this is the operational ceiling that keeps a single
// frame inside one WebSocket message with headroom, and its purpose is to make
// the oversize path a REFUSAL with a named code instead of an unbounded
// allocation.
const L3MaxPayload = 8 << 20 // 8 MiB

// L3RoleKeys is one session's three payload keys. The field names carry the
// role, so a caller cannot pick a key without naming which principal it is
// claiming to be.
type L3RoleKeys struct {
	kdfName  string
	c2sAgent []byte // agent-originated, agent → server
	s2cAgent []byte // server-originated, server → agent
	s2cRelay []byte // relay-originated, relay → agent
}

// KDFName reports which KDF produced these keys, for an audit row or a log line
// (never key material).
func (k *L3RoleKeys) KDFName() string { return k.kdfName }

// AgentKey returns the agent-originated key (dir=DirC2S). Copy, not the
// internal slice: a caller that could write into a key could seal as another
// principal.
func (k *L3RoleKeys) AgentKey() []byte { return append([]byte(nil), k.c2sAgent...) }

// ServerKey returns the server-originated key (dir=DirS2C, origin=server).
func (k *L3RoleKeys) ServerKey() []byte { return append([]byte(nil), k.s2cAgent...) }

// RelayKey returns the relay-originated key (dir=DirS2C, origin=relay).
func (k *L3RoleKeys) RelayKey() []byte { return append([]byte(nil), k.s2cRelay...) }

// DeriveRoleKeys is the L3 key schedule: the SAME X25519 secret and salt the L2
// handshake already computed (P31-12D §1.2), re-expanded under three role
// labels. No new key exchange, no new secret — a second exchange would double
// handshake cost for zero new secrecy, because the existing secret is already
// relay-blind (the relay holds neither ephemeral private key).
func DeriveRoleKeys(k KDF, shared, salt []byte, t Transcript) (*L3RoleKeys, error) {
	c2s, err := DeriveRoleKey(k, shared, salt, t, L3LabelC2SAgent)
	if err != nil {
		return nil, err
	}
	s2c, err := DeriveRoleKey(k, shared, salt, t, L3LabelS2CServer)
	if err != nil {
		return nil, err
	}
	rly, err := DeriveRoleKey(k, shared, salt, t, L3LabelS2CRelay)
	if err != nil {
		return nil, err
	}
	return &L3RoleKeys{kdfName: k.Name(), c2sAgent: c2s, s2cAgent: s2c, s2cRelay: rly}, nil
}

// L3AAD builds the authenticated context of one payload frame, exactly per
// P31-12D §2.1:
//
//	"probe/l3/agent-payload/v1"           // 25 bytes, literal
//	‖ agent_id (u16 BE len ‖ UTF-8)        // 2 + L, 1 ≤ L ≤ idMaxLen
//	‖ channel_id (u32 BE)                  // the RECEIVER's own channel id
//	‖ dir (u8)                             // DirC2S=1 / DirS2C=2
//	‖ origin (u8)                          // L3OriginServer/Relay/Agent
//	‖ seq (u64 BE)                         // per-(agent, channel, dir), starts at 1
//
// Total 41+L bytes. Field order is fixed and only agent_id is length-prefixed,
// because only agent_id is variable width. The u16 prefix is load-bearing:
// without it agent_id="a" on channel 0x62 and agent_id="ab" on channel
// 0x00000062 collide in the hash — the same ambiguity T solved the same way.
//
// An empty or oversized agent id is refused rather than encoded: the receiver
// never transmits the AAD, so a frame whose id could not have come from a
// session record is not a frame this function should produce a context for.
func L3AAD(agentID string, channelID uint32, seq uint64, dir, origin byte) ([]byte, error) {
	if agentID == "" {
		return nil, fmt.Errorf("%w: agent_id is empty", ErrTranscriptField)
	}
	if len(agentID) > idMaxLen {
		return nil, fmt.Errorf("%w: agent_id is %d bytes, max %d",
			ErrTranscriptField, len(agentID), idMaxLen)
	}
	if dir != DirC2S && dir != DirS2C {
		return nil, fmt.Errorf("%w: unknown direction %d", ErrNilKey, dir)
	}
	switch origin {
	case L3OriginServer, L3OriginRelay, L3OriginAgent:
	default:
		return nil, fmt.Errorf("%w: unknown origin %d", ErrNilKey, origin)
	}

	aad := make([]byte, 0, l3FixedLen+len(agentID))
	aad = append(aad, l3Domain...)
	var prefix [2]byte
	binary.BigEndian.PutUint16(prefix[:], uint16(len(agentID)))
	aad = append(aad, prefix[:]...)
	aad = append(aad, agentID...)
	var ch [4]byte
	binary.BigEndian.PutUint32(ch[:], channelID)
	aad = append(aad, ch[:]...)
	aad = append(aad, dir, origin)
	var sq [8]byte
	binary.BigEndian.PutUint64(sq[:], seq)
	return append(aad, sq[:]...), nil
}

// SealL3 seals one payload under (key, agent, channel, dir, origin, seq).
//
// Wire form: [8B seq BE][12B nonce][ct‖16B tag] — 36 bytes of overhead, and see
// the DEVIATION note on the seq prefix below. The AAD itself is not
// transmitted.
func SealL3(key []byte, agentID string, channelID uint32, seq uint64, dir, origin byte, plaintext []byte) ([]byte, error) {
	if len(plaintext) > L3MaxPayload {
		return nil, fmt.Errorf("%w: %d bytes, max %d", ErrL3TooLarge, len(plaintext), L3MaxPayload)
	}
	aad, err := L3AAD(agentID, channelID, seq, dir, origin)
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
	out := gcm.Seal(nil, nonce, plaintext, aad)
	frame := make([]byte, 0, L3Overhead+len(plaintext))
	var sq [l3SeqLen]byte
	binary.BigEndian.PutUint64(sq[:], seq)
	frame = append(frame, sq[:]...)
	frame = append(frame, nonce...)
	return append(frame, out...), nil
}

// L3FrameSeq reads the cleartext seq a frame declares, WITHOUT authenticating
// it. The value is untrusted until OpenL3 succeeds — it is read only so the
// ledger can answer "replay, gap, or next" and so a local audit line can name
// what was OBSERVED. The AAD binds the seq, so a frame that lies about its seq
// cannot also authenticate under it.
func L3FrameSeq(frame []byte) (uint64, error) {
	if len(frame) < L3Overhead {
		return 0, fmt.Errorf("%w: frame is %d bytes, need at least %d",
			ErrL3Rejected, len(frame), L3Overhead)
	}
	return binary.BigEndian.Uint64(frame[:l3SeqLen]), nil
}

// OpenL3 authenticates and decrypts one payload frame.
//
// agentID, channelID, dir and origin come from the RECEIVER's own state (the
// session record and the socket), never from the frame — that is what makes
// them unforgeable. seq is the value the ledger has already checked; a frame
// whose own prefix disagrees with it is refused rather than opened, so a
// mismatched pair can never produce a plaintext under the wrong context.
func OpenL3(key []byte, agentID string, channelID uint32, seq uint64, dir, origin byte, frame []byte) ([]byte, error) {
	aad, err := L3AAD(agentID, channelID, seq, dir, origin)
	if err != nil {
		return nil, err
	}
	gcm, err := gcmFor(key)
	if err != nil {
		return nil, err
	}
	if len(frame) < L3Overhead {
		return nil, fmt.Errorf("%w: frame is %d bytes, need at least %d",
			ErrL3Rejected, len(frame), L3Overhead)
	}
	if got := binary.BigEndian.Uint64(frame[:l3SeqLen]); got != seq {
		return nil, fmt.Errorf("%w: agent %q channel %d frame declares seq %d, ledger checked %d",
			ErrL3Rejected, agentID, channelID, got, seq)
	}
	body := frame[l3SeqLen:]
	plain, err := gcm.Open(nil, body[:nonceSize], body[nonceSize:], aad)
	if err != nil {
		// Do not leak which of (key, agent, channel, dir, origin, seq,
		// ciphertext) was wrong.
		return nil, fmt.Errorf("%w: agent %q channel %d dir %d origin %d seq %d: %v",
			ErrL3Rejected, agentID, channelID, dir, origin, seq, err)
	}
	return plain, nil
}

// L3Ledger is SeqLedger WITH the agent id in its errors. It embeds the existing
// type rather than forking it: the semantics required by P31-12D §3.2 are
// exactly SeqLedger's (exactly-next, replay distinguished from gap, Commit
// separate from Check), and a second implementation would drift from the one
// P31-06 already tests.
//
// The wrapper exists for ONE reason, and it is an operator reason: on a server
// a channel id alone is ambiguous across links, so a replay log line that named
// only "channel 7" would not say whose channel 7 was attacked.
type L3Ledger struct {
	*SeqLedger
	agentID string
}

// NewL3Ledger starts a ledger for one (agent, channel). seq values begin at 1
// for each direction.
func NewL3Ledger(agentID string, channelID uint32) *L3Ledger {
	return &L3Ledger{SeqLedger: NewSeqLedger(channelID), agentID: agentID}
}

// AgentID reports which agent this ledger's errors name.
func (l *L3Ledger) AgentID() string { return l.agentID }

// NextExpected reports the seq this ledger will accept next for dir. It is
// exported for one reason: a replay/gap audit line must name the EXPECTED value
// as well as the observed one, and the caller that writes that line is in
// another package.
func (l *L3Ledger) NextExpected(dir byte) uint64 {
	want, ok := l.SeqLedger.next[dir]
	if !ok {
		return 0
	}
	return want
}

// Check is SeqLedger.Check with the agent id added to the message. errors.Is
// still classifies ErrSeqReplay / ErrSeqGap: the wrapped error is the same
// sentinel, so no caller needs to know this wrapper exists to handle a replay.
func (l *L3Ledger) Check(dir byte, seq uint64) error {
	err := l.SeqLedger.Check(dir, seq)
	if err == nil {
		return nil
	}
	return fmt.Errorf("l3 agent %q: %w", l.agentID, err)
}

// OpenSealedL3 is the receiver's whole path: ledger check, authenticate and
// decrypt, then commit. A frame that does not authenticate never advances seq —
// otherwise a forged frame at seq n+1 would wedge the channel by burning n+1
// (the sealed.go:256-261 rule, kept as a requirement rather than a nicety).
func (l *L3Ledger) OpenSealedL3(key []byte, dir, origin byte, seq uint64, frame []byte) ([]byte, error) {
	if err := l.Check(dir, seq); err != nil {
		return nil, err
	}
	plain, err := OpenL3(key, l.agentID, l.SeqLedger.channelID, seq, dir, origin, frame)
	if err != nil {
		return nil, err
	}
	l.Commit(dir, seq)
	return plain, nil
}

// L3Verdict classifies an inbound L3 frame's disposition, so a caller cannot
// invent a third answer. There is no "try the other key" member and there is no
// "pass it through" member: those are the two failures this unit exists to make
// structurally impossible (P31-12D §4.2 mechanisms 2 and 3).
type L3Verdict int

const (
	// L3Open means the frame authenticated; the plaintext is returned.
	L3Open L3Verdict = iota
	// L3RejectFrame means the frame did not authenticate. The frame is dropped;
	// the link survives (a single forged frame is not evidence the peer is
	// desynced).
	L3RejectFrame
	// L3FailLink means the seq was reused or skipped. Both mean an injector or
	// a desynced pair, and continuing leaves the ledger permanently wrong, so
	// every later honest frame would be refused too — the link would be dead
	// while still counting bytes. Close the socket, log locally, write NOTHING
	// diagnostic to the peer.
	L3FailLink
)

// ClassifyL3 maps an L3 error onto the three dispositions. Only the two ledger
// faults escalate to the link; everything else is a frame.
func ClassifyL3(err error) L3Verdict {
	switch {
	case err == nil:
		return L3Open
	case errors.Is(err, ErrSeqReplay), errors.Is(err, ErrSeqGap):
		return L3FailLink
	default:
		return L3RejectFrame
	}
}
