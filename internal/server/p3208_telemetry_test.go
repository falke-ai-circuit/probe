package server

// P32-08 — leg 2 ("surfaced to the server"): the server-facing read path sees
// the post-hop state.
//
// Surface (design §5, already landed by P32-05/P32-07): the `agent_metrics`
// sensor exposes the agentFailoverHops counter as `failover_hops`
// (internal/agent/sensors_agent.go:23,38). The server reads a sensor through
// Server.forwardToAgent(TypeSensorRead) — the same forwarder the flow command
// step (internal/server/flows_dispatcher.go:201) and the task executor
// (internal/server/tasks.go:267) use; at this head there is no dedicated HTTP
// route for sensor reads (the /api/v1/agents/{id}/sensors routes are
// assignment/enable/disable only).
//
// The cell runs the real server and a real agent whose candidate 0 is a dead
// listener and candidate 1 is the test server's /ws: the agent hops, registers
// on candidate 1, and the server then reads `agent_metrics` and requires
// failover_hops >= 1.

import (
	"net"
	"path/filepath"
	"testing"
	"time"

	"github.com/falke-ai-circuit/probe/internal/agent"
	"github.com/falke-ai-circuit/probe/internal/protocol"
)

// p3208DeadCandidate returns a ws URL whose listener accepts and closes at
// once: the walker classifies the dial failure as transport and hops.
func p3208DeadCandidate(t *testing.T) string {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen dead candidate: %v", err)
	}
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			_ = c.Close()
		}
	}()
	t.Cleanup(func() { _ = ln.Close() })
	return "ws://" + ln.Addr().String() + "/ws"
}

// TestP3208_ServerSensorReadSeesFailoverHops proves the server-facing read
// path observes the hop: after the agent fails candidate 0 and registers on
// candidate 1, forwardToAgent(TypeSensorRead, agent_metrics) returns a
// SensorResult whose payload carries failover_hops >= 1.
func TestP3208_ServerSensorReadSeesFailoverHops(t *testing.T) {
	srv, ts, cleanup := p3110Server(t)
	defer cleanup()

	deadURL := p3208DeadCandidate(t)
	liveURL := p3110WSURL(ts)
	const agentName = "p3208-telemetry"

	a := agent.New(agent.Config{
		Mode:        "outbound",
		URL:         deadURL,
		Targets:     []agent.ServerTarget{{URL: deadURL}, {URL: liveURL}},
		Token:       "test-token",
		Name:        agentName,
		Permissions: "full",
		StatusPath:  filepath.Join(t.TempDir(), "status.json"),
		BackoffMin:  10 * time.Millisecond,
		BackoffMax:  50 * time.Millisecond,
	})
	go func() { _ = a.Run() }()
	t.Cleanup(a.Stop)

	p2104Wait(t, "agent registration on candidate 1 after hop", func() bool {
		ok, _, _ := srv.AgentDispatchability(agentName)
		return ok
	})
	if got := a.ActiveServer(); got != liveURL {
		t.Fatalf("active server = %q, want candidate 1 %q", got, liveURL)
	}
	if hops := a.FailoverHops(); hops < 1 {
		t.Fatalf("walker hops = %d, want >= 1 before the server read", hops)
	}

	res, err := srv.forwardToAgentWithTimeout(agentName, protocol.TypeSensorRead,
		protocol.SensorReadParams{Name: "agent_metrics"}, 20*time.Second, "")
	if err != nil {
		t.Fatalf("server forwardToAgent(TypeSensorRead agent_metrics): %v", err)
	}
	top, ok := res.(map[string]interface{})
	if !ok {
		t.Fatalf("SensorResult is not an object: %T %v", res, res)
	}
	if name, _ := top["name"].(string); name != "agent_metrics" {
		t.Fatalf("SensorResult.name = %q, want agent_metrics (result=%v)", name, top)
	}
	payload, ok := top["payload"].(map[string]interface{})
	if !ok {
		t.Fatalf("SensorResult.payload is not an object: %v", top)
	}
	hops, ok := payload["failover_hops"].(float64)
	if !ok {
		t.Fatalf("agent_metrics payload has no numeric failover_hops: %v", payload)
	}
	if hops < 1 {
		t.Fatalf("server read agent_metrics failover_hops = %v, want >= 1", hops)
	}
	t.Logf("server read agent_metrics payload: %v", payload)
}
