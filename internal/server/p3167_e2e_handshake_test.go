package server

// P31-67 — THE RELAYED SEALED HANDSHAKE COMPLETES WITH THE E2E POSTURE ACTIVE.
//
// P31-66 §6 measured the gap with two probes at aaff70d: with E2E on at both
// ends the client could not open its fleet-sealed challenge and fell back to a
// plaintext dial ("endpoint did not answer the sealed offer"); with E2E on
// server-side only, the plaintext hello was refused E2E_KEY_REQUIRED. A canary
// green on the E2E-off configuration was therefore a green on the wrong
// configuration.
//
// WHAT MOVED. internal/agent's handshake reader now accepts a FLEET-SEALED
// frame inside the handshake window (there is no L3 record yet — the handshake
// is what creates it), and writes its own sec_finish under the same key when
// the peer's challenge arrived sealed. Nothing outside the handshake grew a
// fleet-key retry: see TestP3167_NoFleetFallbackAfterRecord in internal/agent.
//
// THE TWO CELLS HERE ARE OPPOSITE ARMS OF THE SAME POSTURE:
//
//	1. a negotiating agent on an E2E-active server COMPLETES and lands an L3
//	   record under relay/<link>/<name> — the configuration that failed;
//	2. a genuinely PLAINTEXT agent on the same server is still refused with
//	   E2E_KEY_REQUIRED and registers nothing — the cell that stops the fix
//	   from becoming a posture hole.

import (
	"bytes"
	"log"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/falke-ai-circuit/probe/internal/agent"
	"github.com/falke-ai-circuit/probe/internal/relay"
)

// p3167CaptureLog redirects the process log for the duration of one cell and
// returns the buffer. Same mechanism p2312 uses; the cells here are not
// parallel, so one writer is the whole set.
func p3167CaptureLog(t *testing.T) *bytes.Buffer {
	t.Helper()
	var buf bytes.Buffer
	prev := log.Writer()
	log.SetOutput(&buf)
	t.Cleanup(func() { log.SetOutput(prev) })
	return &buf
}

func p3167WaitForLog(t *testing.T, buf *bytes.Buffer, needle string, d time.Duration) string {
	t.Helper()
	deadline := time.Now().Add(d)
	for time.Now().Before(deadline) {
		if s := buf.String(); strings.Contains(s, needle) {
			return s
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatalf("log line %q never appeared within %v; log=%q", needle, d, buf.String())
	return ""
}

// TestP3167_E2EActiveRelayedHandshakeCompletes is the before/after cell: the
// exact configuration P31-66 §6 measured as failing at aaff70d. The rig is
// p3151StartRigWithPosture's, with E2E ACTIVE on the server and on the agent,
// and the sealed handshake still offered — no second rig implementation.
func TestP3167_E2EActiveRelayedHandshakeCompletes(t *testing.T) {
	logs := p3167CaptureLog(t)
	rig := p3151StartRigWithPosture(t, p3151Token, p3151NegotiateE2E)

	// The rig builder waits for the registration and runs p3151AssertNegotiated
	// on this posture; these are the facts the cell itself is about.
	if !p2104RegistryHas(rig.srv, rig.composed) {
		t.Fatalf("FIXTURE: %q did not register on an E2E-active relayed chain", rig.composed)
	}
	rec := rig.srv.l3Session(rig.composed)
	if rec == nil {
		t.Logf("log=%s", logs.String())
		t.Fatalf("no L3 record under %q — the handshake did not complete with E2E active", rig.composed)
	}
	if got := rig.srv.AgentSecState(rig.composed); got != AgentSecStateSealed {
		t.Logf("log=%s", logs.String())
		t.Fatalf("server sec_state for %s = %q, want %q", rig.composed, got, AgentSecStateSealed)
	}
	if got := rig.srv.AgentPayloadSeal(rig.composed); got != PayloadSealV1 {
		t.Fatalf("payload_seal for %s = %q, want %q", rig.composed, got, PayloadSealV1)
	}
	if got := rig.a.SecState(); got != "sealed" {
		t.Fatalf("agent SecState = %q, want sealed", got)
	}

	// ACCEPTANCE B, quoted from the run rather than asserted by silence: the
	// exchange reached its terminus, and the downgrade line was never written.
	p3167WaitForLog(t, logs, "sealed session negotiated for "+rig.composed, 10*time.Second)
	if s := logs.String(); strings.Contains(s, "will dial plaintext") {
		t.Fatalf("the agent logged the plaintext downgrade on an E2E-active sealed chain; log=%q", s)
	}
	t.Logf("e2e-active relayed handshake completed: %q sealed, payload_seal=%q", rig.composed, PayloadSealV1)
}

// TestP3167_E2EActiveStillRefusesPlaintextPeer is the posture floor. The agent
// here has NO AgentSec and NO E2E: it writes the same cleartext agent_info a
// v1.20.5 fleet writes. The E2E-active server must answer E2E_KEY_REQUIRED and
// admit nothing — if the handshake change ever turns that refusal into an
// admission, this cell reds by name.
func TestP3167_E2EActiveStillRefusesPlaintextPeer(t *testing.T) {
	logs := p3167CaptureLog(t)

	srv := NewServer("", p3151Token, t.TempDir()+"/registry.json")
	srv.mux = http.NewServeMux()
	srv.mux.HandleFunc("/ws", srv.handleWebSocket)
	srv.SetE2E(p3151Token, true)
	if err := srv.SetAgentSec(AgentSecDual); err != nil {
		t.Fatalf("SetAgentSec(dual): %v", err)
	}
	ts := httptest.NewServer(srv.mux)
	t.Cleanup(func() {
		ts.Close()
		srv.registry.Stop()
		time.Sleep(250 * time.Millisecond)
	})

	relayAddr := p2108FreeAddr(t)
	r := relay.New(relay.Config{
		UpstreamURL:        "ws://" + strings.TrimPrefix(ts.URL, "http://") + "/ws",
		ListenAddr:         relayAddr,
		Token:              p3151Token,
		RelayID:            p3151RelayID,
		AllowAnyDownstream: true,
	})
	go func() { _ = r.Run() }()
	t.Cleanup(r.Stop)
	p2108WaitFor(t, 5*time.Second, "relay listening on "+relayAddr, func() bool {
		resp, err := http.Get("http://" + relayAddr + "/health")
		if err != nil {
			return false
		}
		_ = resp.Body.Close()
		return resp.StatusCode == http.StatusOK
	})

	// TRULY PLAINTEXT: E2E off on the client, no AgentSec, no pin, no minter.
	a := agent.New(agent.Config{
		URL:        "ws://" + relayAddr + "/ws",
		Mode:       "outbound",
		Token:      p3151Token,
		Name:       p3151AgentName,
		StateDir:   t.TempDir(),
		E2EEnabled: false,
		BackoffMin: 50 * time.Millisecond,
		BackoffMax: 200 * time.Millisecond,
	})
	go func() { _ = a.Run() }()
	t.Cleanup(a.Stop)

	s := p3167WaitForLog(t, logs, "REFUSED: E2E_KEY_REQUIRED (plaintext frame, posture active)", 15*time.Second)
	_ = s
	composed := "relay/" + p3151RelayID + "/" + p3151AgentName
	if p2104RegistryHas(srv, composed) {
		t.Fatalf("POSTURE HOLE: a plaintext peer registered as %q on an E2E-active server", composed)
	}
	if got := srv.AgentSecState(composed); got == AgentSecStateSealed {
		t.Fatalf("POSTURE HOLE: plaintext peer %q reads sealed", composed)
	}
	t.Logf("plaintext peer refused with E2E_KEY_REQUIRED on the same E2E-active server; %q admits nothing", composed)
}
