package server

// P31-128 §4 / P31-132 §4 — THE CELLS FOR THE CORRECTED AGENT-WARD TABLE.
//
// Each cell names the ROW it measures and the MUTANT that reds it. The two
// mutants are the two blocking defects P31-130 measured on the ORIGINAL table:
//
//	M-B1  "no row authors nothing": a peer with no live record receives no
//	      frame at all. Under the old B2 row this was the whole shipped-default
//	      direct population (--agent-sec unset → off → no L3 record is ever
//	      created), measured at 56c0bc5 as `l3Record=false messageType=1` and
//	      under the old table as `row B2 — authoring nothing` + i/o timeout.
//	      C5 is the cell that reds.
//
//	M-B2  "presence, not liveness": the L3 arm is selected on `l3Session(key)
//	      != nil` instead of `l3SessionLiveFor(key, transport)`. A record filed
//	      for an id whose transport is gone is then treated as this peer's own,
//	      and the frame is sealed under keys the peer never had. C4 and C6 red.
//
// Both are re-introduced as source mutants and run in the artefact; a cell that
// only compiles against the new code would be a compile error wearing a RED's
// clothes (P31-71's discipline), which is why the mutations are behavioural.

import (
	"encoding/json"
	"sync"
	"testing"

	"github.com/falke-ai-circuit/probe/internal/crypto"
	"github.com/falke-ai-circuit/probe/internal/protocol"
	"github.com/falke-ai-circuit/probe/internal/session"
	"github.com/gorilla/websocket"
)

// p3128Sink captures what the writer delivered, and at which arm.
type p3128Sink struct {
	mu      sync.Mutex
	msgType int
	payload []byte
	calls   int
}

func (k *p3128Sink) deliver(mt int, payload []byte) error {
	k.mu.Lock()
	defer k.mu.Unlock()
	k.calls++
	k.msgType = mt
	k.payload = payload
	return nil
}

func (k *p3128Sink) wrote() bool {
	k.mu.Lock()
	defer k.mu.Unlock()
	return k.calls > 0
}

// p3128Refusal is the envelope every cell writes — a refusal, because that is
// the frame class the whole unit is about.
func p3128Refusal() protocol.Envelope {
	return protocol.Envelope{
		Type:  "error",
		Error: &protocol.ErrorInfo{Code: RefusalAgentRevoked, Message: "p3128 refusal"},
	}
}

// p3128Server builds a server with the posture set and an optional L3 record
// installed under agentID, owned by owner.
func p3128Server(t *testing.T, posture bool, agentID string, owner Conn) *Server {
	t.Helper()
	srv := NewServer("", "test-token", t.TempDir()+"/registry.json")
	srv.SetE2E("test-token", posture)
	if agentID != "" {
		srv.recordL3Session(agentID, p3156Keys(t), 0, "", owner)
	}
	return srv
}

// C1 — R1/R2: a peer that has proved no key is answered in PLAINTEXT, carrying
// the true code. This is the E2E_KEY_REQUIRED row: sealing it would hand a
// client with no key "message authentication failed" instead of the code that
// says what to change.
//
// MUTANT that reds it: seal every refusal under the posture key whenever the
// posture is active (the pre-P31-122 behaviour, `encryptAgentFrame`
// unconditionally).
func TestP3128_KeylessPeerGetsPlaintextArm(t *testing.T) {
	srv := p3128Server(t, true, "", nil)
	sink := &p3128Sink{}
	arm, err := srv.sealAgentWard(unreadPeer{}, p3128Refusal(), sink.deliver)
	if err != nil {
		t.Fatalf("unreadPeer: unexpected error: %v", err)
	}
	if arm != agentWardArmPlaintext {
		t.Fatalf("arm = %s, want plaintext — a peer holding no key must receive the readable code, not a seal it cannot open", arm)
	}
	if sink.msgType != websocket.TextMessage {
		t.Fatalf("message type = %d, want TextMessage (%d)", sink.msgType, websocket.TextMessage)
	}
	var env protocol.Envelope
	if jerr := json.Unmarshal(sink.payload, &env); jerr != nil {
		t.Fatalf("plaintext refusal is not an envelope: %v (%q)", jerr, sink.payload)
	}
	if env.Error == nil || env.Error.Code != RefusalAgentRevoked {
		t.Fatalf("plaintext code = %+v, want %s", env.Error, RefusalAgentRevoked)
	}
}

// C2 — R3/R6: a peer that demonstrably holds the posture key and has NO record
// is sealed under the FLEET key. Not L3 (it has no record to seal under), not
// plaintext (the posture is active and it proved the key).
//
// MUTANT that reds it: M-B1 — "a peer with no record authors nothing".
func TestP3128_ProvenPeerNoRecordGetsFleetArm(t *testing.T) {
	srv := p3128Server(t, true, "", nil)
	conn := &p3156Conn{}
	sink := &p3128Sink{}
	arm, err := srv.sealAgentWard(directPeer{agentID: "p3128-fleet", transport: conn, proven: true}, p3128Refusal(), sink.deliver)
	if err != nil {
		t.Fatalf("proven peer: unexpected error: %v", err)
	}
	if arm != agentWardArmFleet {
		t.Fatalf("arm = %s, want fleet — a peer that proved the posture key and holds no record is sealed under that key", arm)
	}
	if !sink.wrote() {
		t.Fatalf("NO FRAME AUTHORED for a proven peer with no record — this is M-B1, and on the direct leg it is silence")
	}
	mgr := crypto.NewManager("test-token", true)
	plain, derr := mgr.Decrypt(sink.payload)
	if derr != nil {
		t.Fatalf("the fleet arm did not seal under the fleet key: %v", derr)
	}
	var env protocol.Envelope
	if jerr := json.Unmarshal(plain, &env); jerr != nil || env.Error == nil {
		t.Fatalf("fleet-sealed frame is not a refusal envelope: %v (%q)", jerr, plain)
	}
}

// C3 — R10: a peer whose record IS backed by its own transport is sealed under
// that record, at an allocated seq. The only arm that allocates.
//
// MUTANT that reds it: drop the L3 arm entirely (every peer → fleet), which is
// the P31-122S F1 defect: a fleet-sealed frame read by an L3-first peer is a
// seq fault that kills the link.
func TestP3128_LiveRecordPeerGetsL3Arm(t *testing.T) {
	conn := &p3156Conn{}
	srv := p3128Server(t, true, "p3128-live", conn)
	sink := &p3128Sink{}
	arm, err := srv.sealAgentWard(directPeer{agentID: "p3128-live", transport: conn, proven: true}, p3128Refusal(), sink.deliver)
	if err != nil {
		t.Fatalf("live record peer: unexpected error: %v", err)
	}
	if arm != agentWardArmL3 {
		t.Fatalf("arm = %s, want l3 — this peer's record is the one it negotiated", arm)
	}
	seq, serr := session.L3FrameSeq(sink.payload)
	if serr != nil {
		t.Fatalf("the L3 arm produced a non-L3 frame: %v", serr)
	}
	if seq != 1 {
		t.Fatalf("seq = %d, want 1 — the exactly-next ledger admits nothing else on a fresh record", seq)
	}
	rec := srv.l3Session("p3128-live")
	plain, oerr := session.OpenL3(rec.keys.ServerKey(), rec.aadID, rec.channelID, seq,
		session.DirS2C, session.L3OriginServer, sink.payload)
	if oerr != nil {
		t.Fatalf("the L3 arm's frame does not open under the record: %v", oerr)
	}
	var env protocol.Envelope
	if json.Unmarshal(plain, &env) != nil || env.Error == nil {
		t.Fatalf("opened frame is not a refusal envelope: %q", plain)
	}
}

// C4 — R6/R9, the B2 REGRESSION. A record EXISTS under this peer's key but its
// transport is not this peer's: the bytes must be sealed under the FLEET key it
// actually holds, never under a record it has no keys for.
//
// At 56c0bc5 this exact peer got the fleet key (`writeForwardRefusal(…, true)` →
// encryptAgentFrame) and could read it. Under the ORIGINAL table's "presence,
// not liveness" row it got a record it never saw a key for; P31-130 measured it
// as "no refusal reached it" and `TestP31122_RefusalSealsUnderActivePosture`
// going RED.
//
// MUTANT that reds it: M-B2 — select the L3 arm on l3Session(key).
func TestP3128_StaleRecordPeerGetsFleetNotRecord(t *testing.T) {
	gone := &p3156Conn{}    // the transport that negotiated the record, now dead
	arrival := &p3156Conn{} // the peer standing here now
	srv := p3128Server(t, true, "p3128-stale", gone)

	sink := &p3128Sink{}
	arm, err := srv.sealAgentWard(directPeer{agentID: "p3128-stale", transport: arrival, proven: true}, p3128Refusal(), sink.deliver)
	if err != nil {
		t.Fatalf("stale-record peer: unexpected error: %v", err)
	}
	if arm == agentWardArmL3 {
		t.Fatalf("arm = l3 for a record this peer's transport never negotiated — M-B2: the refusal is sealed under keys this arrival has never held, so it cannot open the answer to its own refusal")
	}
	if arm != agentWardArmFleet {
		t.Fatalf("arm = %s, want fleet — a proven peer holding a foreign record is sealed under the posture key it holds", arm)
	}
	// The distinguishing fact is not "does it look L3-framed" — any AES-GCM
	// ciphertext's first eight bytes parse as an 8-byte BE seq. It is whether
	// the bytes OPEN under the record this peer does not own. Under M-B2 they
	// do, and the peer is handed an answer sealed for someone else.
	rec := srv.l3Session("p3128-stale")
	if rec == nil {
		t.Fatalf("FIXTURE: the stale record is gone — this cell needs a record whose transport is not the arrival")
	}
	if _, oerr := session.OpenL3(rec.keys.ServerKey(), rec.aadID, rec.channelID, 1,
		session.DirS2C, session.L3OriginServer, sink.payload); oerr == nil {
		t.Fatalf("the refusal OPENED under the foreign record's key — M-B2: this frame is sealed for a transport the peer no longer has, not for the peer standing here")
	}
	mgr := crypto.NewManager("test-token", true)
	if _, derr := mgr.Decrypt(sink.payload); derr != nil {
		t.Fatalf("the fleet arm's frame does not open under the fleet key: %v", derr)
	}
}

// C5 — R3 on the SHIPPED DEFAULT, the B1 regression. --agent-sec unset → off
// (DefaultAgentSec = AgentSecOff), so NO L3 record is ever created on a direct
// leg; the posture is active by default. Every such peer must get the FLEET
// arm. The original table sent them to "author nothing", which on the direct
// leg is silence: P31-130 measured `l3Record=false, messageType=1 delivered` at
// 56c0bc5, and `row B2 (no record under "p3130-probe") — authoring nothing`
// plus an i/o timeout under the old row.
//
// This cell is the DEFAULT POSTURE as shipped, not a hand-set dual posture: the
// server is built exactly as NewServer builds it and the posture is read back
// to prove it.
//
// MUTANT that reds it: M-B1.
func TestP3128_ShippedDefaultDirectPeerGetsFleetArm(t *testing.T) {
	srv := NewServer("", "test-token", t.TempDir()+"/registry.json")
	if got := srv.AgentSecPosture(); got != AgentSecOff {
		t.Fatalf("FIXTURE: shipped default agent-sec posture = %q, want %q — this cell measures the shipped default", got, AgentSecOff)
	}
	srv.SetE2E("test-token", true) // the shipped default for E2E

	conn := &p3156Conn{}
	sink := &p3128Sink{}
	arm, err := srv.sealAgentWard(directPeerFor("p3128-shipped", conn), p3128Refusal(), sink.deliver)
	if err != nil {
		t.Fatalf("shipped-default direct peer: unexpected error: %v", err)
	}
	if srv.l3Session("p3128-shipped") != nil {
		t.Fatalf("FIXTURE: a record exists under the shipped default — agent-sec is off, so no handshake ever installs one")
	}
	if !sink.wrote() {
		t.Fatalf("NO FRAME AUTHORED for a shipped-default direct peer (agent-sec=%q, l3Record=false) — this is M-B1: the B1 defect, where every agent-ward frame on the direct leg is silence",
			srv.AgentSecPosture())
	}
	if arm != agentWardArmFleet {
		t.Fatalf("arm = %s, want fleet — a proven direct peer with no record is sealed under the posture key", arm)
	}
	mgr := crypto.NewManager("test-token", true)
	if _, derr := mgr.Decrypt(sink.payload); derr != nil {
		t.Fatalf("the shipped-default refusal does not open under the fleet key: %v", derr)
	}
}

// C6 — R6, the B2 regression stated from the other side: "a peer whose record
// is not its OWN live record must be sealed under the fleet key it holds, never
// under a record it never had a key for". C4 proves the arm; this cell proves
// it on the RELAYED transport, where the record's owner token is the
// *virtualConn and the peer facts come from the channel rather than a struct.
//
// It also pins the mapping that makes the relayed leg answerable at all:
// vc.composedID() is the record key, vc IS the owner token.
//
// MUTANT that reds it: M-B2 (presence instead of liveness).
func TestP3128_ForeignRecordPeerGetsFleetNotRecord(t *testing.T) {
	srv := p3128Server(t, true, "", nil)
	sess := &relaySession{relayID: "p3128-link"}
	foreign := &virtualConn{channelID: 7, session: sess}  // negotiated the record
	standing := &virtualConn{channelID: 8, session: sess} // the peer here now
	const composed = "relay/p3128-link/p3128-name"

	// The record exists under the composed id, owned by `foreign`.
	srv.recordL3Session(composed, p3156Keys(t), 0, "p3128-name", foreign)
	standing.secComposed = composed
	standing.noteSealedTraffic() // it demonstrably seals

	sink := &p3128Sink{}
	arm, err := srv.sealAgentWard(standing, p3128Refusal(), sink.deliver)
	if err != nil {
		t.Fatalf("foreign-record relayed peer: unexpected error: %v", err)
	}
	if arm == agentWardArmL3 {
		t.Fatalf("arm = l3 for a record owned by another channel on this link — M-B2: the peer opens L3 first and has no fleet fallback, so a frame under a record it does not own is unreadable")
	}
	if arm != agentWardArmFleet {
		t.Fatalf("arm = %s, want fleet (key=%q) — a channel that proved it seals and owns no record gets the posture key", arm, standing.composedID())
	}
	mgr := crypto.NewManager("test-token", true)
	if _, derr := mgr.Decrypt(sink.payload); derr != nil {
		t.Fatalf("the relayed fleet arm does not open under the fleet key: %v", derr)
	}
}
