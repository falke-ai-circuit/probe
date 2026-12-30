package server

// P33-19 — a node that IS a probe server must paint as the SERVER glyph.
//
// The measured defect: radxa runs its own `probe serve` and also connects to
// OVH as agent `radxa-e54c`; /api/v1/topology emitted it as a plain agent row
// (no server marker) and the graph drew the client circle. The fix carries
// the agent's `server_role` claim from agent_info → registry → topology node,
// and the graph paints server-role nodes with the hexagon.
//
// These cells pin the PAYLOAD contract: the marker reaches the wire for a
// server-role agent, and does not appear for a plain client or a relay.

import "testing"

func TestP3319_TopologyMarksServerRoleAgent(t *testing.T) {
	srv, cleanup := newV1TestServer(t)
	defer cleanup()

	// The radxa case: an agent that declared it runs a probe server.
	srv.registry.Register("radxa-e54c", "radxa-e54c", "1.20.18", "linux", "arm64", "outbound", nil, true)
	srv.mu.Lock()
	srv.conns["radxa-e54c"] = stubConn{}
	srv.mu.Unlock()

	// A plain client must stay a client glyph (no marker).
	srv.registry.Register("plain-client", "plain-client", "1.20.18", "linux", "amd64", "outbound", nil, false)
	srv.mu.Lock()
	srv.conns["plain-client"] = stubConn{}
	srv.mu.Unlock()

	nodes, _ := p3001Topology(t, srv)

	radxa := p3001NodeByID(nodes, "radxa-e54c")
	if radxa == nil {
		t.Fatalf("radxa-e54c node missing; nodes=%v", p3001IDs(nodes))
	}
	if got, _ := radxa["server_role"].(bool); !got {
		t.Fatalf("radxa-e54c server_role = %v, want true (payload row: %v)", radxa["server_role"], radxa)
	}
	if radxa["type"] != "agent" {
		t.Fatalf("radxa-e54c type = %v, want agent (server_role is the glyph marker, not a type rewrite)", radxa["type"])
	}

	plain := p3001NodeByID(nodes, "plain-client")
	if plain == nil {
		t.Fatalf("plain-client node missing")
	}
	if v, present := plain["server_role"]; present {
		t.Fatalf("plain-client carries server_role=%v; a plain client must not claim the server glyph", v)
	}

	// The local server node is a server by type, not by the marker.
	local := p3001NodeByID(nodes, "server")
	if local == nil || local["type"] != "server" {
		t.Fatalf("local server node = %v, want type server", local)
	}
}

func TestP3319_RegisterResetsServerRoleOnClaim(t *testing.T) {
	srv, cleanup := newV1TestServer(t)
	defer cleanup()

	srv.registry.Register("box", "box", "1.20.18", "linux", "arm64", "outbound", nil, true)
	srv.mu.Lock()
	srv.conns["box"] = stubConn{}
	srv.mu.Unlock()
	nodes, _ := p3001Topology(t, srv)
	if n := p3001NodeByID(nodes, "box"); n == nil || n["server_role"] != true {
		t.Fatalf("box after server_role register = %v", n)
	}

	// A re-registration that does NOT claim the role clears the stale marker:
	// the claim is per-connection, never sticky.
	srv.registry.Register("box", "box", "1.20.18", "linux", "arm64", "outbound", nil, false)
	nodes, _ = p3001Topology(t, srv)
	if n := p3001NodeByID(nodes, "box"); n == nil {
		t.Fatalf("box node missing after re-register")
	} else if v, present := n["server_role"]; present {
		t.Fatalf("stale server_role survived a re-registration without the claim: %v", v)
	}
}
