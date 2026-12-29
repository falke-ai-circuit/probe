package server

// P31-10A — the CLIENT half, proved against the REAL server arrival path.
//
// This file lives in package server rather than package agent for one mechanical
// reason: internal/server already imports internal/agent in production
// (peers.go, p2106, p2313, p3133), so an agent-side test that imported
// internal/server would be an import cycle. The assertions are still about the
// agent's OWN code — the peer below is a production *agent.Agent driven through
// its real Run loop, not a test stub speaking the frames by hand (that stub is
// what P31-10 already had, and it is why P31-10 could not answer this unit's
// question).
//
//	TestP3110A_RealAgentNegotiatesSealedSession   the unit's acceptance:
//	                                              K2 minted, offer accepted,
//	                                              server records sec_state=sealed
//	                                              under the id it ADMITTED
//	TestP3110A_RealAgentDualFallsBackToPlaintext   the same agent, no pin -> the
//	                                              server never sees an offer it
//	                                              can complete, and the session is
//	                                              honestly labelled plaintext
//
// What these cells do NOT claim: that the payload is encrypted. The handshake
// yields keys; sealing traffic with them is the later unit, exactly as P31-12
// states for the uplink.

import (
	"encoding/hex"
	"net/http/httptest"
	"path/filepath"
	"testing"
	"time"

	"github.com/falke-ai-circuit/probe/internal/agent"
	"github.com/falke-ai-circuit/probe/internal/protocol"
	"github.com/falke-ai-circuit/probe/internal/session"
)

// p3110aE2EServer is p3110Server under dual, with its K1 loaded and the store
// directory known so a client can be handed the PINNED key rather than the key
// the peer presents.
func p3110aE2EServer(t *testing.T) (*Server, *httptest.Server, string, func()) {
	t.Helper()
	srv, ts, cleanup := p3110Server(t)
	if err := srv.SetAgentSec(AgentSecDual); err != nil {
		t.Fatalf("SetAgentSec(dual): %v", err)
	}
	// The K1 lives beside servers.json (P31-07 §3). Load it here — the same call
	// the handshake makes — so the test pins what the server will actually sign
	// with, not a second key an implementation could diverge from.
	dir := filepath.Dir(srv.serversPath())
	if _, err := session.LoadOrCreateIdentity(dir, srv.peerIdentitySnapshot().ID); err != nil {
		t.Fatalf("load server K1: %v", err)
	}
	return srv, ts, dir, cleanup
}

// TestP3110A_RealAgentNegotiatesSealedSession is THE acceptance cell of this
// unit. At the parent commit no agent in the tree could offer a sealed session:
// internal/agent had no K2 and no client for §4.1. Here a production Agent, run
// through its real dial loop, mints K2, offers, signs the transcript and
// registers — and the server's own state records `sealed` under the id it
// ADMITTED.
func TestP3110A_RealAgentNegotiatesSealedSession(t *testing.T) {
	srv, ts, dir, cleanup := p3110aE2EServer(t)
	defer cleanup()

	pin, err := session.LoadOrCreateIdentity(dir, srv.peerIdentitySnapshot().ID)
	if err != nil {
		t.Fatalf("server K1: %v", err)
	}

	const agentName = "p3110a-e2e-sealed"
	a := agent.New(agent.Config{
		URL:               p3110WSURL(ts),
		Mode:              "outbound",
		Token:             "test-token",
		Name:              agentName,
		StateDir:          t.TempDir(),
		E2EEnabled:        false,
		AgentSec:          agent.AgentSecRequire, // must not fall back
		AgentSecServerPin: hex.EncodeToString(pin.Pub),
		AgentSecMinter:    "srv-p3110a",
		BackoffMin:        20 * time.Millisecond,
		BackoffMax:        60 * time.Millisecond,
	})
	// Mint (and pin) K2 BEFORE the dial, so the server has the pin it will check
	// the offer against. This is the enrollment half of the unit's scope: the key
	// is minted once, here, and reloaded on every later start.
	k2, err := a.K2Identity()
	if err != nil {
		t.Fatalf("agent K2: %v", err)
	}
	if err := srv.SetAgentSecPin(agentName, k2.Pub); err != nil {
		t.Fatalf("pin agent K2: %v", err)
	}

	go func() { _ = a.Run() }()
	t.Cleanup(a.Stop)

	p2104Wait(t, "the sealed registration", func() bool { return p2104RegistryHas(srv, agentName) })

	if got := srv.AgentSecState(agentName); got != AgentSecStateSealed {
		t.Fatalf("server sec_state for %s = %q, want %q — the offer reached the server but its state did not record the negotiated session",
			agentName, got, AgentSecStateSealed)
	}
	if got := a.SecState(); got != "sealed" {
		t.Fatalf("agent SecState = %q, want \"sealed\" — the two ends disagree about the session they just negotiated", got)
	}

	// The record names what produced the keys, and the keys came from the shipped
	// KDF on both sides.
	srv.sec.mu.RLock()
	rec := srv.sec.sealed[agentName]
	srv.sec.mu.RUnlock()
	if rec == nil {
		t.Fatalf("no sealed session record for %s despite sec_state=sealed", agentName)
	}
	if rec.kdfName != session.DefaultKDF().Name() {
		t.Fatalf("sealed kdf = %q, want %q", rec.kdfName, session.DefaultKDF().Name())
	}

	// And it is a WORKING session, not merely a label: the socket the agent
	// sealed is still registered as its transport. (A session that registered and
	// then went deaf would pass the label assertions above.) Read the same map
	// every execution path resolves transport from — not a convenience accessor,
	// because there isn't one and inventing one here would be a second reader.
	srv.mu.RLock()
	_, live := srv.conns[agentName]
	srv.mu.RUnlock()
	if !live {
		t.Fatalf("no live connection for %s after a sealed registration", agentName)
	}
}

// TestP3110A_RealAgentDualFallsBackToPlaintext is the compatibility cell against
// a REAL server: the same production agent, same real arrival path, but the
// server has no pin for this agent — and the pin gate refuses with a named
// sealed refusal (PEER_ADMITTED_DENIED).
//
// Since P32-09F F3 a dual agent whose pinned candidate answers with a named
// sealed refusal FAILS CLOSED: it does not fall back to plaintext, does not
// press agent_info, and is not admitted. The cell keeps the refusal path proven
// — the refusal is the observable, not a missing feature.
func TestP3110A_RealAgentDualFallsBackToPlaintext(t *testing.T) {
	srv, ts, dir, cleanup := p3110aE2EServer(t)
	defer cleanup()

	pin, err := session.LoadOrCreateIdentity(dir, srv.peerIdentitySnapshot().ID)
	if err != nil {
		t.Fatalf("server K1: %v", err)
	}

	const agentName = "p3110a-e2e-unpinned"
	// The stub in package agent pins a short offer wait; this cell runs in the
	// server package and cannot reach it, so the production 3s bound applies once
	// per process. One offer, one refusal, one reconnect — that is the design.
	a := agent.New(agent.Config{
		URL:               p3110WSURL(ts),
		Mode:              "outbound",
		Token:             "test-token",
		Name:              agentName,
		StateDir:          t.TempDir(),
		E2EEnabled:        false,
		AgentSec:          agent.AgentSecDual, // fall back, do not fail
		AgentSecServerPin: hex.EncodeToString(pin.Pub),
		AgentSecMinter:    "srv-p3110a",
		BackoffMin:        20 * time.Millisecond,
		BackoffMax:        60 * time.Millisecond,
	})
	// NOTE: no SetAgentSecPin for this agent. The server's pin table does not know
	// it, so the pin gate refuses the offer with the E6 code.

	done := make(chan error, 1)
	go func() { done <- a.Run() }()
	t.Cleanup(a.Stop)

	var runErr error
	select {
	case runErr = <-done:
	case <-time.After(8 * time.Second):
		t.Fatal("dual agent with no server pin kept running after the sealed refusal; want FAIL CLOSED")
	}
	if runErr == nil {
		t.Fatal("Run() returned nil: a refused sealed handshake must not fall back to plaintext")
	}
	code, ok := agent.IsSealedRefusal(runErr)
	if !ok {
		t.Fatalf("run error = %v (%T), want a typed sealed refusal", runErr, runErr)
	}
	if code != protocol.CodePeerAdmittedDenied {
		t.Fatalf("refusal code = %q, want %q", code, protocol.CodePeerAdmittedDenied)
	}
	// The refusal is about admission: the agent must not be registered, and
	// NOTHING may be labelled sealed.
	if p2104RegistryHas(srv, agentName) {
		t.Fatal("a refused sealed handshake left a plaintext registration behind")
	}
	if got := a.SecState(); got != "plaintext" {
		t.Fatalf("agent SecState = %q after a refused offer, want \"plaintext\"", got)
	}
	// Honest absence: the refused handshake must not leave a session record the
	// server would later treat as live.
	srv.sec.mu.RLock()
	_, recorded := srv.sec.sealed[agentName]
	srv.sec.mu.RUnlock()
	if recorded {
		t.Fatal("a refused offer left a sealed session record behind")
	}
	if got := srv.AgentSecState(agentName); got == AgentSecStateSealed {
		t.Fatalf("server sec_state = %q after a refused offer, want not sealed", got)
	}
}
