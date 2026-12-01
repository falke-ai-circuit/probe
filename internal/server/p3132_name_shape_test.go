package server

// P31-32 — F3's bypass, closed on both transports.
//
// The defect measured at 8b01c2e: agentRevoked stripped exactly one
// "relay/<rid>/" prefix and then asked the deny list about the remainder. That
// is correct for a nested RELAY ID and wrong for a nested NAME, because the
// name is self-chosen. A revoked agent that set its config name to
// "relay/x/offender" registered on both transports while "offender" was
// denied.
//
// The fix is not a second strip (a tail-split would let an honest agent be
// denied by choosing a name of that shape) and not a loop until stable. It is:
//
//  1. the relayed path decides on the BARE name the server recorded at
//     admission (virtualConn.bareName), never one parsed back out of the
//     advertised string;
//  2. the direct path goes through the same resolver instead of calling
//     IsAgentRevoked raw;
//  3. a defence that does not depend on parsing at all — an advertised name
//     may not contain "relay/" or any '/' on either transport, and the refusal
//     is named (FORWARD_AGENT_NAME_SHAPE).
//
// These cells are the missing ones. p3120 only ever tested a nested RELAY ID
// ("relay/outer/relay/inner/agent-1" with rid "outer/relay/inner") — the case
// the author had in mind, not the case an attacker submits.

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/falke-ai-circuit/probe/internal/protocol"
	"github.com/gorilla/websocket"
)

// p3132ReadEnvelope reads one JSON frame from a direct socket. The direct
// arrival path answers a named refusal as an error envelope and then closes, so
// the payload is the proof when it arrives.
func p3132ReadEnvelope(t *testing.T, conn *websocket.Conn) (protocol.Envelope, bool) {
	t.Helper()
	conn.SetReadDeadline(time.Now().Add(2 * time.Second))
	defer conn.SetReadDeadline(time.Time{})
	_, data, err := conn.ReadMessage()
	if err != nil {
		return protocol.Envelope{}, false
	}
	var env protocol.Envelope
	if json.Unmarshal(data, &env) != nil || env.Type != "error" || env.Error == nil {
		return protocol.Envelope{}, false
	}
	return env, true
}

// ---------------------------------------------------------------------------
// (1) DIRECT: a name carrying the relay shape is refused, by name
// ---------------------------------------------------------------------------

func TestP3132_DirectNameCarryingRelayShapeRefused(t *testing.T) {
	srv, ts, cleanup := p2104Server(t)
	defer cleanup()

	// The deny list holds the BARE name — this is the entry the bypass evaded.
	const bare = "offender"
	p3120Deny(t, srv, bare)

	// The attacker's one-line config change: claim a composed id as a name.
	const claimed = "relay/x/" + bare
	conn := p2104DialAgent(t, ts, claimed)
	defer conn.Close()

	env, ok := p3132ReadEnvelope(t, conn)
	if !ok {
		t.Fatalf("direct agent advertising %q was closed without a named refusal — "+
			"an operator must see WHY it was refused, not a silent drop", claimed)
	}
	if env.Error.Code != RefusalAgentNameShape {
		t.Fatalf("refusal code = %q, want %q", env.Error.Code, RefusalAgentNameShape)
	}
	if !strings.Contains(env.Error.Message, "relay/") {
		t.Fatalf("refusal message %q does not name the offending shape — the client cannot learn what to fix", env.Error.Message)
	}

	time.Sleep(100 * time.Millisecond) // let the arrival goroutine finish
	if p2104RegistryHas(srv, claimed) {
		t.Fatalf("direct agent advertising %q registered — the shape gate did not fire", claimed)
	}
	// And it must not have registered under the bare name either: the shape
	// refusal happens before anything is derived from the string.
	if p3120AgentActive(srv, bare) {
		t.Fatalf("client advertising %q registered as %q — the bypass survived", claimed, bare)
	}
	// The legitimate name is still denied on its own merits: the gate did not
	// replace the deny check, it runs in front of it.
	plain := p2104DialAgent(t, ts, bare)
	defer plain.Close()
	if env2, ok := p3132ReadEnvelope(t, plain); ok && env2.Error.Code != RefusalAgentRevoked {
		t.Fatalf("plain revoked name answered %q, want %q", env2.Error.Code, RefusalAgentRevoked)
	}
	if p3120AgentActive(srv, bare) {
		t.Fatalf("revoked bare name %q registered — the direct deny check regressed", bare)
	}
}

// ---------------------------------------------------------------------------
// (2) RELAYED: the same shape is refused on the relay path
// ---------------------------------------------------------------------------

func TestP3132_RelayedNameCarryingRelayShapeRefused(t *testing.T) {
	srv, ts, cleanup := p2104Server(t)
	defer cleanup()

	const (
		relayID = "p3132-link"
		bare    = "offender"
		claimed = "relay/y/" + bare
	)
	p3120Deny(t, srv, bare)

	conn := p3120RelayRegistration(t, ts, 0x61, relayID)
	defer conn.Close()
	p3120OpenChannel(t, conn, 0x61, 7, claimed)

	ctrl := p2104ReadControl(t, conn)
	if ctrl["code"] != RefusalAgentNameShape {
		t.Fatalf("refusal code = %v, want %s — the relayed path must refuse a self-composed name", ctrl["code"], RefusalAgentNameShape)
	}
	if got, _ := ctrl["channel_id"].(float64); uint32(got) != 7 {
		t.Fatalf("refusal channel_id = %v, want 7 (the refused channel, not the link)", ctrl["channel_id"])
	}
	reason, _ := ctrl["reason"].(string)
	if !strings.Contains(reason, "relay/") {
		t.Fatalf("refusal reason %q does not name the offending shape", reason)
	}

	// Nothing was admitted under either spelling.
	composed := relayIDPrefix + relayID + "/" + claimed
	if p2104RegistryHas(srv, composed) {
		t.Fatalf("relayed agent advertising %q registered as %q", claimed, composed)
	}
	if p3120AgentActive(srv, bare) {
		t.Fatalf("relayed client advertising %q was admitted as %q", claimed, bare)
	}
	srv.mu.RLock()
	_, live := srv.conns[composed]
	srv.mu.RUnlock()
	if live {
		t.Fatalf("refused relayed agent %q holds a live conns entry", composed)
	}
}

// ---------------------------------------------------------------------------
// (3) NESTED shape: no number of hops is enough
// ---------------------------------------------------------------------------

func TestP3132_NestedRelayNameStillRefused(t *testing.T) {
	t.Run("direct", func(t *testing.T) {
		srv, ts, cleanup := p2104Server(t)
		defer cleanup()
		p3120Deny(t, srv, "offender")

		const claimed = "relay/relay/y/offender"
		conn := p2104DialAgent(t, ts, claimed)
		defer conn.Close()

		env, ok := p3132ReadEnvelope(t, conn)
		if !ok {
			t.Fatalf("direct agent advertising %q was closed without a named refusal", claimed)
		}
		if env.Error.Code != RefusalAgentNameShape {
			t.Fatalf("refusal code = %q, want %q", env.Error.Code, RefusalAgentNameShape)
		}
		time.Sleep(100 * time.Millisecond)
		if p2104RegistryHas(srv, claimed) || p3120AgentActive(srv, "offender") {
			t.Fatalf("nested shape %q was admitted", claimed)
		}
	})

	t.Run("relayed", func(t *testing.T) {
		srv, ts, cleanup := p2104Server(t)
		defer cleanup()
		const (
			relayID = "p3132-nested"
			claimed = "relay/relay/y/offender"
		)
		p3120Deny(t, srv, "offender")

		conn := p3120RelayRegistration(t, ts, 0x62, relayID)
		defer conn.Close()
		p3120OpenChannel(t, conn, 0x62, 8, claimed)

		ctrl := p2104ReadControl(t, conn)
		if ctrl["code"] != RefusalAgentNameShape {
			t.Fatalf("refusal code = %v, want %s", ctrl["code"], RefusalAgentNameShape)
		}
		composed := relayIDPrefix + relayID + "/" + claimed
		if p2104RegistryHas(srv, composed) {
			t.Fatalf("nested shape %q was admitted as %q", claimed, composed)
		}
	})
}

// ---------------------------------------------------------------------------
// (4) NO OVER-BLOCK: honest names still register on both transports
// ---------------------------------------------------------------------------

func TestP3132_HonestNamesUnaffected(t *testing.T) {
	srv, ts, cleanup := p2104Server(t)
	defer cleanup()
	// A non-empty deny list: the control is only meaningful when the list has
	// entries and the refusal path is armed.
	p3120Deny(t, srv, "some-other-agent")
	p3120Deny(t, srv, "offender")

	t.Run("direct", func(t *testing.T) {
		for _, name := range []string{"innocent", "agent-1"} {
			conn := p2104DialAgent(t, ts, name)
			p2104Wait(t, "direct registration of "+name, func() bool {
				return p2104RegistryHas(srv, name)
			})
			conn.Close()
		}
	})

	t.Run("relayed", func(t *testing.T) {
		conn := p3120RelayRegistration(t, ts, 0x63, "p3132-honest")
		defer conn.Close()
		p3120OpenChannel(t, conn, 0x63, 9, "innocent")

		composed := relayIDPrefix + "p3132-honest" + "/innocent"
		p2104Wait(t, "relayed registration of an honest name", func() bool {
			return p2104RegistryHas(srv, composed)
		})
		if _, ok := srv.relayRouteFor(composed); !ok {
			t.Fatalf("honest relayed agent %s registered without a route", composed)
		}
	})
}

// ---------------------------------------------------------------------------
// (5) The consulted id is the one the SERVER built
// ---------------------------------------------------------------------------

// TestP3132_ComposedIdIsServerBuilt proves the composed id in play is this
// link's own construction, not a string the client steered:
//
//   - the channel records the advertised name verbatim as bareName, and the id
//     it registers under is relay/<this link>/<that name> — the server's
//     composition from two inputs it holds;
//   - an operator's revocation of the COMPOSED id denies exactly the instance
//     on that link: the same bare name on a DIFFERENT link is unaffected,
//     which can only be true if the composed spelling is link-specific and
//     server-built.
func TestP3132_ComposedIdIsServerBuilt(t *testing.T) {
	srv, ts, cleanup := p2104Server(t)
	defer cleanup()

	const (
		linkB   = "p3132-linkB"
		name    = "agent-9"
		composed = relayIDPrefix + linkB + "/" + name
	)
	// Revoke the COMPOSED id — the operator denying one relayed instance.
	p3120Deny(t, srv, composed)

	// (a) on linkB the instance is refused, and by the deny code.
	connB := p3120RelayRegistration(t, ts, 0x64, linkB)
	defer connB.Close()
	p3120OpenChannel(t, connB, 0x64, 10, name)
	ctrl := p2104ReadControl(t, connB)
	if ctrl["code"] != RefusalAgentRevoked {
		t.Fatalf("composed-id revocation: code = %v, want %s", ctrl["code"], RefusalAgentRevoked)
	}

	// (b) the same bare name on ANOTHER link is admitted: the composed id
	// consulted was relay/<linkB>/agent-9, not something parsed out of the
	// client's string that any link would match.
	connA := p3120RelayRegistration(t, ts, 0x65, "p3132-linkA")
	defer connA.Close()
	p3120OpenChannel(t, connA, 0x65, 11, name)

	composedA := relayIDPrefix + "p3132-linkA" + "/" + name
	p2104Wait(t, "the same bare name on a different link to register", func() bool {
		return p2104RegistryHas(srv, composedA)
	})

	// (c) the server's own record is the advertised name, and the id it built
	// is its composition of its link and that name.
	srv.relayMu.RLock()
	rs := srv.relays["p3132-linkA"]
	srv.relayMu.RUnlock()
	if rs == nil {
		t.Fatal("link p3132-linkA is not registered — nothing to inspect")
	}
	rs.channelsMu.RLock()
	vc := rs.channels[11]
	rs.channelsMu.RUnlock()
	if vc == nil {
		t.Fatal("channel 11 is not held — the registration did not land on the inspected channel")
	}
	if vc.bareName != name {
		t.Fatalf("virtualConn.bareName = %q, want %q — the deny answer must come from the recorded name, not a re-parse", vc.bareName, name)
	}
	if want := relayIDPrefix + "p3132-linkA" + "/" + name; vc.agentID != want {
		t.Fatalf("virtualConn.agentID = %q, want %q (the server's composition)", vc.agentID, want)
	}
	// The recorded pair is what the admission deny check consults: nothing is
	// denied here, and denying the bare name would flip it.
	if srv.denyDecision(vc.agentID, vc.bareName) {
		t.Fatalf("denyDecision(%q, %q) = revoked for an agent nobody revoked", vc.agentID, vc.bareName)
	}
	p3120Deny(t, srv, name)
	if !srv.denyDecision(vc.agentID, vc.bareName) {
		t.Fatalf("denyDecision(%q, %q) = admitted after %q was revoked — a revoke of the recorded name must deny", vc.agentID, vc.bareName, name)
	}
}
