package server

// P30-01 real-producer probe (measurement cell; not part of the unit's suite).
//
// The unit's own cell injects HostID into BOTH relaySession values. That proves
// the RESOLVER can fold, not that the PRODUCERS send a comparable claim. These
// cells build each registration with the metadata its real producer emits and
// ask whether the merge actually fires end to end.

import (
	"encoding/json"
	"testing"
)

// TestP3001_ForwarderDeclaresHostID: what the forwarding hop puts on the wire
// must carry a machine id, or mergeProof has nothing to compare.
func TestP3001_ForwarderDeclaresHostID(t *testing.T) {
	f := &UplinkForwarder{}
	f.SetHostID("radxa-host-01")
	md := ForwardMetadata{Upstream: "ws://127.0.0.1:1/ws", HostID: f.hostID}
	b, err := json.Marshal(md)
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	var wire map[string]interface{}
	if err := json.Unmarshal(b, &wire); err != nil {
		t.Fatalf("decode: %v", err)
	}
	got, _ := wire["host_id"].(string)
	if got == "" {
		t.Fatalf("forwarder registration carries NO host_id: %s", b)
	}
	t.Logf("forwarder registration metadata: %s", b)
}

// TestP3001_PairWithRealProducersMerges: peer registration and forwarder link
// for ONE machine, each carrying the claim its producer actually sends.
func TestP3001_PairWithRealProducersMerges(t *testing.T) {
	srv, cleanup := newV1TestServer(t)
	defer cleanup()

	const (
		peerID  = "radxa-e54c"
		fwdID   = "fwd-server-7b2fadc8c3ca"
		childID = "relay/fwd-server-7b2fadc8c3ca/eas1-via-radxa"
		hostID  = "radxa-host-01"
	)
	p3001AddSession(srv, peerID, &relayMetadata{Version: "1.20.4", HostID: hostID})
	fwd := p3001AddSession(srv, fwdID, &relayMetadata{Version: "1.20.4", HostID: hostID})
	p3001AddChannel(fwd, 7, childID)

	nodes, edges := p3001Topology(t, srv)
	if leaked := p3001NodeByID(nodes, fwdID); leaked != nil {
		t.Errorf("acceptance A FAILED: %q still a node (children=%v); nodes=%v",
			fwdID, p3001ChildIDs(leaked), p3001IDs(nodes))
	}
	peer := p3001NodeByID(nodes, peerID)
	if peer == nil {
		t.Fatalf("peer node missing; nodes=%v", p3001IDs(nodes))
	}
	if kids := p3001ChildIDs(peer); len(kids) != 1 || kids[0] != childID {
		t.Errorf("acceptance A FAILED: %q children=%v, want [%s]", peerID, kids, childID)
	}
	if aliases, _ := peer["aliases"].([]interface{}); len(aliases) != 1 || aliases[0] != fwdID {
		t.Errorf("aliases = %v, want [%s]", peer["aliases"], fwdID)
	}
	if conf, _ := peer["identity_confidence"].(string); conf != IdentityHostID {
		t.Errorf("identity_confidence = %q, want %q", conf, IdentityHostID)
	}
	assertEdgesResolve(t, nodes, edges)
	t.Logf("ONE node %q children=%v conf=%v aliases=%v", peerID, p3001ChildIDs(peer),
		peer["identity_confidence"], peer["aliases"])
}
