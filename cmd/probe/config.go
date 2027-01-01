package main

import (
	"encoding/base64"
	"encoding/json"
	"fmt"
	"os"
	"strings"
	"time"

	"github.com/falke-ai-circuit/probe/internal/agent"
	"github.com/falke-ai-circuit/probe/internal/platform"
	"github.com/falke-ai-circuit/probe/internal/relay"
	"github.com/falke-ai-circuit/probe/internal/version"
)

// UnifiedConfig is the Phase 4 config format with optional sections for
// server, client, and relay. It supports backward compatibility with the
// flat config format ({"server":"...","token":"...","name":"..."}).
type UnifiedConfig struct {
	Name  string `json:"name"`
	Token string `json:"token"`

	Server *ServerConfig `json:"server,omitempty"`
	Client *ClientConfig `json:"client,omitempty"`
	Relay  *RelayConfig  `json:"relay,omitempty"`

	// Management API listen address (default :9700)
	MgmtAddr string `json:"mgmt_addr,omitempty"`
}

// ServerConfig holds settings for serve mode.
type ServerConfig struct {
	Addr           string  `json:"addr"`
	AdminPassword  string  `json:"admin_password"`
	AllowedCIDR    string  `json:"allowed_cidr"`
	RateLimit      float64 `json:"rate_limit"`
	RateBurst      int     `json:"rate_burst"`
	MaxConcurrent  int     `json:"max_concurrent"`
	RegistryPath   string  `json:"registry_path"`
	EnrollmentPath string  `json:"enrollment_path"`
	OperatorPath   string  `json:"operator_path"`
	CertFile       string  `json:"cert_file"`
	KeyFile        string  `json:"key_file"`
	VTAPIKey       string  `json:"vt_api_key"`
	Proxy          string  `json:"proxy"`
	// P19-01: pointer so "e2e_enabled": false is honoured verbatim; absent
	// resolves to default-on in applyDefaults.
	E2EEnabled *bool `json:"e2e_enabled,omitempty"`
	// P43-01 D-4: auto-resume interrupted(agent_disconnect) transfers on agent
	// reconnect. Default off; operator /resume is the normal verb.
	AutoResumeTransfers bool `json:"auto_resume_transfers,omitempty"`
}

// ClientConfig holds settings for connect mode.
type ClientConfig struct {
	Server      string `json:"server"`
	Token       string `json:"token"`
	Name        string `json:"name"`
	Mode        string `json:"mode"`
	Permissions string `json:"permissions"`
	Listen      string `json:"listen"`
	MaxRetries  int    `json:"maxRetries"`
	BackoffMin  string `json:"backoffMin"`
	BackoffMax  string `json:"backoffMax"`
	TokenFile   string `json:"tokenFile"`
	Cert        string `json:"cert"`
	// P33-07F F2: ca_pem (PEM text of the server CA, never a key) — same tag
	// as cmd/probe-client/main.go:154 and cmd/probe/connect.go:47. ca_pem is
	// tried first by protocol.tlsConfigFor; cert stays the path form.
	CAPEM        string   `json:"ca_pem,omitempty"`
	ClientCert   string   `json:"clientCert"`
	ClientKey    string   `json:"clientKey"`
	CertFile     string   `json:"certFile"`
	KeyFile      string   `json:"keyFile"`
	SandboxDir   string   `json:"sandbox_dir"`
	Capabilities []string `json:"capabilities"`
	// P33-19: this connect agent runs on the same host as a probe server
	// (`probe serve`); reported in agent_info so topology paints the node
	// with the server glyph. Supervisor auto-start sets it when a serve
	// mode is started from the same config.
	ServerRole bool `json:"server_role,omitempty"`
	// P19-01: pointer so an explicit "e2e_enabled": false is honoured verbatim; absent
	// resolves to default-on in applyDefaults.
	E2EEnabled *bool `json:"e2e_enabled,omitempty"`
	// P32-07: failover_revocation on the unified schema too
	// schema `probe supervisor --config` consumes). Same contract as the
	// flat client schemas: "" / "degraded" (default) or "strict";
	// validated at load by agent.ResolveFailoverRevocation.
	FailoverRevocation string `json:"failover_revocation,omitempty"`
}

// resolveE2EEnabled is the single P19-01 default-on resolver: an explicit
// pointer value wins verbatim, an absent field takes the default (true).
func resolveE2EEnabled(def bool, p *bool) bool {
	if p != nil {
		return *p
	}
	return def
}

// RelayUpstreams is the relay's ordered upstream candidate list. The config
// accepts both forms under the same `upstream` key — the legacy single string
// and an ordered array — and normalises both to one list, so an operator
// upgrading the binary keeps their existing config unchanged (P21-09).
type RelayUpstreams []string

// UnmarshalJSON accepts "ws://a" or ["ws://a","ws://b"].
func (u *RelayUpstreams) UnmarshalJSON(b []byte) error {
	var one string
	if err := json.Unmarshal(b, &one); err == nil {
		*u = RelayUpstreams{one}
		return nil
	}
	var many []string
	if err := json.Unmarshal(b, &many); err != nil {
		return fmt.Errorf("upstream must be a string or an array of strings: %w", err)
	}
	*u = RelayUpstreams(many)
	return nil
}

// RelayConfig holds settings for relay mode.
type RelayConfig struct {
	Listen      string         `json:"listen"`
	Upstream    RelayUpstreams `json:"upstream"`
	Token       string         `json:"token"`
	AgentTokens string         `json:"agent_tokens"`
	CertFile    string         `json:"cert_file"`
	KeyFile     string         `json:"key_file"`
	// P19-01: explicit opt-out mirroring --allow-any-downstream — required
	// for a relay config that listens downstream with empty agent_tokens.
	AllowAnyDownstream bool   `json:"allow_any_downstream,omitempty"`
	UpstreamCAFile     string `json:"upstream_ca_file,omitempty"`
	UpstreamClientCert string `json:"upstream_client_cert,omitempty"`
	UpstreamClientKey  string `json:"upstream_client_key,omitempty"`
}

// LoadConfig reads a JSON config file and returns a UnifiedConfig.
// It supports both the new structured format (with server/client/relay
// sections) and the legacy flat format ({"server":"...","token":"..."}).
func LoadConfig(path string) (*UnifiedConfig, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("read config: %w", err)
	}
	return ParseConfig(data)
}

// ParseConfig parses JSON config bytes into a UnifiedConfig.
// Handles both structured and legacy flat formats.
func ParseConfig(data []byte) (*UnifiedConfig, error) {
	// First, unmarshal into a raw map to detect the format
	var raw map[string]json.RawMessage
	if err := json.Unmarshal(data, &raw); err != nil {
		return nil, fmt.Errorf("parse config: %w", err)
	}

	// Detect format: if "server" field is a string, it's legacy flat format
	// If "server" is an object (or absent), it's the new structured format
	if serverRaw, hasServer := raw["server"]; hasServer {
		// Check if "server" is a string (legacy) or object (new)
		var serverStr string
		if err := json.Unmarshal(serverRaw, &serverStr); err == nil {
			// "server" is a string → legacy flat format
			var flat ConfigFile
			if err := json.Unmarshal(data, &flat); err != nil {
				return nil, fmt.Errorf("parse config (legacy): %w", err)
			}
			uc := flatToUnified(flat)
			uc.applyDefaults()
			if err := validateFailoverRevocation(uc); err != nil {
				return nil, err
			}
			return uc, nil
		}
	}

	// Structured format (or no server field at all)
	var uc UnifiedConfig
	if err := json.Unmarshal(data, &uc); err != nil {
		return nil, fmt.Errorf("parse config: %w", err)
	}

	// If no sections are populated but we have raw fields, try legacy
	if uc.Server == nil && uc.Client == nil && uc.Relay == nil {
		// Check for legacy fields: token, name, mode at top level
		var flat ConfigFile
		if err := json.Unmarshal(data, &flat); err == nil {
			if flat.Token != "" || flat.Name != "" || flat.Mode != "" {
				uc = *flatToUnified(flat)
			}
		}
	}

	uc.applyDefaults()
	if err := validateFailoverRevocation(&uc); err != nil {
		return nil, err
	}
	return &uc, nil
}

// validateFailoverRevocation validates the unified schema's failover_revocation
// at load (P32-07 §4.3): an unknown value is a load error naming the value, so
// `probe supervisor --config` exits 1 before any mode is started.
func validateFailoverRevocation(uc *UnifiedConfig) error {
	if uc == nil || uc.Client == nil {
		return nil
	}
	_, err := agent.ResolveFailoverRevocation(uc.Client.FailoverRevocation)
	return err
}

// flatToUnified converts a legacy ConfigFile to a UnifiedConfig.
func flatToUnified(flat ConfigFile) *UnifiedConfig {
	uc := &UnifiedConfig{
		Name:  flat.Name,
		Token: flat.Token,
	}

	if flat.Server != "" || flat.Listen != "" {
		uc.Client = &ClientConfig{
			Server:       flat.Server,
			Token:        flat.Token,
			Name:         flat.Name,
			Mode:         flat.Mode,
			Permissions:  flat.Permissions,
			Listen:       flat.Listen,
			MaxRetries:   flat.MaxRetries,
			BackoffMin:   flat.BackoffMin,
			BackoffMax:   flat.BackoffMax,
			TokenFile:    flat.TokenFile,
			Cert:         flat.Cert,
			ClientCert:   flat.ClientCert,
			ClientKey:    flat.ClientKey,
			CertFile:     flat.CertFile,
			KeyFile:      flat.KeyFile,
			SandboxDir:   flat.SandboxDir,
			Capabilities: flat.Capabilities,
			// P32-07: the knob rides the legacy flat schema too.
			FailoverRevocation: flat.FailoverRevocation,
		}
	}

	return uc
}

// applyDefaults fills in default values for missing fields.
func (uc *UnifiedConfig) applyDefaults() {
	if uc.MgmtAddr == "" {
		uc.MgmtAddr = ":9700"
	}

	if uc.Client != nil {
		if uc.Client.Mode == "" {
			uc.Client.Mode = "silent"
		}
		if uc.Client.Name == "" {
			uc.Client.Name = uc.Name
		}
		if uc.Client.Name == "" {
			uc.Client.Name = platform.DefaultAgentName()
		}
		if uc.Client.Permissions == "" {
			uc.Client.Permissions = "full"
		}
		// Ensure a default capability set is advertised when the config omits
		// the capabilities list — otherwise the agent registers with null
		// capabilities and the UI's capability management is empty (audit F6).
		// "update" belongs here: the server refuses agent_update for a node
		// that does not advertise it, so omitting it from the default makes a
		// stock agent un-updatable (P12-04 F1). Keep in step with
		// internal/agent/capabilities_elevation.go defaultCapabilities.
		if len(uc.Client.Capabilities) == 0 {
			uc.Client.Capabilities = []string{"exec", "filesystem", "process", "tunnel", "mitm", "debug", "capture", "input", "clipboard", "update"}
		}
		// Ensure WebSocket URL includes /ws path
		if uc.Client.Server != "" && !strings.Contains(uc.Client.Server, "/ws") {
			uc.Client.Server = strings.TrimRight(uc.Client.Server, "/") + "/ws"
		}
	}

	if uc.Server != nil {
		if uc.Server.Addr == "" {
			uc.Server.Addr = "localhost:7700"
		}
		if uc.Server.RateLimit == 0 {
			uc.Server.RateLimit = 10.0
		}
		if uc.Server.RateBurst == 0 {
			uc.Server.RateBurst = 20
		}
		if uc.Server.MaxConcurrent == 0 {
			uc.Server.MaxConcurrent = 5
		}
		if uc.Server.RegistryPath == "" {
			uc.Server.RegistryPath = "/tmp/probe-registry.json"
		}
		if uc.Server.AllowedCIDR == "" {
			// P33-06B (design §5.2 / P33-06G N1): the supervisor/unified-config
			// default must match the two entrypoint code defaults — tailnet
			// only. The dropped 10.10.10.0/24 and 172.16.0.0/12 admitted the
			// host's SNAT address and the Docker bridge ranges.
			uc.Server.AllowedCIDR = "100.64.0.0/10"
		}
		if uc.Server.EnrollmentPath == "" {
			uc.Server.EnrollmentPath = "/tmp/probe-enrollment.json"
		}
		if uc.Server.OperatorPath == "" {
			uc.Server.OperatorPath = "/tmp/probe-operators.json"
		}
		// P43-01 D-4: the config field maps onto the single runtime knob
		// (PROBE_TRANSFER_AUTO_RESUME); default off.
		if uc.Server.AutoResumeTransfers {
			os.Setenv("PROBE_TRANSFER_AUTO_RESUME", "1")
		}
	}

	if uc.Relay != nil {
		if uc.Relay.Listen == "" {
			uc.Relay.Listen = ":7701"
		}
		// If no upstream specified, use client's server URL
		if len(uc.Relay.Upstream) == 0 && uc.Client != nil {
			uc.Relay.Upstream = RelayUpstreams{uc.Client.Server}
		}
		// If no token specified, use top-level or client token
		if uc.Relay.Token == "" {
			uc.Relay.Token = uc.Token
		}
		if uc.Relay.Token == "" && uc.Client != nil {
			uc.Relay.Token = uc.Client.Token
		}
	}
}

// AutoDetect determines which modes to start based on config.
// Returns: (startServe, startConnect, startRelay)
func (uc *UnifiedConfig) AutoDetect() (bool, bool, bool) {
	startConnect := uc.Client != nil && uc.Client.Server != ""
	startServe := !startConnect && (uc.Server != nil || true) // default to server
	startRelay := uc.Relay != nil

	// If server section explicitly present and no client, start server
	if uc.Server != nil && !startConnect {
		startServe = true
	}

	// If no config sections at all, start server with defaults
	if uc.Server == nil && uc.Client == nil && uc.Relay == nil {
		startServe = true
	}

	return startServe, startConnect, startRelay
}

// ToAgentConfig converts ClientConfig to agent.Config.
func (uc *UnifiedConfig) ToAgentConfig() agent.Config {
	if uc.Client == nil {
		return agent.Config{}
	}

	c := uc.Client
	backoffMin, err := time.ParseDuration(c.BackoffMin)
	if err != nil || backoffMin <= 0 {
		backoffMin = 1 * time.Second
	}
	backoffMax, err := time.ParseDuration(c.BackoffMax)
	if err != nil || backoffMax <= 0 {
		backoffMax = 60 * time.Second
	}

	tokenFile := c.TokenFile
	if tokenFile == "" {
		tokenFile = ".probe-token"
	}

	tokenVal := strings.Trim(c.Token, "\"'")

	mode := "outbound"
	if c.Listen != "" {
		mode = "inbound"
	}

	cfg := agent.Config{
		Mode:           mode,
		Version:        version.Display(),
		URL:            c.Server,
		Addr:           c.Listen,
		Token:          tokenVal,
		CertPath:       c.Cert,
		CAPEM:          []byte(c.CAPEM),
		ClientCertFile: c.ClientCert,
		ClientKeyFile:  c.ClientKey,
		CertFile:       c.CertFile,
		KeyFile:        c.KeyFile,
		Name:           c.Name,
		MaxRetries:     c.MaxRetries,
		BackoffMin:     backoffMin,
		BackoffMax:     backoffMax,
		TokenFile:      tokenFile,
		Permissions:    c.Permissions,
		SandboxDir:     c.SandboxDir,
		Capabilities:   c.Capabilities,
		// P19-01 §11.4: E2E defaults ON; e2e_enabled in the client config
		// overrides explicitly (pointer, so false is honoured).
		E2EEnabled: resolveE2EEnabled(true, c.E2EEnabled),
		// P32-07: the supervisor's connect config carries the knob through.
		FailoverRevocation: c.FailoverRevocation,
	}

	return cfg
}

// ToRelayConfig converts RelayConfig to relay.Config.
func (uc *UnifiedConfig) ToRelayConfig() relay.Config {
	if uc.Relay == nil {
		return relay.Config{}
	}
	r := uc.Relay
	return relay.Config{
		UpstreamURL:  firstUpstream(r.Upstream),
		UpstreamURLs: append([]string(nil), r.Upstream...),
		ListenAddr:   r.Listen,
		Token:        strings.Trim(r.Token, "\"'"),
		AgentTokens:  r.AgentTokens,
		CertFile:     r.CertFile,
		KeyFile:      r.KeyFile,
		MaxAgents:    100,
		MaxPerIP:     10,

		AllowAnyDownstream: r.AllowAnyDownstream,
		UpstreamCAFile:     r.UpstreamCAFile,
		UpstreamClientCert: r.UpstreamClientCert,
		UpstreamClientKey:  r.UpstreamClientKey,
	}
}

// firstUpstream is the legacy single-string view of the candidate list. It is
// kept populated so anything still reading relay.Config.UpstreamURL sees the
// top of the list; the relay itself dials UpstreamURLs in order.
func firstUpstream(list RelayUpstreams) string {
	if len(list) == 0 {
		return ""
	}
	return list[0]
}

// LoadConfigFromB64 decodes a base64-encoded JSON config (used by ldflags injection).
func LoadConfigFromB64(b64 string) (*UnifiedConfig, error) {
	data, err := base64.StdEncoding.DecodeString(b64)
	if err != nil {
		return nil, fmt.Errorf("base64 decode: %w", err)
	}
	return ParseConfig(data)
}

// printConfigUsage prints help for the unified config format.
func printConfigUsage() {
	fmt.Fprintf(os.Stderr, `PROBE Unified Config

The config file supports two formats:

1. Structured (Phase 4):
  {
    "name": "my-agent",
    "mgmt_addr": ":9700",
    "client": {
      "server": "ws://server:7700/ws",
      "token": "...",
      "name": "my-agent",
      "mode": "silent",
      "permissions": "full"
    },
    "relay": {
      "listen": ":7701",
      "upstream": "ws://server:7700/ws",
      "token": "relay-token",
      "agent_tokens": "token1,token2"
    },
    "server": {
      "addr": ":7700",
      "admin_password": "admin"
    }
  }

2. Legacy flat (backward compatible):
  {
    "server": "ws://server:7700",
    "token": "...",
    "name": "my-agent",
    "mode": "silent"
  }

Auto-detection (no subcommand):
  - client.server present → supervisor + connect
  - no client.server      → supervisor + serve (default)
  - relay section present → also start relay
`)
}
