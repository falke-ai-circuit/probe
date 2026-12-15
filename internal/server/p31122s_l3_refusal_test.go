package server

// P31-122S — THE REFUSAL MUST BE SEALED WITH THE KEY THE PEER IT ADDRESSES
// ACTUALLY HOLDS.
//
// P31-122R measured (live, relayed: p3122r_witness5.log) that the repair at
// 5766688 sealed the agent-ward refusal with encryptAgentFrame — the FLEET key,
// unconditionally — for a channel admitted on `composedID() != ""`. That
// predicate means the OPPOSITE of "can open a fleet frame": the channel
// completed a sealed handshake, so an L3 record exists and the peer opens L3
// FIRST with NO fleet fallback (internal/agent/agent.go openInboundFrame,
// pinned by TestP3167_NoFleetFallbackAfterRecord). The shipped bytes reached
// that agent, its L3FrameSeq read the AEAD header as a sequence number, the
// ledger called it a seq gap, and the agent TORE THE LINK DOWN before it
// selected a key — the refusal was the thing that killed the connection.
//
// THE CELLS, each named with the mutation it must red:
//
//	TestP31122S_RelayedL3LiveRefusalReadableAndLinkSurvives      (F1)
//	    agent → real relay → server, E2E ACTIVE **and** AgentSec dual, an L3
//	    payload record in force; revoke the channel; the AGENT'S OWN read path
//	    must yield the named code and its link must SURVIVE. This is the
//	    configuration the A3 rig cannot see (it sets E2EEnabled with no
//	    AgentSec, so composedID == "" and it takes the fleet arm by
//	    construction). Mutation: seal the refusal under the fleet key for a
//	    channel with a record → RED (seq fault, no policy line).
//
//	TestP31122S_KeylessRelayedPeerGetsPlaintextRefusal           (F2a)
//	    a peer that has PROVED no key gets no sealed frame — the evidence
//	    conjunct (`sealedTraffic`) as a PIN, observed through the agent's log.
//	    Mutation: weaken the conjunct to posture-only → RED (the keyless agent
//	    receives ciphertext it cannot open and never names the code).
//
//	TestP31122S_SealedRegistrationRefusalSealedUnderRecord       (F2b)
//	    the direct leg's call site (server_ws.go:329) where the code has just
//	    PROVED the peer cannot open under its L3 keys. Mutation: restore
//	    `peerSeals=true` at that site → RED. This cell corrupts a real agent's
//	    registration through a message-level proxy, so it exercises the
//	    PRODUCTION call site — a cell that passes peerSeals as a literal
//	    cannot see a wrong caller (p31122_seal_refusal_test.go:56-61).

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/falke-ai-circuit/probe/internal/agent"
	"github.com/falke-ai-circuit/probe/internal/protocol"
	"github.com/falke-ai-circuit/probe/internal/relay"
	"github.com/falke-ai-circuit/probe/internal/session"
	"github.com/gorilla/websocket"
)

const (
	p31122sPeerID = "p31122s-sealed-peer"
	p31122sMinter = "srv-p31122s"
)

// ---------------------------------------------------------------------------
// F1 — the L3-LIVE RELAYED configuration.
// ---------------------------------------------------------------------------

// TestP31122S_RelayedL3LiveRefusalReadableAndLinkSurvives is F1's acceptance
// cell, on the arm the review says no cell exercised.
//
// The rig is p3151StartRigWithPosture(p3151NegotiateE2E): a REAL agent through a
// REAL relay, E2E active on BOTH ends AND the sealed handshake completed, which
// p3151AssertNegotiated proves before this cell asserts anything (L3 record
// present under the composed id, aad = the bare name, payload_seal = v1, the
// agent itself says "sealed"). Without that premise the cell would silently
// measure the fleet arm — the exact confusion that made A3 pass at 5766688.
//
// The assertion is the AGENT'S OWN READ PATH, because "sealed on the wire" is
// only true if the party the code is about can open it:
//
//	(a) the code reached policyRefusalLine — the agent decrypted the frame;
//	(b) the link did NOT die: no `l3 link fault` / `seq gap` line. At 5766688
//	    the fleet-sealed frame produced exactly that, and the drop was the
//	    refusal's own doing.
func TestP31122S_RelayedL3LiveRefusalReadableAndLinkSurvives(t *testing.T) {
	logs := p3167CaptureLog(t)
	rig := p3151StartRigWithPosture(t, p3151Token, p3151NegotiateE2E)

	// WHICH ARM — printed, not assumed. These three facts are what decide the
	// key, and the review's witness line is the model for reporting them.
	secSession := rig.srv.l3Session(rig.composed)
	if secSession == nil {
		t.Fatalf("FIXTURE: no L3 record under %q, so this cell cannot exercise the L3 arm", rig.composed)
	}
	rig.srv.relayMu.RLock()
	rsess := rig.srv.relays[p3151RelayID]
	rig.srv.relayMu.RUnlock()
	if rsess == nil {
		t.Fatalf("FIXTURE: no relay session for %q", p3151RelayID)
	}
	var vc *virtualConn
	rsess.channelsMu.RLock()
	for _, c := range rsess.channels {
		if c.agentID == rig.composed {
			vc = c
		}
	}
	rsess.channelsMu.RUnlock()
	if vc == nil {
		t.Fatalf("FIXTURE: no live channel for %q on relay %q", rig.composed, p3151RelayID)
	}
	t.Logf("ARM UNDER TEST composedID=%q sealedTraffic=%v agentSecState=%q agentSec=%q e2eActive=%v l3Record=%v",
		vc.composedID(), vc.sealedTraffic(), rig.srv.AgentSecState(rig.composed),
		rig.a.SecState(), rig.srv.e2eMgr != nil && rig.srv.e2eMgr.IsActive(), secSession != nil)
	if vc.composedID() == "" {
		t.Fatalf("FIXTURE: composedID is empty — this rig took the fleet arm, which is the configuration the cell exists to NOT measure")
	}
	if !vc.sealedTraffic() {
		t.Fatalf("FIXTURE: the channel carries no sealed traffic, so it is not the peer the finding is about")
	}
	if rec := rig.srv.l3Session(vc.composedID()); rec == nil {
		t.Fatalf("FIXTURE: the composed id %q has no L3 record — the L3 arm would answer l3-no-record", vc.composedID())
	}

	// Revoke the LIVE channel. p3120Deny makes it durable and closeSessionsFor
	// is the teardown the POST /revoke handler calls (enrollment.go:961); both
	// are the production path, and calling the teardown directly is what the
	// review's own witness measured. Only /ws is mounted on this rig, so the
	// HTTP hop would answer 404 and prove nothing about the refusal.
	p3120Deny(t, rig.srv, p3151AgentName)
	if dropped := rig.srv.closeSessionsFor(p3151AgentName); dropped == 0 {
		t.Fatalf("FIXTURE: closeSessionsFor(%q) dropped no session — the live channel was not torn down, so no refusal was authored", p3151AgentName)
	}
	t.Logf("closeSessionsFor(%q) dropped the live relayed session", p3151AgentName)

	// P31-170: wait on the LINE policyRefusalLine emits, not on the bare code.
	// The code also appears in the server's own "channel N REFUSED: ..." log
	// line, which is written BEFORE the agent reads and classifies the frame —
	// so waiting for the code alone returned early and the assertion below read
	// a log the agent had not yet written. Same signal-ahead-of-state shape as
	// the armed cells in P31-168G.
	p2108WaitFor(t, 15*time.Second, "the agent's read path to reach policyRefusalLine with FORWARD_AGENT_REVOKED", func() bool {
		for _, line := range strings.Split(logs.String(), "\n") {
			if strings.Contains(line, RefusalAgentRevoked) && strings.Contains(line, "[policy] admission refused") {
				return true
			}
		}
		return false
	})
	if !strings.Contains(logs.String(), "[policy] admission refused") {
		t.Fatalf("the code reached the log but NOT through policyRefusalLine, so the agent could not classify the answer it got. log:\n%s", logs.String())
	}

	// (b) THE LINK SURVIVED. This is the half that fails at 5766688 and the
	// reason the unit exists: a frame the L3-first reader cannot open is not a
	// refusal, it is a seq fault that kills the connection.
	s := logs.String()
	for _, fatal := range []string{"l3 link fault", "seq gap on this channel", "failing the link"} {
		if strings.Contains(s, fatal) {
			t.Fatalf("the refusal KILLED THE LINK (%q in the agent's log) — the agent read the shipped bytes as an L3 frame, which is the 5766688 defect. log:\n%s", fatal, s)
		}
	}

	// The arm is reported by the server itself, so the evidence says WHICH key
	// produced the bytes rather than only that some bytes crossed.
	if !strings.Contains(s, "under the l3 key") {
		t.Fatalf("the server did not record sealing the refusal under the channel's L3 record — the arm is unproven even though the client happened to read it. log:\n%s", s)
	}

	for _, line := range strings.Split(s, "\n") {
		if strings.Contains(line, "[policy] admission refused") && strings.Contains(line, RefusalAgentRevoked) {
			t.Logf("F1 CLIENT LINE: %s", strings.TrimSpace(line))
			break
		}
	}
	t.Logf("F1: link survived, code delivered under the l3 key (composedID=%q)", vc.composedID())
}

// ---------------------------------------------------------------------------
// F2a — the evidence conjunct, as a PIN.
// ---------------------------------------------------------------------------

// TestP31122S_KeylessRelayedPeerGetsPlaintextRefusal pins the half of the
// decision that stops the fix from becoming a new wrong-key seal: a relayed
// peer that never demonstrated a key must receive a PLAINTEXT refusal.
//
// The rig is the posture floor: E2E ACTIVE on the server, a genuinely plaintext
// client (E2E off, no AgentSec) behind a real relay. Its channel carries no
// sealed traffic and no composed id, so the only thing that could justify
// sealing is the posture alone.
//
// MUTATION (run, quoted in the artefact): weaken the conjunct to posture-only —
// `if s.e2eMgr == nil || !s.e2eMgr.IsActive() { return nil }` and drop the
// sealedTraffic test — and this cell REDs: the keyless agent receives ciphertext
// it cannot open, DecodeEnvelope rejects it, and the code never reaches
// policyRefusalLine. That is the P31-121 C3b shape returning, which is exactly
// what the conjunct exists to prevent — and what M2 showed the suite could not
// see at 5766688.
func TestP31122S_KeylessRelayedPeerGetsPlaintextRefusal(t *testing.T) {
	logs := p3167CaptureLog(t)

	srv := NewServer("", p3151Token, t.TempDir()+"/registry.json")
	srv.mux = http.NewServeMux()
	srv.mux.HandleFunc("/ws", srv.handleWebSocket)
	srv.SetE2E(p3151Token, true) // posture ACTIVE — sealing is available
	if err := srv.SetAgentSec(AgentSecDual); err != nil {
		t.Fatalf("SetAgentSec(dual): %v", err)
	}
	ts := httptest.NewServer(srv.mux)
	t.Cleanup(func() {
		ts.Close()
		srv.registry.Stop()
		time.Sleep(250 * time.Millisecond)
	})

	relayAddr := p2108FreeAddr(t)
	r := relay.New(relay.Config{
		UpstreamURL:        "ws://" + strings.TrimPrefix(ts.URL, "http://") + "/ws",
		ListenAddr:         relayAddr,
		Token:              p3151Token,
		RelayID:            p3151RelayID,
		AllowAnyDownstream: true,
	})
	go func() { _ = r.Run() }()
	t.Cleanup(r.Stop)
	p2108WaitFor(t, 5*time.Second, "relay listening on "+relayAddr, func() bool {
		resp, err := http.Get("http://" + relayAddr + "/health")
		if err != nil {
			return false
		}
		_ = resp.Body.Close()
		return resp.StatusCode == http.StatusOK
	})

	// TRULY KEYLESS: E2E off, no AgentSec, no pin, no minter.
	a := agent.New(agent.Config{
		URL:        "ws://" + relayAddr + "/ws",
		Mode:       "outbound",
		Token:      p3151Token,
		Name:       p3151AgentName,
		StateDir:   t.TempDir(),
		E2EEnabled: false,
		BackoffMin: 200 * time.Millisecond,
		BackoffMax: 400 * time.Millisecond,
	})
	go func() { _ = a.Run() }()
	t.Cleanup(a.Stop)

	// The server refuses the silent downgrade; the agent must be able to READ
	// that answer. A sealed frame here is the new wrong-key seal.
	// P31-170: wait on the Line policyRefusalLine emits — the server's own
	// "REFUSED: E2E_KEY_REQUIRED" log carries the code first and is not the
	// state this cell asserts (see the identical guard in the sibling cell).
	p2108WaitFor(t, 20*time.Second, "the keyless agent's read path to reach policyRefusalLine with E2E_KEY_REQUIRED", func() bool {
		for _, line := range strings.Split(logs.String(), "\n") {
			if strings.Contains(line, "E2E_KEY_REQUIRED") && strings.Contains(line, "[policy] terminal refusal") {
				return true
			}
		}
		return false
	})
	s := logs.String()
	if !strings.Contains(s, "[policy] terminal refusal") {
		t.Fatalf("the keyless peer got a code but not through policyRefusalLine (terminal refusal class) — sealing a frame for a peer that holds no key makes the answer unreadable, which is the C3b shape. log:\n%s", s)
	}
	if strings.Contains(s, "refusal sealed for the agent under the") {
		t.Fatalf("the server SEALED a refusal for a channel with no key evidence — the evidence conjunct let a posture-only decision through. log:\n%s", s)
	}
	for _, line := range strings.Split(s, "\n") {
		if strings.Contains(line, "terminal refusal") && strings.Contains(line, "E2E_KEY_REQUIRED") {
			t.Logf("F2a CLIENT LINE: %s", strings.TrimSpace(line))
			break
		}
	}
}

// ---------------------------------------------------------------------------
// F2b — the PRODUCTION call site, driven by a peer that holds real keys.
// ---------------------------------------------------------------------------

// TestP31122S_SealedRegistrationRefusalSealedUnderRecord is F2b.
//
// THE CALL SITE is server_ws.go:322-345: a peer completed the sealed handshake,
// the server installed its L3 record, and the registration frame did not
// authenticate under those keys. The old code answered with
// writeForwardRefusal(…, true) — the FLEET key — for the one peer that
// provably opens L3 first (agent.go openInboundFrame, pinned by
// TestP3167_NoFleetFallbackAfterRecord). The peer reads that frame's AEAD
// header as a sequence number, calls it a seq gap, and dies: the refusal kills
// the connection it exists to inform.
//
// WHY A RAW PEER AND NOT internal/agent RUNNING. The cell has to present a
// frame that arrives as an L3 payload and fails to open — a real agent never
// produces one, and a proxy that corrupts agent bytes renegotiates under the
// same name with fresh keys, so the captured frame opens under NO live record
// (measured: the live record's outSeq stayed 0 while the tap held a seq-1
// frame from the previous attempt). A peer that handshakes, holds the derived
// keys, and sends a corrupted registration reaches this branch with the keys
// the record also holds, so the assertion measures the SEAL and nothing else.
//
// The assertion is the peer's own open path: the shipped bytes are an L3 frame
// at seq 1 that opens under the record's k_s2c into the named code. Under the
// fleet seal the same bytes are not an L3 frame at all — RED.
func TestP31122S_SealedRegistrationRefusalSealedUnderRecord(t *testing.T) {
	srv, ts, cleanup := p3110Server(t)
	defer cleanup()
	if err := srv.SetAgentSec(AgentSecDual); err != nil {
		t.Fatalf("SetAgentSec(dual): %v", err)
	}

	peer := p3110NewPeer(t, p31122sPeerID, p31122sMinter)
	if err := srv.SetAgentSecPin(peer.id, peer.ident.Pub); err != nil {
		t.Fatalf("pin K2 for %q: %v", peer.id, err)
	}

	conn := p3110Dial(t, ts)
	defer conn.Close()

	// The exchange completes, so the record is installed under peer.id with the
	// keys this peer derives — the precondition the branch depends on.
	_, keys := p3110Handshake(t, conn, peer, peer.ident)
	if keys == nil {
		t.Fatalf("FIXTURE: the exchange produced no L3 payload keys, so the call site cannot be reached")
	}
	rec := srv.l3Session(peer.id)
	if rec == nil {
		t.Fatalf("FIXTURE: no L3 record under %q after a completed handshake", peer.id)
	}

	// A registration that is an L3 payload and does NOT authenticate: seal it
	// under the peer's own k_c2s, then flip the AEAD tag's last byte. This is
	// precisely "the peer holds the keys the record names and the frame did not
	// open under them", with no second wire invented.
	res, _ := json.Marshal(protocol.AgentInfo{Name: peer.id, Version: "v-test", OS: "linux", Arch: "amd64"})
	plain, _ := json.Marshal(protocol.Envelope{ID: "reg-1", Type: "agent_info", Result: res})
	frame, err := session.SealL3(keys.AgentKey(), peer.id, 0, 1, session.DirC2S, session.L3OriginAgent, plain)
	if err != nil {
		t.Fatalf("seal the registration: %v", err)
	}
	frame[len(frame)-1] ^= 0xFF
	if err := conn.WriteMessage(websocket.BinaryMessage, frame); err != nil {
		t.Fatalf("send the corrupted registration: %v", err)
	}

	// THE SHIPPED BYTES, opened the way this peer would open them.
	conn.SetReadDeadline(time.Now().Add(10 * time.Second))
	mt, shipped, rerr := conn.ReadMessage()
	conn.SetReadDeadline(time.Time{})
	if rerr != nil {
		t.Fatalf("the refusal never reached the peer (%v) — the call site closed the socket with no named answer", rerr)
	}
	if mt != websocket.BinaryMessage {
		t.Fatalf("the refusal shipped as message type %d, not a sealed L3 frame — a peer with a live record has no fleet fallback, so a cleartext answer is unusable to it", mt)
	}
	if fleet := srv.e2eMgr; fleet != nil && fleet.IsActive() {
		if _, derr := fleet.Decrypt(shipped); derr == nil {
			t.Fatalf("the refusal shipped under the FLEET key for a peer that opens L3 first (%d bytes) — the F2b defect", len(shipped))
		}
	}
	p31122sAssertOpensUnderRecord(t, srv, peer.id, shipped)

	if p2104RegistryHas(srv, peer.id) {
		t.Fatalf("the refused peer registered as %q — the refusal created the identity it refused", peer.id)
	}
}

// p31122sAssertOpensUnderRecord reports WHICH key produced the shipped bytes by
// opening them with the record's k_s2c — the peer's own reader path.
func p31122sAssertOpensUnderRecord(t *testing.T, srv *Server, agentID string, frame []byte) {
	t.Helper()
	rec := srv.l3Session(agentID)
	if rec == nil {
		t.Fatalf("FIXTURE: no L3 record for %q", agentID)
	}
	seq, serr := session.L3FrameSeq(frame)
	if serr != nil {
		t.Fatalf("the shipped bytes are not L3-framed (%v) — they cannot be a frame the peer opens", serr)
	}
	if seq != 1 {
		t.Fatalf("the shipped refusal is L3 seq %d, want 1 — it is the first server→agent frame on this channel and the exactly-next ledger admits nothing else", seq)
	}
	plain, oerr := session.OpenL3(rec.keys.ServerKey(), rec.aadID, rec.channelID, seq,
		session.DirS2C, session.L3OriginServer, frame)
	if oerr != nil {
		t.Fatalf("the shipped refusal does not open under the record (seq %d): %v — the peer's own reader would fail the link over it", seq, oerr)
	}
	var env protocol.Envelope
	if json.Unmarshal(plain, &env) != nil || env.Error == nil {
		t.Fatalf("the opened frame is not a refusal envelope: %q", plain)
	}
	if env.Error.Code != RefusalAgentSecPinMismatch {
		t.Fatalf("opened code = %q, want %q", env.Error.Code, RefusalAgentSecPinMismatch)
	}
	t.Logf("F2b bytes: %d-byte L3 frame at seq %d opens under the record's k_s2c into code=%s", len(frame), seq, env.Error.Code)
}
