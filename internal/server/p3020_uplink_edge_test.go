package server

// P30-20 — a server must show its OWN uplink in its network view.
//
// The measured defect (2026-11-30, Radxa): GET /api/v1/topology returned nodes
// [server, agent, agent] and edges only [server->client (direct),
// fwd-server->client (relayed)]. Grepping the payload for the upstream address
// (139.99.209.235) returned nothing, so the Network tab drew a server with no
// upstream at all.
//
// The cause is not a rendering bug: api_v1_phase4.go emitted the uplink node
// and edge only when s.uplinkSnapshot() returned a non-empty address, and that
// address came from `--relay-status` / PROBE_RELAY_STATUS — a flag Radxa never
// sets. The graph was empty because the server did not LOOK, not because it had
// no link.
//
// These cells assert the payload, not a log line:
//
//	A1  a live in-process uplink (a configured peer holding a real socket to a
//	    real upstream) produces an edge from `server` whose payload names the
//	    ws://…/ws this server dials.
//	A2  the same edge, after the upstream goes away, stays present as
//	    state=down with a stated reason — the promise in the handler's comment
//	    ("degraded and named, not absent") proven rather than restated.
//	A3  a server with genuinely no uplink emits no uplink edge. Absence stays
//	    absence: a fix that invents an edge to satisfy A1 fails here.
//
// Falsification (A5) is the RED run recorded in the artefact: at base 55bdd34
// this file compiles and A1/A2 fail with "no uplink edge in topology edges".

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

// p3020PeersServerTo is p1702PeersServer with the upstream given as the URL of
// a p3020Upstream — a fake upstream this test can actually kill. Everything
// else (temp inventory doc, sealed credential store, the POST that creates the
// peer through the production route) is the shared helper's shape, because the
// cell must drive the real write path, not a setter.
func p3020PeersServerTo(t *testing.T, upstreamURL, id string) (*Server, func()) {
	t.Helper()
	dir := t.TempDir()
	t.Setenv("PROBE_SERVERS_DB", dir+"/servers.json")
	t.Setenv("PROBE_PEER_SECRET_STORE", dir+"/peer-secrets.json")
	t.Setenv("PROBE_SERVER_NAME", "dialer")
	srv, cleanup := newV1TestServer(t)
	srv.addr = "localhost:7700"
	srv.SetVersion("v1.20.4-p3020")

	body := fmt.Sprintf(`{"id":%q,"upstream":%q,"token":"test-token","enabled":true,"max_agents":8}`, id, upstreamURL)
	req := httptest.NewRequest("POST", "/api/v1/peers", strings.NewReader(body))
	rec := httptest.NewRecorder()
	srv.mux.ServeHTTP(rec, req)
	if rec.Code != http.StatusCreated {
		t.Fatalf("POST /api/v1/peers: status %d body %s", rec.Code, rec.Body.String())
	}
	return srv, cleanup
}

// p3020UplinkEdges returns every uplink edge in the production payload, in wire
// order. It reuses p2103TopologyEdges, which reads the endpoint through the
// real mux — the shape an operator (and Network.tsx) receives.
func p3020UplinkEdges(t *testing.T, srv *Server) []map[string]interface{} {
	t.Helper()
	out := make([]map[string]interface{}, 0, 1)
	for _, e := range p2103TopologyEdges(t, srv) {
		if e["type"] == "uplink" {
			out = append(out, e)
		}
	}
	return out
}

// p3020OneUplinkEdge asserts exactly one uplink edge exists and returns it.
func p3020OneUplinkEdge(t *testing.T, srv *Server) map[string]interface{} {
	t.Helper()
	edges := p3020UplinkEdges(t, srv)
	if len(edges) != 1 {
		t.Fatalf("uplink edges = %d (%v), want exactly 1 — this server's own uplink must appear once", len(edges), edges)
	}
	return edges[0]
}

// p3020DialerWithPeer stands up the measured shape in-process: a real upstream
// server on 127.0.0.1 and a dialling server holding one configured peer whose
// relay connects to it. It returns the dialer, the upstream URL it dials, and a
// cleanup that stops the peer loop (so no retry goroutine outlives the test).
func p3020DialerWithPeer(t *testing.T, peerID string) (*Server, *p3020Upstream, func()) {
	t.Helper()
	up := p3020StartUpstream(t, "p3020-upstream-server")
	srv, cleanup := p3020PeersServerTo(t, up.URL, peerID)

	// Precondition: the link is genuinely live (the peer reached connected),
	// so A1 measures an UP uplink rather than a configured-but-dead one.
	p1702AwaitState(t, srv, peerID, peerStateConnected, 15*time.Second)

	return srv, up, func() {
		// Stop the peer lifecycle goroutine BEFORE the upstream's cleanup runs,
		// so no retry loop outlives the test's own teardown.
		srv.peerManagerFor().stopRuntime(peerID)
		cleanup()
	}
}

// TestP3020_A1OwnUplinkNamedInPayload is A1.
//
// RED at 55bdd34: the uplink edge is absent because uplinkAddr is empty — the
// server has a live link and does not report it.
func TestP3020_A1OwnUplinkNamedInPayload(t *testing.T) {
	srv, up, cleanup := p3020DialerWithPeer(t, "p3020-uplink-peer")
	defer cleanup()
	upstream := up.URL

	edge := p3020OneUplinkEdge(t, srv)

	if from, _ := edge["from"].(string); from != "server" {
		t.Fatalf("uplink edge source = %q, want \"server\" (the server node is the source)", from)
	}
	got, _ := edge["upstream"].(string)
	if got == "" {
		t.Fatalf("uplink edge names no upstream address: %v — the operator cannot see where this server goes", edge)
	}
	if !strings.HasPrefix(got, "ws://") && !strings.HasPrefix(got, "wss://") {
		t.Errorf("uplink edge upstream = %q, want the ws(s):// URL this server dials", got)
	}
	if !strings.HasSuffix(got, "/ws") {
		t.Errorf("uplink edge upstream = %q, want the dialled .../ws endpoint", got)
	}
	if got != upstream {
		t.Errorf("uplink edge upstream = %q, want the address the relay actually dialled (%q)", got, upstream)
	}
	if state, _ := edge["state"].(string); state != "up" {
		t.Errorf("live uplink edge state = %q, want \"up\" (payload: %v)", state, edge)
	}

	// The edge must resolve: its target is a node on the graph, not a dangling
	// reference the renderer cannot draw.
	nodes, _ := p3001Topology(t, srv)
	to, _ := edge["to"].(string)
	if to == "" {
		t.Fatalf("uplink edge carries no target id: %v", edge)
	}
	if p3001NodeByID(nodes, to) == nil {
		t.Errorf("uplink edge names node %q, which is not in the graph (nodes=%v)", to, p3001IDs(nodes))
	}
	t.Logf("uplink edge: server -> %s (upstream=%s, state=%s)", to, got, edge["state"])
}

// TestP3020_A2DownUplinkStaysNamed is A2: the upstream goes away, the edge must
// degrade in place — down, with a reason and the address still named.
func TestP3020_A2DownUplinkStaysNamed(t *testing.T) {
	srv, up, cleanup := p3020DialerWithPeer(t, "p3020-down-peer")
	defer cleanup()
	upstream := up.URL

	if edge := p3020OneUplinkEdge(t, srv); edge["state"] != "up" {
		t.Fatalf("precondition: uplink state %v, want up", edge["state"])
	}

	// Take the upstream down: cut the live sockets and stop listening. The
	// peer's relay read loop sees the drop; nothing in this test tells the
	// server the link is gone.
	// A REAL kill: p3020Upstream closes the upgraded sockets it owns. An
	// httptest.Server does not, so a cell built on one asserts a degradation
	// that never happened (measured on this unit: UplinkConnected() stayed
	// true for the full 3s wait after Close+CloseClientConnections).
	up.kill()

	var saw map[string]interface{}
	var last []map[string]interface{}
	p2104Wait(t, "uplink edge degraded to down with a stated reason", func() bool {
		edges := p3020UplinkEdges(t, srv)
		last = edges
		if len(edges) != 1 {
			return false
		}
		e := edges[0]
		state, _ := e["state"].(string)
		reason, _ := e["state_reason"].(string)
		if state == "down" && reason != "" {
			saw = e
			return true
		}
		return false
	})
	t.Cleanup(func() { t.Logf("last uplink edges seen: %v", last) })

	if got, _ := saw["upstream"].(string); got != upstream {
		t.Errorf("degraded edge lost the address it dials: got %q, want %q", got, upstream)
	}
	if from, _ := saw["from"].(string); from != "server" {
		t.Errorf("degraded edge source = %q, want \"server\"", from)
	}
	reason, _ := saw["state_reason"].(string)
	t.Logf("degraded uplink edge: server -> %v (upstream=%s, state=down, reason=%q)", saw["to"], saw["upstream"], reason)
}

// TestP3020_A3NoUplinkNoEdge is A3, the negative control: a standalone server
// with no peer and no forward target emits no uplink edge at all.
func TestP3020_A3NoUplinkNoEdge(t *testing.T) {
	srv, cleanup := newV1TestServer(t)
	defer cleanup()

	if edges := p3020UplinkEdges(t, srv); len(edges) != 0 {
		t.Fatalf("uplink edge present on a server with no uplink: %v", edges)
	}
}
