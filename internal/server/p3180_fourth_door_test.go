package server

// P31-80 — THE FOURTH DOOR INTO ONE NAME LOCKOUT.
//
// P31-78 closed three doors into one defect: a channel that completes the sealed
// exchange installs an L3 record under vc.composedID(), and
// recordRelayedL3Session refuses a collision for the life of the process — so a
// record that outlives its channel answers RELAY_CHANNEL_ALREADY_SEALED ("the
// first channel keeps them") to every later handshake for that name on that
// link, forever.
//
// P31-79 §E found a fourth door, upstream of the binding comparison at
// relay_ws.go:1037 and `continue`ing before anything dropped: a registration
// that OPENS CLEANLY (right keys, right AAD) and is then refused for NAME SHAPE.
// No forgery is needed — one channel and one well-formed frame leave the record
// behind, and an HONEST peer on a fresh socket can never negotiate that name on
// that link again.
//
// WHERE THE FOURTH DOOR ACTUALLY IS, measured rather than taken from the report
// (this is the one place this unit departs from P31-79 §E's site list): §E names
// relay_ws.go:988 (the nameless registration under a deny list) beside :999 (the
// shape arm). The measurement in this file's door4 subtest shows :988 is
// UNREACHABLE for the negotiated channel that P31-79's own Q12/Q13 construct: a
// SEALED registration cannot be opened by a hop holding no key for the channel,
// so it is refused earlier, at ADMISSION POINT 1 (relay_ws.go:743,
// FORWARD_AGENT_REVOKED, "sealed and a deny list is in force"). THAT refusal is
// where the nameless orphan came from, and that is where the second drop goes.
// :988 keeps its drop as a band, in the same idiom, for the readable-frame case.
//
// THE CELLS:
//
//	TestP3180_ShapeDoorDropsRecord    ACCEPTANCE A + C for the SHAPE door.
//	TestP3180_NamelessDoorDropsRecord ACCEPTANCE A + C for the NAMELESS door
//	    (measured at ADMISSION POINT 1, not at :988 — see above).
//	TestP3180_OwnershipTokenStopsOverDrop  ACCEPTANCE B — the over-drop control
//	    ported into the tree (P31-79 Q14 shape). P31-79's M5 showed no shipped
//	    control reaches dropL3SessionOwnedBy's mismatch branch, so this is the
//	    control that can fail when the token is removed.
//
// The rigs are the shipped ones only: P31-64's synthetic relay, P31-69's peer
// derivation, P31-72's teardown helper, P31-78's negotiate-or-refusal reader.

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/falke-ai-circuit/probe/internal/session"
	"github.com/gorilla/websocket"
)

const (
	p3180Relay = "p3180-r1"
	p3180X     = "p3180-proven-x"
	p3180Clean = "p3180-never-locked"
	p3180ChanA = uint32(311)
	p3180ChanB = uint32(312)
	p3180ChanC = uint32(313)
	p3180DeID  = uint32(321)
	p3180S1ID  = uint32(322)
	p3180Deadl = 4 * time.Second
	// p3180BadShape is refused by relayShapeRefusal for containing '/': the
	// server composes relay/<link>/<name> itself, so a client that spells a
	// slash is composing an id the server alone composes (P31-32).
	p3180BadShape = "bad/name"
)

// p3180Rig boots the E2E-active server with the peer pinned under the PROVEN
// name and returns the relay's socket. `deny` seeds a deny list with an
// unrelated bare name: the deny list must be IN FORCE for the nameless door
// (P31-33 action 2 only fires while a revocation exists) and must not be able to
// deny the name under test, so the refusal measured there is the nameless arm
// and never the deny arm.
func p3180Rig(t *testing.T, deny bool) (*Server, string, *websocket.Conn, *p3169Peer) {
	t.Helper()
	srv, wsURL := p2312StartWSServer(t)
	if err := srv.SetAgentSec(AgentSecDual); err != nil {
		t.Fatalf("SetAgentSec: %v", err)
	}
	peer := p3169NewPeer(t)
	if err := srv.SetAgentSecPin(p3180X, peer.ident.Pub); err != nil {
		t.Fatalf("pin %q: %v", p3180X, err)
	}
	if deny {
		p3120Deny(t, srv, "p3180-nobody")
		if !srv.revocationsInForce() {
			t.Fatalf("FIXTURE: a deny list was seeded but no revocation is in force — the nameless arm cannot fire")
		}
	}
	p3176CarrySeam(t)
	conn := p3164DialRelay(t, wsURL, p3180Relay, srv)
	return srv, wsURL, conn, peer
}

// p3180RegisterDeclaring seals a registration under the PROVEN name's keys —
// the key only opens under the name the exchange bound — while the AgentInfo
// inside DECLARES `declared`. That split is the door: the frame OPENS (right
// keys, right AAD), so it reaches the pre-binding refusal arms instead of being
// dropped as unopenable.
func p3180RegisterDeclaring(t *testing.T, conn *websocket.Conn, keys *session.L3RoleKeys, aad, declared string, chanID uint32) {
	t.Helper()
	if keys == nil {
		t.Fatalf("FIXTURE: no L3 keys — the exchange did not complete")
	}
	sealed, err := session.SealL3(keys.AgentKey(), aad, 0, 1,
		session.DirC2S, session.L3OriginAgent, p3161AgentInfo(declared))
	if err != nil {
		t.Fatalf("seal registration declaring %q: %v", declared, err)
	}
	p3164Send(t, conn, chanID, sealed)
}

// p3180Refusal finds the forward_refused control frame among frames and reports
// its code and reason.
func p3180Refusal(frames []p3164Frame) (code, reason string) {
	for _, f := range frames {
		if f.channel != 0 {
			continue
		}
		var ctrl struct {
			Type   string `json:"type"`
			Code   string `json:"code"`
			Reason string `json:"reason"`
		}
		if json.Unmarshal(f.payload, &ctrl) != nil || ctrl.Type != "forward_refused" {
			continue
		}
		return ctrl.Code, ctrl.Reason
	}
	return "", ""
}

// p3180AwaitRefusal reads server→relay frames until a forward_refused control
// frame arrives, and returns its code and reason. Unlike a full drain it STOPS
// at the frame it is looking for: a gorilla connection is poisoned by the read
// error that ends a drain, and every later step in these cells reuses the same
// relay socket (a fresh dial displaces the relay session instead of measuring
// the fix). Self-contained rather than built on p3164Await, which requires a
// *testing.T for its Helper() call. "" means no refusal arrived in the window.
func p3180AwaitRefusal(conn *websocket.Conn, d time.Duration) (code, reason string) {
	deadline := time.Now().Add(d)
	for time.Now().Before(deadline) {
		_ = conn.SetReadDeadline(deadline)
		_, data, err := conn.ReadMessage()
		if err != nil {
			return "", ""
		}
		_, ch, payload, perr := parseRelayFrame(data)
		if perr != nil {
			continue
		}
		if c, r := p3180Refusal([]p3164Frame{{channel: ch, payload: payload}}); c != "" {
			return c, r
		}
	}
	return "", ""
}

// p3180CleanNameNegotiates is ACCEPTANCE C's second half, run on the SAME relay
// socket and BEFORE any reconnect (a second dial displaces the first relay
// session, which would make this a measurement of the harness, not of the fix):
// a name that was never locked must negotiate normally, so the drop cannot be a
// blanket teardown of the link or a drop that reaches a bystander's keys.
func p3180CleanNameNegotiates(t *testing.T, srv *Server, conn *websocket.Conn, peer *p3169Peer) {
	t.Helper()
	if err := srv.SetAgentSecPin(p3180Clean, peer.ident.Pub); err != nil {
		t.Fatalf("pin the clean name: %v", err)
	}
	p3164OpenChannel(t, conn, srv, p3180Relay, p3180ChanC)
	keys, code := p3178NegotiateOrRefusal(t, conn, peer, p3180Clean, p3180ChanC)
	filed := relayedL3ID(p3180Relay, p3180Clean)
	installed := srv.l3Session(filed) != nil
	t.Logf("C: never-locked name %q: keys=%v code=%q recordInstalled=%v", p3180Clean, keys != nil, code, installed)
	if keys == nil {
		t.Errorf("OVER-BLOCK: a name that was never locked could not negotiate (code=%q) — the drop reached beyond the refused channel", code)
	}
	if !installed {
		t.Errorf("OVER-BLOCK: the never-locked name negotiated but installed no record — the fix's drop reached a bystander's keys")
	}
}

// p3180HonestPeerReconnect is the behavioural half of the door: an HONEST peer
// on a FRESH socket and a FRESH channel, same link, same name, clean frames.
// On the unfixed tree the exchange is refused RELAY_CHANNEL_ALREADY_SEALED by the
// record the refused registration left behind — a peer that did nothing wrong
// inherits a lockout.
func p3180HonestPeerReconnect(t *testing.T, srv *Server, wsURL string, peer *p3169Peer, filed string, chanID uint32) (keysOK bool, code string, admitted bool) {
	t.Helper()
	conn2 := p3164DialRelay(t, wsURL, p3180Relay, srv)
	p3164OpenChannel(t, conn2, srv, p3180Relay, chanID)
	keys2, code2 := p3178NegotiateOrRefusal(t, conn2, peer, p3180X, chanID)
	if keys2 != nil {
		p3172Register(t, conn2, keys2, p3180X, chanID)
		deadline := time.Now().Add(4 * time.Second)
		for time.Now().Before(deadline) {
			if p2104RegistryHas(srv, filed) {
				admitted = true
				break
			}
			time.Sleep(20 * time.Millisecond)
		}
	}
	return keys2 != nil, code2, admitted
}

// TestP3180_ShapeDoorDropsRecord — ACCEPTANCE A + C, the SHAPE door.
//
// The registration OPENS and is refused for name shape (relayShapeRefusal). The
// record the exchange installed must be GONE, and an honest peer on a fresh
// socket must negotiate AND register that same name afterwards.
//
// C: the refusal must still be a refusal — same code, its own reason text, no
// registry row — and a name that was never locked must still negotiate. A fix
// that admits the bad name to dodge the lock is a worse defect than the lock.
func TestP3180_ShapeDoorDropsRecord(t *testing.T) {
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

	// The relay's move: a registration that OPENS and is refused for what it
	// DECLARES. No forgery, no garbage.
	p3180RegisterDeclaring(t, conn, keys, p3180X, p3180BadShape, p3180ChanA)
	code, reason := p3180AwaitRefusal(conn, 3*time.Second)
	gone := p3172WaitGone(srv, filed, p3180Deadl)
	t.Logf("A: exchangeInstalled=true | after the SHAPE refusal: code=%q recordGone=%v", code, gone)
	t.Logf("A: reason=%q", reason)

	// C — the refusal must still be a refusal, for the reason under test.
	if code != RefusalAgentNameShape {
		t.Fatalf("CURE-BY-ADMITTING: the offending declaration was not refused with %s (code=%q)", RefusalAgentNameShape, code)
	}
	if !strings.Contains(reason, "contains '/'") {
		t.Fatalf("WRONG ARM: reason %q does not contain \"contains '/'\" — this cell did not measure the shape arm", reason)
	}
	if p2104RegistryHas(srv, filed) {
		t.Fatalf("CURE-BY-ADMITTING: a registry row for %q exists after a refusal", filed)
	}

	// A — the record must not outlive the refusal.
	if !gone {
		t.Errorf("ORPHANED KEYS: the shape refusal left record %q installed — the honest peer's next handshake answers RELAY_CHANNEL_ALREADY_SEALED for the process life", filed)
	}

	// C — no over-block, measured before the reconnect displaces this socket.
	p3180CleanNameNegotiates(t, srv, conn, peer)

	// A — the behavioural half: honest peer, fresh socket, clean frames.
	keysOK, code2, admitted := p3180HonestPeerReconnect(t, srv, wsURL, peer, filed, p3180ChanB)
	t.Logf("A: honest fresh-socket reconnect: keys=%v code=%q registeredAndAdmitted=%v", keysOK, code2, admitted)
	if !keysOK {
		t.Errorf("LOCKOUT: an honest peer could not negotiate %q on a fresh socket after the shape refusal (code=%q)", p3180X, code2)
	}
	if !admitted {
		t.Errorf("LOCKOUT: an honest peer negotiated but was not registered as %q after the shape refusal", p3180X)
	}
}

// TestP3180_NamelessDoorDropsRecord — ACCEPTANCE A + C, the NAMELESS door.
//
// The registration opens cleanly, declares no name, and a deny list is in force.
// MEASURED: the refusal that answers is ADMISSION POINT 1 (FORWARD_AGENT_REVOKED,
// "sealed ... an un-nameable arrival"), not the :988 nameless branch — a sealed
// frame that OPENS and declares nothing yields no name, so the deny question has
// nothing to ask. The record stranded there is the one P31-79 Q12/Q13 saw.
//
// P31-125 changed WHICH arrivals reach this refusal, not the refusal: a frame
// whose open yields a NAME is now deny-checked by that name (and admitted when
// clean), while a frame yielding no name is still refused blind. This cell's
// registration declares nothing, so it still lands here — the door is intact.
//
// On this posture the honest peer's REGISTRATION is now expected to be
// ADMITTED: its name is clean and the deny list names somebody else. P31-125
// measured that refusing it was the canary blocker (one unrelated revocation
// refused every sealed relayed client). The lockout is still measured at the
// EXCHANGE: on the unfixed tree the honest peer's fresh-socket handshake is
// refused RELAY_CHANNEL_ALREADY_SEALED by the orphan; with the fix it completes.
func TestP3180_NamelessDoorDropsRecord(t *testing.T) {
	srv, wsURL, conn, peer := p3180Rig(t, true)
	p3164OpenChannel(t, conn, srv, p3180Relay, p3180ChanA)

	keys := p3172Negotiate(t, conn, peer, p3180X, p3180ChanA)
	if keys == nil {
		t.Fatalf("FIXTURE: the exchange did not complete")
	}
	filed := relayedL3ID(p3180Relay, p3180X)
	if srv.l3Session(filed) == nil {
		t.Fatalf("FIXTURE: the exchange installed no record under %q", filed)
	}

	// The relay's move: a registration that OPENS and declares NOTHING.
	p3180RegisterDeclaring(t, conn, keys, p3180X, "", p3180ChanA)
	code, reason := p3180AwaitRefusal(conn, 3*time.Second)
	gone := p3172WaitGone(srv, filed, p3180Deadl)
	t.Logf("A: exchangeInstalled=true | after the NAMELESS refusal: code=%q recordGone=%v", code, gone)
	t.Logf("A: reason=%q", reason)

	// C — still refused, and by the arm that owns this posture.
	if code == "" {
		t.Fatalf("CURE-BY-ADMITTING: the nameless declaration was not refused at all — the channel was admitted under a minted id a deny list cannot hold")
	}
	if code != RefusalAgentRevoked {
		t.Fatalf("WRONG ARM: expected the sealed blind-admission refusal (%s) on this posture, got %q — this cell did not measure the door it names", RefusalAgentRevoked, code)
	}
	if !strings.Contains(reason, "un-nameable arrival") {
		t.Fatalf("WRONG ARM: reason %q is not the blind-admission refusal — a frame declaring nothing must not be cleared by a name it does not carry", reason)
	}

	// A — the record must not outlive the refusal.
	if !gone {
		t.Errorf("ORPHANED KEYS: the nameless refusal left record %q installed — the honest peer's next handshake answers RELAY_CHANNEL_ALREADY_SEALED for the process life", filed)
	}

	// C — a name that was never locked still negotiates (the drop did not tear
	// the link down).
	p3180CleanNameNegotiates(t, srv, conn, peer)

	// A — the lockout is measured at the EXCHANGE on this posture.
	keysOK, code2, admitted := p3180HonestPeerReconnect(t, srv, wsURL, peer, filed, p3180ChanB)
	t.Logf("A: honest fresh-socket reconnect: exchangeKeys=%v code=%q registeredAndAdmitted=%v (a CLEAN name is admitted — P31-125)", keysOK, code2, admitted)
	if !keysOK {
		t.Errorf("LOCKOUT: an honest peer could not even negotiate %q on a fresh socket after the nameless refusal (code=%q) — the orphan locked the name out of this link", p3180X, code2)
	}
	if !admitted {
		t.Errorf("OVER-BLOCK: an honest peer's registration was refused while the deny list named only an unrelated agent (code=%q) — P31-125's canary blocker", code2)
	}
}

// TestP3180_OwnershipTokenStopsOverDrop — ACCEPTANCE B, ported into the tree.
//
// P31-79 measured that NO SHIPPED CONTROL reaches dropL3SessionOwnedBy's
// mismatch branch: its mutant M5 deleted the ownership token and every cell —
// D2, D3 and the two-channels-one-name cell included — stayed GREEN. The token
// is load-bearing with nothing proving it. This is the control that can fail.
//
// The path that reaches the token, through production calls only:
//
//	1. channel A negotiates as X and installs the record (transport = A), and
//	   never registers — so it has no conns entry and no agentID.
//	2. a REVOCATION of the composed id drops the record while A stays live in
//	   session.channels (the revoke victim sweep skips vc.agentID == "", which
//	   is the documented instance-scoped composed-id contract).
//	3. channel B negotiates the SAME name and installs a FRESH record.
//	4. the OLD channel A closes. A still holds composedID() == the key, so its
//	   teardown asks the token; the record belongs to B, so the token must
//	   REFUSE. With the token removed, A's teardown takes B's live record.
func TestP3180_OwnershipTokenStopsOverDrop(t *testing.T) {
	srv, _, conn, peer := p3180Rig(t, false)
	filed := relayedL3ID(p3180Relay, p3180X)

	// 1. A negotiates, never registers.
	p3164OpenChannel(t, conn, srv, p3180Relay, p3180DeID)
	if keysA := p3172Negotiate(t, conn, peer, p3180X, p3180DeID); keysA == nil {
		t.Fatalf("FIXTURE: A's exchange did not complete")
	}
	recA := srv.l3Session(filed)
	if recA == nil {
		t.Fatalf("FIXTURE: A installed no record under %q", filed)
	}

	// 2. A revocation of the COMPOSED id drops the record; A stays live.
	closed := srv.closeSessionsFor(filed)
	afterRevoke := srv.l3Session(filed) != nil
	aStillLive := false
	srv.relayMu.RLock()
	sess := srv.relays[p3180Relay]
	srv.relayMu.RUnlock()
	if sess != nil {
		sess.channelsMu.RLock()
		_, aStillLive = sess.channels[p3180DeID]
		sess.channelsMu.RUnlock()
	}
	t.Logf("B: closeSessionsFor(%q)=%d recordAfterRevoke=%v oldChannelStillLive=%v", filed, closed, afterRevoke, aStillLive)
	if afterRevoke {
		t.Fatalf("FIXTURE: the revoke did not drop the record — step 3 cannot install a replacement")
	}
	if !aStillLive {
		t.Fatalf("FIXTURE: the revoke took the old channel out of session.channels — the later close would run no teardown and this cell would pass without reaching the token (P31-79's D3c defect)")
	}

	// 3. B negotiates the same name and installs a FRESH record.
	p3164OpenChannel(t, conn, srv, p3180Relay, p3180S1ID)
	if keysB := p3172Negotiate(t, conn, peer, p3180X, p3180S1ID); keysB == nil {
		t.Fatalf("FIXTURE: the replacement channel B did not negotiate")
	}
	recB := srv.l3Session(filed)
	if recB == nil || recB == recA {
		t.Fatalf("FIXTURE: B installed no FRESH record under %q", filed)
	}
	t.Logf("B: replacement installed: freshRecordObject=%v", recB != recA)

	// 4. The OLD channel closes. B's record must survive — the only assertion in
	// the suite that goes RED when the ownership token is removed.
	p3172SendClose(t, conn, p3180Relay, p3180DeID)
	time.Sleep(800 * time.Millisecond)
	survived := srv.l3Session(filed) != nil
	t.Logf("B: after the OLD channel closed (its record was replaced): recordSurvived=%v", survived)
	if !survived {
		t.Errorf("OVER-DROP: the old channel's teardown took the replacement channel's live record — the ownership token did not stop it (P28-14 hazard)")
	}
}

// TestP3180_CarryTier1ComposedIDIsNotEmpty — ACCEPTANCE D, measured.
//
// P31-78's artefact §C1 justified NOT reusing vc.composedID() at the two
// relay_blind.go carry sites with the claim that "composedID() is \"\" there".
// P31-79 §E measured that claim FALSE at tier 1 and this cell re-measures it at
// THIS head so the correction in the artefact rests on an execution, not on a
// report: tier 1 answers only when boundName() != "", and relay_sec.go writes
// secComposed and secBound in one critical section after a non-erroring
// exchange, so composedID() is non-empty and equals relayedL3ID(link, bound) at
// exactly the site where the question is live. The CONCLUSION (don't substitute
// composedID() there) may still hold — tier 1 answers from the exchange's own
// binding, before a record need exist — but the STATED REASON does not.
func TestP3180_CarryTier1ComposedIDIsNotEmpty(t *testing.T) {
	srv, _, conn, peer := p3180Rig(t, false)
	p3164OpenChannel(t, conn, srv, p3180Relay, p3180ChanA)
	if keys := p3172Negotiate(t, conn, peer, p3180X, p3180ChanA); keys == nil {
		t.Fatalf("FIXTURE: the exchange did not complete")
	}

	srv.relayMu.RLock()
	sess := srv.relays[p3180Relay]
	srv.relayMu.RUnlock()
	if sess == nil {
		t.Fatalf("FIXTURE: no relay session")
	}
	sess.channelsMu.RLock()
	vc := sess.channels[p3180ChanA]
	sess.channelsMu.RUnlock()
	if vc == nil {
		t.Fatalf("FIXTURE: no channel %d", p3180ChanA)
	}

	bound := vc.boundName()
	composed := vc.composedID()
	// Tier 1 of the carry resolver — the site P31-78 §C1 describes.
	srv.relayedChannelCarries(sess, vc, p3180ChanA, "")
	want := relayedL3ID(p3180Relay, bound)
	t.Logf("D: at the tier-1 carry site: boundName()=%q composedID()=%q relayedL3ID(link,bound)=%q equal=%v",
		bound, composed, want, composed == want)
	if bound == "" {
		t.Fatalf("FIXTURE: tier 1 does not answer — boundName() is empty, so this cell measured nothing")
	}
	if composed == "" {
		t.Errorf("P31-78 §C1's claim is TRUE here (composedID() == \"\" at tier 1) — the artefact's stated reason would stand")
	}
	if composed != want {
		t.Errorf("ONE DERIVATION BROKEN: composedID()=%q but relayedL3ID(link,bound)=%q — the record key and the carry key disagree", composed, want)
	}
}
