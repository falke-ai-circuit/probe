package server

// P31-33 action 1 — the refusal reaches a REAL agent through a REAL relay.
//
// At 487ca5e the server wrote a complete forward_refused on channel 0 and the
// relay's dispatchFromServer discarded it in a bare `continue`: the code
// existed on the wire and reached nobody it was about. Measured end-to-end
// (P31-29, real relay.New/Run + real agent):
//
//	AGENT OBSERVED: err=read tcp ...: i/o timeout   data=""
//	RELAY STATUS:   downstream.agents=[{channel:2, kind:agent}]
//
// — told nothing, never closed, the relay still counting the channel.
//
// Everything here is loopback and production code: one real server, one real
// relay, one real agent. The agent's OWN log is the assertion, because "named on
// the wire" is only true if the party the code is about can read it.

import (
	"fmt"
	"log"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/falke-ai-circuit/probe/internal/agent"
	"github.com/falke-ai-circuit/probe/internal/relay"
)

// p3133LogSink captures the process log while a cell runs. Writes come from
// server, relay and agent goroutines, so the buffer is guarded. The package has
// no t.Parallel calls (verified: zero), so a process-wide SetOutput is safe
// here for the same reason the existing log-quoting cells use it.
type p3133LogSink struct {
	mu  sync.Mutex
	buf strings.Builder
}

func (s *p3133LogSink) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.buf.Write(p)
}

func (s *p3133LogSink) contains(sub string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return strings.Contains(s.buf.String(), sub)
}

func (s *p3133LogSink) String() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.buf.String()
}

// p3133CaptureLog redirects the standard logger into a sink for the cell.
func p3133CaptureLog(t *testing.T) *p3133LogSink {
	t.Helper()
	sink := &p3133LogSink{}
	prev := log.Writer()
	log.SetOutput(sink)
	t.Cleanup(func() { log.SetOutput(prev) })
	return sink
}

// TestP3133_RealRelayForwardsRefusalToTheAgent is acceptance cell 3.
//
// A revoked agent dials a real relay; the server refuses its channel; the relay
// must hand the code to the agent and close its socket. RED at 487ca5e on both
// halves: the log never names the code and the relay keeps the channel.
func TestP3133_RealRelayForwardsRefusalToTheAgent(t *testing.T) {
	srv, ts, cleanup := p2104Server(t)
	defer cleanup()

	const (
		relayID = "p3133-real-relay"
		bare    = "p3133-real-revoked"
	)
	p3120Deny(t, srv, bare)

	sink := p3133CaptureLog(t)

	addr := p2108FreeAddr(t)
	r := relay.New(relay.Config{
		UpstreamURL:        "ws" + strings.TrimPrefix(ts.URL, "http") + "/ws",
		ListenAddr:         addr,
		Token:              "test-token",
		RelayID:            relayID,
		MaxAgents:          10,
		AllowAnyDownstream: true,
	})
	go func() { _ = r.Run() }()
	t.Cleanup(r.Stop)
	p2108WaitFor(t, 5*time.Second, "relay "+relayID+" listening", func() bool {
		resp, err := http.Get("http://" + addr + "/health")
		if err != nil {
			return false
		}
		defer resp.Body.Close()
		return resp.StatusCode == http.StatusOK
	})

	// The real agent, behind the real relay, under the revoked name.
	a := agent.New(agent.Config{
		URL:        "ws://" + addr + "/ws",
		Mode:       "outbound",
		Token:      "test-token",
		Name:       bare,
		BackoffMin: 200 * time.Millisecond,
		BackoffMax: 400 * time.Millisecond,
	})
	go func() { _ = a.Run() }()
	t.Cleanup(a.Stop)

	// (a) the agent's OWN log names the code the operator set.
	p2108WaitFor(t, 8*time.Second, "the agent's log to name the refusal code", func() bool {
		return sink.contains(RefusalAgentRevoked)
	})
	if !sink.contains("[policy] admission refused") {
		t.Fatalf("the code reached the log but not through the refusal reader — "+
			"the agent cannot classify it as a policy answer. log:\n%s", sink.String())
	}

	// (b) nothing registered on the server.
	composed := relayIDPrefix + relayID + "/" + bare
	if p2104RegistryHas(srv, composed) {
		t.Fatalf("revoked agent %s registered through a real relay", composed)
	}

	// (c) the relay released the channel: its own downstream count is zero, so
	// the client is not sitting on a slot after being told no.
	p2108WaitFor(t, 5*time.Second, "the relay to release the refused channel", func() bool {
		return r.Status().Downstream.Channels == 0
	})

	// (d) and it is not the old silent shape: no bare "i/o timeout with no
	// data" for this client. The relay closes with a frame, not a hang.
	if strings.Contains(sink.String(), "first message read error") {
		t.Fatalf("the refusal took the read-timeout path instead of the named one:\n%s", sink.String())
	}
}

// TestP3133_RealRelayRevokeClosesTheAgentsSocket is acceptance cell 5 through a
// real relay: revoke terminates the session AND the relay's slot is released.
// At 487ca5e the server-side teardown was complete while the agent kept an open
// socket and the relay kept counting the channel.
func TestP3133_RealRelayRevokeClosesTheAgentsSocket(t *testing.T) {
	srv, ts, cleanup := p2104Server(t)
	defer cleanup()

	const (
		relayID = "p3133-real-revoke"
		bare    = "p3133-live-victim"
	)
	sink := p3133CaptureLog(t)

	addr := p2108FreeAddr(t)
	r := relay.New(relay.Config{
		UpstreamURL:        "ws" + strings.TrimPrefix(ts.URL, "http") + "/ws",
		ListenAddr:         addr,
		Token:              "test-token",
		RelayID:            relayID,
		MaxAgents:          10,
		AllowAnyDownstream: true,
	})
	go func() { _ = r.Run() }()
	t.Cleanup(r.Stop)
	p2108WaitFor(t, 5*time.Second, "relay listening", func() bool {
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
		BackoffMin: 500 * time.Millisecond,
		BackoffMax: 500 * time.Millisecond,
	})
	go func() { _ = a.Run() }()
	t.Cleanup(a.Stop)

	composed := relayIDPrefix + relayID + "/" + bare
	p2108WaitFor(t, 10*time.Second, "the relayed agent to register", func() bool {
		return p2104RegistryHas(srv, composed)
	})
	p2108WaitFor(t, 5*time.Second, "the relay to count the live channel", func() bool {
		return r.Status().Downstream.Channels == 1
	})

	rec := httptest.NewRecorder()
	req := httptest.NewRequest("POST", "/api/v1/agents/"+bare+"/revoke", nil)
	srv.mux.ServeHTTP(rec, req)
	if rec.Code != 200 {
		t.Fatalf("revoke handler: status %d, body %s", rec.Code, rec.Body.String())
	}

	// The relay's slot is released…
	p2108WaitFor(t, 8*time.Second, "the relay to release the revoked channel", func() bool {
		return r.Status().Downstream.Channels == 0
	})
	// …and the client was TOLD, in the code's own name.
	p2108WaitFor(t, 8*time.Second, "the agent's log to name the revocation code", func() bool {
		return sink.contains(RefusalAgentRevoked)
	})
	if p3120AgentActive(srv, composed) {
		t.Fatalf("%s is still active server-side after revocation", composed)
	}
}

// p3133StatusLine is a debugging aid the cells print on failure.
func p3133StatusLine(r *relay.Relay) string {
	st := r.Status()
	return fmt.Sprintf("relay=%s upstream=%s channels=%d agents=%v",
		st.RelayID, st.Upstream.State, st.Downstream.Channels, st.Downstream.Agents)
}
