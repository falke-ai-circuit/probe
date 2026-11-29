package server

// P30-09 F7b — hostIDMayProve must test the PROPERTY, not the spelling.
//
// The defect this file pins: hostIDMayProve decided "forwarder-style" with
// strings.HasPrefix(id, "fwd-"). The doctrine one screen above it states the
// same case behaviourally — an outbound link that owns no independent listener.
// The two diverge, and the divergence is REACHABLE, not theoretical:
// cmd/probe/relay.go:28 makes --relay-id free-form operator input, and that id
// becomes the node id. So a relay that owns a real ListenAddr but was named
// fwd-something was classified as a forwarder link: equal HostID folded a
// genuine listener into an alias and moved its child onto another node — the
// F7 defect the gate was built to stop, reached through a name.
//
// Four cells, both directions:
//
//	(a) listener named fwd-* + same HostID as another listener → TWO nodes
//	    RED at dc9aa0d (the prefix test folds it away)
//	(b) listener-less forwarder with a NON-fwd id  → ONE node, host-id
//	    RED at dc9aa0d (nothing folds it: no prefix, no behavioural test)
//	(c) radxa-relay + radxa-relay-443, both listeners → TWO nodes
//	    the existing F7 cell; must stay green on the new predicate
//	(d) TestP3001_OneNodePerProvenPeer (acceptance A) → PASS, preserved
//
// (a) and (b) go red TOGETHER on revert: they are the two sides of one
// predicate. If only one does, the predicate is still one-sided.
//
// All four read the PRODUCTION endpoint (p3001Topology drives the real mux),
// and hostIDMayProve has exactly one call site — mergeProof, reached from
// handleV1Topology via relayNodeFor — so a revert here changes behaviour on
// the live path, not a dead branch.

import (
	"testing"
)

// TestP3009_NamedForwarderThatOwnsAListenerIsNotAFold is cell (a).
//
// The name says forwarder; the registration says listener. The registration
// wins: this peer serves 0.0.0.0:8899, so folding it into its same-host
// neighbour would hide a port the operator can dial.
//
// RED at dc9aa0d: isForwarderStyleID("fwd-kanban-8899") is true, so
// hostIDMayProve returns true on the name alone, mergeProof answers
// (radxa-relay, host-id, true), the second node disappears, and its child is
// carried onto radxa-relay with an alias string in place of a listener.
func TestP3009_NamedForwarderThatOwnsAListenerIsNotAFold(t *testing.T) {
	srv, cleanup := newV1TestServer(t)
	defer cleanup()

	const (
		// Operator-chosen ids. "fwd-" here is a NAME an operator typed into
		// --relay-id, which cmd/probe/relay.go:28 accepts verbatim.
		relayA = "radxa-relay"
		relayB = "fwd-kanban-8899"
		childA = "relay/radxa-relay/agent-on-7701"
		childB = "relay/fwd-kanban-8899/agent-on-8899"
		hostID = "radxa-host-01"
	)

	a := p3001AddSession(srv, relayA, &relayMetadata{ListenAddr: "0.0.0.0:7701", Version: "1.20.4", HostID: hostID})
	p3001AddChannel(a, 3, childA)

	// The name is forwarder-shaped; the behaviour is a listener.
	b := p3001AddSession(srv, relayB, &relayMetadata{ListenAddr: "0.0.0.0:8899", Version: "1.20.4", HostID: hostID})
	p3001AddChannel(b, 4, childB)

	nodes, edges := p3001Topology(t, srv)

	nodeA := p3001NodeByID(nodes, relayA)
	nodeB := p3001NodeByID(nodes, relayB)
	if nodeA == nil || nodeB == nil {
		t.Fatalf("F7b(a) FAILED: %q owns ListenAddr 0.0.0.0:8899 but was folded away on its NAME; "+
			"want TWO nodes, got nodes=%v (host_id=%q on both) — a named listener lost its port",
			relayB, p3001IDs(nodes), hostID)
	}

	// No alias demotion in either direction.
	for _, id := range []string{relayA, relayB} {
		n := p3001NodeByID(nodes, id)
		if aliases, _ := n["aliases"].([]interface{}); len(aliases) != 0 {
			t.Errorf("F7b(a) FAILED: %q carries aliases %v — a listener is not an alias of another listener",
				id, aliases)
		}
	}

	// Own children each: the :8899 client must not move onto :7701.
	if kids := p3001ChildIDs(nodeA); len(kids) != 1 || kids[0] != childA {
		t.Errorf("%q children = %v, want [%s]", relayA, kids, childA)
	}
	if kids := p3001ChildIDs(nodeB); len(kids) != 1 || kids[0] != childB {
		t.Errorf("%q children = %v, want [%s]", relayB, kids, childB)
	}

	// Unproven, and labelled: two listeners on one hostname are two ports and
	// nothing here proves they are one server.
	for _, id := range []string{relayA, relayB} {
		n := p3001NodeByID(nodes, id)
		if conf, _ := n["identity_confidence"].(string); conf != IdentityUnknown {
			t.Errorf("F7b(a) FAILED: %q identity_confidence = %q, want %q — a name proves nothing",
				id, conf, IdentityUnknown)
		}
	}

	assertEdgesResolve(t, nodes, edges)
}

// TestP3009_ListenerlessForwarderWithPlainNameStillFolds is cell (b), the
// other side of the same predicate.
//
// This link owns NO listener and declares the same HostID as the peer. Its id
// carries no "fwd-" prefix — which is exactly what an operator does when they
// set --relay-id to something readable. The merge must still happen: there is
// no port to hide, and refusing it would bring back the duplication P30-01
// removed (a same-box link rendered as a second server).
//
// RED at dc9aa0d: no prefix and no behavioural test exist in hostIDMayProve,
// so the pair falls through to the server-identity clause, both sides carry an
// id, and the merge is refused — two nodes for one box.
func TestP3009_ListenerlessForwarderWithPlainNameStillFolds(t *testing.T) {
	srv, cleanup := newV1TestServer(t)
	defer cleanup()

	const (
		peerID = "radxa-relay" // the listener, operator-facing id
		// A forwarder link named for what it does, not for its chain id.
		linkID  = "uplink-to-ovh"
		childID = "relay/uplink-to-ovh/forwarded-agent"
		hostID  = "radxa-host-01"
	)

	p3001AddSession(srv, peerID, &relayMetadata{ListenAddr: "0.0.0.0:7701", Version: "1.20.4", HostID: hostID})
	// No ListenAddr: an outbound link owns no downstream port.
	fwd := p3001AddSession(srv, linkID, &relayMetadata{Version: "1.20.4", HostID: hostID})
	p3001AddChannel(fwd, 7, childID)

	nodes, edges := p3001Topology(t, srv)

	if leaked := p3001NodeByID(nodes, linkID); leaked != nil {
		t.Fatalf("F7b(b) FAILED: %q owns no listener and shares host_id %q, so it must fold into %q; "+
			"it is still a node (children=%v). nodes=%v — this is the duplication P30-01 removed",
			linkID, hostID, peerID, p3001ChildIDs(leaked), p3001IDs(nodes))
	}

	peer := p3001NodeByID(nodes, peerID)
	if peer == nil {
		t.Fatalf("peer node %q missing; nodes=%v", peerID, p3001IDs(nodes))
	}
	if kids := p3001ChildIDs(peer); len(kids) != 1 || kids[0] != childID {
		t.Errorf("F7b(b) FAILED: %q children = %v, want [%s] — the forwarded client hangs off the listener",
			peerID, kids, childID)
	}
	if aliases, _ := peer["aliases"].([]interface{}); len(aliases) != 1 || aliases[0] != linkID {
		t.Errorf("aliases of %q = %v, want [%s]", peerID, aliases, linkID)
	}
	if conf, _ := peer["identity_confidence"].(string); conf != IdentityHostID {
		t.Errorf("F7b(b) FAILED: identity_confidence = %q, want %q — a listener-less link on the same "+
			"box IS a host-id proof, whatever it is named", conf, IdentityHostID)
	}

	assertEdgesResolve(t, nodes, edges)
}

// TestP3009_FallbackSurvivesWhenNoBehaviourIsReported pins the one case the
// naming convention still owns: a peer too old to send listen_addr. Both sides
// report nothing, so there is no behavioural signal to read, and the fwd-
// convention is the only evidence left. It must keep folding — the fallback is
// a survivor, not residue, and it is unreachable whenever a listener is
// present (proved by cell (a), where the same prefix is present on a listener
// and does NOT fold).
func TestP3009_FallbackSurvivesWhenNoBehaviourIsReported(t *testing.T) {
	srv, cleanup := newV1TestServer(t)
	defer cleanup()

	const (
		peerID = "radxa-relay"
		fwdID  = "fwd-server-7b2fadc8c3ca"
		hostID = "radxa-host-01"
	)

	// Neither session declares ListenAddr: pre-listen_addr wiring.
	p3001AddSession(srv, peerID, &relayMetadata{Version: "1.20.4", HostID: hostID})
	p3001AddSession(srv, fwdID, &relayMetadata{Version: "1.20.4", HostID: hostID})

	nodes, _ := p3001Topology(t, srv)

	if leaked := p3001NodeByID(nodes, fwdID); leaked != nil {
		t.Errorf("the fwd- fallback must still fold when NO behavioural signal exists on either side; "+
			"%q stayed a node. nodes=%v", fwdID, p3001IDs(nodes))
	}
}
