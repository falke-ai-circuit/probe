package agent

// P28-03 (A-2 / A-5) — the client must not redial at zero delay after a
// post-upgrade refusal.
//
// The rig is the measured field shape: the WebSocket upgrade SUCCEEDS, the
// server reads the agent hello, writes one refusal frame, and closes. The
// success path therefore zeroes backoffAttempt, and whatever the agent does
// next is what decides the dial rate.
//
// The assertion is on DIALS OVER A FIXED WINDOW, not on a log line: a log
// assertion passes while the loop still spins. Before P28-03 the same rig drove
// thousands of dials in the window (the flat refusal frame failed to decode, so
// handleCommand was never reached); after, the count is 1.

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/gorilla/websocket"

	"github.com/falke-ai-circuit/probe/internal/protocol"
)

// p2803RefusalRig serves the refusal-and-close shape and counts dials.
func p2803RefusalRig(t *testing.T, frame []byte) (wsURL string, dials *atomic.Int64) {
	t.Helper()
	var n atomic.Int64
	up := websocket.Upgrader{CheckOrigin: func(*http.Request) bool { return true }}
	mux := http.NewServeMux()
	mux.HandleFunc("/ws", func(w http.ResponseWriter, r *http.Request) {
		n.Add(1)
		conn, err := up.Upgrade(w, r, nil)
		if err != nil {
			return
		}
		defer conn.Close()
		// The real server parses the agent hello before refusing it.
		_ = conn.SetReadDeadline(time.Now().Add(2 * time.Second))
		if _, _, err := conn.ReadMessage(); err != nil {
			return
		}
		_ = conn.WriteMessage(websocket.TextMessage, frame)
	})
	ts := httptest.NewServer(mux)
	t.Cleanup(ts.Close)
	return "ws" + strings.TrimPrefix(ts.URL, "http") + "/ws", &n
}

// p2803RunLoop drives runOutbound for window and returns the dial count.
func p2803RunLoop(t *testing.T, wsURL string, dials *atomic.Int64, window time.Duration) int64 {
	t.Helper()
	a := New(Config{
		Mode:        "outbound",
		URL:         wsURL,
		Token:       "p2803-token",
		Name:        "p2803-agent",
		Permissions: "full",
		BackoffMin:  10 * time.Millisecond,
		BackoffMax:  20 * time.Millisecond,
	})
	done := make(chan error, 1)
	go func() { done <- a.runOutbound() }()

	time.Sleep(window)
	a.Stop()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("runOutbound did not return after Stop")
	}
	got := dials.Load()
	t.Logf("dials in %v: %d (%.1f dials/s)", window, got, float64(got)/window.Seconds())
	return got
}

// TestP2803_TerminalRefusalDoesNotRedialAtZeroDelay — the nested (post-fix)
// refusal frame. One dial, then the terminal floor holds the loop.
func TestP2803_TerminalRefusalDoesNotRedialAtZeroDelay(t *testing.T) {
	frame := []byte(`{"type":"error","error":{"code":"E2E_KEY_REQUIRED","message":"server requires end-to-end encryption; agent sent a plaintext hello (E2E_KEY_REQUIRED)"}}`)
	wsURL, dials := p2803RefusalRig(t, frame)
	got := p2803RunLoop(t, wsURL, dials, 1500*time.Millisecond)
	if got == 0 {
		t.Fatal("rig never dialed — the measurement is not measuring the loop")
	}
	// The floor is 30s, so a 1.5s window can only contain the first dial.
	if got > 2 {
		t.Fatalf("client redialed %d times in 1.5s after a terminal refusal — the zero-delay reconnect path is still open", got)
	}
}

// TestP2803_LegacyFlatRefusalAlsoBacksOff — a not-yet-upgraded server still
// writes the flat frame. The tolerant decode must classify it, so a fixed
// client meeting an old server does not flood either.
func TestP2803_LegacyFlatRefusalAlsoBacksOff(t *testing.T) {
	frame := []byte(`{"type":"error","code":"E2E_KEY_REQUIRED","error":"server requires end-to-end encryption; agent sent a plaintext hello (E2E_KEY_REQUIRED)"}`)
	wsURL, dials := p2803RefusalRig(t, frame)
	got := p2803RunLoop(t, wsURL, dials, 1500*time.Millisecond)
	if got > 2 {
		t.Fatalf("client redialed %d times in 1.5s against a legacy flat refusal — decode tolerance did not reach the backoff", got)
	}
}

// TestP2803_TerminalRefusalIsClassified pins the flag the loop reads: the line
// names the code and the remediation, and takePolicyRefused reports terminal.
func TestP2803_TerminalRefusalIsClassified(t *testing.T) {
	a := New(Config{Mode: "outbound", Token: "t", Name: "p2803-classify", Permissions: "full"})
	env, err := protocol.DecodeEnvelope([]byte(`{"type":"error","error":{"code":"E2E_KEY_REQUIRED","message":"server requires end-to-end encryption"}}`))
	if err != nil {
		t.Fatalf("decode refusal: %v", err)
	}
	a.handleCommand(nil, env)
	if line, ok := policyRefusalLine(env); !ok || !strings.Contains(line, "terminal refusal") {
		t.Fatalf("policyRefusalLine = %q, %v; want a terminal-refusal line", line, ok)
	}
	refused, terminal := a.takePolicyRefused()
	if !refused || !terminal {
		t.Fatalf("takePolicyRefused = (%v,%v); want (true,true) for E2E_KEY_REQUIRED", refused, terminal)
	}
	if refused, terminal := a.takePolicyRefused(); refused || terminal {
		t.Fatal("takePolicyRefused did not clear the refusal state")
	}
}
