package main

// P33-07F — F1+F2 cells for the supervisor/unified path:
//   F1: the supervisor serve-factory default and the default serve config
//       (no [server] section) carry the tailnet-only allowed_cidr, never
//       the filter-off 0.0.0.0/0; an explicit value is preserved.
//   F2: client.ca_pem in the unified config reaches agent.Config.CAPEM.

import (
	"encoding/json"
	"testing"

	"github.com/falke-ai-circuit/probe/internal/modes"
)

func TestP33_07F_SupervisorCIDRDefault(t *testing.T) {
	t.Run("serve_factory_default_is_tailnet_only", func(t *testing.T) {
		var opts modes.ServerOptions
		applyServeFactoryDefaults(&opts)
		if opts.AllowedCIDR != "100.64.0.0/10" {
			t.Fatalf("serve factory allowed_cidr default = %q, want %q (IP filter must not default off)", opts.AllowedCIDR, "100.64.0.0/10")
		}
	})

	t.Run("supervisor_default_serve_config_is_tailnet_only", func(t *testing.T) {
		cfg := defaultSupervisorServeConfig()
		if got := cfg["allowed_cidr"]; got != "100.64.0.0/10" {
			t.Fatalf("supervisor default serve allowed_cidr = %v, want 100.64.0.0/10", got)
		}
	})

	t.Run("explicit_escape_hatch_preserved", func(t *testing.T) {
		opts := modes.ServerOptions{AllowedCIDR: "0.0.0.0/0"}
		applyServeFactoryDefaults(&opts)
		if opts.AllowedCIDR != "0.0.0.0/0" {
			t.Fatalf("explicit operator allowed_cidr was rewritten to %q", opts.AllowedCIDR)
		}
	})
}

func TestP33_07F_ClientCAPEMReachesAgentConfig(t *testing.T) {
	const pemText = "-----BEGIN CERTIFICATE-----\nMIIBfakefakefake\n-----END CERTIFICATE-----\n"
	raw, err := json.Marshal(map[string]interface{}{
		"client": map[string]interface{}{
			"server": "wss://127.0.0.1:17743/ws",
			"token":  "t",
			"name":   "p3307f-agent",
			"cert":   "/old/path/ca.pem",
			"ca_pem": pemText,
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	var uc UnifiedConfig
	if err := json.Unmarshal(raw, &uc); err != nil {
		t.Fatalf("unified config with client.ca_pem failed to unmarshal: %v", err)
	}
	if uc.Client == nil {
		t.Fatal("client section missing after unmarshal")
	}
	cfg := uc.ToAgentConfig()
	if string(cfg.CAPEM) != pemText {
		t.Fatalf("agent.Config.CAPEM = %q, want the client.ca_pem text", string(cfg.CAPEM))
	}
	if cfg.CertPath != "/old/path/ca.pem" {
		t.Fatalf("agent.Config.CertPath = %q, want the cert path form preserved", cfg.CertPath)
	}
}
