package server

// P39-01 / P39-02 — a relay that IS a probe server is published as type "server".
//
// The contract: RelayMetadata carries server_role (stamped from a non-empty
// ListenAddr); relayNodeFor types that session's node "server"; a later
// forwarder link must still fold into it as an alias. Older relays send no
// claim and stay type "relay" exactly as before.

import (
	"encoding/json"
	"testing"
)

func TestP39_01_TopologyServerType(t *testing.T) {
	t.Run("server_role true publishes type server", func(t *testing.T) {
		srv, cleanup := newV1TestServer(t)
		defer cleanup()

		p3001AddSession(srv, "radxa", &relayMetadata{
			ListenAddr: "0.0.0.0:7701",
			Version:    "1.20.18",
			HostID:     "radxa-host-01",
			ServerRole: true,
		})

		nodes, _ := p3001Topology(t, srv)
		node := p3001NodeByID(nodes, "radxa")
		if node == nil {
			t.Fatalf("radxa node missing; nodes=%v", p3001IDs(nodes))
		}
		if node["type"] != "server" {
			t.Fatalf("radxa type = %v, want server (node: %v)", node["type"], node)
		}
	})

	t.Run("absent server_role keeps type relay", func(t *testing.T) {
		srv, cleanup := newV1TestServer(t)
		defer cleanup()

		p3001AddSession(srv, "old-relay", &relayMetadata{
			ListenAddr: "0.0.0.0:7701",
			Version:    "1.20.18",
			HostID:     "old-host-01",
		})

		nodes, _ := p3001Topology(t, srv)
		node := p3001NodeByID(nodes, "old-relay")
		if node == nil {
			t.Fatalf("old-relay node missing; nodes=%v", p3001IDs(nodes))
		}
		if node["type"] != "relay" {
			t.Fatalf("old-relay type = %v, want relay (node: %v)", node["type"], node)
		}
	})

	t.Run("forwarder link folds as alias into server-typed peer", func(t *testing.T) {
		srv, cleanup := newV1TestServer(t)
		defer cleanup()

		const (
			peerID  = "radxa"
			fwdID   = "fwd-srv-radxa"
			childID = "relay/fwd-srv-radxa/dietpi-arr"
			hostID  = "radxa-host-01"
		)
		p3001AddSession(srv, peerID, &relayMetadata{
			ListenAddr: "0.0.0.0:7701",
			Version:    "1.20.18",
			HostID:     hostID,
			ServerRole: true,
			ServerID:   peerID,
		})
		fwd := p3001AddSession(srv, fwdID, &relayMetadata{
			Version:  "1.20.18",
			HostID:   hostID,
			ServerID: peerID,
		})
		p3001AddChannel(fwd, 1, childID)

		nodes, edges := p3001Topology(t, srv)
		peer := p3001NodeByID(nodes, peerID)
		if peer == nil {
			t.Fatalf("radxa node missing; nodes=%v", p3001IDs(nodes))
		}
		if peer["type"] != "server" {
			t.Fatalf("radxa type = %v, want server", peer["type"])
		}
		if leaked := p3001NodeByID(nodes, fwdID); leaked != nil {
			t.Fatalf("forwarder %q is a separate node; want folded into %q", fwdID, peerID)
		}
		aliases, _ := peer["aliases"].([]interface{})
		foundAlias := false
		for _, a := range aliases {
			if a == fwdID {
				foundAlias = true
			}
		}
		if !foundAlias {
			t.Fatalf("aliases of %q = %v, want [%s]", peerID, aliases, fwdID)
		}
		kids := p3001ChildIDs(peer)
		foundChild := false
		for _, k := range kids {
			if k == childID {
				foundChild = true
			}
		}
		if !foundChild {
			t.Fatalf("children of %q = %v, want %q", peerID, kids, childID)
		}
		assertEdgesResolve(t, nodes, edges)
	})
}

func TestP39_01_OldRelayUnchanged(t *testing.T) {
	// A pre-P39 relay wire payload has no server_role key at all. Decoding it
	// must leave the claim false and the topology node type "relay".
	old := []byte(`{"listen_addr":"0.0.0.0:7701","version":"1.20.18","host_id":"old-host-01","server_id":"old-relay"}`)
	var meta relayMetadata
	if err := json.Unmarshal(old, &meta); err != nil {
		t.Fatalf("decode old relay metadata: %v", err)
	}
	if meta.ServerRole {
		t.Fatalf("old payload decoded ServerRole=true; absence must be no claim")
	}

	srv, cleanup := newV1TestServer(t)
	defer cleanup()
	p3001AddSession(srv, "old-relay", &meta)
	nodes, _ := p3001Topology(t, srv)
	node := p3001NodeByID(nodes, "old-relay")
	if node == nil || node["type"] != "relay" {
		t.Fatalf("old relay node = %v, want type relay", node)
	}
}
