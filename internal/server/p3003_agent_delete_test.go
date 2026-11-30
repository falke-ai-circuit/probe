package server

// P30-03 — deleting an agent must leave nothing behind.
//
// Measured defect (probe-radxa): two agents already deleted from the roster
// still answered from GET /api/v1/forward-policies ({"count":2,"policies":{...}}).
// Registry.Remove is correct and stays correct — it touches the agent map and
// the registry document only. The durable forward-policy row lives in a SECOND
// store (forward_policies.json) and had no removal path at all, so a deleted
// agent's policy outlived it.
//
// What these tests hold the delete handler to:
//   - a stale agent with a policy is deleted, and neither the live endpoint nor
//     the on-disk document mentions it afterwards;
//   - a restart (a second server over the same store dir) does not resurrect it;
//   - a neighbour's policy is untouched by the delete;
//   - a CONNECTED agent is still refused with 409 AGENT_CONNECTED, and the
//     refusal happens BEFORE any policy write — a refused delete must not
//     silently strip a live agent's forwarding policy;
//   - when the policy write fails, the delete fails loudly (500) and the agent
//     row is still there: half-removed is never an outcome.

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sort"
	"testing"
)

// p3003Server builds a server whose registry lives in a temp dir, so
// forwardPoliciesPath() resolves to <dir>/forward_policies.json — the same
// "beside registry.json" rule production uses — and persistence is real
// rather than the in-memory-only mode an empty registry path selects.
func p3003Server(t *testing.T, dir string) (*Server, func()) {
	t.Helper()
	srv := NewServer("", "test-token", filepath.Join(dir, "registry.json"))
	srv.mux = http.NewServeMux()
	srv.registerRoutes()
	return srv, func() { srv.registry.Stop() }
}

// p3003Delete issues the operator delete over the real mux.
func p3003Delete(t *testing.T, srv *Server, agentID string) *httptest.ResponseRecorder {
	t.Helper()
	rec := httptest.NewRecorder()
	srv.mux.ServeHTTP(rec, httptest.NewRequest("DELETE", "/api/v1/agents/"+agentID, nil))
	return rec
}

// p3003Policies reads GET /api/v1/forward-policies as the UI's poller would.
func p3003Policies(t *testing.T, srv *Server) (map[string]string, int) {
	t.Helper()
	rec := httptest.NewRecorder()
	srv.mux.ServeHTTP(rec, httptest.NewRequest("GET", "/api/v1/forward-policies", nil))
	var body struct {
		OK       bool              `json:"ok"`
		Policies map[string]string `json:"policies"`
		Count    int               `json:"count"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatalf("GET /api/v1/forward-policies: unmarshal %q: %v", rec.Body.String(), err)
	}
	if !body.OK || body.Count != len(body.Policies) {
		t.Fatalf("GET /api/v1/forward-policies: count=%d policies=%d (body %s)", body.Count, len(body.Policies), rec.Body.String())
	}
	return body.Policies, body.Count
}

// p3003DiskPolicies reads the on-disk document — the thing a restart reads.
func p3003DiskPolicies(t *testing.T, dir string) map[string]string {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join(dir, "forward_policies.json"))
	if err != nil {
		t.Fatalf("read forward_policies.json: %v", err)
	}
	var doc forwardPolicyDoc
	if err := json.Unmarshal(raw, &doc); err != nil {
		t.Fatalf("parse forward_policies.json %q: %v", raw, err)
	}
	return doc.Policies
}

func p3003Keys(m map[string]string) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

// TestP3003_DeleteDropsPolicyRow is clause D: the exact endpoint and file the
// defect was measured on.
//
// Falsifying run (base d49774c): after the DELETE the live endpoint answers
// count=1 with the deleted id still listed, and forward_policies.json still
// carries it. Both assertions below fail there.
func TestP3003_DeleteDropsPolicyRow(t *testing.T) {
	dir := t.TempDir()
	srv, cleanup := p3003Server(t, dir)
	defer cleanup()

	srv.registry.Register("agent-dead", "dead", "1.0", "linux", "amd64", "outbound", nil)
	if err := srv.SetForwardPolicy("agent-dead", "relay_all"); err != nil {
		t.Fatalf("set policy: %v", err)
	}
	if got, _ := p3003Policies(t, srv); len(got) != 1 {
		t.Fatalf("precondition: policies = %v, want one row", p3003Keys(got))
	}

	rec := p3003Delete(t, srv, "agent-dead")
	if rec.Code != http.StatusOK {
		t.Fatalf("DELETE stale agent: status = %d (body %s)", rec.Code, rec.Body.String())
	}

	live, count := p3003Policies(t, srv)
	if count != 0 {
		t.Fatalf("after delete, GET /api/v1/forward-policies count = %d policies = %v — the deleted agent still owns a policy row", count, p3003Keys(live))
	}
	if _, ok := live["agent-dead"]; ok {
		t.Fatalf("after delete, live policies still name agent-dead: %v", p3003Keys(live))
	}

	disk := p3003DiskPolicies(t, dir)
	if _, ok := disk["agent-dead"]; ok {
		t.Fatalf("after delete, forward_policies.json still names agent-dead: %v (a restart would resurrect the row)", p3003Keys(disk))
	}

	// The registry row is gone too — the policy cleanup must not have replaced
	// the delete it accompanies.
	if _, err := srv.registry.GetHealth("agent-dead"); err == nil {
		t.Fatal("agent row survived the delete")
	}
}

// TestP3003_DeleteSurvivesRestart is clause C's second half for the policy
// store: a second server over the same directory reads the pruned document.
func TestP3003_DeleteSurvivesRestart(t *testing.T) {
	dir := t.TempDir()
	srv, cleanup := p3003Server(t, dir)
	srv.registry.Register("agent-dead", "dead", "1.0", "linux", "amd64", "outbound", nil)
	if err := srv.SetForwardPolicy("agent-dead", "relay"); err != nil {
		t.Fatalf("set policy: %v", err)
	}
	if rec := p3003Delete(t, srv, "agent-dead"); rec.Code != http.StatusOK {
		t.Fatalf("DELETE: status = %d (body %s)", rec.Code, rec.Body.String())
	}
	cleanup()

	// Restart: NewServer loads the persisted documents, exactly as a container
	// restart does.
	restarted, cleanup2 := p3003Server(t, dir)
	defer cleanup2()
	live, count := p3003Policies(t, restarted)
	if count != 0 {
		t.Fatalf("after restart, forward-policies count = %d policies = %v — the deleted policy returned", count, p3003Keys(live))
	}
	for _, rec := range restarted.registry.ListAgents() {
		if rec.AgentID == "agent-dead" {
			t.Fatal("after restart, the deleted agent is back in the roster")
		}
	}
}

// TestP3003_DeleteSparesNeighbourPolicy: the cleanup is keyed on the agent
// being deleted, not a blanket flush.
func TestP3003_DeleteSparesNeighbourPolicy(t *testing.T) {
	dir := t.TempDir()
	srv, cleanup := p3003Server(t, dir)
	defer cleanup()

	srv.registry.Register("agent-dead", "dead", "1.0", "linux", "amd64", "outbound", nil)
	srv.registry.Register("agent-kept", "kept", "1.0", "linux", "amd64", "outbound", nil)
	for id, pol := range map[string]string{"agent-dead": "relay_all", "agent-kept": "relay"} {
		if err := srv.SetForwardPolicy(id, pol); err != nil {
			t.Fatalf("set policy %s: %v", id, err)
		}
	}

	if rec := p3003Delete(t, srv, "agent-dead"); rec.Code != http.StatusOK {
		t.Fatalf("DELETE: status = %d (body %s)", rec.Code, rec.Body.String())
	}

	live, count := p3003Policies(t, srv)
	if count != 1 || live["agent-kept"] != "relay" {
		t.Fatalf("neighbour policy damaged: count = %d policies = %v, want exactly {agent-kept: relay}", count, p3003Keys(live))
	}
	disk := p3003DiskPolicies(t, dir)
	if disk["agent-kept"] != "relay" {
		t.Fatalf("on-disk neighbour policy damaged: %v", disk)
	}
}

// TestP3003_ConnectedRefusalKeepsPolicy pins the ORDER of the handler's checks.
// A live agent's delete is refused (409 AGENT_CONNECTED) and the refusal must
// happen before any policy write: stripping the policy of an agent that stayed
// connected would turn a refusal into a silent half-delete.
func TestP3003_ConnectedRefusalKeepsPolicy(t *testing.T) {
	dir := t.TempDir()
	srv, cleanup := p3003Server(t, dir)
	defer cleanup()

	srv.registry.Register("agent-live", "live", "1.0", "linux", "amd64", "outbound", nil)
	if err := srv.SetForwardPolicy("agent-live", "relay_all"); err != nil {
		t.Fatalf("set policy: %v", err)
	}
	srv.mu.Lock()
	srv.conns["agent-live"] = stubConn{}
	srv.mu.Unlock()

	rec := p3003Delete(t, srv, "agent-live")
	if rec.Code != http.StatusConflict {
		t.Fatalf("DELETE connected agent: status = %d, want 409 (body %s)", rec.Code, rec.Body.String())
	}
	var body APIResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatalf("unmarshal refusal %q: %v", rec.Body.String(), err)
	}
	if body.Error == nil || body.Error.Code != "AGENT_CONNECTED" {
		t.Fatalf("refusal code = %+v, want AGENT_CONNECTED", body.Error)
	}

	if _, err := srv.registry.GetHealth("agent-live"); err != nil {
		t.Fatalf("refused delete removed the row: %v", err)
	}
	live, count := p3003Policies(t, srv)
	if count != 1 || live["agent-live"] != "relay_all" {
		t.Fatalf("refused delete stripped the connected agent's policy: count = %d policies = %v", count, p3003Keys(live))
	}
	disk := p3003DiskPolicies(t, dir)
	if disk["agent-live"] != "relay_all" {
		t.Fatalf("refused delete stripped the on-disk policy: %v", disk)
	}
}

// TestP3003_PolicyWriteFailureKeepsAgent: the delete is atomic in the only
// direction it can be. If the policy document cannot be written, the operator
// gets a named 500 and the agent is STILL THERE — never an agent that is gone
// while its policy is still listed (the measured defect, inverted).
func TestP3003_PolicyWriteFailureKeepsAgent(t *testing.T) {
	dir := t.TempDir()
	// A regular file where the policy document's directory would be: MkdirAll
	// inside writeFileAtomic fails, which is the environment-level write error
	// an operator hits on a full or read-only store, minus the permission
	// plumbing.
	blocker := filepath.Join(dir, "blocked")
	if err := os.WriteFile(blocker, []byte("not a directory"), 0o600); err != nil {
		t.Fatalf("write blocker: %v", err)
	}
	t.Setenv("PROBE_FORWARD_POLICY_DB", filepath.Join(blocker, "forward_policies.json"))

	srv, cleanup := p3003Server(t, dir)
	defer cleanup()
	srv.registry.Register("agent-dead", "dead", "1.0", "linux", "amd64", "outbound", nil)
	// Persistence is broken for this path, so the in-memory row is installed
	// directly: the subject here is the delete path, not the setter.
	srv.forwardMu.Lock()
	srv.forwardPolicies["agent-dead"] = "relay_all"
	srv.forwardMu.Unlock()

	rec := p3003Delete(t, srv, "agent-dead")
	if rec.Code != http.StatusInternalServerError {
		t.Fatalf("DELETE with unwritable policy store: status = %d, want 500 (body %s)", rec.Code, rec.Body.String())
	}
	var body APIResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatalf("unmarshal %q: %v", rec.Body.String(), err)
	}
	if body.Error == nil || body.Error.Code != "POLICY_DROP_FAILED" {
		t.Fatalf("error = %+v, want POLICY_DROP_FAILED", body.Error)
	}
	if _, err := srv.registry.GetHealth("agent-dead"); err != nil {
		t.Fatalf("a failed policy drop must leave the agent present and retryable: %v", err)
	}
	if pol := srv.GetForwardPolicy("agent-dead"); pol != "relay_all" {
		t.Fatalf("failed drop changed the in-memory policy: %q", pol)
	}
}

// TestP3003_DeleteUnknownAgent: a delete that names nothing is still a 404 and
// must not require a policy store at all.
func TestP3003_DeleteUnknownAgent(t *testing.T) {
	dir := t.TempDir()
	srv, cleanup := p3003Server(t, dir)
	defer cleanup()

	rec := p3003Delete(t, srv, "agent-nobody")
	if rec.Code != http.StatusNotFound {
		t.Fatalf("DELETE unknown agent: status = %d, want 404 (body %s)", rec.Code, rec.Body.String())
	}
}
