package server

// P31-70 — THE PAYLOAD-SEAL FLOOR HAS A RELAYED CALL SITE (P31-68 B2).
//
// P31-56 §4.2 mechanism 5 refuses a peer that never reached v1 BEFORE it is
// registered. Until this unit that mechanism had exactly one caller,
// server_ws.go:457, on the DIRECT arrival path; the relayed registration path
// (relay_ws.go, the `vc.agentID == ""` branch) composed an id, checked route
// verify and the deny list, and registered — with no floor question at all. A
// relayed peer that never negotiated v1 therefore registered payload_seal=v0 on
// a server the operator configured `--payload-seal=require` to refuse exactly
// that, which is how a posture becomes a suggestion.
//
// THE TWO CELLS ARE OPPOSITE ARMS, and the second is not optional: without it a
// fix that refuses every relayed peer would look green.
//
//	TestP3170_RequireRefusesUnnegotiatedRelayedPeer
//	    posture=require, a relayed peer that offers NO handshake and registers
//	    fleet-sealed (the v0 floor arm): REFUSED by name on the channel, no
//	    registry row, no conn. RED at f6c199c before the call site exists.
//	TestP3170_RequireAdmitsNegotiatedRelayedPeer
//	    posture=require, a relayed peer that COMPLETES the sealed handshake and
//	    sends its registration L3-sealed under the keys it derived: ADMITTED,
//	    row present, payload_seal=v1, and no floor refusal on the wire.
//
// THE ID PASSED TO THE PREDICATE is the COMPOSED id relay/<link>/<name> — the
// key recordRelayedL3Session installs (relay_sec.go, relayedL3ID) and the id
// the registration is written under. Asking with the bare name would ask about
// a record that never exists on this transport (p3162 asserts l3Session(bare)
// is nil), i.e. it would refuse every relayed peer; asking with the channel
// principal relay/<link>/ch<n> would answer about a key no handshake writes,
// i.e. it would bind nothing. Composed is the only id where the question "does
// this peer hold a live v1 payload session" is asked against the record the
// relayed handshake actually installed.
//
// THE RIG is P31-64's/P31-69's synthetic relay (p3164DialRelay / p3164OpenChannel
// / p3164Send speak the relay's own wire) against the E2E-ACTIVE server
// (p2312StartWSServer), with the peer's derivation done by session.DeriveRoleKeys
// exactly as agent_sec.go derives it. No second implementation of the protocol.

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/falke-ai-circuit/probe/internal/session"
	"github.com/gorilla/websocket"
)

const (
	p3170RelayID = "p3170-r1"
	p3170Bare    = "p3170-peer"
	p3170ChanID  = uint32(47)
)

// p3170Refusal is one forward_refused control frame as the relay receives it.
// The AgentID is not on the wire (notifyRelayChannelRefused writes type,
// channel_id, code and reason only), so "names the peer" is asserted through
// the reason, which is where payloadSealFloorRefusal puts the id.
type p3170Refusal struct {
	code   string
	reason string
}

// p3170AwaitRefusal reads server→relay frames until a forward_refused control
// frame arrives or the deadline passes. It reports every frame it saw so a RED
// can quote what the server did write instead of the refusal.
func p3170AwaitRefusal(t *testing.T, conn *websocket.Conn, d time.Duration) (p3170Refusal, bool, []p3164Frame) {
	t.Helper()
	var got p3170Refusal
	found := false
	seen, _ := p3164Await(t, conn, d, func(f p3164Frame) bool {
		if f.channel != 0 {
			return false
		}
		var ctrl struct {
			Type   string `json:"type"`
			Code   string `json:"code"`
			Reason string `json:"reason"`
		}
		if json.Unmarshal(f.payload, &ctrl) != nil || ctrl.Type != "forward_refused" {
			return false
		}
		got = p3170Refusal{code: ctrl.Code, reason: ctrl.Reason}
		found = true
		return true
	})
	return got, found, seen
}

// TestP3170_RequireRefusesUnnegotiatedRelayedPeer is cell 1: the v0 floor arm on
// the relayed transport.
//
// The peer offers NO sec_hello. Its registration crosses the channel FLEET-sealed
// — the pre-P31-10 shape, and the only v0 shape an E2E-active server admits at
// all (a plaintext frame is refused E2E_KEY_REQUIRED at relay_ws.go before it
// reaches registration, which would make this cell pass for the wrong reason and
// would not be RED before the fix). Under `require` the floor must refuse it
// before the row exists, naming it, and release the channel.
//
// MUTATION: remove the relayed call site (or the posture check inside it) →
// the peer registers and this cell goes RED with payload_seal="v0".
func TestP3170_RequireRefusesUnnegotiatedRelayedPeer(t *testing.T) {
	srv, wsURL := p2312StartWSServer(t)
	if err := srv.SetAgentSec(AgentSecDual); err != nil {
		t.Fatalf("SetAgentSec(dual): %v", err)
	}
	if err := srv.SetPayloadSeal(PayloadSealRequire); err != nil {
		t.Fatalf("SetPayloadSeal(require): %v", err)
	}

	conn := p3164DialRelay(t, wsURL, p3170RelayID, srv)
	p3164OpenChannel(t, conn, srv, p3170RelayID, p3170ChanID)

	// v0: no offer, no AgentSec — a fleet-sealed registration, exactly what a
	// pre-upgrade agent behind a relay sends.
	reg := p3169FleetSeal(t, p2312AgentInfoEnvelope(t, p3170Bare))
	p3164Send(t, conn, p3170ChanID, reg)

	composed := relayedL3ID(p3170RelayID, p3170Bare)

	ref, refused, seen := p3170AwaitRefusal(t, conn, 5*time.Second)
	if !refused {
		// The RED this cell is written to produce at f6c199c: the peer was
		// admitted. Quote the state that makes it a defect, not a timeout.
		t.Fatalf("P31-68 B2: a relayed peer that never negotiated v1 was ADMITTED under posture %q — "+
			"registry row=%v payload_seal=%q; no forward_refused reached the relay (frames seen: %d). "+
			"The floor has no relayed call site",
			srv.PayloadSealPosture(), p2104RegistryHas(srv, composed), srv.AgentPayloadSeal(composed), len(seen))
	}
	if ref.code != RefusalAgentSecPinMismatch {
		t.Fatalf("refusal code = %q, want %q — the floor's wire code is the E6 vocabulary the direct path uses",
			ref.code, RefusalAgentSecPinMismatch)
	}
	if !strings.Contains(ref.reason, composed) {
		t.Fatalf("the refusal does not name the peer: reason=%q, want it to contain %q", ref.reason, composed)
	}
	if !strings.Contains(ref.reason, PayloadSealRequire) {
		t.Fatalf("the refusal does not name the posture it enforced: reason=%q, want it to contain %q", ref.reason, PayloadSealRequire)
	}

	// "Refused" and "admitted at v0" must not look the same: no row, no conn,
	// and the channel is gone.
	if p2104RegistryHas(srv, composed) {
		t.Fatalf("a REFUSED relayed peer holds a registry row for %q — refusal created the identity it refused", composed)
	}
	srv.mu.RLock()
	_, live := srv.conns[composed]
	srv.mu.RUnlock()
	if live {
		t.Fatalf("a REFUSED relayed peer holds a live conn under %q", composed)
	}
	// The relayed channel must be released, or the relay keeps a slot for a
	// peer this server refused.
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		srv.relayMu.RLock()
		sess := srv.relays[p3170RelayID]
		srv.relayMu.RUnlock()
		if sess != nil {
			sess.channelsMu.RLock()
			_, still := sess.channels[p3170ChanID]
			sess.channelsMu.RUnlock()
			if !still {
				break
			}
		}
		time.Sleep(20 * time.Millisecond)
	}
	srv.relayMu.RLock()
	sess := srv.relays[p3170RelayID]
	srv.relayMu.RUnlock()
	if sess != nil {
		sess.channelsMu.RLock()
		_, still := sess.channels[p3170ChanID]
		sess.channelsMu.RUnlock()
		if still {
			t.Fatalf("channel %d is still held after the refusal — a refused peer keeps a live channel", p3170ChanID)
		}
	}
	t.Logf("require refused unnegotiated relayed peer %q: code=%s (row=%v)", composed, ref.code, p2104RegistryHas(srv, composed))
}

// TestP3170_RequireAdmitsNegotiatedRelayedPeer is the CONTROL. Same posture,
// same rig, same wire — but the peer completes the sealed handshake and holds a
// live record, so the SAME predicate must return nil and the peer must register
// payload_seal=v1. A fix that refused everyone would fail here.
//
// The registration is L3-sealed under the keys the peer derived (seq 1, AAD =
// the bare name, channel 0), which is the exchange P31-65/66/67 shipped.
func TestP3170_RequireAdmitsNegotiatedRelayedPeer(t *testing.T) {
	srv, wsURL := p2312StartWSServer(t)
	if err := srv.SetAgentSec(AgentSecDual); err != nil {
		t.Fatalf("SetAgentSec(dual): %v", err)
	}
	if err := srv.SetPayloadSeal(PayloadSealRequire); err != nil {
		t.Fatalf("SetPayloadSeal(require): %v", err)
	}

	peer := p3169NewPeer(t)
	if err := srv.SetAgentSecPin(p3170Bare, peer.ident.Pub); err != nil {
		t.Fatalf("pin K2 for %q: %v", p3170Bare, err)
	}

	conn := p3164DialRelay(t, wsURL, p3170RelayID, srv)
	p3164OpenChannel(t, conn, srv, p3170RelayID, p3170ChanID)
	p3164Send(t, conn, p3170ChanID, p3169SealedHello(t, peer, p3170Bare))

	frame, ok := p3169NextChannelFrame(t, conn, p3170ChanID, 5*time.Second)
	if !ok {
		t.Fatal("FIXTURE: the endpoint wrote no sec_challenge — a sealed handshake on an ENDPOINT channel must still negotiate")
	}
	challenge := p3169DecodeFleet(t, frame)
	if challenge.Type != secFrameChallenge {
		t.Fatalf("FIXTURE: endpoint answered %q, want sec_challenge", challenge.Type)
	}
	keys := p3169FinishHandshake(t, conn, peer, p3170Bare, p3170ChanID, challenge)

	if frame, ok := p3169NextChannelFrame(t, conn, p3170ChanID, 5*time.Second); !ok {
		t.Fatal("FIXTURE: the endpoint wrote no sec_sealed — the exchange did not complete")
	} else if env := p3169DecodeFleet(t, frame); env.Type != secFrameSealed {
		t.Fatalf("FIXTURE: endpoint's terminal frame is %q, want sec_sealed", env.Type)
	}

	composed := relayedL3ID(p3170RelayID, p3170Bare)
	if rec := srv.l3Session(composed); rec == nil {
		t.Fatalf("FIXTURE: no live L3 record under %q after a completed handshake", composed)
	}

	// The registration, sealed under the record's k_c2s — the same frame shape
	// p3162 asserts for the direct path, on this transport.
	sealedReg, err := session.SealL3(keys.AgentKey(), p3170Bare, 0, 1,
		session.DirC2S, session.L3OriginAgent, p3161AgentInfo(p3170Bare))
	if err != nil {
		t.Fatalf("seal the relayed registration: %v", err)
	}
	p3164Send(t, conn, p3170ChanID, sealedReg)

	p2108WaitFor(t, 5*time.Second, "the negotiated relayed peer's registration", func() bool {
		return p2104RegistryHas(srv, composed)
	})
	// payload_seal=v1 is a fact about the record AND the live conn under it, and
	// the two are installed in sequence at registration (registry.Register, then
	// the conns entry). Waiting on the value is the honest probe; sampling once
	// would read the window between them and call a working admission empty.
	p2108WaitFor(t, 5*time.Second, "the admitted id labelled payload_seal=v1", func() bool {
		return srv.AgentPayloadSeal(composed) == PayloadSealV1
	})
	if got := srv.AgentPayloadSeal(composed); got != PayloadSealV1 {
		t.Fatalf("a negotiated relayed peer registered with payload_seal=%q, want %q — the control would pass on a fix that admits nothing", got, PayloadSealV1)
	}
	if rec := srv.l3Session(composed); rec == nil || rec.aadID != p3170Bare {
		t.Fatalf("record for %q is %v, want a live record whose aadID is the bare name %q", composed, rec, p3170Bare)
	}
	if err := srv.SetPayloadSeal(PayloadSealRequire); err != nil {
		t.Fatalf("re-set require: %v", err)
	}
	t.Logf("require admitted negotiated relayed peer %q: payload_seal=%q", composed, srv.AgentPayloadSeal(composed))
}
