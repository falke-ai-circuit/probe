package server

// P30-11 F7c — a forwarder link must name the server that declared it.
//
// The measured defect (OVH, two listener servers and two forwarder links on one
// box, all host_id radxa-host-01):
//
//	radxa-relay        listener 0.0.0.0:7701
//	radxa-relay-443    listener 0.0.0.0:443
//	fwd-server-aaaa1111  link, no listener, carries relay/fwd-server-aaaa1111/via-7701
//	fwd-server-bbbb2222  link, no listener, carries relay/fwd-server-bbbb2222/via-443
//
// Rendered at e3d8c61: BOTH links folded into radxa-relay, so the :443 server's
// forwarded client was drawn under the :7701 server and the :443 node carried no
// forwarded children at all. mergeProof returned the FIRST same-host node that
// hostIDMayProve accepted; with two candidates it guessed.
//
// The root was a wire gap, not a resolver gap: ForwardMetadata had no ServerID,
// so a link could not say which server it belonged to and the upstream had
// nothing but the host id — a fact about the box, not about the server.
//
// The cells, in the order the repair escalates:
//
//	TestP3011_TwoServersTwoLinksAttributeByName        (a) end to end: two
//	    declaring servers, two real forwarder links, attribution by NAME.
//	TestP3011_UndeclaredLinksOnATwoServerBoxDoNotFold  (b) the mandatory guard:
//	    no declaration → refuse the merge, keep both links as nodes.
//	TestP3011_ForwarderWiringDeclaresServerID          the emit site, read from
//	    the upstream after the value crossed a socket.
//	TestP3011_DeclaredNameIsThePeerRecordID            the id is the one the
//	    upstream lists, not this server's own chain id.
//	TestP3011_AdoptionNamesTheLink                     the deployment wiring:
//	    an adopted peer record names the link (applyPeerUplink).
//	TestP3011_ListenerFirstSortCarriesTheCanonicalID   the sort in
//	    handleV1Topology, which had NO cell (F4 was that revert, shipping).
//	TestP3011_ListenAddrCrossesTheWire                 the listen_addr handoff
//	    from producer to decision over a real socket.

import (
	"encoding/binary"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/gorilla/websocket"

	"github.com/falke-ai-circuit/probe/internal/relay"
)

// TestP3011_TwoServersTwoLinksAttributeByName is cell (a): the measured shape
// through the production path. The two listener servers are sessions on the
// upstream (that is how a peer registration arrives); the two links are REAL
// UplinkForwarders on real sockets, each naming the server that declared it.
//
// Expected: each link's forwarded client hangs off its OWN listener, and each
// link is an alias of that listener. RED at e3d8c61 as the measured wrong fold:
// no server_id is on the wire, both links carry the same host id, mergeProof
// takes the first same-host node, and both via-children land on radxa-relay
// while radxa-relay-443 ends with no forwarded children.
func TestP3011_TwoServersTwoLinksAttributeByName(t *testing.T) {
	up, upCleanup := newV1TestServer(t)
	defer upCleanup()
	upTS := httptest.NewServer(up.mux)
	defer upTS.Close()

	downA, aCleanup := newV1TestServer(t)
	defer aCleanup()
	downB, bCleanup := newV1TestServer(t)
	defer bCleanup()

	// One box, two listener servers, two links: the host id is shared, so the
	// host id alone cannot attribute a link to one of them.
	hostID := downA.ownHostID()
	if hostID == "" {
		t.Fatalf("ownHostID() is empty; this cell needs the shared-host shape")
	}
	if got := downB.ownHostID(); got != hostID {
		t.Fatalf("both forwarders must share a host id for the shape to bite; got %q and %q", hostID, got)
	}

	const (
		serverA = "radxa-relay"
		serverB = "radxa-relay-443"
		linkA   = "fwd-server-aaaa1111"
		linkB   = "fwd-server-bbbb2222"
		agentA  = "agent-7701"
		agentB  = "agent-443"
	)
	childA := "relay/" + linkA + "/" + agentA
	childB := "relay/" + linkB + "/" + agentB

	p3001AddSession(up, serverA, &relayMetadata{ListenAddr: "0.0.0.0:7701", Version: "1.20.4", HostID: hostID})
	p3001AddSession(up, serverB, &relayMetadata{ListenAddr: "0.0.0.0:443", Version: "1.20.4", HostID: hostID})

	tsA := httptest.NewServer(downA.mux)
	defer tsA.Close()
	downA.SetForwardServerID(serverA)
	downA.SetForwarderID(linkA)
	downA.SetUplinkForwardTarget(upTS.URL, "test-token")
	downA.SetForwardPolicy(agentA, PolicyRelay)
	connA := p2104DialAgent(t, tsA, agentA)
	defer connA.Close()

	tsB := httptest.NewServer(downB.mux)
	defer tsB.Close()
	downB.SetForwardServerID(serverB)
	downB.SetForwarderID(linkB)
	downB.SetUplinkForwardTarget(upTS.URL, "test-token")
	downB.SetForwardPolicy(agentB, PolicyRelay)
	connB := p2104DialAgent(t, tsB, agentB)
	defer connB.Close()

	p2104Wait(t, "upstream registration of both forwarded clients", func() bool {
		return p2104RegistryHas(up, childA) && p2104RegistryHas(up, childB)
	})
	p2104Wait(t, "both forwarder links registered upstream", func() bool {
		up.relayMu.RLock()
		defer up.relayMu.RUnlock()
		return up.relays[linkA] != nil && up.relays[linkB] != nil
	})

	nodes, edges := p3001Topology(t, up)

	for _, id := range []string{linkA, linkB} {
		if leaked := p3001NodeByID(nodes, id); leaked != nil {
			t.Errorf("F7c FAILED: link %q is still its own node (children=%v); the server it NAMED must own it",
				id, p3001ChildIDs(leaked))
		}
	}
	nodeA := p3001NodeByID(nodes, serverA)
	nodeB := p3001NodeByID(nodes, serverB)
	if nodeA == nil || nodeB == nil {
		t.Fatalf("both listener nodes must exist; nodes=%v", p3001IDs(nodes))
	}

	if kids := p3001ChildIDs(nodeA); len(kids) != 1 || kids[0] != childA {
		t.Errorf("F7c FAILED: %q children = %v, want [%s]", serverA, kids, childA)
	}
	if kids := p3001ChildIDs(nodeB); len(kids) != 1 || kids[0] != childB {
		t.Errorf("F7c FAILED: %q children = %v, want [%s] — the :443 server's forwarded client was "+
			"attributed to another server", serverB, kids, childB)
	}

	for _, tc := range []struct{ node, alias string }{{serverA, linkA}, {serverB, linkB}} {
		n := p3001NodeByID(nodes, tc.node)
		aliases, _ := n["aliases"].([]interface{})
		if len(aliases) != 1 || aliases[0] != tc.alias {
			t.Errorf("aliases of %q = %v, want [%s] — a declared owner is an exact match, not a guess",
				tc.node, aliases, tc.alias)
		}
		if conf, _ := n["identity_confidence"].(string); conf != IdentityExplicit {
			t.Errorf("%q identity_confidence = %q, want %q for a link that NAMED its server",
				tc.node, conf, IdentityExplicit)
		}
	}
	assertEdgesResolve(t, nodes, edges)
}

// TestP3011_UndeclaredLinksOnATwoServerBoxDoNotFold is cell (b): the mandatory
// guard stated alone, so it holds even if the declaration is missing. Two links
// that declare NO server on a box with two listener servers are an ambiguity:
// refuse the merge and keep both links as nodes. Two nodes is
// correct-and-ugly; a fold into an arbitrary one of the two is
// incorrect-and-invisible.
//
// RED at e3d8c61: both links fold into radxa-relay, their children move with
// them, and radxa-relay-443 ends with none.
func TestP3011_UndeclaredLinksOnATwoServerBoxDoNotFold(t *testing.T) {
	srv, cleanup := newV1TestServer(t)
	defer cleanup()

	const (
		serverA = "radxa-relay"
		serverB = "radxa-relay-443"
		linkA   = "uplink-to-7701"
		linkB   = "uplink-to-443"
		childA  = "relay/uplink-to-7701/via-7701"
		childB  = "relay/uplink-to-443/via-443"
		hostID  = "radxa-host-01"
	)

	p3001AddSession(srv, serverA, &relayMetadata{ListenAddr: "0.0.0.0:7701", Version: "1.20.4", HostID: hostID})
	p3001AddSession(srv, serverB, &relayMetadata{ListenAddr: "0.0.0.0:443", Version: "1.20.4", HostID: hostID})
	// No ServerID and no ListenAddr: the wiring carries no attribution at all.
	la := p3001AddSession(srv, linkA, &relayMetadata{Version: "1.20.4", HostID: hostID})
	p3001AddChannel(la, 3, childA)
	lb := p3001AddSession(srv, linkB, &relayMetadata{Version: "1.20.4", HostID: hostID})
	p3001AddChannel(lb, 4, childB)

	nodes, edges := p3001Topology(t, srv)

	for _, id := range []string{serverA, serverB, linkA, linkB} {
		if p3001NodeByID(nodes, id) == nil {
			t.Fatalf("F7c(b) FAILED: %q is not a node; with no declaration the server must keep BOTH "+
				"links rather than guess. nodes=%v", id, p3001IDs(nodes))
		}
	}
	for _, n := range nodes {
		if aliases, _ := n["aliases"].([]interface{}); len(aliases) != 0 {
			t.Errorf("F7c(b) FAILED: %v carries aliases %v — a refused merge must not demote an id",
				n["id"], aliases)
		}
	}
	if kids := p3001ChildIDs(p3001NodeByID(nodes, serverA)); len(kids) != 0 {
		t.Errorf("F7c(b) FAILED: %q children = %v, want none — an ambiguous link was credited to it",
			serverA, kids)
	}
	if kids := p3001ChildIDs(p3001NodeByID(nodes, serverB)); len(kids) != 0 {
		t.Errorf("F7c(b) FAILED: %q children = %v, want none — an ambiguous link was credited to it",
			serverB, kids)
	}
	if kids := p3001ChildIDs(p3001NodeByID(nodes, linkA)); len(kids) != 1 || kids[0] != childA {
		t.Errorf("%q children = %v, want [%s]", linkA, kids, childA)
	}
	if kids := p3001ChildIDs(p3001NodeByID(nodes, linkB)); len(kids) != 1 || kids[0] != childB {
		t.Errorf("%q children = %v, want [%s]", linkB, kids, childB)
	}
	assertEdgesResolve(t, nodes, edges)
}

// TestP3011_ForwarderWiringDeclaresServerID covers the emit site: the declared
// name must reach the upstream through ForwardMetadata.ServerID, not be computed
// and dropped. Without this cell the declaration can be reverted at
// uplinkForward() and every in-process topology cell stays green, because those
// inject the metadata themselves.
func TestP3011_ForwarderWiringDeclaresServerID(t *testing.T) {
	up, upTS, upCleanup := p2104Server(t)
	defer upCleanup()
	down, downTS, downCleanup := p2104Server(t)
	defer downCleanup()

	const (
		declared = "radxa-relay-443"
		linkID   = "p3011-ds"
	)
	// The declaring server names its own link's owner before the target is
	// set — the order applyPeerUplink uses.
	down.SetForwardServerID(declared)
	down.SetForwarderID(linkID)
	down.SetUplinkForwardTarget(upTS.URL, "test-token")
	down.SetForwardPolicy("agent-p3011", PolicyRelay)

	conn := p2104DialAgent(t, downTS, "agent-p3011")
	defer conn.Close()

	p2104Wait(t, "upstream registration of the forwarded client", func() bool {
		return p2104RegistryHas(up, "relay/"+linkID+"/agent-p3011")
	})

	var got string
	p2104Wait(t, "upstream server_id for the forwarder link", func() bool {
		up.relayMu.RLock()
		defer up.relayMu.RUnlock()
		rs := up.relays[linkID]
		if rs == nil || rs.metadata == nil {
			return false
		}
		got = rs.metadata.ServerID
		return got != ""
	})

	if got != declared {
		t.Fatalf("upstream recorded server_id=%q for the forwarder link, want %q — the link cannot say "+
			"which server declared it, so a box with two servers attributes by host id", got, declared)
	}
	// And nothing else was substituted: an id the upstream never lists would
	// break the fold it is supposed to enable.
	if got == down.serverChainID() {
		t.Fatalf("server_id=%q is this server's own chain id, not the peer record's id — the upstream "+
			"lists the peer under %q", got, declared)
	}
}

// TestP3011_ListenerFirstSortCarriesTheCanonicalID covers the listener-first
// sort in handleV1Topology, which had NO cell: all P30 cells stayed green with
// the clause disabled (measured; F4 was exactly that revert, shipping silently).
//
// Ordinary names, no "fwd-" anywhere, so the naming fallback cannot stand in for
// the sort: "aaa-link" sorts FIRST lexically and owns no listener, so only the
// listener-first clause can put "zzz-relay" ahead of it. Both carry one host_id,
// so the fold is proven by HostID — what the sort decides is WHICH id survives
// as the operator-facing node.
func TestP3011_ListenerFirstSortCarriesTheCanonicalID(t *testing.T) {
	srv, cleanup := newV1TestServer(t)
	defer cleanup()

	const (
		linkID   = "aaa-link"  // no listener, sorts first lexically
		serverID = "zzz-relay" // listener, sorts first behaviourally
		childID  = "relay/aaa-link/agent-a"
		hostID   = "radxa-host-01"
	)

	link := p3001AddSession(srv, linkID, &relayMetadata{Version: "1.20.4", HostID: hostID})
	p3001AddChannel(link, 3, childID)
	p3001AddSession(srv, serverID, &relayMetadata{ListenAddr: "0.0.0.0:7701", Version: "1.20.4", HostID: hostID})

	nodes, edges := p3001Topology(t, srv)

	if leaked := p3001NodeByID(nodes, linkID); leaked != nil {
		t.Fatalf("F7c-sort FAILED: %q kept its own node (children=%v); the listener must sort first and "+
			"carry the canonical id. nodes=%v", linkID, p3001ChildIDs(leaked), p3001IDs(nodes))
	}
	keep := p3001NodeByID(nodes, serverID)
	if keep == nil {
		t.Fatalf("the listening node %q was folded away instead of keeping the node; nodes=%v",
			serverID, p3001IDs(nodes))
	}
	if kids := p3001ChildIDs(keep); len(kids) != 1 || kids[0] != childID {
		t.Errorf("%q children = %v, want [%s] — the link's client follows the canonical node",
			serverID, kids, childID)
	}
	if aliases, _ := keep["aliases"].([]interface{}); len(aliases) != 1 || aliases[0] != linkID {
		t.Errorf("aliases of %q = %v, want [%s]", serverID, aliases, linkID)
	}
	if conf, _ := keep["identity_confidence"].(string); conf != IdentityHostID {
		t.Errorf("%q identity_confidence = %q, want %q", serverID, conf, IdentityHostID)
	}
	assertEdgesResolve(t, nodes, edges)
}

// TestP3011_ListenAddrCrossesTheWire covers the listen_addr handoff from
// producer to decision. Every other F7/F7b cell injects &relayMetadata{...}
// in-process, so renaming the decode tag (or dropping the field) left 19/19
// green: the behavioural half of hostIDMayProve was protected by construction
// only.
//
// The value is built with the PRODUCER's type and crosses a real /ws socket, so
// the assertion is about the wire, not about a struct the test wrote itself. The
// fold below happens ONLY because the peer's listen_addr arrived: with the tag
// renamed both sides are listener-less, both ids are ordinary, so nothing may
// merge and two nodes remain.
func TestP3011_ListenAddrCrossesTheWire(t *testing.T) {
	srv, cleanup := newV1TestServer(t)
	defer cleanup()
	ts := httptest.NewServer(srv.mux)
	defer ts.Close()

	const (
		peerID = "peer-7701"
		linkID = "uplink-a"
		hostID = "wire-host-01"
	)

	peer := p3011DialRegister(t, ts, peerID, &relay.RelayMetadata{
		Version:    "1.20.4",
		HostID:     hostID,
		ListenAddr: "0.0.0.0:7701",
	})
	defer peer.Close()
	link := p3011DialRegister(t, ts, linkID, &relay.RelayMetadata{
		Version: "1.20.4",
		HostID:  hostID,
	})
	defer link.Close()

	// The decision must see what the producer sent.
	srv.relayMu.RLock()
	rs := srv.relays[peerID]
	srv.relayMu.RUnlock()
	if rs == nil {
		t.Fatalf("peer session %q missing after registration", peerID)
	}
	if listening := claimForSession(rs).Listens(); !listening {
		t.Fatalf("F7c-wire FAILED: listen_addr did not survive the wire — claimForSession(%q).Listens()=false",
			peerID)
	}

	nodes, edges := p3001Topology(t, srv)
	if leaked := p3001NodeByID(nodes, linkID); leaked != nil {
		t.Fatalf("F7c-wire FAILED: the listener-less link %q did not fold into %q; the listener evidence "+
			"was lost between producer and decision. nodes=%v", linkID, peerID, p3001IDs(nodes))
	}
	keep := p3001NodeByID(nodes, peerID)
	if keep == nil {
		t.Fatalf("peer node %q missing; nodes=%v", peerID, p3001IDs(nodes))
	}
	if aliases, _ := keep["aliases"].([]interface{}); len(aliases) != 1 || aliases[0] != linkID {
		t.Errorf("aliases of %q = %v, want [%s]", peerID, aliases, linkID)
	}
	assertEdgesResolve(t, nodes, edges)
}

// TestP3011_DeclaredNameIsThePeerRecordID pins the ordering the deployment path
// uses: the name is set from the peer record BEFORE the target, and the value
// that reaches the upstream is that name — not this server's own chain id,
// which the upstream has never listed.
//
// Without this cell the declaration could be wired to serverChainID() alone and
// every in-process topology cell would stay green, because a box with one
// listener server has both ids in play and the cell would still fold. The
// peers.go call site (applyPeerUplink) is covered here by construction: it is
// the same setter, called before the target, and that ordering is what this
// cell reproduces.
func TestP3011_DeclaredNameIsThePeerRecordID(t *testing.T) {
	up, upCleanup := newV1TestServer(t)
	defer upCleanup()
	upTS := httptest.NewServer(up.mux)
	defer upTS.Close()

	down, downCleanup := newV1TestServer(t)
	defer downCleanup()
	downTS := httptest.NewServer(down.mux)
	defer downTS.Close()

	const (
		peerID = "radxa-e54c" // the id the upstream lists this box's peer under
		linkID = "fwd-server-7b2fadc8c3ca"
		hostID = "radxa-host-01"
		agent  = "eas1-via-radxa"
	)
	childID := "relay/" + linkID + "/" + agent

	p3001AddSession(up, peerID, &relayMetadata{ListenAddr: "0.0.0.0:7701", Version: "1.20.4", HostID: hostID})

	// The adopted-peer ordering: name first, then the target that builds the
	// link. A target set without the name would declare an id the upstream
	// does not list.
	down.SetForwardServerID(peerID)
	down.SetForwarderID(linkID)
	down.SetUplinkForwardTarget(upTS.URL, "test-token")
	down.SetForwardPolicy(agent, PolicyRelay)

	conn := p2104DialAgent(t, downTS, agent)
	defer conn.Close()

	p2104Wait(t, "upstream registration of the forwarded client", func() bool {
		return p2104RegistryHas(up, childID)
	})

	var declared string
	p2104Wait(t, "upstream server_id for the forwarder link", func() bool {
		up.relayMu.RLock()
		defer up.relayMu.RUnlock()
		rs := up.relays[linkID]
		if rs == nil || rs.metadata == nil {
			return false
		}
		declared = rs.metadata.ServerID
		return declared != ""
	})
	if declared != peerID {
		t.Fatalf("link declared server_id=%q, want the adopted peer record's id %q — the upstream lists "+
			"this box under that id, so any other name refuses the fold", declared, peerID)
	}

	nodes, edges := p3001Topology(t, up)
	if leaked := p3001NodeByID(nodes, linkID); leaked != nil {
		t.Fatalf("F7c FAILED: the link declared %q and %q is a node, yet it stayed separate "+
			"(children=%v); nodes=%v", peerID, peerID, p3001ChildIDs(leaked), p3001IDs(nodes))
	}
	peer := p3001NodeByID(nodes, peerID)
	if peer == nil {
		t.Fatalf("peer node %q missing; nodes=%v", peerID, p3001IDs(nodes))
	}
	if kids := p3001ChildIDs(peer); len(kids) != 1 || kids[0] != childID {
		t.Errorf("%q children = %v, want [%s]", peerID, kids, childID)
	}
	if conf, _ := peer["identity_confidence"].(string); conf != IdentityExplicit {
		t.Errorf("identity_confidence = %q, want %q — the link named the node, that is a declaration",
			conf, IdentityExplicit)
	}
	assertEdgesResolve(t, nodes, edges)
}

// TestP3011_AdoptionNamesTheLink covers the DEPLOYMENT wiring, not the setter:
// the uplink is wired from an adopted peer record (POST /api/v1/peers with
// uplink:true → applyPeerUplink), and the link must carry that record's id —
// the only name the upstream has ever listed for this box. Without this cell
// the peers.go call is a line no revert can be caught on.
func TestP3011_AdoptionNamesTheLink(t *testing.T) {
	up := p1702StartUpstream(t)
	const peerID = "uplink-peer-p3011"
	srv, cleanup := p1702PeersServerFlag(t, up, peerID, true)
	defer cleanup()

	p1702AwaitState(t, srv, peerID, peerStateConnected, 15*time.Second)

	var declared string
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if f := srv.uplinkForward(); f != nil && f.serverID != "" {
			declared = f.serverID
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	if declared != peerID {
		t.Fatalf("adopted uplink link declares server_id=%q, want the peer record's id %q — the "+
			"upstream lists this box as %q, so any other name refuses the fold", declared, peerID, peerID)
	}
}

// TestP3011_AbsentDeclaredServerKeepsItsNode covers the refusal half of the
// declaration: a link that NAMES a server the topology does not list must keep
// its own node rather than fall through to the host-id guess. The name is the
// link's attribution; when the name has no node there is nothing to attribute
// it to, and folding it into a same-host server would put a client under a
// server that did not declare it.
//
// Measured to be uncovered: deleting the refusal and letting this branch fall
// through to the HostID section leaves every other P3011 cell green, because
// they all name a server that exists. This cell is the one that bites.
func TestP3011_AbsentDeclaredServerKeepsItsNode(t *testing.T) {
	srv, cleanup := newV1TestServer(t)
	defer cleanup()

	const (
		serverID = "radxa-relay"        // a listener on the box
		linkID   = "fwd-server-aaaa1111" // names a server that is NOT listed
		childID  = "relay/fwd-server-aaaa1111/via-7701"
		hostID   = "radxa-host-01"
	)

	p3001AddSession(srv, serverID, &relayMetadata{ListenAddr: "0.0.0.0:7701", Version: "1.20.4", HostID: hostID})
	link := p3001AddSession(srv, linkID, &relayMetadata{
		Version:  "1.20.4",
		HostID:   hostID,
		ServerID: "radxa-relay-443", // declared, and deliberately absent
	})
	p3001AddChannel(link, 3, childID)

	nodes, edges := p3001Topology(t, srv)

	keep := p3001NodeByID(nodes, linkID)
	if keep == nil {
		t.Fatalf("F7c FAILED: the link declared an absent server and was folded away; nodes=%v — "+
			"the host-id guess attributed it to a server that did not declare it", p3001IDs(nodes))
	}
	if kids := p3001ChildIDs(keep); len(kids) != 1 || kids[0] != childID {
		t.Errorf("%q children = %v, want [%s] — the declaring link keeps its own client", linkID, kids, childID)
	}
	if kids := p3001ChildIDs(p3001NodeByID(nodes, serverID)); len(kids) != 0 {
		t.Errorf("%q children = %v, want none — it did not declare this link", serverID, kids)
	}
	if aliases, _ := p3001NodeByID(nodes, serverID)["aliases"].([]interface{}); len(aliases) != 0 {
		t.Errorf("aliases of %q = %v, want none", serverID, aliases)
	}
	assertEdgesResolve(t, nodes, edges)
}

// p3011DialRegister opens a real /ws socket, sends a relay_register whose
// metadata is built from the PRODUCER's own type (so the json tags are under
// test), and returns once peer_hello has been read.
func p3011DialRegister(t *testing.T, ts *httptest.Server, relayID string, meta *relay.RelayMetadata) *websocket.Conn {
	t.Helper()
	reg := relay.ControlMessage{
		Type:     "relay_register",
		RelayID:  relayID,
		Token:    "test-token",
		Metadata: meta,
	}
	payload, err := json.Marshal(reg)
	if err != nil {
		t.Fatalf("marshal registration: %v", err)
	}
	wsURL := "ws" + strings.TrimPrefix(ts.URL, "http") + "/ws"
	conn, _, err := websocket.DefaultDialer.Dial(wsURL, http.Header{
		"Authorization": []string{"Bearer test-token"},
	})
	if err != nil {
		t.Fatalf("dial %s: %v", wsURL, err)
	}
	frame := make([]byte, 5+len(payload))
	frame[0] = 0x42
	binary.BigEndian.PutUint32(frame[1:5], 0)
	copy(frame[5:], payload)
	if err := conn.WriteMessage(websocket.BinaryMessage, frame); err != nil {
		t.Fatalf("send registration: %v", err)
	}
	conn.SetReadDeadline(time.Now().Add(2 * time.Second))
	if _, _, err := conn.ReadMessage(); err != nil {
		t.Fatalf("no peer_hello after registration: %v", err)
	}
	return conn
}
