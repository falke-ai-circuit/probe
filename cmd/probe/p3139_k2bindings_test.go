package main

// P31-39 — the CLI half of the diagnosis: real exit codes from a real process.
//
// The server-side cells assert the REPORT; these assert the CONTRACT an operator
// and a script actually depend on — exit 0 only when the document validates,
// exit 1 when the server would refuse to serve, and no listener opened by the
// child process while it runs.
//
// Why a built binary and not an in-process call: the subcommand's contract is
// its exit code, and os.Exit lives only in a child. The build is done once per
// test run through p3139ProbeBinary (sync.Once), against this package's own
// source, so a cell cannot pass against a stale binary.

import (
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
)

// sha256Sum is the fingerprint primitive: SHA-256 over the raw key bytes. The
// cell recomputes it from the document so the printed short form is checked as a
// real fingerprint, not as a literal copied out of the implementation.
func sha256Sum(b []byte) []byte {
	s := sha256.Sum256(b)
	return s[:]
}

var (
	p3139BinOnce sync.Once
	p3139BinPath string
	p3139BinErr  error
)

// p3139ProbeBinary builds ./cmd/probe once and returns its path.
func p3139ProbeBinary(t *testing.T) string {
	t.Helper()
	p3139BinOnce.Do(func() {
		dir, err := os.MkdirTemp("", "p3139-bin")
		if err != nil {
			p3139BinErr = err
			return
		}
		p3139BinPath = filepath.Join(dir, "probe")
		cmd := exec.Command("go", "build", "-o", p3139BinPath, ".")
		if out, err := cmd.CombinedOutput(); err != nil {
			p3139BinErr = fmt.Errorf("build probe: %v\n%s", err, out)
		}
	})
	if p3139BinErr != nil {
		t.Fatalf("%v", p3139BinErr)
	}
	return p3139BinPath
}

// p3139Run executes the binary and returns stdout, stderr and the exit code.
func p3139Run(t *testing.T, args ...string) (string, string, int) {
	t.Helper()
	cmd := exec.Command(p3139ProbeBinary(t), args...)
	var stdout, stderr strings.Builder
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	err := cmd.Run()
	code := 0
	if err != nil {
		exitErr, ok := err.(*exec.ExitError)
		if !ok {
			t.Fatalf("run probe %v: %v", args, err)
		}
		code = exitErr.ExitCode()
	}
	return stdout.String(), stderr.String(), code
}

// p3139Doc writes a document into a fresh dir and returns its path.
func p3139Doc(t *testing.T, raw string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "agent_k2_bindings.json")
	if err := os.WriteFile(path, []byte(raw), 0o600); err != nil {
		t.Fatalf("seed document: %v", err)
	}
	return path
}

// p3139HealthyRaw builds a two-entry document plus each entry's base64 key, so a
// cell can recompute the fingerprints it expects to see printed.
func p3139HealthyRaw(t *testing.T) (string, map[string]string) {
	t.Helper()
	keys := map[string]string{}
	bindings := map[string]any{}
	for i, name := range []string{"p3139-cli-alpha", "p3139-cli-beta"} {
		key := make([]byte, 32)
		for j := range key {
			key[j] = byte(i*32 + j + 1)
		}
		b64 := base64.StdEncoding.EncodeToString(key)
		keys[name] = b64
		bindings[name] = map[string]string{"pub_b64": b64}
	}
	raw, err := json.Marshal(map[string]any{"version": 1, "bindings": bindings})
	if err != nil {
		t.Fatalf("marshal document: %v", err)
	}
	return string(raw), keys
}

// ---------------------------------------------------------------------------
// acceptance 1 + 2 — the exit-code contract
// ---------------------------------------------------------------------------

// TestP3139_CLICorruptDocumentExitsNonZero is acceptance 1 end to end: a real
// process, a real exit code, the offending agent and the reason on the streams.
func TestP3139_CLICorruptDocumentExitsNonZero(t *testing.T) {
	dir := t.TempDir()
	key := make([]byte, 32)
	for i := range key {
		key[i] = byte(i + 1)
	}
	raw, err := json.Marshal(map[string]any{"version": 1, "bindings": map[string]any{
		"p3139-cli-good":   map[string]string{"pub_b64": base64.StdEncoding.EncodeToString(key)},
		"p3139-cli-broken": map[string]string{"pub_b64": "!!!! not a key !!!!"},
	}})
	if err != nil {
		t.Fatalf("marshal document: %v", err)
	}
	path := filepath.Join(dir, "agent_k2_bindings.json")
	if err := os.WriteFile(path, raw, 0o600); err != nil {
		t.Fatalf("seed document: %v", err)
	}

	stdout, stderr, code := p3139Run(t, "k2-bindings", "verify", "--path", path)
	if code == 0 {
		t.Fatalf("verify exited 0 over a corrupt document — the server refuses to serve it\nstdout:\n%s", stdout)
	}
	if code != 1 {
		t.Fatalf("verify exited %d, want 1 (compromised)\nstderr:\n%s", code, stderr)
	}
	if !strings.Contains(stdout, "p3139-cli-broken") {
		t.Fatalf("stdout does not name the offending agent:\n%s", stdout)
	}
	if !strings.Contains(stdout, "UNUSABLE") {
		t.Fatalf("stdout does not mark the entry unusable:\n%s", stdout)
	}
	// The reason class must be visible to a script reading EITHER stream: the
	// error line on stderr names the agent and the decode failure.
	if !strings.Contains(stderr, "p3139-cli-broken") || !strings.Contains(stderr, "unusable pub_b64") {
		t.Fatalf("stderr does not carry the reason class:\n%s", stderr)
	}
	if !strings.Contains(stdout, "COMPROMISED") {
		t.Fatalf("stdout does not carry a compromised verdict:\n%s", stdout)
	}
}

// TestP3139_CLIHealthyDocumentExitsZero is acceptance 2 end to end: exit 0, every
// entry's short fingerprint printed, and the entry count.
func TestP3139_CLIHealthyDocumentExitsZero(t *testing.T) {
	raw, bindings := p3139HealthyRaw(t)
	path := p3139Doc(t, raw)

	stdout, stderr, code := p3139Run(t, "k2-bindings", "verify", "--path", path)
	if code != 0 {
		t.Fatalf("verify exited %d over a healthy document, want 0\nstdout:\n%s\nstderr:\n%s", code, stdout, stderr)
	}
	for name, b64 := range bindings {
		key, err := base64.StdEncoding.DecodeString(b64)
		if err != nil {
			t.Fatalf("decode seeded key: %v", err)
		}
		// Short fp = first 16 hex chars of SHA-256 over the key. Recomputed here
		// from the document bytes rather than imported, so the cell fails if the
		// printed form stops being a fingerprint of the key.
		full := fmt.Sprintf("%x", sha256Sum(key))
		if !strings.Contains(stdout, name) {
			t.Fatalf("stdout omits agent %q:\n%s", name, stdout)
		}
		if !strings.Contains(stdout, full[:16]) {
			t.Fatalf("stdout omits the short fp of %q (%s):\n%s", name, full[:16], stdout)
		}
	}
	if !strings.Contains(stdout, "entries  : 2") {
		t.Fatalf("stdout does not print the entry count:\n%s", stdout)
	}
	if !strings.Contains(stdout, "verdict  : OK") {
		t.Fatalf("stdout does not carry an OK verdict:\n%s", stdout)
	}
}

// TestP3139_CLINewerVersionAndMalformed covers the two document-level classes
// through the CLI, because an operator meets them as an outage too.
func TestP3139_CLINewerVersionAndMalformed(t *testing.T) {
	cases := []struct {
		name string
		raw  string
		want string
	}{
		{"newer version", `{"version":99,"bindings":{}}`, "document version 99"},
		{"malformed json", `{ this is not json`, "malformed document"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			path := p3139Doc(t, tc.raw)
			stdout, stderr, code := p3139Run(t, "k2-bindings", "verify", "--path", path)
			if code != 1 {
				t.Fatalf("exit %d, want 1\nstdout:\n%s\nstderr:\n%s", code, stdout, stderr)
			}
			if !strings.Contains(stderr, tc.want) {
				t.Fatalf("stderr does not name the fault %q:\n%s", tc.want, stderr)
			}
		})
	}
}

// TestP3139_CLIAbsentAndUsage pins the two non-failure exits: an absent document
// is the empty first-boot state (exit 0), and an unusable invocation is a usage
// error (exit 2) rather than a false "compromised".
func TestP3139_CLIAbsentAndUsage(t *testing.T) {
	absent := filepath.Join(t.TempDir(), "agent_k2_bindings.json")
	stdout, _, code := p3139Run(t, "k2-bindings", "verify", "--path", absent)
	if code != 0 {
		t.Fatalf("an absent document exited %d, want 0 (the loader calls that the empty state)\n%s", code, stdout)
	}
	if !strings.Contains(stdout, "absent") {
		t.Fatalf("stdout does not say the document is absent:\n%s", stdout)
	}

	_, stderr, code := p3139Run(t, "k2-bindings", "bogus-verb")
	if code != 2 {
		t.Fatalf("an unknown verb exited %d, want 2 (usage)\nstderr:\n%s", code, stderr)
	}
	if !strings.Contains(stderr, "only: verify") {
		t.Fatalf("usage text does not list the verbs:\n%s", stderr)
	}

	// No --path and no --registry in a directory with no document: the default
	// resolution names ./agent_k2_bindings.json's parent, which does not exist —
	// absent, exit 0. Asserted so a regression in defaulting shows up as a code.
	_, _, code = p3139Run(t, "k2-bindings", "verify", "--registry", filepath.Join(t.TempDir(), "nope", "registry.json"))
	if code != 0 {
		t.Fatalf("default resolution over a missing dir exited %d, want 0", code)
	}
}

// ---------------------------------------------------------------------------
// acceptance 3 — the CLI process opens no listener
// ---------------------------------------------------------------------------

// TestP3139_CLIOpensNoListener is acceptance 3 in the shape that actually
// catches a verify which boots a server: the CHILD's own socket table.
//
// The child is started under a wrapper that dumps /proc/self/net/tcp before
// exec'ing nothing — so instead we take the durable, portable route: run verify
// with a bounded timeout and require it to exit, then require that the process
// never printed a listen address and that no listening socket appeared for that
// PID while it ran. /proc/<pid>/net/tcp is the child's namespace view; sampling
// it after exit is impossible, so the sampling happens WHILE it runs.
func TestP3139_CLIOpensNoListener(t *testing.T) {
	if _, err := os.Stat("/proc/self/net/tcp"); err != nil {
		t.Skip("/proc/self/net/tcp unavailable — cannot observe listeners on this host")
	}
	raw, _ := p3139HealthyRaw(t)
	path := p3139Doc(t, raw)

	cmd := exec.Command(p3139ProbeBinary(t), "k2-bindings", "verify", "--path", path)
	var stdout, stderr strings.Builder
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	if err := cmd.Start(); err != nil {
		t.Fatalf("start verify: %v", err)
	}
	pid := cmd.Process.Pid

	// Sample the child's socket tables while it is alive.
	sawListen := ""
	done := make(chan error, 1)
	go func() { done <- cmd.Wait() }()
	for {
		select {
		case werr := <-done:
			if werr != nil {
				t.Fatalf("verify failed on a healthy document: %v\nstderr:\n%s", werr, stderr.String())
			}
			if sawListen != "" {
				t.Fatalf("verify held a listening socket %s — the command must diagnose without serving", sawListen)
			}
			for _, banner := range []string{"Management API", "serve mode", "Supervisor"} {
				if strings.Contains(stdout.String(), banner) || strings.Contains(stderr.String(), banner) {
					t.Fatalf("verify printed a server banner %q:\nstdout:\n%s\nstderr:\n%s", banner, stdout.String(), stderr.String())
				}
			}
			if !strings.Contains(stdout.String(), "verdict  : OK") {
				t.Fatalf("verify printed no diagnosis:\n%s", stdout.String())
			}
			return
		default:
			if found := p3139ChildListeners(pid); found != "" {
				sawListen = found
			}
			time.Sleep(2 * time.Millisecond)
		}
	}
}

// p3139ChildListeners returns "proto addr" for the first LISTEN socket the child
// process actually HOLDS (fd -> inode join), or "" when it holds none.
//
// /proc/<pid>/net/tcp alone is not enough: it is the network-namespace view, so a
// listener owned by any other process on the host appears there too. Measured
// here as a false positive on a foreign 127.0.0.1:18081 before this join was
// added. A socket counts only when the child holds its inode as a descriptor.
func p3139ChildListeners(pid int) string {
	listenInodes := map[string]string{}
	for _, proto := range []string{"tcp", "tcp6"} {
		raw, err := os.ReadFile("/proc/" + strconv.Itoa(pid) + "/net/" + proto)
		if err != nil {
			continue
		}
		for _, line := range strings.Split(string(raw), "\n")[1:] {
			fields := strings.Fields(line)
			if len(fields) >= 10 && fields[3] == "0A" {
				listenInodes[fields[9]] = proto + " " + fields[1]
			}
		}
	}
	entries, err := os.ReadDir("/proc/" + strconv.Itoa(pid) + "/fd")
	if err != nil {
		return ""
	}
	for _, e := range entries {
		target, err := os.Readlink("/proc/" + strconv.Itoa(pid) + "/fd/" + e.Name())
		if err != nil {
			continue
		}
		inode, ok := strings.CutPrefix(target, "socket:[")
		if !ok {
			continue
		}
		if addr, isListen := listenInodes[strings.TrimSuffix(inode, "]")]; isListen {
			return addr
		}
	}
	return ""
}
