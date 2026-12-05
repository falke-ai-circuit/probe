package server

// P31-82 — THE ORPHAN DOORS: every refusal that leaves a composed record behind.
//
// THE DEFECT, stated once. A relayed channel that completes the sealed exchange
// installs an L3 record under vc.composedID() ("relay/<link>/<name>") with
// vc.agentID still "" — agentID is written by REGISTRATION, not by the exchange.
// recordRelayedL3Session refuses a collision for the life of the process, so a
// record that outlives its channel answers RELAY_CHANNEL_ALREADY_SEALED ("the
// first channel keeps them") to every later handshake for that name on that link,
// forever.
//
// forward_policy.go's refuseRelayChannel NEVER drops a record — it writes one
// control frame and releases the channel. relay_ws.go's
// releaseRefusedRelayChannel deletes session.channels[chanID], aborts the
// exchange, and then cleans conns/registry/route only when vc.agentID != "". So
// every refusal path that does not explicitly drop the record ORPHANS it. One
// relay, one well-formed frame, no forgery.
//
// P31-78 closed three of these doors and P31-80 two more. P31-81's independent
// re-gate enumerated twenty sites and measured four still open; this unit closes
// them, and every cell below FAILS on f1391d4 for the lockout reason and passes
// with the fix.
//
// THE CELLS (one per door, plus the two controls):
//
//	TestP3182_CleartextDowngradeDropsRecord     door :658  E2E_KEY_REQUIRED on a
//	    readable frame. Runs BEFORE the handshake dispatch, so it can see a
//	    composed channel.
//	TestP3182_SeqFaultUnregisteredDropsRecord   door :813  the seq fault at the
//	    PRE-REGISTRATION dispatch.
//	TestP3182_SeqFaultRegisteredDropsRecord     door :964  the seq fault's SECOND
//	    dispatch site — a REGISTERED channel, a different branch, not one line.
//	TestP3182_NotEnvelopeDropsRecord            door :885  relayedOpenNotEnvelope:
//	    the frame opens under the record's own key and is not an envelope.
//	TestP3182_RouteVerifyDropsRecord            door :1179 applyRouteVerify under
//	    `enforce`; the claim is the relay's, written before any exchange.
//	TestP3182_AdmitInboundHoldsChannelAndRecord item (2) the :1240 model —
//	    refuse-and-keep, measured, with the teardown that keeps it safe.
//	TestP3182_BystanderRecordSurvivesRefusal    the REPAIRED cell C: a bystander's
//	    record installed BEFORE the refusal must SURVIVE it, which is the property
//	    a link-wide drop violates and which P31-81's M2 proved the old cell could
//	    not detect.
//
// Every door cell asserts the whole chain, not just the map: the record is gone,
// AND an honest peer on a FRESH socket, same link, same name, clean frames,
// completes the exchange AND is registered — the property the lockout destroys.
//
// Rigs are the shipped ones only: P31-64's synthetic relay (p3164*), P31-69's
// peer (p3169*), P31-72's negotiate/register/wait (p3172*), P31-78's
// negotiate-or-refusal reader, P31-80's E2E-active rig (p3180Rig). No second
// implementation of the protocol and no test-only production state.

import (
	"encoding/json"
	"testing"
	"time"

	"github.com/falke-ai-circuit/probe/internal/session"
	"github.com/gorilla/websocket"
)

// p3182SealedAt seals one agent-originated frame under the exchange's keys at an
// explicit seq, so a cell can pick the ledger's answer: seq 1 is next, seq 5 is a
// gap (a fault), and a plaintext that is not an envelope covers the
// not-envelope arm.
func p3182SealedAt(t *testing.T, keys *session.L3RoleKeys, id string, seq uint64, plaintext []byte) []byte {
	t.Helper()
	if keys == nil {
		t.Fatalf("FIXTURE: no L3 keys — the exchange did not complete")
	}
	sealed, err := session.SealL3(keys.AgentKey(), id, 0, seq, session.DirC2S, session.L3OriginAgent, plaintext)
	if err != nil {
		t.Fatalf("seal frame at seq %d: %v", seq, err)
	}
	return sealed
}

// p3182HonestPeer is ACCEPTANCE A's behavioural half, with the REGISTERED ROW
// required: an honest peer on a fresh socket, same link, same name, clean
// frames, must complete the exchange and be registered afterwards. On the
// unfixed tree the orphan refuses its hello with RELAY_CHANNEL_ALREADY_SEALED.
func p3182HonestPeer(t *testing.T, srv *Server, wsURL string, peer *p3169Peer, filed string, chanID uint32) (keysOK bool, code string, admitted bool) {
	t.Helper()
	conn2 := p3164DialRelay(t, wsURL, p3180Relay, srv)
	p3164OpenChannel(t, conn2, srv, p3180Relay, chanID)
	keys2, code2 := p3178NegotiateOrRefusal(t, conn2, peer, p3180X, chanID)
	if keys2 == nil {
		return false, code2, false
	}
	p3172Register(t, conn2, keys2, p3180X, chanID)
	// 15s, not 5: in FULL-SUITE mode this cell shares the process with the
	// forward-lane re-dial timers (hundreds of attempts/second in the log) and a
	// 5s window measured the scheduler, not the server — it went registered=false
	// while the SAME cell passed alone. The failure mode this cell is about is a
	// peer that never negotiates at all, so a generous window costs nothing and
	// removes a load-dependent verdict. A peer that fails to register is still
	// reported, just not raced for.
	deadline := time.Now().Add(15 * time.Second)
	for time.Now().Before(deadline) {
		if p2104RegistryHas(srv, filed) {
			return true, code2, true
		}
		time.Sleep(25 * time.Millisecond)
	}
	return true, code2, false
}

// p3182AssertDoorClosed is the shared verdict for a door cell: the record the
// exchange installed must be GONE after the refusal, and an honest peer must be
// able to take the name afterwards. Both halves are reported even when the first
// fails, so a RED quotes the user-visible consequence and not just a map.
func p3182AssertDoorClosed(t *testing.T, srv *Server, wsURL string, peer *p3169Peer, filed string, door string, code string) {
	t.Helper()
	gone := p3172WaitGone(srv, filed, p3180Deadl)
	keysOK, code2, admitted := p3182HonestPeer(t, srv, wsURL, peer, filed, p3180ChanB)
	t.Logf("%s: refusal code=%q recordGone=%v | honest fresh-socket peer: keys=%v code=%q registered=%v",
		door, code, gone, keysOK, code2, admitted)
	if !gone {
		t.Errorf("ORPHANED RECORD (%s): the refusal answered %q, released the channel and left the exchange's record %q installed — every later handshake for that name on this link answers RELAY_CHANNEL_ALREADY_SEALED for the process life", door, code, filed)
	}
	if !keysOK {
		t.Errorf("LOCKOUT (%s): an honest peer on a fresh socket could not negotiate %q after the refusal (code=%q) — one frame locked a name out of a link", door, p3180X, code2)
	}
	if !admitted {
		t.Errorf("NO REGISTERED ROW (%s): the honest peer negotiated %q but was never registered after the refusal", door, p3180X)
	}
}

// p3180BystanderInstall puts a SECOND, never-locked name on the same link and
// completes its exchange, so its record exists on the link BEFORE any refusal
// fires for another channel. That ordering is the whole repair: a link-wide drop
// can only be caught by a record that is already there.
func p3180BystanderInstall(t *testing.T, srv *Server, conn *websocket.Conn, peer *p3169Peer) {
	t.Helper()
	if err := srv.SetAgentSecPin(p3180Clean, peer.ident.Pub); err != nil {
		t.Fatalf("pin the bystander name: %v", err)
	}
	p3164OpenChannel(t, conn, srv, p3180Relay, p3180ChanC)
	keys, code := p3178NegotiateOrRefusal(t, conn, peer, p3180Clean, p3180ChanC)
	if keys == nil {
		t.Fatalf("FIXTURE: the bystander could not negotiate %q (code=%q) — its record cannot exist to be tested", p3180Clean, code)
	}
	if srv.l3Session(relayedL3ID(p3180Relay, p3180Clean)) == nil {
		t.Fatalf("FIXTURE: the bystander negotiated but installed no record — a link-wide drop would be invisible")
	}
}

// p3180BystanderSurvives is the assertion the old control lacked: the
// bystander's record is still on the link after a refusal aimed at a DIFFERENT
// channel's keys. Under P31-81's M2 (door 4's drop made link-wide) this is the
// only assertion in the suite that goes RED.
func p3180BystanderSurvives(t *testing.T, srv *Server) {
	t.Helper()
	file := relayedL3ID(p3180Relay, p3180Clean)
	survived := srv.l3Session(file) != nil
	t.Logf("C2: bystander record %q installed BEFORE the refusal: survived=%v", file, survived)
	if !survived {
		t.Errorf("LINK-WIDE DROP: the refusal for another channel's keys took the bystander's record %q — this is the blanket teardown the control exists to exclude (P31-81 M2's exact mutant)", file)
	}
	// And the refused channel's own record is gone, so "survived" is not just
	// "nothing was dropped anywhere".
	if srv.l3Session(relayedL3ID(p3180Relay, p3180X)) != nil {
		t.Errorf("ORPHANED RECORD: the refused channel's record is still installed — the door is open")
	}
}

// TestP3182_CleartextDowngradeDropsRecord — DOOR 1, relay_ws.go:658.
//
// The downgrade arm sits above the handshake dispatch and above every admission
// point, so it answers a READABLE frame on a channel that completed the sealed
// exchange. Nothing on that path dropped the record: refuseRelayChannel writes
// the frame and releases the channel, and releaseRefusedRelayChannel's owned
// block is skipped for an unregistered channel (agentID == ""). One cleartext
// agent_info was therefore enough.
func TestP3182_CleartextDowngradeDropsRecord(t *testing.T) {
	srv, wsURL, conn, peer := p3180Rig(t, false)
	if srv.e2eMgr == nil || !srv.e2eMgr.IsActive() {
		t.Fatalf("FIXTURE: E2E is not active — the downgrade arm cannot fire")
	}
	p3164OpenChannel(t, conn, srv, p3180Relay, p3180ChanA)
	if p3172Negotiate(t, conn, peer, p3180X, p3180ChanA) == nil {
		t.Fatalf("FIXTURE: the exchange did not complete")
	}
	filed := relayedL3ID(p3180Relay, p3180X)
	if srv.l3Session(filed) == nil {
		t.Fatalf("FIXTURE: the exchange installed no record under %q", filed)
	}
	p3164Send(t, conn, p3180ChanA, p3161AgentInfo(p3180X))
	code, reason := p3180AwaitRefusal(conn, 3*time.Second)
	t.Logf("A: reason=%q", reason)
	if code != "E2E_KEY_REQUIRED" {
		t.Fatalf("WRONG ARM: expected E2E_KEY_REQUIRED from the downgrade refusal, got %q — this cell did not measure door 1", code)
	}
	p3182AssertDoorClosed(t, srv, wsURL, peer, filed, "A(door :658)", code)
}

// TestP3182_SeqFaultUnregisteredDropsRecord — DOOR 2, relay_ws.go:813.
//
// A frame the relay composes: sealed under the record's own keys at a seq the
// ledger cannot accept. It authenticates (the check commits nothing), the ledger
// faults, and the endpoint takes the PRE-REGISTRATION dispatch — which tore the
// channel down and dropped no record.
func TestP3182_SeqFaultUnregisteredDropsRecord(t *testing.T) {
	srv, wsURL, conn, peer := p3180Rig(t, false)
	p3164OpenChannel(t, conn, srv, p3180Relay, p3180ChanA)
	keys := p3172Negotiate(t, conn, peer, p3180X, p3180ChanA)
	if keys == nil {
		t.Fatalf("FIXTURE: the exchange did not complete")
	}
	filed := relayedL3ID(p3180Relay, p3180X)
	if srv.l3Session(filed) == nil {
		t.Fatalf("FIXTURE: the exchange installed no record under %q", filed)
	}
	p3164Send(t, conn, p3180ChanA, p3182SealedAt(t, keys, p3180X, 5, p3161AgentInfo(p3180X)))
	p3182AssertDoorClosed(t, srv, wsURL, peer, filed, "B(door :813)", "seq-fault")
}

// TestP3182_SeqFaultRegisteredDropsRecord — DOOR 2's TWIN, relay_ws.go:964.
//
// The same ledger fault on a channel that ADMITTED. This is a different branch:
// `!frame.Cleartext` with vc.agentID != "" takes the second dispatch, which also
// tears the channel down through releaseRefusedRelayChannel. That function's
// owned block clears the route, the link's live set, the registry row, the
// session and the token — and no payload record, deliberately. So a registered
// channel's seq fault also left its keys behind, and the name it registered was
// then unreservable on this link. Fixing only the pre-registration site (the
// obvious one) leaves this door shut-but-ajar, which is why both carry a cell.
func TestP3182_SeqFaultRegisteredDropsRecord(t *testing.T) {
	srv, wsURL, conn, peer := p3180Rig(t, false)
	p3164OpenChannel(t, conn, srv, p3180Relay, p3180ChanA)
	keys := p3172Negotiate(t, conn, peer, p3180X, p3180ChanA)
	if keys == nil {
		t.Fatalf("FIXTURE: the exchange did not complete")
	}
	filed := relayedL3ID(p3180Relay, p3180X)
	p3172Register(t, conn, keys, p3180X, p3180ChanA)
	p2108WaitFor(t, 5*time.Second, "the registered row", func() bool { return p2104RegistryHas(srv, filed) })
	if srv.l3Session(filed) == nil {
		t.Fatalf("FIXTURE: no record under %q after registration — the second dispatch cannot fault", filed)
	}
	// seq 1 was consumed by the registration, so seq 5 is a gap on a live,
	// registered channel: the `!frame.Cleartext` branch, not the pre-registration
	// one.
	p3164Send(t, conn, p3180ChanA, p3182SealedAt(t, keys, p3180X, 5, p3161AgentInfo(p3180X)))
	p3182AssertDoorClosed(t, srv, wsURL, peer, filed, "C(door :964)", "seq-fault/registered")
}

// TestP3182_NotEnvelopeDropsRecord — DOOR 3, relay_ws.go:885.
//
// relayedOpenNotEnvelope: the bytes OPEN under the record's own key at the next
// seq — so they authenticate and the ledger commits — and the plaintext is not
// an envelope. The arm refuses the channel with E2E_KEY_REQUIRED and used to
// `continue` with the record still installed. "not-an-envelope" is 14 bytes the
// relay can mint without holding any key.
func TestP3182_NotEnvelopeDropsRecord(t *testing.T) {
	srv, wsURL, conn, peer := p3180Rig(t, false)
	p3164OpenChannel(t, conn, srv, p3180Relay, p3180ChanA)
	keys := p3172Negotiate(t, conn, peer, p3180X, p3180ChanA)
	if keys == nil {
		t.Fatalf("FIXTURE: the exchange did not complete")
	}
	filed := relayedL3ID(p3180Relay, p3180X)
	if srv.l3Session(filed) == nil {
		t.Fatalf("FIXTURE: the exchange installed no record under %q", filed)
	}
	p3164Send(t, conn, p3180ChanA, p3182SealedAt(t, keys, p3180X, 1, []byte("not-an-envelope")))
	code, reason := p3180AwaitRefusal(conn, 3*time.Second)
	t.Logf("D: reason=%q", reason)
	if code != "E2E_KEY_REQUIRED" {
		t.Fatalf("WRONG ARM: expected E2E_KEY_REQUIRED from relayedOpenNotEnvelope, got %q", code)
	}
	p3182AssertDoorClosed(t, srv, wsURL, peer, filed, "D(door :885)", code)
}

// TestP3182_RouteVerifyDropsRecord — DOOR 4, relay_ws.go:1179.
//
// The route claim is written by the RELAY on channel_open, BEFORE any exchange,
// so a mismatching claim needs nothing from the agent. Under `enforce` the
// mismatch refuses a channel that is holding the record the exchange installed,
// and applyRouteVerify returns only a verdict — the drop belongs to the branch
// that acts on it, which is the one under test.
//
// The posture is set through SetRouteVerify, the same entry point the CLI flag
// and the API use, so this measures EVERY `enforce` posture rather than one
// hardcoded path.
func TestP3182_RouteVerifyDropsRecord(t *testing.T) {
	srv, wsURL, conn, peer := p3180Rig(t, false)
	if err := srv.SetRouteVerify(RouteVerifyEnforce); err != nil {
		t.Fatalf("SetRouteVerify(enforce): %v", err)
	}
	if srv.RouteVerifyPosture() != RouteVerifyEnforce {
		t.Fatalf("FIXTURE: posture is %q, not enforce", srv.RouteVerifyPosture())
	}
	open, _ := json.Marshal(map[string]interface{}{
		"type":       "channel_open",
		"channel_id": p3180ChanA,
		"relay_id":   p3180Relay,
		"route": map[string]interface{}{
			"v":         RouteClaimVersion,
			"agent_id":  "p3182-claimed-elsewhere",
			"minter_id": "p3182-minter",
		},
	})
	if err := conn.WriteMessage(websocket.BinaryMessage, makeRelayFrame(p3164Magic, 0, open)); err != nil {
		t.Fatalf("channel_open with a mismatching claim: %v", err)
	}
	p2108WaitFor(t, 3*time.Second, "channel placeholder", func() bool {
		srv.relayMu.RLock()
		sess := srv.relays[p3180Relay]
		srv.relayMu.RUnlock()
		if sess == nil {
			return false
		}
		sess.channelsMu.RLock()
		_, ok := sess.channels[p3180ChanA]
		sess.channelsMu.RUnlock()
		return ok
	})
	keys := p3172Negotiate(t, conn, peer, p3180X, p3180ChanA)
	if keys == nil {
		t.Fatalf("FIXTURE: the exchange did not complete")
	}
	filed := relayedL3ID(p3180Relay, p3180X)
	if srv.l3Session(filed) == nil {
		t.Fatalf("FIXTURE: the exchange installed no record under %q", filed)
	}
	p3172Register(t, conn, keys, p3180X, p3180ChanA)
	code, reason := p3180AwaitRefusal(conn, 4*time.Second)
	t.Logf("E: reason=%q", reason)
	if code != RefusalAgentRouteIDMismatch {
		t.Fatalf("WRONG ARM: expected %s from the route-verify refusal, got %q — this cell did not measure door 4", RefusalAgentRouteIDMismatch, code)
	}
	p3182AssertDoorClosed(t, srv, wsURL, peer, filed, "E(door :1179/enforce)", code)
}

// TestP3182_AdmitInboundHoldsChannelAndRecord — ITEM (2), the :1240 model.
//
// THE DECISION, recorded in the code as well: REFUSE-AND-KEEP. The refusal here
// is the admission limiter (a token bucket plus a global in-flight cap whose
// slot admission releases immediately), so it is TRANSIENT — the correct peer
// behaviour is to retry the registration frame, and a retry that arrives after
// the bucket refills must not have to pay for a new sealed exchange. Releasing
// the channel would also drop the record the exchange installed and mint a
// fresh handshake over a blip.
//
// WHY THAT IS SAFE, and not the orphan this unit is about: the channel is NOT
// released. It stays in session.channels with its record, so the two teardown
// paths that cover a negotiated channel — channel_close before registration
// (P31-78) and link loss (P31-78) — both still find it and drop the record. An
// orphan is a record no live channel owns; here the owner is alive.
//
// THIS CELL MEASURES BOTH HALVES. It drains the bucket through the production
// predicate, drives the registration into the refusal, and then asserts (a) the
// record and the channel survived the refusal, and (b) the channel's own
// teardown still takes the record — the property that makes keep-the-channel the
// safe model rather than a slower orphan.
func TestP3182_AdmitInboundHoldsChannelAndRecord(t *testing.T) {
	srv, _, conn, peer := p3180Rig(t, false)
	// Burst 1: one token, and a refill rate slow enough that the whole cell runs
	// inside it. This is the shipped limiter, configured — not a stub.
	srv.rateLimit = NewRateLimiter(0.001, 1, 5)

	p3164OpenChannel(t, conn, srv, p3180Relay, p3180ChanA)
	keys := p3172Negotiate(t, conn, peer, p3180X, p3180ChanA)
	if keys == nil {
		t.Fatalf("FIXTURE: the exchange did not complete")
	}
	filed := relayedL3ID(p3180Relay, p3180X)
	if srv.l3Session(filed) == nil {
		t.Fatalf("FIXTURE: the exchange installed no record under %q", filed)
	}
	// Drain the bucket for this id through the production predicate, so the
	// registration's own call is the one that is refused.
	if srv.admitInbound(filed, true) != true {
		t.Fatalf("FIXTURE: the seeded limiter refused the drain call — the burst is not 1")
	}
	if srv.admitInbound(filed, true) {
		t.Fatalf("FIXTURE: the limiter still admits after the burst was spent — the :1240 arm cannot fire")
	}

	// The registration that the limiter refuses. Nothing is written to the peer
	// for it: the arm logs and continues, matching the direct path's answer.
	p3172Register(t, conn, keys, p3180X, p3180ChanA)
	time.Sleep(600 * time.Millisecond)

	recordHeld := srv.l3Session(filed) != nil
	channelHeld := false
	srv.relayMu.RLock()
	sess := srv.relays[p3180Relay]
	srv.relayMu.RUnlock()
	if sess != nil {
		sess.channelsMu.RLock()
		_, channelHeld = sess.channels[p3180ChanA]
		sess.channelsMu.RUnlock()
	}
	t.Logf("F: after the :1240 admission refusal: recordHeld=%v channelHeld=%v (model: refuse-and-keep)", recordHeld, channelHeld)
	if !recordHeld || !channelHeld {
		t.Errorf("MODEL VIOLATED: the admission refusal dropped or released state (%v/%v) — the decision recorded at :1240 is refuse-and-keep, because the refusal is transient and the channel's own teardown is what must drop the record", recordHeld, channelHeld)
	}

	// (b) The safety property: the surviving channel's teardown still takes the
	// record. This is what separates "kept" from "orphaned".
	p3172SendClose(t, conn, p3180Relay, p3180ChanA)
	if !p3172WaitGone(srv, filed, p3180Deadl) {
		t.Errorf("ORPHANED RECORD: the kept channel's channel_close did not drop record %q — refuse-and-keep is only safe because every teardown path for a live channel drops the record, and this one did not", filed)
	}
	t.Logf("F: after the kept channel's channel_close: recordGone=true")
}

// TestP3182_BystanderRecordSurvivesRefusal — the REPAIRED CELL C.
//
// P31-80's p3180CleanNameNegotiates asserted that a never-locked name still
// negotiates, "so the drop cannot be a blanket teardown of the link". P31-81's
// M2 replaced door 4's key-scoped drop with a LINK-WIDE drop of every record on
// the link — the blanket teardown that control exists to exclude — and all four
// cells stayed GREEN, because the bystander negotiated AFTER the refusal and its
// record did not exist when the bad drop fired. A control that cannot fail is
// not evidence; this is the fourth such control in this chain.
//
// THE REPAIR is ordering plus a survivor assertion: the bystander's record is
// installed BEFORE the refusal, and the post-refusal assertion is that it is
// still there. Under the link-wide mutant that assertion is the only thing that
// goes RED.
func TestP3182_BystanderRecordSurvivesRefusal(t *testing.T) {
	srv, wsURL, conn, peer := p3180Rig(t, false)
	bystanderFile := relayedL3ID(p3180Relay, p3180Clean)

	// 1. THE BYSTANDER FIRST — a second channel on the same link, a name that is
	// never locked, its own record installed while the refused channel is still
	// only open.
	p3180BystanderInstall(t, srv, conn, peer)
	if srv.l3Session(bystanderFile) == nil {
		t.Fatalf("FIXTURE: the bystander's record is not installed before the refusal — this cell cannot detect a link-wide drop")
	}

	// 2. THE REFUSAL, on channel A: a registration that opens and is refused for
	// name shape.
	p3164OpenChannel(t, conn, srv, p3180Relay, p3180ChanA)
	keys := p3172Negotiate(t, conn, peer, p3180X, p3180ChanA)
	if keys == nil {
		t.Fatalf("FIXTURE: the exchange did not complete")
	}
	filed := relayedL3ID(p3180Relay, p3180X)
	p3180RegisterDeclaring(t, conn, keys, p3180X, p3180BadShape, p3180ChanA)
	code, _ := p3180AwaitRefusal(conn, 3*time.Second)
	if code != RefusalAgentNameShape {
		t.Fatalf("WRONG ARM: expected %s, got %q", RefusalAgentNameShape, code)
	}
	if !p3172WaitGone(srv, filed, p3180Deadl) {
		t.Fatalf("ORPHANED RECORD: the shape refusal left %q installed — the door under this control regressed", filed)
	}

	// 3. THE PROPERTY: the bystander's record SURVIVED a refusal aimed at a
	// different channel's keys.
	p3180BystanderSurvives(t, srv)

	// 4. And the fixed link still admits an honest peer, so "the bystander
	// survived" is not a story about a dead link.
	keysOK, code2, admitted := p3182HonestPeer(t, srv, wsURL, peer, filed, p3180ChanB)
	t.Logf("C: honest peer after the refusal: keys=%v code=%q registered=%v", keysOK, code2, admitted)
	if !keysOK || !admitted {
		t.Errorf("LOCKOUT: after the shape refusal an honest peer could not take %q (keys=%v code=%q registered=%v)", p3180X, keysOK, code2, admitted)
	}
}
