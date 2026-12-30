package main

import (
	"encoding/json"
	"flag"
	"fmt"
	"os"
	"os/signal"
	"strings"
	"syscall"

	"github.com/falke-ai-circuit/probe/internal/agent"
	"github.com/falke-ai-circuit/probe/internal/modes"
	"github.com/falke-ai-circuit/probe/internal/platform"
	"github.com/falke-ai-circuit/probe/internal/relay"
	"github.com/falke-ai-circuit/probe/internal/version"
)

// appVersion is the single build version shared by every surface of the
// unified binary; see internal/version.
var appVersion = version.Display()

// hasServiceFlag reports whether the argv asks for a Windows-service action.
// Exact matches only: --service must not swallow --service-status.
func hasServiceFlag(args []string) bool {
	for _, a := range args {
		switch a {
		case "--install-service", "-install-service", "--uninstall-service",
			"-uninstall-service", "--service-status", "-service-status", "--service", "-service":
			return true
		}
	}
	return false
}

func main() {
	// P8-10 (P8-02 §8.5): service flags are handled before subcommand
	// dispatch. --service is SCM's entrypoint; the others are one-shot SCM
	// calls that exit on completion.
	if hasServiceFlag(os.Args[1:]) {
		if handleServiceFlags(parseServiceFlags(os.Args[1:])) {
			return
		}
	}

	// No arguments → default supervisor mode with auto-detection from config
	if len(os.Args) < 2 {
		runDefaultSupervisor()
		return
	}

	sub := os.Args[1]
	args := os.Args[2:]

	// Backward compatibility: if the first arg is a flag (starts with -),
	// treat it as a legacy connect invocation (old update code passes
	// "-config path" without the "connect" subcommand).
	if strings.HasPrefix(sub, "-") && sub != "--version" && sub != "-version" && sub != "--help" && sub != "-h" {
		sub = "connect"
		args = os.Args[1:]
	}

	switch sub {
	case "serve":
		runServe(args)
	case "connect":
		runConnect(args)
	case "relay":
		runRelay(args)
	case "supervisor":
		runSupervisor(args)
	case "guardian":
		// Internal subcommand: detached-job cleanup executor (P8-04).
		runGuardian(args)
	case "k2-bindings":
		// P31-39: operator diagnosis for agent_k2_bindings.json. A subcommand
		// here (not a probe-server flag) because this is where the tree's
		// operator surface lives — see cmd/probe/k2bindings.go's header.
		runK2Bindings(args)
	case "--version", "-version", "version":
		fmt.Printf("PROBE %s\n", appVersion)
	case "--help", "-h", "help":
		printUsage()
	default:
		fmt.Fprintf(os.Stderr, "Unknown subcommand: %s\n\n", sub)
		printUsage()
		os.Exit(1)
	}
}

// runSupervisor starts the mode manager with the management API.
// All modes are available but not started. Use the management API
// to dynamically start/stop modes at runtime.
//
// The management API accepts mode-specific configuration in the
// POST /api/mgmt/start body, so modes can be started with different
// configs without restarting the binary.
func runSupervisor(args []string) {
	fs := flag.NewFlagSet("supervisor", flag.ExitOnError)
	mgmtAddr := fs.String("mgmt-addr", ":9700", "management API listen address")
	configPath := fs.String("config", "", "config file for auto-start modes (optional)")
	fs.Parse(args)

	mgr := modes.NewManager(*mgmtAddr)
	registerFactories(mgr)

	// If config provided, auto-start modes from it
	if *configPath != "" {
		uc, err := LoadConfig(*configPath)
		if err != nil {
			fmt.Fprintf(os.Stderr, "Error loading config %s: %v\n", *configPath, err)
			os.Exit(1)
		}
		startServe, startConnect, startRelay := uc.AutoDetect()

		if startServe && uc.Server != nil {
			cfgJSON, _ := json.Marshal(*uc.Server)
			if err := mgr.StartMode("serve", cfgJSON); err != nil {
				fmt.Fprintf(os.Stderr, "Failed to start serve: %v\n", err)
			} else {
				fmt.Fprintf(os.Stderr, "  ✓ serve mode started on %s\n", uc.Server.Addr)
			}
		} else if startServe {
			cfgJSON, _ := json.Marshal(defaultSupervisorServeConfig())
			if err := mgr.StartMode("serve", cfgJSON); err != nil {
				fmt.Fprintf(os.Stderr, "Failed to start serve: %v\n", err)
			} else {
				fmt.Fprintf(os.Stderr, "  ✓ serve mode started on localhost:7700\n")
			}
		}

		if startConnect && uc.Client != nil {
			cp := connectPayloadFromClient(uc.Client, *configPath)
			// P33-19: the same config also starts serve, so this agent's host
			// IS a probe server — report it for the topology server glyph.
			if startServe {
				cp.ServerRole = true
			}
			cfgJSON, _ := json.Marshal(cp)
			if err := mgr.StartMode("connect", cfgJSON); err != nil {
				fmt.Fprintf(os.Stderr, "Failed to start connect: %v\n", err)
			} else {
				fmt.Fprintf(os.Stderr, "  ✓ connect mode started → %s as '%s'\n", uc.Client.Server, uc.Client.Name)
			}
		}

		if startRelay && uc.Relay != nil {
			relayCfg := uc.ToRelayConfig()
			// P19-01: full relay.Config passthrough — every field, including
			// the opt-outs, survives the supervisor hop (factory below
			// decodes this exact shape).
			cfgJSON, _ := json.Marshal(relayCfg)
			if err := mgr.StartMode("relay", cfgJSON); err != nil {
				fmt.Fprintf(os.Stderr, "Failed to start relay: %v\n", err)
			} else {
				fmt.Fprintf(os.Stderr, "  ✓ relay mode started on %s → %s\n", relayCfg.ListenAddr, strings.Join(relayCfg.UpstreamURLs, ", "))
			}
		}
	}

	// Handle signals for graceful shutdown
	sigCh := make(chan os.Signal, 1)
	signal.Notify(sigCh, syscall.SIGINT, syscall.SIGTERM)

	go func() {
		if err := mgr.StartManagementAPI(); err != nil {
			fmt.Fprintf(os.Stderr, "Management API error: %v\n", err)
			os.Exit(1)
		}
	}()

	fmt.Fprintf(os.Stderr, "PROBE Supervisor %s\n", appVersion)
	fmt.Fprintf(os.Stderr, "Management API on %s\n", *mgmtAddr)
	fmt.Fprintf(os.Stderr, "Endpoints:\n")
	fmt.Fprintf(os.Stderr, "  GET  /api/mgmt/status  — list mode statuses\n")
	fmt.Fprintf(os.Stderr, "  POST /api/mgmt/start    — {\"mode\":\"serve\", \"config\":{...}}\n")
	fmt.Fprintf(os.Stderr, "  POST /api/mgmt/stop     — {\"mode\":\"serve\"}\n")
	fmt.Fprintf(os.Stderr, "\nWaiting for commands... (or Ctrl+C to stop)\n")

	<-sigCh
	fmt.Fprintf(os.Stderr, "\nShutting down...\n")
	mgr.StopAll()
	mgr.StopManagementAPI()
}

// runDefaultSupervisor starts PROBE in supervisor mode with auto-detection.
// It reads a config file (default: <executable>.json, or PROBE_CONFIG env var) and
// auto-starts modes based on the config contents:
//   - client.server present → supervisor + connect
//   - no client.server      → supervisor + serve (default)
//   - relay section present → also start relay
func runDefaultSupervisor() {
	configPath := os.Getenv("PROBE_CONFIG")
	if configPath == "" {
		// Try common config file names
		for _, name := range []string{platform.DefaultConfigName(), "config.json"} {
			if _, err := os.Stat(name); err == nil {
				configPath = name
				break
			}
		}
	}

	// No config file found → start as server with defaults
	if configPath == "" {
		fmt.Fprintf(os.Stderr, "PROBE %s — no config file found, starting as server (default)\n", appVersion)
		runSupervisorWithAutoStart(nil, "")
		return
	}

	uc, err := LoadConfig(configPath)
	if err != nil {
		fmt.Fprintf(os.Stderr, "Error loading config %s: %v\n", configPath, err)
		os.Exit(1)
	}

	fmt.Fprintf(os.Stderr, "PROBE %s — config: %s\n", appVersion, configPath)
	runSupervisorWithAutoStart(uc, configPath)
}

// runSupervisorWithAutoStart starts the mode manager, auto-starts modes based
// on the unified config, then waits for signals.
func runSupervisorWithAutoStart(uc *UnifiedConfig, configPath string) {
	mgmtAddr := ":9700"
	if uc != nil && uc.MgmtAddr != "" {
		mgmtAddr = uc.MgmtAddr
	}

	mgr := modes.NewManager(mgmtAddr)
	registerFactories(mgr)

	// Auto-detect which modes to start
	startServe, startConnect, startRelay := false, false, false
	if uc != nil {
		startServe, startConnect, startRelay = uc.AutoDetect()
	}

	// Start serve mode
	if startServe && uc != nil && uc.Server != nil {
		srvCfg := *uc.Server
		cfgJSON, _ := json.Marshal(srvCfg)
		if err := mgr.StartMode("serve", cfgJSON); err != nil {
			fmt.Fprintf(os.Stderr, "Failed to start serve: %v\n", err)
		} else {
			fmt.Fprintf(os.Stderr, "  ✓ serve mode started on %s\n", srvCfg.Addr)
		}
	} else if startServe {
		// Default server config
		cfgJSON, _ := json.Marshal(defaultSupervisorServeConfig())
		if err := mgr.StartMode("serve", cfgJSON); err != nil {
			fmt.Fprintf(os.Stderr, "Failed to start serve: %v\n", err)
		} else {
			fmt.Fprintf(os.Stderr, "  ✓ serve mode started on localhost:7700\n")
		}
	}

	// Start connect mode
	if startConnect && uc != nil && uc.Client != nil {
		agentCfg := uc.ToAgentConfig()
		// Wrap agent.Config in JSON for the factory
		cp := connectPayloadFromClient(uc.Client, configPath)
		// P33-19: same config starts serve → this host is a probe server.
		if startServe {
			cp.ServerRole = true
		}
		cfgJSON, _ := json.Marshal(cp)
		if err := mgr.StartMode("connect", cfgJSON); err != nil {
			fmt.Fprintf(os.Stderr, "Failed to start connect: %v\n", err)
		} else {
			fmt.Fprintf(os.Stderr, "  ✓ connect mode started → %s as '%s'\n", agentCfg.URL, agentCfg.Name)
		}
	}

	// Start relay mode
	if startRelay && uc != nil && uc.Relay != nil {
		relayCfg := uc.ToRelayConfig()
		// Pass the whole relay.Config straight through: the factory (below)
		// decodes this exact shape, so every field — including the P19-01
		// opt-outs — survives the supervisor hop.
		cfgJSON, _ := json.Marshal(relayCfg)
		if err := mgr.StartMode("relay", cfgJSON); err != nil {
			fmt.Fprintf(os.Stderr, "Failed to start relay: %v\n", err)
		} else {
			fmt.Fprintf(os.Stderr, "  ✓ relay mode started on %s → %s\n", relayCfg.ListenAddr, strings.Join(relayCfg.UpstreamURLs, ", "))
		}
	}

	// Handle signals for graceful shutdown
	sigCh := make(chan os.Signal, 1)
	signal.Notify(sigCh, syscall.SIGINT, syscall.SIGTERM)

	go func() {
		if err := mgr.StartManagementAPI(); err != nil {
			fmt.Fprintf(os.Stderr, "Management API error: %v\n", err)
			os.Exit(1)
		}
	}()

	fmt.Fprintf(os.Stderr, "PROBE Supervisor %s\n", appVersion)
	fmt.Fprintf(os.Stderr, "Management API on %s\n", mgmtAddr)
	fmt.Fprintf(os.Stderr, "Endpoints:\n")
	fmt.Fprintf(os.Stderr, "  GET  /api/mgmt/status  — list mode statuses\n")
	fmt.Fprintf(os.Stderr, "  POST /api/mgmt/start    — {\"mode\":\"serve\", \"config\":{...}}\n")
	fmt.Fprintf(os.Stderr, "  POST /api/mgmt/stop     — {\"mode\":\"serve\"}\n")
	fmt.Fprintf(os.Stderr, "\nRunning. Press Ctrl+C to stop.\n")

	<-sigCh
	fmt.Fprintf(os.Stderr, "\nShutting down...\n")
	mgr.StopAll()
	mgr.StopManagementAPI()
}

// defaultAllowedCIDR is the supervisor/unified-path default for allowed_cidr
// (P33-07F F1): the same tailnet-only string as the two entrypoint flags
// (cmd/probe/serve.go:48, cmd/probe-server/main.go:53) and the unified config
// default (cmd/probe/config.go). 0.0.0.0/0 stays an operator-explicit escape
// hatch only — no DEFAULT may disable the filter (server.go:749).
const defaultAllowedCIDR = "100.64.0.0/10"

// defaultSupervisorServeConfig is the serve config the supervisor starts when
// the unified config has no server section.
func defaultSupervisorServeConfig() map[string]interface{} {
	return map[string]interface{}{
		"addr":           "localhost:7700",
		"rate_limit":     10.0,
		"rate_burst":     20,
		"max_concurrent": 5,
		"registry_path":  "/tmp/probe-registry.json",
		"allowed_cidr":   defaultAllowedCIDR,
	}
}

// applyServeFactoryDefaults fills the supervisor serve-factory defaults for
// absent (zero) options; the CIDR default is defaultAllowedCIDR.
func applyServeFactoryDefaults(opts *modes.ServerOptions) {
	if opts.Addr == "" {
		opts.Addr = "localhost:7700"
	}
	if opts.RateLimit == 0 {
		opts.RateLimit = 10.0
	}
	if opts.RateBurst == 0 {
		opts.RateBurst = 20
	}
	if opts.MaxConcurrent == 0 {
		opts.MaxConcurrent = 5
	}
	if opts.RegistryPath == "" {
		opts.RegistryPath = "/tmp/probe-registry.json"
	}
	if opts.AllowedCIDR == "" {
		opts.AllowedCIDR = defaultAllowedCIDR
	}
	// P19-01 §11.4: E2E defaults ON for supervisor-managed serve modes,
	// matching `probe serve` / probe-server. Zero-value = absent = on;
	// the factory's other defaults follow the same zero-value pattern.
	if !opts.E2EEnabled {
		opts.E2EEnabled = true
	}
}

// connectPayload is the supervisor→connect-factory JSON payload for one
// unified-config client section; both supervisor paths marshal it.
type connectPayload struct {
	Server      string `json:"server"`
	Token       string `json:"token"`
	Name        string `json:"name"`
	Mode        string `json:"mode"`
	Permissions string `json:"permissions"`
	ConfigPath  string `json:"config_path"`
	// P32-07: the failover_revocation knob rides the supervisor payload.
	FailoverRevocation string `json:"failover_revocation"`
	// P33-07FH F2: ca_pem (PEM text of the server CA, never a key) rides the
	// payload to the connect factory; without it the supervisor connect path
	// dialled wss:// with no trust anchor.
	CAPEM string `json:"ca_pem,omitempty"`
	// P33-19: probe-server host marker (topology server glyph).
	ServerRole bool `json:"server_role,omitempty"`
}

func connectPayloadFromClient(c *ClientConfig, configPath string) connectPayload {
	return connectPayload{
		Server:             c.Server,
		Token:              c.Token,
		Name:               c.Name,
		Mode:               c.Mode,
		Permissions:        c.Permissions,
		ConfigPath:         configPath,
		FailoverRevocation: c.FailoverRevocation,
		CAPEM:              c.CAPEM,
		ServerRole:         c.ServerRole,
	}
}

// buildConnectAgentConfig decodes a supervisor/mgmt-API connect payload into
// the agent.Config the connect factory starts; ca_pem becomes
// agent.Config.CAPEM (P33-07FH F2). P32-07F F1: failover_revocation is
// validated HERE, before building the agent config — an unknown value refuses
// the start with the value named, never falling through to the degraded
// fallback.
func buildConnectAgentConfig(cfg json.RawMessage) (agent.Config, error) {
	var c struct {
		Server      string `json:"server"`
		Token       string `json:"token"`
		Name        string `json:"name"`
		Mode        string `json:"mode"`
		Permissions string `json:"permissions"`
		ConfigPath  string `json:"config_path"`
		E2EEnabled  *bool  `json:"e2e_enabled"`
		// P32-07: the failover_revocation knob rides the supervisor payload.
		FailoverRevocation string `json:"failover_revocation"`
		// P33-07FH F2: ca_pem from the supervisor payload.
		CAPEM string `json:"ca_pem,omitempty"`
		// P33-19: probe-server host marker from the supervisor payload.
		ServerRole bool `json:"server_role,omitempty"`
	}
	if len(cfg) > 0 {
		if err := json.Unmarshal(cfg, &c); err != nil {
			return agent.Config{}, fmt.Errorf("invalid connect config: %w", err)
		}
	}
	mode := c.Mode
	if mode == "" {
		mode = "silent"
	}
	name := c.Name
	if name == "" {
		name = platform.DefaultAgentName()
	}
	perms := c.Permissions
	if perms == "" {
		perms = "full"
	}
	failoverRev, ferr := agent.ResolveFailoverRevocation(c.FailoverRevocation)
	if ferr != nil {
		return agent.Config{}, ferr
	}
	url := c.Server
	if url != "" && !strings.Contains(url, "/ws") {
		url = strings.TrimRight(url, "/") + "/ws"
	}
	ac := agent.Config{
		Mode:        "outbound",
		Version:     version.Display(),
		URL:         url,
		Token:       strings.Trim(c.Token, "\"'"),
		Name:        name,
		Permissions: perms,
		ConfigPath:  c.ConfigPath,
		// P19-01 §11.4: E2E defaults ON for agents started via supervisor
		// connect config; e2e_enabled in the JSON overrides explicitly.
		E2EEnabled: resolveE2EEnabled(true, c.E2EEnabled),
		// P32-07F: failover_revocation from the supervisor payload, validated
		// above and normalised ("degraded" | "strict").
		FailoverRevocation: failoverRev,
		// P33-07FH F2: the embedded CA PEM reaches the agent dial path.
		CAPEM: []byte(c.CAPEM),
		// P33-19: agent_info server marker.
		ServerRole: c.ServerRole,
	}
	return ac, nil
}

// registerFactories registers all mode factories with the mode manager.
func registerFactories(mgr *modes.Manager) {
	mgr.RegisterFactory("serve", func(cfg json.RawMessage) (modes.Mode, error) {
		var opts modes.ServerOptions
		if len(cfg) > 0 {
			if err := json.Unmarshal(cfg, &opts); err != nil {
				return nil, fmt.Errorf("invalid serve config: %w", err)
			}
		}
		applyServeFactoryDefaults(&opts)
		opts.Version = appVersion
		return modes.NewServerMode(opts), nil
	})

	mgr.RegisterFactory("connect", func(cfg json.RawMessage) (modes.Mode, error) {
		ac, err := buildConnectAgentConfig(cfg)
		if err != nil {
			return nil, err
		}
		return modes.NewConnectMode(ac), nil
	})

	mgr.RegisterFactory("relay", func(cfg json.RawMessage) (modes.Mode, error) {
		// P19-01: accept BOTH shapes — the supervisor pass-through
		// (relay.Config marshalled verbatim, Go field names) and the operator
		// JSON config (snake_case). The pass-through wins when it decoded to
		// anything real; otherwise the operator shape is re-mapped.
		var pt relay.Config
		if err := json.Unmarshal(cfg, &pt); err != nil {
			return nil, fmt.Errorf("invalid relay config: %w", err)
		}
		var op struct {
			Upstream           RelayUpstreams `json:"upstream"`
			Token              string         `json:"token"`
			Listen             string         `json:"listen"`
			AgentTokens        string         `json:"agent_tokens"`
			CertFile           string         `json:"cert_file"`
			KeyFile            string         `json:"key_file"`
			AllowAnyDownstream bool           `json:"allow_any_downstream"`
			UpstreamCAFile     string         `json:"upstream_ca_file"`
			UpstreamClientCert string         `json:"upstream_client_cert"`
			UpstreamClientKey  string         `json:"upstream_client_key"`
		}
		_ = json.Unmarshal(cfg, &op)

		if pt.Token != "" || len(pt.UpstreamURLs) > 0 || pt.ListenAddr != "" {
			// Pass-through form: Validate in New enforces the P19-01 refusals.
			return modes.NewRelayMode(pt), nil
		}
		if len(op.Upstream) == 0 {
			return nil, fmt.Errorf("upstream is required")
		}
		if op.Token == "" {
			return nil, fmt.Errorf("token is required")
		}
		listen := op.Listen
		if listen == "" {
			listen = ":7701"
		}
		rc := relay.Config{
			UpstreamURL:  firstUpstream(op.Upstream),
			UpstreamURLs: []string(op.Upstream),
			ListenAddr:   listen,
			Token:        op.Token,
			AgentTokens:  op.AgentTokens,
			CertFile:     op.CertFile,
			KeyFile:      op.KeyFile,
			MaxAgents:    100,
			MaxPerIP:     10,

			AllowAnyDownstream: op.AllowAnyDownstream,
			UpstreamCAFile:     op.UpstreamCAFile,
			UpstreamClientCert: op.UpstreamClientCert,
			UpstreamClientKey:  op.UpstreamClientKey,
		}
		return modes.NewRelayMode(rc), nil
	})
}

func printUsage() {
	fmt.Fprintf(os.Stderr, `PROBE %s — Platform for Remote Operations & Bridge Environment

Usage:
  probe [subcommand] [flags]

Subcommands:
  (none)      Auto-detect from config: supervisor + serve or connect (+ relay if configured)
  serve       Start as server (top of tree, listens for agents + operators)
  connect     Start as client/agent (connects to server or relay)
  relay       Start as relay bridge (listens downstream, connects upstream)
  supervisor  Start mode manager with management API for dynamic mode switching
  version     Print version
  help        Show this usage

Quick start:
  probe                          # auto-detect from probe.json or probe-client.json
  probe serve --addr :7700 --admin-password admin
  probe connect --config probe-client.json
  probe relay --upstream wss://server:7700/ws --token secret
  probe supervisor --mgmt-addr :9700 --config probe.json

Config file (probe.json):
  {
    "client": { "server": "ws://host:7700/ws", "token": "...", "name": "my-pc" },
    "relay":  { "listen": ":7701", "upstream": "ws://host:7700/ws" }
  }

Management API (supervisor mode):
  GET  /api/mgmt/status  — list mode statuses
  POST /api/mgmt/start   — start a mode {"mode":"serve", "config":{...}}
  POST /api/mgmt/stop    — stop a mode {"mode":"serve"}

`, appVersion)
}

// newFlagSet creates a flag set that prints to stderr and exits on error.
func newFlagSet(name string) *flag.FlagSet {
	fs := flag.NewFlagSet(name, flag.ExitOnError)
	fs.SetOutput(os.Stderr)
	return fs
}
