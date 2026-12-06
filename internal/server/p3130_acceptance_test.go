package server

// P31-30 — the ACCEPTANCE CELL for F3 (relayed deny), written so it compiles
// against BOTH trees.
//
// This file deliberately references NOTHING the port adds: no canonicalAgentID,
// no relayedAgentDenied, no RefusalAgentRevoked constant. Every symbol here
// exists at 198fd0b (main, v1.20.5) unchanged. That is the point — a cell that
// only compiles once the fix is present was never red, and a cell that was
// never red proves nothing.
//
//   RED  at 198fd0b : the revoked agent arrives through a relay and
//                     registry.Register runs — the composed row appears.
//   GREEN after the port: the channel is answered with a typed refusal and no
//                     row ever appears.
//
// The typed code is compared as a LITERAL ("FORWARD_AGENT_REVOKED") for the
// same reason: the constant the port declares must equal the wire code the
// p30-01 line already shipped, and a literal is a stronger check of that than
// a shared identifier.

import (
	"encoding/json"
	"testing"
	"time"

	"github.com/falke-ai-circuit/probe/internal/protocol"
	"github.com/gorilla/websocket"
)

// p3130AcceptanceBare is the bare name the operator revoked.
const p3130AcceptanceBare = "acceptance-victim"

// p3130AcceptanceRelayID is the link the revoked agent arrives through.
const p3130AcceptanceRelayID = "fwd-acceptance"

// p3130AcceptanceOpen opens a relay channel and sends the revoked agent's
// registration on it, exactly as a relay would for a client that connects to it.
func p3130AcceptanceOpen(t *testing.T, conn *websocket.Conn, magic byte, chanID uint32) {
	t.Helper()
	open, _ := json.Marshal(map[string]interface{}{
		"type": "channel_open", "channel_id": chanID, "relay_id": p3130AcceptanceRelayID,
	})
	if err := conn.WriteMessage(websocket.BinaryMessage, p2104Frame(magic, 0, open)); err != nil {
		t.Fatalf("send channel_open %d: %v", chanID, err)
	}
	info, _ := json.Marshal(protocol.AgentInfo{
		Name: p3130AcceptanceBare, Version: "v-test", OS: "linux", Arch: "amd64",
	})
	env, _ := json.Marshal(protocol.Envelope{ID: "reg-1", Type: "agent_info", Result: info})
	if err := conn.WriteMessage(websocket.BinaryMessage, p2104Frame(magic, chanID, env)); err != nil {
		t.Fatalf("send agent_info %q: %v", p3130AcceptanceBare, err)
	}
}

// TestP3130_Acceptance_RelayedRevokedAgentNeverLive is the acceptance cell.
func TestP3130_Acceptance_RelayedRevokedAgentNeverLive(t *testing.T) {
	srv, ts, cleanup := p2104Server(t)
	defer cleanup()

	// The operator revokes the BARE name — the only spelling the deny list has
	// ever held, and the one a raw relay-path check can never match.
	if err := srv.revokedAgents.Revoke(p3130AcceptanceBare); err != nil {
		t.Fatalf("revoke %q: %v", p3130AcceptanceBare, err)
	}
	if !srv.IsAgentRevoked(p3130AcceptanceBare) {
		t.Fatalf("deny list does not hold %q — the cell would prove nothing", p3130AcceptanceBare)
	}

	conn := p2104RelayRegistration(t, ts, 0x61, map[string]interface{}{
		"type": "relay_register", "relay_id": p3130AcceptanceRelayID,
	})
	defer conn.Close()
	p3130AcceptanceOpen(t, conn, 0x61, 3)

	composed := "relay/" + p3130AcceptanceRelayID + "/" + p3130AcceptanceBare

	// Give the server a real chance to admit. Registration happens on a
	// goroutine on the far side of the socket, so this polls rather than
	// sleeping once and hoping. On an unfixed tree the row lands in a few
	// milliseconds; the deadline is generous so "not yet" can never be
	// mistaken for "never".
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if p2104RegistryHas(srv, composed) {
			t.Fatalf("RED: revoked agent %q arrived through relay %q and REGISTERED as %q — the relay path has no deny check",
				p3130AcceptanceBare, p3130AcceptanceRelayID, composed)
		}
		time.Sleep(20 * time.Millisecond)
	}

	// Not live. Now prove the refusal was TYPED and NAMED, not a silent drop:
	// the peer must be told which channel and which ids, or an operator cannot
	// connect the refusal to the entry they created.
	conn.SetReadDeadline(time.Now().Add(2 * time.Second))
	defer conn.SetReadDeadline(time.Time{})
	var refusal map[string]interface{}
	for i := 0; i < 8; i++ {
		_, data, err := conn.ReadMessage()
		if err != nil {
			break
		}
		_, chanID, payload, perr := parseRelayFrame(data)
		if perr != nil || chanID != 0 {
			continue
		}
		var ctrl map[string]interface{}
		if json.Unmarshal(payload, &ctrl) != nil {
			continue
		}
		if ctrl["type"] == "forward_refused" {
			refusal = ctrl
			break
		}
	}
	if refusal == nil {
		t.Fatal("no forward_refused control frame arrived — the revoked peer was dropped silently instead of being answered")
	}
	if refusal["code"] != "FORWARD_AGENT_REVOKED" {
		t.Fatalf("refusal code = %v, want FORWARD_AGENT_REVOKED", refusal["code"])
	}
	if got, _ := refusal["channel_id"].(float64); uint32(got) != 3 {
		t.Fatalf("refusal channel_id = %v, want 3 (the refused channel)", refusal["channel_id"])
	}
	reason, _ := refusal["reason"].(string)
	if reason == "" {
		t.Fatal("refusal carries no reason")
	}
	if !contains(reason, composed) {
		t.Fatalf("refusal reason %q does not name the relayed id %q", reason, composed)
	}
	if !contains(reason, p3130AcceptanceBare) {
		t.Fatalf("refusal reason %q does not name the matched bare name %q", reason, p3130AcceptanceBare)
	}
}

// contains is strings.Contains under another name so this file keeps working if
// the test package's import set is ever tightened; the assertion is the same.
