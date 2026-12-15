package server

// P31-122 (file p31122) — the refusal must reach the client on the SHIPPED posture.
//
// P31-121 measured that it did not. On `--e2e=true` (the default) the server
// wrote every refusal as a plaintext TEXT frame, and the agent's read loop
// decrypts EVERY inbound frame whenever the posture is active — so the frame
// failed `openInboundFrame` with `cipher: message authentication failed`, the
// loop `continue`d, and `protocol.DecodeEnvelope` → `policyRefusalLine` never
// ran. The named code printed only at `--e2e=false`, i.e. only when encryption
// was off: the opposite of what ships.
//
// The cells here are the acceptance for sealing it:
//
//	A1  writeForwardRefusal seals under an active posture and stays plaintext
//	    when the posture is inactive, AND stays plaintext for a peer that has
//	    not demonstrated the key (the plaintext-hello E2E_KEY_REQUIRED case —
//	    sealing THAT frame would answer a client that has no key with
//	    "authentication failed" instead of the code that says what to fix).
//	A2  direct leg, posture ON: a real agent receives a frame it can decrypt
//	    and prints FORWARD_AGENT_REVOKED through policyRefusalLine.
//	A3  relay leg, posture ON: same, through a real relay.
//
// A2/A3 assert the AGENT'S OWN LOG, because "named on the wire" is only true if
// the party the code is about can read it.

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/falke-ai-circuit/probe/internal/agent"
	"github.com/falke-ai-circuit/probe/internal/crypto"
	"github.com/falke-ai-circuit/probe/internal/protocol"
	"github.com/falke-ai-circuit/probe/internal/relay"
	"github.com/gorilla/websocket"
)

// p31122RefusalRig hands one connection to the real writer, then closes.
//
// The rig exists so A1 measures the PRODUCTION writer on a real socket instead
// of a re-implementation: peerSeals is the only variable under test.
func p31122RefusalRig(t *testing.T, posture bool, peerSeals bool) (*Server, *websocket.Conn) {
	t.Helper()
	srv := NewServer("", "test-token", t.TempDir()+"/registry.json")
	srv.mux = http.NewServeMux()
	srv.mux.HandleFunc("/ws", func(w http.ResponseWriter, r *http.Request) {
		conn, err := (&websocket.Upgrader{CheckOrigin: func(*http.Request) bool { return true }}).Upgrade(w, r, nil)
		if err != nil {
			return
		}
		defer conn.Close()
		// P31-132 §4 — THE ONE FIXTURE ADAPTATION. The rig used to pass
		// `peerSeals` as a literal bool, which the new writer does not accept:
		// a call site may state PEER FACTS, never the key. `proven` carries the
		// same fact the bool did (this peer demonstrated the posture key), and
		// the rig installs no L3 record, so the writer's table lands these
		// cases on exactly the arms the old literal produced: proven+active →
		// fleet, inactive → plaintext, active+not proven → plaintext.
		srv.writeForwardRefusal(conn, nil, directPeer{agentID: "p31122-rigged", transport: conn, proven: peerSeals}, RefusalAgentRevoked,
			&ForwardRefusalError{
				Code:    RefusalAgentRevoked,
				AgentID: "p31122-rigged",
				Reason:  "agent p31122-rigged is on the deny list — this endpoint refuses it",
			})
		// Hold the socket briefly so the client can read before the close.
		time.Sleep(150 * time.Millisecond)
	})
	srv.SetE2E("test-token", posture)
	ts := httptest.NewServer(srv.mux)
	t.Cleanup(func() {
		ts.Close()
		srv.registry.Stop()
		time.Sleep(100 * time.Millisecond)
	})
	conn, _, err := websocket.DefaultDialer.Dial("ws"+strings.TrimPrefix(ts.URL, "http")+"/ws", http.Header{
		"Authorization": []string{"Bearer test-token"},
	})
	if err != nil {
		t.Fatalf("dial rig: %v", err)
	}
	t.Cleanup(func() { conn.Close() })
	return srv, conn
}

// p31122PolicyRefusal is the in-memory predicate the four policy-refusal waits
// stand for: the agent's read path has classified a refusal envelope with this
// code and this class (terminal = posture refusal, false = admission refusal).
// It reads Agent.PolicyRefusal's latch instead of polling the operator log line.
func p31122PolicyRefusal(a *agent.Agent, code string, terminal bool) bool {
	got, term := a.PolicyRefusal()
	return got == code && term == terminal
}

// TestP31122_RefusalSealsUnderActivePosture is A1's first half: with the posture
// active and a peer that demonstrated the key, the frame is SEALED — a binary
// ciphertext frame that opens under the fleet key into the refusal envelope.
func TestP31122_RefusalSealsUnderActivePosture(t *testing.T) {
	_, conn := p31122RefusalRig(t, true, true)

	conn.SetReadDeadline(time.Now().Add(3 * time.Second))
	mt, data, err := conn.ReadMessage()
	conn.SetReadDeadline(time.Time{})
	if err != nil {
		t.Fatalf("no refusal frame under an active posture: %v", err)
	}
	if mt != websocket.BinaryMessage {
		t.Fatalf("refusal message type = %d, want BinaryMessage (%d) under an active posture — a TEXT frame "+
			"is what the client drops as `e2e decrypt error on server frame`", mt, websocket.BinaryMessage)
	}

	mgr := crypto.NewManager("test-token", true)
	plain, derr := mgr.Decrypt(data)
	if derr != nil {
		t.Fatalf("the refusal did not open under the fleet key: %v — this is the client's own measurement "+
			"(`decrypt: cipher: message authentication failed`)", derr)
	}
	var env protocol.Envelope
	if jerr := json.Unmarshal(plain, &env); jerr != nil {
		t.Fatalf("sealed refusal is not an envelope: %v (%q)", jerr, plain)
	}
	if env.Error == nil || env.Error.Code != RefusalAgentRevoked {
		t.Fatalf("sealed refusal code = %+v, want %s", env.Error, RefusalAgentRevoked)
	}
	t.Logf("A1 sealed: msgType=%d, opens to code=%s", mt, env.Error.Code)
}

// TestP31122_RefusalStaysPlaintextWhenInactive is A1's second half, and the half
// that matters most: an unsealed-when-inactive regression breaks every
// `--e2e=false` deployment as badly as the original bug broke the default.
func TestP31122_RefusalStaysPlaintextWhenInactive(t *testing.T) {
	_, conn := p31122RefusalRig(t, false, true)

	conn.SetReadDeadline(time.Now().Add(3 * time.Second))
	mt, data, err := conn.ReadMessage()
	conn.SetReadDeadline(time.Time{})
	if err != nil {
		t.Fatalf("no refusal frame with the posture inactive: %v", err)
	}
	if mt != websocket.TextMessage {
		t.Fatalf("refusal message type = %d, want TextMessage (%d) with the posture inactive", mt, websocket.TextMessage)
	}
	var env protocol.Envelope
	if jerr := json.Unmarshal(data, &env); jerr != nil {
		t.Fatalf("plaintext refusal is not readable JSON: %v (%q) — a sealed frame here would break the "+
			"documented --e2e=false posture", jerr, data)
	}
	if env.Error == nil || env.Error.Code != RefusalAgentRevoked {
		t.Fatalf("plaintext refusal code = %+v, want %s", env.Error, RefusalAgentRevoked)
	}
	t.Logf("A1 plaintext: msgType=%d, code=%s", mt, env.Error.Code)
}

// TestP31122_RefusalStaysPlaintextForAKeylessPeer pins the third case the two
// halves above do not cover: posture ACTIVE, peer has NOT demonstrated the key.
//
// This is the plaintext-hello refusal. It exists to tell a client that arrived
// in cleartext to turn encryption on; sealing it would hand that client bytes
// it cannot open, and the operator would read "authentication failed" instead of
// E2E_KEY_REQUIRED. It must stay plaintext, and it did in this unit's diff.
func TestP31122_RefusalStaysPlaintextForAKeylessPeer(t *testing.T) {
	_, conn := p31122RefusalRig(t, true, false)

	conn.SetReadDeadline(time.Now().Add(3 * time.Second))
	mt, data, err := conn.ReadMessage()
	conn.SetReadDeadline(time.Time{})
	if err != nil {
		t.Fatalf("no refusal for a keyless peer: %v", err)
	}
	if mt != websocket.TextMessage {
		t.Fatalf("keyless-peer refusal message type = %d, want TextMessage (%d) — sealing a frame for a peer "+
			"that holds no key makes the refusal unreadable", mt, websocket.TextMessage)
	}
	var env protocol.Envelope
	if jerr := json.Unmarshal(data, &env); jerr != nil {
		t.Fatalf("keyless-peer refusal is not readable JSON: %v", jerr)
	}
	if env.Error == nil || env.Error.Code != RefusalAgentRevoked {
		t.Fatalf("keyless-peer refusal code = %+v, want %s", env.Error, RefusalAgentRevoked)
	}
}

// TestP31122_DirectRevokedAgentToldUnderE2E is A2: the direct leg on the shipped
// posture. A REAL agent, E2E ON, dials an E2E-active server that denies it; the
// agent's own log must name the refusal through policyRefusalLine.
func TestP31122_DirectRevokedAgentToldUnderE2E(t *testing.T) {
	srv, wsURL := p2312StartWSServer(t)

	const bare = "p31122-direct-revoked"
	p3120Deny(t, srv, bare)

	sink := p3133CaptureLog(t)
	a := agent.New(agent.Config{
		URL:        wsURL,
		Mode:       "outbound",
		Token:      "test-token",
		Name:       bare,
		E2EEnabled: true,
		BackoffMin: 100 * time.Millisecond,
		BackoffMax: 200 * time.Millisecond,
	})
	go func() { _ = a.Run() }()
	t.Cleanup(a.Stop)

	// P31-173: wait on the agent's in-memory refusal state (the classification
	// policyRefusalLine sets), not on the log line string. The following log
	// assertion then measures the operator output the latch already guarantees.
	p2108WaitFor(t, 10*time.Second, "the agent's read path to classify FORWARD_AGENT_REVOKED as an admission refusal on the direct leg", func() bool {
		return p31122PolicyRefusal(a, RefusalAgentRevoked, false)
	})
	if !sink.contains("[policy] admission refused") {
		t.Fatalf("the code reached the log but not through policyRefusalLine — the agent cannot classify it "+
			"as a policy answer. log:\n%s", sink.String())
	}
	if p2104RegistryHas(srv, bare) {
		t.Fatalf("revoked direct agent %s registered", bare)
	}

	// The client's actual line, quoted into the artefact.
	for _, line := range strings.Split(sink.String(), "\n") {
		if strings.Contains(line, RefusalAgentRevoked) && strings.Contains(line, "[policy] admission refused") {
			t.Logf("A2 CLIENT LINE: %s", strings.TrimSpace(line))
			break
		}
	}
}

// TestP31122_RelayedRevokedAgentToldUnderE2E is A3: the same measurement through
// a REAL relay, on the shipped posture.
//
// The relay cannot seal and must not try: the payload key is the fleet token
// hash, and this unit's design keeps the relay keyless on a sealed channel. The
// server authors the sealed bytes and the relay carries them — which is exactly
// the path payload_b64 exists for.
func TestP31122_RelayedRevokedAgentToldUnderE2E(t *testing.T) {
	srv, wsURL := p2312StartWSServer(t)

	const (
		relayID = "p31122-e2e-relay"
		bare    = "p31122-relayed-revoked"
	)
	p3120Deny(t, srv, bare)

	sink := p3133CaptureLog(t)

	addr := p2108FreeAddr(t)
	r := relay.New(relay.Config{
		UpstreamURL:        wsURL,
		ListenAddr:         addr,
		Token:              "test-token",
		RelayID:            relayID,
		MaxAgents:          10,
		AllowAnyDownstream: true,
	})
	go func() { _ = r.Run() }()
	t.Cleanup(r.Stop)
	p2108WaitFor(t, 8*time.Second, "relay "+relayID+" listening", func() bool {
		resp, err := http.Get("http://" + addr + "/health")
		if err != nil {
			return false
		}
		defer resp.Body.Close()
		return resp.StatusCode == http.StatusOK
	})

	a := agent.New(agent.Config{
		URL:        "ws://" + addr + "/ws",
		Mode:       "outbound",
		Token:      "test-token",
		Name:       bare,
		E2EEnabled: true,
		BackoffMin: 100 * time.Millisecond,
		BackoffMax: 200 * time.Millisecond,
	})
	go func() { _ = a.Run() }()
	t.Cleanup(a.Stop)

	// P31-173: same in-memory predicate as the direct leg — the asserted state
	// is that the agent classified the code as an admission refusal.
	p2108WaitFor(t, 12*time.Second, "the agent's read path to classify FORWARD_AGENT_REVOKED as an admission refusal through the relay", func() bool {
		return p31122PolicyRefusal(a, RefusalAgentRevoked, false)
	})
	if !sink.contains("[policy] admission refused") {
		t.Fatalf("the code reached the log but not through policyRefusalLine on the relayed leg. log:\n%s", sink.String())
	}

	// Nothing registered, on either spelling.
	composed := relayIDPrefix + relayID + "/" + bare
	if p2104RegistryHas(srv, composed) || p2104RegistryHas(srv, bare) {
		t.Fatalf("revoked relayed agent registered (bare=%v composed=%v)",
			p2104RegistryHas(srv, bare), p2104RegistryHas(srv, composed))
	}

	for _, line := range strings.Split(sink.String(), "\n") {
		if strings.Contains(line, RefusalAgentRevoked) && strings.Contains(line, "[policy] admission refused") {
			t.Logf("A3 CLIENT LINE: %s", strings.TrimSpace(line))
			break
		}
	}
}
