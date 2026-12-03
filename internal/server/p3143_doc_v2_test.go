package server

// P31-43 — the deny document carries provenance, and a v1 document still loads.
//
// WHAT THIS UNIT CHANGES. `revokedAgentsDoc` was Version/UpdatedAt/Revoked: a
// bare list of ids. It could not say which server DECIDED a revocation, in what
// order, or what asserted it — so a restart erased the only record of a
// decision that had already crossed a link. Version 2 adds a `claims` array;
// each entry carries {agent_id, origin, seq, asserted_by, at}.
//
// THE TWO PROPERTIES THESE CELLS HOLD, and why each needs its own cell:
//
//  1. A v1 DOCUMENT LOADS. Every deployment upgraded to this build has one on
//     disk. Refusing it would be an upgrade that bricks the deny-list, which is
//     not fail-closed, it is broken. The honest reading of a document that never
//     recorded an origin is origin "<unknown>" and seq 0 — asserted here as the
//     loaded STRUCTURE, not as "no error".
//
//  2. A NEWER DOCUMENT STILL REFUSES. The `>` guard is the one-way door that
//     makes writing v2 safe: a build that predates the field must refuse the
//     whole file rather than load the ids and believe the set complete. That
//     branch is unchanged and this file pins it on a version-3 document, with
//     the exact error and the compromiseLocked path (deny everything, refuse to
//     serve) quoted.
//
// The round-trip cell reads the FILE, not the in-memory map: an in-memory map
// that agrees with itself proves nothing about what a restart would find, and
// this unit's whole point is that the restart keeps the provenance.
//
// seq is 0 in every claim this unit writes. P31-46 allocates a monotonic
// per-origin counter; P31-47 builds removal. Neither is exercised here and the
// cells assert 0 explicitly so a later unit's allocation is a visible change
// rather than a silent one.

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// p3143DocPath is the document every cell here reads and writes: beside the
// registry, resolved by the production rule (revokedAgentsPath).
func p3143DocPath(dir string) string { return filepath.Join(dir, "revoked_agents.json") }

// p3143ReadDoc parses the on-disk document. It reads the FILE on purpose — the
// acceptance is about what a restart finds, not about what the running process
// believes.
func p3143ReadDoc(t *testing.T, dir string) revokedAgentsDoc {
	t.Helper()
	raw, err := os.ReadFile(p3143DocPath(dir))
	if err != nil {
		t.Fatalf("read %s: %v", p3143DocPath(dir), err)
	}
	var doc revokedAgentsDoc
	if err := json.Unmarshal(raw, &doc); err != nil {
		t.Fatalf("parse %s %q: %v", p3143DocPath(dir), raw, err)
	}
	return doc
}

// p3143ClaimFor finds the persisted claim for one id, scanning the FILE's
// claims array. Returns the claim and whether it was present.
func p3143ClaimFor(doc revokedAgentsDoc, id string) (revokeClaim, bool) {
	for _, c := range doc.Claims {
		if c.AgentID == id {
			return c, true
		}
	}
	return revokeClaim{}, false
}

// TestP3143_V1DocumentLoadsWithHonestDefaults is acceptance 1: a version-1
// document — the exact shape every upgraded deployment has on disk — loads, and
// every entry reads back with the unknown-origin / seq-0 default.
//
// The fixture is written verbatim as v1: version 1, a bare `revoked` array, no
// `claims` key at all. If the load path ever requires `claims`, or starts
// refusing version 1, this cell fails.
//
// Falsification: raise the version floor to accept only v2 (a `doc.Version !=
// revokedAgentsDocVersion` guard) and this load returns an error instead of the
// two entries below.
func TestP3143_V1DocumentLoadsWithHonestDefaults(t *testing.T) {
	dir := t.TempDir()
	// Byte-for-byte a document the pre-P31-43 build writes.
	const v1 = `{
  "version": 1,
  "updated_at": "2026-12-01T10:00:00Z",
  "revoked": [
    "old-a",
    "old-b"
  ]
}`
	if err := os.WriteFile(p3143DocPath(dir), []byte(v1), 0o600); err != nil {
		t.Fatalf("write v1 fixture: %v", err)
	}

	srv, cleanup := p3004Server(t, dir)
	defer cleanup()

	if err := srv.revokedLoadErr; err != nil {
		t.Fatalf("a v1 document did NOT load: %v — refusing a v1 document breaks every upgraded deployment", err)
	}
	if srv.RevocationCompromised() {
		t.Fatal("a v1 document marked the deny set compromised: migration is not corruption")
	}

	got := srv.revokedAgents
	got.mu.RLock()
	version := got.docVersion
	loaded := make(map[string]bool, len(got.revoked))
	for id := range got.revoked {
		loaded[id] = true
	}
	got.mu.RUnlock()

	if version != 1 {
		t.Errorf("loaded document version = %d, want 1 (the file's own version, not this build's)", version)
	}
	if !loaded["old-a"] || !loaded["old-b"] || len(loaded) != 2 {
		t.Fatalf("v1 document loaded %v, want {old-a, old-b}", loaded)
	}

	for _, id := range []string{"old-a", "old-b"} {
		c, ok := srv.revokedAgents.Provenance(id)
		if !ok {
			t.Fatalf("%s is in the deny set with NO provenance record — the union rule did not give it the migration default", id)
		}
		if c.Origin != revokeOriginUnknown {
			t.Errorf("%s loaded origin = %q, want %q (a file that never recorded an origin cannot be credited with one)",
				id, c.Origin, revokeOriginUnknown)
		}
		if c.Seq != 0 {
			t.Errorf("%s loaded seq = %d, want 0 (no sequence was ever recorded, and P31-46 does not allocate)", id, c.Seq)
		}
		if c.AssertedBy != "" {
			t.Errorf("%s loaded asserted_by = %q, want empty — a v1 document has no asserting principal", id, c.AssertedBy)
		}
		if c.AgentID != id {
			t.Errorf("%s loaded claim names agent_id %q", id, c.AgentID)
		}
		// The deny answer is unchanged by the migration: this is the same
		// question denyDecision asks, through the same set.
		if !srv.IsAgentRevoked(id) {
			t.Errorf("%s is not in force after loading from v1", id)
		}
	}

	// The loaded structure, quoted — the acceptance asks for it rather than for
	// "no error".
	for _, id := range srv.revokedAgents.List() {
		c, _ := srv.revokedAgents.Provenance(id)
		t.Logf("loaded v1 entry: {agent_id:%q origin:%q seq:%d asserted_by:%q at:%q}",
			c.AgentID, c.Origin, c.Seq, c.AssertedBy, c.At)
	}
	t.Logf("document version on disk = %d, this build writes %d", version, revokedAgentsDocVersion)

	// A non-revoked id is still admitted: the migration must not turn the set
	// into a deny-everything state.
	if srv.IsAgentRevoked("never-revoked") {
		t.Error("a v1 load denied an id that is not in the document")
	}
}

// TestP3143_RoundTripPersistsProvenance is acceptance 2: apply an entry with a
// real origin + assertedBy through the PRODUCTION peer apply path, then re-read
// the document FROM DISK and show the provenance survived.
//
// The in-memory map is deliberately not the acceptance surface. What matters is
// that a restart reads the same attribution back, so this cell parses the file
// the process wrote and then boots a SECOND server over the same directory —
// the restart — and checks both.
//
// Falsification: write the claim only into ra.provenance and not into the
// document (the shape before this unit's write path changed) and the file-level
// assertions fail while the in-memory ones still pass.
func TestP3143_RoundTripPersistsProvenance(t *testing.T) {
	dir := t.TempDir()
	srv, cleanup := p3004Server(t, dir)
	defer cleanup()

	const (
		victim     = "p3143-victim"
		origin     = "p3143-deciding-server"
		assertedBy = "4c5dc9b7" // the fleet-credential fingerprint shape P31-42 records
	)

	// The production apply path, not a direct Revoke: this is the call
	// handleRevocationFrame makes after resolving the arrival credential.
	if applied := srv.applyPeerRevocation(victim, origin, assertedBy, 0); !applied {
		t.Fatalf("applyPeerRevocation(%q, %q, %q, 0) = false; the entry did not land", victim, origin, assertedBy)
	}

	doc := p3143ReadDoc(t, dir)
	if doc.Version != revokedAgentsDocVersion {
		t.Fatalf("document version = %d, want %d", doc.Version, revokedAgentsDocVersion)
	}
	// The projection is unchanged from v1's shape, so an existing reader still
	// sees the id.
	if len(doc.Revoked) != 1 || doc.Revoked[0] != victim {
		t.Fatalf("document revoked = %v, want [%s]", doc.Revoked, victim)
	}

	claim, ok := p3143ClaimFor(doc, victim)
	if !ok {
		t.Fatalf("the FILE carries no claim for %s — provenance did not survive the write: %+v", victim, doc)
	}
	if claim.Origin != origin {
		t.Errorf("persisted origin = %q, want %q (the frame's claim is what the deciding peer asserted)", claim.Origin, origin)
	}
	if claim.AssertedBy != assertedBy {
		t.Errorf("persisted asserted_by = %q, want %q (the arrival credential fingerprint)", claim.AssertedBy, assertedBy)
	}
	if claim.Seq != 0 {
		t.Errorf("persisted seq = %d, want 0 — P31-46 allocates the counter and this unit must not invent one", claim.Seq)
	}
	if claim.At == "" {
		t.Error("persisted claim has no `at` stamp — a per-entry time is part of the record this unit adds")
	}
	if _, err := time.Parse(time.RFC3339, claim.At); err != nil {
		t.Errorf("persisted at = %q is not RFC3339: %v", claim.At, err)
	}
	raw, _ := os.ReadFile(p3143DocPath(dir))
	t.Logf("document on disk after apply:\n%s", string(raw))

	// THE RESTART. A second server over the same directory is what a process
	// restart reads; the attribution must come back from the file.
	restarted, cleanup2 := p3004Server(t, dir)
	defer cleanup2()
	if err := restarted.revokedLoadErr; err != nil {
		t.Fatalf("the document this unit wrote did not load: %v", err)
	}
	back, ok := restarted.revokedAgents.Provenance(victim)
	if !ok {
		t.Fatalf("after restart %s has no provenance record", victim)
	}
	if back.Origin != origin || back.AssertedBy != assertedBy {
		t.Fatalf("after restart provenance = {origin:%q asserted_by:%q}, want {%q %q} — it did not survive the file",
			back.Origin, back.AssertedBy, origin, assertedBy)
	}
	if back.Seq != 0 {
		t.Errorf("after restart seq = %d, want 0", back.Seq)
	}
	t.Logf("restart read back: {agent_id:%q origin:%q seq:%d asserted_by:%q}", back.AgentID, back.Origin, back.Seq, back.AssertedBy)
}

// TestP3143_NewerDocumentStillRefuses is acceptance 3: the `>` guard is intact,
// so a document from a NEWER build is refused whole — never partially loaded.
//
// Two cases, and the honest label for each is different:
//
//	version 3  — refused by THIS build. Executed here.
//	version 2  — refused by a version-1 BUILD. NOT executed: a v1 build does not
//	             exist in this tree to run. What is executed is the guard it
//	             takes, which is this same `>` comparison with
//	             revokedAgentsDocVersion = 1 (the v1 constant). The distinction
//	             is asserted rather than claimed: the cell re-runs the comparison
//	             with the v1 constant and shows 2 > 1, i.e. the branch a v1 build
//	             takes on the file this unit now writes.
func TestP3143_NewerDocumentStillRefuses(t *testing.T) {
	dir := t.TempDir()
	// A v3 document: a shape this build cannot read, carrying an id a partial
	// load would have denied — or, worse, dropped and admitted.
	const v3 = `{
  "version": 3,
  "updated_at": "2026-12-03T00:00:00Z",
  "revoked": ["future-a"],
  "claims": [{"agent_id":"future-a","origin":"somewhere","seq":7,"asserted_by":"x"}]
}`
	if err := os.WriteFile(p3143DocPath(dir), []byte(v3), 0o600); err != nil {
		t.Fatalf("write v3 fixture: %v", err)
	}

	srv, cleanup := p3004Server(t, dir)
	defer cleanup()

	err := srv.revokedLoadErr
	if err == nil {
		t.Fatal("a version-3 document loaded on a build that reads version 2 — the newer-version guard is gone")
	}
	if !strings.Contains(err.Error(), "document version 3, this build reads 2") {
		t.Fatalf("load error = %v, want it to name both versions", err)
	}
	t.Logf("version-3 document refused with: %v", err)

	// The compromiseLocked path, both halves.
	if !srv.RevocationCompromised() {
		t.Error("RevocationCompromised() = false after a newer-version refusal — the set is not marked unusable")
	}
	if !srv.IsAgentRevoked("future-a") || !srv.IsAgentRevoked("anything-at-all") {
		t.Error("IsRevoked does not answer true for everything after a newer-version refusal — the fail-closed branch is not in force")
	}
	if err := srv.Start(); err == nil {
		t.Error("Start() served over a newer-version document")
	} else if !strings.Contains(err.Error(), "revocation state load failed") {
		t.Errorf("Start() error = %v, want the revocation refusal", err)
	} else {
		t.Logf("Start() refused with: %v", err)
	}
	// Nothing was partially loaded: the document's ids did not become the set.
	srv.revokedAgents.mu.RLock()
	partial := len(srv.revokedAgents.revoked)
	srv.revokedAgents.mu.RUnlock()
	if partial != 0 {
		t.Errorf("the refused document PARTIALLY loaded %d id(s) — a version refusal must load nothing", partial)
	}

	// The v1-BUILD case, asserted as the guard rather than claimed as a run.
	const v1BuildReads = 1
	if !(revokedAgentsDocVersion > v1BuildReads) {
		t.Fatalf("this build writes version %d; a v1 build would NOT refuse it", revokedAgentsDocVersion)
	}
	t.Logf("a v1 build (reads %d) reading this build's version-%d document takes the same `>` branch: %d > %d",
		v1BuildReads, revokedAgentsDocVersion, revokedAgentsDocVersion, v1BuildReads)
}

// TestP3143_DenyBehaviourUnchanged is acceptance 4: the schema change touches
// what is PERSISTED, not who is denied. A revoked id is refused and a
// non-revoked id is admitted, through denyDecision — the one resolver every
// denial uses (D7).
//
// Both a v1-LOADED entry and a v2-WRITTEN entry are checked, because those are
// the two provenances a set can now hold and a migration bug could plausibly
// affect one and not the other.
func TestP3143_DenyBehaviourUnchanged(t *testing.T) {
	dir := t.TempDir()
	// Start from a v1 document so the migrated entries are in the same set as
	// the newly written one.
	const v1 = `{"version":1,"updated_at":"2026-12-01T10:00:00Z","revoked":["migrated-bad"]}`
	if err := os.WriteFile(p3143DocPath(dir), []byte(v1), 0o600); err != nil {
		t.Fatalf("write v1 fixture: %v", err)
	}

	srv, cleanup := p3004Server(t, dir)
	defer cleanup()

	// v2 write, through the peer path.
	const freshBad = "p3143-fresh-bad"
	if !srv.applyPeerRevocation(freshBad, "p3143-origin", "fp", 0) {
		t.Fatalf("%s did not land", freshBad)
	}

	cases := []struct {
		name     string
		composed string
		bare     string
		want     bool
		why      string
	}{
		{"migrated from v1", "", "migrated-bad", true, "a v1-loaded id must still be refused"},
		{"written as v2", "", freshBad, true, "a v2-written id must still be refused"},
		{"not in either", "", "p3143-innocent", false, "a non-revoked id must still be admitted"},
		{"composed spelling of a denied id", "relay/p3143-link/migrated-bad", "p3143-innocent", false, "one link's composed id does not deny an unrelated bare arrival"},
		{"nameless", "", "", true, "an un-nameable peer is still refused (unchanged fail-closed branch)"},
	}
	for _, c := range cases {
		got := srv.denyDecision(c.composed, c.bare)
		if got != c.want {
			t.Errorf("denyDecision(%q, %q) = %v, want %v — %s", c.composed, c.bare, got, c.want, c.why)
		} else {
			t.Logf("denyDecision(%q, %q) = %v  [%s]", c.composed, c.bare, got, c.why)
		}
	}

	// revocationsInForce is the other D7 surface: it must answer for a set that
	// holds anything, and honestly for an empty one.
	if !srv.revocationsInForce() {
		t.Error("revocationsInForce() = false with a non-empty deny set")
	}
	empty, cleanupEmpty := p3004Server(t, t.TempDir())
	defer cleanupEmpty()
	if empty.revocationsInForce() {
		t.Error("revocationsInForce() = true with an empty deny set")
	}
}

// TestP3143_OperatorPathRecordsOwnOrigin pins the OTHER provenance source: an
// operator revocation has no frame and no arrival credential, so its persisted
// origin is this server's own declared id and its asserted_by is empty.
//
// Without the SetOriginSource wiring this cell fails on origin: a set that
// cannot name its own server records <unknown>, which is honest but useless on
// the one path where the author IS known.
func TestP3143_OperatorPathRecordsOwnOrigin(t *testing.T) {
	dir := t.TempDir()
	srv, cleanup := p3004Server(t, dir)
	defer cleanup()
	srv.SetServerIdentity("p3143-operator-server", "operator server")

	rec := httptest.NewRecorder()
	srv.mux.ServeHTTP(rec, httptest.NewRequest("POST", "/api/v1/agents/p3143-operator-victim/revoke", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("POST revoke: status = %d (body %s)", rec.Code, rec.Body.String())
	}

	doc := p3143ReadDoc(t, dir)
	claim, ok := p3143ClaimFor(doc, "p3143-operator-victim")
	if !ok {
		t.Fatalf("the operator revocation persisted no claim: %+v", doc)
	}
	if claim.Origin != "p3143-operator-server" {
		t.Errorf("operator claim origin = %q, want the server's own declared id %q", claim.Origin, "p3143-operator-server")
	}
	if claim.AssertedBy != "" {
		t.Errorf("operator claim asserted_by = %q, want empty — no peer credential asserted a local decision", claim.AssertedBy)
	}
	// P31-46 has landed, so this fence now reads the other way. The assertion
	// this cell made before ("0 — P31-46 allocates") was written against a
	// counter that did not exist yet; with the allocator in place the OPERATOR
	// path is the deciding path and the first decision on an empty document is
	// seq 1 for this origin. Leaving the 0 here would assert the absence of the
	// unit that was just built. What this cell still proves is unchanged and is
	// what it was for: the operator path records THIS server's origin, and the
	// number it records is allocated for that origin.
	if claim.Seq != 1 {
		t.Errorf("operator claim seq = %d, want 1 — the first decision this origin makes on an empty document (P31-46 allocates here)", claim.Seq)
	}
	t.Logf("operator claim on disk: {agent_id:%q origin:%q seq:%d asserted_by:%q}",
		claim.AgentID, claim.Origin, claim.Seq, claim.AssertedBy)
}

// TestP3143_SequenceIsNotAllocated is the scope fence for P31-46: two revokes by
// the same origin both persist seq 0. If this starts failing with 0 then 1, the
// counter was allocated — which belongs to P31-46 and would mean this unit
// overreached.
func TestP3143_SequenceIsNotAllocated(t *testing.T) {
	dir := t.TempDir()
	srv, cleanup := p3004Server(t, dir)
	defer cleanup()

	if !srv.applyPeerRevocation("p3143-seq-a", "same-origin", "fp", 0) {
		t.Fatal("first apply did not land")
	}
	if !srv.applyPeerRevocation("p3143-seq-b", "same-origin", "fp", 0) {
		t.Fatal("second apply did not land")
	}
	doc := p3143ReadDoc(t, dir)
	if len(doc.Claims) != 2 {
		t.Fatalf("document carries %d claims, want 2 (one per id): %+v", len(doc.Claims), doc.Claims)
	}
	for _, c := range doc.Claims {
		if c.Seq != 0 {
			t.Errorf("%s persisted seq = %d, want 0 — seq allocation is P31-46, not this unit", c.AgentID, c.Seq)
		}
	}
	// And the file's two arrays name the same set.
	if len(doc.Revoked) != len(doc.Claims) {
		t.Errorf("revoked lists %d ids, claims lists %d — the projection and the record disagree", len(doc.Revoked), len(doc.Claims))
	}
}
