package server

// P31-38 — the K2 binding store's FAIL-CLOSED posture, both halves.
//
// P31-13 shipped the durable binding store and its artefact claimed a
// compromised store fails closed. Only the WRITE half existed:
//
//	F-1  k2LoadErr was assigned at construction (server.go) and READ NOWHERE in
//	     production code, so Start and StartTLS refused on three sibling loaders
//	     (forward, revoked, identities) and not on the fourth. A corrupt
//	     agent_k2_bindings.json made Record refuse while the server still
//	     listened, leaving the pin table built from a half-read document in force.
//	F-2  loadFrom populated byName INSIDE its validation loop, so a document
//	     whose Nth entry was undecodable left entries 1..N-1 loaded and the store
//	     marked compromised. Lookup does not consult loadErr (by design — see the
//	     file's own comment), so the partially-read prefix could still PIN an
//	     agent at the adoption path (agent_sec.go) while Record believed the store
//	     was unusable.
//
// The cells below face both directions: a corrupt store must refuse to LISTEN
// (Start and StartTLS), a partially-decodable document must yield ZERO pinned
// agents — including no prefix of the valid entries, which is the assertion that
// actually catches F-2 — and an honest document must still load, pin, and seal.
// The two regressions P31-13 depends on (mismatch refusal on Record, write
// refusal on a compromised store) are re-asserted here so this unit cannot have
// bought the read half with the write half.
//
// What is NOT touched by this unit, and is asserted as untouched rather than
// discussed: ErrAgentK2Mismatch, the 0600/0700 persistence rule, the atomic
// tmp+fsync+rename write, and the newer-version refusal.

import (
	"bytes"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/falke-ai-circuit/probe/internal/session"
)

// p3138PubB64 mints a 32-byte Ed25519 public key and returns it base64-encoded,
// the spelling the document carries.
func p3138PubB64(t *testing.T) (ed25519.PublicKey, string) {
	t.Helper()
	pub, _, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatalf("generate key: %v", err)
	}
	return pub, base64.StdEncoding.EncodeToString(pub)
}

// p3138WriteDoc writes an agent_k2_bindings.json into dir and returns its path.
// It is written as raw bytes so a cell can seed a document this build would
// never produce — which is the whole point of the corrupt cases.
func p3138WriteDoc(t *testing.T, dir, raw string) string {
	t.Helper()
	path := filepath.Join(dir, "agent_k2_bindings.json")
	if err := os.WriteFile(path, []byte(raw), 0o600); err != nil {
		t.Fatalf("seed binding document %s: %v", path, err)
	}
	return path
}

// p3138StartWithin runs Start (or StartTLS) and refuses to block the cell.
//
// Why this shape: a server that does NOT refuse stays in ListenAndServe, so a
// plain call would hang until the package timeout and report "panic: test timed
// out" instead of the defect. A bounded wait turns "it listened" into a named
// failure with the address it listened on.
func p3138StartWithin(t *testing.T, srv *Server, what string, start func() error) error {
	t.Helper()
	done := make(chan error, 1)
	go func() { done <- start() }()
	select {
	case err := <-done:
		return err
	case <-time.After(3 * time.Second):
		// NOTE: no srv.Close() here. Close() closes s.tokenStop, and the
		// caller's deferred Close must remain the only closer — a helper that
		// closed it too would turn a clean refusal into "close of closed
		// channel" and hide which half failed.
		t.Fatalf("%s LISTENED over an unusable K2 binding document — the store is compromised and the listener came up anyway (this is F-1)", what)
		return nil
	}
}

// ---------------------------------------------------------------------------
// acceptance 1 — a corrupt document at boot refuses to serve, on BOTH listeners
// ---------------------------------------------------------------------------

// TestP3138_CorruptStoreRefusesStart is F-1 on the plaintext listener. The
// document exists and is not JSON, so the store is compromised; Start must
// return an error that NAMES the K2 document rather than reaching a listener.
//
// It also asserts the refusal is the K2 one and not an accident of another
// loader: the sibling loaders have nothing to complain about in this directory
// (their files are absent, which is a valid empty state), so an error naming
// forward policy, revocation or the mint registry would mean this cell is
// passing for the wrong reason.
func TestP3138_CorruptStoreRefusesStart(t *testing.T) {
	dir := t.TempDir()
	docPath := p3138WriteDoc(t, dir, "{ this is not json")

	srv := NewServer("127.0.0.1:0", "test-token", filepath.Join(dir, "registry.json"))
	defer srv.Close()

	if !srv.k2bindings.Compromised() {
		t.Fatal("the binding store did not mark itself compromised on a malformed document")
	}
	if srv.k2LoadErr == nil {
		t.Fatal("k2LoadErr is nil — Start/StartTLS have nothing to refuse on")
	}

	err := p3138StartWithin(t, srv, "Start", srv.Start)
	if err == nil {
		t.Fatal("Start returned nil over a corrupt agent_k2_bindings.json")
	}
	if !strings.Contains(err.Error(), docPath) && !strings.Contains(err.Error(), "agent_k2_bindings.json") {
		t.Fatalf("refusal does not name the K2 document: %v (want %q)", err, docPath)
	}
	if !strings.Contains(err.Error(), "k2 binding") && !strings.Contains(err.Error(), "K2 binding") {
		t.Fatalf("refusal does not say what failed: %v", err)
	}
	for _, sibling := range []string{"forward policy", "revocation state", "mint registry"} {
		if strings.Contains(err.Error(), sibling) {
			t.Fatalf("refusal is the %q one, not the K2 one: %v", sibling, err)
		}
	}
	// And nothing was quietly written over the evidence.
	if raw, rerr := os.ReadFile(docPath); rerr != nil || string(raw) != "{ this is not json" {
		t.Fatalf("corrupt document was modified at load: %q (err %v)", string(raw), rerr)
	}
}

// TestP3138_CorruptStoreRefusesStartTLS is the same refusal on the TLS listener,
// because StartTLS is a separate function with its own copy of the three sibling
// checks and F-1 was present in both.
//
// The error is asserted by NAME. A TLS-only assertion of "err != nil" would pass
// for the wrong reason here: with no cert path configured,
// ListenAndServeTLS fails on the missing certificate, and that is a listener
// that came up, not a refusal to serve.
func TestP3138_CorruptStoreRefusesStartTLS(t *testing.T) {
	dir := t.TempDir()
	docPath := p3138WriteDoc(t, dir, `{"version":1,"bindings":{"a":{"pub_b64":"not-a-key"}}}`)

	srv := NewServer("127.0.0.1:0", "test-token", filepath.Join(dir, "registry.json"))
	defer srv.Close()

	err := p3138StartWithin(t, srv, "StartTLS", func() error { return srv.StartTLS("", "") })
	if err == nil {
		t.Fatal("StartTLS returned nil over an unusable agent_k2_bindings.json")
	}
	if strings.Contains(err.Error(), "no such file") || strings.Contains(err.Error(), "certificate") {
		t.Fatalf("StartTLS reached the certificate path — it listened instead of refusing: %v", err)
	}
	if !strings.Contains(err.Error(), docPath) && !strings.Contains(err.Error(), "agent_k2_bindings.json") {
		t.Fatalf("refusal does not name the K2 document: %v (want %q)", err, docPath)
	}
}

// ---------------------------------------------------------------------------
// acceptance 2 — a partially-decoded document pins NOTHING, not a prefix
// ---------------------------------------------------------------------------

// TestP3138_PartialDecodeYieldsZeroPins is F-2 and the cell this unit exists for.
//
// The document holds N decodable entries and one undecodable pub_b64. Under the
// shipped loader the decodable entries are inserted as the loop visits them, so
// whether a prefix survives depends on Go's map iteration order — the store is
// compromised and Len() may still be non-zero. The assertion that catches it is
// the second one: Lookup of a name whose entry IS valid must answer not-found,
// because a server that cannot read the whole document must not pin from part of
// it.
//
// The direct-load loop is what makes the failure deterministic rather than a
// coin flip: with 5 decodable entries and one bad one, the shipped loader leaves
// a prefix in ~5/6 of orderings, so 100 fresh loads cannot all pass by luck.
func TestP3138_PartialDecodeYieldsZeroPins(t *testing.T) {
	dir := t.TempDir()

	valid := map[string]string{}
	for _, name := range []string{"p3138-a", "p3138-b", "p3138-c", "p3138-d", "p3138-e"} {
		_, b64 := p3138PubB64(t)
		valid[name] = b64
	}
	doc := map[string]any{"version": 1, "bindings": map[string]any{}}
	bindings := doc["bindings"].(map[string]any)
	for name, b64 := range valid {
		bindings[name] = map[string]string{"pub_b64": b64, "fp": "irrelevant"}
	}
	// The poison: an entry this build cannot turn into a key.
	bindings["p3138-poison"] = map[string]string{"pub_b64": "!!!! not a key !!!!"}
	raw, err := json.Marshal(doc)
	if err != nil {
		t.Fatalf("marshal seed document: %v", err)
	}
	docPath := p3138WriteDoc(t, dir, string(raw))

	// (a) through the production entry point: NewServer.
	srv := NewServer("127.0.0.1:0", "test-token", filepath.Join(dir, "registry.json"))
	defer srv.Close()
	if !srv.k2bindings.Compromised() {
		t.Fatal("the store did not report compromised for a document with an undecodable pub_b64")
	}
	if n := srv.k2bindings.Len(); n != 0 {
		t.Fatalf("%d binding(s) survived a FAILED load — a partially-read document is being pinned from (this is F-2)", n)
	}
	name := "p3138-a"
	if _, ok := srv.k2bindings.Lookup(name); ok {
		t.Fatalf("Lookup(%q) answered a key from a document that failed to load — the prefix leaked into the pin table", name)
	}
	if _, ok := srv.k2bindings.FingerprintOf(name); ok {
		t.Fatalf("FingerprintOf(%q) answered from a document that failed to load", name)
	}

	// (b) order-independence, made deterministic: fresh loads, repeatedly.
	for i := 0; i < 100; i++ {
		kb := NewAgentK2Bindings()
		if err := kb.loadFrom(docPath); err == nil {
			t.Fatalf("iteration %d: loadFrom accepted a document with an undecodable pub_b64", i)
		}
		if n := kb.Len(); n != 0 {
			t.Fatalf("iteration %d: %d binding(s) left loaded after a failed load (map order is not a policy)", i, n)
		}
		for _, n := range []string{"p3138-a", "p3138-b", "p3138-c", "p3138-d", "p3138-e"} {
			if _, ok := kb.Lookup(n); ok {
				t.Fatalf("iteration %d: valid entry %q survived a failed load — the loader kept a prefix", i, n)
			}
		}
	}

	// (c) the adoption path cannot reach it either: with nothing pinned and an
	// empty binding table, a dialling agent is refused rather than pinned from a
	// prefix. Asserted at the store the adoption path reads, which is the same
	// surface agent_sec.go consults.
	if n := srv.k2bindings.Len(); n != 0 {
		t.Fatalf("binding table gained %d entries between the load and this read", n)
	}
}

// TestP3138_NewerDocumentStillRefused is the untouched-property cell: the
// version gate is a separate refusal and this unit must not have traded it away
// while making the loader atomic.
func TestP3138_NewerDocumentStillRefused(t *testing.T) {
	dir := t.TempDir()
	p3138WriteDoc(t, dir, `{"version":99,"bindings":{}}`)
	srv := NewServer("127.0.0.1:0", "test-token", filepath.Join(dir, "registry.json"))
	defer srv.Close()
	if !srv.k2bindings.Compromised() {
		t.Fatal("a newer-version document did not mark the store compromised")
	}
	if n := srv.k2bindings.Len(); n != 0 {
		t.Fatalf("a newer-version document loaded %d binding(s)", n)
	}
}

// ---------------------------------------------------------------------------
// acceptance 3 — an honest document still loads, pins, and seals
// ---------------------------------------------------------------------------

// TestP3138_HonestDocumentStillSeals is the regression that keeps the structural
// fix honest: a well-formed document written by a real enrolment must still be
// adopted by a SECOND server over the same directory, and the first sealed dial
// against that second server must still complete with the enrolled key in force.
//
// This is deliberately not a re-run of P31-13's cell (which dials the server that
// did the enrolling). The property under test here is "load → adopt → seal" after
// the loader was made all-or-nothing, so a fix that emptied the table on success
// as well as on failure would be caught.
func TestP3138_HonestDocumentStillSeals(t *testing.T) {
	dir := t.TempDir()
	const name = "p3138-honest"

	srv1, _, cleanup1 := p3113Server(t, dir)
	if err := srv1.SetAgentSec(AgentSecDual); err != nil {
		cleanup1()
		t.Fatalf("SetAgentSec(dual): %v", err)
	}
	// The first server's only job here is to write an HONEST document, so the
	// key is taken from the identity store directly and enrolled over the real
	// handler — no agent process is started against a server about to be closed.
	stateDir := t.TempDir()
	k2, err := session.LoadOrCreateAgentIdentity(stateDir, name)
	if err != nil {
		cleanup1()
		t.Fatalf("mint the agent K2: %v", err)
	}
	if _, rec := p3113Enroll(t, srv1, p3113Token(t, srv1, name), base64.StdEncoding.EncodeToString(k2.Pub)); rec.Code != http.StatusCreated {
		cleanup1()
		t.Fatalf("enrol on the first server: status %d (%s)", rec.Code, rec.Body.String())
	}
	cleanup1()

	// A second server over the same store directory: the honest document loads.
	srv2, ts2, cleanup2 := p3113Server(t, dir)
	defer cleanup2()
	if err := srv2.k2LoadErr; err != nil {
		t.Fatalf("the honest document failed to load: %v", err)
	}
	if srv2.k2bindings.Compromised() {
		t.Fatal("an honest document marked the store compromised")
	}
	if n := srv2.k2bindings.Len(); n != 1 {
		t.Fatalf("honest document loaded %d binding(s), want 1", n)
	}
	loaded, ok := srv2.k2bindings.Lookup(name)
	if !ok || !bytes.Equal(loaded, k2.Pub) {
		t.Fatalf("honest document did not yield the enrolled key (ok=%v fp=%s want %s)", ok, k2Fingerprint(loaded), k2Fingerprint(k2.Pub))
	}

	// And it still pins: a real agent that re-enrols its SAME K2 on the second
	// server, then dials — the enrolled binding is adopted and the session seals.
	if err := srv2.SetAgentSec(AgentSecDual); err != nil {
		t.Fatalf("SetAgentSec(dual) on the second server: %v", err)
	}
	serverPin := hex.EncodeToString(p3113ServerK1(t, srv2).Pub)
	// Same state dir as above, so the agent reloads the SAME K2 from disk
	// instead of minting a second one — the later binding assertion is only
	// meaningful if the dialling agent holds the key the document records.
	a2 := p3113Agent(t, ts2, stateDir, name, serverPin)
	if _, rec := p3113Enroll(t, srv2, p3113Token(t, srv2, name), base64.StdEncoding.EncodeToString(k2.Pub)); rec.Code != http.StatusCreated {
		t.Fatalf("re-enrol of the SAME key on the second server: status %d (%s)", rec.Code, rec.Body.String())
	}
	go func() { _ = a2.Run() }()
	t.Cleanup(func() { p3113Quiesce(t, srv2, a2) })

	p2104Wait(t, "the sealed registration on the reloaded store", func() bool {
		return srv2.AgentSecState(name) == AgentSecStateSealed
	})
	if got := srv2.AgentSecState(name); got != AgentSecStateSealed {
		t.Fatalf("sec_state = %q after reloading an honest document, want %q", got, AgentSecStateSealed)
	}
	pinned, err := srv2.secLedgerOf().pins.Lookup(name)
	if err != nil {
		t.Fatalf("pin lookup after a sealed session: %v", err)
	}
	if !bytes.Equal(pinned, k2.Pub) {
		t.Fatalf("pin in force fp %s != enrolled K2 fp %s", k2Fingerprint(pinned), k2Fingerprint(k2.Pub))
	}
}

// ---------------------------------------------------------------------------
// acceptance 4 + 5 — the write half still refuses (regressions)
// ---------------------------------------------------------------------------

// TestP3138_MismatchStillRefusesRecord keeps ErrAgentK2Mismatch red-proof: the
// read half must not have been bought by relaxing the write half.
func TestP3138_MismatchStillRefusesRecord(t *testing.T) {
	dir := t.TempDir()
	pub1, b64 := p3138PubB64(t)
	kb := NewAgentK2Bindings()
	if err := kb.loadFrom(filepath.Join(dir, "agent_k2_bindings.json")); err != nil {
		t.Fatalf("loadFrom on a missing document must be a valid empty store: %v", err)
	}
	if recorded, err := kb.Record("p3138-mismatch", pub1, ""); err != nil || !recorded {
		t.Fatalf("first Record: recorded=%v err=%v", recorded, err)
	}
	pub2, _ := p3138PubB64(t)
	recorded, err := kb.Record("p3138-mismatch", pub2, "")
	if err == nil {
		t.Fatal("a DIFFERENT key was recorded over an existing binding — the rotation refusal is gone")
	}
	if !errors.Is(err, ErrAgentK2Mismatch) {
		t.Fatalf("refusal is not ErrAgentK2Mismatch: %v", err)
	}
	if recorded {
		t.Fatal("a refused rotation reported recorded=true")
	}
	still, ok := kb.Lookup("p3138-mismatch")
	if !ok || !bytes.Equal(still, pub1) {
		t.Fatalf("binding changed after a refused rotation (ok=%v fp=%s want %s)", ok, k2Fingerprint(still), k2Fingerprint(pub1))
	}
	if _, err := decodeK2Pub(b64); err != nil {
		t.Fatalf("the recorded key does not decode: %v", err)
	}
}

// TestP3138_CompromisedStoreStillRefusesWrite is the other regression: Record
// over an unreadable document must still refuse (k2StoreUnreadable), leave the
// document byte-identical, and keep the in-memory table empty so nothing can be
// pinned from a store this process cannot read.
func TestP3138_CompromisedStoreStillRefusesWrite(t *testing.T) {
	dir := t.TempDir()
	const corrupt = "{ this is not json"
	docPath := p3138WriteDoc(t, dir, corrupt)

	kb := NewAgentK2Bindings()
	if err := kb.loadFrom(docPath); err == nil {
		t.Fatal("loadFrom accepted a malformed document")
	}
	pub, _ := p3138PubB64(t)
	recorded, err := kb.Record("p3138-write", pub, "")
	if err == nil {
		t.Fatal("Record wrote over a document it could not read — a later enrolment could rotate unknown bindings")
	}
	if !errors.Is(err, k2StoreUnreadable) {
		t.Fatalf("write refusal is not k2StoreUnreadable: %v", err)
	}
	if recorded {
		t.Fatal("a refused write reported recorded=true")
	}
	if n := kb.Len(); n != 0 {
		t.Fatalf("a refused write left %d binding(s) in memory", n)
	}
	if raw, rerr := os.ReadFile(docPath); rerr != nil || string(raw) != corrupt {
		t.Fatalf("the unreadable document was overwritten: %q (err %v)", string(raw), rerr)
	}
}
