package server

// P25-20 — the e2e-OFF direction must fail with a NAME, not a 1006.
//
// The asymmetry this unit closes: an e2e-ON server already refuses a plaintext
// hello with a typed code (E2E_KEY_REQUIRED, P23-14 b). The e2e-OFF server had
// no equivalent: any binary first frame went to handleRelayConnection, the
// channel-0 guard parsed the seal's bytes [1:5] as a channel id, logged
// "expected relay registration on channel 0, got channel <garbage>" and called
// conn.Close() — the client saw 1006 and nothing else.
//
// What the fix may NOT do (and these tests pin it): classify the frame. Without
// the key, sealed bytes and relay framing are indistinguishable — that is a
// fact of the wire, not a gap to close. So the relay path keeps accepting
// exactly what it accepted before; the three rejections now merely carry the
// probable cause and the remediation.

import (
	"bytes"
	"encoding/json"
	"log"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/falke-ai-circuit/probe/internal/crypto"
	"github.com/falke-ai-circuit/probe/internal/protocol"
	"github.com/gorilla/websocket"
)

// p2520StartE2EOffWSServer boots the same /ws handler as p2312StartWSServer
// but with the e2e posture OFF and no manager installed (NewServer leaves
// e2eMgr nil — the posture an operator gets from --e2e=false at a server whose
// token is non-empty).
func p2520StartE2EOffWSServer(t *testing.T) (*Server, string) {
	t.Helper()
	srv := NewServer("", "test-token", t.TempDir()+"/registry.json")
	srv.mux = http.NewServeMux()
	srv.mux.HandleFunc("/ws", srv.handleWebSocket)
	// Deliberately no SetE2E: posture OFF means no cipher at all.
	ts := httptest.NewServer(srv.mux)
	t.Cleanup(func() {
		ts.Close()
		srv.registry.Stop()
		time.Sleep(250 * time.Millisecond)
	})
	return srv, strings.Replace(ts.URL, "http", "ws", 1) + "/ws"
}

// p2520SealedHello is the frame an e2e-ON client sends first: AES-GCM
// ciphertext of its agent_info Envelope, sealed with the same shared token the
// server would hold if its posture were on.
func p2520SealedHello(t *testing.T, token, name string) []byte {
	t.Helper()
	mgr := crypto.NewManager(token, true)
	if !mgr.IsActive() {
		t.Fatal("sealed-client setup: e2e manager inactive")
	}
	info := protocol.AgentInfo{
		Name:            name,
		Version:         "1.19.1",
		OS:              "linux",
		Arch:            "amd64",
		Mode:            "outbound",
		ProtocolVersion: "2",
	}
	raw, err := json.Marshal(info)
	if err != nil {
		t.Fatal(err)
	}
	plain, err := json.Marshal(protocol.Envelope{ID: "agent-info", Type: "agent_info", Result: raw})
	if err != nil {
		t.Fatal(err)
	}
	cipher, err := mgr.Encrypt(plain)
	if err != nil {
		t.Fatal(err)
	}
	return cipher
}

// TestP2520_SealedFrameOnE2EOffServerNamesPosture — D-1. The log names the
// cause; the client gets a typed refusal frame and a 1008 close instead of a
// bare 1006; the agent is never registered.
func TestP2520_SealedFrameOnE2EOffServerNamesPosture(t *testing.T) {
	_, wsURL := p2520StartE2EOffWSServer(t)

	var logBuf bytes.Buffer
	prev := log.Writer()
	log.SetOutput(&logBuf)
	defer log.SetOutput(prev)

	conn := p2312Dial(t, wsURL)
	if err := conn.WriteMessage(websocket.BinaryMessage, p2520SealedHello(t, "test-token", "p2520-sealed-agent")); err != nil {
		t.Fatalf("first-frame write: %v", err)
	}

	// The typed refusal frame arrives first (channel 0, forward_refused).
	body := p2702rAwaitControl(t, conn, "forward_refused")
	if got, _ := body["code"].(string); got != refusalE2EPostureMismatch {
		t.Fatalf("refusal code: got %q, want %q (%v)", got, refusalE2EPostureMismatch, body)
	}
	if reason, _ := body["reason"].(string); !strings.Contains(reason, "--e2e=true") || !strings.Contains(reason, "--e2e=false") {
		t.Fatalf("refusal reason must name both remediations: %q", reason)
	}

	// Then a real close frame with a status code — not an abrupt drop.
	_, _, err := conn.ReadMessage()
	var closeErr *websocket.CloseError
	if !websocket.IsCloseError(err, websocket.ClosePolicyViolation) {
		t.Fatalf("want close 1008 (ClosePolicyViolation), got %v", err)
	}
	if !isCloseErr(err, &closeErr) || !strings.Contains(closeErr.Text, "posture mismatch") {
		t.Fatalf("close reason must name the posture: %v", err)
	}

	logs := p2312WaitForLog(t, &logBuf, "[server] posture-mismatch:")
	if !strings.Contains(logs, "e2e posture mismatch") {
		t.Fatalf("posture line must name the cause: %s", logs)
	}
	if !strings.Contains(logs, "server e2e=off") {
		t.Fatalf("posture line must state the measured server posture: %s", logs)
	}
	// The old detail line stays as the secondary detail beside the new one.
	if !strings.Contains(logs, "expected relay registration on channel 0") {
		t.Fatalf("secondary detail line dropped: %s", logs)
	}
	if strings.Contains(logs, "agent connected: p2520-sealed-agent") {
		t.Fatalf("a sealed hello must never register on an e2e-off server: %s", logs)
	}
}

// TestP2520_GenuineRelayFrameStillRegisters — D-2. The fix must not move what
// the relay path accepts: a real channel-0 relay_register on an e2e-OFF server
// registers exactly as before, and no posture-mismatch line is emitted.
func TestP2520_GenuineRelayFrameStillRegisters(t *testing.T) {
	_, wsURL := p2520StartE2EOffWSServer(t)

	var logBuf bytes.Buffer
	prev := log.Writer()
	log.SetOutput(&logBuf)
	defer log.SetOutput(prev)

	conn := p2312Dial(t, wsURL)

	reg := struct {
		Type    string `json:"type"`
		RelayID string `json:"relay_id"`
		Token   string `json:"token"`
	}{Type: "relay_register", RelayID: "p2520-relay-1", Token: "test-token"}
	payload, err := json.Marshal(reg)
	if err != nil {
		t.Fatal(err)
	}
	frame := make([]byte, 5)
	frame[0] = 0x7B
	frame = append(frame, payload...)
	if err := conn.WriteMessage(websocket.BinaryMessage, frame); err != nil {
		t.Fatalf("relay register write: %v", err)
	}

	logs := p2312WaitForLog(t, &logBuf, "relay connected: id=p2520-relay-1")
	if strings.Contains(logs, "posture-mismatch") {
		t.Fatalf("a valid relay registration must not read as a posture mismatch: %s", logs)
	}
}

// isCloseErr unwraps err into *websocket.CloseError for reason-text inspection.
func isCloseErr(err error, out **websocket.CloseError) bool {
	if ce, ok := err.(*websocket.CloseError); ok {
		*out = ce
		return true
	}
	return false
}
