package main

// P32-07 — the `probe connect` / unified-config half of the failover_revocation
// gate: the knob decodes from the config schemas, an unknown value is a load
// error naming the value, and the binary exits 1 before any dial.

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// TestP3207_ProbeConnect_UnknownFailoverRevocationExits1: a config carrying an
// unknown failover_revocation value exits 1 with the value named, before any
// dial is attempted.
func TestP3207_ProbeConnect_UnknownFailoverRevocationExits1(t *testing.T) {
	bin := buildProbe(t)
	cfgPath := filepath.Join(t.TempDir(), "p3207.json")
	cfg := `{"server":"ws://127.0.0.1:1/ws","token":"t","name":"p3207-probe","failover_revocation":"loose"}`
	if err := os.WriteFile(cfgPath, []byte(cfg), 0600); err != nil {
		t.Fatalf("write config: %v", err)
	}
	_, stderr, code := runProbe(t, bin, "connect", "--config", cfgPath)
	if code != 1 {
		t.Fatalf("probe connect with failover_revocation=loose exited %d, want 1\nstderr: %s", code, stderr)
	}
	if !strings.Contains(stderr, `"loose"`) {
		t.Fatalf("stderr does not name the offending value:\n%s", stderr)
	}
	if !strings.Contains(stderr, "degraded") || !strings.Contains(stderr, "strict") {
		t.Fatalf("stderr does not name the valid values:\n%s", stderr)
	}
	t.Logf("exit 1 with named value: %s", strings.TrimSpace(stderr))
}

// TestP3207_ProbeConnect_UnifiedConfigFailoverRevocationIsLoadError: the
// supervisor's unified config schema decodes failover_revocation and refuses an
// unknown value at load, naming it.
func TestP3207_ProbeConnect_UnifiedConfigFailoverRevocationIsLoadError(t *testing.T) {
	dir := t.TempDir()
	cfgPath := filepath.Join(dir, "unified.json")
	cfg := `{
		"version": 1,
		"client": {"server": "ws://127.0.0.1:1/ws", "token": "t", "name": "p3207-uc", "failover_revocation": "loose"}
	}`
	if err := os.WriteFile(cfgPath, []byte(cfg), 0600); err != nil {
		t.Fatalf("write config: %v", err)
	}
	if _, err := LoadConfig(cfgPath); err == nil {
		t.Fatal("LoadConfig accepted failover_revocation=loose, want a named load error")
	} else if !strings.Contains(err.Error(), `"loose"`) {
		t.Fatalf("load error %q does not name the offending value", err.Error())
	}
	// A valid value decodes and rides ToAgentConfig.
	cfgPath2 := filepath.Join(dir, "unified-ok.json")
	cfg2 := `{
		"version": 1,
		"client": {"server": "ws://127.0.0.1:1/ws", "token": "t", "name": "p3207-uc", "failover_revocation": "strict"}
	}`
	if err := os.WriteFile(cfgPath2, []byte(cfg2), 0600); err != nil {
		t.Fatalf("write config: %v", err)
	}
	uc, err := LoadConfig(cfgPath2)
	if err != nil {
		t.Fatalf("LoadConfig with failover_revocation=strict: %v", err)
	}
	if uc.Client == nil || uc.Client.FailoverRevocation != "strict" {
		t.Fatalf("unified config decoded failover_revocation=%v, want strict", uc.Client)
	}
	ac := uc.ToAgentConfig()
	if ac.FailoverRevocation != "strict" {
		t.Fatalf("ToAgentConfig FailoverRevocation = %q, want strict", ac.FailoverRevocation)
	}
}
