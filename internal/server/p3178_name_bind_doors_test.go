package server

// P31-78 — THE THREE OTHER DOORS INTO THE SAME LOCKOUT (P31-77's work order).
//
// P31-76b bound the name at REGISTRATION: a registration whose declared name is
// not the name the sealed exchange proved is refused PEER_ADMITTED_DENIED, and
// the record the exchange installed is dropped before the refusal answers. That
// arm is measured and correct (TestP3176_*, TestP3177_Q1). Three doors beside it
// were left open, all with the same consequence — a key that outlives its
// channel, and then a name that can never negotiate again on that link for the
// life of the process, because recordRelayedL3Session refuses a collision
// (RELAY_CHANNEL_ALREADY_SEALED) forever:
//
//	D1  relay_ws.go:1026 — the composed-id ASSERTION arm (the backstop behind
//	    the binding comparison) refuses on a mismatch but does not drop first.
//	    Reaching it needs the front arm disarmed, so its cell runs gated by
//	    P3178_M3=1 in a tree carrying that mutation; see
//	    TestP3178_AssertionArmDropsBeforeRefusal.
//	D2  relay_ws.go:1376 — channel_close tears the channel down inside
//	    `if vc != nil && vc.agentID != ""`. A channel that completed an exchange
//	    and never registered has a composed id and an empty agentID, so it skips
//	    the drop and its record survives the close.
//	D3  the pre-registration open-failure path — a registration sealed under the
//	    right keys but the wrong AAD never parses, so no name exists to compare,
//	    no refusal is emitted, and the record stays installed.
//
// The cells use the shipped rigs only: the synthetic relay (p3164DialRelay /
// p3164OpenChannel / p3164Send) against the E2E-active server
// (p2312StartWSServer), P31-69's peer deriving the keys exactly as both shipped
// ends do (p3172Negotiate / p3172SendClose / p3172WaitGone).

import (
	"encoding/json"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/falke-ai-circuit/probe/internal/session"
	"github.com/gorilla/websocket"
)

const (
	p3178Relay  = "p3178-r1"
	p3178X      = "p3178-proven-x"
	p3178Y      = "p3178-declared-y"
	p3178ChanA  = uint32(211)
	p3178ChanB  = uint32(212)
	p3178ACode  = "p3178-bad-aad"
	p3178Deadl  = 3 * time.Second
	p3178Mutant = "P3178_M3"
)

// p3178Rig boots the E2E-active server with the peer pinned under the PROVEN
// name and returns the relay's socket. The pin is what makes the exchange
// verify: the peer's identity is self-generated, and the pin is the only place
// the server learns its public key.
func p3178Rig(t *testing.T) (*Server, string, *websocket.Conn, *p3169Peer) {
	t.Helper()
	srv, wsURL := p2312StartWSServer(t)
	if err := srv.SetAgentSec(AgentSecDual); err != nil {
		t.Fatalf("SetAgentSec: %v", err)
	}
	peer := p3169NewPeer(t)
	if err := srv.SetAgentSecPin(p3178X, peer.ident.Pub); err != nil {
		t.Fatalf("pin %q: %v", p3178X, err)
	}
	p3176CarrySeam(t)
	conn := p3164DialRelay(t, wsURL, p3178Relay, srv)
	return srv, wsURL, conn, peer
}

// p3178Register seals the registration under the PROVEN name's keys and AAD —
// the key only opens under the name the exchange bound — while the AgentInfo
// inside DECLARES `declared`. That is the split door D1 exists to catch; it
// duplicates p3172Register only because the AAD and the declared name differ.
func p3178Register(t *testing.T, conn *websocket.Conn, keys *session.L3RoleKeys, aad, declared string, chanID uint32) {
	t.Helper()
	sealed, err := session.SealL3(keys.AgentKey(), aad, 0, 1,
		session.DirC2S, session.L3OriginAgent, p3161AgentInfo(declared))
	if err != nil {
		t.Fatalf("seal registration declaring %q: %v", declared, err)
	}
	p3164Send(t, conn, chanID, sealed)
}

// p3178Reason is a control frame's refusal reason — the text that says WHICH
// arm answered (the binding comparison and the composed-id assertion emit
// different sentences for the same code).
func p3178Reason(f p3164Frame) string {
	if f.channel != 0 {
		return ""
	}
	var ctrl struct {
		Type   string `json:"type"`
		Reason string `json:"reason"`
	}
	if json.Unmarshal(f.payload, &ctrl) != nil || ctrl.Type != "forward_refused" {
		return ""
	}
	return ctrl.Reason
}

// p3178NegotiateOrRefusal runs the sealed exchange on one relayed channel and
// reports EITHER the derived keys OR the refusal code that answered. p3172Negotiate
// Fatal's when no sec_sealed arrives, which is right for a cell that requires a
// completed exchange and wrong for the half of these cells that MEASURES a
// refusal — a lockout is a refusal, not a broken fixture.
func p3178NegotiateOrRefusal(t *testing.T, conn *websocket.Conn, peer *p3169Peer, agentID string, chanID uint32) (*session.L3RoleKeys, string) {
	t.Helper()
	p3164Send(t, conn, chanID, p3169SealedHello(t, peer, agentID))
	deadline := time.Now().Add(6 * time.Second)
	for time.Now().Before(deadline) {
		_ = conn.SetReadDeadline(deadline)
		_, data, err := conn.ReadMessage()
		if err != nil {
			return nil, "NO_ANSWER"
		}
		_, ch, payload, perr := parseRelayFrame(data)
		if perr != nil {
			continue
		}
		if ch == 0 {
			var ctrl struct {
				Type string `json:"type"`
				Code string `json:"code"`
			}
			if json.Unmarshal(payload, &ctrl) == nil && ctrl.Type == "forward_refused" {
				return nil, ctrl.Code
			}
			continue
		}
		if ch != chanID {
			continue
		}
		env := p3169DecodeFleet(t, payload)
		if env.Type != secFrameChallenge {
			continue
		}
		keys := p3169FinishHandshake(t, conn, peer, agentID, chanID, env)
		deadline2 := time.Now().Add(6 * time.Second)
		for time.Now().Before(deadline2) {
			_ = conn.SetReadDeadline(deadline2)
			_, d2, err2 := conn.ReadMessage()
			if err2 != nil {
				return keys, "NO_ANSWER"
			}
			_, c2, p2, perr2 := parseRelayFrame(d2)
			if perr2 != nil {
				continue
			}
			if c2 == 0 {
				var ctrl struct {
					Type string `json:"type"`
					Code string `json:"code"`
				}
				if json.Unmarshal(p2, &ctrl) == nil && ctrl.Type == "forward_refused" {
					return nil, ctrl.Code
				}
				continue
			}
			if c2 != chanID {
				continue
			}
			if e2 := p3169DecodeFleet(t, p2); e2.Type == secFrameSealed {
				return keys, ""
			}
		}
		return keys, ""
	}
	return nil, "NO_ANSWER"
}

// TestP3178_CloseWithoutRegistrationDropsRecord — DOOR D2.
//
// A peer completes the sealed exchange on a channel and then closes it without
// ever registering. The record the exchange installed is keyed by the composed
// id; the teardown's L3 drop lives inside the agentID gate, and this channel has
// no agentID, so the record survives the close and every later handshake for the
// same name on this link is refused RELAY_CHANNEL_ALREADY_SEALED — permanently.
//
// RED at d903ab8 (P31-77's Q2: recordGone=false, reconnect refused). GREEN when
// the drop is reached outside the agentID gate.
func TestP3178_CloseWithoutRegistrationDropsRecord(t *testing.T) {
	srv, wsURL, conn, peer := p3178Rig(t)
	p3164OpenChannel(t, conn, srv, p3178Relay, p3178ChanA)

	keys := p3172Negotiate(t, conn, peer, p3178X, p3178ChanA)
	if keys == nil {
		t.Fatalf("FIXTURE: the exchange did not complete")
	}
	filed := relayedL3ID(p3178Relay, p3178X)
	installed := srv.l3Session(filed) != nil

	p3172SendClose(t, conn, p3178Relay, p3178ChanA)
	gone := p3172WaitGone(srv, filed, p3178Deadl)
	t.Logf("D2a: installedByExchange=%v | after channel_close(no registration): recordGone=%v", installed, gone)
	if !installed {
		t.Fatalf("FIXTURE: the exchange installed no record under %q", filed)
	}
	if !gone {
		t.Errorf("LEASE: a negotiated-then-closed channel left record %q installed — the name is locked out for the process life", filed)
	}

	// The behavioural half, which is what a permanent lockout actually is: the
	// same name must negotiate again on a new channel of the same link.
	conn2 := p3164DialRelay(t, wsURL, p3178Relay, srv)
	p3164OpenChannel(t, conn2, srv, p3178Relay, p3178ChanB)
	keys2, code2 := p3178NegotiateOrRefusal(t, conn2, peer, p3178X, p3178ChanB)
	t.Logf("D2b: reconnect-as-same-name: keys=%v code=%q recordReinstalled=%v", keys2 != nil, code2, srv.l3Session(filed) != nil)
	if keys2 == nil {
		t.Errorf("LOCKOUT: %q could not negotiate again after a channel that never registered closed (code=%q)", p3178X, code2)
	}
}

// TestP3178_UnopenableRegistrationDropsRecord — DOOR D3.
//
// The registration is sealed under the keys the exchange derived but against the
// WRONG AAD, so it never opens. No name exists to compare, so the binding arm
// cannot fire and no refusal is written at all; the frame is dropped by the
// endpoint dispatch and the record the exchange installed stays. The name then
// locks out exactly as in D2.
//
// RED at d903ab8 (P31-77's Q5: framesOnChan=0 codes=[] recordStillInstalled=true,
// reconnect RELAY_CHANNEL_ALREADY_SEALED). GREEN when the unreadable
// registration's path drops the record it can never admit.
func TestP3178_UnopenableRegistrationDropsRecord(t *testing.T) {
	srv, wsURL, conn, peer := p3178Rig(t)
	p3164OpenChannel(t, conn, srv, p3178Relay, p3178ChanA)

	keys := p3172Negotiate(t, conn, peer, p3178X, p3178ChanA)
	if keys == nil {
		t.Fatalf("FIXTURE: the exchange did not complete")
	}
	filed := relayedL3ID(p3178Relay, p3178X)
	if srv.l3Session(filed) == nil {
		t.Fatalf("FIXTURE: the exchange installed no record under %q", filed)
	}

	// Right keys, wrong AAD: the frame cannot be opened, and carries no name.
	bad, err := session.SealL3(keys.AgentKey(), p3178ACode, 0, 1,
		session.DirC2S, session.L3OriginAgent, p3161AgentInfo(p3178X))
	if err != nil {
		t.Fatalf("seal the unopenable registration: %v", err)
	}
	p3164Send(t, conn, p3178ChanA, bad)

	gone := p3172WaitGone(srv, filed, p3178Deadl)
	t.Logf("D3a: unopenable registration: recordGone=%v", gone)
	if !gone {
		t.Errorf("LEASE: a registration that never parsed left record %q installed — the name is locked out for the process life", filed)
	}

	// The behavioural half, plus the ownership half: the abandoned channel A is
	// still open, holding the composed id it negotiated. Once B owns a fresh
	// record for the same name, A's teardown must NOT take B's keys (P28-14).
	conn2 := p3164DialRelay(t, wsURL, p3178Relay, srv)
	p3164OpenChannel(t, conn2, srv, p3178Relay, p3178ChanB)
	keys2, code2 := p3178NegotiateOrRefusal(t, conn2, peer, p3178X, p3178ChanB)
	t.Logf("D3b: reconnect-as-same-name: keys=%v code=%q", keys2 != nil, code2)
	if keys2 == nil {
		t.Errorf("LOCKOUT: %q could not negotiate again after an unopenable registration (code=%q)", p3178X, code2)
	}

	p3172SendClose(t, conn, p3178Relay, p3178ChanA)
	time.Sleep(300 * time.Millisecond)
	keptForB := srv.l3Session(filed) != nil
	t.Logf("D3c: after the abandoned channel A closed: recordForTheNewChannel=%v", keptForB)
	if !keptForB {
		t.Errorf("OVER-DROP: the abandoned channel's teardown took the live replacement's record %q (P28-14 ownership)", filed)
	}
}

// TestP3178_AssertionArmDropsBeforeRefusal — DOOR D1.
//
// The composed-id assertion at relay_ws.go:1026 is the backstop behind the
// registration binding comparison: it catches a registration whose id does not
// equal the record's key. On the shipped tree it is unreachable — the front arm
// refuses first — so its own failure mode is only observable with the front arm
// disarmed, which is exactly how P31-77 measured it (mutant M3):
//
//	false && proven != "" && proven != info.Name
//
// This cell therefore runs ONLY under P3178_M3=1, in a tree carrying that
// mutation, and it asserts the ordering property the fix introduces: the refusal
// is answered only after the record is dropped. Run it without the gate and it
// skips, because a cell that passed for the front arm's reason would report a
// backstop it never exercised.
func TestP3178_AssertionArmDropsBeforeRefusal(t *testing.T) {
	if os.Getenv(p3178Mutant) != "1" {
		t.Skipf("assertion-arm ordering needs the front arm disarmed (set %s=1 in a tree carrying that mutation)", p3178Mutant)
	}
	srv, wsURL, conn, peer := p3178Rig(t)
	p3164OpenChannel(t, conn, srv, p3178Relay, p3178ChanA)

	keys := p3172Negotiate(t, conn, peer, p3178X, p3178ChanA)
	if keys == nil {
		t.Fatalf("FIXTURE: the exchange did not complete")
	}
	filed := relayedL3ID(p3178Relay, p3178X)
	if srv.l3Session(filed) == nil {
		t.Fatalf("FIXTURE: the exchange installed no record under %q", filed)
	}

	// Registration sealed under X's keys and AAD, DECLARING Y: with the front arm
	// disarmed this reaches the assertion arm, which sees filed(X) != composed(Y).
	p3178Register(t, conn, keys, p3178X, p3178Y, p3178ChanA)
	frames := p3176Drain(t, conn, 2*time.Second)
	codes := p3176RefusalCodes(frames)
	gone := p3172WaitGone(srv, filed, p3178Deadl)
	// WHICH ARM ANSWERED, asserted rather than assumed. On an UNMUTATED tree the
	// front binding comparison refuses first and also drops, so every assertion
	// below would pass while the backstop was never entered — the same "passed
	// for the other arm's reason" shape this cell exists to avoid. The two arms
	// are distinguishable by their reason text: only the assertion arm says
	// "sealed session filed under".
	assertionAnswered := false
	for _, f := range frames {
		if strings.Contains(p3178Reason(f), "sealed session filed under") {
			assertionAnswered = true
		}
	}
	t.Logf("D1a: codes=%v recordGone=%v assertionArmAnswered=%v", codes, gone, assertionAnswered)
	if !assertionAnswered {
		t.Fatalf("WRONG ARM: the assertion arm did not answer — this tree is not carrying the M3 disarm, so nothing here measures the backstop")
	}
	if len(codes) == 0 {
		t.Errorf("NO REFUSAL: the assertion arm did not answer a split composed id")
	}
	if !gone {
		t.Errorf("REFUSED WITH ORPHANED KEYS: record %q survived the assertion arm's refusal", filed)
	}

	conn2 := p3164DialRelay(t, wsURL, p3178Relay, srv)
	p3164OpenChannel(t, conn2, srv, p3178Relay, p3178ChanB)
	keys2, code2 := p3178NegotiateOrRefusal(t, conn2, peer, p3178X, p3178ChanB)
	t.Logf("D1b: reconnect-as-proven-name: keys=%v code=%q", keys2 != nil, code2)
	if keys2 == nil {
		t.Errorf("LOCKOUT: the proven name could not negotiate after the assertion arm refused (code=%q)", code2)
	}
}
