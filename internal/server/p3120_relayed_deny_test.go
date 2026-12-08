package server

// P31-F3 — relayed agents are deny-checked, and a revoke terminates live
// sessions.
//
// The defect (measured at 198fd0b): IsAgentRevoked had exactly one production
// call site (server_ws.go:275). An agent arriving through a relay was never
// checked, and a raw check at the relay path could never have fired anyway —
// the deny list holds BARE names while the relay composes
// relay/<relayID>/<name>.
//
// The acceptance cell is TestP3120_RelayedRevokedAgentRefused: it is RED at
// 198fd0b (the relayed agent registers) and GREEN after this unit (the channel
// is refused by name and never becomes live). The remaining cells are the
// negatives that keep the fix from over-blocking, and the teardown half that
// makes "revoked" mean terminated now.

import (
	"encoding/json"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/falke-ai-circuit/probe/internal/protocol"
	"github.com/gorilla/websocket"
)

// p3120Deny installs a deny-list entry and returns the server's view of it.
func p3120Deny(t *testing.T, srv *Server, bare string) {
	t.Helper()
	if err := srv.revokedAgents.Revoke(bare); err != nil {
		t.Fatalf("seed deny list with %q: %v", bare, err)
	}
	if !srv.IsAgentRevoked(bare) {
		t.Fatalf("deny list does not hold %q after Revoke — the test would prove nothing", bare)
	}
}

// p3120AgentActive reports whether the registry holds an ACTIVE row for the
// id. Unregister deliberately keeps the row and flips status (registry.go:266)
// so absence is the wrong probe for a teardown: the question is whether the
// record still claims a live connection.
func p3120AgentActive(srv *Server, id string) bool {
	for _, rec := range srv.registry.ListAgents() {
		if rec.AgentID == id && rec.Status == "active" {
			return true
		}
	}
	return false
}

// p3120OpenChannel opens one relay channel and sends an agent_info
// registration on it, exactly as internal/relay.pipeAgentToServer does.
func p3120OpenChannel(t *testing.T, conn *websocket.Conn, magic byte, chanID uint32, name string) {
	t.Helper()
	open, _ := json.Marshal(map[string]interface{}{
		"type": "channel_open", "channel_id": chanID, "relay_id": "x",
	})
	if err := conn.WriteMessage(websocket.BinaryMessage, p2104Frame(magic, 0, open)); err != nil {
		t.Fatalf("send channel_open %d: %v", chanID, err)
	}
	info, _ := json.Marshal(protocol.AgentInfo{Name: name, Version: "v-test", OS: "linux", Arch: "amd64"})
	env, _ := json.Marshal(protocol.Envelope{ID: "reg-1", Type: "agent_info", Result: info})
	if err := conn.WriteMessage(websocket.BinaryMessage, p2104Frame(magic, chanID, env)); err != nil {
		t.Fatalf("send agent_info %q: %v", name, err)
	}
}

// p3120RelayRegistration opens a relay socket under relayID.
func p3120RelayRegistration(t *testing.T, ts *httptest.Server, magic byte, relayID string) *websocket.Conn {
	t.Helper()
	return p2104RelayRegistration(t, ts, magic, map[string]interface{}{
		"type": "relay_register", "relay_id": relayID,
	})
}

// ---------------------------------------------------------------------------
// (a) the canonicalisation helper
// ---------------------------------------------------------------------------

// TestP3120_CanonicalAgentID pins the three shapes the resolver must tell
// apart, including the two it must REFUSE to answer for.
func TestP3120_CanonicalAgentID(t *testing.T) {
	cases := []struct {
		name    string
		id      string
		relayID string
		want    string
		wantOK  bool
	}{
		{"relayed form", "relay/fwd-server-7b2fadc8c3ca/nest-proof", "fwd-server-7b2fadc8c3ca", "nest-proof", true},
		{"direct form unchanged", "vegas-c2022", "", "vegas-c2022", true},
		{"nested relay id keeps its slashes", "relay/outer/relay/inner/agent-1", "outer/relay/inner", "agent-1", true},
		{"other link's namespace", "relay/other-link/nest-proof", "fwd-server-7b2fadc8c3ca", "", false},
		{"empty name after prefix", "relay/link-1/", "link-1", "", false},
		{"bare id under a relay context", "nest-proof", "link-1", "", false},
		{"empty id", "", "", "", false},
		{"empty id under a relay context", "", "link-1", "", false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, ok := canonicalAgentID(tc.id, tc.relayID)
			if got != tc.want || ok != tc.wantOK {
				t.Fatalf("canonicalAgentID(%q, %q) = (%q, %v), want (%q, %v)",
					tc.id, tc.relayID, got, ok, tc.want, tc.wantOK)
			}
		})
	}
}

// TestP3120_AgentRevokedFailsClosed proves an id the resolver cannot name is
// answered as DENIED, not admitted: the relay context is the only thing that
// can prove a composed id is somebody else's, and without it the safe answer
// is refusal.
func TestP3120_AgentRevokedFailsClosed(t *testing.T) {
	srv, cleanup := newV1TestServer(t)
	defer cleanup()

	if bare, revoked := srv.agentRevoked("relay/link-1/a1", "link-1"); revoked || bare != "a1" {
		t.Fatalf("listed-free agent: (%q, %v), want (a1, false)", bare, revoked)
	}
	if bare, revoked := srv.agentRevoked("a1", "link-1"); !revoked || bare != "" {
		t.Fatalf("uncanonicalisable id: (%q, %v), want (\"\", true) — fail closed", bare, revoked)
	}
	if _, revoked := srv.agentRevoked("", ""); !revoked {
		t.Fatal("empty id admitted — an identity check that cannot name the peer must refuse")
	}
	// The composed spelling is consulted too, so an operator who revoked one
	// relayed instance denies exactly that instance.
	p3120Deny(t, srv, "relay/link-1/a2")
	if _, revoked := srv.agentRevoked("relay/link-1/a2", "link-1"); !revoked {
		t.Fatal("revocation of the composed id was not honoured")
	}
}

// ---------------------------------------------------------------------------
// (d)(i) ACCEPTANCE: a relayed agent whose BARE name is denied is refused
// ---------------------------------------------------------------------------

func TestP3120_RelayedRevokedAgentRefused(t *testing.T) {
	srv, ts, cleanup := p2104Server(t)
	defer cleanup()

	const (
		relayID = "fwd-server-7b2fadc8c3ca"
		bare    = "nest-proof"
	)
	p3120Deny(t, srv, bare)

	conn := p3120RelayRegistration(t, ts, 0x51, relayID)
	defer conn.Close()
	p3120OpenChannel(t, conn, 0x51, 3, bare)

	ctrl := p2104ReadControl(t, conn)
	if ctrl["code"] != RefusalAgentRevoked {
		t.Fatalf("refusal code = %v, want %s", ctrl["code"], RefusalAgentRevoked)
	}
	if got, _ := ctrl["channel_id"].(float64); uint32(got) != 3 {
		t.Fatalf("refusal channel_id = %v, want 3 (the refused channel, not the link)", ctrl["channel_id"])
	}
	reason, _ := ctrl["reason"].(string)
	if !containsAll(reason, bare, relayID) {
		t.Fatalf("refusal reason %q does not name both the bare name (%s) and the link (%s)", reason, bare, relayID)
	}
	t.Logf("relayed revocation refusal quoted: %s", reason)

	// The named refusal must be the WHOLE effect: nothing registered, no live
	// session, no route. A refused channel that still leaves a row behind
	// answers commands for an agent the operator denied.
	composed := relayIDPrefix + relayID + "/" + bare
	if p3120AgentActive(srv, composed) {
		t.Fatalf("revoked relayed agent registered as %s after a named refusal", composed)
	}
	srv.mu.RLock()
	_, live := srv.conns[composed]
	srv.mu.RUnlock()
	if live {
		t.Fatalf("revoked relayed agent %s holds a live conns entry", composed)
	}
	if _, ok := srv.relayRouteFor(composed); ok {
		t.Fatalf("revoked relayed agent %s holds a relay route", composed)
	}
}

// ---------------------------------------------------------------------------
// (d)(ii) the direct path does not regress
// ---------------------------------------------------------------------------

func TestP3120_DirectRevokedAgentStillRefused(t *testing.T) {
	srv, ts, cleanup := p2104Server(t)
	defer cleanup()

	const bare = "direct-revoked"
	p3120Deny(t, srv, bare)

	conn := p2104DialAgent(t, ts, bare)
	defer conn.Close()

	// P31-122 (A4) — THE CONTRACT MOVED, and this cell moved with it.
	//
	// Until this unit the assertion was "the socket closed, and NOTHING was
	// written" (t.Fatal on any payload). That pinned a silence which was only
	// defensible while the relay leg could not deliver a refusal either: with
	// both legs mute, a revoked agent at least got a consistent answer.
	// P31-122 seals and delivers the refusal on both legs, so the silence here
	// became the inconsistency — the same agent learns FORWARD_AGENT_REVOKED
	// through a relay and sees an unexplained redial loop when it dials direct.
	//
	// The cell is INVERTED, not deleted: it still proves the deny path fires
	// (nothing registers, the socket dies), and it now additionally proves the
	// agent is TOLD. What must never come back is the payload-free close.
	conn.SetReadDeadline(time.Now().Add(2 * time.Second))
	_, data, err := conn.ReadMessage()
	conn.SetReadDeadline(time.Time{})
	if err != nil {
		t.Fatalf("direct agent on the deny list was CLOSED WITHOUT A REFUSAL (%v) — a revoked agent that is "+
			"told nothing cannot tell revocation from a broken endpoint, and the relay leg tells it: "+
			"the two transports must answer one way", err)
	}
	var env protocol.Envelope
	if jerr := json.Unmarshal(data, &env); jerr != nil {
		t.Fatalf("refusal frame does not decode as an Envelope: %v (%q)", jerr, data)
	}
	if env.Type != "error" || env.Error == nil {
		t.Fatalf("refusal frame is not an error envelope: %+v", env)
	}
	if env.Error.Code != RefusalAgentRevoked {
		t.Fatalf("refusal code = %q, want %q", env.Error.Code, RefusalAgentRevoked)
	}
	// And it is closed after being told: a refusal that leaves the socket live
	// is the "orphaned, not terminated" shape P31-29 measured for revoke.
	conn.SetReadDeadline(time.Now().Add(2 * time.Second))
	_, _, cerr := conn.ReadMessage()
	conn.SetReadDeadline(time.Time{})
	if cerr == nil {
		t.Fatal("revoked direct agent was told why but the socket stayed open — a refusal is terminal")
	}
	time.Sleep(100 * time.Millisecond) // let the arrival goroutine finish
	if p2104RegistryHas(srv, bare) {
		t.Fatalf("revoked direct agent %s registered", bare)
	}
}

// ---------------------------------------------------------------------------
// (d)(iii) no over-blocking: an unlisted agent still registers through a relay
// ---------------------------------------------------------------------------

func TestP3120_RelayedUnlistedAgentRegisters(t *testing.T) {
	srv, ts, cleanup := p2104Server(t)
	defer cleanup()

	const relayID = "fwd-server-unlisted"
	// A deny list that exists and holds OTHER names: the negative control is
	// only meaningful when the list is non-empty.
	p3120Deny(t, srv, "some-other-agent")

	conn := p3120RelayRegistration(t, ts, 0x52, relayID)
	defer conn.Close()
	p3120OpenChannel(t, conn, 0x52, 4, "innocent-agent")

	composed := relayIDPrefix + relayID + "/innocent-agent"
	p2104Wait(t, "relayed registration of an unlisted agent", func() bool {
		return p2104RegistryHas(srv, composed)
	})
	if _, ok := srv.relayRouteFor(composed); !ok {
		t.Fatalf("unlisted relayed agent %s registered without a route", composed)
	}
}

// ---------------------------------------------------------------------------
// (d)(iv) revoke-while-connected drops the session
// ---------------------------------------------------------------------------

// TestP3120_RevokeDropsLiveRelayedSession proves the revoke handler closes the
// channel a revoked agent is already running on. Before this unit the handler
// wrote the deny list and answered 200 — the agent kept every capability until
// it chose to reconnect.
func TestP3120_RevokeDropsLiveRelayedSession(t *testing.T) {
	srv, ts, cleanup := p2104Server(t)
	defer cleanup()

	const (
		relayID = "fwd-server-live"
		bare    = "live-victim"
		chanID  = uint32(5)
	)
	conn := p3120RelayRegistration(t, ts, 0x53, relayID)
	defer conn.Close()
	p3120OpenChannel(t, conn, 0x53, chanID, bare)

	composed := relayIDPrefix + relayID + "/" + bare
	p2104Wait(t, "live relayed registration", func() bool { return p2104RegistryHas(srv, composed) })

	if _, ok := srv.relayRouteFor(composed); !ok {
		t.Fatalf("%s has no route before the revoke — nothing to tear down", composed)
	}

	rec := httptest.NewRecorder()
	req := httptest.NewRequest("POST", "/api/v1/agents/"+bare+"/revoke", nil)
	srv.mux.ServeHTTP(rec, req)
	if rec.Code != 200 {
		t.Fatalf("revoke handler: status %d, body %s", rec.Code, rec.Body.String())
	}
	if !srv.IsAgentRevoked(bare) {
		t.Fatalf("%s not on the deny list after a 200", bare)
	}

	p2104Wait(t, "the live relayed session to be dropped", func() bool {
		if p3120AgentActive(srv, composed) {
			return false
		}
		srv.mu.RLock()
		_, live := srv.conns[composed]
		srv.mu.RUnlock()
		return !live
	})
	if _, ok := srv.relayRouteFor(composed); ok {
		t.Fatalf("%s still holds a route after revocation — commands would still be delivered", composed)
	}

	// The channel itself is gone, so a later frame on it is refused as
	// unknown rather than dispatched to a revoked identity.
	var stillOpen bool
	srv.relayMu.RLock()
	rs := srv.relays[relayID]
	srv.relayMu.RUnlock()
	if rs != nil {
		rs.channelsMu.RLock()
		_, stillOpen = rs.channels[chanID]
		rs.channelsMu.RUnlock()
	}
	if stillOpen {
		t.Fatalf("channel %d is still in the link's channel map after revocation", chanID)
	}
}

// TestP3120_RevokeDropsLiveDirectSession covers the same teardown on the direct
// transport: the socket is closed, not merely marked.
func TestP3120_RevokeDropsLiveDirectSession(t *testing.T) {
	srv, ts, cleanup := p2104Server(t)
	defer cleanup()

	const bare = "direct-live-victim"
	conn := p2104DialAgent(t, ts, bare)
	defer conn.Close()

	p2104Wait(t, "direct registration", func() bool { return p2104RegistryHas(srv, bare) })

	rec := httptest.NewRecorder()
	req := httptest.NewRequest("POST", "/api/v1/agents/"+bare+"/revoke", nil)
	srv.mux.ServeHTTP(rec, req)
	if rec.Code != 200 {
		t.Fatalf("revoke handler: status %d, body %s", rec.Code, rec.Body.String())
	}

	// A revoked live socket must be closed by the server, not left to answer.
	conn.SetReadDeadline(time.Now().Add(2 * time.Second))
	_, _, err := conn.ReadMessage()
	conn.SetReadDeadline(time.Time{})
	if err == nil {
		t.Fatal("live direct session of a revoked agent was not closed")
	}
	p2104Wait(t, "the direct session's registry row to go inactive", func() bool {
		return !p3120AgentActive(srv, bare)
	})
	if srv.sessions.GetSession(bare) != nil {
		t.Fatalf("session context for %s survived revocation", bare)
	}
}

// containsAll reports whether s contains every needle.
func containsAll(s string, needles ...string) bool {
	for _, n := range needles {
		if !strings.Contains(s, n) {
			return false
		}
	}
	return true
}
