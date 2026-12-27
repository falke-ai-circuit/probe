package main

// P32-07 — the probe-client half of the failover_revocation gate: the knob
// decodes from the config schema, an unknown value is a named load error, and
// the binary exits 1 naming the value before any dial.

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/falke-ai-circuit/probe/internal/agent"
)

// TestP3207_ProbeClient_FailoverRevocationFieldDecodes: the ConfigFile schema
// carries failover_revocation, valid values resolve, an unknown value errors
// with the value named.
func TestP3207_ProbeClient_FailoverRevocationFieldDecodes(t *testing.T) {
	var fcfg ConfigFile
	if err := json.Unmarshal([]byte(`{"server":"ws://127.0.0.1:1/ws","token":"t","failover_revocation":"strict"}`), &fcfg); err != nil {
		t.Fatalf("decode config: %v", err)
	}
	if fcfg.FailoverRevocation != "strict" {
		t.Fatalf("FailoverRevocation = %q, want strict", fcfg.FailoverRevocation)
	}
	if got, err := agent.ResolveFailoverRevocation(fcfg.FailoverRevocation); err != nil || got != "strict" {
		t.Fatalf("ResolveFailoverRevocation(strict) = %q, %v", got, err)
	}
	var bad ConfigFile
	if err := json.Unmarshal([]byte(`{"server":"ws://127.0.0.1:1/ws","token":"t","failover_revocation":"loose"}`), &bad); err != nil {
		t.Fatalf("decode bad config: %v", err)
	}
	if _, err := agent.ResolveFailoverRevocation(bad.FailoverRevocation); err == nil {
		t.Fatal("failover_revocation=loose resolved, want a named error")
	} else if !strings.Contains(err.Error(), `"loose"`) {
		t.Fatalf("error %q does not name the offending value", err.Error())
	}
}

// TestP3207_ProbeClient_UnknownFailoverRevocationExits1: the binary exits 1 with
// the value named, before any dial, when the config carries an unknown value.
func TestP3207_ProbeClient_UnknownFailoverRevocationExits1(t *testing.T) {
	binPath := filepath.Join(t.TempDir(), "probe-client")
	build := exec.Command("go", "build", "-o", binPath, ".")
	if out, err := build.CombinedOutput(); err != nil {
		t.Skipf("failed to build probe-client binary: %v\n%s", err, out)
	}
	cfgPath := filepath.Join(t.TempDir(), "p3207.json")
	cfg := `{"server":"ws://127.0.0.1:1/ws","token":"t","name":"p3207-client","failover_revocation":"loose"}`
	if err := os.WriteFile(cfgPath, []byte(cfg), 0600); err != nil {
		t.Fatalf("write config: %v", err)
	}
	cmd := exec.Command(binPath, "--config", cfgPath)
	var stdout, stderr strings.Builder
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	err := cmd.Run()
	code := 0
	if err != nil {
		exitErr, ok := err.(*exec.ExitError)
		if !ok {
			t.Fatalf("run probe-client: %v", err)
		}
		code = exitErr.ExitCode()
	}
	if code != 1 {
		t.Fatalf("probe-client with failover_revocation=loose exited %d, want 1\nstdout: %s\nstderr: %s",
			code, stdout.String(), stderr.String())
	}
	if !strings.Contains(stderr.String(), `"loose"`) {
		t.Fatalf("stderr does not name the offending value:\n%s", stderr.String())
	}
	if !strings.Contains(stderr.String(), "degraded") || !strings.Contains(stderr.String(), "strict") {
		t.Fatalf("stderr does not name the valid values:\n%s", stderr.String())
	}
	t.Logf("exit 1 with named value: %s", strings.TrimSpace(stderr.String()))
}
