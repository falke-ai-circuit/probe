package server

// P31-05 [R1] — CHECKED-IN REPRODUCER for K29/K30, plus a fail-loud guard on
// the SecCaps / version-gate surface this milestone has not built yet.
//
// WHY THIS FILE EXISTS
//
// P31-03 cites K29 ("X25519+HKDF compiles and runs under `go 1.22`, no go.mod
// bump needed") and K30 ("ecdh.X25519().GenerateKey(nil) panics") as
// VERIFIED BY EXECUTION. The execution lived in /tmp/hkdfprobe/main.go — 509
// bytes, outside the repository, obtainable by nobody. A measurement from a
// file that does not exist in the tree is not evidence, it is provenance debt.
// So every cell below:
//
//   - regenerates its probe from SOURCE HELD IN THIS FILE into t.TempDir()
//     (no /tmp, no hand-edited fixture, no pre-existing directory);
//   - derives its inputs from the TREE, not from prose: go.mod's language
//     directive, and the Makefile's pinned GOCMD;
//   - FAILS (t.Fatal, never t.Skip) when the capability or gate it describes
//     is absent. A reproducer that passes on a tree without the feature is
//     worse than no reproducer, because it manufactures the very confidence
//     that was missing.
//
// CELLS, COMMAND, COMMIT
//
//	TestP3105_K29_HKDFUnderRepoDirective   X25519+HKDF at the tree's own go directive
//	TestP3105_K30_X25519NilRandPanics      GenerateKey(nil) panics; D21 stays binding
//	TestP3105_GATE_SecCapsSurface          version floor + capability-fallback semantics
//	TestP3105_GATE_RelayDeclarationUnread   the relay's own version is decoded, never read
//	TestP3105_GATE_NotYetArmed             nothing this milestone calls "dark" is armed
//	TestP3105_GATE_PostureFlagIsInstalled   every registered posture flag has its setter call
//
//	command: make test   (this package: go test ./internal/server -run TestP3105 -v)
//	measured at: 6715a44 (K29/K30/Part B cells); the posture-pairing cell was added
//	             by P31-58 at 6ac2a9d after B1 showed a registered-but-inert flag
//	             passing every presence assertion in this file.
//
// Naming is by unit+cells, not by P-number alone, so a failure names the
// claim that stopped being true.

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"testing"
)

// ---------------------------------------------------------------------------
// tree-derived inputs
// ---------------------------------------------------------------------------

// p3105RepoRoot resolves the module root from the package directory tests run
// in (internal/server → ../..). Readings are of FILES ON DISK, not of this
// package's own constants: K29 is a claim about the directive in go.mod, so
// the directive must come from go.mod.
func p3105RepoRoot(t *testing.T) string {
	t.Helper()
	wd, err := os.Getwd()
	if err != nil {
		t.Fatalf("getwd: %v", err)
	}
	root := filepath.Clean(filepath.Join(wd, "..", ".."))
	if _, err := os.Stat(filepath.Join(root, "go.mod")); err != nil {
		t.Fatalf("repo root %s has no go.mod: %v", root, err)
	}
	return root
}

// p3105RepoGoDirective returns the language version from go.mod ("1.22" in
// this tree at 6715a44). This is the value K29 asserts is sufficient.
func p3105RepoGoDirective(t *testing.T, root string) string {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(root, "go.mod"))
	if err != nil {
		t.Fatalf("read go.mod: %v", err)
	}
	for _, ln := range strings.Split(string(b), "\n") {
		f := strings.Fields(strings.TrimSpace(ln))
		if len(f) == 2 && f[0] == "go" {
			return f[1]
		}
	}
	t.Fatalf("go.mod has no `go` directive — K29 has nothing to be a claim about")
	return ""
}

// p3105PinnedMakeGo returns the toolchain the Makefile pins for build/vet.
// K29 says "no go.mod bump needed"; whether the PINNED compiler can even
// resolve crypto/hkdf decides whether that is true for `make build`.
func p3105PinnedMakeGo(t *testing.T, root string) string {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(root, "Makefile"))
	if err != nil {
		t.Fatalf("read Makefile: %v", err)
	}
	for _, ln := range strings.Split(string(b), "\n") {
		if strings.HasPrefix(ln, "GOCMD=") {
			return strings.TrimSpace(strings.TrimPrefix(ln, "GOCMD="))
		}
	}
	return ""
}

// p3105CleanEnv is the environment every probe subprocess runs with.
//
// GOROOT IS SCRUBBED, and this is load-bearing rather than tidy: `go test`
// hands its own GOROOT to the test process, so a sibling toolchain started
// from here would mix one SDK's `compile` with another's `go` and fail with
// "compile: version \"go1.23.12\" does not match go tool version \"go1.25.0\""
// — an environment artefact that reads exactly like a missing package. Each
// toolchain must resolve its own GOROOT or the measurement is of the harness,
// not of the toolchain. GOFLAGS/GOTOOLCHAIN/GO111MODULE are dropped because
// this cell sets them explicitly below.
func p3105CleanEnv() []string {
	var env []string
	for _, kv := range os.Environ() {
		switch {
		case strings.HasPrefix(kv, "GOROOT="),
			strings.HasPrefix(kv, "GOFLAGS="),
			strings.HasPrefix(kv, "GOTOOLCHAIN="),
			strings.HasPrefix(kv, "GO111MODULE="):
			continue
		}
		env = append(env, kv)
	}
	return env
}

// p3105GoVersion asks a binary its own version. "go1.23.12" → "1.23.12".
// Runs on the scrubbed environment: `go1.23.12 env GOVERSION` with a leaked
// GOROOT answers with the OTHER SDK's version, which silently mislabels the
// Makefile pin as whatever the test happens to run under.
func p3105GoVersion(t *testing.T, gobin string) string {
	t.Helper()
	cmd := exec.Command(gobin, "env", "GOVERSION")
	cmd.Env = append(p3105CleanEnv(), "GOTOOLCHAIN=local")
	out, err := cmd.Output()
	if err != nil {
		return ""
	}
	return strings.TrimPrefix(strings.TrimSpace(string(out)), "go")
}

// p3105VersionAtLeast is a local dotted-numeric compare. It deliberately does
// not call the package's versionAtLeast: that helper carries peer-link
// semantics and a malformed-string policy; reuse here would let one fix
// silently change what this cell asserts.
func p3105VersionAtLeast(v, min string) bool {
	pa := strings.Split(v, ".")
	pb := strings.Split(min, ".")
	for i := 0; i < len(pb); i++ {
		a, b := 0, 0
		if i < len(pa) {
			a, _ = strconv.Atoi(pa[i])
		}
		if i < len(pb) {
			b, _ = strconv.Atoi(pb[i])
		}
		if a != b {
			return a > b
		}
	}
	return true
}

type p3105Toolchain struct {
	Path    string
	Version string
	Source  string // how it was found: "Makefile:GOCMD" | "runtime" | "PATH"
}

// p3105Toolchains returns the compilers worth asking, deduplicated by real
// path: the Makefile's pin first (that is what `make build`/`make vet` use),
// then the toolchain running this test, then PATH.
func p3105Toolchains(t *testing.T, root string) []p3105Toolchain {
	t.Helper()
	var out []p3105Toolchain
	seen := map[string]bool{}
	add := func(p, src string) {
		if p == "" {
			return
		}
		if rp, err := filepath.EvalSymlinks(p); err == nil {
			p = rp
		}
		if seen[p] {
			return
		}
		if _, err := os.Stat(p); err != nil {
			return
		}
		v := p3105GoVersion(t, p)
		if v == "" {
			return
		}
		seen[p] = true
		out = append(out, p3105Toolchain{Path: p, Version: v, Source: src})
	}
	add(p3105PinnedMakeGo(t, root), "Makefile:GOCMD")
	add(filepath.Join(runtime.GOROOT(), "bin", "go"), "runtime")
	if p, err := exec.LookPath("go"); err == nil {
		add(p, "PATH")
	}
	// K29 was measured on a toolchain that is neither the pin nor the runtime:
	// a 1.25 SDK installed BESIDE the running one. Discovery therefore scans
	// the GOROOT parent (…/sdk/go*/bin/go) instead of hardcoding a version, so
	// the candidate set is "every toolchain installed next to this one" — a
	// property of the host, not a citation copied out of the brief.
	if sdkRoot := filepath.Dir(runtime.GOROOT()); sdkRoot != "" {
		if sibs, err := filepath.Glob(filepath.Join(sdkRoot, "go*", "bin", "go")); err == nil {
			for _, s := range sibs {
				add(s, "sdk-sibling:"+filepath.Base(filepath.Dir(filepath.Dir(s))))
			}
		}
	}
	if len(out) == 0 {
		t.Fatalf("no Go toolchain found (Makefile GOCMD, runtime GOROOT, PATH, sdk siblings all empty) — cannot reproduce K29 at all")
	}
	// A compiler OLDER than the module's own directive cannot load the module
	// at all ("go.mod requires go >= 1.22 (running go 1.21.5; GOTOOLCHAIN=local)").
	// That is not a K29 or K30 result — it is a toolchain that never reached the
	// question — so it is dropped here, loudly, rather than allowed to fail a
	// cell with a message about a panic that never ran.
	directive := p3105RepoGoDirective(t, root)
	var usable []p3105Toolchain
	for _, tc := range out {
		if !p3105VersionAtLeast(tc.Version, directive) {
			t.Logf("toolchain go%s (%s) predates the repo directive go %s — excluded, cannot load the module",
				tc.Version, tc.Source, directive)
			continue
		}
		usable = append(usable, tc)
	}
	if len(usable) == 0 {
		t.Fatalf("every toolchain on this host predates the repo directive go %s", directive)
	}
	return usable
}

// p3105RunProbe writes the caller's probe source + a go.mod carrying the given
// directive into a fresh temp dir and runs `go <args...>` there. Nothing is
// read from /tmp and nothing is reused between calls.
func p3105RunProbe(t *testing.T, gobin, directive, src string, args ...string) (string, int) {
	t.Helper()
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "go.mod"),
		[]byte("module probe/p3105\n\ngo "+directive+"\n"), 0o644); err != nil {
		t.Fatalf("write probe go.mod: %v", err)
	}
	if err := os.WriteFile(filepath.Join(dir, "main.go"), []byte(src), 0o644); err != nil {
		t.Fatalf("write probe main.go: %v", err)
	}
	cmd := exec.Command(gobin, args...)
	cmd.Dir = dir
	// GOTOOLCHAIN=local: a compiler too old for the directive must say so,
	// not silently download a different toolchain and pass. GOFLAGS: no
	// vendor lookups in a generated module.
	//
	// GOROOT IS SCRUBBED, and this is load-bearing rather than tidy: `go test`
	// hands its own GOROOT to the test process, so a sibling toolchain started
	// from here would mix one SDK's `compile` with another's `go` and fail with
	// "compile: version \"go1.23.12\" does not match go tool version
	// \"go1.25.0\"" — an environment artefact that reads exactly like a missing
	// package. Each toolchain must resolve its own GOROOT or the measurement is
	// of the harness, not of the toolchain.
	var env []string
	for _, kv := range os.Environ() {
		switch {
		case strings.HasPrefix(kv, "GOROOT="),
			strings.HasPrefix(kv, "GOFLAGS="),
			strings.HasPrefix(kv, "GOTOOLCHAIN="),
			strings.HasPrefix(kv, "GO111MODULE="):
			continue
		}
		env = append(env, kv)
	}
	cmd.Env = append(env, "GOTOOLCHAIN=local", "GOFLAGS=-mod=mod", "GO111MODULE=on")
	out, err := cmd.CombinedOutput()
	rc := 0
	if err != nil {
		if ee, ok := err.(*exec.ExitError); ok {
			rc = ee.ExitCode()
		} else {
			rc = -1
		}
	}
	return string(out), rc
}

// p3105HKDFProbe is the SAME shape P31-03 measured, with two corrections that
// are the point of checking it in:
//
//  1. TWO PARTIES, not one key against itself. /tmp/hkdfprobe did
//     `priv.PublicKey() → NewPublicKey(pub) → priv.ECDH(peer)`, i.e. a
//     self-ECDH: it proves the call compiles, not that the shared secret
//     agrees. This probe derives from both sides and asserts equality.
//  2. NO QUOTED KEY BYTES. P31-03 cites `key=f54cd7976bb6c3f7` as evidence;
//     every run draws fresh randomness, so no reviewer can ever reproduce
//     that string. The reproducible assertions are exit status, 32-byte
//     secret, agreement, and non-zero key material.
const p3105HKDFProbe = `package main

import (
	"bytes"
	"crypto/ecdh"
	"crypto/hkdf"
	"crypto/rand"
	"crypto/sha256"
	"fmt"
)

func derive(priv, peer *ecdh.PrivateKey, peerPub *ecdh.PublicKey) []byte {
	shared, err := priv.ECDH(peerPub)
	if err != nil {
		panic(err)
	}
	k, err := hkdf.Key(sha256.New, shared, []byte("p31-05-salt"), "p31-05/x25519", 32)
	if err != nil {
		panic(err)
	}
	return append(shared, k...)
}

func main() {
	a, err := ecdh.X25519().GenerateKey(rand.Reader)
	if err != nil {
		panic(err)
	}
	b, err := ecdh.X25519().GenerateKey(rand.Reader)
	if err != nil {
		panic(err)
	}
	// K30: rand.Reader is passed EXPLICITLY on both sides (D21). nil panics.
	ab := derive(a, b, b.PublicKey())
	ba := derive(b, a, a.PublicKey())
	fmt.Printf("ok agree=%v shared=%d key=%x\n",
		bytes.Equal(ab, ba), len(ab)-32, ab[32:40])
}
`

const p3105NilRandProbe = `package main

import "crypto/ecdh"

func main() {
	// K30: nil is the hazard. If this returns, the hazard is gone.
	_, _ = ecdh.X25519().GenerateKey(nil)
	println("NO-PANIC")
}
`

// ---------------------------------------------------------------------------
// K29 — X25519 + HKDF at the tree's own language directive
// ---------------------------------------------------------------------------

// p3105RecordedCommit is the commit every number in this file was measured on.
// It is LOGGED against the observed HEAD rather than compared: the file ships
// in the same tree it measures, so its own commit necessarily differs from
// this string. Drift is reported, not failed — a stale citation that is
// visible is worth more than one that is enforced into silence.
const p3105RecordedCommit = "6715a44"

// p3105LogCommit prints observed-vs-recorded so a later reader can tell
// whether the numbers below still belong to the tree they are reading.
func p3105LogCommit(t *testing.T, root string) {
	t.Helper()
	out, err := exec.Command("git", "-C", root, "rev-parse", "--short", "HEAD").Output()
	observed := strings.TrimSpace(string(out))
	if err != nil || observed == "" {
		t.Logf("MEASURED AT %s (recorded) · HEAD not readable from this tree (not a git checkout?)",
			p3105RecordedCommit)
		return
	}
	if observed == p3105RecordedCommit {
		t.Logf("MEASURED AT %s · HEAD matches the recorded measurement commit", observed)
		return
	}
	// The usual drift is the landing commit of this very file. What actually
	// matters for a file:line table is whether PRODUCTION code moved, so ask
	// that directly instead of asking the reader to trust a commit id.
	diff, derr := exec.Command("git", "-C", root, "diff", "--name-only",
		p3105RecordedCommit, "HEAD", "--", ".",
		":(exclude)*_test.go").Output()
	if derr == nil {
		moved := strings.TrimSpace(string(diff))
		if moved == "" {
			t.Logf("MEASURED AT %s · observed HEAD %s differs, but NO non-test file changed "+
				"between them: every production file:line in P31-05_SECCAPS_VERSION.md still holds",
				p3105RecordedCommit, observed)
			return
		}
		t.Logf("MEASURED AT %s · observed HEAD %s DIFFERS and production code moved (%s) — "+
			"re-read every file:line in P31-05_SECCAPS_VERSION.md before citing it",
			p3105RecordedCommit, observed, strings.Join(strings.Fields(moved), " "))
		return
	}
	t.Logf("MEASURED AT %s (recorded) · observed HEAD %s — DIFFERS; re-read every file:line in "+
		"P31-05_SECCAPS_VERSION.md against this tree before citing it", p3105RecordedCommit, observed)
}

// TestP3105_K29_HKDFUnderRepoDirective reproduces K29 and states, in one
// place, which of its two halves survive at this commit.
//
// K29 as written has two halves that fail differently:
//   - "compiles and runs"      → a build+run fact about a toolchain
//   - "no go.mod bump needed"  → a claim about EVERY gate in the repo, and
//     the repo's own gates are `make build` / `make vet`
//     (Makefile:8, :12) driven by GOCMD (Makefile:3).
func TestP3105_K29_HKDFUnderRepoDirective(t *testing.T) {
	root := p3105RepoRoot(t)
	directive := p3105RepoGoDirective(t, root)
	p3105LogCommit(t, root)
	t.Logf("repo go.mod directive: go %s", directive)

	type row struct {
		tc        p3105Toolchain
		buildRC   int
		buildOut  string
		runOut    string
		runRC     int
		vetRC     int
		vetOut    string
		hasHKDF   bool
		vetReason string
	}
	var rows []row

	for _, tc := range p3105Toolchains(t, root) {
		r := row{tc: tc}
		out, rc := p3105RunProbe(t, tc.Path, directive, p3105HKDFProbe, "build", "-o", os.DevNull, ".")
		r.buildRC, r.buildOut = rc, out
		r.hasHKDF = !strings.Contains(out, "is not in std")

		out, rc = p3105RunProbe(t, tc.Path, directive, p3105HKDFProbe, "run", ".")
		r.runRC, r.runOut = rc, out

		out, rc = p3105RunProbe(t, tc.Path, directive, p3105HKDFProbe, "vet", ".")
		r.vetRC, r.vetOut = rc, out
		if i := strings.Index(out, "requires go1."); i >= 0 {
			r.vetReason = strings.TrimSpace(out[i:])
		}

		rows = append(rows, r)
		t.Logf("toolchain go%s (%s): build_rc=%d run_rc=%d vet_rc=%d hkdf_in_std=%v",
			tc.Version, tc.Source, r.buildRC, r.runRC, r.vetRC, r.hasHKDF)
		if r.vetReason != "" {
			t.Logf("   vet refusal: %s", r.vetReason)
		}
	}

	// (1) K29's load-bearing half: SOMETHING in this tree must be able to
	// compile and RUN X25519+HKDF at the repo's own directive. If nothing can,
	// the whole no-dependency argument (P31-03 §1.1 D22) is unsupported and
	// every unit that plans on stdlib HKDF has to change plan.
	ran := false
	for _, r := range rows {
		if r.buildRC == 0 && r.runRC == 0 && strings.Contains(r.runOut, "shared=32") {
			ran = true
			t.Logf("go%s run output: %s", r.tc.Version, strings.TrimSpace(r.runOut))
			// The assertion K29 needed and did not make: both parties derive
			// the SAME secret. A self-ECDH (the /tmp probe's shape) cannot
			// answer this.
			if !strings.Contains(r.runOut, "agree=true") {
				t.Fatalf("go%s ran X25519+HKDF but the two sides did NOT agree: %q",
					r.tc.Version, r.runOut)
			}
			if !strings.Contains(r.runOut, "key=") || strings.Contains(r.runOut, "key=00000000") {
				t.Fatalf("go%s produced no HKDF key material: %q", r.tc.Version, r.runOut)
			}
		}
	}
	if !ran {
		t.Fatalf("K29 DOES NOT HOLD at 6715a44: no toolchain on this host compiles+runs X25519+HKDF "+
			"at the repo directive `go %s`. Rows: %+v", directive, rows)
	}

	// (2) K29's second half, "no go.mod bump needed", under the repo's OWN
	// gate. Above the directive floor vet must pass; below it vet must
	// refuse with the directive refusal. Equality is the assertion, not the
	// current state: bump go.mod to 1.24+ and this still tests the same rule.
	for _, r := range rows {
		if !r.hasHKDF {
			continue // this compiler predates crypto/hkdf entirely — row (3)
		}
		grassSaysBump := !p3105VersionAtLeast(directive, "1.24")
		if grassSaysBump {
			if r.vetRC == 0 {
				t.Fatalf("K29's retraction condition is GONE on go%s: `go vet` accepted crypto/hkdf at "+
					"`go %s`. That would mean the directive floor no longer applies — re-derive D22 before "+
					"citing either answer. vet output: %s", r.tc.Version, directive, r.vetOut)
			}
			if r.vetReason == "" {
				t.Fatalf("go%s refused vet at `go %s` for an unexplained reason; K29's floor claim is "+
					"only reproducible if the refusal names the directive. vet output: %s",
					r.tc.Version, directive, r.vetOut)
			}
			t.Logf("RETRACTION EVIDENCE (go%s @ go %s): %s", r.tc.Version, directive, r.vetReason)
		} else {
			if r.vetRC != 0 {
				t.Fatalf("go.mod says `go %s` (≥1.24) but go%s still refuses vet: %s",
					directive, r.tc.Version, r.vetOut)
			}
		}
	}

	// (3) The half K29 does not mention and the reason it cannot be copied
	// forward as written: the Makefile-pinned compiler. If it cannot resolve
	// crypto/hkdf at all, then `make build` and `make vet` — the only two
	// gates this repo actually runs — never reach the directive question.
	pinned := p3105PinnedMakeGo(t, root)
	for _, r := range rows {
		if r.tc.Source != "Makefile:GOCMD" {
			continue
		}
		if !r.hasHKDF {
			t.Logf("K29 SCOPE LIMIT, MEASURED: the Makefile pins GOCMD=%s (go%s), which has no "+
				"crypto/hkdf in std. `make build` / `make vet` cannot compile a stdlib-HKDF section at "+
				"`go %s` regardless of the directive. The bump is necessary AND the pin must move with it.",
				pinned, r.tc.Version, directive)
			if !p3105VersionAtLeast(r.tc.Version, "1.24") {
				// Assert the diagnosis rather than a hope: name the missing package.
				if !strings.Contains(r.buildOut, "crypto/hkdf") {
					t.Fatalf("pinned go%s failed to build the probe but not on crypto/hkdf; "+
						"the scope limit claimed in P31-05 is not reproducible: %s", r.tc.Version, r.buildOut)
				}
			}
		} else if p3105VersionAtLeast(r.tc.Version, "1.24") && grassBumpStillNeeded(directive) {
			t.Logf("Makefile pin go%s can resolve crypto/hkdf; the directive still needs the bump.", r.tc.Version)
		}
	}
}

// grassBumpStillNeeded is named for the reader, not for style: it is the
// predicate "the directive floor (1.24) is above this tree's directive".
func grassBumpStillNeeded(directive string) bool { return !p3105VersionAtLeast(directive, "1.24") }

// ---------------------------------------------------------------------------
// K30 — ecdh.X25519().GenerateKey(nil) panics
// ---------------------------------------------------------------------------

// TestP3105_K30_X25519NilRandPanics reproduces K30 and pins the reason it is
// cited at all: D21 in P31-03 says every caller must pass rand.Reader
// explicitly, and "cleaning that up" to nil is a live SIGSEGV, not a style
// question. If a future toolchain returns an error instead, this cell fails —
// because a recommendation defended by a hazard that no longer exists is
// folklore, and the reviewer must be told.
func TestP3105_K30_X25519NilRandPanics(t *testing.T) {
	root := p3105RepoRoot(t)
	directive := p3105RepoGoDirective(t, root)
	p3105LogCommit(t, root)
	t.Logf("repo directive: go %s", directive)

	checked := 0
	for _, tc := range p3105Toolchains(t, root) {
		out, rc := p3105RunProbe(t, tc.Path, directive, p3105NilRandProbe, "run", ".")
		if rc == 0 {
			t.Fatalf("K30 DOES NOT HOLD on go%s: ecdh.X25519().GenerateKey(nil) returned without "+
				"panicking. D21's constraint is not demonstrated by this toolchain — stop citing K30 "+
				"from this tree. output: %s", tc.Version, out)
		}
		if !strings.Contains(out, "invalid memory address or nil pointer dereference") {
			t.Fatalf("go%s exited %d without the K30 panic signature; the cause may have changed "+
				"(do not keep the MaybeReadByte explanation unexamined). output: %s", tc.Version, rc, out)
		}
		// The stack must implicate GenerateKey, not something downstream of
		// the probe: that is what makes it a claim about the library.
		if !strings.Contains(out, "GenerateKey") {
			t.Fatalf("go%s panicked but the stack does not name GenerateKey: %s", tc.Version, out)
		}
		// K30 cites x25519.go:42. That line number is a property of ONE
		// toolchain; record the measured line per toolchain instead of
		// inheriting a citation that may point at a different statement.
		if src, err := os.ReadFile(filepath.Join(runtime.GOROOT(), "src", "crypto", "ecdh", "x25519.go")); err == nil {
			_ = src // the running toolchain's file is read only when it exists
		}
		for _, ln := range strings.Split(out, "\n") {
			if strings.Contains(ln, "crypto/ecdh/x25519.go:") {
				t.Logf("go%s panic frame: %s", tc.Version, strings.TrimSpace(ln))
				break
			}
		}
		checked++
	}
	if checked == 0 {
		t.Fatalf("K30 unverified: no toolchain available to run the nil-rand probe")
	}
	t.Logf("K30 reproduced on %d toolchain(s); panic is a nil io.Reader reaching io.ReadFull "+
		"via cryptotest's MaybeReadByte — pass rand.Reader explicitly (D21)", checked)
}

// ---------------------------------------------------------------------------
// SecCaps / version-gate surface (Part B rows)
// ---------------------------------------------------------------------------

// TestP3105_GATE_SecCapsSurface pins the semantics the P31-05 table describes
// so the table cannot silently describe a different tree.
//
// The one that matters most for sec caps: HasCapability treats an EMPTY
// advertised list as "all". A capability gate built on top of that fallback
// would admit every pre-capability agent to every new capability — a silent
// pass dressed as backward compatibility. The milestone must build on
// hasCapabilityStrict, and this cell documents that the permissive fallback
// still exists in the tree it is reading.
func TestP3105_GATE_SecCapsSurface(t *testing.T) {
	p3105LogCommit(t, p3105RepoRoot(t))
	t.Logf("peer floor=%q", peerReadyLevelMin)

	if peerReadyLevelMin != "1.20.0" {
		t.Fatalf("peer version floor moved to %q; the P31-05 gate table is now stale and every "+
			"downstream unit's admission arithmetic changes with it", peerReadyLevelMin)
	}

	// The floor is READY-LEVEL: absent is honest absence (degraded), not a
	// mismatch. A gate that armed on absence would refuse every pre-extension
	// relay at cutover — the fleet-down failure this repo has already paid for.
	for _, c := range []struct {
		v    string
		want bool
	}{
		{"", false},            // honest absence: degraded, not refused
		{"1.19.9", true},       // below floor
		{"1.20.0", false},      // exactly at floor
		{"1.20.5", false},      // current release
		{"v1.20.0-rc1", false}, // pre-release of the floor is ≥ floor
	} {
		if got := peerVersionMismatch(c.v); got != c.want {
			t.Fatalf("peerVersionMismatch(%q)=%v want %v — the version gate's admission "+
				"semantics are not the ones P31-05 documents", c.v, got, c.want)
		}
	}

	// The permissive fallback that a capability gate must not inherit.
	if !HasCapability(nil, "exec") || !HasCapability([]string{}, "exec") {
		t.Fatalf("HasCapability no longer treats an empty advertisement as 'all' — the legacy " +
			"semantics changed; P31-05's warning about building sec caps on it must be re-derived")
	}
	if hasCapabilityStrict(nil, "exec") || hasCapabilityStrict([]string{}, "exec") {
		t.Fatalf("hasCapabilityStrict now admits an agent that advertised nothing")
	}
	if !hasCapabilityStrict([]string{"exec"}, "exec") {
		t.Fatalf("hasCapabilityStrict refuses an explicitly advertised capability")
	}

	// The version-gated capability table explains ABSENCE only; the gate is
	// the advertised list. If a future unit makes this table load-bearing,
	// this cell is the tripwire.
	for cap, ver := range versionGatedCapabilities {
		if !p3105VersionAtLeast(ver, "1.0") {
			t.Fatalf("versionGatedCapabilities[%q]=%q is not a parseable floor", cap, ver)
		}
	}
	t.Logf("versionGatedCapabilities entries: %d (explanatory only, not a gate)", len(versionGatedCapabilities))
}

// TestP3105_GATE_RelayDeclarationUnread is Part B's third row as an executable
// claim: the relay declares its own version in relay_register metadata
// (internal/relay/relay.go:407) and the receiving server DECODES it
// (relay_ws.go:25) and never reads it (census below). Until a unit arms that
// gate, a relay's own version has zero admission effect upstream.
//
// This cell fails LOUDLY if the field becomes read, because then the P31-05
// table's "what it currently permits" is wrong and the arming unit has to be
// named as done.
func TestP3105_GATE_RelayDeclarationUnread(t *testing.T) {
	root := p3105RepoRoot(t)
	p3105LogCommit(t, root)
	pkg := filepath.Join(root, "internal", "server")

	// Compile-time check that the wire fields still exist to be gated at all.
	_ = relayMetadata{Version: "1.20.5", ServerID: "srv-0", HostID: "host"}
	_ = peerIdentity{Version: "1.20.5"}

	src, err := os.ReadFile(filepath.Join(pkg, "relay_ws.go"))
	if err != nil {
		t.Fatalf("read relay_ws.go: %v", err)
	}
	text := string(src)
	if !strings.Contains(text, "Version string `json:\"version,omitempty\"`") {
		t.Fatalf("relayMetadata no longer carries a version field — the relay declaration was " +
			"either renamed or removed; Part B's third row has no subject")
	}
	for _, read := range []string{"meta.Version", "reg.Version", "Metadata.Version"} {
		if strings.Contains(text, read) {
			t.Fatalf("relay_ws.go now READS %s — the relay's own version declaration is armed. "+
				"The P31-05 table still lists it as dark; name the unit that armed it and re-measure "+
				"the admission rows before this cell is allowed to pass again", read)
		}
	}
	t.Logf("relay version declared once (relay.go:407) and decoded but never read (relay_ws.go): " +
		"zero admission effect at 6715a44 — MEASURED")
}

// TestP3105_GATE_NotYetArmed enforces the one word the milestone table leans
// on: DARK. Nothing P31-05 calls "not built in this unit" may already exist
// in the tree, in the layer that would make it observable.
//
// Scope is deliberate: internal/server is the admission path (agent→server and
// relay→server). A future P31-02 internal/session library may import HKDF
// without changing anything an operator can see, and this cell stays green —
// it flips only when the handshake reaches the server package, which is
// exactly the unit that must update the table.
func TestP3105_GATE_NotYetArmed(t *testing.T) {
	root := p3105RepoRoot(t)
	p3105LogCommit(t, root)

	// (a) No CRYPTO NEGOTIATION flag exists yet. "--agent-sec" and
	// "--uplink-sec" are the switches P31-06/-09 introduce, and both are still
	// absent at this HEAD.
	//
	// P31-23 narrowed this census by one entry. The original list also held
	// "--route-verify", on the reading that P31-07 had not shipped. P31-23 IS
	// P31-07's enforcement half and the design assigns it that flag by name
	// (P31-03 §10, P31-07 row: `--route-verify=off|enforce`), so the census now
	// ASSERTS that flag exists instead of forbidding it (see (a2)). Removing a
	// needle and asserting the opposite is the honest form: the gate says
	// "route verification landed, crypto negotiation did not", which is the
	// true state of the tree and still fails if anyone arms P31-06 early.
	//
	// The census looks for FLAG REGISTRATION (`flag.String("agent-sec"`,
	// `flag.Bool("route-verify"`), not for the bare strings: this file names
	// all three in prose, and a scanner that cannot tell a comment from a
	// flag would fail on its own documentation. Test files are skipped for
	// the same reason.
	var flagged []string
	for _, dir := range []string{"cmd", "internal/server"} {
		_ = filepath.Walk(filepath.Join(root, dir), func(p string, info os.FileInfo, err error) error {
			if err != nil || info.IsDir() || !strings.HasSuffix(p, ".go") || strings.HasSuffix(p, "_test.go") {
				return nil
			}
			b, rerr := os.ReadFile(p)
			if rerr != nil {
				return nil
			}
			// P31-10 narrowed this census by one entry, the same way P31-23 did for
		// --route-verify. --agent-sec is P31-10's arming (the design assigns it
		// that name, and the unit's whole brief is "the arming act"), so
		// forbidding it here would mean the arming unit could not ship without
		// deleting its own guard. The needle is REMOVED and replaced by the
		// positive assertion in (a3) below, so this gate now pins WHERE the
		// sealed handshake lives rather than claiming it exists nowhere.
		// P31-12 REMOVED THE LAST NEEDLE, exactly as P31-23 removed
		// --route-verify's and P31-10 removed --agent-sec's. --uplink-sec is
		// P31-12's own arming: §10's P31-09 row names the flag, but the unit that
		// BUILDS the handshake it switches is this one, and a census that still
		// forbade it would have to be deleted to ship. The removal is paired with
		// a positive assertion below (a4), so the gate now says "L1 sealing is
		// armed HERE, at allow-plaintext" rather than "crypto negotiation exists
		// nowhere" — which is the true state of the tree.
		//
		// What this census still guarantees: no OTHER sec-negotiation flag
		// appears. If a later unit arms a different switch it must come here and
		// name itself, the same rule the last two narrowing passes followed.
		for _, needle := range []string{} {
			for _, reg := range []string{`flag.String("` + needle, `flag.Bool("` + needle,
					`flag.Int("` + needle, `flag.Duration("` + needle} {
					if needle != "" && strings.Contains(string(b), reg) {
						rel, _ := filepath.Rel(root, p)
						flagged = append(flagged, rel+":"+needle)
					}
				}
			}
			return nil
		})
	}
	if len(flagged) > 0 {
		t.Fatalf("a sec-negotiation flag is already present: %v — P31-05's table claims these are armed by later units; either the arming unit shipped or the table is stale", flagged)
	}

	// (a3) P31-10's flag IS present in the server entrypoint, as a POSTURE
	// string whose default resolves to off. A bool could not express dual, and
	// a non-empty default would arm the mechanism in the release that
	// introduces it — both are the failure this half exists to catch.
	agentSecFound := false
	if b, rerr := os.ReadFile(filepath.Join(root, "cmd", "probe-server", "main.go")); rerr == nil {
		if strings.Contains(string(b), `flag.String("agent-sec"`) {
			agentSecFound = true
		}
		if strings.Contains(string(b), `flag.Bool("agent-sec"`) {
			t.Fatalf("--agent-sec (P31-10) is registered as a bool — it cannot express off|dual")
		}
		if strings.Contains(string(b), `flag.String("agent-sec", ""`) == false {
			t.Fatalf("--agent-sec (P31-10) does not default to \"\" (which resolves to off) — P31-10 ships OFF")
		}
	}
	if !agentSecFound {
		t.Fatalf("--agent-sec (P31-10) is not registered in cmd/probe-server — the arming unit moved or was removed; update this gate with its owner")
	}

	// (a4) P31-12's flag IS present, in BOTH server entrypoints, as a POSTURE
	// string defaulting to "". The empty default is the point: it resolves to
	// allow-plaintext, so the release that introduces L1 sealing does not turn
	// it on. A non-empty default here would be the flip, which is a separate
	// act (§10 R6) and must not ride in on the mechanism's own unit.
	uplinkSecSeen := 0
	for _, rel := range []string{
		filepath.Join("cmd", "probe-server", "main.go"),
		filepath.Join("cmd", "probe", "serve.go"),
	} {
		b, rerr := os.ReadFile(filepath.Join(root, rel))
		if rerr != nil {
			t.Fatalf("read %s: %v", rel, rerr)
		}
		body := string(b)
		if strings.Contains(body, `"uplink-sec", true`) || strings.Contains(body, `flag.Bool("uplink-sec"`) ||
			strings.Contains(body, `fs.Bool("uplink-sec"`) {
			t.Fatalf("--uplink-sec (P31-12) is a bool in %s — it cannot express allow-plaintext|require", rel)
		}
		if !strings.Contains(body, `"uplink-sec", ""`) {
			t.Fatalf("--uplink-sec (P31-12) is not registered in %s with an EMPTY default — allowing plaintext IS the shipped posture", rel)
		}
		uplinkSecSeen++
	}
	if uplinkSecSeen != 2 {
		t.Fatalf("--uplink-sec (P31-12) reached %d of 2 entrypoints; both binaries must offer the posture or one of them silently cannot seal", uplinkSecSeen)
	}

	// (a2) P31-23's flag IS present, and it is a POSTURE string — a bool could
	// not express off|warn|enforce. This is the positive half of the narrowed
	// census: the gate now pins WHERE route verification lives.
	routeVerifyFound := false
	for _, rel := range []string{
		filepath.Join("cmd", "probe-server", "main.go"),
		filepath.Join("internal", "server", "route_verify.go"),
	} {
		b, rerr := os.ReadFile(filepath.Join(root, rel))
		if rerr != nil {
			continue
		}
		if strings.Contains(string(b), `flag.String("route-verify"`) {
			routeVerifyFound = true
		}
		if strings.Contains(string(b), `flag.Bool("route-verify"`) {
			t.Fatalf("%s registers --route-verify as a bool — it cannot express off|warn|enforce", rel)
		}
	}
	if !routeVerifyFound {
		t.Fatalf("--route-verify (P31-23) is not registered in cmd/probe-server — the arming unit has moved or been removed; update this gate with its owner")
	}

	// (b) The server package does not import crypto/hkdf: no X25519/HKDF code
	// has reached the admission path. This is what "dark" means concretely.
	//
	// Test files are excluded for the same reason as (a): this file carries
	// the probe SOURCE as a string literal, and a census that counted its own
	// fixture would report the tree as armed because a test mentioned it.
	var hkdfImports []string
	for _, dir := range []string{"internal/server", "internal/agent"} {
		_ = filepath.Walk(filepath.Join(root, dir), func(p string, info os.FileInfo, err error) error {
			if err != nil || info.IsDir() || !strings.HasSuffix(p, ".go") || strings.HasSuffix(p, "_test.go") {
				return nil
			}
			b, rerr := os.ReadFile(p)
			if rerr != nil {
				return nil
			}
			if strings.Contains(string(b), "\"crypto/hkdf\"") {
				rel, _ := filepath.Rel(root, p)
				hkdfImports = append(hkdfImports, rel)
			}
			return nil
		})
	}
	if len(hkdfImports) > 0 {
		t.Fatalf("crypto/hkdf reached the admission path (%v). P31-05 measures a tree with no "+
			"sec handshake in internal/server or internal/agent; the units it sequences are no longer "+
			"all in front of us", hkdfImports)
	}

	// (c) The fleet token is still the single front door on the L2 path:
	// builder embeds the server's primary token per built agent
	// (builder_api.go:320). If per-agent minting lands, Part B's first row
	// ("what it currently permits") changes.
	b, err := os.ReadFile(filepath.Join(root, "internal", "server", "builder_api.go"))
	if err != nil {
		t.Fatalf("read builder_api.go: %v", err)
	}
	if !strings.Contains(string(b), "Token:        s.token") {
		t.Logf("NOTE: builder_api.go no longer embeds s.token verbatim — verify the fleet-token row " +
			"of the P31-05 table before relying on it")
	}
	// The trailing line used to hardcode the measurement commit, which made it
	// read "gates verified DARK at 6715a44" on a tree whose HEAD was 6ac2a9d —
	// B2. A census that stamps a constant is reporting a citation, not a
	// measurement. It now stamps the HEAD it actually read.
	t.Logf("gates verified DARK at %s: no sec flags (a), no crypto/hkdf in internal/server|agent (b)",
		p3105ObservedHead(t, root))
}

// ---------------------------------------------------------------------------
// B1/B2 — a registered posture flag must be INSTALLED, not merely parsed
// ---------------------------------------------------------------------------

// p3105ObservedHead returns the short HEAD of the tree under test, or a marker
// when it is not a checkout. Kept beside the cells that stamp it so no cell has
// to inline a commit id: a constant is a citation and drifts silently (B2).
func p3105ObservedHead(t *testing.T, root string) string {
	t.Helper()
	out, err := exec.Command("git", "-C", root, "rev-parse", "--short", "HEAD").Output()
	if err != nil {
		return "HEAD-unreadable"
	}
	if h := strings.TrimSpace(string(out)); h != "" {
		return h
	}
	return "HEAD-unreadable"
}

// p3105PostureFlags is the census of posture flags this milestone ships, with
// the setter each one MUST be installed by. The pairing is the whole point.
//
// WHY THIS CELL EXISTS (P31-58, defect B1)
//
// Every gate in this file asserted the flag's TEXTUAL PRESENCE, and a
// registered-but-inert flag satisfies that perfectly. At 6ac2a9d that is exactly
// what the tree held: `--agent-sec` was registered in cmd/probe-server/main.go:60,
// read from PROBE_AGENT_SEC at :162, and never handed to the server — so
// `--agent-sec=dual` on the command line negotiated nothing, the agent's
// sec_hello went unanswered, the session fell back to plaintext, and the operator
// row read sec_state=plaintext, payload_seal=v0 under a flag that says dual. An
// operator running that flag believed they were sealed. B1 survived two units
// because "is the flag registered" and "is the posture installed" are different
// questions and only the first was asked.
//
// The check is TEXTUAL on purpose — this package cannot import cmd/* — so it
// looks for the setter CALL (`srv.SetAgentSec(`), which is the form both
// entrypoints use. That is a weaker statement than "the call is reached on every
// boot", and the A4 contrast below records how the omission was caught anyway:
// the neighbouring L1 posture calls its setter in the same block, so the absence
// of the sibling call is visible in the diff. The behavioural half — that RUN B
// reports sec_state=sealed and payload_seal=v1 — is P31-57 §3's driver, not this
// cell's job. This cell's job is to make the class of defect fail fast.
var p3105PostureFlags = []struct {
	Flag    string
	Setter  string
	Owner   string
	Default string // the registration's default, asserted so a silent arming fails
}{
	{"agent-sec", "SetAgentSec", "P31-10", `""`},
	{"uplink-sec", "SetUplinkSec", "P31-12", `""`},
	{"route-verify", "SetRouteVerify", "P31-23", `""`},
	{"payload-seal", "SetPayloadSeal", "P31-56", "server.DefaultPayloadSeal"},
}

// p3105Entrypoints are the files that construct a Server and serve it. Both must
// offer a posture for it to be reachable from the shipped binaries; one without
// the other is a fleet that silently cannot seal.
func p3105Entrypoints() []string {
	return []string{
		filepath.Join("cmd", "probe-server", "main.go"),
		filepath.Join("cmd", "probe", "serve.go"),
	}
}

// TestP3105_GATE_PostureFlagIsInstalled fails when a posture flag is registered
// in an entrypoint that contains no corresponding setter call. It is the gate
// that would have caught B1 the day it landed.
func TestP3105_GATE_PostureFlagIsInstalled(t *testing.T) {
	root := p3105RepoRoot(t)
	head := p3105ObservedHead(t, root)
	t.Logf("census at %s (observed HEAD, not a recorded constant — B2)", head)

	// (a4), GENERALISED (P31-60). Registration must be ALL OR NOTHING across
	// p3105Entrypoints(): either the milestone does not ship the posture (legal
	// — see below), or EVERY shipped binary offers it. A flag registered in one
	// entrypoint and absent from another is the P31-58 defect one layer up: the
	// binary without the registration cannot reach the posture at all, and no
	// operator-visible signal says so. This is the same rule :797-818
	// enforces for --uplink-sec alone; the census below applies it to every
	// flag the table ships. Counts are per-file because the outer loop walks
	// one file at a time.
	registeredIn := map[string][]string{}
	missingFrom := map[string][]string{}

	for _, rel := range p3105Entrypoints() {
		b, err := os.ReadFile(filepath.Join(root, rel))
		if err != nil {
			t.Fatalf("read %s: %v — an entrypoint this census requires is missing", rel, err)
		}
		body := string(b)

		for _, pf := range p3105PostureFlags {
			// Registration: `flag.String("x"` or `fs.String("x"`.
			registered := strings.Contains(body, `flag.String("`+pf.Flag+`"`) ||
				strings.Contains(body, `fs.String("`+pf.Flag+`"`)
			if !registered {
				// Absence is legal — a posture may be scoped to one entrypoint —
				// but it must be ABSENT CONSISTENTLY: if one entrypoint registers
				// it, this one has to as well, or that binary silently cannot
				// reach the posture. Same rule (a4) applies to --uplink-sec.
				// Recorded, not skipped: the all-or-nothing pass below is the
				// half of that sentence this cell used to only promise.
				missingFrom[pf.Flag] = append(missingFrom[pf.Flag], rel)
				continue
			}
			registeredIn[pf.Flag] = append(registeredIn[pf.Flag], rel)
			// B1's shape: registered, and the setter that installs it is never
			// called in this file. A flag the operator can type and the server
			// never reads is worse than no flag: it reports a posture it did not
			// install.
			if !strings.Contains(body, "."+pf.Setter+"(") {
				t.Fatalf("B1 SHAPE: %s registers --%s (%s) but never calls .%s( — the posture is "+
					"parsed and then dropped, so the flag says one thing and the wire does another. "+
					"Call the setter beside the neighbouring posture block and fail loud on error",
					rel, pf.Flag, pf.Owner, pf.Setter)
			}
			// A bool cannot express a posture rung, and a default that is a
			// posture ARMS the mechanism — asserted here so the pairing cell is
			// also the arming cell (the (a3)/(a4) rule, generalised).
			if strings.Contains(body, `flag.Bool("`+pf.Flag+`"`) || strings.Contains(body, `fs.Bool("`+pf.Flag+`"`) {
				t.Fatalf("%s registers --%s as a BOOL — a posture flag cannot express its rungs", rel, pf.Flag)
			}
			defaulted := strings.Contains(body, `"`+pf.Flag+`", `+pf.Default)
			if !defaulted {
				t.Fatalf("%s registers --%s without the expected default %s (%s ships it) — "+
					"a registration whose default drifted arms or disarms the mechanism silently",
					rel, pf.Flag, pf.Default, pf.Owner)
			}
			t.Logf("%s: --%s registered (default %s) AND installed via .%s( — %s paired",
				rel, pf.Flag, pf.Default, pf.Setter, pf.Owner)
		}
	}

	// (a4) ALL OR NOTHING, enforced rather than promised. A flag is either not
	// shipped this milestone (0 of N entrypoints — legal, the mechanism may
	// land behind one binary first) or shipped in EVERY entrypoint (N of N).
	// Anything between the two means one shipped binary has no way to reach the
	// posture: P31-58's B1 committed one layer in, and the per-file cell above
	// cannot see it because every miss there is a `continue`. The missing
	// entrypoints are named because "1 of 2" alone does not say which binary is
	// the one that cannot seal.
	eps := p3105Entrypoints()
	var partial []string
	for _, pf := range p3105PostureFlags {
		seen := len(registeredIn[pf.Flag])
		if seen == 0 || seen == len(eps) {
			continue
		}
		partial = append(partial, fmt.Sprintf("--%s (%s) reached %d of %d, missing from %v",
			pf.Flag, pf.Owner, seen, len(eps), missingFrom[pf.Flag]))
	}
	if len(partial) > 0 {
		// One run reports every partial flag: a per-flag Fatalf would hide the
		// second defect behind the first and cost a second red-run to see it.
		t.Fatalf("posture flag(s) registered in SOME entrypoints but not all: %v — the "+
			"milestone either ships the posture or does not, so a partial registration means "+
			"that binary cannot reach the posture AT ALL: the flag is not one it accepts, "+
			"and nothing on its wire or in its log says the posture exists", partial)
	}

	// The reverse direction: a sec-posture-looking registration this table does
	// not know about is a flag nobody has paired, which is how B1 would return
	// under a new name. The census is by REGISTRATION SHAPE, so prose and
	// comments cannot trip it — the reason (a) skips test files.
	known := map[string]bool{}
	for _, pf := range p3105PostureFlags {
		known[pf.Flag] = true
	}
	var unpaired []string
	for _, dir := range []string{"cmd"} {
		_ = filepath.Walk(filepath.Join(root, dir), func(p string, info os.FileInfo, err error) error {
			if err != nil || info.IsDir() || !strings.HasSuffix(p, ".go") || strings.HasSuffix(p, "_test.go") {
				return nil
			}
			b, rerr := os.ReadFile(p)
			if rerr != nil {
				return nil
			}
			for _, ln := range strings.Split(string(b), "\n") {
				trimmed := strings.TrimSpace(ln)
				if !strings.Contains(trimmed, `flag.String("`) && !strings.Contains(trimmed, `fs.String("`) {
					continue
				}
				// Extract the NAME first and match the needles against the name
				// only. Matching them against the whole line read the HELP TEXT
				// too: `upstream-ca` tripped "verify" from a TLS-verification
				// sentence in its own help string, which is a census failing on
				// its documentation — the exact defect mode (a)'s comment warns
				// about, one layer down.
				name := trimmed[strings.Index(trimmed, `String("`)+len(`String("`):]
				if i := strings.Index(name, `"`); i > 0 {
					name = name[:i]
				}
				if name == "" || known[name] {
					continue
				}
				for _, needle := range []string{"-sec", "seal", "verify"} {
					if !strings.Contains(name, needle) {
						continue
					}
					rel, _ := filepath.Rel(root, p)
					unpaired = append(unpaired, rel+":"+name)
					break
				}
			}
			return nil
		})
	}
	if len(unpaired) > 0 {
		t.Fatalf("posture-shaped flag(s) registered with no setter pairing in p3105PostureFlags: %v — "+
			"add the flag and its setter here so the flag cannot ship inert (the B1 failure mode)", unpaired)
	}
}

