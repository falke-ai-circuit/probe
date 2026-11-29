package server

// P30-01 duplicate-child regression (found by the LIVE RIG, not by the suite).
//
// Measured at badd68f against a real two-relay loopback rig: the topology
// endpoint returned 7 children / 8 edges for 3 distinct agents —
//
//   radxa-e54c children=7 distinct=3
//     relay/radxa-e54c/peer-local-01              x2
//     relay/fwd-server-.../eas1-via-radxa         x2
//     relay/fwd-server-.../fresh-rt               x3
//
// Two sessions of one machine fold into one canonical node and their child
// lists were concatenated blindly. relayNodeFor dedupes WITHIN a session; the
// merge path did not dedupe ACROSS sessions, and the edge loop emits one edge
// per child entry — so one agent rendered as three children and three edges.
//
// These cells pin both halves: the child list and the edge list.

import (
	"testing"
)

// TestP3001_MergedSessionsDoNotDuplicateChildren builds the exact shape: the
// peer session and the forwarder session both report an agent that reached the
// server through the forwarder, plus each has one of its own.
func TestP3001_MergedSessionsDoNotDuplicateChildren(t *testing.T) {
	srv, cleanup := newV1TestServer(t)
	defer cleanup()

	const (
		peerID   = "radxa-e54c"
		fwdID    = "fwd-server-7b2fadc8c3ca"
		sharedID = "relay/fwd-server-7b2fadc8c3ca/fresh-rt"
		peerKid  = "relay/radxa-e54c/peer-local-01"
		hostID   = "radxa-host-01"
	)

	// The peer's own client, on its own channel.
	peer := p3001AddSession(srv, peerID, &relayMetadata{Version: "1.20.4", HostID: hostID})
	p3001AddChannel(peer, 3, peerKid)

	// The forwarder's client, on its channel...
	fwd := p3001AddSession(srv, fwdID, &relayMetadata{Version: "1.20.4", HostID: hostID})
	p3001AddChannel(fwd, 7, sharedID)
	// ...AND advertised by the peer as well, which is what the live rig
	// produced: the same agent arriving from both sessions.
	peer.setAdvertisement([]AdvertisedChild{
		{ID: sharedID, Name: sharedID, Forwarded: true},
	}, hostID)

	nodes, edges := p3001Topology(t, srv)

	canon := p3001NodeByID(nodes, peerID)
	if canon == nil {
		t.Fatalf("canonical node %q missing; nodes=%v", peerID, p3001IDs(nodes))
	}
	if leaked := p3001NodeByID(nodes, fwdID); leaked != nil {
		t.Fatalf("acceptance A FAILED: %q still a separate node", fwdID)
	}

	kids := p3001ChildIDs(canon)
	seen := map[string]int{}
	for _, id := range kids {
		seen[id]++
	}
	for id, n := range seen {
		if n != 1 {
			t.Errorf("DUPLICATE CHILD: %q appears %d times in children (want 1); children=%v", id, n, kids)
		}
	}
	if len(kids) != 2 {
		t.Errorf("children = %v (%d entries), want exactly the 2 distinct agents", kids, len(kids))
	}

	// The edge list must not repeat either: one edge per (parent, child).
	ecount := map[[2]string]int{}
	for _, e := range edges {
		from, _ := e["from"].(string)
		to, _ := e["to"].(string)
		ecount[[2]string{from, to}]++
	}
	for pair, n := range ecount {
		if n != 1 {
			t.Errorf("DUPLICATE EDGE: %v -> %v appears %d times (want 1)", pair[0], pair[1], n)
		}
	}
	assertEdgesResolve(t, nodes, edges)
	t.Logf("children=%v edges=%d", kids, len(edges))
}
