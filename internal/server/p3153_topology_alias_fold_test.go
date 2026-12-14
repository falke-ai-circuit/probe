package server

// P31-153 — a local relay hop must publish the forwarder id as an alias of the
// relay node, so an agent that reaches the operator's graph twice (once as a
// direct agent, once as the mirror of the forward link that carries it
// upstream) folds onto ONE node with ONE parent.
//
// Measured on the Radxa server (GET /api/v1/topology, v1.20.11):
//
//	nodes: server, srv-5d0d34e2 (relay, aliases=None), balrog-win, balrog-win
//	edges: server->srv-5d0d34e2 (uplink), server->balrog-win (direct),
//	       fwd-srv-073dd2f8->balrog-win (relayed)
//
// The relayed edge's `from` is the forward link id, which is not a node id: the
// node that represents that hop is named srv-5d0d34e2 and carried no alias for
// the link, so the graph cannot resolve the parent and the agent renders twice.
// OVH renders the same agent correctly because its relay node carries
// aliases:["fwd-srv-073dd2f8"] — built by the merge in
// api_v1_phase4.go:168 when both ids arrive as relay sessions. Locally the two
// ids arrive as two UPLINK readings for one address (selfUplinks merges them by
// upstream URL and the forwarder's link id is discarded), so the relay node is
// assembled with no aliases at all.

import (
	"testing"
)

// p3153ForwardingLocalRelay builds the measured shape: this server dials ONE
// local relay hop (peer id srv-5d0d34e2) through a forward link whose own id is
// fwd-srv-073dd2f8, and the locally-connected agent balrog-win is forwarded
// upstream over that link (so it also has a mirror record).
func p3153ForwardingLocalRelay(t *testing.T, srv *Server, withLocalAgent bool) (relayID, fwdID, agentID string) {
	t.Helper()
	const (
		relay = "srv-5d0d34e2"
		fwd   = "fwd-srv-073dd2f8"
		agent = "balrog-win"
	)

	if withLocalAgent {
		srv.registry.Register(agent, agent, "v-test", "windows", "amd64", "outbound", nil)
		srv.mu.Lock()
		srv.conns[agent] = stubConn{}
		srv.mu.Unlock()
	}

	// The forward link: one hop, two ids — the id the peer publishes for the
	// hop (peer_hello) and the id this server's link registers under.
	srv.forwardMu.Lock()
	srv.forwardURL = "ws://127.0.0.1:7701/ws"
	srv.forwarder = &UplinkForwarder{
		upstreamURL:  "ws://127.0.0.1:7701/ws",
		linkID:       fwd,
		upstreamPeer: &peerIdentity{ID: relay, Name: relay},
	}
	srv.forwardMu.Unlock()

	srv.markMirrored(MirroredAgent{AgentID: agent, Via: fwd, UpstreamLive: true})
	return relay, fwd, agent
}

// TestP3153_LocalRelayPublishesForwarderAlias is A2: the relay node carries the
// forwarder id as an alias, the agent appears ONCE, and it has one parent.
func TestP3153_LocalRelayPublishesForwarderAlias(t *testing.T) {
	srv, cleanup := newV1TestServer(t)
	defer cleanup()

	relayID, fwdID, agentID := p3153ForwardingLocalRelay(t, srv, true)

	nodes, edges := p3001Topology(t, srv)

	t.Logf("forwardLinkID=%q nodes=%v", srv.forwardLinkID(), p3001IDs(nodes))
	for _, n := range nodes {
		t.Logf("node id=%v aliases=%v type=%v", n["id"], n["aliases"], n["type"])
	}
	for _, e := range edges {
		t.Logf("edge %v->%v type=%v", e["from"], e["to"], e["type"])
	}

	relayNode := p3001NodeByID(nodes, relayID)
	if relayNode == nil {
		t.Fatalf("relay node %q is missing; nodes=%v", relayID, p3001IDs(nodes))
	}
	aliases, _ := relayNode["aliases"].([]interface{})
	hasFwd := false
	for _, a := range aliases {
		if a == fwdID {
			hasFwd = true
		}
	}
	if !hasFwd {
		t.Fatalf("A2 FAILED: relay node %q aliases=%v does not name the forwarder id %q — the hop's link id must be addressable",
			relayID, aliases, fwdID)
	}

	seen := 0
	for _, id := range p3001IDs(nodes) {
		if id == agentID {
			seen++
		}
	}
	if seen != 1 {
		t.Fatalf("A2 FAILED: agent %q appears %d times on the graph, want 1; nodes=%v", agentID, seen, p3001IDs(nodes))
	}

	parents := 0
	for _, e := range edges {
		if to, _ := e["to"].(string); to == agentID {
			parents++
			t.Logf("parent of %s: %v (%v)", agentID, e["from"], e["type"])
		}
	}
	if parents != 1 {
		t.Fatalf("A2 FAILED: agent %q has %d parent edges, want 1", agentID, parents)
	}

	assertEdgesResolve(t, nodes, edges)
}

// TestP3153_MirrorEdgeFoldsOntoTheRelayNode is the other half of A2: the agent
// is only visible through the forward link's mirror record (it is not
// registered here — the ordinary shape while a forward link carries a client),
// so the mirror node is the graph's only representation of it and its parent
// edge must name a node. Before the alias was published the edge named
// fwd-srv-073dd2f8, which is no node: the client invented a second parent for
// an agent that has one.
func TestP3153_MirrorEdgeFoldsOntoTheRelayNode(t *testing.T) {
	srv, cleanup := newV1TestServer(t)
	defer cleanup()

	relayID, fwdID, agentID := p3153ForwardingLocalRelay(t, srv, false)

	nodes, edges := p3001Topology(t, srv)
	t.Logf("nodes=%v", p3001IDs(nodes))
	for _, e := range edges {
		t.Logf("edge %v->%v type=%v", e["from"], e["to"], e["type"])
	}

	seen := 0
	for _, id := range p3001IDs(nodes) {
		if id == agentID {
			seen++
		}
	}
	if seen != 1 {
		t.Fatalf("A2 FAILED: mirrored agent %q appears %d times, want 1; nodes=%v", agentID, seen, p3001IDs(nodes))
	}

	var from string
	parents := 0
	for _, e := range edges {
		if to, _ := e["to"].(string); to == agentID {
			parents++
			from, _ = e["from"].(string)
		}
	}
	if parents != 1 {
		t.Fatalf("A2 FAILED: mirrored agent %q has %d parent edges, want 1", agentID, parents)
	}
	if from != relayID {
		t.Fatalf("A2 FAILED: mirror edge parent = %q, want the relay node %q (the id %q must fold onto the hop that owns it)",
			from, relayID, fwdID)
	}

	assertEdgesResolve(t, nodes, edges)
}

// TestP3153_RelayChildIsNotMirroredTwice is the third cell: the relay-CHILD
// half of the rule the mirror loop states ("an agent that is ALREADY on the
// graph — a direct registration, or a child of a relay node — is visible with
// its true parent").
//
// A relay session radxa-e54c carries the agent as a CHILD, and this server also
// holds a mirror record for that same agent (the bookkeeping of the forward
// link that carries it upstream). A child lives in nodes[i].Children, not in
// the top-level array, so a knownNode map built from top-level ids alone
// reports the agent ABSENT and the mirror emits it a second time as a node of
// its own. Measured on this shape before the guard:
//
//	node id=radxa-e54c  children=[balrog-win]
//	node id=balrog-win  (the mirror)
//	edge radxa-e54c->balrog-win    type=relayed
//	edge srv-5d0d34e2->balrog-win  type=relayed
//
// Two representations and two parents for one agent. One host, one node: the
// mirror record is bookkeeping, not a second agent, so it must add nothing to
// a graph that already shows the agent under the relay that carries it. The
// surviving representation is the CHILD entry, because that is the one that
// names the agent's true parent (the relay session); the mirror never becomes
// a box here.
func TestP3153_RelayChildIsNotMirroredTwice(t *testing.T) {
	srv, cleanup := newV1TestServer(t)
	defer cleanup()

	const (
		relayID = "radxa-e54c"
		agentID = "balrog-win"
	)

	// The relay session that carries the agent as a channel child.
	rs := p3001AddSession(srv, relayID, &relayMetadata{Version: "v-test", HostID: "radxa-host-01"})
	p3001AddChannel(rs, 7, agentID)

	// The local forward hop AND the mirror record for the same agent — the
	// reviewer's probe shape. withLocalAgent=false: the agent reaches this
	// server through the relay, it is not registered here.
	p3153ForwardingLocalRelay(t, srv, false)

	nodes, edges := p3001Topology(t, srv)
	for _, n := range nodes {
		t.Logf("node id=%v type=%v children=%v", n["id"], n["type"], p3001ChildIDs(n))
	}
	for _, e := range edges {
		t.Logf("edge %v->%v type=%v", e["from"], e["to"], e["type"])
	}

	topLevel := 0
	for _, id := range p3001IDs(nodes) {
		if id == agentID {
			topLevel++
		}
	}
	childEntries := 0
	childParent := ""
	for _, n := range nodes {
		for _, cid := range p3001ChildIDs(n) {
			if cid == agentID {
				childEntries++
				childParent, _ = n["id"].(string)
			}
		}
	}
	if reps := topLevel + childEntries; reps != 1 {
		t.Fatalf("A3 FAILED: agent %q is represented %d times (top-level=%d child=%d), want 1 — the mirror record must not add a second box for an agent the graph already shows; nodes=%v",
			agentID, reps, topLevel, childEntries, p3001IDs(nodes))
	}
	if topLevel != 0 || childEntries != 1 {
		t.Fatalf("A3 FAILED: agent %q survives as top-level=%d child=%d, want the child entry only (its true parent is the relay that carries it)",
			agentID, topLevel, childEntries)
	}
	if childParent != relayID {
		t.Fatalf("A3 FAILED: agent %q hangs off %q, want the relay that carries it %q", agentID, childParent, relayID)
	}

	parents := 0
	var from string
	for _, e := range edges {
		if to, _ := e["to"].(string); to == agentID {
			parents++
			from, _ = e["from"].(string)
		}
	}
	if parents != 1 {
		t.Fatalf("A3 FAILED: agent %q has %d parent edges, want 1 (the mirror added a second parent)", agentID, parents)
	}
	if from != relayID {
		t.Fatalf("A3 FAILED: agent %q parent edge is from %q, want the relay %q", agentID, from, relayID)
	}

	assertEdgesResolve(t, nodes, edges)
}
