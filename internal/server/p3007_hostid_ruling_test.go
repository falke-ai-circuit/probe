package server

// P30-07 F7 — HostID must not merge two independent peers.
//
// The F7 finding: mergeProof checked claim.ServerID and then FELL THROUGH to
// claim.HostID whenever ServerID did not match. HostID therefore fired exactly
// when it was least valid — on two registrations that had each declared their
// own server identity and disagreed. On one box that shape is two relays:
// radxa-relay on :7701 and radxa-relay-443 on :443. Both report the same
// hostname (the only machine id a relay has), so the fall-through folded two
// independent listeners into one node and demoted the second to an alias —
// hiding a listener from the operator.
//
// Two directions are pinned here and both must hold at once:
//
//	(a) forwarder fold  — fwd-<chain> is an outbound link FROM the same box,
//	    owns no listener, so HostID proves the merge into the peer node.
//	    Covered by TestP3001_OneNodePerProvenPeer (kept green below).
//	(b) distinct relays — two peer registrations on one box stay TWO nodes,
//	    each carrying its own children, neither an alias, both labelled
//	    unknown. This file's cell; RED with the fall-through restored.
//
// The pair is the whole point of the ruling: (a) alone would be satisfied by
// merging everything on a shared hostname, (b) alone by never merging at all.

import (
	"testing"
)

// TestP3007_TwoRelaysOnOneBoxStayTwoNodes is falsification (b).
//
// Shape measured on OVH: one box, two listeners, one hostname. The two relay
// ids are NOT forwarder-style, they each own a port, and they each carry
// clients. A merge here is worse than the duplication P30-01 removed, because
// the operator loses the :443 listener entirely — it becomes an alias string
// on the :7701 node.
//
// RED at 899f579 (measured): both sessions carry host_id radxa-host-01, so
// mergeProof's HostID branch returns (radxa-relay, host-id, true) for the
// second session. radxa-relay-443 disappears as a node, its child moves onto
// radxa-relay, and confidence reads host-id.
func TestP3007_TwoRelaysOnOneBoxStayTwoNodes(t *testing.T) {
	srv, cleanup := newV1TestServer(t)
	defer cleanup()

	const (
		relayA = "radxa-relay"     // listener on :7701
		relayB = "radxa-relay-443" // listener on :443, same box
		childA = "relay/radxa-relay/agent-on-7701"
		childB = "relay/radxa-relay-443/agent-on-443"
		hostID = "radxa-host-01"
	)

	a := p3001AddSession(srv, relayA, &relayMetadata{ListenAddr: "0.0.0.0:7701", Version: "1.20.4", HostID: hostID})
	p3001AddChannel(a, 3, childA)

	b := p3001AddSession(srv, relayB, &relayMetadata{ListenAddr: "0.0.0.0:443", Version: "1.20.4", HostID: hostID})
	p3001AddChannel(b, 4, childB)

	nodes, edges := p3001Topology(t, srv)

	nodeA := p3001NodeByID(nodes, relayA)
	nodeB := p3001NodeByID(nodes, relayB)
	if nodeA == nil || nodeB == nil {
		t.Fatalf("F7 FAILED: two independent listeners on one box must render as TWO nodes; "+
			"got nodes=%v (host_id=%q on both) — a folded listener is invisible to the operator",
			p3001IDs(nodes), hostID)
	}

	// Each node keeps its own children: the :443 client must not be moved onto
	// the :7701 node.
	if kids := p3001ChildIDs(nodeA); len(kids) != 1 || kids[0] != childA {
		t.Errorf("%q children = %v, want [%s]", relayA, kids, childA)
	}
	if kids := p3001ChildIDs(nodeB); len(kids) != 1 || kids[0] != childB {
		t.Errorf("%q children = %v, want [%s]", relayB, kids, childB)
	}

	// :443 must not be demoted to an alias of the other listener.
	for _, id := range []string{relayA, relayB} {
		n := p3001NodeByID(nodes, id)
		if aliases, _ := n["aliases"].([]interface{}); len(aliases) != 0 {
			t.Errorf("F7 FAILED: %q carries aliases %v — neither listener is an alias of the other",
				id, aliases)
		}
	}

	// Unproven identity is labelled, not asserted: two boxes could share a
	// hostname, and the endpoint must not claim otherwise.
	for _, id := range []string{relayA, relayB} {
		n := p3001NodeByID(nodes, id)
		if conf, _ := n["identity_confidence"].(string); conf != IdentityUnknown {
			t.Errorf("F7 FAILED: %q identity_confidence = %q, want %q — a host-id merge between "+
				"two listeners is not proven", id, conf, IdentityUnknown)
		}
	}

	// Acceptance C still holds for the pair.
	assertEdgesResolve(t, nodes, edges)
}

// TestP3007_ForwarderFoldStillProves is direction (a) stated against the same
// host id the cell above uses: the fold that P30-01 exists to make must keep
// happening on a shared hostname, and it must be labelled host-id. Without
// this, "never merge two relays" could be satisfied by never merging anything.
//
// This is deliberately a different assertion from TestP3001_OneNodePerProvenPeer
// (which is the acceptance cell): it pins that the forwarder clause of
// hostIDMayProve is what carries the fold, using ids that differ ONLY in the
// forwarder prefix.
func TestP3007_ForwarderFoldStillProves(t *testing.T) {
	srv, cleanup := newV1TestServer(t)
	defer cleanup()

	const (
		peerID  = "radxa-relay"             // the :7701 listener, operator-facing id
		fwdID   = "fwd-server-7b2fadc8c3ca" // the forwarder link FROM that box
		childID = "relay/fwd-server-7b2fadc8c3ca/forwarded-agent"
		hostID  = "radxa-host-01"
	)

	p3001AddSession(srv, peerID, &relayMetadata{ListenAddr: "0.0.0.0:7701", Version: "1.20.4", HostID: hostID})
	fwd := p3001AddSession(srv, fwdID, &relayMetadata{Version: "1.20.4", HostID: hostID})
	p3001AddChannel(fwd, 7, childID)

	nodes, edges := p3001Topology(t, srv)

	if leaked := p3001NodeByID(nodes, fwdID); leaked != nil {
		t.Errorf("F7(a) FAILED: forwarder link %q is still a node (children=%v); want it folded into %q",
			fwdID, p3001ChildIDs(leaked), peerID)
	}
	peer := p3001NodeByID(nodes, peerID)
	if peer == nil {
		t.Fatalf("peer node %q missing; nodes=%v", peerID, p3001IDs(nodes))
	}
	if kids := p3001ChildIDs(peer); len(kids) != 1 || kids[0] != childID {
		t.Errorf("F7(a) FAILED: %q children = %v, want [%s] — the forwarded client must hang off the operator-facing id",
			peerID, kids, childID)
	}
	if aliases, _ := peer["aliases"].([]interface{}); len(aliases) != 1 || aliases[0] != fwdID {
		t.Errorf("aliases of %q = %v, want [%s]", peerID, aliases, fwdID)
	}
	if conf, _ := peer["identity_confidence"].(string); conf != IdentityHostID {
		t.Errorf("F7(a) FAILED: identity_confidence = %q, want %q — the forwarder fold IS a host-id proof",
			conf, IdentityHostID)
	}
	assertEdgesResolve(t, nodes, edges)
}

// TestP3007_DisagreeingServerIDsNeverMergeOnHostID pins the sentence of the
// ruling that survives even if both ids own no listener: two registrations
// that each DECLARE a ServerID and disagree must never be merged by HostID.
//
// The declaration is what makes them distinct, not the id's shape, so an id
// that does not look like a forwarder is not the test — a declared, differing
// ServerID is.
func TestP3007_DisagreeingServerIDsNeverMergeOnHostID(t *testing.T) {
	srv, cleanup := newV1TestServer(t)
	defer cleanup()

	const (
		relayA = "edge-a"
		relayB = "edge-b"
		hostID = "shared-box-01"
	)

	p3001AddSession(srv, relayA, &relayMetadata{Version: "1.20.4", HostID: hostID, ServerID: "server-alpha"})
	p3001AddSession(srv, relayB, &relayMetadata{Version: "1.20.4", HostID: hostID, ServerID: "server-beta"})

	nodes, _ := p3001Topology(t, srv)

	if p3001NodeByID(nodes, relayA) == nil || p3001NodeByID(nodes, relayB) == nil {
		t.Fatalf("F7 FAILED: two registrations declaring DIFFERENT server ids were merged on host_id=%q; "+
			"nodes=%v", hostID, p3001IDs(nodes))
	}
}

// TestP3007_SameServerIDStillMergesExplicitly guards the branch the ruling
// leaves alone: an explicit ServerID that names an existing node is proof by
// declaration and must keep returning the explicit confidence.
func TestP3007_SameServerIDStillMergesExplicitly(t *testing.T) {
	srv, cleanup := newV1TestServer(t)
	defer cleanup()

	const (
		peerID = "radxa-relay"
		linkID = "radxa-relay-child"
		hostID = "radxa-host-01"
	)

	p3001AddSession(srv, peerID, &relayMetadata{Version: "1.20.4", HostID: hostID})
	// A second registration that SAYS it is the peer: explicit proof, the
	// branch mergeProof checks before HostID is consulted at all.
	p3001AddSession(srv, linkID, &relayMetadata{Version: "1.20.4", HostID: hostID, ServerID: peerID})

	nodes, _ := p3001Topology(t, srv)

	if leaked := p3001NodeByID(nodes, linkID); leaked != nil {
		t.Errorf("an explicit ServerID naming %q must merge; %q stayed a node. nodes=%v",
			peerID, linkID, p3001IDs(nodes))
	}
	peer := p3001NodeByID(nodes, peerID)
	if peer == nil {
		t.Fatalf("peer node missing; nodes=%v", p3001IDs(nodes))
	}
	if conf, _ := peer["identity_confidence"].(string); conf != IdentityExplicit {
		t.Errorf("identity_confidence = %q, want %q for a declared server id", conf, IdentityExplicit)
	}
}
