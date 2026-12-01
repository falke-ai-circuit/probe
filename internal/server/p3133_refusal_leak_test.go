package server

// P31-33 — the refusal path is terminal for the RESOURCE, and it reaches the
// client.
//
// Two defects measured at 487ca5e (P31-32's HEAD) by gate P31-29:
//
//	F1  refuseRelayChannel builds the forward_refused frame, writes it and
//	    returns. The channel is deleted in exactly two places — channel_close
//	    (relay_ws.go:731) and cleanupRelaySession (:786) — so a refusal leaves
//	    the pending virtualConn created at :685 in session.channels forever.
//	    channel_open counts len(session.channels) against the link's declared
//	    max_agents (:669), so N refusals burn N slots. Measured: 5 refusals ->
//	    5 channels [13 14 10 11 12]; on a link with max_agents:4, four denied
//	    attempts and an INNOCENT agent gets FORWARD_MAX_AGENTS with
//	    registered=false.
//
//	Action 2  relayShapeRefusal("") returns ("", false) — an empty name "makes
//	    no shape claim" — so a revoked agent that reconnects with NO name is
//	    admitted under the minted relay-<link>-ch<n>, and that minted id is
//	    never on a bare-name deny list.
//
// Cells 1-5 are RED at 487ca5e and GREEN after the fix; the negatives (6, 7,
// 8) are green at both.

import (
	"encoding/json"
	"net/http/httptest"
	"testing"

	"github.com/gorilla/websocket"
)

// p3133LinkChannels returns the channel ids the server holds for a link.
func p3133LinkChannels(srv *Server, relayID string) []uint32 {
	srv.relayMu.RLock()
	rs := srv.relays[relayID]
	srv.relayMu.RUnlock()
	if rs == nil {
		return nil
	}
	out := make([]uint32, 0, 4)
	rs.channelsMu.RLock()
	for id := range rs.channels {
		out = append(out, id)
	}
	rs.channelsMu.RUnlock()
	return out
}

// p3133Open is channel_open alone — no agent_info. It is the cheapest
// attacker step: one control frame, no registration.
func p3133Open(t *testing.T, conn *websocket.Conn, magic byte, chanID uint32, relayID string) {
	t.Helper()
	open, _ := json.Marshal(map[string]interface{}{
		"type": "channel_open", "channel_id": chanID, "relay_id": relayID,
	})
	if err := conn.WriteMessage(websocket.BinaryMessage, p2104Frame(magic, 0, open)); err != nil {
		t.Fatalf("send channel_open %d: %v", chanID, err)
	}
}

// p3133RelayReg opens a relay socket with metadata (the link's declared
// max_agents). p3120RelayRegistration takes a bare relay id only; the limit
// cells need the claim, so the map form is spelled once here.
func p3133RelayReg(t *testing.T, ts *httptest.Server, magic byte, relayID string, maxAgents int) *websocket.Conn {
	t.Helper()
	return p2104RelayRegistration(t, ts, magic, map[string]interface{}{
		"type": "relay_register", "relay_id": relayID,
		"metadata": map[string]interface{}{"max_agents": maxAgents},
	})
}

// ---------------------------------------------------------------------------
// (1) ACCEPTANCE F1: N refusals do not grow the channel count
// ---------------------------------------------------------------------------

// TestP3133_RefusalsDoNotGrowChannelCount is gate P31-29's F1 measurement.
// RED at 487ca5e: 10 refusals leave 10 channels on the link.
func TestP3133_RefusalsDoNotGrowChannelCount(t *testing.T) {
	srv, ts, cleanup := p2104Server(t)
	defer cleanup()

	const relayID = "p3133-leak"
	p3120Deny(t, srv, "denied-agent")

	conn := p3120RelayRegistration(t, ts, 0x61, relayID)
	defer conn.Close()

	const refusals = 10
	for i := 0; i < refusals; i++ {
		chanID := uint32(10 + i)
		p3120OpenChannel(t, conn, 0x61, chanID, "denied-agent")
		ctrl := p2104ReadControl(t, conn)
		if ctrl["code"] != RefusalAgentRevoked {
			t.Fatalf("attempt %d: refusal code = %v, want %s", i+1, ctrl["code"], RefusalAgentRevoked)
		}
	}

	p2104Wait(t, "the refused channels to be released", func() bool {
		return len(p3133LinkChannels(srv, relayID)) == 0
	})
	if held := p3133LinkChannels(srv, relayID); len(held) != 0 {
		t.Fatalf("LEAK: after %d refusals the link still holds %d channel(s): %v — "+
			"each refusal is one burned max_agents slot", refusals, len(held), held)
	}
}

// TestP3133_InnocentAgentRegistersAfterDeniedHammer is the consequence cell:
// on a link declaring max_agents:4, a denied agent hammers it, and an innocent
// agent must still get a slot. This is the link-wide DoS in one assertion.
func TestP3133_InnocentAgentRegistersAfterDeniedHammer(t *testing.T) {
	srv, ts, cleanup := p2104Server(t)
	defer cleanup()

	const (
		relayID = "p3133-exhaust"
		magic   = byte(0x62)
	)
	p3120Deny(t, srv, "denied-agent")

	conn := p3133RelayReg(t, ts, magic, relayID, 4)
	defer conn.Close()

	for i := 0; i < 4; i++ {
		p3120OpenChannel(t, conn, magic, uint32(20+i), "denied-agent")
		ctrl := p2104ReadControl(t, conn)
		if ctrl["code"] != RefusalAgentRevoked {
			t.Fatalf("attempt %d: refusal code = %v, want %s", i+1, ctrl["code"], RefusalAgentRevoked)
		}
	}

	p3120OpenChannel(t, conn, magic, 30, "innocent-agent")
	composed := relayIDPrefix + relayID + "/innocent-agent"
	p2104Wait(t, "the innocent agent to register on a link a denied agent hammered", func() bool {
		return p2104RegistryHas(srv, composed)
	})
	if !p3120AgentActive(srv, composed) {
		t.Fatalf("innocent agent %s is not ACTIVE after four denied attempts on a 4-agent link — "+
			"the deny list's own target denied service to everyone else", composed)
	}
}

// ---------------------------------------------------------------------------
// (2) ACCEPTANCE Action 2: an empty name is not an identity
// ---------------------------------------------------------------------------

// TestP3133_NamelessAgentIsRefused proves the anonymous branch is closed. RED
// at 487ca5e: relayShapeRefusal("") returns ("", false), the server mints
// relay-<link>-ch<n>, and the channel becomes live.
func TestP3133_NamelessAgentIsRefused(t *testing.T) {
	srv, ts, cleanup := p2104Server(t)
	defer cleanup()

	const (
		relayID = "p3133-anon"
		chanID  = uint32(31)
	)
	p3120Deny(t, srv, "some-other-agent")

	conn := p3120RelayRegistration(t, ts, 0x63, relayID)
	defer conn.Close()
	p3120OpenChannel(t, conn, 0x63, chanID, "")

	ctrl := p2104ReadControl(t, conn)
	if ctrl["code"] != RefusalAgentNameShape {
		t.Fatalf("nameless registration answered %v, want %s — a revoked agent that declares "+
			"NO name is admitted under a minted id the deny list cannot hold",
			ctrl["code"], RefusalAgentNameShape)
	}

	minted := relayIDPrefix + relayID + "/" + "relay-" + relayID + "-ch31"
	if p2104RegistryHas(srv, minted) {
		t.Fatalf("nameless agent registered as %s", minted)
	}
	p2104Wait(t, "the refused nameless channel to be released", func() bool {
		return len(p3133LinkChannels(srv, relayID)) == 0
	})
}

// TestP3133_NamelessAgentAdmittedWhenNoDenyList is the NEGATIVE CONTROL and the
// answer to "what happens to a nameless client after upgrade": with NO deny
// list in force there is nothing for a minted id to evade, so the
// backward-compatible admission stands. Green at 487ca5e and after — it is the
// cell that would catch an over-blocking fix.
func TestP3133_NamelessAgentAdmittedWhenNoDenyList(t *testing.T) {
	srv, ts, cleanup := p2104Server(t)
	defer cleanup()

	const (
		relayID = "p3133-anon-clean"
		minted  = "relay-" + relayID + "-ch32"
	)
	// Read the deny list itself, not this unit's helper: the precondition must
	// hold at 487ca5e too, or the control proves nothing there.
	if held := srv.revokedAgents.List(); len(held) != 0 {
		t.Fatalf("PRECONDITION: a deny list is in force on a fresh server (%v) — the control proves nothing", held)
	}

	conn := p3120RelayRegistration(t, ts, 0x64, relayID)
	defer conn.Close()
	p3120OpenChannel(t, conn, 0x64, 32, "")

	composed := relayIDPrefix + relayID + "/" + minted
	p2104Wait(t, "the nameless client to register under the server-minted id", func() bool {
		return p2104RegistryHas(srv, composed)
	})
	if !p3120AgentActive(srv, composed) {
		t.Fatalf("nameless client admitted as %s but not active — the minted-id fallback regressed", composed)
	}
}

// ---------------------------------------------------------------------------
// (3) NEGATIVE: a named, unlisted agent still registers (no over-blocking)
// ---------------------------------------------------------------------------

// TestP3133_NamedAgentStillRegisters keeps the action-2 fix from swallowing
// ordinary clients: a relayed agent that DOES declare a bare name registers on
// the same server that refuses a nameless one, with a non-empty deny list.
func TestP3133_NamedAgentStillRegisters(t *testing.T) {
	srv, ts, cleanup := p2104Server(t)
	defer cleanup()

	const relayID = "p3133-named"
	p3120Deny(t, srv, "some-other-agent")

	conn := p3120RelayRegistration(t, ts, 0x65, relayID)
	defer conn.Close()
	p3120OpenChannel(t, conn, 0x65, 40, "honest-agent")

	composed := relayIDPrefix + relayID + "/honest-agent"
	p2104Wait(t, "the named agent to register", func() bool {
		return p2104RegistryHas(srv, composed)
	})
	if !p3120AgentActive(srv, composed) {
		t.Fatalf("%s registered but is not active — the refusal path over-blocked an honest client", composed)
	}
}

// ---------------------------------------------------------------------------
// (4) NEGATIVE: an ACCEPTED channel's count still tracks live clients
// ---------------------------------------------------------------------------

// TestP3133_AcceptedChannelHoldsItsSlot guards the other direction of the F1
// fix: deleting the channel on refusal must not delete one on admission. A
// live channel occupies exactly one slot, and channel_close releases it.
func TestP3133_AcceptedChannelHoldsItsSlot(t *testing.T) {
	srv, ts, cleanup := p2104Server(t)
	defer cleanup()

	const (
		relayID = "p3133-slot"
		magic   = byte(0x66)
	)
	conn := p3133RelayReg(t, ts, magic, relayID, 2)
	defer conn.Close()
	p3120OpenChannel(t, conn, magic, 41, "slot-agent")

	composed := relayIDPrefix + relayID + "/slot-agent"
	p2104Wait(t, "the accepted channel to be live", func() bool {
		return p2104RegistryHas(srv, composed)
	})
	// A second channel fits; the third must be refused at the limit of 2.
	p3120OpenChannel(t, conn, magic, 42, "slot-agent-2")
	p2104Wait(t, "the second accepted channel", func() bool {
		return p2104RegistryHas(srv, relayIDPrefix+relayID+"/slot-agent-2")
	})
	p3133Open(t, conn, magic, 43, relayID)
	ctrl := p2104ReadControl(t, conn)
	if ctrl["code"] != RefusalLinkMaxAgents {
		t.Fatalf("third channel answered %v, want %s — the accepted channels stopped holding slots",
			ctrl["code"], RefusalLinkMaxAgents)
	}
	// And the refusal itself must not leave the link holding a third channel.
	if held := p3133LinkChannels(srv, relayID); len(held) != 2 {
		t.Fatalf("after one limit refusal the link holds %d channel(s) %v, want 2 — "+
			"the refused channel was not released", len(held), held)
	}
}

// ---------------------------------------------------------------------------
// (5) ACCEPTANCE F1 half: revoke releases the slot it empties
// ---------------------------------------------------------------------------

// TestP3133_RevokeReleasesTheRelaySlot proves the revoke teardown leaves
// nothing behind: the channel is gone from both the session map and the
// server's conns map, and the link's live gauge is back to zero.
func TestP3133_RevokeReleasesTheRelaySlot(t *testing.T) {
	srv, ts, cleanup := p2104Server(t)
	defer cleanup()

	const (
		relayID = "p3133-revoke"
		bare    = "revoke-me"
		chanID  = uint32(50)
	)
	conn := p3120RelayRegistration(t, ts, 0x67, relayID)
	defer conn.Close()
	p3120OpenChannel(t, conn, 0x67, chanID, bare)

	composed := relayIDPrefix + relayID + "/" + bare
	p2104Wait(t, "the live relayed session", func() bool { return p2104RegistryHas(srv, composed) })

	rec := httptest.NewRecorder()
	req := httptest.NewRequest("POST", "/api/v1/agents/"+bare+"/revoke", nil)
	srv.mux.ServeHTTP(rec, req)
	if rec.Code != 200 {
		t.Fatalf("revoke handler: status %d, body %s", rec.Code, rec.Body.String())
	}

	p2104Wait(t, "the revoked channel to leave the link", func() bool {
		return len(p3133LinkChannels(srv, relayID)) == 0
	})
	if held := p3133LinkChannels(srv, relayID); len(held) != 0 {
		t.Fatalf("revoke left %d channel(s) %v on the link — the slot is orphaned, "+
			"so a revoked agent still consumes the link's admission budget", len(held), held)
	}
	srv.mu.RLock()
	_, live := srv.conns[composed]
	srv.mu.RUnlock()
	if live {
		t.Fatalf("%s still holds a conns entry after revocation", composed)
	}
}

// ---------------------------------------------------------------------------
// (6) NEGATIVE CONTROL: a refusal with no deny list at all (over-limit) still
//     reaches a real relay, and the channel is released
// ---------------------------------------------------------------------------

// TestP3133_LimitRefusalReleasesWithoutDenyList is the control for the deny
// path: the same leak existed on the max_agents refusal (P31-29: "the leak
// pattern pre-exists"). A plain over-limit channel_open must be answered AND
// released, with no deny list in force.
func TestP3133_LimitRefusalReleasesWithoutDenyList(t *testing.T) {
	srv, ts, cleanup := p2104Server(t)
	defer cleanup()

	const relayID = "p3133-limit-only"
	conn := p3133RelayReg(t, ts, 0x68, relayID, 1)
	defer conn.Close()

	p3133Open(t, conn, 0x68, 60, relayID)
	p2104Wait(t, "the first channel to occupy the only slot", func() bool {
		return len(p3133LinkChannels(srv, relayID)) == 1
	})
	p3133Open(t, conn, 0x68, 61, relayID)
	ctrl := p2104ReadControl(t, conn)
	if ctrl["code"] != RefusalLinkMaxAgents {
		t.Fatalf("over-limit channel answered %v, want %s", ctrl["code"], RefusalLinkMaxAgents)
	}
	if held := p3133LinkChannels(srv, relayID); len(held) != 1 {
		t.Fatalf("after one over-limit refusal the link holds %d channel(s) %v, want exactly "+
			"the 1 accepted channel", len(held), held)
	}
}

// TestP3133_RefusalNamesTheChannel keeps the wire shape honest while the leak
// is fixed: every refusal must still carry the id of the channel it is ABOUT,
// so the relay can fail the right client instead of the link.
func TestP3133_RefusalNamesTheChannel(t *testing.T) {
	srv, ts, cleanup := p2104Server(t)
	defer cleanup()

	const relayID = "p3133-shape"
	p3120Deny(t, srv, "denied-shape")

	conn := p3120RelayRegistration(t, ts, 0x69, relayID)
	defer conn.Close()

	for _, want := range []uint32{70, 71} {
		p3120OpenChannel(t, conn, 0x69, want, "denied-shape")
		ctrl := p2104ReadControl(t, conn)
		if ctrl["code"] != RefusalAgentRevoked {
			t.Fatalf("channel %d refusal code = %v, want %s", want, ctrl["code"], RefusalAgentRevoked)
		}
		got, _ := ctrl["channel_id"].(float64)
		if uint32(got) != want {
			t.Fatalf("refusal answered for channel %d, want %d — the relay would fail the wrong client", uint32(got), want)
		}
	}

	// And the answer to a nameless registration is the SHAPE code, not the
	// deny code: the client is told to name itself, not told it is revoked.
	p3120OpenChannel(t, conn, 0x69, 72, "")
	ctrl := p2104ReadControl(t, conn)
	if ctrl["code"] != RefusalAgentNameShape {
		t.Fatalf("nameless channel answered %v, want %s", ctrl["code"], RefusalAgentNameShape)
	}
	if got, _ := ctrl["channel_id"].(float64); uint32(got) != 72 {
		t.Fatalf("nameless refusal answered for channel %d, want 72", uint32(got))
	}
	if held := p3133LinkChannels(srv, relayID); len(held) != 0 {
		t.Fatalf("three refusals left %d channel(s) %v on the link", len(held), held)
	}
}
