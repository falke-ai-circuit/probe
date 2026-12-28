package server

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"strings"
	"testing"
	"time"
)

// P36-04 — comms tests against the real peer dietpi-arr (P36-03I).
//
// Two legs, both additive to the existing loopback tests (which stay as the
// fast default):
//
//	client<->server: the OVH server at 139.99.209.235:7701 and the arm64 agent
//	                 registered there as `dietpi-arr` — agent row + an exec
//	                 round-trip whose stdout is checked for a fresh marker;
//	server<->server: the arm64 probe server on dietpi-arr at 100.73.49.63:7702
//	                 — /health plus a v1 API round-trip.
//
// Opt-in gate: PROBE_REALPEER=1 makes these legs run; with the gate unset they
// SKIP so `go test ./...` stays fast and offline. Once the gate is ON they
// never skip — an unreachable peer, a missing operator token or a missing
// agent FAILS the test (P36-05 checks exactly that).

const (
	p3604OvhPeer      = "http://139.99.209.235:7701" // OVH server, agent dietpi-arr registered /ws
	p3604DietpiServer = "http://100.73.49.63:7702"   // arm64 probe server on dietpi-arr (tailnet only)
	p3604DietpiAgent  = "dietpi-arr"
	p3604TokenFile    = "/opt/data/projects/ANCHOR/.secrets/probe_operator_token"
)

func p3604EnvOr(key, def string) string {
	if v := strings.TrimSpace(os.Getenv(key)); v != "" {
		return v
	}
	return def
}

// p3604Settings resolves the peer endpoints and the operator token, or skips
// the test when the real-peer opt-in is not set. Never logs the token.
func p3604Settings(t *testing.T) (ovhBase, dietpiBase, token string) {
	t.Helper()
	if os.Getenv("PROBE_REALPEER") == "" {
		t.Skip("P36-04 real-peer leg: set PROBE_REALPEER=1 to dial dietpi-arr (100.73.49.63:7702 / 139.99.209.235:7701)")
	}
	ovhBase = p3604EnvOr("PROBE_REALPEER_OVH", p3604OvhPeer)
	dietpiBase = p3604EnvOr("PROBE_REALPEER_DIETPI", p3604DietpiServer)

	token = strings.TrimSpace(os.Getenv("PROBE_REALPEER_TOKEN"))
	if token == "" {
		path := p3604EnvOr("PROBE_REALPEER_TOKEN_FILE", p3604TokenFile)
		b, err := os.ReadFile(path)
		if err != nil {
			t.Fatalf("real-peer leg: operator token unavailable (%s): %v — set PROBE_REALPEER_TOKEN or fix PROBE_REALPEER_TOKEN_FILE", path, err)
		}
		token = strings.TrimSpace(string(b))
	}
	if token == "" {
		t.Fatalf("real-peer leg: operator token is empty")
	}

	// The legs exist to name a real peer — never a loopback stub.
	for name, base := range map[string]string{"ovh": ovhBase, "dietpi": dietpiBase} {
		u, err := url.Parse(base)
		if err != nil || u.Host == "" {
			t.Fatalf("real-peer leg: %s endpoint %q is not a URL", name, base)
		}
		switch u.Hostname() {
		case "127.0.0.1", "localhost", "::1":
			t.Fatalf("real-peer leg: %s endpoint %s is loopback — the real-peer leg must name dietpi-arr", name, base)
		}
	}
	return
}

func p3604Do(t *testing.T, client *http.Client, method, target, token string, body []byte) (int, []byte) {
	t.Helper()
	var rd io.Reader
	if body != nil {
		rd = bytes.NewReader(body)
	}
	req, err := http.NewRequest(method, target, rd)
	if err != nil {
		t.Fatalf("%s %s: %v", method, target, err)
	}
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := client.Do(req)
	if err != nil {
		t.Fatalf("%s %s: peer unreachable (real-peer leg fails, never skips once PROBE_REALPEER=1): %v", method, target, err)
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatalf("%s %s: read body: %v", method, target, err)
	}
	return resp.StatusCode, raw
}

// TestP36_04_ClientServerRealPeerDietpi is the client<->server leg: the real
// OVH server lists the arm64 agent `dietpi-arr` over ws and round-trips a
// command through it.
func TestP36_04_ClientServerRealPeerDietpi(t *testing.T) {
	ovhBase, _, token := p3604Settings(t)
	client := &http.Client{Timeout: 40 * time.Second}

	// 1. Connection evidence: the agent row the live server holds for dietpi-arr.
	code, raw := p3604Do(t, client, http.MethodGet, ovhBase+"/api/v1/agents", token, nil)
	if code != http.StatusOK {
		t.Fatalf("GET %s/api/v1/agents: HTTP %d, body: %.200s", ovhBase, code, raw)
	}
	var list struct {
		OK   bool `json:"ok"`
		Data []struct {
			AgentID       string `json:"agent_id"`
			Name          string `json:"name"`
			Version       string `json:"version"`
			OS            string `json:"os"`
			Arch          string `json:"arch"`
			Status        string `json:"status"`
			Mode          string `json:"mode"`
			LastHeartbeat string `json:"last_heartbeat"`
		} `json:"data"`
	}
	if err := json.Unmarshal(raw, &list); err != nil {
		t.Fatalf("GET /api/v1/agents: unmarshal: %v (body: %.200s)", err, raw)
	}
	if !list.OK {
		t.Fatalf("GET /api/v1/agents: ok=false")
	}
	found := false
	for _, a := range list.Data {
		if a.AgentID == p3604DietpiAgent || a.Name == p3604DietpiAgent {
			found = true
			t.Logf("client<->server peer=%s host=%s agent_id=%s version=%s os=%s arch=%s mode=%s status=%s last_heartbeat=%s",
				p3604DietpiAgent, ovhBase, a.AgentID, a.Version, a.OS, a.Arch, a.Mode, a.Status, a.LastHeartbeat)
			if a.Arch != "arm64" {
				t.Errorf("dietpi-arr arch = %q, want arm64", a.Arch)
			}
		}
	}
	if !found {
		t.Fatalf("agent %q not registered on %s (agents: %.300s)", p3604DietpiAgent, ovhBase, raw)
	}

	// 2. Message round-trip through the real agent: the marker is unique per
	//    run, so a cached/stubbed response cannot satisfy the check.
	marker := fmt.Sprintf("p36-04-roundtrip-%d", time.Now().UnixNano())
	body, _ := json.Marshal(map[string]string{"command": "echo " + marker})
	start := time.Now()
	code, raw = p3604Do(t, client, http.MethodPost, ovhBase+"/api/v1/agents/"+p3604DietpiAgent+"/exec", token, body)
	elapsed := time.Since(start)
	if code != http.StatusOK {
		t.Fatalf("POST /api/v1/agents/%s/exec: HTTP %d, body: %.300s", p3604DietpiAgent, code, raw)
	}
	var execResp struct {
		OK   bool `json:"ok"`
		Data struct {
			Stdout    string `json:"stdout"`
			Stderr    string `json:"stderr"`
			ExitCode  int    `json:"exit_code"`
			Principal string `json:"principal"`
		} `json:"data"`
	}
	if err := json.Unmarshal(raw, &execResp); err != nil {
		t.Fatalf("exec: unmarshal: %v (body: %.300s)", err, raw)
	}
	if !execResp.OK {
		t.Fatalf("exec: ok=false (body: %.300s)", raw)
	}
	t.Logf("client<->server round-trip peer=%s host=%s http=%d exit_code=%d principal=%s elapsed=%s stdout=%q",
		p3604DietpiAgent, ovhBase, code, execResp.Data.ExitCode, execResp.Data.Principal, elapsed.Round(time.Millisecond), strings.TrimSpace(execResp.Data.Stdout))
	if execResp.Data.ExitCode != 0 {
		t.Fatalf("exec exit_code = %d (stderr: %q)", execResp.Data.ExitCode, execResp.Data.Stderr)
	}
	if !strings.Contains(execResp.Data.Stdout, marker) {
		t.Fatalf("exec stdout %q does not carry the round-trip marker %q", execResp.Data.Stdout, marker)
	}
}

// TestP36_04_ServerServerRealPeerDietpi is the server<->server leg: /health and
// a v1 API round-trip against the arm64 probe server on dietpi-arr.
func TestP36_04_ServerServerRealPeerDietpi(t *testing.T) {
	_, dietpiBase, token := p3604Settings(t)
	client := &http.Client{Timeout: 20 * time.Second}

	code, raw := p3604Do(t, client, http.MethodGet, dietpiBase+"/health", "", nil)
	if code != http.StatusOK {
		t.Fatalf("GET %s/health: HTTP %d, body: %.200s", dietpiBase, code, raw)
	}
	var health map[string]any
	if err := json.Unmarshal(raw, &health); err != nil {
		t.Fatalf("GET /health: unmarshal: %v (body: %.200s)", err, raw)
	}
	version, _ := health["server_version"].(string)
	uptime, _ := health["uptime_seconds"].(float64)
	t.Logf("server<->server /health peer=dietpi-arr host=%s http=%d status=%v server_version=%s uptime_seconds=%.0f",
		dietpiBase, code, health["status"], version, uptime)
	if health["status"] != "ok" || version == "" {
		t.Fatalf("unexpected /health body: %.200s", raw)
	}
	if uptime <= 0 {
		t.Fatalf("/health uptime_seconds = %v, want > 0", uptime)
	}

	// v1 API round-trip on the same arm64 server: the APIResponse envelope.
	code, raw = p3604Do(t, client, http.MethodGet, dietpiBase+"/api/v1/agents", token, nil)
	if code != http.StatusOK && code != http.StatusUnauthorized && code != http.StatusForbidden {
		t.Fatalf("GET %s/api/v1/agents: HTTP %d, body: %.200s", dietpiBase, code, raw)
	}
	if code == http.StatusOK {
		var apiResp struct {
			OK   bool  `json:"ok"`
			Data []any `json:"data"`
		}
		if err := json.Unmarshal(raw, &apiResp); err != nil {
			t.Fatalf("GET /api/v1/agents: unmarshal v1 envelope: %v (body: %.200s)", err, raw)
		}
		if !apiResp.OK {
			t.Fatalf("GET /api/v1/agents: ok=false (body: %.200s)", raw)
		}
		t.Logf("server<->server API round-trip peer=dietpi-arr host=%s endpoint=/api/v1/agents http=%d ok=%v rows=%d",
			dietpiBase, code, apiResp.OK, len(apiResp.Data))
	} else {
		// A peer that enforces auth answers the round-trip with a typed v1
		// refusal — still a real HTTP round-trip against dietpi-arr.
		t.Logf("server<->server API round-trip peer=dietpi-arr host=%s endpoint=/api/v1/agents http=%d body=%.200s",
			dietpiBase, code, raw)
	}
}
