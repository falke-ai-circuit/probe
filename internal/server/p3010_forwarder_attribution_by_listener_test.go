package server

// P30-10 F7-forwarder-attachment — a link that owns no listener must attach to
// the listener it declares, not to whichever same-host server it happens to
// meet.
//
// The finding (P30-10 final review, MEASURED, verdict e3d8c61): the measured
// OVH shape is one box presenting TWO listener servers and TWO forwarder links,
// all four carrying the same host_id —
//
//	radxa-relay          listener 0.0.0.0:7701  host_id radxa-host-01
//	radxa-relay-443      listener 0.0.0.0:443   host_id radxa-host-01
//	fwd-server-aaaa1111  link, no listener, carries .../via-7701
//	fwd-server-bbbb2222  link, no listener, carries .../via-443
//
// P30-11 put the ambiguity guard in mergeProof and stopped the WRONG fold: both
// links now keep their own nodes instead of both landing under radxa-relay.
// What it did not do is the thing the operator asked for — attach each client
// to its listener. The root cause is a wire gap, one layer below every cell
// that certified F7: ForwardMetadata had no way to say WHICH listener a link
// belongs to. HostID is a fact about the box; on a two-listener box it cannot
// name one of the two, and no amount of resolver logic recovers that.
//
// The fix carries the missing fact on the wire as its own field,
// `owner_listen`, deliberately NOT as `listen_addr`:
//
//	listen_addr   means "this registration SERVES downstream". Setting it on a
//	              link would make the link claim a listener of its own, and
//	              hostIDMayProve would then refuse the single-relay fold that
//	              P30-01 exists to make — the repair would work on the two-server
//	              shape by breaking the one-server shape.
//	owner_listen  means "this registration BELONGS TO that downstream listener".
//	              It proves nothing on its own; mergeProof consults it only to
//	              narrow a set of same-host candidates that is already ambiguous,
//	              and it refuses unless exactly one candidate serves that port.
//
// The cells below pin both ends and the refusal:
//
//	TestP3010_TwoListenersTwoLinksAttributeByPort   (1) each client under its
//	    own listener when the link declares its port — the review's shape.
//	TestP3010_UndeclaredLinksKeepTheirOwnNodes      (1b) nothing declared →
//	    two nodes, no fold, no wrongly-credited client. Correct-and-ugly.
//	TestP3010_OwnerListenCrossesTheWire             the emit site over a real
//	    socket: two real forwarders, two real listeners, attribution by port.
//	TestP3010_SingleRelayCaseIsUnchanged            (5) one box, one listener,
//	    one link → ONE node with its children, still labelled host-id.

import (
	"encoding/json"
	"net/http/httptest"
	"testing"
)

// TestP3010_TwoListenersTwoLinksAttributeByPort is acceptance 1: the measured
// shape, with each link declaring the listener it runs beside.
//
// RED at e3d8c61 (as the review measured it): both links carried no attribution
// at all, mergeProof returned the first same-host node that hostIDMayProve
// accepted, and both children landed under radxa-relay with aliases for both
// links, leaving radxa-relay-443 with children=[].
//
// RED at the P30-11 head as well, in the opposite direction: the ambiguity guard
// refused BOTH folds, so the :443 client was rendered on a link node instead of
// on the server that serves it. Both are wrong answers to the operator's
// question; this cell is the one that says which listener each client hangs off.
func TestP3010_TwoListenersTwoLinksAttributeByPort(t *testing.T) {
	srv, cleanup := newV1TestServer(t)
	defer cleanup()

	const (
		serverA = "radxa-relay"     // listener on :7701
		serverB = "radxa-relay-443" // listener on :443, same box
		linkA   = "fwd-server-aaaa1111"
		linkB   = "fwd-server-bbbb2222"
		childA  = "relay/fwd-server-aaaa1111/via-7701"
		childB  = "relay/fwd-server-bbbb2222/via-443"
		hostID  = "radxa-host-01"
	)

	p3001AddSession(srv, serverA, &relayMetadata{ListenAddr: "0.0.0.0:7701", Version: "1.20.4", HostID: hostID})
	p3001AddSession(srv, serverB, &relayMetadata{ListenAddr: "0.0.0.0:443", Version: "1.20.4", HostID: hostID})

	// The links own no listener; each declares the one it belongs to.
	la := p3001AddSession(srv, linkA, &relayMetadata{Version: "1.20.4", HostID: hostID, OwnerListen: "0.0.0.0:7701"})
	p3001AddChannel(la, 3, childA)
	lb := p3001AddSession(srv, linkB, &relayMetadata{Version: "1.20.4", HostID: hostID, OwnerListen: "0.0.0.0:443"})
	p3001AddChannel(lb, 4, childB)

	nodes, edges := p3001Topology(t, srv)

	nodeA := p3001NodeByID(nodes, serverA)
	nodeB := p3001NodeByID(nodes, serverB)
	if nodeA == nil || nodeB == nil {
		t.Fatalf("both listener nodes must exist; nodes=%v", p3001IDs(nodes))
	}
	if kids := p3001ChildIDs(nodeA); len(kids) != 1 || kids[0] != childA {
		t.Errorf("P30-10 FAILED: %q children = %v, want [%s] — the :7701 link's client must hang off "+
			"the listener its link declared", serverA, kids, childA)
	}
	if kids := p3001ChildIDs(nodeB); len(kids) != 1 || kids[0] != childB {
		t.Errorf("P30-10 FAILED: %q children = %v, want [%s] — the :443 client was attributed to "+
			"another server", serverB, kids, childB)
	}
	for _, tc := range []struct{ node, alias string }{{serverA, linkA}, {serverB, linkB}} {
		n := p3001NodeByID(nodes, tc.node)
		aliases, _ := n["aliases"].([]interface{})
		if len(aliases) != 1 || aliases[0] != tc.alias {
			t.Errorf("aliases of %q = %v, want [%s]", tc.node, aliases, tc.alias)
		}
		if conf, _ := n["identity_confidence"].(string); conf != IdentityHostID {
			t.Errorf("%q identity_confidence = %q, want %q — the port narrowed a host-id proof",
				tc.node, conf, IdentityHostID)
		}
	}
	// And no link survived as a node of its own: the whole point is that the
	// client is drawn under a server, not under a link.
	for _, id := range []string{linkA, linkB} {
		if leaked := p3001NodeByID(nodes, id); leaked != nil {
			t.Errorf("P30-10 FAILED: link %q is still its own node (children=%v)", id, p3001ChildIDs(leaked))
		}
	}
	assertEdgesResolve(t, nodes, edges)
}

// TestP3010_UndeclaredLinksKeepTheirOwnNodes is acceptance 1b: when the links
// declare nothing, the honest answer is two extra nodes, never a guess.
//
// This is the shape the review measured and called correct-and-ugly, pinned so
// that a future simplification of mergeProof cannot "helpfully" pick the first
// candidate. The distinguishing assertion is the one no earlier cell made:
// neither listener carries a client it did not serve.
func TestP3010_UndeclaredLinksKeepTheirOwnNodes(t *testing.T) {
	srv, cleanup := newV1TestServer(t)
	defer cleanup()

	const (
		serverA = "radxa-relay"
		serverB = "radxa-relay-443"
		linkA   = "fwd-server-aaaa1111"
		linkB   = "fwd-server-bbbb2222"
		childA  = "relay/fwd-server-aaaa1111/via-7701"
		childB  = "relay/fwd-server-bbbb2222/via-443"
		hostID  = "radxa-host-01"
	)

	p3001AddSession(srv, serverA, &relayMetadata{ListenAddr: "0.0.0.0:7701", Version: "1.20.4", HostID: hostID})
	p3001AddSession(srv, serverB, &relayMetadata{ListenAddr: "0.0.0.0:443", Version: "1.20.4", HostID: hostID})
	la := p3001AddSession(srv, linkA, &relayMetadata{Version: "1.20.4", HostID: hostID})
	p3001AddChannel(la, 3, childA)
	lb := p3001AddSession(srv, linkB, &relayMetadata{Version: "1.20.4", HostID: hostID})
	p3001AddChannel(lb, 4, childB)

	nodes, edges := p3001Topology(t, srv)

	for _, id := range []string{serverA, serverB, linkA, linkB} {
		if p3001NodeByID(nodes, id) == nil {
			t.Fatalf("P30-10(1b) FAILED: %q is missing; with no declaration the server must keep BOTH "+
				"links rather than guess. nodes=%v", id, p3001IDs(nodes))
		}
	}
	for _, tc := range []struct{ node, own string }{{serverA, childA}, {serverB, childB}} {
		if kids := p3001ChildIDs(p3001NodeByID(nodes, tc.node)); len(kids) != 0 {
			t.Errorf("P30-10(1b) FAILED: %q children = %v, want none — no link declared it, so nothing "+
				"may be credited to it", tc.node, kids)
		}
	}
	if kids := p3001ChildIDs(p3001NodeByID(nodes, linkA)); len(kids) != 1 || kids[0] != childA {
		t.Errorf("%q children = %v, want [%s]", linkA, kids, childA)
	}
	if kids := p3001ChildIDs(p3001NodeByID(nodes, linkB)); len(kids) != 1 || kids[0] != childB {
		t.Errorf("%q children = %v, want [%s]", linkB, kids, childB)
	}
	assertEdgesResolve(t, nodes, edges)
}

// TestP3010_OwnerListenCrossesTheWire covers the emit site end to end: two real
// servers on one box, each dialing its own uplink link, each announcing its own
// listener, arriving at one upstream that lists both listeners.
//
// Every in-process cell above injects &relayMetadata{...} directly, so the
// producer half could be deleted and they would stay green — the same blind spot
// the review measured for listen_addr (P30-11 Q3). Here the value is produced by
// ownListenAddr(), carries the producer's json tag, and is read off the
// upstream's decoded session.
func TestP3010_OwnerListenCrossesTheWire(t *testing.T) {
	up, upCleanup := newV1TestServer(t)
	defer upCleanup()
	upTS := httptest.NewServer(up.mux)
	defer upTS.Close()

	downA, aCleanup := newV1TestServer(t)
	defer aCleanup()
	downB, bCleanup := newV1TestServer(t)
	defer bCleanup()

	// Both downstream servers are the same box: same host id, different
	// listeners. ownListenAddr() reads the bind, so the bind is what makes
	// them distinguishable — which is exactly the production relationship.
	const (
		listenA = "0.0.0.0:7701"
		listenB = "0.0.0.0:443"
		linkA   = "fwd-server-aaaa1111"
		linkB   = "fwd-server-bbbb2222"
		agentA  = "agent-7701"
		agentB  = "agent-443"
		serverA = "radxa-relay"
		serverB = "radxa-relay-443"
	)
	downA.addr = listenA
	downB.addr = listenB
	hostID := downA.ownHostID()
	if hostID == "" || downB.ownHostID() != hostID {
		t.Fatalf("both downstream servers must share a host id for the shape to bite; got %q and %q",
			hostID, downB.ownHostID())
	}
	childA := "relay/" + linkA + "/" + agentA
	childB := "relay/" + linkB + "/" + agentB

	// The upstream knows the box as two listener servers, nothing more.
	p3001AddSession(up, serverA, &relayMetadata{ListenAddr: listenA, Version: "1.20.4", HostID: hostID})
	p3001AddSession(up, serverB, &relayMetadata{ListenAddr: listenB, Version: "1.20.4", HostID: hostID})

	tsA := httptest.NewServer(downA.mux)
	defer tsA.Close()
	downA.SetForwarderID(linkA)
	downA.SetUplinkForwardTarget(upTS.URL, "test-token")
	downA.SetForwardPolicy(agentA, PolicyRelay)
	connA := p2104DialAgent(t, tsA, agentA)
	defer connA.Close()

	tsB := httptest.NewServer(downB.mux)
	defer tsB.Close()
	downB.SetForwarderID(linkB)
	downB.SetUplinkForwardTarget(upTS.URL, "test-token")
	downB.SetForwardPolicy(agentB, PolicyRelay)
	connB := p2104DialAgent(t, tsB, agentB)
	defer connB.Close()

	p2104Wait(t, "upstream registration of both forwarded clients", func() bool {
		return p2104RegistryHas(up, childA) && p2104RegistryHas(up, childB)
	})

	// The declaration must have survived the socket, on the right link.
	var gotA, gotB string
	p2104Wait(t, "owner_listen on both forwarder links", func() bool {
		up.relayMu.RLock()
		defer up.relayMu.RUnlock()
		rsA, rsB := up.relays[linkA], up.relays[linkB]
		if rsA == nil || rsB == nil || rsA.metadata == nil || rsB.metadata == nil {
			return false
		}
		gotA, gotB = rsA.metadata.OwnerListen, rsB.metadata.OwnerListen
		return gotA != "" && gotB != ""
	})
	if port, ok := listenerPort(gotA); !ok || port != 7701 {
		t.Fatalf("link %q declared owner_listen=%q, want the :7701 listener — the declaration did not "+
			"cross the wire", linkA, gotA)
	}
	if port, ok := listenerPort(gotB); !ok || port != 443 {
		t.Fatalf("link %q declared owner_listen=%q, want the :443 listener", linkB, gotB)
	}

	nodes, edges := p3001Topology(t, up)
	if kids := p3001ChildIDs(p3001NodeByID(nodes, serverA)); len(kids) != 1 || kids[0] != childA {
		t.Errorf("P30-10-wire FAILED: %q children = %v, want [%s]", serverA, kids, childA)
	}
	if kids := p3001ChildIDs(p3001NodeByID(nodes, serverB)); len(kids) != 1 || kids[0] != childB {
		t.Errorf("P30-10-wire FAILED: %q children = %v, want [%s] — the :443 client was attributed to "+
			"another server", serverB, kids, childB)
	}
	assertEdgesResolve(t, nodes, edges)
}

// TestP3010_SingleRelayCaseIsUnchanged is acceptance 5: the shape P30-01 was
// built for must not regress. One box, ONE listener, ONE forwarder link, no
// owner_listen declared — the link folds into the listener as an alias, exactly
// as before.
//
// This is the cell that catches the obvious wrong fix: attributing links by
// putting their port on `listen_addr`. A link that claims a listener of its own
// cannot be folded (hostIDMayProve refuses to hide a port), so that repair would
// turn this shape into two nodes for one box — the duplication P30-01 removed.
func TestP3010_SingleRelayCaseIsUnchanged(t *testing.T) {
	srv, cleanup := newV1TestServer(t)
	defer cleanup()

	const (
		peerID  = "radxa-relay"
		linkID  = "fwd-server-7b2fadc8c3ca"
		childID = "relay/fwd-server-7b2fadc8c3ca/forwarded-agent"
		hostID  = "radxa-host-01"
	)

	p3001AddSession(srv, peerID, &relayMetadata{ListenAddr: "0.0.0.0:7701", Version: "1.20.4", HostID: hostID})
	link := p3001AddSession(srv, linkID, &relayMetadata{Version: "1.20.4", HostID: hostID})
	p3001AddChannel(link, 7, childID)

	nodes, edges := p3001Topology(t, srv)
	t.Logf("NODES=%v", p3001IDs(nodes))

	if leaked := p3001NodeByID(nodes, linkID); leaked != nil {
		t.Fatalf("P30-10(5) FAILED: with ONE listener on the box the link must fold; %q kept its own "+
			"node (children=%v). nodes=%v", linkID, p3001ChildIDs(leaked), p3001IDs(nodes))
	}
	peer := p3001NodeByID(nodes, peerID)
	if peer == nil {
		t.Fatalf("listener node %q missing; nodes=%v", peerID, p3001IDs(nodes))
	}
	if kids := p3001ChildIDs(peer); len(kids) != 1 || kids[0] != childID {
		t.Errorf("%q children = %v, want [%s]", peerID, kids, childID)
	}
	if aliases, _ := peer["aliases"].([]interface{}); len(aliases) != 1 || aliases[0] != linkID {
		t.Errorf("aliases of %q = %v, want [%s]", peerID, aliases, linkID)
	}
	if conf, _ := peer["identity_confidence"].(string); conf != IdentityHostID {
		t.Errorf("identity_confidence = %q, want %q", conf, IdentityHostID)
	}
	assertEdgesResolve(t, nodes, edges)
}

// TestP3010_OwnerListenAloneProvesNothing pins the limits of the new field. A
// registration that declares an owner and does NOT share the host id has no
// proof of the box, and the port must not stand in for one: the merge needs
// HostID, the port only breaks the tie HostID already established.
//
// Without this, a peer could name any listener on the topology and have its
// clients credited to it — the wrong-attribution defect again, reachable by
// declaration instead of by guessing.
func TestP3010_OwnerListenAloneProvesNothing(t *testing.T) {
	srv, cleanup := newV1TestServer(t)
	defer cleanup()

	const (
		serverA = "radxa-relay"
		linkID  = "fwd-server-eeee5555"
		childID = "relay/fwd-server-eeee5555/via-7701"
	)

	p3001AddSession(srv, serverA, &relayMetadata{ListenAddr: "0.0.0.0:7701", Version: "1.20.4", HostID: "radxa-host-01"})
	// Different box, but names this box's port.
	link := p3001AddSession(srv, linkID, &relayMetadata{
		Version:     "1.20.4",
		HostID:      "some-other-box-02",
		OwnerListen: "0.0.0.0:7701",
	})
	p3001AddChannel(link, 3, childID)

	nodes, edges := p3001Topology(t, srv)

	keep := p3001NodeByID(nodes, linkID)
	if keep == nil {
		t.Fatalf("P30-10 FAILED: a link from a DIFFERENT host was folded into %q on the strength of "+
			"its declared port alone; nodes=%v", serverA, p3001IDs(nodes))
	}
	if kids := p3001ChildIDs(keep); len(kids) != 1 || kids[0] != childID {
		t.Errorf("%q children = %v, want [%s]", linkID, kids, childID)
	}
	if kids := p3001ChildIDs(p3001NodeByID(nodes, serverA)); len(kids) != 0 {
		t.Errorf("%q children = %v, want none — it was never this link's owner", serverA, kids)
	}
	assertEdgesResolve(t, nodes, edges)
}

// p3010DecodeEnvelope is a compile-time reminder of why the wire test above is
// shaped as it is: the declaration is a JSON field on the registration
// metadata, so the assertion has to come off a decoded session, not off struct
// equality. Nothing calls it; it exists so the import of encoding/json below is
// justified by behaviour under test rather than by accident.
var _ = json.Marshal
