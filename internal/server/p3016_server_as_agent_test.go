package server

// P30-16 — a dialling server must be reachable as an agent from upstream.
//
// Measured defect (2026-11-30): from the upstream side, `exec` on the peer id
// the dialling server registered under (`radxa-e54c`) answered
// AGENT_UNAVAILABLE "not in the direct conn-map and no relay channel carries
// it". The id was real — a live relay session existed under it — but a relay
// registration carries a LINK, and the resolver reaches only a direct
// connection or a relay channel that carries an agent.
//
// The acceptance is deliberately black-box: everything below drives the two
// servers over their real HTTP/WS surfaces and never names the implementation.
// That is what makes the same file usable as the A4 falsification probe at base
// 8beb270 (where it must fail, for the measured reason) and as the GREEN proof
// on the fix.
//
// A1 exec returns exit 0 under a real principal — a topology payload alone is
//    explicitly not enough, and this test performs a real command on the host.
// A2 an id that is genuinely not commandable still refuses AGENT_UNAVAILABLE
//    with the absence sentence. Negative control included.
// A3 no wire role outside server|relay|agent appears anywhere in the payload.
// A4 the fix, not the test: at base the registry has no row for the peer id and
//    exec refuses; with the fix the same probe passes.

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"time"
)

// p3016WaitRegistered polls the upstream registry for a row. A dialling
// server's host agent registers asynchronously (it dials, then sends its
// hello), so every assertion below waits on the fact instead of sleeping.
func p3016WaitRegistered(t *testing.T, srv *Server, id string, timeout time.Duration) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		for _, rec := range srv.registry.ListAgents() {
			if rec.AgentID == id {
				return
			}
		}
		time.Sleep(25 * time.Millisecond)
	}
	t.Fatalf("agent %s never registered on the upstream within %s — the dialling server is not reachable as an agent", id, timeout)
}

// p3016AwaitConnected waits for the dialing server's peer state machine to
// reach `connected`, which is the moment adoption completed (peer_hello
// consumed).
func p3016AwaitConnected(t *testing.T, srv *Server, id string) {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		if view := srv.peerManagerFor().configView(id); view != nil && view.LinkState == peerStateConnected {
			return
		}
		time.Sleep(25 * time.Millisecond)
	}
	view := srv.peerManagerFor().configView(id)
	state := "<no runtime>"
	if view != nil {
		state = view.LinkState
	}
	t.Fatalf("peer %s never reached %q: %s", id, peerStateConnected, state)
}

// TestP3016_DiallingServerIsCommandableFromUpstream is A1 + A3.
//
// The peer id is the id the upstream already lists the host under. After
// adoption, exec on that id must run a real command on the dialling host and
// return exit 0 with a real principal — and the topology must carry that id as
// ONE node, with no role outside the closed wire vocabulary.
func TestP3016_DiallingServerIsCommandableFromUpstream(t *testing.T) {
	up := p1702StartUpstream(t)

	const peerID = "p3016-radxa-e54c"
	dialer, cleanup := p1702PeersServer(t, up, peerID)
	defer cleanup()
	t.Cleanup(func() { dialer.peerManagerFor().stopRuntime(peerID) })

	p3016AwaitConnected(t, dialer, peerID)

	// A1 (precondition): the id the operator clicks exists as an agent here.
	p3016WaitRegistered(t, up.s, peerID, 15*time.Second)

	// A1 (the actual acceptance): a real command, real output, real principal.
	status, body := p2105Post(t, up.srv, "/api/v1/agents/"+peerID+"/exec",
		`{"command":"echo p3016-alive","timeout":15}`)
	if status != http.StatusOK {
		t.Fatalf("exec on the peer id: status %d body %s (want 200 — a dialling server must be commandable from upstream)", status, body)
	}
	var got struct {
		Data struct {
			Stdout    string `json:"stdout"`
			ExitCode  int    `json:"exit_code"`
			Principal string `json:"principal"`
			TimedOut  bool   `json:"timed_out"`
		} `json:"data"`
	}
	if err := json.Unmarshal([]byte(body), &got); err != nil {
		t.Fatalf("exec body is not JSON: %s", body)
	}
	if got.Data.TimedOut {
		t.Fatalf("exec timed out: %s", body)
	}
	if got.Data.ExitCode != 0 {
		t.Fatalf("exec exit_code = %d, want 0 (body %s)", got.Data.ExitCode, body)
	}
	if !strings.Contains(got.Data.Stdout, "p3016-alive") {
		t.Fatalf("exec stdout = %q, want the command's own output (body %s)", got.Data.Stdout, body)
	}
	if strings.TrimSpace(got.Data.Principal) == "" {
		t.Fatalf("exec principal is empty: the result must state who ran the command (body %s)", body)
	}
	t.Logf("exec on peer id %s: exit=%d principal=%q stdout=%q", peerID, got.Data.ExitCode, got.Data.Principal, got.Data.Stdout)

	// A3 + the single-node requirement: one node carries the id, and no role
	// outside server|relay|agent appears.
	nodes, edges := p3001Topology(t, up.s)
	var withID []map[string]interface{}
	for _, n := range nodes {
		switch n["type"] {
		case "server", "relay", "agent":
		default:
			t.Fatalf("topology node %v carries type %v — wire roles are server|relay|agent only (A3)", n["id"], n["type"])
		}
		if n["id"] == peerID {
			withID = append(withID, n)
		}
	}
	if len(withID) != 1 {
		t.Fatalf("topology carries %d nodes with id %s, want exactly 1 (ids: %v)", len(withID), peerID, p3001IDs(nodes))
	}
	// The node the operator clicks for this host must be the one that now
	// resolves. Its own children/edges are unchanged; only commandability moved.
	if kind, _ := withID[0]["type"].(string); kind != "relay" {
		t.Fatalf("peer node %s has type %q, want \"relay\" (the peer square the operator clicks)", peerID, kind)
	}
	// The edge that reaches it is still emitted, so the graph stays connected.
	found := false
	for _, e := range edges {
		if to, _ := e["to"].(string); to == peerID {
			found = true
			break
		}
	}
	if !found {
		t.Fatalf("no edge reaches peer node %s (edges=%v)", peerID, edges)
	}
}

// TestP3016_UncommandableIDsStillRefuse is A2 — the honesty guarantee must
// survive the fix. An id with no connection and no channel still answers
// AGENT_UNAVAILABLE with the absence sentence, never a new silent success and
// never a fabricated route.
func TestP3016_UncommandableIDsStillRefuse(t *testing.T) {
	up := p1702StartUpstream(t)

	const peerID = "p3016-refusal-dialer"
	dialer, cleanup := p1702PeersServer(t, up, peerID)
	defer cleanup()
	t.Cleanup(func() { dialer.peerManagerFor().stopRuntime(peerID) })

	p3016AwaitConnected(t, dialer, peerID)
	p3016WaitRegistered(t, up.s, peerID, 15*time.Second)

	const bogus = "p3016-nobody-has-this-id"
	status, body := p2105Post(t, up.srv, "/api/v1/agents/"+bogus+"/exec",
		`{"command":"echo should-not-run","timeout":5}`)
	if status != http.StatusServiceUnavailable {
		t.Fatalf("exec on a bogus id: status %d body %s (want 503)", status, body)
	}
	var refusal struct {
		Error struct {
			Code    string `json:"code"`
			Message string `json:"message"`
		} `json:"error"`
	}
	if err := json.Unmarshal([]byte(body), &refusal); err != nil {
		t.Fatalf("refusal is not JSON: %s", body)
	}
	if refusal.Error.Code != "AGENT_UNAVAILABLE" {
		t.Fatalf("code = %q, want AGENT_UNAVAILABLE (body %s)", refusal.Error.Code, body)
	}
	// A2: the reason must be the ABSENCE answer the unit was measured with —
	// the same sentence the defect produced — not a generic non-answer and not
	// a fabricated route. (The exact wording is the resolver's; this phrase is
	// the part P30-16's finding quotes, so it is the part that must survive.)
	if !strings.Contains(refusal.Error.Message, "not in the direct conn-map and no relay channel carries it") {
		t.Fatalf("refusal does not state the absence: %q", refusal.Error.Message)
	}
	t.Logf("negative control: %s → %s: %s", bogus, refusal.Error.Code, refusal.Error.Message)

	// And the fix must NOT have made the peer id itself ambiguous: it still
	// resolves after the refusal path has been exercised.
	if _, err := up.s.resolveAgentTransport(peerID); err != nil {
		t.Fatalf("peer id %s stopped resolving after a refusal for an unrelated id: %v", peerID, err)
	}
}
