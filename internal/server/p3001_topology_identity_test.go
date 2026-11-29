package server

// P30-01 — one node per upstream server, and its downstream clients hang off it.
//
// The measured defect (OVH v1.20.4, 2026-11-29, quoted in the artefact): a
// machine reaching this server twice produced TWO relay nodes —
//
//	radxa-e54c                 children=0          ← operator-facing id, empty
//	fwd-server-7b2fadc8c3ca    children=1          ← container id, carries kids
//
// These cells build that exact pair in-process and assert the graph the
// operator should see. Each one is written so it FAILS on the pre-fix builder:
//   - A2 fails if two nodes survive for one proven machine, or if the children
//     do not land on the peer id.
//   - A3 fails if a pair that cannot be proven is silently merged.
//   - B fails if a local-only client is invisible.
//   - C fails if an edge names an id that is not a node.

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
)

// p3001Topology reads the production endpoint and returns nodes/edges decoded
// as generic maps, so the assertions are about the WIRE shape an operator (and
// Network.tsx) actually receives — not about internal structs.
func p3001Topology(t *testing.T, srv *Server) ([]map[string]interface{}, []map[string]interface{}) {
	t.Helper()
	rec := httptest.NewRecorder()
	req := httptest.NewRequest("GET", "/api/v1/topology", nil)
	srv.mux.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET topology: status=%d body=%s", rec.Code, rec.Body.String())
	}
	var resp struct {
		OK   bool `json:"ok"`
		Data struct {
			Nodes []map[string]interface{} `json:"nodes"`
			Edges []map[string]interface{} `json:"edges"`
		} `json:"data"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatalf("decode topology: %v", err)
	}
	return resp.Data.Nodes, resp.Data.Edges
}

// p3001NodeByID finds a node by id. nil means absent.
func p3001NodeByID(nodes []map[string]interface{}, id string) map[string]interface{} {
	for _, n := range nodes {
		if n["id"] == id {
			return n
		}
	}
	return nil
}

// p3001ChildIDs lists a node's children ids, in wire order.
func p3001ChildIDs(n map[string]interface{}) []string {
	if n == nil {
		return nil
	}
	raw, _ := n["children"].([]interface{})
	out := make([]string, 0, len(raw))
	for _, c := range raw {
		if cm, ok := c.(map[string]interface{}); ok {
			if id, ok := cm["id"].(string); ok {
				out = append(out, id)
			}
		}
	}
	return out
}

// p3001AddSession installs a relay session the way the read loop does, so the
// topology builder sees a real session rather than a stub shape.
func p3001AddSession(srv *Server, relayID string, meta *relayMetadata) *relaySession {
	rs := &relaySession{
		relayID:   relayID,
		channels:  make(map[uint32]*virtualConn),
		metadata:  meta,
		tokenFP:   "7b30e8dd", // the shared fleet fingerprint measured on OVH
		startedAt: "2026-11-29T16:40:15Z",
		done:      make(chan struct{}),
	}
	srv.relayMu.Lock()
	if srv.relays == nil {
		srv.relays = make(map[string]*relaySession)
	}
	srv.relays[relayID] = rs
	srv.relayMu.Unlock()
	return rs
}

// p3001AddChannel registers an agent on a session's channel, as channel_open +
// first-frame registration does.
func p3001AddChannel(rs *relaySession, chanID uint32, agentID string) {
	vc := &virtualConn{channelID: chanID, session: rs, agentID: agentID}
	rs.channelsMu.Lock()
	rs.channels[chanID] = vc
	rs.channelsMu.Unlock()
}

// TestP3001_OneNodePerProvenPeer is acceptance A: the peer registration and the
// forwarder link for ONE machine collapse to a single node, the canonical id is
// the operator-facing peer id, the container id is an alias, and the forwarded
// client hangs off the peer node.
//
// This is the cell that fails at 22c0a01: the builder emitted both ids as nodes
// and put the child on the forwarder one.
func TestP3001_OneNodePerProvenPeer(t *testing.T) {
	srv, cleanup := newV1TestServer(t)
	defer cleanup()

	const (
		peerID  = "radxa-e54c"
		fwdID   = "fwd-server-7b2fadc8c3ca"
		childID = "relay/fwd-server-7b2fadc8c3ca/eas1-via-radxa"
		hostID  = "radxa-host-01"
	)

	// The peer registration: no children of its own channels, but it declares
	// the machine it runs on.
	p3001AddSession(srv, peerID, &relayMetadata{ListenAddr: "", Version: "1.20.4", HostID: hostID})
	// The forwarder link from the SAME box: same HostID, and it carries the
	// forwarded client.
	fwd := p3001AddSession(srv, fwdID, &relayMetadata{ListenAddr: "", Version: "1.20.4", HostID: hostID})
	p3001AddChannel(fwd, 7, childID)

	nodes, edges := p3001Topology(t, srv)

	peer := p3001NodeByID(nodes, peerID)
	if peer == nil {
		t.Fatalf("the operator-facing peer node %q is missing; nodes=%v", peerID, p3001IDs(nodes))
	}
	if leaked := p3001NodeByID(nodes, fwdID); leaked != nil {
		t.Errorf("acceptance A FAILED: %q is still a separate node (children=%v); want it folded into %q as an alias",
			fwdID, p3001ChildIDs(leaked), peerID)
	}
	if kids := p3001ChildIDs(peer); len(kids) != 1 || kids[0] != childID {
		t.Errorf("acceptance A FAILED: %q children = %v, want [%s] — the forwarded client must hang off the peer id",
			peerID, kids, childID)
	}
	aliases, _ := peer["aliases"].([]interface{})
	if len(aliases) != 1 || aliases[0] != fwdID {
		t.Errorf("aliases of %q = %v, want [%s]", peerID, aliases, fwdID)
	}
	if conf, _ := peer["identity_confidence"].(string); conf != IdentityHostID {
		t.Errorf("identity_confidence = %q, want %q for a host-id proof", conf, IdentityHostID)
	}

	// Acceptance C: every edge endpoint must be a real node.
	assertEdgesResolve(t, nodes, edges)
}

// p3001IDs is a test-only helper for failure messages.
func p3001IDs(nodes []map[string]interface{}) []string {
	out := make([]string, 0, len(nodes))
	for _, n := range nodes {
		if id, ok := n["id"].(string); ok {
			out = append(out, id)
		}
	}
	return out
}

// assertEdgesResolve is acceptance C: no edge may name an id that is not a node
// in the tree, and every child must have an edge from its (canonical) parent.
//
// "Node" here means the tree, not the top-level array: children ARE nodes —
// Network.tsx flattens them into the agent list — and the live 1.20.4 endpoint
// has always emitted relayed edges to child ids. Demanding top-level membership
// would be asserting a different API than the one being shipped.
func assertEdgesResolve(t *testing.T, nodes []map[string]interface{}, edges []map[string]interface{}) {
	t.Helper()
	known := make(map[string]bool, len(nodes))
	add := func(n map[string]interface{}) {
		if id, ok := n["id"].(string); ok {
			known[id] = true
		}
		for _, cid := range p3001ChildIDs(n) {
			known[cid] = true
		}
	}
	for _, n := range nodes {
		add(n)
	}
	for _, e := range edges {
		from, _ := e["from"].(string)
		to, _ := e["to"].(string)
		if !known[from] {
			t.Errorf("edge from %q names a node that is not in the graph (%v)", from, p3001IDs(nodes))
		}
		if !known[to] {
			t.Errorf("edge to %q names a node that is not in the graph (%v)", to, p3001IDs(nodes))
		}
	}

	// Every child has an edge from its parent.
	type parentChild struct{ parent, child string }
	seen := make(map[parentChild]bool, len(edges))
	for _, e := range edges {
		from, _ := e["from"].(string)
		to, _ := e["to"].(string)
		seen[parentChild{from, to}] = true
	}
	for _, n := range nodes {
		parent, _ := n["id"].(string)
		for _, child := range p3001ChildIDs(n) {
			if !seen[parentChild{parent, child}] {
				t.Errorf("child %q of %q has no edge from its parent", child, parent)
			}
		}
	}
}

// TestP3001_UnprovenPairStaysTwoNodes is the other half of acceptance A: when
// the two registrations carry NO claim, they must NOT be merged. A merge on a
// guess is worse than the duplication, because it hides a real second host.
func TestP3001_UnprovenPairStaysTwoNodes(t *testing.T) {
	srv, cleanup := newV1TestServer(t)
	defer cleanup()

	const (
		peerID = "radxa-e54c"
		fwdID  = "fwd-server-7b2fadc8c3ca"
	)
	// Same shared token_fp on both, exactly as measured. token_fp is the
	// fleet identity, so it must not merge them.
	p3001AddSession(srv, peerID, &relayMetadata{ListenAddr: "", Version: "1.20.4"})
	p3001AddSession(srv, fwdID, &relayMetadata{ListenAddr: "", Version: "1.20.4"})

	nodes, edges := p3001Topology(t, srv)

	peer := p3001NodeByID(nodes, peerID)
	fwd := p3001NodeByID(nodes, fwdID)
	if peer == nil || fwd == nil {
		t.Fatalf("both unproven ids must stay nodes; got %v", p3001IDs(nodes))
	}
	for _, n := range []map[string]interface{}{peer, fwd} {
		if conf, _ := n["identity_confidence"].(string); conf != IdentityUnknown {
			t.Errorf("node %v identity_confidence = %q, want %q — an unproven pair is labelled, never merged",
				n["id"], conf, IdentityUnknown)
		}
	}
	assertEdgesResolve(t, nodes, edges)
}

// TestP3001_LocalOnlyClientIsVisible is acceptance B: a client the peer keeps
// local (policy local) never opens a channel here, so it can only appear via
// the peer's own advertisement — and it must appear as forwarded:false.
func TestP3001_LocalOnlyClientIsVisible(t *testing.T) {
	srv, cleanup := newV1TestServer(t)
	defer cleanup()

	const (
		peerID  = "radxa-e54c"
		localID = "local-only-sensor"
		relayID = "relayed-sensor"
	)

	rs := p3001AddSession(srv, peerID, &relayMetadata{ListenAddr: "", Version: "1.20.4", HostID: "radxa-host-01"})
	// The peer advertises both: one it keeps local, one it relays to us.
	rs.setAdvertisement([]AdvertisedChild{
		{ID: localID, Name: localID, Version: "1.19.9", Forwarded: false},
		{ID: relayID, Name: relayID, Version: "1.19.9", Forwarded: true},
	}, "radxa-host-01")

	nodes, edges := p3001Topology(t, srv)

	peer := p3001NodeByID(nodes, peerID)
	if peer == nil {
		t.Fatalf("peer node missing; nodes=%v", p3001IDs(nodes))
	}

	var localNode map[string]interface{}
	for _, n := range nodes {
		if kids, ok := n["children"].([]interface{}); ok {
			for _, c := range kids {
				cm, _ := c.(map[string]interface{})
				if cm != nil && cm["id"] == localID {
					localNode = cm
				}
			}
		}
	}
	if localNode == nil {
		t.Fatalf("acceptance B FAILED: the local-only client %q is invisible; %q children = %v",
			localID, peerID, p3001ChildIDs(peer))
	}
	if fwd, ok := localNode["forwarded"].(bool); !ok || fwd {
		t.Errorf("acceptance B FAILED: %q forwarded = %v, want false (local-only is visible but not commandable)",
			localID, localNode["forwarded"])
	}
	if advertises, ok := peer["advertises"].(bool); !ok || !advertises {
		t.Errorf("peer advertises = %v, want true after an advertisement", peer["advertises"])
	}
	assertEdgesResolve(t, nodes, edges)
}

// TestP3001_OldPeerWithNoAdvertisement still renders a node, with no claim
// recorded — acceptance C's "tolerate absent data". Absence must be
// distinguishable from "advertises nothing", so `advertises` must be ABSENT
// here (not false).
func TestP3001_OldPeerWithNoAdvertisement(t *testing.T) {
	srv, cleanup := newV1TestServer(t)
	defer cleanup()

	p3001AddSession(srv, "old-relay", &relayMetadata{ListenAddr: "", Version: ""})

	nodes, edges := p3001Topology(t, srv)
	n := p3001NodeByID(nodes, "old-relay")
	if n == nil {
		t.Fatalf("a peer that advertises nothing must still be a node; got %v", p3001IDs(nodes))
	}
	if _, present := n["advertises"]; present {
		t.Errorf("advertises must be ABSENT for a peer that never claimed (got %v) — otherwise "+
			"'too old to advertise' and 'advertises nothing' render identically", n["advertises"])
	}
	if kids := p3001ChildIDs(n); len(kids) != 0 {
		t.Errorf("children = %v, want [] for a peer with no advertising support", kids)
	}
	assertEdgesResolve(t, nodes, edges)
}

// TestP3001_EmptyAdvertisementIsAClaim: a peer that DOES support advertising
// and reports zero children must publish advertises=true with
// advertised_children=0 — the distinction the pointer exists for.
//
// P30-06 F2: this cell used to inject the empty slice PAST the serialization
// boundary (straight into setAdvertisement), so it never met the
// `advertised_children,omitempty` tag that erased the claim on the wire. It now
// sends a real registration over a real socket: the empty set is marshalled by
// the sender, unmarshalled by the receiver, and asserted in the topology the
// receiver publishes.
func TestP3001_EmptyAdvertisementIsAClaim(t *testing.T) {
	srv, cleanup := newV1TestServer(t)
	defer cleanup()

	ts := httptest.NewServer(srv.mux)
	defer ts.Close()

	conn := p3001RegisterRelay(t, srv, ts, "new-relay", "host-x", []AdvertisedChild{}, true)
	defer conn.Close()

	nodes, _ := p3001Topology(t, srv)
	n := p3001NodeByID(nodes, "new-relay")
	if n == nil {
		t.Fatalf("node missing")
	}
	// Semantics under test: `advertises` means "this peer supports
	// advertising", so a peer that claimed an EMPTY set still advertises.
	// The zero is carried by advertised_children, which is a pointer so the
	// 0 survives JSON — that pair (true + 0) is what renders "advertises
	// nothing", versus both fields absent for a peer too old to advertise.
	if advertises, ok := n["advertises"].(bool); !ok || !advertises {
		t.Errorf("advertises = %v, want true — a peer that claimed an empty set still advertises", n["advertises"])
	}
	count, present := n["advertised_children"]
	if !present {
		t.Fatalf("advertised_children is absent for a peer that claimed zero — the zero did not survive JSON")
	}
	if f, ok := count.(float64); !ok || f != 0 {
		t.Errorf("advertised_children = %v, want 0", count)
	}
}
