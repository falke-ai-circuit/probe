package main

import (
	"flag"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/falke-ai-circuit/probe/internal/server"
	"github.com/falke-ai-circuit/probe/internal/version"
)

var (
	// appVersion is derived from internal/version, the single source of truth.
	appVersion = version.Display()
	appName    = "PROBE Server"
)

func main() {
	addr := flag.String("addr", "", "listen address (default: PROBE_ADDR env or localhost:7700)")
	token := flag.String("token", "", "auth token (default: PROBE_TOKEN env)")
	registryPath := flag.String("registry", "", "registry file path (default: PROBE_REGISTRY env or /tmp/probe-registry.json)")
	rateLimit := flag.Float64("rate-limit", 10.0, "LLM proxy rate limit: requests per second per agent (default 10)")
	rateBurst := flag.Int("rate-burst", 20, "LLM proxy burst size: max tokens accumulated per agent (default 20)")
	maxConcurrent := flag.Int("max-concurrent", 5, "LLM proxy max concurrent in-flight requests across all agents (default 5)")
	tokenTTL := flag.Duration("token-ttl", 24*time.Hour, "token rotation interval; the server proactively rotates each agent's token before it expires. 0 disables rotation (P19-01: requires --allow-disabled-token-ttl).")
	allowZeroTTL := flag.Bool("allow-disabled-token-ttl", false, "explicit opt-out for --token-ttl=0 (disables token rotation)")
	e2e := flag.Bool("e2e", true, "E2E AES-GCM encryption of agent↔server traffic (P19-01: default ON; --e2e=false to disable)")
	certFile := flag.String("cert-file", "", "TLS certificate file (PEM) for the server; enables TLS when provided with --key-file")
	keyFile := flag.String("key-file", "", "TLS key file (PEM) for the server; enables TLS when provided with --cert-file")
	clientCA := flag.String("client-ca", "", "Client CA certificate file (PEM) for TLS mutual authentication; requires --cert-file/--key-file")
	// P33-04 — TLS as a POSTURE (design §2), same vocabulary and same validator
	// as `probe serve` (internal/server.ValidateTLSPosture / ResolveTLS).
	tlsPosture := flag.String("tls-posture", server.TLSPostureOff, "TLS posture: off (default, today's surface) | require (TLS is mandatory: the certificate resolves from --cert-file/--key-file, else an explicit --ca-dir whose CA issues the leaf, else the server refuses to start before any listener binds; plaintext is never served)")
	tlsAddr := flag.String("tls-addr", "", "TLS listener address under --tls-posture require (default: --addr). --tls-addr NEVER binds a plaintext listener; with --tls-transition the plaintext listener stays on --addr beside it")
	tlsDir := flag.String("tls-dir", "", "directory for the CA-issued server leaf (server.crt/server.key; default <--ca-dir>/tls)")
	tlsHost := flag.String("tls-host", "", "SAN values for the CA-issued server leaf, comma-separated: an IP literal lands in IPAddresses, a hostname in DNSNames. Default: --addr's host when it is not 0.0.0.0, else the advertised host")
	tlsTransition := flag.Bool("tls-transition", false, "keep the plaintext listener on --addr open alongside TLS on --tls-addr (rollout window; requires --tls-addr). Logs a WARNING; /api/v1/settings reports tls.state=transition")
	extraTokens := flag.String("extra-tokens", "", "Comma-separated additional auth tokens (for safe rollover: new server accepts old agent's token)")
	requireAPIAuth := flag.Bool("require-api-auth", false, "Require bearer-token auth on HTTP API endpoints (/api/agents, /api/agent/*, /download/*). When false (default), missing auth is logged as a warning but allowed through.")
	proxyFlags := flag.String("proxy", "", "Reverse proxy: path=target (repeatable via comma). Example: /logreport=http://localhost:8642. When empty, defaults to /logreport=http://localhost:8642 for backward compatibility.")
	enrollmentPath := flag.String("enrollment-db", "", "enrollment tokens file path (default: PROBE_ENROLLMENT_DB env or /tmp/probe-enrollment.json)")
	rotatedTokensPath := flag.String("rotated-tokens-db", "", "rotated agent tokens file path (P19-06; default: PROBE_ROTATED_TOKENS_DB env or /tmp/probe-rotated-tokens.json)")
	caDir := flag.String("ca-dir", "", "directory for CA cert/key storage (default: PROBE_CA_DIR env or /tmp/probe-ca)")
	builderPath := flag.String("builder-db", "", "agent builder records file path (default: PROBE_BUILDER_DB env or /tmp/probe-builds.json)")
	builderOutputDir := flag.String("builder-output-dir", "", "directory for built agent binaries (default: PROBE_BUILDER_OUTPUT_DIR env or /tmp/probe-builds)")
	filesDir := flag.String("files-dir", "", "managed artifacts directory for builds, downloads, transfers and updates — must live on a persistent volume (default: PROBE_FILES_DIR env or /data/files)")
	filesKeep := flag.Int("files-keep", 0, "artifacts retained per (agent|name) (default: PROBE_FILES_KEEP env or 5)")
	profilesPath := flag.String("profiles-db", "", "build profiles file path (default: PROBE_PROFILES_DB env or /tmp/probe-profiles.json)")
	allowedCIDR := flag.String("allowed-cidr", "100.64.0.0/10", "CIDR ranges allowed for WebUI/API HTTP routes (default: Tailscale 100.64.0.0/10). Comma-separated for multiple. /ws is always open from any IP. Set to 0.0.0.0/0 to disable.")
	trustedProxyCIDR := flag.String("trusted-proxy-cidr", "", "comma-separated CIDRs of peers whose X-Forwarded-For header is trusted (default empty: the header is NEVER read — the peer address from RemoteAddr is the only source). A request from an untrusted peer that carries the header is evaluated as its own address and logged: [server] IP filter: ignoring X-Forwarded-For ...")
	adminPassword := flag.String("admin-password", "", "password for the default admin operator created on startup if no operators exist")
	operatorPath := flag.String("operator-db", "", "operator database file path (default: PROBE_OPERATOR_DB env or /tmp/probe-operators.json)")
	relayStatus := flag.String("relay-status", "", "loopback address (host:port) of the relay serving this server's uplink; enables the uplink edge in /api/v1/topology (default: PROBE_RELAY_STATUS env). Empty = no uplink configured.")
	advertisedAddr := flag.String("advertised-addr", "", "address peers should dial for this server, pushed in peer_hello (default: PROBE_ADVERTISED_ADDR env, else host name + listen port)")
	serverName := flag.String("server-name", "", "human label for this server, published in /api/v1/servers and the pre-auth identity block (default: PROBE_SERVER_NAME env, else the OS host name). The bind address is never used as a name.")
	// P21-07: installed relay allowlist + fingerprint-only identity records.
	relayAllowlist := flag.String("relay-allowlist", "", "comma-separated relay identities admitted to forward downstream clients: id, id:token_fp8, or *:token_fp8. Omitted = allow all; given empty = deny all.")
	forwardAll := flag.Bool("forward-all", false, "server-wide relay_all default: every untagged client of this server is forwarded upstream (explicit per-agent 'local' rows always win). Default: untagged clients stay local.")
	relayIdentityPath := flag.String("relay-identity-db", "", "relay identity records file (fingerprints only; default: PROBE_RELAY_IDENTITY_DB env or /tmp/probe-relay-identities.json)")
	// P31-10: the sealed L2 handshake posture. `enforce` is deliberately not a
	// documented value — parseAgentSecPosture refuses it BY NAME rather than
	// downgrading it. Default is off: the release that first ships a mechanism
	// is not the release that turns it on (the rule P31-23 states below).
	agentSec := flag.String("agent-sec", "", "sealed L2 agent handshake posture: off (default) | dual. off = no handshake is offered or read, byte-identical to the pre-P31-10 path; dual = negotiate when the peer offers sec_hello, fall back to today's plaintext path when it does not (default: PROBE_AGENT_SEC env, else off)")
	// P31-56 — the L3 payload-seal FLOOR. Registered here since the mechanism
	// landed; WIRED in P31-58 (until then the setter below had no caller, so
	// `--agent-sec=dual` negotiated nothing and the row read v0 under a flag
	// that said dual — the exact silent downgrade this posture exists to end).
	// Default is the design's DefaultPayloadSeal, named rather than inlined so
	// the shipped value is asserted by a cell instead of inferred from a literal.
	payloadSeal := flag.String("payload-seal", server.DefaultPayloadSeal, "L3 payload-seal FLOOR posture: off | dual (default) | require. Never selects a cipher — the cipher follows whether a sealed session record exists. off = enforce no floor; dual = a peer that offers v1 gets v1 and one that offers nothing is admitted as v0 with the row saying so; require = a peer that does not reach v1 is REFUSED before registration with a named code (default: dual)")
	// P31-23: the design's own flag name and vocabulary (P31-03 §10, P31-07
	// row: --route-verify=off|enforce), with `warn` added as the dual rung.
	// Default is off and MUST stay off in the release that introduces the
	// mechanism: enforcement flips a release later (§10 R3).
	// P31-12: the L1 sealing posture. Like --agent-sec and --route-verify, the
	// default is the weaker rung and the parse refuses an unknown value rather
	// than falling back to it.
	uplinkSec := flag.String("uplink-sec", "", "L1 (server-to-server) sealing posture: allow-plaintext (default) | require. allow-plaintext = dial exactly as v1.20.5 (no X-PROBE-Sec marker, no handshake frame) and still ANSWER a peer that offers sec-2; require = advertise sec-2 and fail closed when the peer does not answer, refusing PEER_SEC_REQUIRED rather than proceeding plaintext. The default is allow-plaintext in this release: the unit that introduces the mechanism does not turn it on (default: PROBE_UPLINK_SEC env, else allow-plaintext)")
	routeVerify := flag.String("route-verify", "", "relay route-claim verification posture: off (default) | warn | enforce. off = record the claim, compare nothing; warn = compare, record the named code, still admit; enforce = refuse a mismatching channel with AGENT_ROUTE_ID_MISMATCH (default: PROBE_ROUTE_VERIFY env, else off)")
	vtAPIKey := flag.String("vt-api-key", "", "VirusTotal API key for auto-scan after build and manual scan API (default: PROBE_VT_API_KEY env)")
	showVersion := flag.Bool("version", false, "Print version and exit")
	flag.Parse()

	if *showVersion {
		fmt.Printf("%s %s\n", appName, appVersion)
		os.Exit(0)
	}

	// Env vars as fallback
	if *addr == "" {
		*addr = os.Getenv("PROBE_ADDR")
	}
	if *addr == "" {
		*addr = "localhost:7700"
	}
	// P19-01: an explicit --token-ttl=0 disables agent token rotation
	// entirely; refused unless the operator passes --allow-disabled-token-ttl.
	// The default (24h) path is unchanged. Rule lives in internal/server so
	// both server entrypoints enforce the same line.
	ttlWasSet := false
	flag.Visit(func(f *flag.Flag) {
		if f.Name == "token-ttl" {
			ttlWasSet = true
		}
	})
	// P31-58: --payload-seal carries a NON-EMPTY default (dual, the design's
	// DefaultPayloadSeal), so an empty-string sentinel cannot tell "operator
	// typed nothing" from "operator typed dual". Visit is the only honest read.
	payloadSealSet := false
	flag.Visit(func(f *flag.Flag) {
		if f.Name == "payload-seal" {
			payloadSealSet = true
		}
	})
	if err := server.ValidateTokenTTL(ttlWasSet, *tokenTTL, *allowZeroTTL); err != nil {
		fmt.Fprintf(os.Stderr, "Error: %v\n\n", err)
		flag.Usage()
		os.Exit(1)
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
	flag.Visit(func(f *flag.Flag) {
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
	// P31-56: the posture defaults to dual, so the env var can only ever
	// OVERRIDE a non-empty default. PROBE_PAYLOAD_SEAL is therefore read only
	// when the operator did not pass the flag at all, which is why the
	// defaulting is by flag.Visit rather than by an empty-string sentinel.
	if !payloadSealSet {
		if env := os.Getenv("PROBE_PAYLOAD_SEAL"); env != "" {
			*payloadSeal = env
		}
	}
	if *advertisedAddr == "" {
		*advertisedAddr = os.Getenv("PROBE_ADVERTISED_ADDR")
	}
	if *serverName == "" {
		*serverName = os.Getenv("PROBE_SERVER_NAME")
	}
	if *vtAPIKey == "" {
		*vtAPIKey = os.Getenv("PROBE_VT_API_KEY")
	}
	if *filesDir == "" {
		*filesDir = os.Getenv("PROBE_FILES_DIR")
	}
	if *filesDir == "" {
		*filesDir = server.DefaultFilesDir
	}
	if *filesKeep <= 0 {
		if raw := os.Getenv("PROBE_FILES_KEEP"); raw != "" {
			if n, err := strconv.Atoi(raw); err == nil && n > 0 {
				*filesKeep = n
			}
		}
	}

	rlCfg := server.RateLimitConfig{
		RatePerSec:    *rateLimit,
		Burst:         *rateBurst,
		MaxConcurrent: *maxConcurrent,
	}

	// TLS mode: when a cert and key are provided, start with TLS. When a
	// client CA is also provided, enable TLS mutual authentication (mTLS).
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
	// P19-01 §11.4: E2E defaults ON (matches `probe serve`); --e2e disables.
	srv.SetE2E(*token, *e2e)
	// P23-14 (b): --e2e with no token is an enabled-but-broken posture —
	// fail loud at startup, never serve a silently-plaintext server.
	if err := srv.E2ECipherError(); err != nil {
		log.Fatalf("e2e enabled but key construction failed: %v (set a token or pass --e2e=false)", err)
	}
	// F1: the version string was parsed for the banner but never handed to
	// the server, so /api/v1/health served "server_version":"" on this
	// binary while `probe serve` reported correctly. One line, same source.
	srv.SetVersion(appVersion)
	// P31-23: validated in internal/server so both entrypoints share one rule;
	// an unknown posture is a boot error, never a silent fallback to off.
	if err := srv.SetRouteVerify(*routeVerify); err != nil {
		fmt.Fprintf(os.Stderr, "Error: %v\n\n", err)
		flag.Usage()
		os.Exit(1)
	}
	// P31-12: one validation rule for both entrypoints; an unknown posture is a
	// boot error, never a silent fallback to plaintext.
	if err := srv.SetUplinkSec(*uplinkSec); err != nil {
		fmt.Fprintf(os.Stderr, "Error: %v\n\n", err)
		flag.Usage()
		os.Exit(1)
	}
	// P31-58 B1: the L2 handshake and the L3 floor are POSTURES, and a posture
	// that is parsed but never installed is the silent downgrade P31-57 measured
	// — `--agent-sec=dual` on the command line, sec_hello offered, no answer,
	// session plaintext, row reading v0 while the flag says dual. Both setters
	// are called HERE, beside their sibling, and both refuse by name at boot:
	// an unknown posture must not become a different posture with no complaint.
	if err := srv.SetAgentSec(*agentSec); err != nil {
		fmt.Fprintf(os.Stderr, "Error: %v\n\n", err)
		flag.Usage()
		os.Exit(1)
	}
	// SetPayloadSeal has no empty-string rung: the default IS a posture (dual),
	// so passing it explicitly on every boot is correct and idempotent.
	if err := srv.SetPayloadSeal(*payloadSeal); err != nil {
		fmt.Fprintf(os.Stderr, "Error: %v\n\n", err)
		flag.Usage()
		os.Exit(1)
	}
	srv.SetUplinkRelayStatus(*relayStatus)
	srv.SetAdvertisedAddr(*advertisedAddr)
	// P22-02 §7.2: one naming rule. The bind address is never a name.
	//
	// P31-07 (F6): the id is the persisted store id, resolved here at boot —
	// not the empty string that used to make every server fall back to
	// "server-<hostname>" at read time. Two listeners on this host now get
	// different ids, and a restart re-publishes the same one.
	srv.SetServerIdentity(srv.LocalServerID(), *serverName)
	// P21-07: fail loud on a malformed allowlist entry — never a silent pass.
	allowlistProvided := false
	flag.Visit(func(f *flag.Flag) {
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
	srv.SetRequireAPIAuth(*requireAPIAuth)
	srv.SetEnrollmentPath(*enrollmentPath)
	// P19-06: load persisted rotated tokens before accepting connections.
	srv.SetRotatedTokensPath(*rotatedTokensPath)
	srv.SetCADir(*caDir)
	// P22-06: the server-wide untagged default. Explicit per-agent rows win.
	if *forwardAll {
		srv.SetForwardDefaultAll(true)
		log.Printf("[server] forward-all default: untagged clients forward upstream (relay_all)")
	}
	srv.SetBuilderPath(*builderPath, *builderOutputDir)
	// P9-11: one resolved, persistent artifacts directory. Fail loud at boot
	// rather than at the first build: an unwritable volume is a deployment
	// error, not a per-request surprise.
	if err := srv.SetFilesDir(*filesDir); err != nil {
		log.Fatalf("artifacts dir: %v", err)
	}
	srv.SetFilesKeep(*filesKeep)
	// P43-05R F1: transfer durability lives beside the registry in the data dir.
	// Without this line NewTransferManager("") discards every checkpoint and
	// cannot mark active rows interrupted(server_restart) after a restart.
	srv.SetTransferPath(filepath.Join(filepath.Dir(*registryPath), "transfers.json"))
	srv.SetProfilesPath(*profilesPath)
	srv.SetOperatorPath(*operatorPath)
	srv.SetAllowedCIDR(*allowedCIDR)
	srv.SetTrustedProxyCIDR(*trustedProxyCIDR)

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
