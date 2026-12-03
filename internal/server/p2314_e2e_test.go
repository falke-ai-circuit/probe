package server

// P23-14 — E2E silent downgrade + relay decrypt-before-parse.
//
// Three defects, three in-tree tests, each asserted to FAIL at the pre-fix
// HEAD:
//
//	a) Agent E2E posture config-deaf: agent.Config.E2EEnabled carried no json
//	   tag, so "e2e_enabled": true in a config file never reached
//	   cryptomanager.NewManager and writeMessage never took the encrypt
//	   branch. Covered here by TestP2314_ManagerPosture (posture semantics)
//	   and the agent-side wiring is exercised live (artefact §1).
//	b) Server admits plaintext silently: with the posture on, a plaintext
//	   TEXT hello used to register with a 200-shape success. Now it is
//	   refused with the typed E2E_KEY_REQUIRED code (docs/SECURITY.md §2).
//	c) Relay path cannot decrypt: relay_ws.go json.Unmarshalled channel
//	   payloads with no decrypt step, so an encrypted agent behind a relay
//	   never registered. Both loops now share one decrypt-before-parse
//	   helper (s.decryptAgentPayload).

import (
	"encoding/binary"
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/falke-ai-circuit/probe/internal/crypto"
	"github.com/falke-ai-circuit/probe/internal/protocol"
	"github.com/gorilla/websocket"
)

// p2314Dial dials the test server with the shared token.
func p2314Dial(t *testing.T, wsURL string) *websocket.Conn {
	t.Helper()
	conn, _, err := websocket.DefaultDialer.Dial(wsURL, http.Header{
		"Authorization": []string{"Bearer test-token"},
	})
	if err != nil {
		t.Fatalf("dial: %v", err)
	}
	t.Cleanup(func() { conn.Close() })
	return conn
}

// TestP2314_ManagerPosture pins the crypto.Manager semantics the fix rests
// on: enabled+token = active cipher; enabled+no-token = LOUD broken state
// (Enabled() true, IsActive() false, Encrypt/Decrypt fail closed); disabled =
// the historic pass-through. Before the fix, enabled+no-token silently
// behaved as disabled — the exact confusion the unit closes.
func TestP2314_ManagerPosture(t *testing.T) {
	m := crypto.NewManager("test-token", true)
	if !m.IsActive() || !m.Enabled() || m.CipherError() != nil {
		t.Fatalf("enabled manager with token must be active: active=%v enabled=%v err=%v", m.IsActive(), m.Enabled(), m.CipherError())
	}
	broken := crypto.NewManager("", true)
	if !broken.Enabled() {
		t.Fatal("enabled+no-token must report Enabled()=true — it asked for encryption")
	}
	if broken.IsActive() {
		t.Fatal("enabled+no-token must NOT be active (no cipher)")
	}
	if broken.CipherError() == nil {
		t.Fatal("enabled+no-token must carry a CipherError — loud, not silent")
	}
	if _, err := broken.Encrypt([]byte("x")); err == nil {
		t.Fatal("broken manager Encrypt must fail closed, never pass plaintext")
	}
	if _, err := broken.Decrypt([]byte("x")); err == nil {
		t.Fatal("broken manager Decrypt must fail closed")
	}
	off := crypto.NewManager("test-token", false)
	if off.IsActive() || off.Enabled() {
		t.Fatal("disabled manager must be inactive and report Enabled()=false")
	}
	if _, err := off.Encrypt([]byte("x")); err != nil {
		t.Fatalf("disabled manager Encrypt must pass through: %v", err)
	}
}

// TestP2314_PlaintextHelloRefused — (b). On an e2e-active server a plaintext
// TEXT hello is refused with E2E_KEY_REQUIRED; the agent is NOT registered.
func TestP2314_PlaintextHelloRefused(t *testing.T) {
	srv, wsURL := p2312StartWSServer(t) // same rig: e2e ON, token "test-token"
	_ = srv

	conn := p2314Dial(t, wsURL)
	env := protocol.Envelope{ID: "agent-info", Type: "agent_info"}
	raw, _ := json.Marshal(protocol.AgentInfo{Name: "p2314-plain", Version: "1", OS: "linux", Arch: "amd64", Mode: "outbound"})
	env.Result = raw
	if err := conn.WriteJSON(env); err != nil {
		t.Fatalf("plaintext hello write: %v", err)
	}

	conn.SetReadDeadline(time.Now().Add(2 * time.Second))
	_, data, err := conn.ReadMessage()
	if err != nil {
		t.Fatalf("expected a refusal frame, got read error: %v", err)
	}
	var refusal protocol.Envelope
	if err := json.Unmarshal(data, &refusal); err != nil {
		t.Fatalf("refusal frame not JSON: %v (%q)", err, data)
	}
	if refusal.Error == nil || refusal.Error.Code != "E2E_KEY_REQUIRED" {
		t.Fatalf("refusal code: got %+v, want E2E_KEY_REQUIRED (%q)", refusal.Error, data)
	}
	if _, err := srv.registry.GetHealth("p2314-plain"); err == nil {
		t.Fatal("plaintext agent was registered on an e2e-active server — silent downgrade")
	}
}

// p2314AwaitRefusal reads relay frames until a forward_refused control arrives,
// tolerating any number of unrelated frames before it.
//
// The read loop is the defect this pair of cells reached review with. It called
// conn.ReadMessage() AGAIN after a failed read; gorilla/websocket panics on a
// repeated read of a failed connection ("repeated read on failed websocket
// connection", vendor/github.com/gorilla/websocket/conn.go:1030). One failed
// read poisons the connection, so on rerr this helper STOPS READING and lets the
// deadline decide whether the missing refusal is a failure.
func p2314AwaitRefusal(t *testing.T, conn *websocket.Conn, deadline time.Time) map[string]interface{} {
	t.Helper()
	var lastErr error
	for {
		if err := conn.SetReadDeadline(deadline); err != nil {
			t.Fatalf("set read deadline: %v", err)
		}
		_, data, rerr := conn.ReadMessage()
		if rerr != nil {
			lastErr = rerr
			break // never read a second time on a failed connection
		}
		_, _, body, perr := parseRelayFrame(data)
		if perr != nil {
			continue // not a relay frame — keep listening
		}
		var ctrl map[string]interface{}
		if json.Unmarshal(body, &ctrl) != nil {
			continue
		}
		if ctrl["type"] == "forward_refused" {
			return ctrl
		}
	}
	t.Fatalf("no forward_refused control arrived before the deadline (last read error: %v)", lastErr)
	return nil
}

// TestP2314_RelayedEncryptedAgentRegisters — (c), the ENDPOINT half.
//
// ONE CONTRACT, TWO RIGS. A sealed relayed channel is only ever TERMINATED by a
// hop that holds the key for it; everywhere else it is CARRIED or REFUSED. This
// cell is the first case: this server runs with the E2E posture ON, so it is the
// endpoint that serves the agent, and it opens the channel's frame before
// parsing it. An id read out of a payload is only an identity where the reader
// holds the key the id was sealed under — that is the whole distinction.
//
// The other half — a hop holding NO key and with no uplink to carry the channel
// — is TestP2314_RelayedEncryptedAgentIsRefusedByName below, on a posture-off
// rig. Neither cell contradicts the other: they are the two answers to the two
// questions the data loop asks, in the order it asks them (can I read it? can I
// carry it?), and P31-23A's relay_ws.go implements exactly that order.
func TestP2314_RelayedEncryptedAgentRegisters(t *testing.T) {
	srv, wsURL := p2312StartWSServer(t) // e2e ON: this server holds the key

	conn := p2314Dial(t, wsURL)

	sendFrame := func(chanID uint32, payload []byte) {
		t.Helper()
		frame := make([]byte, 5+len(payload))
		frame[0] = 0x42
		binary.BigEndian.PutUint32(frame[1:5], chanID)
		copy(frame[5:], payload)
		if err := conn.WriteMessage(websocket.BinaryMessage, frame); err != nil {
			t.Fatalf("frame write: %v", err)
		}
	}

	reg := []byte(`{"type":"relay_register","relay_id":"p2314-relay","token":"test-token"}`)
	sendFrame(0, reg)

	// Wait for the relay to register before opening the channel.
	deadline := time.Now().Add(3 * time.Second)
	for {
		srv.relayMu.RLock()
		_, up := srv.relays["p2314-relay"]
		srv.relayMu.RUnlock()
		if up {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("relay never registered")
		}
		time.Sleep(20 * time.Millisecond)
	}

	open, _ := json.Marshal(map[string]interface{}{"type": "channel_open", "channel_id": 7, "relay_id": "p2314-relay"})
	sendFrame(0, open)
	time.Sleep(100 * time.Millisecond)

	mgr := crypto.NewManager("test-token", true)
	info, _ := json.Marshal(protocol.AgentInfo{Name: "p2314-rel-agent", Version: "1", OS: "linux", Arch: "amd64", Mode: "outbound"})
	hello, _ := json.Marshal(protocol.Envelope{ID: "agent-info", Type: "agent_info", Result: info})
	sealed, err := mgr.Encrypt(hello)
	if err != nil {
		t.Fatal(err)
	}
	sendFrame(7, sealed)

	deadline = time.Now().Add(3 * time.Second)
	for {
		if registered(srv, "relay/p2314-relay/p2314-rel-agent") {
			return // registered through the hop — defect (c) closed
		}
		if time.Now().After(deadline) {
			t.Fatal("encrypted relayed agent never registered — decrypt-before-parse missing")
		}
		time.Sleep(20 * time.Millisecond)
	}
}

// TestP2314_RelayedEncryptedAgentIsRefusedByName — (c), the KEYLESS half.
//
// The rig is the point: this server runs with the E2E posture OFF, so it holds
// no key for anything, and it has no uplink. An E2E-active agent's sealed hello
// sent through the relay therefore cannot be opened here and cannot be carried
// anywhere. The one honest answer is the named refusal — E2E_KEY_REQUIRED — and
// the channel must not become live, register, or take a route on the way out.
//
// This is the half HEAD omitted. At ea5cb25 the cell that carries this name runs
// on a posture-ON rig, where the key DOES exist, so it never exercised the
// keyless hop it claims to describe; the refusal it observed came from the
// decrypt having been deleted from every relayed path — including the endpoint
// one, which is what turned six shipped sealed-forward cells red.
func TestP2314_RelayedEncryptedAgentIsRefusedByName(t *testing.T) {
	srv, wsURL := p2312StartWSServer(t)
	srv.SetE2E("test-token", false) // NO key material at this hop

	conn := p2314Dial(t, wsURL)

	sendFrame := func(chanID uint32, payload []byte) {
		t.Helper()
		frame := make([]byte, 5+len(payload))
		frame[0] = 0x43
		binary.BigEndian.PutUint32(frame[1:5], chanID)
		copy(frame[5:], payload)
		if err := conn.WriteMessage(websocket.BinaryMessage, frame); err != nil {
			t.Fatalf("frame write: %v", err)
		}
	}

	const (
		relayID = "p2314-keyless"
		chanID  = uint32(9)
	)
	sendFrame(0, []byte(`{"type":"relay_register","relay_id":"`+relayID+`","token":"test-token"}`))

	deadline := time.Now().Add(3 * time.Second)
	for {
		srv.relayMu.RLock()
		_, up := srv.relays[relayID]
		srv.relayMu.RUnlock()
		if up {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("relay never registered")
		}
		time.Sleep(20 * time.Millisecond)
	}

	open, _ := json.Marshal(map[string]interface{}{"type": "channel_open", "channel_id": chanID, "relay_id": relayID})
	sendFrame(0, open)
	time.Sleep(100 * time.Millisecond)

	// Sealed with the fleet token, as an E2E-active agent's first channel frame
	// arrives. The hop below has no manager at all, so it cannot open this.
	mgr := crypto.NewManager("test-token", true)
	info, _ := json.Marshal(protocol.AgentInfo{Name: "p2314-keyless-agent", Version: "1", OS: "linux", Arch: "amd64", Mode: "outbound"})
	hello, _ := json.Marshal(protocol.Envelope{ID: "agent-info", Type: "agent_info", Result: info})
	sealed, err := mgr.Encrypt(hello)
	if err != nil {
		t.Fatal(err)
	}
	sendFrame(chanID, sealed)

	ctrl := p2314AwaitRefusal(t, conn, time.Now().Add(3*time.Second))
	if ctrl["code"] != "E2E_KEY_REQUIRED" {
		t.Fatalf("refusal code = %v, want E2E_KEY_REQUIRED — a keyless hop must name a channel it cannot read", ctrl["code"])
	}
	if got, _ := ctrl["channel_id"].(float64); uint32(got) != chanID {
		t.Fatalf("refusal channel_id = %v, want %d", ctrl["channel_id"], chanID)
	}
	principal := blindChannelPrincipal(relayID, chanID)
	if registered(srv, principal) || registered(srv, relayIDPrefix+relayID+"/p2314-keyless-agent") {
		t.Fatal("a sealed relayed channel registered at a hop holding no key — the hop invented an identity")
	}
	if _, ok := srv.relayRouteFor(principal); ok {
		t.Fatalf("%s holds a route after a refusal — the channel is still addressable", principal)
	}
	t.Logf("refused by name: %v: %v", ctrl["code"], ctrl["reason"])
}

// TestP2314_HelperFailsClosedOnGarbage — the shared helper must never pass a
// failed decrypt through as plaintext (the "broken key = cleartext" bug).
func TestP2314_HelperFailsClosedOnGarbage(t *testing.T) {
	srv := NewServer("", "test-token", t.TempDir()+"/registry.json")
	srv.SetE2E("test-token", true)
	_, active, err := srv.decryptAgentPayload([]byte("this is not ciphertext"))
	if err == nil {
		t.Fatal("decrypt of garbage must error under an active posture")
	}
	if !active {
		t.Fatal("posture must report active")
	}
	off := NewServer("", "test-token", t.TempDir()+"/registry.json")
	off.SetE2E("test-token", false)
	plain, offActive, err := off.decryptAgentPayload([]byte(`{"id":"x","type":"ping"}`))
	if err != nil || offActive {
		t.Fatalf("inactive posture must pass through: active=%v err=%v", offActive, err)
	}
	if string(plain) != `{"id":"x","type":"ping"}` {
		t.Fatalf("passthrough changed the payload: %q", plain)
	}
}

// TestP2314_PlaintextFrameAfterRegistrationRefused — (b) mid-session: a
// registered agent cannot slide back to cleartext. Registered via a sealed
// hello (the only path that registers now), then a plaintext TEXT frame must
// draw the refusal, not a parse.
func TestP2314_PlaintextFrameAfterRegistrationRefused(t *testing.T) {
	srv, wsURL := p2312StartWSServer(t)

	conn := p2314Dial(t, wsURL)

	mgr := crypto.NewManager("test-token", true)
	info, _ := json.Marshal(protocol.AgentInfo{Name: "p2314-direct", Version: "1", OS: "linux", Arch: "amd64", Mode: "outbound"})
	hello, _ := json.Marshal(protocol.Envelope{ID: "agent-info", Type: "agent_info", Result: info})
	sealed, err := mgr.Encrypt(hello)
	if err != nil {
		t.Fatal(err)
	}
	if err := conn.WriteMessage(websocket.BinaryMessage, sealed); err != nil {
		t.Fatalf("sealed hello write: %v", err)
	}

	deadline := time.Now().Add(3 * time.Second)
	for {
		if registered(srv, "p2314-direct") {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("sealed hello never registered")
		}
		time.Sleep(20 * time.Millisecond)
	}

	if err := conn.WriteMessage(websocket.TextMessage, []byte(`{"id":"ping-1","type":"ping"}`)); err != nil {
		t.Fatalf("plaintext frame write: %v", err)
	}
	conn.SetReadDeadline(time.Now().Add(2 * time.Second))
	_, data, err := conn.ReadMessage()
	if err != nil {
		t.Fatalf("expected refusal frame, got: %v", err)
	}
	var refusal protocol.Envelope
	if err := json.Unmarshal(data, &refusal); err != nil {
		t.Fatalf("refusal not JSON: %v (%q)", err, data)
	}
	if refusal.Error == nil || !strings.Contains(refusal.Error.Code, "E2E_KEY_REQUIRED") {
		t.Fatalf("refusal code: got %+v, want E2E_KEY_REQUIRED", refusal.Error)
	}
}

// registered reports whether the agent row exists in the registry.
func registered(srv *Server, agentID string) bool {
	_, err := srv.registry.GetHealth(agentID)
	return err == nil
}
