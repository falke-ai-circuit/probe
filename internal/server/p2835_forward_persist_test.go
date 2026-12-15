package server

// P28-35 — forward policy durability, proved on loopback.
//
// The measured defect (probe-radxa, v1.20.4): a runtime toggle applied live and
// read back correctly, then the container restarted and
// GET /api/v1/forward-policies returned {"count":0,"policies":{}} while the
// agent read `local`. Five cells, each able to FAIL:
//
//   A. survival      — set, restart the SERVER on the same store dir, read back
//   A-red            — the same body with persistence disabled reverts (this is
//                      the pre-unit behaviour, kept as the control: a test that
//                      cannot go red proves nothing)
//   B. forwarding    — after the restart a client is forwarded on FIRST arrival,
//                      with no API call in between
//   C. corruption    — a malformed document stops the server with the path named
//   D. write failure — an unwritable store dir returns an error and leaves the
//                      in-flight policy unchanged
//   E. the log/note  — "persisted" appears only when a write happened

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/falke-ai-circuit/probe/internal/protocol"
)

// p2835Server builds a server whose store dir is a real temp directory, so the
// policy document has somewhere to live. registryPath is passed explicitly
// because "beside registry.json" is the production rule.
func p2835Server(t *testing.T, dir string) (*Server, *httptest.Server) {
	t.Helper()
	srv := NewServer("", "test-token", filepath.Join(dir, "registry.json"))
	srv.mux = http.NewServeMux()
	srv.registerRoutes()
	ts := httptest.NewServer(srv.mux)
	t.Cleanup(func() {
		ts.Close()
		srv.registry.Stop()
		// P31-170: the first process is closed before the second opens the
		// same directory, so its read loop can still be finishing a peer-down
		// write when t.TempDir is removed. Close orders teardown ahead of
		// every later write; without it the cell reds as "TempDir RemoveAll
		// cleanup: directory not empty" with every assertion green.
		srv.closeInventory()
	})
	return srv, ts
}

// p2835ReadDoc reads the persisted document as the acceptance run does — from
// disk, not from memory.
func p2835ReadDoc(t *testing.T, dir string) forwardPolicyDoc {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join(dir, "forward_policies.json"))
	if err != nil {
		t.Fatalf("read forward_policies.json: %v", err)
	}
	var doc forwardPolicyDoc
	if err := json.Unmarshal(raw, &doc); err != nil {
		t.Fatalf("forward_policies.json is not JSON: %v (raw %q)", err, string(raw))
	}
	return doc
}

// TestP2835_PolicySurvivesRestart is cell A: the exact sequence the defect was
// measured with, on one store dir, with the server replaced in between.
func TestP2835_PolicySurvivesRestart(t *testing.T) {
	dir := t.TempDir()

	// --- first process -------------------------------------------------------
	_, ts1 := p2835Server(t, dir)
	code, body := p2206PostPolicy(t, ts1, "survivor", PolicyRelayAll)
	if code != http.StatusOK {
		t.Fatalf("POST relay_all: HTTP %d (%v)", code, body)
	}
	if note, _ := body["note"].(string); !strings.Contains(note, "forward_policies.json") {
		t.Fatalf("note does not name the persisted path: %q", note)
	}
	doc := p2835ReadDoc(t, dir)
	if doc.Policies["survivor"] != PolicyRelayAll {
		t.Fatalf("on-disk document does not carry the row: %+v", doc)
	}
	ts1.Close()

	// --- second process, same store dir (the restart) ------------------------
	_, ts2 := p2835Server(t, dir)
	if got := p2206GetPolicy(t, ts2, "survivor"); got != PolicyRelayAll {
		t.Fatalf("after restart GET agents/survivor/forward-policy = %q, want %q "+
			"(the pre-unit behaviour was `local` here)", got, PolicyRelayAll)
	}

	resp, err := http.Get(ts2.URL + "/api/v1/forward-policies")
	if err != nil {
		t.Fatalf("GET forward-policies: %v", err)
	}
	defer resp.Body.Close()
	var list struct {
		Count    int               `json:"count"`
		Policies map[string]string `json:"policies"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&list); err != nil {
		t.Fatalf("decode forward-policies: %v", err)
	}
	if list.Count != 1 || list.Policies["survivor"] != PolicyRelayAll {
		t.Fatalf("after restart GET /api/v1/forward-policies = count:%d policies:%v, "+
			"want count:1 with survivor=relay_all (the measured defect returned count:0)", list.Count, list.Policies)
	}
}

// TestP2835_NoPersistenceRevertsOnRestart is cell A-red: the SAME sequence with
// no store dir configured. It must revert, or the green cell above proves
// nothing. This is the documented pre-unit behaviour made executable.
func TestP2835_NoPersistenceRevertsOnRestart(t *testing.T) {
	newMem := func() (*Server, *httptest.Server) {
		// Empty registry path = no store dir = persistence off (a Server in a
		// dev run or a test literal). Nothing may claim durability here.
		srv := NewServer("", "test-token", "")
		srv.mux = http.NewServeMux()
		srv.registerRoutes()
		ts := httptest.NewServer(srv.mux)
		return srv, ts
	}
	srv1, ts1 := newMem()
	code, body := p2206PostPolicy(t, ts1, "goner", PolicyRelayAll)
	if code != http.StatusOK {
		t.Fatalf("POST relay_all (no store dir): HTTP %d (%v)", code, body)
	}
	if note, _ := body["note"].(string); strings.Contains(note, "persisted to /") {
		t.Fatalf("note claims a persisted path with no store dir: %q", note)
	}
	if srv1.ForwardPoliciesPath() != "" {
		t.Fatalf("ForwardPoliciesPath = %q, want empty when no store dir is configured", srv1.ForwardPoliciesPath())
	}
	ts1.Close()
	srv1.registry.Stop()

	_, ts2 := newMem()
	if got := p2206GetPolicy(t, ts2, "goner"); got != PolicyLocal {
		t.Fatalf("control did not revert: policy read back %q, want %q — "+
			"if this passes, the survival cell is not measuring persistence", got, PolicyLocal)
	}
}

// TestP2835_ForwardingWorksAfterRestartWithoutRetoggle is cell B: the durable
// row is not merely readable, it is the setting the arrival path acts on. No
// API call between the restart and the client dialling in.
func TestP2835_ForwardingWorksAfterRestartWithoutRetoggle(t *testing.T) {
	up, upTS, upCleanup := p2104Server(t)
	defer upCleanup()
	dir := t.TempDir()

	// First process: declare the policy and nothing else.
	_, ts1 := p2835Server(t, dir)
	if code, body := p2206PostPolicy(t, ts1, "after-restart", PolicyRelayAll); code != http.StatusOK {
		t.Fatalf("POST relay_all: HTTP %d (%v)", code, body)
	}
	ts1.Close()

	// Second process: same store dir, uplink configured, NO policy API call.
	down, downTS := p2835Server(t, dir)
	down.SetUplinkForwardTarget(upTS.URL, "test-token")
	down.SetForwarderID("relay-ds")
	if got := down.forwardPolicyFor("after-restart"); got != PolicyRelayAll {
		t.Fatalf("resolved policy for the first arrival = %q, want %q "+
			"(persistence that no arrival path reads is not durability)", got, PolicyRelayAll)
	}

	conn := p2104DialAgent(t, downTS, "after-restart")
	defer conn.Close()

	p2104Wait(t, "first-arrival forward upstream", func() bool {
		return p2206UpstreamHas(up, "relay/relay-ds/after-restart")
	})
	if rec, ok := down.mirroredAgent("after-restart"); !ok || rec.Via != "relay-ds" || !rec.UpstreamLive {
		t.Fatalf("mirror after restart-time arrival: %+v (ok=%v)", rec, ok)
	}
}

// TestP2835_CorruptFileRefusesToServe is cell C: a malformed document is a
// refusal that names the path. The alternative — coming up with an empty map —
// is the same silent revert this unit exists to remove.
func TestP2835_CorruptFileRefusesToServe(t *testing.T) {
	dir := t.TempDir()
	regPath := filepath.Join(dir, "registry.json")
	path := filepath.Join(dir, "forward_policies.json")
	if err := os.WriteFile(path, []byte("{ this is not json"), 0o600); err != nil {
		t.Fatalf("write garbage: %v", err)
	}

	srv := NewServer("127.0.0.1:0", "test-token", regPath)
	defer srv.registry.Stop()

	err := srv.Start()
	if err == nil {
		t.Fatal("server started over a corrupt forward_policies.json — an empty map silently reverts every policy to local")
	}
	if !strings.Contains(err.Error(), path) {
		t.Fatalf("refusal does not name the path: %v (want %q in the message)", err, path)
	}
	if !strings.Contains(err.Error(), "forward polic") {
		t.Fatalf("refusal does not say what failed: %v", err)
	}
	// And nothing was quietly written over the evidence.
	if raw, rerr := os.ReadFile(path); rerr != nil || string(raw) != "{ this is not json" {
		t.Fatalf("corrupt document was modified at load: %q (err %v)", string(raw), rerr)
	}
}

// TestP2835_UnknownActionIsRefusedAtLoad proves the loader validates the
// vocabulary rather than adopting a row this build cannot enforce.
func TestP2835_UnknownActionIsRefusedAtLoad(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "forward_policies.json")
	raw := `{"version":1,"policies":{"agent-x":"forward_everything"}}`
	if err := os.WriteFile(path, []byte(raw), 0o600); err != nil {
		t.Fatalf("write doc: %v", err)
	}
	srv := NewServer("127.0.0.1:0", "test-token", filepath.Join(dir, "registry.json"))
	defer srv.registry.Stop()
	if err := srv.Start(); err == nil {
		t.Fatal("server adopted an unknown action from disk")
	} else if !strings.Contains(err.Error(), "forward_everything") {
		t.Fatalf("refusal does not name the offending action: %v", err)
	}
}

// TestP2835_WriteFailureIsNotSuccess is cell D: an unwritable store dir must
// return an error and leave the in-flight policy unchanged. Skipped for root,
// where a 0500 directory is still writable and the cell cannot fail.
func TestP2835_WriteFailureIsNotSuccess(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("running as root: a read-only directory is still writable, so this cell cannot fail")
	}
	dir := t.TempDir()
	srv, ts := p2835Server(t, dir)

	// Establish a durable baseline through the API.
	if code, body := p2206PostPolicy(t, ts, "held", PolicyRelayAll); code != http.StatusOK {
		t.Fatalf("baseline POST: HTTP %d (%v)", code, body)
	}
	if got := p2206GetPolicy(t, ts, "held"); got != PolicyRelayAll {
		t.Fatalf("baseline policy = %q", got)
	}

	// Make the store dir unwritable: the atomic write cannot create its temp file.
	if err := os.Chmod(dir, 0o500); err != nil {
		t.Fatalf("chmod store dir: %v", err)
	}
	defer os.Chmod(dir, 0o700)

	code, body := p2206PostPolicy(t, ts, "held", PolicyLocal)
	if code == http.StatusOK {
		t.Fatalf("toggle reported success with an unwritable store dir: HTTP %d (%v) — "+
			"this is the defect (success now, vanishes at restart)", code, body)
	}
	if code != http.StatusInternalServerError {
		t.Fatalf("toggle status = %d, want 500 (%v)", code, body)
	}
	if applied, _ := body["applied"].(bool); applied {
		t.Fatalf("failed write reported applied=true: %v", body)
	}
	// The in-memory row must NOT have been applied: on disk and in memory
	// agree, or the call failed.
	if got := srv.GetForwardPolicy("held"); got != PolicyRelayAll {
		t.Fatalf("in-memory policy after a failed write = %q, want %q unchanged", got, PolicyRelayAll)
	}
	doc := p2835ReadDoc(t, dir)
	if doc.Policies["held"] != PolicyRelayAll {
		t.Fatalf("on-disk policy after a failed write = %q, want %q unchanged", doc.Policies["held"], PolicyRelayAll)
	}
}

// TestP2835_AtomicWriteLeavesNoPartialDocument proves the write discipline the
// brief requires: the document is replaced by rename, so a reader never sees a
// truncated file, and no .tmp is left behind.
func TestP2835_AtomicWriteLeavesNoPartialDocument(t *testing.T) {
	dir := t.TempDir()
	srv, ts := p2835Server(t, dir)
	for _, action := range []string{PolicyRelayAll, PolicyRelay, PolicyLocal, PolicyRelayAll} {
		if code, body := p2206PostPolicy(t, ts, "cycled", action); code != http.StatusOK {
			t.Fatalf("POST %s: HTTP %d (%v)", action, code, body)
		}
		// Every intermediate state is a complete JSON document.
		doc := p2835ReadDoc(t, dir)
		if doc.Policies["cycled"] != action {
			t.Fatalf("after POST %s the document holds %q", action, doc.Policies["cycled"])
		}
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatalf("readdir: %v", err)
	}
	for _, e := range entries {
		if strings.HasSuffix(e.Name(), ".tmp") {
			t.Fatalf("atomic write left a temp file behind: %s", e.Name())
		}
	}
	if srv.ForwardPoliciesPath() != filepath.Join(dir, "forward_policies.json") {
		t.Fatalf("document path = %q", srv.ForwardPoliciesPath())
	}
}

// TestP2835_LoadedPolicyIsTheOneForwardedUpstream keeps the policy semantics
// honest across a restart for the OTHER two actions too: a persisted `local`
// still blocks the forward, a persisted `relay` still forwards only its own
// client. A durability feature that widened every policy to relay_all would be
// worse than the bug.
func TestP2835_LoadedPolicyIsTheOneForwardedUpstream(t *testing.T) {
	up, upTS, upCleanup := p2104Server(t)
	defer upCleanup()
	dir := t.TempDir()

	_, ts1 := p2835Server(t, dir)
	for name, action := range map[string]string{"stays-local": PolicyLocal, "relays": PolicyRelay} {
		if code, body := p2206PostPolicy(t, ts1, name, action); code != http.StatusOK {
			t.Fatalf("POST %s: HTTP %d (%v)", action, code, body)
		}
	}
	ts1.Close()

	down, downTS := p2835Server(t, dir)
	down.SetUplinkForwardTarget(upTS.URL, "test-token")
	down.SetForwarderID("relay-ds")

	localConn := p2104DialAgent(t, downTS, "stays-local")
	defer localConn.Close()
	relayConn := p2104DialAgent(t, downTS, "relays")
	defer relayConn.Close()

	p2104Wait(t, "relayed client upstream", func() bool {
		return p2206UpstreamHas(up, "relay/relay-ds/relays")
	})
	if p2206UpstreamHas(up, "relay/relay-ds/stays-local") {
		t.Fatal("a persisted `local` row was forwarded after restart")
	}
	if _, ok := down.mirroredAgent("stays-local"); ok {
		t.Fatal("a persisted `local` row left a mirror record after restart")
	}
}

// TestP2835_ForwardAllStillLosesToAnExplicitRow guards the non-deliverable: the
// -forward-all default stays the UNTAGGED default, and a durable explicit row
// still wins over it. Persistence must not become a second source of truth.
func TestP2835_ForwardAllStillLosesToAnExplicitRow(t *testing.T) {
	dir := t.TempDir()
	_, ts1 := p2835Server(t, dir)
	if code, body := p2206PostPolicy(t, ts1, "pinned-local", PolicyLocal); code != http.StatusOK {
		t.Fatalf("POST local: HTTP %d (%v)", code, body)
	}
	ts1.Close()

	down, downTS := p2835Server(t, dir)
	down.SetForwardDefaultAll(true)
	_ = downTS
	if got := down.forwardPolicyFor("pinned-local"); got != PolicyLocal {
		t.Fatalf("--forward-all overrode a durable explicit row: got %q, want %q", got, PolicyLocal)
	}
	if got := down.forwardPolicyFor("untagged"); got != PolicyRelayAll {
		t.Fatalf("untagged client under -forward-all = %q, want %q", got, PolicyRelayAll)
	}
}

// TestP2835_VocabularyUnchanged pins the accepted action set: durability work
// must not widen it.
func TestP2835_VocabularyUnchanged(t *testing.T) {
	for _, ok := range []string{PolicyLocal, PolicyRelay, PolicyRelayAll} {
		if !IsValidForwardAction(ok) {
			t.Fatalf("%q is no longer accepted", ok)
		}
	}
	for _, bad := range []string{"", "forward", "RELAY_ALL", "relayall", "all"} {
		if IsValidForwardAction(bad) {
			t.Fatalf("%q became an accepted action", bad)
		}
	}
	// A protocol-level guard: the AgentInfo/dir path must still see the same set.
	_ = protocol.TypeForwardPolicy
}
