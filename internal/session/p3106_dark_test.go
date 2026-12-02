package session

// P31-06 — "dark" is enforced mechanically, not by a promise in a document.
//
// The unit ships a library that nothing calls. P31-03 §10.1 says P31-06 must not
// ship ENABLED before P31-07 exists, because per-agent ephemeral keys make
// relay_ws.go:451 unable to decrypt: ship 06 alone and every relayed agent stops
// registering. A comment cannot prevent that. This test can, partially:
//
//	TestP3106SessionLibraryHasNoProductionCaller walks the module and fails if
//	any non-test file imports internal/session.
//
// That is the wire-in tripwire. The moment a production file imports this
// package — cmd/, internal/server/, internal/agent/ — this test turns red and
// the build is no longer green, so "wire it in early" cannot happen quietly.
// What it does NOT catch is a caller added in the same commit as the import,
// which no in-repo test can catch; that is the review's job and P31-07's gate.
// Its secondary value is real: it also catches the opposite mistake, a
// half-wired import that compiles but is never called.

import (
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

const p3106SelfImport = "github.com/falke-ai-circuit/probe/internal/session"

// TestP3106SessionLibraryHasNoProductionCaller is the dark tripwire.
func TestP3106SessionLibraryHasNoProductionCaller(t *testing.T) {
	root := moduleRoot(t)
	self := filepath.Join(root, "internal", "session")

	var offenders []string
	err := filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			name := d.Name()
			// Skip the package itself, the module cache, and vendored code:
			// none of them is a production caller of this repo's package.
			if path == self || name == "vendor" || name == ".git" || name == "testdata" {
				return fs.SkipDir
			}
			return nil
		}
		if !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
			return nil
		}
		body, rerr := os.ReadFile(path)
		if rerr != nil {
			return rerr
		}
		if strings.Contains(string(body), `"`+p3106SelfImport+`"`) {
			rel, _ := filepath.Rel(root, path)
			offenders = append(offenders, rel)
		}
		return nil
	})
	if err != nil {
		t.Fatalf("walk %s: %v", root, err)
	}
	if len(offenders) > 0 {
		t.Fatalf("internal/session is no longer dark: production caller(s) %v import it. "+
			"P31-06 must not be enabled before P31-07 ships (P31-03 §10.1): relayed agents "+
			"would stop registering because relay_ws.go:451 cannot decrypt a per-agent key.",
			offenders)
	}
	t.Logf("dark: no production file imports %s", p3106SelfImport)
}

// TestP3106NoNegotiationFlagRegistered pins the second half of the boundary:
// this unit ships no --agent-sec / --uplink-sec / --route-verify flag, because
// arming capability negotiation and route verification are P31-07..P31-09. The
// check is by flag REGISTRATION (flag.String/flag.Bool), not by mention, so
// documentation and comments about the future flags do not trip it.
func TestP3106NoNegotiationFlagRegistered(t *testing.T) {
	root := moduleRoot(t)
	var hits []string
	for _, rel := range []string{
		filepath.Join("cmd", "probe-server", "main.go"),
		filepath.Join("cmd", "probe-client", "main.go"),
		filepath.Join("cmd", "probe", "main.go"),
	} {
		path := filepath.Join(root, rel)
		body, err := os.ReadFile(path)
		if err != nil {
			continue // entrypoint absent is not this test's business
		}
		for _, needle := range []string{
			`flag.String("agent-sec"`, `flag.Bool("agent-sec"`,
			`flag.String("uplink-sec"`, `flag.Bool("uplink-sec"`,
			`flag.String("route-verify"`, `flag.Bool("route-verify"`,
		} {
			if strings.Contains(string(body), needle) {
				hits = append(hits, rel+": "+needle)
			}
		}
	}
	if len(hits) > 0 {
		t.Fatalf("a sec-negotiation flag was registered in this unit: %v — that is P31-07/P31-09's arming, not P31-06's", hits)
	}
}
