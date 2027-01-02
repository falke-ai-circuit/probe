package main

import (
	"flag"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/falke-ai-circuit/probe/internal/server"
)

// runServe starts the PROBE server (top of tree).
// All flags are the same as the old cmd/probe-server.
func runServe(args []string) {
	fs := flag.NewFlagSet("serve", flag.ExitOnError)
	addr := fs.String("addr", "", "listen address (default: PROBE_ADDR env or localhost:7700)")
	token := fs.String("token", "", "auth token (default: PROBE_TOKEN env)")
	registryPath := fs.String("registry", "", "registry file path (default: PROBE_REGISTRY env or /tmp/probe-registry.json)")
	rateLimit := fs.Float64("rate-limit", 10.0, "LLM proxy rate limit: requests per second per agent (default 10)")
	rateBurst := fs.Int("rate-burst", 20, "LLM proxy burst size: max tokens accumulated per agent (default 20)")
	maxConcurrent := fs.Int("max-concurrent", 5, "LLM proxy max concurrent in-flight requests across all agents (default 5)")
	tokenTTL := fs.Duration("token-ttl", 24*time.Hour, "token rotation interval; the server proactively rotates each agent's token before it expires. 0 disables rotation (P19-01: requires --allow-disabled-token-ttl).")
	allowZeroTTL := fs.Bool("allow-disabled-token-ttl", false, "explicit opt-out for --token-ttl=0 (disables token rotation)")
	e2e := fs.Bool("e2e", true, "E2E AES-GCM encryption of agent↔server traffic (P19-01: default ON; --e2e=false to disable)")
	certFile := fs.String("cert-file", "", "TLS certificate file (PEM) for the server; enables TLS when provided with --key-file")
	keyFile := fs.String("key-file", "", "TLS key file (PEM) for the server; enables TLS when provided with --cert-file")
	clientCA := fs.String("client-ca", "", "Client CA certificate file (PEM) for TLS mutual authentication; requires --cert-file/--key-file")
	// P33-04 — TLS as a POSTURE (design §2). Validated in internal/server
	// (ValidateTLSPosture / ResolveTLS) so both entrypoints share one rule.
	tlsPosture := fs.String("tls-posture", server.TLSPostureOff, "TLS posture: off (default, today's surface) | require (TLS is mandatory: the certificate resolves from --cert-file/--key-file, else an explicit --ca-dir whose CA issues the leaf, else the server refuses to start before any listener binds; plaintext is never served)")
	tlsAddr := fs.String("tls-addr", "", "TLS listener address under --tls-posture require (default: --addr). --tls-addr NEVER binds a plaintext listener; with --tls-transition the plaintext listener stays on --addr beside it")
	tlsDir := fs.String("tls-dir", "", "directory for the CA-issued server leaf (server.crt/server.key; default <--ca-dir>/tls)")
	tlsHost := fs.String("tls-host", "", "SAN values for the CA-issued server leaf, comma-separated: an IP literal lands in IPAddresses, a hostname in DNSNames. Default: --addr's host when it is not 0.0.0.0, else the advertised host")
	tlsTransition := fs.Bool("tls-transition", false, "keep the plaintext listener on --addr open alongside TLS on --tls-addr (rollout window; requires --tls-addr). Logs a WARNING; /api/v1/settings reports tls.state=transition")
	extraTokens := fs.String("extra-tokens", "", "Comma-separated additional auth tokens (for safe rollover: new server accepts old agent's token)")
	requireAPIAuth := fs.Bool("require-api-auth", false, "Require bearer-token auth on HTTP API endpoints (/api/agents, /api/agent/*, /download/*). When false (default), missing auth is logged as a warning but allowed through.")
	proxyFlags := fs.String("proxy", "", "Reverse proxy: path=target (repeatable via comma). Example: /logreport=http://localhost:8642. When empty, defaults to /logreport=http://localhost:8642 for backward compatibility.")
	enrollmentPath := fs.String("enrollment-db", "", "enrollment tokens file path (default: PROBE_ENROLLMENT_DB env or /tmp/probe-enrollment.json)")
	rotatedTokensPath := fs.String("rotated-tokens-db", "", "rotated agent tokens file path (P19-06; default: PROBE_ROTATED_TOKENS_DB env or /tmp/probe-rotated-tokens.json)")
	caDir := fs.String("ca-dir", "", "directory for CA cert/key storage (default: PROBE_CA_DIR env or /tmp/probe-ca)")
	builderPath := fs.String("builder-db", "", "agent builder records file path (default: PROBE_BUILDER_DB env or /tmp/probe-builds.json)")
	builderOutputDir := fs.String("builder-output-dir", "", "directory for built agent binaries (default: PROBE_BUILDER_OUTPUT_DIR env or /tmp/probe-builds)")
	builderGoPath := fs.String("builder-go", "", "path to the go binary for agent cross-compilation (default: /opt/data/go/bin/go1.23.12)")
	builderSource := fs.String("builder-source", "", "path to the probe-client package for cross-compilation (default: ./cmd/probe-client/)")
	profilesPath := fs.String("profiles-db", "", "build profiles file path (default: PROBE_PROFILES_DB env or /tmp/probe-profiles.json)")
	allowedCIDR := fs.String("allowed-cidr", "100.64.0.0/10", "CIDR ranges allowed for WebUI/API HTTP routes (default: Tailscale 100.64.0.0/10). Comma-separated for multiple. /ws is always open from any IP. Set to 0.0.0.0/0 to disable.")
	trustedProxyCIDR := fs.String("trusted-proxy-cidr", "", "comma-separated CIDRs of peers whose X-Forwarded-For header is trusted (default empty: the header is NEVER read — the peer address from RemoteAddr is the only source). A request from an untrusted peer that carries the header is evaluated as its own address and logged: [server] IP filter: ignoring X-Forwarded-For ...")
	blacklistCIDR := fs.String("blacklist-cidr", "", "Comma-separated CIDR ranges to block from ALL routes including /ws (e.g., \"1.2.3.0/24,5.6.7.8/32\"). Blocks known-bad IPs from connecting.")
	auditLogPath := fs.String("audit-log", "", "Path to audit log file (JSONL format). Logs every command, login, and access decision. Default: /tmp/probe-audit.jsonl")
	flowsPath := fs.String("flows-path", "", "Path to flow definitions JSON file (persistent). Default: /data/runtime/flows.json. Created if missing.")
	adminPassword := fs.String("admin-password", "", "password for the default admin operator created on startup if no operators exist")
	operatorPath := fs.String("operator-db", "", "operator database file path (default: PROBE_OPERATOR_DB env or /tmp/probe-operators.json)")
	relayStatus := fs.String("relay-status", "", "loopback address (host:port) of the relay serving this server's uplink; enables the uplink edge in /api/v1/topology (default: PROBE_RELAY_STATUS env). Empty = no uplink configured.")
	// P31-23: same flag, same vocabulary, same default (off) as probe-server.
	// Two entrypoints, one rule (the validation lives in internal/server).
	// P31-12: the L1 sealing posture (server-to-server uplinks). Default is the
	// weaker rung; an unknown value is a boot error, never a fallback.
	uplinkSec := fs.String("uplink-sec", "", "L1 (server-to-server) sealing posture: allow-plaintext (default) | require. allow-plaintext = dial exactly as v1.20.5 (no X-PROBE-Sec marker, no handshake frame) and still ANSWER a peer that offers sec-2; require = advertise sec-2 and fail closed when the peer does not answer, refusing PEER_SEC_REQUIRED rather than proceeding plaintext (default: PROBE_UPLINK_SEC env, else allow-plaintext)")
	routeVerify := fs.String("route-verify", "", "relay route-claim verification posture: off (default) | warn | enforce. off = record the claim, compare nothing; warn = compare, record the named code, still admit; enforce = refuse a mismatching channel with AGENT_ROUTE_ID_MISMATCH (default: PROBE_ROUTE_VERIFY env, else off)")
	// P31-58: this subcommand serves the same Server as probe-server, so it owns
	// the same two posture flags. Before this unit the setters had NO caller in
	// either entrypoint, which is why `--agent-sec=dual` on the shipped binary
	// negotiated nothing and the operator row read payload_seal=v0 under a flag
	// that said dual. Registering here (rather than passing a literal to the
	// setters) keeps the two entrypoints on ONE vocabulary, the rule the
	// --uplink-sec and --route-verify registrations above already follow.
	agentSec := fs.String("agent-sec", "", "sealed L2 agent handshake posture: off (default) | dual. off = no handshake is offered or read, byte-identical to the pre-P31-10 path; dual = negotiate when the peer offers sec_hello, fall back to today's plaintext path when it does not (default: PROBE_AGENT_SEC env, else off)")
	// Default is the design's DefaultPayloadSeal, named rather than inlined.
	payloadSeal := fs.String("payload-seal", server.DefaultPayloadSeal, "L3 payload-seal FLOOR posture: off | dual (default) | require. Never selects a cipher — the cipher follows whether a sealed session record exists. off = enforce no floor; dual = a peer that offers v1 gets v1 and one that offers nothing is admitted as v0 with the row saying so; require = a peer that does not reach v1 is REFUSED before registration with a named code (default: dual)")
	advertisedAddr := fs.String("advertised-addr", "", "address peers should dial for this server, pushed in peer_hello (default: PROBE_ADVERTISED_ADDR env, else host name + listen port)")
	// P21-07: the installed relay allowlist. Omitted = allow all; given but
	// empty = deny all; given with entries = admit exactly those ids/fps.
	relayAllowlist := fs.String("relay-allowlist", "", "comma-separated relay identities admitted to forward downstream clients: id, id:token_fp8, or *:token_fp8. Omitted = allow all; given empty = deny all.")
	relayIdentityPath := fs.String("relay-identity-db", "", "relay identity records file (fingerprints only; default: PROBE_RELAY_IDENTITY_DB env or /tmp/probe-relay-identities.json)")
	vtAPIKey := fs.String("vt-api-key", "", "VirusTotal API key for auto-scan after build and manual scan API (default: PROBE_VT_API_KEY env)")
	showVersion := fs.Bool("version", false, "Print version and exit")
	fs.Parse(args)

	// P31-58: --payload-seal carries a NON-EMPTY default (dual, the design's
	// DefaultPayloadSeal), so the empty-string fallback the other flags use
	// cannot tell "operator typed nothing" from "operator typed dual". Visit is
	// the only honest read, and it must happen HERE — before the env fallbacks
	// below consult it.
	payloadSealSet := false
	fs.Visit(func(f *flag.Flag) {
		if f.Name == "payload-seal" {
			payloadSealSet = true
		}
	})

	if *showVersion {
		fmt.Printf("PROBE Server %s\n", appVersion)
		os.Exit(0)
	}

	// Env vars as fallback
	if *addr == "" {
		*addr = os.Getenv("PROBE_ADDR")
	}
	if *addr == "" {
		*addr = "localhost:7700"
	}
	if *token == "" {
		*token = os.Getenv("PROBE_TOKEN")
	}
	if *registryPath == "" {
		*registryPath = os.Getenv("PROBE_REGISTRY")
	}
	if *registryPath == "" {
		*registryPath = "/tmp/probe-registry.json"
	}
	if *extraTokens == "" {
		*extraTokens = os.Getenv("PROBE_EXTRA_TOKENS")
	}
	if *enrollmentPath == "" {
		*enrollmentPath = os.Getenv("PROBE_ENROLLMENT_DB")
	}
	if *enrollmentPath == "" {
		*enrollmentPath = "/tmp/probe-enrollment.json"
	}
	// P19-06: rotated-token persistence follows the sibling flag/env/tmpdefault
	// pattern exactly (enrollment-db is the model).
	if *rotatedTokensPath == "" {
		*rotatedTokensPath = os.Getenv("PROBE_ROTATED_TOKENS_DB")
	}
	if *rotatedTokensPath == "" {
		*rotatedTokensPath = "/tmp/probe-rotated-tokens.json"
	}
	if *caDir == "" {
		*caDir = os.Getenv("PROBE_CA_DIR")
	}
	if *caDir == "" {
		*caDir = "/tmp/probe-ca"
	}
	// P33-04: --ca-dir is "explicit" when the flag was set or PROBE_CA_DIR is
	// non-empty; the /tmp/probe-ca default alone never satisfies `require`.
	caDirExplicit := os.Getenv("PROBE_CA_DIR") != ""
	fs.Visit(func(f *flag.Flag) {
		if f.Name == "ca-dir" {
			caDirExplicit = true
		}
	})
	if *builderPath == "" {
		*builderPath = os.Getenv("PROBE_BUILDER_DB")
	}
	if *builderPath == "" {
		*builderPath = "/tmp/probe-builds.json"
	}
	if *builderOutputDir == "" {
		*builderOutputDir = os.Getenv("PROBE_BUILDER_OUTPUT_DIR")
	}
	if *builderOutputDir == "" {
		*builderOutputDir = "/tmp/probe-builds"
	}
	if *profilesPath == "" {
		*profilesPath = os.Getenv("PROBE_PROFILES_DB")
	}
	if *profilesPath == "" {
		*profilesPath = "/tmp/probe-profiles.json"
	}
	if *operatorPath == "" {
		*operatorPath = os.Getenv("PROBE_OPERATOR_DB")
	}
	if *operatorPath == "" {
		*operatorPath = "/tmp/probe-operators.json"
	}
	if *relayStatus == "" {
		*relayStatus = os.Getenv("PROBE_RELAY_STATUS")
	}
	if *routeVerify == "" {
		*routeVerify = os.Getenv("PROBE_ROUTE_VERIFY")
	}
	if *uplinkSec == "" {
		*uplinkSec = os.Getenv("PROBE_UPLINK_SEC")
	}
	if *agentSec == "" {
		*agentSec = os.Getenv("PROBE_AGENT_SEC")
	}
	// P31-58: --payload-seal defaults to a NON-EMPTY posture (dual), so the
	// empty-string fallback the flags above use cannot distinguish "unset" from
	// "set to dual". Visit is the honest read, same as probe-server.
	if !payloadSealSet {
		if env := os.Getenv("PROBE_PAYLOAD_SEAL"); env != "" {
			*payloadSeal = env
		}
	}
	if *advertisedAddr == "" {
		*advertisedAddr = os.Getenv("PROBE_ADVERTISED_ADDR")
	}
	if *auditLogPath == "" {
		*auditLogPath = os.Getenv("PROBE_AUDIT_LOG")
	}
	if *auditLogPath == "" {
		*auditLogPath = "/tmp/probe-audit.jsonl"
	}
	if *blacklistCIDR == "" {
		*blacklistCIDR = os.Getenv("PROBE_BLACKLIST_CIDR")
	}
	if *vtAPIKey == "" {
		*vtAPIKey = os.Getenv("PROBE_VT_API_KEY")
	}

	rlCfg := server.RateLimitConfig{
		RatePerSec:    *rateLimit,
		Burst:         *rateBurst,
		MaxConcurrent: *maxConcurrent,
	}

	// TLS mode: when a cert and key are provided, start with TLS. When a
	// client CA is also provided, enable TLS mutual authentication (mTLS).
	// P19-01: an explicit --token-ttl=0 disables agent token rotation
	// entirely; refused unless the operator passes --allow-disabled-token-ttl.
	// The default (24h) path is unchanged. Rule lives in internal/server so
	// both server entrypoints enforce the same line.
	ttlWasSet := false
	fs.Visit(func(f *flag.Flag) {
		if f.Name == "token-ttl" {
			ttlWasSet = true
		}
	})
	if err := server.ValidateTokenTTL(ttlWasSet, *tokenTTL, *allowZeroTTL); err != nil {
		fmt.Fprintf(os.Stderr, "Error: %v\n\n", err)
		fs.Usage()
		os.Exit(1)
	}
	// P33-04: posture validation + certificate resolution run BEFORE any
	// listener binds. Any refusal exits 1 with the design's error strings.
	resolved, err := server.ResolveTLS(server.TLSWiring{
		Posture:       *tlsPosture,
		CertFile:      *certFile,
		KeyFile:       *keyFile,
		CADir:         *caDir,
		TLSDir:        *tlsDir,
		CADirExplicit: caDirExplicit,
		TLSAddr:       *tlsAddr,
		Transition:    *tlsTransition,
		TLSHosts:      server.SplitTLSHosts(*tlsHost),
		Addr:          *addr,
		FallbackHost:  server.TLSFallbackHost(*advertisedAddr),
	})
	if err != nil {
		fmt.Fprintf(os.Stderr, "Error: %v\n", err)
		os.Exit(1)
	}
	useTLS := resolved.UseTLS
	if useTLS && *clientCA != "" {
		log.Printf("Starting PROBE server with TLS+mTLS on %s (rate-limit=%.1f req/s, burst=%d, max-concurrent=%d, token-ttl=%v, client-ca=%s)", *addr, *rateLimit, *rateBurst, *maxConcurrent, *tokenTTL, *clientCA)
	} else if useTLS {
		log.Printf("Starting PROBE server with TLS on %s (rate-limit=%.1f req/s, burst=%d, max-concurrent=%d, token-ttl=%v)", *addr, *rateLimit, *rateBurst, *maxConcurrent, *tokenTTL)
	} else {
		log.Printf("Starting PROBE server %s on %s (rate-limit=%.1f req/s, burst=%d, max-concurrent=%d, token-ttl=%v)", appVersion, *addr, *rateLimit, *rateBurst, *maxConcurrent, *tokenTTL)
	}

	var srv *server.Server
	if useTLS {
		srv = server.NewServerWithTLSRateLimit(*addr, *token, *registryPath, resolved.CertFile, resolved.KeyFile, *clientCA, rlCfg)
	} else {
		srv = server.NewServerWithRateLimit(*addr, *token, *registryPath, rlCfg)
	}
	srv.SetTokenTTL(*tokenTTL)
	// P19-01 §11.4: E2E defaults ON — an old plain-text agent is unaffected
	// (its frames are still text JSON); a new agent sends binary encrypted
	// frames and this server is the matching peer. SetE2E with an empty token
	// stays inactive.
	srv.SetE2E(*token, *e2e)
	// P23-14 (b): --e2e with no token is an enabled-but-broken posture —
	// fail loud at startup, never serve a silently-plaintext server.
	if err := srv.E2ECipherError(); err != nil {
		log.Fatalf("e2e enabled but key construction failed: %v (set a token or pass --e2e=false)", err)
	}
	srv.SetVersion(appVersion)
	// P31-23: validated in internal/server; an unknown posture is a boot error.
	if err := srv.SetRouteVerify(*routeVerify); err != nil {
		fmt.Fprintf(os.Stderr, "Error: %v\n", err)
		os.Exit(1)
	}
	// P31-12: validated in internal/server so both entrypoints share one rule;
	// an unknown posture is a boot error, not a silent fallback to plaintext.
	if err := srv.SetUplinkSec(*uplinkSec); err != nil {
		fmt.Fprintf(os.Stderr, "Error: %v\n", err)
		os.Exit(1)
	}
	// P31-58 B1: same two calls, same order, same fail-loud policy as
	// cmd/probe-server. A parsed-but-uninstalled posture is a silent downgrade:
	// the flag says dual, the wire stays plaintext, and the operator row is the
	// only place the truth appears. Installing it here is what makes L3 reachable
	// from this binary at all.
	if err := srv.SetAgentSec(*agentSec); err != nil {
		fmt.Fprintf(os.Stderr, "Error: %v\n\n", err)
		os.Exit(1)
	}
	if err := srv.SetPayloadSeal(*payloadSeal); err != nil {
		fmt.Fprintf(os.Stderr, "Error: %v\n\n", err)
		os.Exit(1)
	}
	srv.SetUplinkRelayStatus(*relayStatus)
	srv.SetAdvertisedAddr(*advertisedAddr)
	// P31-07 (F6): this entrypoint served "server-<hostname>" as its peer id
	// because it never set one at all. Resolve it from the store the same way
	// cmd/probe-server does, so `probe serve` and `probe-server` on one host
	// publish different ids rather than colliding on the host name.
	//
	// The name argument stays empty because this subcommand has no
	// --server-name flag; localName() therefore keeps its documented chain
	// (PROBE_SERVER_NAME → hostname → "probe"). Adding the flag here would be
	// a second naming surface, which is not this unit's brief.
	srv.SetServerIdentity(srv.LocalServerID(), "")
	// P21-07: install the allowlist before Start. A malformed entry is a
	// deployment error and must fail loud, not fall back to a silent pass.
	allowlistProvided := false
	fs.Visit(func(f *flag.Flag) {
		if f.Name == "relay-allowlist" {
			allowlistProvided = true
		}
	})
	if *relayAllowlist == "" {
		if env := os.Getenv("PROBE_RELAY_ALLOWLIST"); env != "" {
			*relayAllowlist = env
			allowlistProvided = true
		}
	}
	if err := srv.InstallRelayAllowlist(*relayAllowlist, allowlistProvided); err != nil {
		log.Fatalf("relay allowlist: %v", err)
	}
	if *relayIdentityPath == "" {
		*relayIdentityPath = os.Getenv("PROBE_RELAY_IDENTITY_DB")
	}
	if err := srv.SetRelayIdentityPath(*relayIdentityPath); err != nil {
		log.Fatalf("relay identity db: %v", err)
	}
	srv.SetEnrollmentPath(*enrollmentPath)
	// P19-06: load persisted rotated tokens before accepting connections.
	srv.SetRotatedTokensPath(*rotatedTokensPath)
	srv.SetCADir(*caDir)
	srv.SetBuilderPath(*builderPath, *builderOutputDir)
	if *builderGoPath != "" {
		srv.SetBuilderGoPath(*builderGoPath)
	}
	if *builderSource != "" {
		srv.SetBuilderClientPkg(*builderSource)
	}
	srv.SetProfilesPath(*profilesPath)
	srv.SetOperatorPath(*operatorPath)
	// P43-05R F1: transfer durability lives beside the registry in the data dir.
	// Without this line NewTransferManager("") discards every checkpoint and
	// cannot mark active rows interrupted(server_restart) after a restart.
	srv.SetTransferPath(filepath.Join(filepath.Dir(*registryPath), "transfers.json"))
	srv.SetAllowedCIDR(*allowedCIDR)
	srv.SetTrustedProxyCIDR(*trustedProxyCIDR)

	// Configure audit logging (every command, login, and access decision).
	srv.SetAuditPath(*auditLogPath)
	log.Printf("Audit log: %s", *auditLogPath)

	// Configure flow runtime (server-side workflow orchestrator). The flow
	// manager is persistent on disk; the event store is also persistent.
	// Both default to /tmp/* for dev; production sets --flows-path.
	flowsPathValue := *flowsPath
	if flowsPathValue == "" {
		flowsPathValue = "/data/runtime/flows.json"
	}
	srv.SetFlowsPath(flowsPathValue)
	log.Printf("Flows: %s", flowsPathValue)

	// Configure IP blacklist (blocks specific IPs from ALL routes).
	if *blacklistCIDR != "" {
		cidrs := strings.Split(*blacklistCIDR, ",")
		for i, c := range cidrs {
			cidrs[i] = strings.TrimSpace(c)
		}
		srv.SetBlacklist(cidrs)
	}

	// When operators are configured, auto-enable requireAPIAuth for security.
	// This prevents unauthenticated API access when the server is internet-exposed.
	// The admin can still explicitly disable it with --require-api-auth=false if needed.
	if *adminPassword != "" || !srv.Operators().IsEmpty() {
		*requireAPIAuth = true
		log.Printf("[security] requireAPIAuth auto-enabled (operators configured)")
	}
	srv.SetRequireAPIAuth(*requireAPIAuth)

	// Configure VirusTotal scanner if API key is provided.
	if *vtAPIKey != "" {
		srv.SetVTAPIKey(*vtAPIKey)
		log.Printf("VirusTotal auto-scan enabled")
	}

	// Create default admin operator if no operators exist and --admin-password is set.
	if *adminPassword != "" && srv.Operators().IsEmpty() {
		op, err := srv.Operators().CreateWithPassword("admin", "admin", *adminPassword, "")
		if err != nil {
			log.Printf("WARNING: failed to create default admin operator: %v", err)
		} else {
			log.Printf("Created default admin operator (id=%s, name=%s) — log in with username 'admin'", op.ID, op.Name)
		}
	}

	// Configure reverse proxies. Default: LOGReport proxy for backward compat.
	var proxies []server.ProxyEntry
	if *proxyFlags != "" {
		for _, p := range strings.Split(*proxyFlags, ",") {
			parts := strings.SplitN(strings.TrimSpace(p), "=", 2)
			if len(parts) == 2 {
				proxies = append(proxies, server.ProxyEntry{
					PathPrefix: strings.TrimSpace(parts[0]),
					TargetURL:  strings.TrimSpace(parts[1]),
				})
			}
		}
	} else {
		// Default: LOGReport proxy
		proxies = []server.ProxyEntry{
			{PathPrefix: "/logreport", TargetURL: "http://localhost:8642"},
		}
	}
	srv.SetProxies(proxies)
	log.Printf("Configured %d reverse proxy route(s)", len(proxies))

	// Configure extra tokens for safe deployment rollover
	if *extraTokens != "" {
		extra := strings.Split(*extraTokens, ",")
		// Trim whitespace from each token
		for i, t := range extra {
			extra[i] = strings.TrimSpace(t)
		}
		srv.SetExtraTokens(extra)
		log.Printf("Accepting %d extra token(s) for rollover", len(extra))
	}

	srv.SetTLSPosture(resolved.Posture, resolved.TLSAddr, resolved.Transition)
	// P33-05F: the builder derives the wss endpoint host from --tls-host.
	srv.SetTLSHosts(server.SplitTLSHosts(*tlsHost))
	if useTLS {
		if err := srv.StartTLS("", ""); err != nil {
			log.Fatalf("Server failed: %v", err)
		}
	} else {
		if err := srv.Start(); err != nil {
			log.Fatalf("Server failed: %v", err)
		}
	}
}
