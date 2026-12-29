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

// P33-07FH — F2 re-gate fix: the supervisor connect payload must carry
// client.ca_pem and the connect factory must put it on agent.Config.CAPEM.
// Drives the real payload builder + the factory decode/agent.Config builder
// (the path StartMode("connect", payload) runs), not ToAgentConfig alone.
func TestP33_07FH_SupervisorConnectPayloadCarriesCAPEM(t *testing.T) {
	const pemText = "-----BEGIN CERTIFICATE-----\nMIIBsupcapem\n-----END CERTIFICATE-----\n"
	uc := &UnifiedConfig{Client: &ClientConfig{
		Server:      "wss://127.0.0.1:17743/ws",
		Token:       "t",
		Name:        "supcapem",
		Mode:        "silent",
		Permissions: "full",
		CAPEM:       pemText,
	}}

	cfgJSON, err := json.Marshal(connectPayloadFromClient(uc.Client, ""))
	if err != nil {
		t.Fatalf("marshal connect payload: %v", err)
	}
	var payload map[string]interface{}
	if err := json.Unmarshal(cfgJSON, &payload); err != nil {
		t.Fatalf("unmarshal payload for inspection: %v", err)
	}
	if got, _ := payload["ca_pem"].(string); got != pemText {
		t.Fatalf("supervisor connect payload ca_pem = %q, want the client.ca_pem text (payload dropped it)", got)
	}

	ac, err := buildConnectAgentConfig(cfgJSON)
	if err != nil {
		t.Fatalf("connect factory decode failed: %v", err)
	}
	if string(ac.CAPEM) != pemText {
		t.Fatalf("connect factory agent.Config.CAPEM = %q, want the payload ca_pem text", string(ac.CAPEM))
	}
	if ac.URL != "wss://127.0.0.1:17743/ws" {
		t.Fatalf("connect factory URL = %q", ac.URL)
	}
	if ac.Name != "supcapem" {
		t.Fatalf("connect factory Name = %q", ac.Name)
	}
}

// Sanity: the ConnectMode the factory returns is built from that config (the
// factory closure calls buildConnectAgentConfig then NewConnectMode).
func TestP33_07FH_ConnectFactoryUsesPayloadCAPEM(t *testing.T) {
	const pemText = "-----BEGIN CERTIFICATE-----\nMIIBfactory\n-----END CERTIFICATE-----\n"
	mgr := modes.NewManager("127.0.0.1:0")
	registerFactories(mgr)
	payload, _ := json.Marshal(connectPayloadFromClient(&ClientConfig{
		Server: "wss://127.0.0.1:1/ws", Token: "t", Name: "p3307fh", CAPEM: pemText,
	}, ""))
	if err := mgr.StartMode("connect", payload); err != nil {
		t.Fatalf("StartMode(connect) with ca_pem: %v", err)
	}
	_ = mgr.StopMode("connect")
}
