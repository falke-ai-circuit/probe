package server

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/pem"
	"errors"
	"fmt"
	"log"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	cryptomanager "github.com/falke-ai-circuit/probe/internal/crypto"
	"github.com/falke-ai-circuit/probe/internal/protocol"
)

// RateLimitConfig holds the rate-limiter settings supplied from the CLI /
// environment. A zero value falls back to the proxy defaults (10/s, burst 20,
// max 5 concurrent).
type RateLimitConfig struct {
	RatePerSec    float64 // tokens added per second; <=0 → default
	Burst         int     // bucket capacity; <=0 → default
	MaxConcurrent int     // global in-flight cap; <=0 → default
}

// Server is the multi-session WebSocket server with agent registry, LLM proxy, and session management.
type Server struct {
	addr      string
	token     string   // primary auth token
	tokens    []string // all accepted tokens (for multi-token rollover support)
	registry  *Registry
	sessions  *SessionManager
	proxy     *LLMProxy
	rateLimit *RateLimiter
	srv       *http.Server
	mux       *http.ServeMux
	version   string // server build version (set by NewServerWithVersion)

	// TLS configuration for the server (optional).
	certFile     string
	keyFile      string
	clientCAFile string // optional CA for TLS mutual authentication (mTLS)

	// P33-04 — the TLS posture (design §2). posture is off|require; tlsAddr is
	// the TLS listener address when it differs from addr (require + --tls-addr);
	// transition keeps the plaintext listener on addr open alongside TLS.
	tlsPosture    string
	tlsAddr       string
	tlsTransition bool
	plainSrv      *http.Server
	// tlsHosts are the --tls-host SAN values (P33-05F): the builder derives
	// its wss:// endpoint host from them when a TLS posture is active.
	tlsHosts []string

	mu          sync.RWMutex
	conns       map[string]Conn        // agentID -> conn (direct *websocket.Conn or relayed *virtualConn)
	connWriteMu map[string]*sync.Mutex // agentID -> write mutex (prevents parallel WS write corruption)

	// P12-03 liveness probe tuning. Defaults are the package constants;
	// tests may shorten them on a server they construct directly.
	pingProbeInterval time.Duration
	pingProbeTimeout  time.Duration

	// P21-05: agentID -> relay link + channel, written at registration and
	// swept the instant the channel or link closes. The routing truth for a
	// relayed agent, exactly as conns is the truth for a direct one.
	routeStore routeStore

	// pendingRequests maps request IDs to response channels for request-response
	// over WebSocket. When handleAgentExec sends a command to an agent, it creates
	// a channel and waits on it. handleMessages delivers the response.
	pendingMu   sync.Mutex
	pendingReqs map[string]chan protocol.Envelope // requestID -> response channel
	// fwdSeq disambiguates forwarded-command request IDs (P22-07): reqIDs
	// built from msgType + UnixMilli alone collide when several commands of
	// the same type are forwarded within one millisecond (60 concurrent
	// tunnel_opens in the measured lab run). A collided ID overwrites a
	// pending waiter's channel entry; the loser's reply orphans in the map
	// and the collision drops confirmations the create path waits on.
	fwdSeq atomic.Uint64

	// P8-04: witness records for detached jobs (job_id -> record). The
	// server cannot execute cleanup on a dead host; it only remembers what
	// it launched and escalates records that stop reporting.
	jobMu sync.Mutex
	jobs  map[string]*ServerJob

	// pendingUpdates tracks agents that received an agent_update command.
	// When the new agent connects, we use this to kill the old process.
	pendingUpdates map[string]*pendingUpdate

	// updateArtifacts maps an agent to the managed artifact its in-flight
	// update references (P9-11): retention must not prune that file.
	updateArtifacts map[string]string

	// Tunnels: server-side TCP listeners that relay through WebSocket to the agent.
	tunnelMu    sync.RWMutex
	tunnels     map[string]*Tunnel // tunnelID -> Tunnel
	tunnelCount int                // for generating unique tunnel IDs

	// requireAPIAuth enforces bearer-token auth on HTTP API endpoints
	// (/api/agents, /api/agent/*, /download/*). When false (default), requests
	// without an Authorization header are allowed through with a warning log.
	requireAPIAuth bool

	tokenTTL    time.Duration        // configured token TTL (0 = rotation disabled)
	tokenExpiry map[string]time.Time // agentID -> token expiry time
	// P19-04/P19-06: token-expiry and rotated-token slot state. tokenMu also
	// guards the rotatedTokens map; rotatedTokenStore (nil in tests that
	// build a Server without SetRotatedTokensPath) mirrors writes to disk.
	tokenMu           sync.Mutex         // guards tokenExpiry + rotatedTokens
	rotatedTokens     map[string]string  // agentID -> last rotated token
	rotatedTokenStore *rotatedTokenStore // P19-06: persistence (may be nil)
	tokenStop         chan struct{}      // closes to stop rotation goroutine
	tokenWG           sync.WaitGroup     // waits for rotation goroutine on shutdown

	// Configurable reverse proxies (path prefix → target URL)
	proxyMu sync.RWMutex
	proxies map[string]*ProxyEntry

	// RBAC: operator management (nil or empty → fall back to legacy token auth).
	operators *OperatorManager

	// Audit logging: persists every forwarded command as a JSONL entry.
	audit *AuditLogger

	// Enrollment: pre-shared token → per-agent cert → mTLS.
	enrollment *EnrollmentManager
	caManager  *CAManager

	// Revoked agents: agent IDs that are rejected on WS connect.
	// P30-04: DURABLE — loaded at construction from <store dir>/revoked_agents.json
	// (or PROBE_REVOKED_AGENTS_DB), persisted before each revoke is adopted.
	revokedAgents *RevokedAgents
	// P30-04: set when revoked_agents.json exists and could not be parsed.
	// Start/StartTLS refuse to serve on it, and the set itself refuses every
	// registration, so neither layer can boot over an incomplete deny-list.
	revokedLoadErr error

	// P31-09: the mint registry — which ids the SERVER built for which agent.
	// DURABLE, loaded at construction from <store dir>/agent_identities.json
	// (or PROBE_AGENT_IDENTITIES_DB); see agent_identities.go for the union
	// rule and the persistence story.
	identities *AgentIdentities
	// P31-09: set when agent_identities.json exists and could not be used.
	// Start/StartTLS refuse to serve on it, and denyDecision refuses every
	// arrival, so neither layer can boot over an incomplete identity map.
	identitiesLoadErr error

	// P31-13: the enrollment-side K2 registry — which agent name enrolled with
	// which K2 public key. DURABLE, loaded at construction from
	// <store dir>/agent_k2_bindings.json (or PROBE_AGENT_K2_DB); see
	// agent_k2_bindings.go for the mint-side decision and the persistence rule.
	//
	// It is distinct from sec.pins on purpose: the pin table is the OPERATOR's
	// statement ("this agent must present THIS key"), lazily allocated so `off`
	// touches no key at all; this store is the ENROLLMENT RECORD ("this agent
	// enrolled presenting THIS key"), which exists before any handshake and is
	// what makes the first sealed dial verifiable instead of trust-on-first-use.
	k2bindings *AgentK2Bindings
	// P31-13: set when agent_k2_bindings.json exists and could not be used.
	// Start/StartTLS refuse to serve on it: a server that cannot read its
	// bindings cannot tell an enrolled agent from a fresh one.
	k2LoadErr error

	// P31-23: the route-verification posture (off|warn|enforce). Atomic
	// because an operator-visible switch must not race the relay read loop
	// that reads it at admission. Zero value is off — a Server built without
	// SetRouteVerify behaves exactly as it did before this unit.
	routeVerify atomic.Int32

	// P31-10 — the sealed L2 handshake (--agent-sec). agentSec is atomic for
	// the same reason routeVerify is: a posture an operator can set must not
	// race the arrival goroutine that reads it. Zero value is off, so a
	// Server built without SetAgentSec registers exactly as it did before.
	// sec is created lazily by secLedgerOf(): under off nothing is allocated,
	// no key file is read and no pin is consulted.
	agentSec atomic.Int32
	secOnce  sync.Once
	// P31-56 — the L3 payload-seal posture (--payload-seal). Atomic like
	// agentSec: read on every admission, written once at boot.
	payloadSeal atomic.Int32
	sec         *secLedger

	// P31-120 — which credential class admitted each live DIRECT transport.
	// In-memory only, written at registration and dropped with the transport:
	// "which credential admitted this socket" is a fact about a live socket,
	// not about a previous server process (the same rule registry.go states
	// for SecState/PinSource/PayloadSeal). The relayed half of the same
	// question is answered from relayIdentities[].TokenFPScope, which already
	// existed — see legacy_key.go.
	legacyKeys *legacyKeyLedger

	// P31-12 — the L1 (server↔server) sealing posture (--uplink-sec). Atomic
	// for the same reason the two above are: an operator-visible switch must
	// not race the arrival goroutine that reads it. Zero value is
	// allow-plaintext, so a Server built without SetUplinkSec behaves exactly
	// as it did before this unit — byte-identically, including the wire.
	uplinkSec atomic.Int32

	// Agent builder: cross-compiles agent binaries with embedded config.
	builder *BuilderManager

	// Build profiles: reusable build configuration templates.
	profiles *ProfileManager

	// VirusTotal scanner: optional, for auto-scan after build and manual scan API.
	vtScanner *VirusTotalScanner

	// Task scheduler: delayed, recurring, and offline-queued tasks.
	tasks *TaskManager

	// Flow manager: server-side workflow orchestrator. Wired in via SetFlowsPath.
	flows *FlowManager

	// Flow dispatcher: runs flow steps. Wired in via SetFlowsPath.
	flowDispatcher *FlowDispatcher

	// Flow event store: NDJSON append-only log of survey events. Stubbed in A.2, full impl in A.5.
	flowEvents FlowEventStore

	// Flow templates: predefined flow definitions that can be instantiated.
	flowTemplates *TemplateManager

	// Sensor assignment manager: per-agent sensor enable/disable + args.
	sensorAssign *SensorAssignmentManager

	// File transfer manager: resumable chunked file transfers.
	transferMgr *TransferManager

	// Managed artifacts directory (P9-11). Builds, downloads, transfers and
	// update payloads all resolve through FilesDir — one directory in the
	// persistent /data volume, never /tmp, so a container recreate cannot
	// destroy a deliverable.
	filesMu        sync.RWMutex
	filesDir       string
	filesDirLogged bool
	filesKeep      int

	// Retention ledger (agent|name -> artifact records) and in-flight pins.
	artifactMu     sync.Mutex
	artifactLedger map[string][]artifactRecord
	inflightMu     sync.Mutex
	inflight       map[string]time.Time

	// uiWrapper wraps the mux with an embedded-frontend handler for serving
	// the React WebUI. When nil (frontend not built), Start/StartTLS uses
	// the mux directly.
	uiWrapper http.Handler

	// IP filtering: allowed CIDRs for WebUI/API routes. /ws is always open.
	// When empty or "0.0.0.0/0", filtering is disabled (allow all).
	allowedCIDRs   []*net.IPNet // user CIDRs + localhost
	ipFilterActive bool

	// P33-06 (§5.1, D-5): peers whose X-Forwarded-For header is honoured.
	// Empty (the default) = the header is never read; the peer address from
	// r.RemoteAddr is the only source. Set via SetTrustedProxyCIDR.
	trustedProxyCIDRs []*net.IPNet

	// IP blacklist: blocks specific IPs/CIDRs from ALL routes (including /ws).
	blacklistMu      sync.RWMutex
	blacklistedCIDRs []*net.IPNet

	// Login rate limiting: per-IP brute-force protection for /api/v1/login.
	loginLimiter *loginRateLimiter

	// Phase 4: relay registry — tracks connected relays for topology view
	relayMu sync.RWMutex
	relays  map[string]*relaySession // relayID → session

	// P31-11: revocation propagation counters (sent/received/applied/refused).
	// Read by the acceptance run and an operator surface; nothing branches on
	// it, and the deny path never consults it.
	revocationProp revocationPropagation

	// P21-08: per-link counters, keyed by relay id, deliberately outside
	// relaySession so a reconnect does not reset them. The zero value works.
	linkStats linkStatStore

	// P21-03: this server's own uplink. uplinkAddr is the loopback address
	// of the relay that carries us upstream; empty means no uplink is
	// configured and topology reports no uplink edge at all. uplinkLast is
	// the last successful status read, retained when the relay goes away so
	// a dead link renders as degraded with its last known peer.
	uplinkMu       sync.RWMutex
	uplinkAddr     string
	uplinkLast     *uplinkRelayStatus
	uplinkClient   *http.Client
	advertisedAddr string
	serverID       string
	serverName     string
	// P30-01: the machine id this server declares to peers, compared against
	// a peer's declared HostID to prove two registrations are one box. Empty
	// falls back to the hostname (ownHostID) — a claim that can be compared
	// beats no claim at all.
	hostID string

	// Phase 4 Step 11: forward policy — server-as-relay selective forwarding.
	// When this server is also running relay mode, agents with policy "relay"
	// have their traffic forwarded upstream. "local" = keep local only.
	forwardMu       sync.RWMutex
	forwardPolicies map[string]string // agentID → "local" | "relay" | "relay_all"
	// P28-35: set when forward_policies.json could not be loaded at
	// construction (malformed, unreadable, or carrying an unknown action).
	// Start/StartTLS refuse to serve on it: a server that comes up with an
	// empty policy map after a parse failure silently reverts every policy to
	// `local`, which is the defect this unit removes.
	forwardLoadErr error
	// P22-06: the -forward-all default. When true, an agent with NO explicit
	// policy behaves relay_all instead of local; explicit per-agent rows
	// always win. Read through forwardDefaultAll, set at boot.
	forwardAll bool
	// P22-06: open toggle-owned upstream links, keyed by the agent id the
	// operator addressed. Written by noteForwardLink/forgetForwardLink under
	// forwardMu. Distinct from the mirror (read-only record) and from
	// forwardArrival pipes (which own their links inside their goroutine).
	forwardLinks map[string]*ForwardedLink

	// P21-04: enforcement. forwarder is the uplink link this server dials
	// when a policy says forward; nil means no uplink, which makes this
	// server a chain root (relay/relay_all register locally there).
	// relayAllowlist is the P7-owned gate called before a relay's clients
	// are accepted. mirror is the read-only record of what was forwarded.
	forwarder    *UplinkForwarder
	forwarderID  string
	forwardURL   string
	forwardToken string
	// P30-11: the server id this server's forwarder links declare as their
	// owner. Empty means "not known" and the link falls back to this
	// server's own chain id. Set from the adopted peer record, because that
	// record's id is what the upstream lists this box's peer link under —
	// the only name a link can use that is guaranteed to match a node.
	forwardServerID string
	// P31-48: bumped by every DELIBERATE change of the uplink declaration
	// (a new target, a retire, a re-declaration). The re-dial schedule
	// captures it and abandons its dial if it moved, which is the only way to
	// close the window between "the timer decided to dial" and "the operator
	// retired the link" — checking s.forwarder is not enough, because
	// RetireForwarder deliberately leaves the TARGET in place.
	forwardGen     int64
	relayAllowlist RelayAllowlist
	mirror         mirrorStore
	forwardStats   forwardCounters

	// P31-48: the uplink re-dial schedule. Guarded by reconnMu, which is a
	// LEAF lock — it is never held while calling into the forwarder or into
	// forwardMu, and forwardMu is never held while taking it. The schedule
	// has at most one goroutine (uplinkReconnectLoop); cycles counts the live
	// ones so shutdown is a measurement, not a promise.
	reconnMu         sync.Mutex
	reconnBaseDur    time.Duration  // test pin; 0 = uplinkReconnectBase
	reconnCapDur     time.Duration  // test pin; 0 = uplinkReconnectCap
	reconnStop       chan struct{}  // created once, closed by stopUplinkReconnect
	reconnArm        chan struct{}  // wakes the loop; buffered 1
	reconnCancel     chan struct{}  // cancels the RUNNING schedule only
	reconnScheduling bool           // a schedule is running now
	reconnStopped    bool           // server is closing: never arm again
	reconnPending    bool           // an arming is waiting for the loop
	reconnPendingGen int64          // declaration generation that arming runs for
	reconnWG         sync.WaitGroup // waits for the loop goroutine
	reconnStats      uplinkReconnectStats
	reconnDelays     []time.Duration // the delays actually scheduled, ring

	// P31-161: the locally-landed direct clients that are waiting for an
	// uplink. DecideForward is applied at arrival; a client landed under rule
	// 1 (no uplink configured) was never re-evaluated, so it stayed local
	// until its own socket dropped. reparentPending is that waiting set,
	// reconcilePendingLandings re-applies the decision, and the loop below
	// runs it on a timer.
	reparentMu          sync.Mutex // LEAF lock: pending map + loop flags
	reparentPending     map[string]bool
	reparentReconcileMu sync.Mutex    // one reconcile pass at a time
	reparentStop        chan struct{} // closed by stopPendingReconcile (Close)
	reparentArm         chan struct{} // wakes the loop; buffered 1
	reparentLoopOn      bool          // the reconcile goroutine is running
	reparentClosed      bool          // server is closing: never arm again
	reparentPeriod      time.Duration // test pin; 0 = uplinkReconcileInterval
	reparentWG          sync.WaitGroup

	// P31-14A: the sealing tallies. A VALUE field, not a pointer and not in
	// secLedger — secLedger is created lazily so `off` allocates nothing, but a
	// counter that only exists once sealing happened cannot count the refusal
	// that happened because sealing was not admitted. The zero value of
	// atomic.Int64 is usable, so a Server that never seals still answers.
	secStats secCounters

	// P21-07: relay identity. relayIdentities is the persisted record
	// (fingerprints only); relaySecrets is the in-memory credential list per
	// relay (newest first, previous kept as rotation grace). Nothing in
	// relaySecrets is ever marshalled, logged, or returned.
	relayIdentityMu   sync.Mutex
	relayIdentities   map[string]*RelayIdentity
	relaySecrets      map[string][]string
	relayIdentityPath string

	// Phase 4 Step 13: E2E encryption manager (optional).
	// When active, incoming binary messages are decrypted and outgoing
	// messages are encrypted. Relays see only encrypted bytes.
	e2eMgr *cryptomanager.Manager

	// P8-07 (P8-02 §6): write-only credential vault, single-use handle
	// registry, and the redactor every sink in a credential call passes
	// through. credStore is opened lazily — see (*Server).credentials().
	credMu      sync.Mutex
	credStore   *CredentialStore
	credHandles *handleRegistry
	redactor    *Redactor

	// P8-10 (P8-02 §8.4): exec idempotency journal. Lazily opened on first
	// keyed exec so Server literals in tests keep working.
	idemMu    sync.Mutex
	idemStore *idempotencyStore

	// P8-10 (P8-02 §8.2): capability inventory cache, keyed by agent id.
	capsMu    sync.Mutex
	capsCache map[string]*capabilityInventory

	// P22-02: server inventory (GET /api/v1/servers). Lazy so Server literals
	// in tests keep working unchanged; one store, one lock, one document.
	invMu sync.Mutex
	inv   *serversStore

	// P17-02: peer backend (peers.go) — the process-wide manager and its
	// construction lock. Bootstrapped at Start and lazily on first peers
	// API touch.
	peersMu sync.Mutex
	peers   *peerManager
}

// startTime records when the server process began, used by /health for uptime.
var startTime = time.Now()

// NewServer creates a new server.
func NewServer(addr string, token string, registryPath string) *Server {
	reg := NewRegistry(registryPath)
	reg.StartStaleDetector()
	s := &Server{
		addr:            addr,
		token:           token,
		registry:        reg,
		sessions:        NewSessionManager(),
		proxy:           NewLLMProxy(),
		conns:           make(map[string]Conn),
		connWriteMu:     make(map[string]*sync.Mutex),
		pendingReqs:     make(map[string]chan protocol.Envelope),
		jobs:            make(map[string]*ServerJob),
		pendingUpdates:  make(map[string]*pendingUpdate),
		relays:          make(map[string]*relaySession),
		relayIdentities: make(map[string]*RelayIdentity),
		relaySecrets:    make(map[string][]string),
		forwardPolicies: make(map[string]string),
		tunnels:         make(map[string]*Tunnel),
		tokenExpiry:     make(map[string]time.Time),
		rotatedTokens:   make(map[string]string),
		tokenStop:       make(chan struct{}),
		proxies:         make(map[string]*ProxyEntry),
		operators:       NewOperatorManager(""),
		audit:           NewAuditLogger(""),
		enrollment:      NewEnrollmentManager(""),
		caManager:       NewCAManager(""),
		revokedAgents:   NewRevokedAgents(),
		identities:      NewAgentIdentities(),
		builder:         NewBuilderManager("", ""),
		profiles:        NewProfileManager(""),
		tasks:           NewTaskManager("", nil),
		transferMgr:     NewTransferManager(""),
		loginLimiter:    newLoginRateLimiter(),
		credHandles:     newHandleRegistry(),
		redactor:        NewRedactor(),
		capsCache:       make(map[string]*capabilityInventory),
		legacyKeys:      &legacyKeyLedger{byAgent: make(map[string]string)},
	}
	// P28-35: load persisted policies at CONSTRUCTION, before any caller can
	// acquire a listener. A load failure is retained and turns into a loud
	// refusal in Start/StartTLS: construction cannot return an error without
	// breaking every existing caller, and the one outcome that must never
	// happen is serving an empty map over a corrupt file.
	if err := s.loadForwardPolicies(); err != nil {
		s.forwardLoadErr = err
		log.Printf("[forward] REFUSING to serve: %v", err)
	}
	// P31-43: the deny set persists provenance per entry, so an operator-path
	// revocation records WHICH server decided. The accessor form matches every
	// other late-resolved identity in this server (ownServerID): the id is
	// resolved at boot by SetServerIdentity, after the set is constructed.
	s.revokedAgents.SetOriginSource(s.ownServerID)
	// P30-04: revocations are loaded at CONSTRUCTION for the same reason, and a
	// failure is retained twice over — the set marks itself compromised (so
	// IsRevoked refuses every arrival even on a Server built directly, bypassing
	// Start) and Start/StartTLS refuse to listen. A deny-list we cannot read is
	// not an empty deny-list.
	if err := s.loadRevokedAgents(); err != nil {
		s.revokedLoadErr = err
		log.Printf("[revoke] REFUSING to serve: %v", err)
	}
	// P31-09: the mint registry is loaded at CONSTRUCTION for the same reason.
	// A failure is retained twice over — denyDecision refuses every arrival while
	// the registry is compromised, and Start/StartTLS refuse to listen. An
	// identity map we cannot read is not an empty identity map.
	if err := s.loadAgentIdentities(); err != nil {
		s.identitiesLoadErr = err
		log.Printf("[identity] REFUSING to serve: %v", err)
	}
	// P31-13: the enrollment-side K2 bindings are loaded at CONSTRUCTION for the
	// same reason. A failure is retained and Start/StartTLS refuse to listen; a
	// server that cannot read its bindings cannot tell an enrolled agent from a
	// fresh one, so adopting a pin from whatever key arrives first would be an
	// inference dressed as a record. Record itself also refuses to write over the
	// unreadable document, so a Server built directly cannot erase it either.
	if err := s.loadAgentK2Bindings(); err != nil {
		s.k2LoadErr = err
		log.Printf("[k2-enroll] REFUSING to serve: %v", err)
	}
	// P33-05: the builder embeds the server CA (`ca_pem`) in every wss://
	// agent config, so it must read the same CA manager the TLS listener uses.
	s.builder.SetCAPEMProvider(func() ([]byte, error) { return s.builderCAPEM() })
	s.builder.SetWSSURLProvider(func() (string, error) { return s.builderWSSURL() })
	return s
}

// SetTLSHosts records the --tls-host SAN values so the builder can derive the
// server's wss:// endpoint (P33-05F). Called at boot before Start/StartTLS.
func (s *Server) SetTLSHosts(hosts []string) {
	s.tlsHosts = append([]string(nil), hosts...)
}

// canonicalHostname is the server's operator-facing full name: the first
// DNS name among --tls-host SAN values (P41-13). Empty when the server has
// only IP SANs or none; callers then keep the registration id as the name.
// Display alias only — never an identity key.
func (s *Server) canonicalHostname() string {
	for _, raw := range s.tlsHosts {
		h := strings.TrimSpace(raw)
		if h == "" || net.ParseIP(h) != nil {
			continue
		}
		return h
	}
	return ""
}

// errBuildNoLeafAnchor is the named refusal for a build on a require server
// served by an operator --cert-file/--key-file pair when the CA that would be
// embedded does not verify the served leaf and the leaf is not self-signed
// (P33-07F F3): silently emitting an unrelated CA is impossible.
var errBuildNoLeafAnchor = errors.New("build: --tls-posture require with --cert-file/--key-file but no CA signs the served leaf — pass --ca-dir before building agents")

// builderCAPEM returns the PEM trust anchor the builder embeds as `ca_pem`.
// Normally that is the CA manager's CA. On the require + operator cert-pair
// door the served leaf may not be signed by that CA, so the candidate anchor
// is verified against the served leaf with x509: a verifying CA is embedded;
// a self-signed leaf is embedded as its own anchor (after verifying it
// against itself); anything else refuses with errBuildNoLeafAnchor.
func (s *Server) builderCAPEM() ([]byte, error) {
	var anchor []byte
	if s.caManager != nil {
		anchor = s.caManager.CACertPEM()
	}
	if s.tlsPosture != TLSPostureRequire || s.certFile == "" || s.keyFile == "" {
		return anchor, nil
	}
	certBytes, err := os.ReadFile(s.certFile)
	if err != nil {
		return nil, fmt.Errorf("%w: read served leaf %s: %v", errBuildNoLeafAnchor, s.certFile, err)
	}
	block, rest := pem.Decode(certBytes)
	if block == nil || block.Type != "CERTIFICATE" {
		return nil, fmt.Errorf("%w: %s carries no certificate PEM", errBuildNoLeafAnchor, s.certFile)
	}
	leaf, err := x509.ParseCertificate(block.Bytes)
	if err != nil {
		return nil, fmt.Errorf("%w: parse served leaf: %v", errBuildNoLeafAnchor, err)
	}
	interPool := x509.NewCertPool()
	for {
		b, r := pem.Decode(rest)
		if b == nil {
			break
		}
		rest = r
		if c, perr := x509.ParseCertificate(b.Bytes); perr == nil {
			interPool.AddCert(c)
		}
	}
	verify := func(pool *x509.CertPool) error {
		_, verr := leaf.Verify(x509.VerifyOptions{
			Roots:         pool,
			Intermediates: interPool,
			KeyUsages:     []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
		})
		return verr
	}
	if len(anchor) > 0 {
		pool := x509.NewCertPool()
		if pool.AppendCertsFromPEM(anchor) && verify(pool) == nil {
			return anchor, nil
		}
	}
	// Self-signed operator leaf: it is its own trust anchor.
	if len(leaf.RawIssuer) == len(leaf.RawSubject) && string(leaf.RawIssuer) == string(leaf.RawSubject) &&
		leaf.CheckSignature(leaf.SignatureAlgorithm, leaf.RawTBSCertificate, leaf.Signature) == nil {
		pool := x509.NewCertPool()
		pool.AddCert(leaf)
		if verify(pool) == nil {
			return pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: leaf.Raw}), nil
		}
	}
	return nil, errBuildNoLeafAnchor
}

// errBuildNoTLSHost is the named refusal for a build on a require server
// whose TLS host resolution produced no usable host (P33-05FH, gate P33-05GG
// R1/R2): the builder never passes a plaintext request URL through there.
var errBuildNoTLSHost = errors.New("build: --tls-posture require but no TLS host resolves — refusing to build an agent without a verifiable wss endpoint")

// builderWSSURL builds the server's wss:// endpoint from the SAME host
// resolution the leaf certificate was issued with: classifyTLSHosts over the
// same inputs (--tls-host values, --addr, TLSFallbackHost(advertised-addr)),
// first DNS name else first IP. An unspecified host is never emitted; when
// posture is require and no host resolves it returns errBuildNoTLSHost so
// generateConfigB64 refuses instead of passing the request URL through.
// Empty URL + nil error when no TLS posture is active.
func (s *Server) builderWSSURL() (string, error) {
	if s.tlsPosture != TLSPostureRequire {
		return "", nil
	}
	sans, err := classifyTLSHosts(s.tlsHosts, s.addr, TLSFallbackHost(strings.TrimSpace(s.advertisedAddr)))
	if err != nil {
		return "", fmt.Errorf("%w: %v", errBuildNoTLSHost, err)
	}
	host := ""
	if len(sans.DNS) > 0 {
		host = sans.DNS[0]
	} else if len(sans.IPs) > 0 {
		host = sans.IPs[0].String()
	}
	if tlsHostUnspecified(host) {
		return "", errBuildNoTLSHost
	}
	listen := s.tlsAddr
	if listen == "" {
		listen = s.addr
	}
	_, port, err := net.SplitHostPort(listen)
	if err != nil || port == "" {
		return "", errBuildNoTLSHost
	}
	return "wss://" + net.JoinHostPort(host, port) + "/ws", nil
}

// NewServerWithRateLimit creates a new server with an explicit rate-limit
// configuration applied to the LLM proxy. Pass a RateLimitConfig whose zero
// values fall back to the proxy defaults (10 req/s, burst 20, max 5
// concurrent).
func NewServerWithRateLimit(addr string, token string, registryPath string, rlCfg RateLimitConfig) *Server {
	srv := NewServer(addr, token, registryPath)
	srv.rateLimit = NewRateLimiter(rlCfg.RatePerSec, rlCfg.Burst, rlCfg.MaxConcurrent)
	srv.proxy.SetRateLimiter(srv.rateLimit)
	return srv
}

// NewServerWithTLS creates a new server configured for TLS. certFile/keyFile
// are the server's TLS certificate and key. clientCAFile, when non-empty,
// enables TLS mutual authentication: clients must present a certificate
// signed by that CA or the TLS handshake is rejected. The returned server is
// started with StartTLS.
func NewServerWithTLS(addr string, token string, registryPath string, certFile string, keyFile string, clientCAFile string) *Server {
	srv := NewServer(addr, token, registryPath)
	srv.certFile = certFile
	srv.keyFile = keyFile
	srv.clientCAFile = clientCAFile
	return srv
}

// NewServerWithTLSRateLimit creates a new TLS server with an explicit
// rate-limit configuration. It is the TLS + rate-limiting combination of
// NewServerWithRateLimit and NewServerWithTLS.
func NewServerWithTLSRateLimit(addr string, token string, registryPath string, certFile string, keyFile string, clientCAFile string, rlCfg RateLimitConfig) *Server {
	srv := NewServerWithTLS(addr, token, registryPath, certFile, keyFile, clientCAFile)
	srv.rateLimit = NewRateLimiter(rlCfg.RatePerSec, rlCfg.Burst, rlCfg.MaxConcurrent)
	srv.proxy.SetRateLimiter(srv.rateLimit)
	return srv
}

// SetVersion sets the server build version string (shown in health/topology API).
func (s *Server) SetVersion(v string) {
	s.version = v
}

// SetForwardPolicy sets the forwarding policy for an agent (Step 11: server-as-relay).
// "relay" = forward this agent's traffic upstream through the relay.
// "local" = keep this agent local only (do not forward upstream).
//
// P28-35: this is now the DURABLE setter. The row is written to
// <store dir>/forward_policies.json BEFORE it is applied in memory, so a
// setting the API reports as accepted is one a restart will read back. A
// failed write returns an error and leaves the in-memory row untouched —
// the alternative (apply, then discover the write failed) is exactly the
// "succeeds now, vanishes on restart" defect this unit removes.
//
// Persistence is disabled (no store dir configured, e.g. a Server literal in
// a test) rather than faked: the log says "in memory only" in that case.
func (s *Server) SetForwardPolicy(agentID string, action string) error {
	if !IsValidForwardAction(action) {
		return fmt.Errorf("forward policy for %s: action must be 'local', 'relay' or 'relay_all', got %q", agentID, action)
	}
	path := s.forwardPoliciesPath()
	s.forwardMu.Lock()
	defer s.forwardMu.Unlock()
	if s.forwardPolicies == nil {
		s.forwardPolicies = make(map[string]string)
	}
	if path != "" {
		// The candidate document is the map that WOULD result. Building it
		// costs one map copy on an operator action and keeps the invariant
		// simple: on disk and in memory agree, or the call failed.
		candidate := make(map[string]string, len(s.forwardPolicies)+1)
		for id, pol := range s.forwardPolicies {
			candidate[id] = pol
		}
		candidate[agentID] = action
		if err := s.saveForwardPoliciesLocked(path, candidate); err != nil {
			return fmt.Errorf("forward policy %s for %s NOT applied: %w", action, agentID, err)
		}
	}
	s.forwardPolicies[agentID] = action
	if path != "" {
		log.Printf("[server] forward policy persisted: agent=%s action=%s path=%s", agentID, action, path)
	} else {
		log.Printf("[server] forward policy set: agent=%s action=%s (in memory only: no store dir configured)", agentID, action)
	}
	return nil
}

// GetForwardPolicy returns the forwarding policy for an agent.
// P22-06: the UNTAGGED default is "local" — an untagged neighbour is never
// forwarded by inheritance, so `relay` keeps its documented meaning (only
// the tagged client). A server-wide -forward-all flag (SetForwardDefaultAll)
// flips the untagged default to relay_all for operators who want every
// client forwarded; explicit per-agent rows always win over it.
func (s *Server) GetForwardPolicy(agentID string) string {
	s.forwardMu.RLock()
	policy, ok := s.forwardPolicies[agentID]
	all := s.forwardAll
	s.forwardMu.RUnlock()
	if ok {
		return policy
	}
	if all {
		return PolicyRelayAll
	}
	return PolicyLocal
}

// GetForwardPolicies returns a snapshot of all forward policies.
func (s *Server) GetForwardPolicies() map[string]string {
	s.forwardMu.RLock()
	defer s.forwardMu.RUnlock()
	result := make(map[string]string, len(s.forwardPolicies))
	for k, v := range s.forwardPolicies {
		result[k] = v
	}
	return result
}

// SetE2E enables or disables end-to-end encryption (Step 13).
// When enabled with a non-empty token, all agent↔server traffic is
// encrypted with AES-GCM using a key derived from the token.
func (s *Server) SetE2E(token string, enabled bool) {
	s.e2eMgr = cryptomanager.NewManager(token, enabled)
	// P8-07: the handle registry and redactor are process-wide; the store is
	// opened on first use so an unconfigured server never touches /var/lib.
	s.credHandles = newHandleRegistry()
	s.redactor = NewRedactor()
	if s.e2eMgr.CipherError() != nil {
		// P23-14 (b): an enabled-but-broken posture is a loud startup error,
		// never a silent plaintext server. SetE2E still installs the manager
		// (the WS paths fail closed on it), but the log names the failure —
		// and the entrypoints check the same error before serving.
		log.Printf("[server] E2E REQUESTED BUT KEY CONSTRUCTION FAILED: %v — plaintext is REFUSED on the WS paths, not silently accepted", s.e2eMgr.CipherError())
	}
	if s.e2eMgr.IsActive() {
		log.Printf("[server] E2E encryption enabled (AES-256-GCM)")
	}
}

// E2ECipherError reports the key-construction failure of an enabled E2E
// posture (P23-14 b), so an entrypoint can fail loud at startup instead of
// serving a server whose WS paths will refuse every frame. nil when E2E is
// disabled or the cipher built cleanly.
func (s *Server) E2ECipherError() error {
	if s.e2eMgr == nil {
		return nil
	}
	return s.e2eMgr.CipherError()
}

// SetTokenTTL configures the server-side token rotation interval. When ttl > 0
// the server runs a background goroutine that proactively rotates each
// connected agent's token ttl before it expires. A ttl of 0 disables
// rotation. Must be called before Start/StartTLS.
func (s *Server) SetTokenTTL(ttl time.Duration) {
	s.tokenTTL = ttl
}

// ValidateTokenTTL is the P19-01 hardening rule for the token-rotation
// interval. An explicitly-passed --token-ttl=0 disables proactive rotation
// entirely and is refused unless the operator also passes the explicit
// opt-out; the flag-not-set case and the 24h default are unchanged. Shared by
// both server entrypoints (cmd/probe serve, cmd/probe-server) so the two
// mains cannot drift.
func ValidateTokenTTL(ttlSet bool, ttl time.Duration, allowZero bool) error {
	if ttlSet && ttl == 0 && !allowZero {
		return fmt.Errorf("--token-ttl=0 disables token rotation; pass --allow-disabled-token-ttl to accept this explicitly")
	}
	return nil
}

// SetAllowedCIDR configures IP filtering for WebUI/API HTTP routes. Only
// requests from the given CIDR(s) (plus localhost) are allowed. The /ws
// WebSocket endpoint is always open from any IP. When cidr is empty or
// "0.0.0.0/0", filtering is disabled (allow all). Supports comma-separated
// CIDRs (e.g., "100.64.0.0/10,10.10.10.0/24"). Must be called before
// Start/StartTLS.
func (s *Server) SetAllowedCIDR(cidr string) {
	if cidr == "" || cidr == "0.0.0.0/0" {
		s.ipFilterActive = false
		return
	}
	s.allowedCIDRs = nil
	for _, c := range strings.Split(cidr, ",") {
		c = strings.TrimSpace(c)
		if c == "" {
			continue
		}
		_, ipNet, err := net.ParseCIDR(c)
		if err != nil {
			log.Printf("[server] WARNING: invalid --allowed-cidr %q: %v — skipping", c, err)
			continue
		}
		s.allowedCIDRs = append(s.allowedCIDRs, ipNet)
	}
	if len(s.allowedCIDRs) == 0 {
		log.Printf("[server] WARNING: no valid CIDRs in --allowed-cidr %q — IP filtering disabled", cidr)
		s.ipFilterActive = false
		return
	}
	s.ipFilterActive = true

	// Always allow localhost. Do NOT allow 172.16.0.0/12 because Docker NAT
	// makes external requests appear from that range, bypassing the filter.
	for _, localCIDR := range []string{"127.0.0.0/8", "::1/128"} {
		_, ln, err := net.ParseCIDR(localCIDR)
		if err == nil {
			s.allowedCIDRs = append(s.allowedCIDRs, ln)
		}
	}
	log.Printf("[server] IP filtering enabled: allowed CIDRs %s (+ localhost)", cidr)
}

// clientIP extracts the client IP from a request: the host part of
// r.RemoteAddr.
//
// P33-06 (§5.1 of the P33-02 TLS design, D-5): X-Forwarded-For is a header the
// caller chooses, so it is consulted ONLY when the peer itself (the
// RemoteAddr host) is inside --trusted-proxy-cidr (SetTrustedProxyCIDR). With
// the default (empty trusted set) the header is never read: an untrusted
// request that carries it is evaluated as its own address and one log line
// names the dropped value and the peer it came from.
func (s *Server) clientIP(r *http.Request) string {
	// Strip port from RemoteAddr.
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		host = r.RemoteAddr
	}
	xff := r.Header.Get("X-Forwarded-For")
	if xff == "" {
		return host
	}
	if !s.isTrustedProxy(host) {
		warnIgnoredXFF(r, xff, host)
		return host
	}
	// A trusted peer's header: use the first IP in the list (closest to the
	// client).
	for _, ip := range strings.Split(xff, ",") {
		ip = strings.TrimSpace(ip)
		if ip != "" {
			return ip
		}
	}
	return host
}

// SetTrustedProxyCIDR configures the peers whose X-Forwarded-For header
// clientIP honours (P33-06, §5.1). Comma-separated CIDRs, same parsing rules
// as SetAllowedCIDR. Empty (the default) means the header is NEVER read.
// Must be called before Start/StartTLS.
func (s *Server) SetTrustedProxyCIDR(cidr string) {
	s.trustedProxyCIDRs = nil
	for _, c := range strings.Split(cidr, ",") {
		c = strings.TrimSpace(c)
		if c == "" {
			continue
		}
		// A bare IP is a single-host CIDR: the design's own example is
		// --trusted-proxy-cidr 10.10.10.1 (no mask).
		if !strings.Contains(c, "/") {
			if ip := net.ParseIP(c); ip != nil {
				if ip.To4() != nil {
					c += "/32"
				} else {
					c += "/128"
				}
			}
		}
		_, ipNet, err := net.ParseCIDR(c)
		if err != nil {
			log.Printf("[server] WARNING: invalid --trusted-proxy-cidr %q: %v — skipping", c, err)
			continue
		}
		s.trustedProxyCIDRs = append(s.trustedProxyCIDRs, ipNet)
	}
	if len(s.trustedProxyCIDRs) > 0 {
		log.Printf("[server] IP filter: trusting X-Forwarded-For from proxies in %s", cidr)
	}
}

// isTrustedProxy reports whether host (a bare IP) is inside
// --trusted-proxy-cidr. An empty set trusts nobody.
func (s *Server) isTrustedProxy(host string) bool {
	ip := net.ParseIP(host)
	if ip == nil {
		return false
	}
	for _, cidr := range s.trustedProxyCIDRs {
		if cidr.Contains(ip) {
			return true
		}
	}
	return false
}

// xffWarnOnceKey carries a per-request flag through the middleware chain so the
// "ignoring X-Forwarded-For" line is emitted at most once per request even
// though clientIP is called by more than one layer (blacklist, IP filter, the
// login handler).
type xffWarnOnceKey struct{}

// withXFFWarnOnce attaches the per-request flag when the request carries the
// header. Called by the outermost middleware so every inner layer sees the same
// flag.
func withXFFWarnOnce(r *http.Request) *http.Request {
	if r.Header.Get("X-Forwarded-For") == "" {
		return r
	}
	return r.WithContext(context.WithValue(r.Context(), xffWarnOnceKey{}, &atomic.Bool{}))
}

// warnIgnoredXFF logs, at most once per request, that a client-supplied header
// was dropped because the peer is not in --trusted-proxy-cidr.
func warnIgnoredXFF(r *http.Request, xff, host string) {
	if st, ok := r.Context().Value(xffWarnOnceKey{}).(*atomic.Bool); ok && st != nil {
		if !st.CompareAndSwap(false, true) {
			return
		}
	}
	log.Printf("[server] IP filter: ignoring X-Forwarded-For %q from untrusted peer %s", xff, host)
}

// isIPAllowed checks whether the given IP is within any allowed CIDR
// (primary CIDRs + localhost).
func (s *Server) isIPAllowed(ipStr string) bool {
	if !s.ipFilterActive {
		return true
	}
	ip := net.ParseIP(ipStr)
	if ip == nil {
		return false
	}
	// Check all allowed ranges (user CIDRs + localhost).
	for _, cidr := range s.allowedCIDRs {
		if cidr.Contains(ip) {
			return true
		}
	}
	return false
}

// ipFilterMiddleware wraps an http.Handler with IP filtering. The /ws path
// is always allowed (probe clients connect from the internet). All other
// paths are filtered by the configured allowed CIDR.
func (s *Server) ipFilterMiddleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// WebSocket endpoint is always open.
		if r.URL.Path == "/ws" || strings.HasPrefix(r.URL.Path, "/ws/") {
			next.ServeHTTP(w, r)
			return
		}
		if !s.ipFilterActive {
			next.ServeHTTP(w, r)
			return
		}
		ip := s.clientIP(r)
		if !s.isIPAllowed(ip) {
			log.Printf("[server] IP filter: 403 %s for %s", ip, r.URL.Path)
			http.Error(w, "forbidden", http.StatusForbidden)
			return
		}
		next.ServeHTTP(w, r)
	})
}

// registerRoutes sets up all HTTP routes on the server's mux. Called once
// by both Start and StartTLS to avoid route registration duplication.
func (s *Server) registerRoutes() {
	// WebSocket endpoint
	s.mux.HandleFunc("/ws", s.handleWebSocket)
	// Health endpoint
	s.mux.HandleFunc("/health", s.handleHealth)
	// HTTP API endpoints (legacy — kept for backward compatibility)
	s.mux.HandleFunc("/api/agents", s.handleListAgents)
	s.mux.HandleFunc("/api/agent/", s.handleAgentRoute)
	// File download endpoint (serves files from the managed artifacts directory)
	s.mux.HandleFunc("/download/", s.handleFileDownload)
	// Also serve downloads under /api/download/ for Docker proxy compatibility
	s.mux.HandleFunc("/api/download/", s.handleFileDownload)
	s.mux.HandleFunc("/logreport/", s.handleLogReportProxy)

	// REST API v1 — versioned, consistent response format, Go 1.22 patterns.
	s.registerV1Routes()

	// P17-02: peers CRUD + action (spec §2) — the six routes.
	s.registerPeersRoutes()

	// OpenAPI 3.0 specification endpoint.
	s.mux.HandleFunc("GET /openapi.json", s.handleOpenAPI)

	// Embedded React WebUI — SPA fallback for non-API routes.
	s.registerUI()
}

// Start begins listening for WebSocket and HTTP connections.
func (s *Server) Start() error {
	if err := s.forwardLoadErr; err != nil {
		// P28-35: a policy file we could not read is a refusal to serve, not a
		// silent empty map. Coming up here would revert every policy to `local`
		// while the operator believes the document still describes the fleet.
		return fmt.Errorf("forward policy load failed, refusing to serve: %w", err)
	}
	if err := s.revokedLoadErr; err != nil {
		// P30-04: same rule for the deny-list, and the stakes are one-way. A
		// server that listens with an unreadable revocation document admits an
		// agent an operator already removed.
		return fmt.Errorf("revocation state load failed, refusing to serve: %w", err)
	}
	if err := s.identitiesLoadErr; err != nil {
		// P31-09: and the same rule again for the mint registry. An identity
		// map we cannot read cannot prove that an arriving id is not the
		// composed spelling of a revoked agent, so listening over it would
		// serve a deny list with a hole in the union.
		return fmt.Errorf("mint registry load failed, refusing to serve: %w", err)
	}
	if err := s.k2LoadErr; err != nil {
		// P31-38: and the fourth loader, which P31-13 shipped without a
		// listener check. A compromised binding document no longer feeds the
		// pin table (loadFrom is all-or-nothing), but serving over it would
		// still mean the enrolment RECORD is unreadable: every arriving agent
		// would look like a fresh one, and every enrolment would answer
		// ENROLL_K2_NOT_PERSISTED against a document the operator cannot see.
		// Refusing to listen makes the two surfaces agree.
		return fmt.Errorf("k2 binding load failed, refusing to serve: %w", err)
	}
	s.mux = http.NewServeMux()
	s.registerRoutes()

	// P31-07: resolve the published id from the store BEFORE any listener
	// exists. A server that reaches here has already opened its store, so
	// peer_hello and the chain ids never fall back to the host name.
	s.ensureServerIdentity()

	// Wrap mux with UI handler if the frontend was embedded, then apply
	// middleware layers: security headers → blacklist → IP filter → handler.
	handler := http.Handler(s.mux)
	if s.uiWrapper != nil {
		handler = s.uiWrapper
	}
	handler = s.ipFilterMiddleware(handler)
	handler = s.blacklistMiddleware(handler)
	handler = s.securityHeadersMiddleware(handler)

	s.srv = &http.Server{
		Addr:    s.addr,
		Handler: handler,
	}

	// Start proactive token rotation if a TTL was configured.
	s.StartTokenRotation()

	// Start the task scheduler background goroutine.
	s.tasks.Start()

	// P12-03: ask the agents, do not assume. The ping probe is what turns
	// "the socket exists" into "the agent answers".
	s.StartAgentPingProbe()

	// P17-02: peer backend bootstrap (spec §5). Spawns are staggered
	// goroutines; this call never blocks and boot never waits on a peer.
	go s.bootstrapPeers()

	// Shutdown hook: when the http server returns (graceful shutdown or
	// crash), drain the flow event store and stop the flow scheduler.
	s.srv.RegisterOnShutdown(func() {
		if s.flowEvents != nil {
			s.flowEvents.Stop()
		}
		if s.flows != nil {
			s.flows.Stop()
		}
	})

	log.Printf("[server] starting on %s", s.addr)
	return s.srv.ListenAndServe()
}

// StartTLS begins listening with TLS. When the server was constructed with a
// clientCAFile (via NewServerWithTLS), the TLS config requires and verifies
// client certificates (mTLS). certFile/keyFile override the server's stored
// cert/key paths when non-empty.
func (s *Server) StartTLS(certFile, keyFile string) error {
	if err := s.forwardLoadErr; err != nil {
		// P28-35: same refusal as Start — no listener, no TLS handshake, and
		// the path is named in the error.
		return fmt.Errorf("forward policy load failed, refusing to serve: %w", err)
	}
	if err := s.revokedLoadErr; err != nil {
		// P30-04: no listener and no TLS handshake over an unreadable
		// deny-list, for the same reason Start refuses.
		return fmt.Errorf("revocation state load failed, refusing to serve: %w", err)
	}
	if err := s.identitiesLoadErr; err != nil {
		// P31-09: no listener and no TLS handshake over an unreadable mint
		// registry, for the same reason Start refuses.
		return fmt.Errorf("mint registry load failed, refusing to serve: %w", err)
	}
	if err := s.k2LoadErr; err != nil {
		// P31-38: no listener and no TLS handshake over an unreadable K2
		// binding document, for the same reason Start refuses — the two
		// listeners must agree on what makes a server unfit to serve.
		return fmt.Errorf("k2 binding load failed, refusing to serve: %w", err)
	}
	if certFile != "" {
		s.certFile = certFile
	}
	if keyFile != "" {
		s.keyFile = keyFile
	}

	s.mux = http.NewServeMux()

	tlsConfig := &tls.Config{
		MinVersion: tls.VersionTLS13,
	}
	// mTLS: require and verify client certificates when a client CA is configured.
	if s.clientCAFile != "" {
		caCert, err := os.ReadFile(s.clientCAFile)
		if err != nil {
			return fmt.Errorf("read client CA: %w", err)
		}
		caCertPool := x509.NewCertPool()
		if !caCertPool.AppendCertsFromPEM(caCert) {
			return fmt.Errorf("failed to parse client CA")
		}
		tlsConfig.ClientAuth = tls.RequireAndVerifyClientCert
		tlsConfig.ClientCAs = caCertPool
	}

	s.registerRoutes()

	// P31-07: same init-time resolution as Start, before the handler wrap and
	// the TLS listener (ordering parity with Start).
	s.ensureServerIdentity()

	// Wrap mux with UI handler if the frontend was embedded, then apply
	// middleware layers: security headers → blacklist → IP filter → handler.
	handler := http.Handler(s.mux)
	if s.uiWrapper != nil {
		handler = s.uiWrapper
	}
	handler = s.ipFilterMiddleware(handler)
	handler = s.blacklistMiddleware(handler)
	handler = s.securityHeadersMiddleware(handler)

	// P33-04: under --tls-posture require the TLS listener is s.tlsAddr when
	// --tls-addr was given, else --addr. --tls-addr NEVER binds a plaintext
	// listener; the plaintext side exists only under --tls-transition.
	listenAddr := s.addr
	if s.tlsAddr != "" {
		listenAddr = s.tlsAddr
	}
	s.srv = &http.Server{
		Addr:      listenAddr,
		Handler:   handler,
		TLSConfig: tlsConfig,
	}

	// Start proactive token rotation if a TTL is configured.
	s.StartTokenRotation()

	// Start the task scheduler background goroutine.
	s.tasks.Start()

	// P12-03: ask the agents, do not assume. The ping probe is what turns
	// "the socket exists" into "the agent answers".
	s.StartAgentPingProbe()

	// P17-02: peer backend bootstrap (spec §5) — parity with Start. A TLS
	// server restart must dial its persisted default_peers exactly like a
	// plaintext one; skipping this left the field server with no peers after
	// a restart. Spawns are staggered goroutines; this call never blocks.
	go s.bootstrapPeers()

	// Shutdown hook parity with Start: drain the flow event store and stop
	// the flow scheduler when the TLS http server returns.
	s.srv.RegisterOnShutdown(func() {
		if s.flowEvents != nil {
			s.flowEvents.Stop()
		}
		if s.flows != nil {
			s.flows.Stop()
		}
	})

	// P33-04: transition mode keeps the plaintext listener on --addr open
	// beside TLS (design §2, the T1 rollout window). The warning names both
	// addresses; without --tls-transition there is no plaintext listener.
	if s.tlsTransition {
		s.plainSrv = &http.Server{Addr: s.addr, Handler: handler}
		log.Printf("[tls] WARNING: transition mode — plaintext listener %s is OPEN alongside TLS %s; --tls-transition must be removed to close it", s.addr, listenAddr)
		go func() {
			if err := s.plainSrv.ListenAndServe(); err != nil && err != http.ErrServerClosed {
				log.Printf("[tls] transition plaintext listener stopped: %v", err)
			}
		}()
	}

	mode := "TLS"
	if s.clientCAFile != "" {
		mode = "TLS+mTLS"
	}
	log.Printf("[server] starting %s on %s", mode, listenAddr)
	// P33-04: the TLS listener must not answer plaintext (design A2e: a
	// plaintext curl on the TLS port gets 000, not net/http's 400). The sniff
	// listener closes non-handshake first bytes before the TLS layer replies.
	ln, err := net.Listen("tcp", listenAddr)
	if err != nil {
		return err
	}
	return s.srv.ServeTLS(tlsSniffListener{Listener: ln}, s.certFile, s.keyFile)
}

// Close shuts down the server, stops the stale-detector goroutine, and stops
// the token rotation goroutine (if running). Closes all tunnels.
func (s *Server) Close() error {
	// Close all tunnels
	s.tunnelMu.Lock()
	for _, t := range s.tunnels {
		t.Close()
	}
	s.tunnels = make(map[string]*Tunnel)
	s.tunnelMu.Unlock()

	s.registry.Stop()
	// Stop the token rotation goroutine and wait for it to drain.
	close(s.tokenStop)
	s.tokenWG.Wait()
	// Stop the task scheduler background goroutine.
	s.tasks.Stop()
	// P31-48: stop the uplink re-dial schedule and WAIT for its goroutine.
	// Without the wait a schedule that is asleep in its backoff outlives the
	// server, which is the goroutine that makes a test suite hang.
	s.stopUplinkReconnect()
	// P31-161: and the uplink-up reconcile loop, for the same reason.
	s.stopPendingReconcile()
	if s.plainSrv != nil {
		_ = s.plainSrv.Close()
	}
	if s.srv != nil {
		return s.srv.Close()
	}
	return nil
}

// SetOperatorPath configures persistent operator storage. When set,
// operators are loaded from / persisted to the given file path. Must be
// called before Start/StartTLS.
func (s *Server) SetOperatorPath(path string) {
	s.operators = NewOperatorManager(path)
}

// Operators returns the server's OperatorManager, allowing callers to create
// default operators, check IsEmpty, etc.
func (s *Server) Operators() *OperatorManager {
	return s.operators
}

// SetAuditPath configures persistent audit logging. When set, every
// forwarded command is appended to the given JSONL file. Must be called
// before Start/StartTLS.
func (s *Server) SetAuditPath(path string) {
	s.audit = NewAuditLogger(path)
}

// SetEnrollmentPath configures persistent enrollment token storage.
// When set, enrollment tokens are loaded from / persisted to the given
// file path. Must be called before Start/StartTLS.
func (s *Server) SetEnrollmentPath(path string) {
	s.enrollment = NewEnrollmentManager(path)
}

// SetRotatedTokensPath configures persistent rotated-token storage (P19-06).
// When set, the rotatedTokens map is loaded from the file at construction of
// the store and every subsequent rotation is mirrored there atomically, so a
// server restart no longer empties the slot (P19-05R F1). Must be called
// before Start/StartTLS. Empty path = persistence off (test rigs).
func (s *Server) SetRotatedTokensPath(path string) {
	s.rotatedTokenStore = newRotatedTokenStore(path)
	if s.rotatedTokens == nil {
		s.rotatedTokens = make(map[string]string)
	}
	s.rotatedTokenStore.postLoad(s.rotatedTokens, &s.tokenMu)
}

// SetCADir configures the directory where the server CA (self-signed cert
// + key) is stored. The CA is generated on first run and used to sign
// per-agent certificates during enrollment. Must be called before
// Start/StartTLS.
func (s *Server) SetCADir(dir string) {
	s.caManager = NewCAManager(dir)
	if s.builder != nil {
		s.builder.SetCAPEMProvider(func() ([]byte, error) { return s.builderCAPEM() })
		s.builder.SetWSSURLProvider(func() (string, error) { return s.builderWSSURL() })
	}
}

// SetBuilderPath configures persistent build storage. When set, build
// records are loaded from / persisted to the given file path. Must be
// called before Start/StartTLS.
func (s *Server) SetBuilderPath(path, outputDir string) {
	s.builder = NewBuilderManager(path, outputDir)
	if s.caManager != nil {
		s.builder.SetCAPEMProvider(func() ([]byte, error) { return s.builderCAPEM() })
	}
	s.builder.SetWSSURLProvider(func() (string, error) { return s.builderWSSURL() })
}

// SetBuilderGoPath overrides the go binary path used for cross-compilation.
func (s *Server) SetBuilderGoPath(path string) {
	if s.builder != nil {
		s.builder.SetGoBinPath(path)
	}
}

// SetBuilderClientPkg overrides the client package path for cross-compilation.
func (s *Server) SetBuilderClientPkg(pkg string) {
	if s.builder != nil {
		s.builder.SetClientPkg(pkg)
	}
}

// SetProfilesPath configures persistent build profile storage. When set,
// profiles are loaded from / persisted to the given file path. Must be
// called before Start/StartTLS.
func (s *Server) SetProfilesPath(path string) {
	s.profiles = NewProfileManager(path)
}

// SetVTAPIKey configures the VirusTotal scanner with the given API key.
// When set, builds are automatically scanned after completion and the
// manual VT scan API endpoints are available. Must be called before
// Start/StartTLS.
func (s *Server) SetVTAPIKey(apiKey string) {
	if apiKey == "" {
		return
	}
	s.vtScanner = NewVirusTotalScanner(apiKey)
	s.builder.SetVTScanner(s.vtScanner)
}

// SetTasksPath configures persistent task storage. When set, scheduled tasks
// are loaded from / persisted to the given file path and the background
// scheduler goroutine forwards pending tasks to connected agents. Must be
// called before Start/StartTLS.
func (s *Server) SetTasksPath(path string) {
	s.tasks = NewTaskManager(path, s)
}

// SetFlowsPath initializes the FlowManager, FlowDispatcher, and FlowEventStore
// bound to this server. Called before Start/StartTLS. Template directory is
// derived from the flows path (e.g. flows.json → ../flowtemplates/).
func (s *Server) SetFlowsPath(path string) {
	s.flows = NewFlowManager(path, s)
	s.flowDispatcher = NewFlowDispatcher(s)
	// Start the flow scheduler so recurring/delayed triggers fire.
	s.flows.Start()
	// Derive the events path from the flows path by replacing the extension.
	// This keeps flow state and events colocated by default.
	eventsPath := path + ".events.ndjson"
	if dir := filepath.Dir(path); dir != "" {
		// If flows are stored under /data/runtime, put events under /data/logs.
		// This avoids filling the runtime volume with event data.
		if filepath.Base(dir) == "runtime" {
			eventsPath = filepath.Join(filepath.Dir(dir), "logs", filepath.Base(path)+".events.ndjson")
		}
	}
	s.flowEvents = NewNDEventStore(eventsPath)
	// Templates live in a sibling directory.
	templatesDir := path
	if dir := filepath.Dir(path); dir != "" {
		templatesDir = filepath.Join(dir, "flowtemplates")
	}
	s.flowTemplates = NewTemplateManager(templatesDir)
	// Sensor assignment store lives alongside flows.
	assignPath := path + ".sensors.json"
	s.sensorAssign = NewSensorAssignmentManager(assignPath)
}

// SetTransferPath configures persistent file transfer state. When set,
// transfer records are loaded from / persisted to the given file path so
// transfers can survive server restart. Must be called before Start/StartTLS.
func (s *Server) SetTransferPath(path string) {
	s.transferMgr = NewTransferManager(path)
}

// operatorContextKey is the context key used to store the authenticated
// operator in the request context.
type operatorContextKey struct{}

// operatorFromContext extracts the operator from the request context, or
// returns nil if no operator was set.
func operatorFromContext(r *http.Request) *Operator {
	if v := r.Context().Value(operatorContextKey{}); v != nil {
		if op, ok := v.(*Operator); ok {
			return op
		}
	}
	return nil
}

// operatorIDFromRequest is a convenience wrapper that returns the operator ID
// from the request context, or "" if no operator was set.
func operatorIDFromRequest(r *http.Request) string {
	if op := operatorFromContext(r); op != nil {
		return op.ID
	}
	return ""
}

// checkOperatorAuth extracts the bearer token from the Authorization header,
// looks up the operator by token, and checks whether the operator's role
// permits the requested action. When no operators are configured (IsEmpty),
// it falls back to the legacy token-based auth (checkAPIAuth). Returns the
// operator and true on success, or nil and false on failure.
func (s *Server) checkOperatorAuth(r *http.Request, action string) (*Operator, bool) {
	// Fall back to legacy token auth when no operators are configured.
	if s.operators == nil || s.operators.IsEmpty() {
		if s.isValidToken(r.Header.Get("Authorization")) {
			return nil, true
		}
		if !s.requireAPIAuth {
			return nil, true // auth optional, allow through
		}
		return nil, false
	}

	// RBAC mode: extract bearer token.
	authHeader := r.Header.Get("Authorization")
	token := strings.TrimPrefix(authHeader, "Bearer ")
	if token == authHeader || token == "" {
		if !s.requireAPIAuth {
			return nil, true // auth optional
		}
		log.Printf("[server] missing bearer token from %s: %s", r.RemoteAddr, r.URL.Path)
		return nil, false
	}

	op := s.operators.GetByToken(token)
	if op == nil {
		if !s.requireAPIAuth {
			return nil, true // auth optional
		}
		log.Printf("[server] unknown operator token from %s: %s", r.RemoteAddr, r.URL.Path)
		return nil, false
	}

	if !op.CanPerform(action) {
		log.Printf("[server] operator %s (role %s) denied action %q on %s",
			op.ID, op.Role, action, r.URL.Path)
		return op, false
	}

	// Update last-seen timestamp.
	s.operators.UpdateLastSeen(op.ID, time.Now().UTC())
	return op, true
}
