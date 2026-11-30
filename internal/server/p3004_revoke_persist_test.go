package server

// P30-04 — a revocation survives a restart, and a corrupt deny-list never
// widens access.
//
// Measured defect (v1.20.4): POST /api/v1/agents/{id}/revoke answered 200,
// GET /api/v1/agents/revoked listed the id, server_ws.go:274 refused that
// client — and the process restarted, the set was born empty, and the revoked
// agent re-registered. The map had no path, no load and no save.
//
// What these cells hold the persistence to:
//   A. a revoke writes <store dir>/revoked_agents.json (0600) naming the id;
//   B. a SECOND server over the same directory — the restart — lists the id
//      and refuses the client at the registration point, with the log line;
//   C. a corrupt document refuses registrations and name the parse error: the
//      one outcome that must never happen is a server that starts clean and
//      admits a revoked id;
//   D. a missing document is a clean first boot, and a server with no store
//      dir says "in memory only" instead of claiming a write;
//   E. a failed write is a named 500 and does not revoke in memory either.

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/falke-ai-circuit/probe/internal/protocol"
	"github.com/gorilla/websocket"
)

// p3004Server builds a server whose registry lives in dir, so
// revokedAgentsPath() resolves beside registry.json — the same rule
// production uses — and persistence is real rather than the memory-only mode
// an empty registry path selects.
func p3004Server(t *testing.T, dir string) (*Server, func()) {
	t.Helper()
	srv := NewServer("", "test-token", filepath.Join(dir, "registry.json"))
	srv.mux = http.NewServeMux()
	srv.registerRoutes()
	return srv, func() { srv.registry.Stop() }
}

// p3004Revoke issues the operator revoke over the real mux.
func p3004Revoke(t *testing.T, srv *Server, agentID string) *httptest.ResponseRecorder {
	t.Helper()
	rec := httptest.NewRecorder()
	srv.mux.ServeHTTP(rec, httptest.NewRequest("POST", "/api/v1/agents/"+agentID+"/revoke", nil))
	return rec
}

// p3004RevokedList reads GET /api/v1/agents/revoked as the UI's poller would.
func p3004RevokedList(t *testing.T, srv *Server) []string {
	t.Helper()
	rec := httptest.NewRecorder()
	srv.mux.ServeHTTP(rec, httptest.NewRequest("GET", "/api/v1/agents/revoked", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /api/v1/agents/revoked: status = %d (body %s)", rec.Code, rec.Body.String())
	}
	var body struct {
		OK   bool `json:"ok"`
		Data struct {
			Revoked []string `json:"revoked_agents"`
		} `json:"data"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatalf("GET /api/v1/agents/revoked: unmarshal %q: %v", rec.Body.String(), err)
	}
	if !body.OK {
		t.Fatalf("GET /api/v1/agents/revoked: ok=false (body %s)", rec.Body.String())
	}
	return body.Data.Revoked
}

// p3004Doc reads the on-disk document — the thing a restart reads.
func p3004Doc(t *testing.T, dir string) (revokedAgentsDoc, os.FileMode) {
	t.Helper()
	path := filepath.Join(dir, "revoked_agents.json")
	info, err := os.Stat(path)
	if err != nil {
		t.Fatalf("stat revoked_agents.json: %v (a revoke must persist before it answers 200)", err)
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read revoked_agents.json: %v", err)
	}
	var doc revokedAgentsDoc
	if err := json.Unmarshal(raw, &doc); err != nil {
		t.Fatalf("parse revoked_agents.json %q: %v", raw, err)
	}
	return doc, info.Mode().Perm()
}

// p3004DialAgent connects a direct agent and sends its AgentInfo — the
// registration message the arrival path reads at server_ws.go:274.
func p3004DialAgent(t *testing.T, ts *httptest.Server, name string) *websocket.Conn {
	t.Helper()
	wsURL := "ws" + strings.TrimPrefix(ts.URL, "http") + "/ws"
	conn, _, err := websocket.DefaultDialer.Dial(wsURL, http.Header{
		"Authorization": []string{"Bearer test-token"},
	})
	if err != nil {
		t.Fatalf("dial %s: %v", wsURL, err)
	}
	res, _ := json.Marshal(protocol.AgentInfo{Name: name, Version: "v-test", OS: "linux", Arch: "amd64"})
	env, _ := json.Marshal(protocol.Envelope{ID: "reg-1", Type: "agent_info", Result: res})
	if err := conn.WriteMessage(websocket.TextMessage, env); err != nil {
		conn.Close()
		t.Fatalf("send agent_info for %s: %v", name, err)
	}
	return conn
}

// p3004RegistryHas reports whether the roster holds a live row for id.
func p3004RegistryHas(srv *Server, id string) bool {
	for _, rec := range srv.registry.ListAgents() {
		if rec.AgentID == id {
			return true
		}
	}
	return false
}

// p3004WaitForLog polls a log capture for a substring. The refusal happens in
// the handler goroutine, so a fixed sleep would be a guess.
func p3004WaitForLog(t *testing.T, capture *p2801LogCapture, needle string) {
	t.Helper()
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		if capture.count(needle) > 0 {
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatalf("log line %q never appeared", needle)
}

// TestP3004_RevokePersistsDocument is clause A: the endpoint writes the
// document, with the id and the restrictive mode.
//
// Falsifying run (base 71d77e4): no such file is ever created — the stat in
// p3004Doc fails and the in-memory map is the only copy.
func TestP3004_RevokePersistsDocument(t *testing.T) {
	dir := t.TempDir()
	srv, cleanup := p3004Server(t, dir)
	defer cleanup()

	if rec := p3004Revoke(t, srv, "a1"); rec.Code != http.StatusOK {
		t.Fatalf("POST revoke: status = %d (body %s)", rec.Code, rec.Body.String())
	}

	doc, perm := p3004Doc(t, dir)
	if len(doc.Revoked) != 1 || doc.Revoked[0] != "a1" {
		t.Fatalf("revoked_agents.json revoked = %v, want [a1]", doc.Revoked)
	}
	if doc.Version != revokedAgentsDocVersion {
		t.Errorf("document version = %d, want %d", doc.Version, revokedAgentsDocVersion)
	}
	if doc.UpdatedAt == "" {
		t.Error("document updated_at is empty: the shape is versioned and stamped")
	}
	if perm != 0o600 {
		t.Errorf("revoked_agents.json mode = %04o, want 0600 (a deny-list is not public state)", perm)
	}

	if list := p3004RevokedList(t, srv); len(list) != 1 || list[0] != "a1" {
		t.Fatalf("GET /api/v1/agents/revoked = %v, want [a1]", list)
	}
}

// TestP3004_RevocationSurvivesRestart is clause B — the unit's headline proof.
// A second server over the same store dir lists the id and refuses the client
// at the registration point, with the refusal on the record.
//
// Falsifying run (base 71d77e4): after the restart the list is empty and the
// client registers, because the map was born empty.
func TestP3004_RevocationSurvivesRestart(t *testing.T) {
	dir := t.TempDir()
	srv, cleanup := p3004Server(t, dir)
	if rec := p3004Revoke(t, srv, "a1"); rec.Code != http.StatusOK {
		t.Fatalf("POST revoke: status = %d (body %s)", rec.Code, rec.Body.String())
	}
	cleanup()

	// Restart: a fresh NewServer over the same directory, as a container
	// restart produces.
	capture := p2801CaptureLog(t)
	restarted, cleanup2 := p3004Server(t, dir)
	defer cleanup2()

	if err := restarted.revokedLoadErr; err != nil {
		t.Fatalf("restart refused to load the document it just wrote: %v", err)
	}
	list := p3004RevokedList(t, restarted)
	if len(list) != 1 || list[0] != "a1" {
		t.Fatalf("after restart GET /api/v1/agents/revoked = %v, want [a1] — the revocation did not survive", list)
	}

	ts := httptest.NewServer(restarted.mux)
	defer ts.Close()

	conn := p3004DialAgent(t, ts, "a1")
	defer conn.Close()

	p3004WaitForLog(t, capture, "revoked agent a1 attempted to connect — rejecting")

	if p3004RegistryHas(restarted, "a1") {
		t.Fatal("a revoked agent registered after the restart — the deny-list did not reach server_ws.go:274")
	}
}

// TestP3004_CorruptDocumentRefusesRegistrations is clause C, the security
// half. A document that exists and cannot be parsed must not read as "nothing
// is revoked".
//
// Both layers are asserted: Start refuses to listen, and a server that is
// serving anyway (a mux built directly, which is what a test or an embedder
// does) refuses every registration through IsRevoked.
//
// Falsifying run: a server that starts clean over `{not json` and accepts the
// revoked id.
func TestP3004_CorruptDocumentRefusesRegistrations(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "revoked_agents.json"), []byte("{not json"), 0o600); err != nil {
		t.Fatalf("write corrupt document: %v", err)
	}

	capture := p2801CaptureLog(t)
	srv, cleanup := p3004Server(t, dir)
	defer cleanup()

	// Layer 1: the process refuses to serve.
	if err := srv.revokedLoadErr; err == nil {
		t.Fatal("corrupt revoked_agents.json loaded without error — a parse failure must never widen access")
	} else if !strings.Contains(err.Error(), "malformed document") {
		t.Errorf("load error = %v, want it to name the parse failure", err)
	}
	if err := srv.Start(); err == nil {
		t.Fatal("Start() served over a corrupt deny-list document")
	} else if !strings.Contains(err.Error(), "revocation state load failed") {
		t.Errorf("Start() error = %v, want the revocation refusal", err)
	}
	p3004WaitForLog(t, capture, "malformed document")

	// The document is untouched: a boot must not rewrite a file it could not
	// read, or the revocations it still holds would be erased.
	raw, err := os.ReadFile(filepath.Join(dir, "revoked_agents.json"))
	if err != nil || string(raw) != "{not json" {
		t.Fatalf("corrupt document was modified at boot: %q (err %v)", raw, err)
	}

	// Layer 2: registrations are refused even though the server is serving.
	ts := httptest.NewServer(srv.mux)
	defer ts.Close()
	conn := p3004DialAgent(t, ts, "a1")
	defer conn.Close()
	p3004WaitForLog(t, capture, "revoked agent a1 attempted to connect — rejecting")

	if p3004RegistryHas(srv, "a1") {
		t.Fatal("an agent registered while the deny-list was unreadable")
	}
	if !srv.RevocationCompromised() {
		t.Error("RevocationCompromised() = false with an unreadable document")
	}

	// A revoke over a compromised set must not overwrite the document with a
	// set built from nothing.
	rec := p3004Revoke(t, srv, "a2")
	if rec.Code != http.StatusInternalServerError {
		t.Fatalf("revoke over corrupt document: status = %d, want 500 (body %s)", rec.Code, rec.Body.String())
	}
	var body APIResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatalf("unmarshal refusal %q: %v", rec.Body.String(), err)
	}
	if body.Error == nil || body.Error.Code != "REVOKE_NOT_PERSISTED" {
		t.Fatalf("error = %+v, want REVOKE_NOT_PERSISTED", body.Error)
	}
}

// TestP3004_MissingDocumentStartsEmpty is clause D's first half: a fresh
// deployment has revoked nobody, and that is not an error.
//
// Falsifying run: a startup that errors on first boot.
func TestP3004_MissingDocumentStartsEmpty(t *testing.T) {
	dir := t.TempDir()
	srv, cleanup := p3004Server(t, dir)
	defer cleanup()

	if err := srv.revokedLoadErr; err != nil {
		t.Fatalf("first boot over an empty dir errored: %v", err)
	}
	if list := p3004RevokedList(t, srv); len(list) != 0 {
		t.Fatalf("first boot lists %v, want empty", list)
	}
	if srv.IsAgentRevoked("anything") {
		t.Fatal("first boot refuses an agent it never revoked")
	}
}

// TestP3004_MemoryOnlyModeSaysSo is clause D's second half: no store dir means
// persistence is DISABLED, and every line says so rather than claiming a write.
func TestP3004_MemoryOnlyModeSaysSo(t *testing.T) {
	capture := p2801CaptureLog(t)
	srv := NewServer("", "test-token", "")
	defer srv.registry.Stop()
	srv.mux = http.NewServeMux()
	srv.registerRoutes()

	if path := srv.RevokedAgentsPath(); path != "" {
		t.Fatalf("RevokedAgentsPath() = %q with no store dir, want \"\" (disabled, not a shared temp file)", path)
	}
	if rec := p3004Revoke(t, srv, "a1"); rec.Code != http.StatusOK {
		t.Fatalf("memory-only revoke: status = %d (body %s)", rec.Code, rec.Body.String())
	}
	if !srv.IsAgentRevoked("a1") {
		t.Error("memory-only revoke did not take effect in memory")
	}
	if capture.count("in memory only") == 0 {
		t.Fatal("no line says \"in memory only\": a disabled write must never read as a persisted one")
	}
	if capture.count("revoked and persisted") != 0 {
		t.Fatal("a line claims the revocation was persisted with no store dir configured")
	}
}

// TestP3004_RevokeWriteFailureNotPersisted: the revoke is atomic in the only
// direction it can be. If the document cannot be written, the operator gets a
// named 500 and the agent is NOT revoked in memory either — a revocation the
// next restart forgets must not be reported as accepted.
//
// The store path must be LOADABLE at construction (a missing file is a clean
// first boot) so this cell isolates the WRITE failure. A path whose parent is
// unreadable is a different state — the compromised set — and is covered by
// TestP3004_CorruptDocumentRefusesRegistrations.
func TestP3004_RevokeWriteFailureNotPersisted(t *testing.T) {
	root := t.TempDir()
	// The document's directory, absent at construction (clean first boot) and
	// then occupied by a regular file: MkdirAll inside writeFileAtomic fails
	// with ENOTDIR, the environment-level write error an operator hits on a
	// full or read-only store, without depending on the test user's uid.
	store := filepath.Join(root, "store")
	t.Setenv("PROBE_REVOKED_AGENTS_DB", filepath.Join(store, "revoked_agents.json"))

	srv, cleanup := p3004Server(t, filepath.Join(root, "registry"))
	defer cleanup()

	if err := srv.revokedLoadErr; err != nil {
		t.Fatalf("precondition: first boot must load cleanly, got %v", err)
	}
	if err := os.WriteFile(store, []byte("not a directory"), 0o600); err != nil {
		t.Fatalf("occupy the store dir with a file: %v", err)
	}

	rec := p3004Revoke(t, srv, "a1")
	if rec.Code != http.StatusInternalServerError {
		t.Fatalf("revoke with unwritable store: status = %d, want 500 (body %s)", rec.Code, rec.Body.String())
	}
	var body APIResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatalf("unmarshal %q: %v", rec.Body.String(), err)
	}
	if body.Error == nil || body.Error.Code != "REVOKE_NOT_PERSISTED" {
		t.Fatalf("error = %+v, want REVOKE_NOT_PERSISTED", body.Error)
	}
	if srv.IsAgentRevoked("a1") {
		t.Fatal("a failed write revoked the agent in memory: the API and the disk disagree")
	}
	if srv.RevocationCompromised() {
		t.Fatal("a WRITE failure marked the set compromised — that state is reserved for an unreadable document")
	}
}

// TestP3004_EnvOverrideWins pins the path rule: PROBE_REVOKED_AGENTS_DB
// overrides "beside the registry", so an operator can place the deny-list on a
// separate volume without a second mechanism.
func TestP3004_EnvOverrideWins(t *testing.T) {
	dir := t.TempDir()
	alt := filepath.Join(t.TempDir(), "alt-revoked.json")
	t.Setenv("PROBE_REVOKED_AGENTS_DB", alt)

	srv, cleanup := p3004Server(t, dir)
	defer cleanup()

	if got := srv.RevokedAgentsPath(); got != alt {
		t.Fatalf("RevokedAgentsPath() = %q, want the env override %q", got, alt)
	}
	if rec := p3004Revoke(t, srv, "a1"); rec.Code != http.StatusOK {
		t.Fatalf("revoke: status = %d (body %s)", rec.Code, rec.Body.String())
	}
	raw, err := os.ReadFile(alt)
	if err != nil {
		t.Fatalf("read override document: %v", err)
	}
	var doc revokedAgentsDoc
	if err := json.Unmarshal(raw, &doc); err != nil || len(doc.Revoked) != 1 || doc.Revoked[0] != "a1" {
		t.Fatalf("override document = %q (err %v), want one entry a1", raw, err)
	}
	if _, err := os.Stat(filepath.Join(dir, "revoked_agents.json")); !os.IsNotExist(err) {
		t.Fatalf("the default beside-registry path was written despite the override (err %v)", err)
	}
}

// TestRevokedAgents_ConcurrentRevokeAndRead is clause D's concurrency half:
// every new path runs under ra.mu, so a revoke during a live registration read
// is a race the detector would catch. Run under -race.
func TestRevokedAgents_ConcurrentRevokeAndRead(t *testing.T) {
	dir := t.TempDir()
	srv, cleanup := p3004Server(t, dir)
	defer cleanup()

	const writers, readers, iterations = 4, 8, 25
	var wg sync.WaitGroup
	for w := 0; w < writers; w++ {
		wg.Add(1)
		go func(w int) {
			defer wg.Done()
			for i := 0; i < iterations; i++ {
				id := "w" + strings.Repeat("x", w) + "-" + string(rune('a'+i%26))
				if err := srv.revokedAgents.Revoke(id); err != nil {
					t.Errorf("revoke %s: %v", id, err)
					return
				}
			}
		}(w)
	}
	for r := 0; r < readers; r++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for i := 0; i < iterations*4; i++ {
				_ = srv.IsAgentRevoked("w-0-a")
				_ = srv.revokedAgents.List()
			}
		}()
	}
	wg.Wait()

	if len(srv.revokedAgents.List()) == 0 {
		t.Fatal("no revocations survived the concurrent run")
	}
	// Every id the API wrote and reports as accepted is on disk: the set and
	// the document agree after concurrent writers.
	doc, _ := p3004Doc(t, dir)
	if len(doc.Revoked) != len(srv.revokedAgents.List()) {
		t.Fatalf("document holds %d ids, memory holds %d — concurrent revokes left them disagreeing", len(doc.Revoked), len(srv.revokedAgents.List()))
	}
}
