package server

// P31-39 — the operator diagnosis of agent_k2_bindings.json, and the proof that
// adding it relaxed nothing.
//
// The property this file exists to hold down is AGREEMENT: the tool an operator
// runs before touching the file must reach the same verdict the boot path
// reaches after. Two readers of one document that disagree is the failure mode
// this unit could most easily introduce (a "verify" that says OK over a document
// that stops the server), and TestP3139_VerifyAgreesWithLoader is the cell that
// catches it — for every document shape, not just the happy one.
//
// The boot refusal itself (server.go Start/StartTLS on k2LoadErr) is NOT edited
// by this unit and is re-asserted here so the new surface cannot have been
// bought by loosening it.

import (
	"bytes"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"
)

// p3139PubB64 mints an Ed25519 public key and its base64 spelling.
func p3139PubB64(t *testing.T) (ed25519.PublicKey, string) {
	t.Helper()
	pub, _, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatalf("generate key: %v", err)
	}
	return pub, base64.StdEncoding.EncodeToString(pub)
}

// p3139Write writes raw bytes as the binding document in dir.
func p3139Write(t *testing.T, dir, raw string) string {
	t.Helper()
	path := filepath.Join(dir, "agent_k2_bindings.json")
	if err := os.WriteFile(path, []byte(raw), 0o600); err != nil {
		t.Fatalf("seed %s: %v", path, err)
	}
	return path
}

// p3139HealthyDoc builds a two-entry document and returns it with the map name ->
// full fingerprint, so a cell can assert the SHORT form the report prints.
func p3139HealthyDoc(t *testing.T) (string, map[string]string) {
	t.Helper()
	fps := map[string]string{}
	bindings := map[string]any{}
	for _, name := range []string{"p3139-alpha", "p3139-beta"} {
		pub, b64 := p3139PubB64(t)
		fps[name] = k2Fingerprint(pub)
		bindings[name] = map[string]string{"pub_b64": b64, "fp": fps[name]}
	}
	raw, err := json.Marshal(map[string]any{"version": 1, "bindings": bindings})
	if err != nil {
		t.Fatalf("marshal healthy document: %v", err)
	}
	return string(raw), fps
}

// ---------------------------------------------------------------------------
// acceptance 1 — a corrupt document names the offending entry and the reason
// ---------------------------------------------------------------------------

// TestP3139_VerifyNamesOffendingEntryAndReason is the core diagnostic: an
// undecodable pub_b64 in the middle of a valid document must come back as THAT
// agent, with a reason class — not as "compromised".
//
// The document deliberately holds two valid entries and the bad one is not
// first alphabetically, because the boot log's old failure mode was naming
// whichever entry map iteration reached first. The report's order is the
// document's sorted order, so the assertion on the printed line is stable.
func TestP3139_VerifyNamesOffendingEntryAndReason(t *testing.T) {
	dir := t.TempDir()
	raw, fps := p3139HealthyDoc(t)

	var doc map[string]any
	if err := json.Unmarshal([]byte(raw), &doc); err != nil {
		t.Fatalf("decode healthy document: %v", err)
	}
	// "p3139-zed-poison" sorts AFTER both valid entries: a first-entry-wins
	// diagnosis would name the wrong one or none.
	doc["bindings"].(map[string]any)["p3139-zed-poison"] = map[string]string{"pub_b64": "!!!! not a key !!!!"}
	poisoned, err := json.Marshal(doc)
	if err != nil {
		t.Fatalf("marshal poisoned document: %v", err)
	}
	path := p3139Write(t, dir, string(poisoned))

	rep, verr := VerifyAgentK2BindingsFile(path)
	if verr == nil {
		t.Fatal("VerifyAgentK2BindingsFile returned nil over an undecodable pub_b64 — the server refuses to serve this document")
	}
	if !errors.Is(verr, verr) || verr.Error() == "" {
		t.Fatalf("diagnosis error carries no text: %v", verr)
	}
	if !strings.Contains(verr.Error(), "p3139-zed-poison") {
		t.Fatalf("diagnosis error does not name the offending agent: %v", verr)
	}
	if !strings.Contains(verr.Error(), "unusable pub_b64") {
		t.Fatalf("diagnosis error does not name the reason class: %v", verr)
	}

	if !rep.Compromised() {
		t.Fatal("report says a document with an undecodable pub_b64 is not compromised")
	}
	if rep.Fault != nil {
		t.Fatalf("a per-entry error was reported as a document-level fault: %v", rep.Fault)
	}
	if got, want := rep.BadCount(), 1; got != want {
		t.Fatalf("BadCount = %d, want %d", got, want)
	}
	// The two valid entries are still REPORTED (an operator needs to see the
	// whole document), and carrying a fingerprint — they simply are not pinned.
	if got, want := rep.ValidCount(), 2; got != want {
		t.Fatalf("ValidCount = %d, want %d (the report must still list what is intact)", got, want)
	}
	for name, fp := range fps {
		var found *K2BindingEntryReport
		for i := range rep.Entries {
			if rep.Entries[i].Name == name {
				found = &rep.Entries[i]
			}
		}
		if found == nil {
			t.Fatalf("valid entry %q is missing from the report", name)
		}
		if found.FP != fp {
			t.Fatalf("entry %q fp = %q, want %q", name, found.FP, fp)
		}
	}

	var out bytes.Buffer
	RenderK2BindingReport(&out, rep)
	text := out.String()
	if !strings.Contains(text, "p3139-zed-poison") {
		t.Fatalf("report does not name the offending entry:\n%s", text)
	}
	if !strings.Contains(text, "UNUSABLE") {
		t.Fatalf("report does not mark the entry unusable:\n%s", text)
	}
	if !strings.Contains(text, "COMPROMISED") {
		t.Fatalf("report does not carry a compromised verdict:\n%s", text)
	}
	// The short fingerprint form (same 16 chars the enrolment log prints) must
	// appear for the valid entries, or an operator comparing the two surfaces is
	// comparing different strings.
	for name, fp := range fps {
		if !strings.Contains(text, K2FingerprintShort(fp)) {
			t.Fatalf("report does not print the short fp of %q (%s):\n%s", name, K2FingerprintShort(fp), text)
		}
	}
}

// TestP3139_VerifyNamesDocumentFaults covers the three DOCUMENT-level refusals,
// each named separately because the operator's next action differs per class.
func TestP3139_VerifyNamesDocumentFaults(t *testing.T) {
	cases := []struct {
		name string
		raw  string
		want []string
	}{
		{
			name: "malformed json",
			raw:  "{ this is not json",
			want: []string{"malformed document", "at line 1 col"},
		},
		{
			name: "newer document version",
			raw:  `{"version":99,"bindings":{}}`,
			want: []string{"document version 99", "this build reads 1"},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			path := p3139Write(t, dir, tc.raw)

			rep, err := VerifyAgentK2BindingsFile(path)
			if err == nil {
				t.Fatalf("%s: verify accepted a document the loader refuses", tc.name)
			}
			if rep.Fault == nil {
				t.Fatalf("%s: reported as a per-entry problem, not a document fault", tc.name)
			}
			if !rep.Compromised() {
				t.Fatalf("%s: report does not say compromised", tc.name)
			}
			for _, want := range tc.want {
				if !strings.Contains(err.Error(), want) {
					t.Fatalf("%s: error %q does not contain %q", tc.name, err.Error(), want)
				}
			}
			var out bytes.Buffer
			RenderK2BindingReport(&out, rep)
			if !strings.Contains(out.String(), "fault") {
				t.Fatalf("%s: report does not print the fault line:\n%s", tc.name, out.String())
			}
		})
	}

	// Unreadable is a different syscall failure than "absent": a document that
	// exists and cannot be read is a refusal (the loader's rule), while absent
	// is the empty first-boot state. Exercised by handing verify a directory.
	t.Run("unreadable file", func(t *testing.T) {
		dir := t.TempDir()
		path := filepath.Join(dir, "agent_k2_bindings.json")
		if err := os.Mkdir(path, 0o700); err != nil {
			t.Fatalf("create directory at the document path: %v", err)
		}
		rep, err := VerifyAgentK2BindingsFile(path)
		if err == nil {
			t.Fatal("verify accepted a document path it cannot read as a file")
		}
		if !strings.Contains(err.Error(), "unreadable") {
			t.Fatalf("unreadable is not named as its own reason class: %v", err)
		}
		if !rep.Compromised() {
			t.Fatal("report does not say compromised for an unreadable document")
		}
	})
}

// ---------------------------------------------------------------------------
// acceptance 2 — a healthy document: exit 0 equivalent, every fp, entry count
// ---------------------------------------------------------------------------

// TestP3139_VerifyHealthyReportsEveryFingerprintAndCount is acceptance 2 at the
// report level (the CLI exit code is asserted in cmd/probe's cell).
func TestP3139_VerifyHealthyReportsEveryFingerprintAndCount(t *testing.T) {
	dir := t.TempDir()
	raw, fps := p3139HealthyDoc(t)
	path := p3139Write(t, dir, raw)

	rep, err := VerifyAgentK2BindingsFile(path)
	if err != nil {
		t.Fatalf("verify refused a healthy document: %v", err)
	}
	if rep.Compromised() {
		t.Fatalf("healthy document reported compromised: fault=%v bad=%d", rep.Fault, rep.BadCount())
	}
	if got, want := len(rep.Entries), len(fps); got != want {
		t.Fatalf("entry count = %d, want %d", got, want)
	}
	if got, want := rep.ValidCount(), len(fps); got != want {
		t.Fatalf("ValidCount = %d, want %d", got, want)
	}

	var out bytes.Buffer
	RenderK2BindingReport(&out, rep)
	text := out.String()
	for name, fp := range fps {
		if !strings.Contains(text, name) {
			t.Fatalf("report omits agent %q:\n%s", name, text)
		}
		if !strings.Contains(text, K2FingerprintShort(fp)) {
			t.Fatalf("report omits the short fp of %q:\n%s", name, text)
		}
	}
	if !strings.Contains(text, fmt.Sprintf("entries  : %d", len(fps))) {
		t.Fatalf("report does not print the entry count:\n%s", text)
	}
	if !strings.Contains(text, "verdict  : OK") {
		t.Fatalf("report does not carry an OK verdict:\n%s", text)
	}
}

// TestP3139_VerifyAbsentDocumentIsNotCompromised pins the one case where "no
// document" must not read as a fault: the loader treats a missing file as the
// empty first-boot state, and a diagnosis that cried compromised there would
// send every operator on a fresh install chasing a file that is meant to be
// absent.
func TestP3139_VerifyAbsentDocumentIsNotCompromised(t *testing.T) {
	path := filepath.Join(t.TempDir(), "agent_k2_bindings.json")
	rep, err := VerifyAgentK2BindingsFile(path)
	if err != nil {
		t.Fatalf("verify refused an absent document: %v", err)
	}
	if rep.Exists {
		t.Fatal("report claims a document exists when it does not")
	}
	if rep.Compromised() {
		t.Fatal("an absent document was reported compromised — the loader calls that the empty state")
	}
	var out bytes.Buffer
	RenderK2BindingReport(&out, rep)
	if !strings.Contains(out.String(), "absent") {
		t.Fatalf("report does not say the document is absent:\n%s", out.String())
	}
}

// ---------------------------------------------------------------------------
// acceptance 3 — verify NEVER listens
// ---------------------------------------------------------------------------

// p3139Listeners returns the LISTEN sockets held as FILE DESCRIPTORS by pid, as
// inode -> "proto addr". pid 0 means this process.
//
// Why the fd join instead of just reading /proc/<pid>/net/tcp: that file is the
// NETWORK NAMESPACE view, shared by every process on the host, so a stray
// listener owned by something else shows up as ours. A LISTEN socket counts only
// when the process also holds its inode as a descriptor — that is attribution,
// not coincidence. (Measured: the naive version failed on a foreign
// 127.0.0.1:18081, which is exactly the false positive this join removes.)
//
// Returns nil when /proc is unavailable so the caller can skip rather than
// pretend.
func p3139Listeners(t *testing.T, pid int) map[string]bool {
	t.Helper()
	base := "/proc/self"
	if pid > 0 {
		base = "/proc/" + strconv.Itoa(pid)
	}
	listenInodes := map[string]string{}
	anyTable := false
	for _, proto := range []string{"tcp", "tcp6"} {
		raw, err := os.ReadFile(base + "/net/" + proto)
		if err != nil {
			continue
		}
		anyTable = true
		for _, line := range strings.Split(string(raw), "\n")[1:] {
			fields := strings.Fields(line)
			// sl local_address rem_address st ... inode is the 10th field.
			if len(fields) < 10 || fields[3] != "0A" {
				continue
			}
			listenInodes[fields[9]] = proto + " " + fields[1]
		}
	}
	if !anyTable {
		return nil
	}
	held := map[string]bool{}
	entries, err := os.ReadDir(base + "/fd")
	if err != nil {
		return nil
	}
	for _, e := range entries {
		target, err := os.Readlink(base + "/fd/" + e.Name())
		if err != nil {
			continue
		}
		inode, ok := strings.CutPrefix(target, "socket:[")
		if !ok {
			continue
		}
		inode = strings.TrimSuffix(inode, "]")
		if addr, isListen := listenInodes[inode]; isListen {
			held[addr] = true
		}
	}
	return held
}

// TestP3139_VerifyNeverListens is the cell that stops a "verify" which boots a
// server from passing an exit-code-only suite.
//
// Three independent assertions, because each alone is weak:
//  1. the call RETURNS quickly (a listener that came up would block the caller in
//     ListenAndServe — the shape P31-38's cells use for the same reason);
//  2. the process holds NO NEW listening socket afterwards (/proc diff — a
//     goroutine that bound and then errored would still be caught here);
//  3. the rendered output carries no server banner: the diagnosis is the only
//     thing an operator may see from this command.
func TestP3139_VerifyNeverListens(t *testing.T) {
	before := p3139Listeners(t, 0)
	if before == nil {
		t.Skip("/proc/self/net/tcp unavailable — cannot observe listeners on this host")
	}

	dir := t.TempDir()
	raw, _ := p3139HealthyDoc(t)
	var doc map[string]any
	if err := json.Unmarshal([]byte(raw), &doc); err != nil {
		t.Fatalf("decode healthy document: %v", err)
	}
	doc["bindings"].(map[string]any)["p3139-listener"] = map[string]string{"pub_b64": "not-a-key"}
	poisoned, _ := json.Marshal(doc)
	path := p3139Write(t, dir, string(poisoned))

	type result struct {
		rep K2BindingFileReport
		err error
		out string
	}
	done := make(chan result, 1)
	go func() {
		var buf bytes.Buffer
		rep, err := VerifyAgentK2BindingsFile(path)
		RenderK2BindingReport(&buf, rep)
		done <- result{rep: rep, err: err, out: buf.String()}
	}()

	var got result
	select {
	case got = <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("verify did not return — a diagnosis that blocks is a listener (nothing in this command may serve)")
	}

	after := p3139Listeners(t, 0)
	for sock := range after {
		if !before[sock] {
			t.Fatalf("verify opened a listening socket %s — the command must diagnose without serving", sock)
		}
	}

	if got.err == nil {
		t.Fatal("verify returned nil over an undecodable document")
	}
	for _, banner := range []string{"Management API", "serve mode", "Listening on", "Supervisor"} {
		if strings.Contains(got.out, banner) {
			t.Fatalf("verify printed a server banner %q:\n%s", banner, got.out)
		}
	}
	if !strings.Contains(got.out, "COMPROMISED") {
		t.Fatalf("verify printed no diagnosis:\n%s", got.out)
	}
}

// TestP3139_VerifyDoesNotTouchTheDocument proves the diagnosis is read-only:
// same bytes, same mode, same mtime. A verify that rewrote or "tidied" the file
// could not be trusted in front of a repair decision, and P31-38's cells assert
// the boot path leaves the evidence intact — this is the same property for the
// operator path.
func TestP3139_VerifyDoesNotTouchTheDocument(t *testing.T) {
	dir := t.TempDir()
	const corrupt = `{"version":1,"bindings":{"p3139-ro":{"pub_b64":"bad"}}}`
	path := p3139Write(t, dir, corrupt)
	before, err := os.Stat(path)
	if err != nil {
		t.Fatalf("stat before: %v", err)
	}
	// Push mtime into the past so a rewrite cannot hide behind coarse clock
	// granularity.
	old := time.Now().Add(-90 * time.Minute)
	if err := os.Chtimes(path, old, old); err != nil {
		t.Fatalf("set mtime: %v", err)
	}
	before, err = os.Stat(path)
	if err != nil {
		t.Fatalf("stat before (after chtimes): %v", err)
	}

	if _, verr := VerifyAgentK2BindingsFile(path); verr == nil {
		t.Fatal("verify accepted an undecodable document")
	}

	after, err := os.Stat(path)
	if err != nil {
		t.Fatalf("stat after: %v", err)
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read after: %v", err)
	}
	if string(raw) != corrupt {
		t.Fatalf("verify rewrote the document: %q", string(raw))
	}
	if after.Mode() != before.Mode() {
		t.Fatalf("verify changed the document mode: %v -> %v", before.Mode(), after.Mode())
	}
	if !after.ModTime().Equal(before.ModTime()) {
		t.Fatalf("verify changed the document mtime: %v -> %v", before.ModTime(), after.ModTime())
	}
}

// ---------------------------------------------------------------------------
// the drift guard — verify and the loader must never disagree
// ---------------------------------------------------------------------------

// TestP3139_VerifyAgreesWithLoader is the cell this unit most needs: the report
// and the boot loader share ONE read path (auditAgentK2Bindings), and this
// asserts it behaviourally across every document shape rather than by
// inspection. A second parser that drifted would fail here on its first
// disagreement — that is exactly the outage this unit would otherwise create.
func TestP3139_VerifyAgreesWithLoader(t *testing.T) {
	healthyRaw, _ := p3139HealthyDoc(t)

	var healthy map[string]any
	if err := json.Unmarshal([]byte(healthyRaw), &healthy); err != nil {
		t.Fatalf("decode healthy document: %v", err)
	}
	badEntryDoc := map[string]any{}
	if err := json.Unmarshal([]byte(healthyRaw), &badEntryDoc); err != nil {
		t.Fatalf("decode healthy document: %v", err)
	}

	shapes := []struct {
		name string
		raw  string
		// wantCompromised is this file's expectation; the loader must match it.
		wantCompromised bool
	}{
		{"healthy", healthyRaw, false},
		{"empty bindings", `{"version":1,"bindings":{}}`, false},
		{"malformed json", `{ this is not json`, true},
		{"newer version", `{"version":99,"bindings":{}}`, true},
		{"undecodable entry", func() string {
			healthy["bindings"].(map[string]any)["p3139-bad"] = map[string]string{"pub_b64": "AAAA"}
			b, _ := json.Marshal(healthy)
			return string(b)
		}(), true},
		{"empty pub_b64", func() string {
			badEntryDoc["bindings"].(map[string]any)["p3139-empty"] = map[string]string{"pub_b64": ""}
			b, _ := json.Marshal(badEntryDoc)
			return string(b)
		}(), true},
		// The loader IGNORES an empty-name entry; verify must report it as
		// skipped, not as a fault, or a valid document would be called broken.
		{"empty agent name only", func() string {
			doc := map[string]any{"version": 1, "bindings": map[string]any{
				"   ": map[string]string{"pub_b64": "AAAA"},
			}}
			b, _ := json.Marshal(doc)
			return string(b)
		}(), false},
	}

	for _, tc := range shapes {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			path := p3139Write(t, dir, tc.raw)

			rep, verr := VerifyAgentK2BindingsFile(path)

			kb := NewAgentK2Bindings()
			loadErr := kb.loadFrom(path)

			if got := verr != nil; got != tc.wantCompromised {
				t.Fatalf("verify says compromised=%v, want %v (err=%v)", got, tc.wantCompromised, verr)
			}
			if got := rep.Compromised(); got != tc.wantCompromised {
				t.Fatalf("report says compromised=%v, want %v", got, tc.wantCompromised)
			}
			if got := loadErr != nil; got != tc.wantCompromised {
				t.Fatalf("LOADER says compromised=%v, want %v (err=%v) — verify and boot disagree", got, tc.wantCompromised, loadErr)
			}
			if got := kb.Compromised(); got != tc.wantCompromised {
				t.Fatalf("loader store says compromised=%v, want %v", got, tc.wantCompromised)
			}
			// Pin counts must agree: when the document is compromised the loader
			// deliberately pins NOTHING (P31-38 all-or-nothing) while the report
			// still LISTS the intact entries — an operator needs to see what is
			// recoverable, and that is a reporting difference, not a verdict
			// difference. When the document is healthy the two must be equal.
			if tc.wantCompromised {
				if n := kb.Len(); n != 0 {
					t.Fatalf("loader pinned %d binding(s) from a document it called compromised", n)
				}
			} else if got, want := kb.Len(), rep.ValidCount(); got != want {
				t.Fatalf("loader holds %d pin(s), report counts %d valid — the two readers disagree", got, want)
			}
			if verr != nil && loadErr != nil {
				// Same words, so an operator reading the CLI and the boot log is
				// reading one vocabulary rather than two.
				if verr.Error() != loadErr.Error() {
					t.Fatalf("verify error and boot error differ:\n  verify: %v\n  loader: %v", verr, loadErr)
				}
			}
		})
	}
}

// ---------------------------------------------------------------------------
// acceptance 4 + 5 — the boot refusal and the write half still stand
// ---------------------------------------------------------------------------

// TestP3139_BootRefusalStillStands re-asserts P31-38's two listener checks over
// a document this unit's own diagnosis calls compromised. server.go's :762 and
// :844 checks are NOT edited here; the cell proves they still fire while the new
// surface exists.
func TestP3139_BootRefusalStillStands(t *testing.T) {
	dir := t.TempDir()
	docPath := p3139Write(t, dir, `{"version":1,"bindings":{"p3139-boot":{"pub_b64":"bad"}}}`)

	// The diagnosis and the boot must agree this document is compromised...
	rep, verr := VerifyAgentK2BindingsFile(docPath)
	if verr == nil || !rep.Compromised() {
		t.Fatalf("verify did not call the document compromised: %v", verr)
	}

	// ...and the listeners must still refuse over it.
	srv := NewServer("127.0.0.1:0", "test-token", filepath.Join(dir, "registry.json"))
	defer srv.Close()
	if srv.k2LoadErr == nil {
		t.Fatal("k2LoadErr is nil — Start/StartTLS have nothing to refuse on")
	}
	if err := p3138StartWithin(t, srv, "Start", srv.Start); err == nil {
		t.Fatal("Start returned nil over a compromised K2 binding document")
	} else if !strings.Contains(err.Error(), "k2 binding load failed") {
		t.Fatalf("Start refusal is not the K2 one: %v", err)
	}

	srv2 := NewServer("127.0.0.1:0", "test-token", filepath.Join(dir, "registry.json"))
	defer srv2.Close()
	if err := p3138StartWithin(t, srv2, "StartTLS", func() error { return srv2.StartTLS("", "") }); err == nil {
		t.Fatal("StartTLS returned nil over a compromised K2 binding document")
	} else if !strings.Contains(err.Error(), "k2 binding load failed") {
		t.Fatalf("StartTLS refusal is not the K2 one: %v", err)
	}
}

// TestP3139_MismatchAndWriteRefusalStillStand re-asserts the two write-side
// refusals this unit must not have traded for a diagnostic: ErrAgentK2Mismatch
// on a rotated key, and k2StoreUnreadable on a compromised document.
func TestP3139_MismatchAndWriteRefusalStillStand(t *testing.T) {
	dir := t.TempDir()
	pub1, _ := p3139PubB64(t)
	kb := NewAgentK2Bindings()
	if err := kb.loadFrom(filepath.Join(dir, "agent_k2_bindings.json")); err != nil {
		t.Fatalf("loadFrom on a missing document: %v", err)
	}
	if recorded, err := kb.Record("p3139-mismatch", pub1, ""); err != nil || !recorded {
		t.Fatalf("first Record: recorded=%v err=%v", recorded, err)
	}
	pub2, _ := p3139PubB64(t)
	if _, err := kb.Record("p3139-mismatch", pub2, ""); !errors.Is(err, ErrAgentK2Mismatch) {
		t.Fatalf("a rotated key no longer answers ErrAgentK2Mismatch: %v", err)
	}
	// The stored key is untouched, and the document still holds it.
	still, ok := kb.Lookup("p3139-mismatch")
	if !ok || !bytes.Equal(still, pub1) {
		t.Fatal("a refused rotation changed the recorded binding")
	}
	if rep, err := VerifyAgentK2BindingsFile(filepath.Join(dir, "agent_k2_bindings.json")); err != nil || rep.Compromised() {
		t.Fatalf("the document written by a real Record is not healthy: err=%v compromised=%v", err, rep.Compromised())
	}

	// And a compromised document still refuses to be written over.
	const corrupt = "{ not json at all"
	badPath := p3139Write(t, t.TempDir(), corrupt)
	kb2 := NewAgentK2Bindings()
	if err := kb2.loadFrom(badPath); err == nil {
		t.Fatal("loadFrom accepted a malformed document")
	}
	pub3, _ := p3139PubB64(t)
	if _, err := kb2.Record("p3139-write", pub3, ""); !errors.Is(err, k2StoreUnreadable) {
		t.Fatalf("write over a compromised document no longer answers k2StoreUnreadable: %v", err)
	}
	if raw, rerr := os.ReadFile(badPath); rerr != nil || string(raw) != corrupt {
		t.Fatalf("the unreadable document was overwritten: %q (err %v)", string(raw), rerr)
	}
}

// ---------------------------------------------------------------------------
// the shape decision, asserted rather than asserted-in-prose
// ---------------------------------------------------------------------------

// TestP3139_PathRuleIsShared proves the CLI resolves the same document the
// server does. It calls the exported resolver the CLI uses and the Server method
// the boot path uses, over the same registry path, and requires them equal —
// including the PROBE_AGENT_K2_DB override.
func TestP3139_PathRuleIsShared(t *testing.T) {
	dir := t.TempDir()
	reg := filepath.Join(dir, "registry.json")

	srv := NewServer("", "test-token", reg)
	defer srv.Close()
	want := filepath.Join(dir, "agent_k2_bindings.json")
	if got := srv.AgentK2BindingsPath(); got != want {
		t.Fatalf("server resolves %q, want %q", got, want)
	}
	if got := ResolveAgentK2BindingsPath(reg); got != want {
		t.Fatalf("CLI resolver resolves %q, want %q — the operator would diagnose a different file", got, want)
	}

	if got := ResolveAgentK2BindingsPath(""); got != "" {
		t.Fatalf("an empty registry must resolve to no path (persistence disabled), got %q", got)
	}

	t.Setenv("PROBE_AGENT_K2_DB", filepath.Join(dir, "override.json"))
	if got := ResolveAgentK2BindingsPath(reg); got != filepath.Join(dir, "override.json") {
		t.Fatalf("PROBE_AGENT_K2_DB override ignored: %q", got)
	}
	if got := srv.AgentK2BindingsPath(); got != filepath.Join(dir, "override.json") {
		t.Fatalf("server and CLI disagree under the override: %q", got)
	}
}
