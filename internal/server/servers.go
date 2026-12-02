package server

// P22-02 — server inventory: GET /api/v1/servers (federation spec P1).
//
// One endpoint answers "which servers exist, and is each one reachable".
// servers[0] is always THIS process (role "local"); peers follow, ordered
// up-before-down, then name, then id, so two responses can be diffed.
//
// A peer whose socket closed is a RECORD, not an absence: it keeps last_seen,
// down_since and a closed-vocabulary state_reason until the retention window
// expires. relay clean-up deletes the SESSION; the record is written first.
//
// The local entry is the single identity builder in the server: the pre-auth
// identity block on /api/v1/health is a four-key projection of the same entry,
// so the login badge and the authenticated badge cannot disagree.
//
// Caller contract: read-only. The live peer map (s.relays) supplies "up", the
// persisted document supplies "down" and the local id. Nothing here keeps a
// second cache of liveness. Writes go through writeFileAtomic (tmp + fsync +
// rename), never through the registry's bare WriteFile path.

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"log"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

// Closed vocabulary for state_reason (§8.4). Anything else is a bug.
const (
	stateReasonServing          = "serving"
	stateReasonSocketOpen       = "socket_open"
	stateReasonPong             = "pong"
	stateReasonSocketClosed     = "socket_closed"
	stateReasonPongTimeout      = "pong_timeout"
	stateReasonDuplicateID      = "duplicate_id_replaced"
	stateReasonRecordUnreadable = "record_unreadable"
	stateReasonRetentionExpired = "retention_expired"

	roleLocal = "local"
	rolePeer  = "peer"

	transportKindListen = "listen"
	transportKindUplink = "uplink"

	wsStateListening = "listening"
	wsStateOpen      = "open"
	wsStateClosed    = "closed"
	wsStateUnknown   = "unknown"

	transportSourceLocalConfig  = "local_config"
	transportSourcePeerMetadata = "peer_metadata"
	transportSourcePeerReport   = "peer_report"
	transportSourceUnreported   = "unreported"

	// Defaults from §6.3 / §10. Env knobs override them per deployment.
	defaultServersRetention  = 24 * time.Hour
	defaultServersMaxPeers   = 64
	defaultServersWriteFloor = time.Second
)

// serverTransport is one observed link for a server: where it accepts agents
// (kind "listen") or how it reached us (kind "uplink"). The two are never
// merged — merging them is how a 443 relay gets labelled 7701.
type serverTransport struct {
	Kind string `json:"kind"`
	// URL is null when the peer never reported one. It is never synthesised
	// from listen_addr for an uplink.
	URL *string `json:"url"`
	// Port is the port the peer listens on or dialled — never the ephemeral
	// source port of an inbound socket (`conn.RemoteAddr()`), which changes
	// on every reconnect and contradicts the spec's acceptance values.
	Port *int `json:"port"`
	// WSState is one of listening|open|closed|connecting|unknown.
	WSState string `json:"ws_state"`
	// ConnectedAt is null when unknown; it is never back-filled from file
	// mtime or from metadata.
	ConnectedAt *string `json:"connected_at"`
	Source      string  `json:"source"`
}

// serverCounts is a count of agent rows already classified for another
// purpose. It is not a health verdict and is not a second liveness predicate:
// the conn map is read once, here, and P0 replaces that one read.
type serverCounts struct {
	DirectAgents  int `json:"direct_agents"`
	RelayedAgents int `json:"relayed_agents"`
}

// serverEntry is one row of data.servers. Every key is always emitted (R3):
// an unknown value is null, never a missing key.
type serverEntry struct {
	ID               string            `json:"id"`
	Name             string            `json:"name"`
	Role             string            `json:"role"`
	ListenAddr       string            `json:"listen_addr"`
	ListenAddrRaw    string            `json:"listen_addr_raw"`
	ListenAddrSource string            `json:"listen_addr_source"`
	Version          *string           `json:"version"`
	UptimeSeconds    *int64            `json:"uptime_seconds"`
	State            string            `json:"state"`
	LastSeen         string            `json:"last_seen"`
	StateReason      string            `json:"state_reason"`
	DownSince        *string           `json:"down_since"`
	Transports       []serverTransport `json:"transports"`
	Counts           serverCounts      `json:"counts"`
	ForwardPolicy    *string           `json:"forward_policy"`
	MaxAgents        *int              `json:"max_agents"`
	TokenFP          *string           `json:"token_fp"`
	TokenFPVerified  bool              `json:"token_fp_verified"`
	TokenFPScope     string            `json:"token_fp_scope"`
	// P17-02 (spec §3): the peer object additions. peer_meta is built from
	// relay_register metadata — every key emitted, null when absent (R3;
	// FM-3.1 unparseable metadata = all keys null, counts from the channel
	// map, never guesses). link_state rides the §4 machine (live inbound
	// rows: socket-open evidence; dialed peers: the manager's state).
	// config_ref is present ONLY when this peer is a configured default_peer
	// (dialed BY us); null for inbound relays.
	PeerMeta  *peerMetaRow `json:"peer_meta"`
	LinkState *string      `json:"link_state"`
	ConfigRef *configRef   `json:"config_ref"`
}

// peerMetaRow is one peer's relay_register metadata as the row carries it.
// Named pointer per key so absent metadata renders nulls, never zeros.
type peerMetaRow struct {
	Upstream   *string `json:"upstream"`
	Listen     *string `json:"listen"`
	AgentCount *int    `json:"agent_count"`
	MaxAgents  *int    `json:"max_agents"`
	// Chain is the Chain object the wire carries ({hops, traversed}) — the
	// honest form, not a flattened id array.
	Chain *Chain `json:"chain"`
}

// configRef names the default_peers entry a peer row answers to.
type configRef struct {
	ID     string `json:"id"`
	Source string `json:"source"`
}

// peerMetaFromSession builds the §3 peer_meta block. meta == nil (FM-3.1,
// unparseable) or any absent key → null; never guessed, never defaulted.
func peerMetaFromSession(meta *relayMetadata) *peerMetaRow {
	row := &peerMetaRow{}
	if meta == nil {
		return row
	}
	if meta.Upstream != "" {
		v := meta.Upstream
		row.Upstream = &v
	}
	if meta.ListenAddr != "" {
		v := meta.ListenAddr
		row.Listen = &v
	}
	if meta.AgentCount > 0 {
		v := meta.AgentCount
		row.AgentCount = &v
	}
	if meta.MaxAgents > 0 {
		v := meta.MaxAgents
		row.MaxAgents = &v
	}
	if meta.Chain.Hops > 0 || len(meta.Chain.Traversed) > 0 {
		c := meta.Chain
		row.Chain = &c
	}
	return row
}

// serversResponse is the envelope's data object.
type serversResponse struct {
	GeneratedAt      string        `json:"generated_at"`
	LocalID          string        `json:"local_id"`
	RetentionSeconds int64         `json:"retention_seconds"`
	Servers          []serverEntry `json:"servers"`
}

// preAuthIdentity is the four-key block published UNAUTHENTICATED on
// /api/v1/health. It is a projection of servers[0], not a second computation.
type preAuthIdentity struct {
	Name       string  `json:"name"`
	ListenAddr string  `json:"listen_addr"`
	Version    *string `json:"version"`
	Role       string  `json:"role"`
}

// peerRecord is the persisted record of one peer. It survives the session:
// that is the difference between "down" and "never existed".
type peerRecord struct {
	ID             string            `json:"id"`
	Name           string            `json:"name"`
	ListenAddrRaw  string            `json:"listen_addr_raw"`
	MaxAgents      *int              `json:"max_agents"`
	Version        *string           `json:"version"`
	FirstSeen      string            `json:"first_seen"`
	LastSeen       string            `json:"last_seen"`
	DownSince      *string           `json:"down_since,omitempty"`
	StateReason    string            `json:"state_reason"`
	LastTransports []serverTransport `json:"last_transports"`
	TokenFP        *string           `json:"token_fp"`
	TokenFPScope   string            `json:"token_fp_scope"`
}

// serversDoc is the on-disk document (§6.4). No secrets: fingerprints only.
// P17-02: version 2 adds default_peers — the operator-intent namespace for
// peers THIS server dials. It never carries plaintext: token_sealed is a
// CredentialStore-sealed blob, token_fp its fingerprint.
type serversDoc struct {
	Version   int                    `json:"version"`
	UpdatedAt string                 `json:"updated_at"`
	Local     serversLocalRecord     `json:"local"`
	Peers     map[string]*peerRecord `json:"peers"`
	// P17-02 (spec §2): operator intent, distinct from the runtime `peers`
	// observation records above. Touched ONLY by the peers API handler
	// under the store lock (FM-2.3).
	DefaultPeers map[string]*defaultPeerRecord `json:"default_peers,omitempty"`
}

// defaultPeerRecord is one operator-configured peer (spec §2). The sealed
// token lives here — never plaintext, never a hash (spec §6: a hash cannot
// be presented upstream, sealing is the only correct at-rest form).
type defaultPeerRecord struct {
	ID          string `json:"id"`
	Upstream    string `json:"upstream"`
	TokenSealed string `json:"token_sealed"`
	TokenFP     string `json:"token_fp"`
	Enabled     bool   `json:"enabled"`
	// P25-05R: operator intent that this peer is also the server's forward
	// uplink. When the peer adopts (reaches connected), the forward policy's
	// forwardURL/forwardToken are wired from this record's Upstream+token.
	// Default false: a peer without the flag never changes the chain-root
	// behaviour (A3 back-compat).
	Uplink      bool   `json:"uplink"`
	Listen      string `json:"listen"`
	MaxAgents   int    `json:"max_agents"`
	CreatedAt   string `json:"created_at"`
	UpdatedAt   string `json:"updated_at"`
}

type serversLocalRecord struct {
	ID        string `json:"id"`
	FirstSeen string `json:"first_seen"`
}

// serversStore owns servers.json: one document, one lock, coalesced writes.
type serversStore struct {
	mu     sync.Mutex
	path   string
	doc    serversDoc
	loaded bool
	dirty  bool
	last   time.Time

	retention time.Duration
	maxPeers  int
	floor     time.Duration

	// P17-02: set when the document was unreadable or corrupt at load —
	// peers config is then treated as absent (local mode, spec §5.4).
	loadFailed bool

	// P31-07: the result of the most recent writeLocked, so a caller that
	// must know whether a mint reached disk (ensureLocalIDLocked) can ask
	// instead of guessing from a log line. Cleared at the start of each write.
	lastWriteErr error
}

// inventory returns the process-wide inventory store, creating it on first
// use. Lazy so Server literals in tests keep working unchanged.
//
// P31-07: the store RESOLVES the local id at open, not on a later read. Before
// this, every id was minted by localID() from inside localEntry (servers.go:471)
// — a read path — so a first read and a first write were the same event under a
// full Lock, and two concurrent first-boot readers could both observe an empty
// id. Minting here makes the id a property of the store's construction, and
// every later read (localID, localEntry, peer_hello) sees a value that is
// already on disk.
func (s *Server) inventory() *serversStore {
	s.invMu.Lock()
	defer s.invMu.Unlock()
	if s.inv != nil {
		return s.inv
	}
	st := &serversStore{
		path:      s.serversPath(),
		retention: envDuration("PROBE_SERVERS_RETENTION", defaultServersRetention),
		maxPeers:  envInt("PROBE_SERVERS_MAX_PEERS", defaultServersMaxPeers),
		floor:     envDuration("PROBE_SERVERS_WRITE_MIN_INTERVAL", defaultServersWriteFloor),
		doc: serversDoc{
			Version: 1,
			Peers:   make(map[string]*peerRecord),
		},
	}
	st.resolveLocalID()
	s.inv = st
	return st
}

// resolveLocalID loads the document and mints this process's id if the
// document has none. Called exactly once, from inventory(), so it runs before
// any listener can accept a connection and before peer_hello can be built.
func (st *serversStore) resolveLocalID() string {
	st.mu.Lock()
	defer st.mu.Unlock()
	st.loadLocked()
	return st.ensureLocalIDLocked()
}

// ensureLocalIDLocked mints and persists the local id when absent. The id is
// opaque and random — never derived from the host name (P31-04 F6 ruling): a
// hostname-derived id changes under a rename and collapses two listeners on one
// host onto the same value.
//
// Fail-closed: an id that could not be PERSISTED is rolled back and "" is
// returned. The first version of this function left the minted value in memory
// after a failed write, which is the worst of both worlds — the process
// advertises an identity no restart will reproduce, and peers key their pins on
// it (TestP3107_HostnameFallbackOnlyWithoutStore caught it). An id this process
// cannot promise to have tomorrow is not an identity.
func (st *serversStore) ensureLocalIDLocked() string {
	if st.doc.Local.ID != "" {
		return st.doc.Local.ID
	}
	prevDirty := st.dirty
	st.doc.Local.ID = "srv-" + randomHex(8)
	st.doc.Local.FirstSeen = time.Now().UTC().Format(time.RFC3339)
	st.dirty = true
	st.writeLocked(true)
	if st.lastWriteErr != nil {
		log.Printf("[servers] refusing to publish an id that was not persisted: %v", st.lastWriteErr)
		st.doc.Local.ID = ""
		st.doc.Local.FirstSeen = ""
		st.dirty = prevDirty
		return ""
	}
	return st.doc.Local.ID
}

// LocalServerID is the id this process publishes as its own principal, read
// from the same document the peer records are keyed in. Entrypoints call it
// once at boot and hand the result to SetServerIdentity, so the id that goes
// on the wire is the id the operator reads in servers.json.
//
// Caller contract: call after construction, before Start. It opens the store
// (and so mints the id on a first boot) — it never returns "" for a server
// whose store is reachable.
func (s *Server) LocalServerID() string {
	return s.inventory().localID()
}

// serversPath resolves the document beside the registry actually in use, so
// "beside registry.json" is true in production and in t.TempDir() tests
// without a second path knob.
func (s *Server) serversPath() string {
	if p := strings.TrimSpace(os.Getenv("PROBE_SERVERS_DB")); p != "" {
		return p
	}
	reg := ""
	if s.registry != nil {
		reg = s.registry.savePath
	}
	if reg != "" {
		return filepath.Join(filepath.Dir(reg), "servers.json")
	}
	return filepath.Join(os.TempDir(), "probe-servers.json")
}

// load reads the document once. A corrupt file is quarantined, not
// overwritten: evidence first, then serve local-only (F2).
func (st *serversStore) load() {
	st.mu.Lock()
	defer st.mu.Unlock()
	st.loadLocked()
}

func (st *serversStore) loadLocked() {
	if st.loaded {
		return
	}
	st.loaded = true
	if st.doc.Peers == nil {
		st.doc.Peers = make(map[string]*peerRecord)
	}
	if st.doc.DefaultPeers == nil {
		st.doc.DefaultPeers = make(map[string]*defaultPeerRecord)
	}
	st.doc.Version = 1
	raw, err := os.ReadFile(st.path)
	if err != nil {
		if !os.IsNotExist(err) {
			log.Printf("[servers] servers.json unreadable: %v — serving local only", err)
			st.loadFailed = true
		}
		return
	}
	var doc serversDoc
	if err := json.Unmarshal(raw, &doc); err != nil {
		// Fail-closed toward truth: quarantine the evidence, fabricate nothing.
		quarantine := fmt.Sprintf("%s.corrupt-%d", st.path, time.Now().Unix())
		if mvErr := os.Rename(st.path, quarantine); mvErr != nil {
			log.Printf("[servers] servers.json corrupt: %v — quarantine failed: %v", err, mvErr)
		} else {
			log.Printf("[servers] servers.json corrupt: %v — moved to %s, serving local only", err, quarantine)
		}
		st.loadFailed = true
		return
	}
	if doc.Peers == nil {
		doc.Peers = make(map[string]*peerRecord)
	}
	if doc.DefaultPeers == nil {
		// v1 → v2 tolerance (P17-02 FM-2.2): a v1 document has no
		// default_peers; it is initialised empty. Version bumps to 2 only
		// when a peer is actually written — loading alone does not rewrite
		// the document an old binary must still be able to read (it reads
		// `peers` only; unknown fields are ignored by decode).
		doc.DefaultPeers = make(map[string]*defaultPeerRecord)
	}
	if doc.Version == 0 {
		doc.Version = 1
	}
	st.doc = doc
}

// localID returns the persisted id of this process. A READ: the value was
// resolved when the store opened (resolveLocalID, from inventory()).
//
// It deliberately does not mint. Minting from here is how a read path became a
// write path (P31-04 N7): localEntry calls this on every /api/v1/servers and
// every /api/v1/health, so an empty id here would mean the store was never
// opened through inventory() — a construction fault, not a first boot.
func (st *serversStore) localID() string {
	st.mu.Lock()
	defer st.mu.Unlock()
	st.loadLocked()
	return st.doc.Local.ID
}

// flush persists the document if it is dirty and the coalescing floor has
// elapsed, or unconditionally when force is set (a state transition).
func (st *serversStore) flush(force bool) {
	st.mu.Lock()
	defer st.mu.Unlock()
	st.writeLocked(force)
}

func (st *serversStore) writeLocked(force bool) {
	st.lastWriteErr = nil
	if !st.dirty && !force {
		return
	}
	if !force && time.Since(st.last) < st.floor {
		return
	}
	if st.doc.Version < defaultPeersDocVersion && len(st.doc.DefaultPeers) > 0 {
		st.doc.Version = defaultPeersDocVersion
	}
	st.doc.UpdatedAt = time.Now().UTC().Format(time.RFC3339)
	raw, err := json.MarshalIndent(st.doc, "", "  ")
	if err != nil {
		log.Printf("[servers] servers.json marshal: %v", err)
		st.lastWriteErr = err
		return
	}
	if err := writeFileAtomic(st.path, raw, 0o600); err != nil {
		log.Printf("[servers] servers.json write: %v", err)
		st.lastWriteErr = err
		return
	}
	st.last = time.Now()
	st.dirty = false
}

// ---------------------------------------------------------------------------
// Local entry — the one identity builder
// ---------------------------------------------------------------------------

// localName is the only naming rule in the server (§7.2):
// PROBE_SERVER_NAME → --server-name (set via SetServerIdentity) → hostname →
// "probe". s.addr is forbidden: it is a bind configuration, not a name (D3).
func (s *Server) localName() string {
	s.uplinkMu.RLock()
	configured := s.serverName
	s.uplinkMu.RUnlock()
	if n := strings.TrimSpace(configured); n != "" {
		return n
	}
	if n := strings.TrimSpace(os.Getenv("PROBE_SERVER_NAME")); n != "" {
		return n
	}
	if h, err := os.Hostname(); err == nil && strings.TrimSpace(h) != "" {
		return strings.TrimSpace(h)
	}
	return "probe"
}

// localEntry builds servers[0]. Every field has exactly one source; nothing
// here reads a request header (D8).
func (s *Server) localEntry(now time.Time) serverEntry {
	addr, port, source := dialableAddrParts("", s.addr)
	transports := []serverTransport{}
	if addr != "" {
		scheme := "ws"
		if s.certFile != "" && s.keyFile != "" {
			scheme = "wss"
		}
		url := fmt.Sprintf("%s://%s/ws", scheme, addr)
		connected := startTime.UTC().Format(time.RFC3339)
		transports = append(transports, serverTransport{
			Kind:        transportKindListen,
			URL:         &url,
			Port:        port,
			WSState:     wsStateListening,
			ConnectedAt: &connected,
			Source:      transportSourceLocalConfig,
		})
	}

	var version *string
	if v := strings.TrimSpace(s.version); v != "" {
		version = &v
	}
	uptime := int64(time.Since(startTime).Seconds())
	direct, relayed := s.agentCounts()

	return serverEntry{
		ID:               s.inventory().localID(),
		Name:             s.localName(),
		Role:             roleLocal,
		ListenAddr:       addr,
		ListenAddrRaw:    s.addr,
		ListenAddrSource: source,
		Version:          version,
		UptimeSeconds:    &uptime,
		State:            "up",
		// The response's existence is the evidence that this process serves.
		LastSeen:        now.UTC().Format(time.RFC3339),
		StateReason:     stateReasonServing,
		DownSince:       nil,
		Transports:      transports,
		Counts:          serverCounts{DirectAgents: direct, RelayedAgents: relayed},
		ForwardPolicy:   nil, // no server-level default exists yet (P4)
		MaxAgents:       nil, // not a server concept today: null, never 0, never 100 (D4)
		TokenFP:         tokenFPForResponse(s.token),
		TokenFPVerified: true, // we hold our own secret
		TokenFPScope:    "shared",
	}
}

// preAuthIdentity projects the four keys the login screen may see. It is the
// SAME builder as servers[0], so a divergence is impossible by construction.
// PROBE_PREAUTH_IDENTITY=off returns nil (key present, value null).
func (s *Server) preAuthIdentity() *preAuthIdentity {
	if strings.EqualFold(strings.TrimSpace(os.Getenv("PROBE_PREAUTH_IDENTITY")), "off") {
		return nil
	}
	local := s.localEntry(time.Now())
	return &preAuthIdentity{
		Name:       local.Name,
		ListenAddr: local.ListenAddr,
		Version:    local.Version,
		Role:       roleLocal,
	}
}

// agentCounts is the ONE conn-map read in the inventory (§9). P0 replaces this
// site; no third reader of s.conns may be added anywhere.
func (s *Server) agentCounts() (direct, relayed int) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	for _, c := range s.conns {
		if _, ok := c.(*virtualConn); ok {
			relayed++
		} else {
			direct++
		}
	}
	return direct, relayed
}

// tokenFPForResponse is sha256(secret)[:8]; null when auth is disabled or the
// fingerprint is switched off. Never the secret, never a prefix of it.
func tokenFPForResponse(secret string) *string {
	if secret == "" {
		return nil
	}
	if strings.EqualFold(strings.TrimSpace(os.Getenv("PROBE_TOKEN_FP_MODE")), "off") {
		return nil
	}
	fp := tokenFingerprint(secret)
	if fp == "" {
		return nil
	}
	return &fp
}

// dialableAddrParts returns the dialable host:port, the port, and the
// provenance of the host. The receiving side may substitute the OS hostname
// for a bind string no other machine can dial — and says so, so the
// substitution is a receipt rather than an invention.
func dialableAddrParts(advertised, bind string) (addr string, port *int, source string) {
	raw := strings.TrimSpace(advertised)
	source = "configured"
	if raw == "" {
		raw = strings.TrimSpace(bind)
	} else if p, ok := portOf(raw); ok {
		return raw, &p, source
	} else {
		return raw, nil, source
	}
	host, portStr, err := net.SplitHostPort(raw)
	if err != nil {
		// No port to name. Returning the raw string is honest; inventing a
		// port is not (F5/F6).
		return raw, nil, source
	}
	n, convErr := strconv.Atoi(portStr)
	if convErr != nil || n <= 0 {
		return raw, nil, source
	}
	ip := net.ParseIP(host)
	if host == "" || host == "localhost" || (ip != nil && (ip.IsLoopback() || ip.IsUnspecified())) {
		if h, herr := os.Hostname(); herr == nil && strings.TrimSpace(h) != "" {
			return net.JoinHostPort(strings.TrimSpace(h), portStr), &n, "hostname"
		}
		return raw, &n, source
	}
	return raw, &n, source
}

// portOf extracts a port from host:port or a URL without splitting hosts.
func portOf(raw string) (int, bool) {
	v := strings.TrimPrefix(strings.TrimPrefix(raw, "ws://"), strings.TrimPrefix(raw, "wss://"))
	v = strings.TrimPrefix(v, "http://")
	v = strings.TrimPrefix(v, "https://")
	v = strings.TrimSuffix(v, "/ws")
	v = strings.TrimSuffix(v, "/")
	_, portStr, err := net.SplitHostPort(v)
	if err != nil {
		return 0, false
	}
	n, err := strconv.Atoi(portStr)
	if err != nil || n <= 0 {
		return 0, false
	}
	return n, true
}

// randomHex returns n random bytes as lowercase hex. The id it forms must not
// be derivable from the address, which changes when the box moves.
func randomHex(n int) string {
	b := make([]byte, n)
	if _, err := rand.Read(b); err != nil {
		return fmt.Sprintf("%x", time.Now().UnixNano())
	}
	return hex.EncodeToString(b)
}

// ---------------------------------------------------------------------------
// Peer records
// ---------------------------------------------------------------------------

// peerRegistered records a peer as up, immediately and durably. Called after
// the session is in s.relays. A displaced session (same relay id, new socket)
// leaves the reason duplicate_id_replaced on the record it replaced.
func (s *Server) peerRegistered(session *relaySession) {
	st := s.inventory()
	st.load()

	now := time.Now().UTC().Format(time.RFC3339)
	rec := &peerRecord{
		ID:             session.relayID,
		Name:           session.relayID, // peer_hello.peer.name is P2; until then the id is the honest label
		ListenAddrRaw:  "",
		StateReason:    stateReasonSocketOpen,
		LastSeen:       now,
		TokenFPScope:   "shared", // the shared token identifies no peer (D2)
		FirstSeen:      now,
		LastTransports: peerTransports(session, wsStateOpen),
	}
	if session.metadata != nil {
		rec.ListenAddrRaw = session.metadata.ListenAddr
		if session.metadata.MaxAgents > 0 {
			n := session.metadata.MaxAgents
			rec.MaxAgents = &n
		}
	}
	if session.tokenFP != "" {
		fp := session.tokenFP
		rec.TokenFP = &fp
	}

	st.mu.Lock()
	st.loadLocked()
	if prev, ok := st.doc.Peers[session.relayID]; ok {
		rec.FirstSeen = prev.FirstSeen
		if rec.TokenFP == nil {
			rec.TokenFP = prev.TokenFP
		}
	}
	st.doc.Peers[session.relayID] = rec
	st.evictLocked()
	st.dirty = true
	st.writeLocked(true) // a state transition is flushed at once
	st.mu.Unlock()

	log.Printf("[servers] peer up id=%s listen=%s", session.relayID, rec.ListenAddrRaw)
}

// peerLost marks a peer down BEFORE its session is deleted. The record is the
// only thing a later reader can cite for "down" rather than "absent".
//
// P30-15 (B2): the write is ownership-checked, re-tested INSIDE the store lock.
// A displaced predecessor's teardown reaches here with a live replacement in
// s.relays, and the pre-fix body indexed st.doc.Peers[session.relayID] and wrote
// state_reason/last_seen/down_since/max_agents regardless — so /api/v1/servers
// (the surface P22-02 exists to keep honest) reported a live peer as down with
// its max_agents wiped. P30-13's comment "a newer socket took this id; its
// record is the truth now" was true of the map and false of the record.
//
// The test is taken under st.mu because "record before map" alone does not save
// the fresher write: a predecessor that passed its check before registering can
// still land afterwards. No path holds st.mu and then takes relayMu (verified:
// every relayMu site releases before touching the store), so this nesting cannot
// close a lock cycle.
//
// peerLostEnterHook is the fault-injection seam FIX 5 asks for: a cell blocks
// here to register a replacement inside the window. Nil in production.
//
// It is an atomic pointer, not a plain package var: peerLost runs on the HTTP
// goroutine that owns the dying socket while the cell that installs the hook
// and the defer that clears it run on the test goroutine, so a plain var is a
// data race under -race even though the value is stable for the window itself.
var peerLostEnterHook atomic.Pointer[func(session *relaySession)]

// setPeerLostEnterHook installs or clears the FIX 5 seam. Returns the previous
// value so a cell can restore it; nil clears.
func setPeerLostEnterHook(fn func(session *relaySession)) func(session *relaySession) {
	var p *func(session *relaySession)
	if fn != nil {
		p = &fn
	}
	prev := peerLostEnterHook.Swap(p)
	if prev == nil {
		return nil
	}
	return *prev
}

func (s *Server) peerLost(session *relaySession, reason string) {
	if h := peerLostEnterHook.Load(); h != nil {
		(*h)(session)
	}
	if reason == "" {
		reason = stateReasonSocketClosed
	}
	st := s.inventory()
	st.load()

	now := time.Now().UTC()
	nowStr := now.Format(time.RFC3339)
	lastSeen := session.seenAt()
	if lastSeen.IsZero() {
		lastSeen = now
	}

	st.mu.Lock()
	st.loadLocked()
	// The ownership re-check the map delete got, taken where the write is:
	// holding st.mu means a registration that has already put its session in
	// s.relays cannot slip between this test and the mutation below.
	s.relayMu.RLock()
	owned := s.relays[session.relayID] == session
	s.relayMu.RUnlock()
	if !owned {
		st.mu.Unlock()
		log.Printf("[servers] peer down id=%s: displaced session's teardown left the live record untouched", session.relayID)
		return
	}
	rec := st.doc.Peers[session.relayID]
	if rec == nil {
		rec = &peerRecord{
			ID:           session.relayID,
			Name:         session.relayID,
			FirstSeen:    lastSeen.UTC().Format(time.RFC3339),
			TokenFPScope: "shared",
		}
		st.doc.Peers[session.relayID] = rec
	}
	rec.StateReason = reason
	rec.LastSeen = lastSeen.UTC().Format(time.RFC3339)
	if rec.DownSince == nil {
		rec.DownSince = &nowStr // the FIRST transition into down, preserved after
	}
	rec.LastTransports = peerTransports(session, wsStateClosed)
	rec.MaxAgents = nil
	st.evictLocked()
	st.dirty = true
	st.writeLocked(true)
	st.mu.Unlock()

	log.Printf("[servers] peer down id=%s reason=%s last_seen=%s", session.relayID, reason, rec.LastSeen)
}

// peerTransports renders a peer's two distinguishable links. The uplink is
// only reported when the peer said something about it; an unreported uplink is
// "unknown" with a null URL, never synthesised from the listen address.
func peerTransports(session *relaySession, listenState string) []serverTransport {
	out := []serverTransport{}
	if session.metadata != nil && strings.TrimSpace(session.metadata.ListenAddr) != "" {
		raw := session.metadata.ListenAddr
		addr, port, _ := dialableAddrParts("", raw)
		var url *string
		if addr != "" && port != nil {
			u := fmt.Sprintf("ws://%s/ws", addr)
			url = &u
		}
		connected := session.startedAt
		var connectedPtr *string
		if connected != "" {
			connectedPtr = &connected
		}
		out = append(out, serverTransport{
			Kind:        transportKindListen,
			URL:         url,
			Port:        port,
			WSState:     listenState,
			ConnectedAt: connectedPtr,
			Source:      transportSourcePeerMetadata,
		})
	} else {
		// F5: nothing reported. Provenance says so; no port is invented.
		out = append(out, serverTransport{
			Kind:    transportKindListen,
			URL:     nil,
			Port:    nil,
			WSState: wsStateUnknown,
			Source:  transportSourceUnreported,
		})
	}

	if session.metadata != nil && strings.TrimSpace(session.metadata.Upstream) != "" {
		up := session.metadata.Upstream
		var portPtr *int
		if p, ok := portOf(up); ok {
			portPtr = &p
		}
		connected := session.startedAt
		var connectedPtr *string
		if connected != "" {
			connectedPtr = &connected
		}
		out = append(out, serverTransport{
			Kind:        transportKindUplink,
			URL:         &up,
			Port:        portPtr,
			WSState:     listenState,
			ConnectedAt: connectedPtr,
			Source:      transportSourcePeerReport,
		})
	}
	return out
}

// evictLocked enforces the retention window and the peer cap. A live peer is
// never evicted by pressure — that would hide exactly the thing this endpoint
// exists to show.
func (st *serversStore) evictLocked() {
	now := time.Now().UTC()
	for id, rec := range st.doc.Peers {
		if rec.DownSince == nil {
			continue
		}
		if t, err := time.Parse(time.RFC3339, *rec.DownSince); err == nil {
			if now.Sub(t) > st.retention {
				log.Printf("[servers] peer %s evicted: down since %s exceeds retention %s", id, *rec.DownSince, st.retention)
				delete(st.doc.Peers, id)
				st.dirty = true
			}
		}
	}
	if len(st.doc.Peers) <= st.maxPeers {
		return
	}
	type aged struct {
		id   string
		since time.Time
	}
	down := []aged{}
	for id, rec := range st.doc.Peers {
		if rec.DownSince == nil {
			continue
		}
		t, _ := time.Parse(time.RFC3339, *rec.DownSince)
		down = append(down, aged{id: id, since: t})
	}
	sort.Slice(down, func(i, j int) bool { return down[i].since.Before(down[j].since) })
	for _, a := range down {
		if len(st.doc.Peers) <= st.maxPeers {
			break
		}
		delete(st.doc.Peers, a.id)
		st.dirty = true
	}
}

// ---------------------------------------------------------------------------
// Handler
// ---------------------------------------------------------------------------

// handleV1Servers serves GET /api/v1/servers. It never returns 503 and never
// an empty list: the process answering is proof that servers[0] is up.
func (s *Server) handleV1Servers(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.v1CheckAuth(w, r, "list"); !ok {
		return
	}
	now := time.Now().UTC()
	local := s.localEntry(now)

	entries := []serverEntry{local}
	entries = append(entries, s.peerEntries(now)...)

	st := s.inventory()
	st.flush(false) // bounded: at most one write per floor, and only if dirty

	writeJSON(w, http.StatusOK, serversResponse{
		GeneratedAt:      now.Format(time.RFC3339),
		LocalID:          local.ID,
		RetentionSeconds: int64(s.inventory().retention.Seconds()),
		Servers:          entries,
	})
}

// peerEntries merges the live relay map (up) with persisted down records.
func (s *Server) peerEntries(now time.Time) []serverEntry {
	st := s.inventory()
	st.load()

	live := map[string]*relaySession{}
	s.relayMu.RLock()
	for id, sess := range s.relays {
		live[id] = sess
	}
	s.relayMu.RUnlock()

	entries := []serverEntry{}
	for id, sess := range live {
		entries = append(entries, s.livePeerEntry(st, id, sess, now))
	}

	st.mu.Lock()
	ids := make([]string, 0, len(st.doc.Peers))
	for id := range st.doc.Peers {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	for _, id := range ids {
		if _, ok := live[id]; ok {
			continue // live rows come from the socket, not the file
		}
		rec := st.doc.Peers[id]
		entries = append(entries, serverEntry{
			ID:               rec.ID,
			Name:             peerName(rec),
			Role:             rolePeer,
			ListenAddr:       peerListenAddr(rec),
			ListenAddrRaw:    rec.ListenAddrRaw,
			ListenAddrSource: peerListenSource(rec),
			Version:          rec.Version,
			UptimeSeconds:    nil,
			State:            "down",
			LastSeen:         rec.LastSeen,
			StateReason:      rec.StateReason,
			DownSince:        rec.DownSince,
			Transports:       closedTransports(rec.LastTransports),
			Counts:           serverCounts{},
			ForwardPolicy:    nil,
			MaxAgents:        rec.MaxAgents,
			TokenFP:          rec.TokenFP,
			TokenFPVerified:  false, // the shared token identifies no peer (D2)
			TokenFPScope:     "shared",
			PeerMeta:         &peerMetaRow{}, // §3 R3: keys emitted, unknown → null
		})
	}
	st.mu.Unlock()

	// R4: up before down, then name, then id — deterministic across polls.
	sort.SliceStable(entries, func(i, j int) bool {
		if entries[i].State != entries[j].State {
			return entries[i].State == "up"
		}
		if entries[i].Name != entries[j].Name {
			return entries[i].Name < entries[j].Name
		}
		return entries[i].ID < entries[j].ID
	})
	return entries
}

// livePeerEntry renders a peer whose socket is open right now.
func (s *Server) livePeerEntry(st *serversStore, id string, sess *relaySession, now time.Time) serverEntry {
	lastSeen := sess.seenAt()
	if lastSeen.IsZero() {
		lastSeen = now
	}
	// A peer's clock cannot be trusted; clamp instead of printing the future.
	if lastSeen.After(now) {
		lastSeen = now
	}

	var maxAgents *int
	var raw string
	var version *string
	if sess.metadata != nil {
		raw = sess.metadata.ListenAddr
		if sess.metadata.MaxAgents > 0 {
			n := sess.metadata.MaxAgents
			maxAgents = &n
		}
	}
	st.mu.Lock()
	if rec := st.doc.Peers[id]; rec != nil {
		version = rec.Version
	}
	st.mu.Unlock()

	relayed := 0
	sess.channelsMu.RLock()
	for _, vc := range sess.channels {
		if vc.agentID != "" {
			relayed++
		}
	}
	sess.channelsMu.RUnlock()

	addr, _, source := dialableAddrParts("", raw)
	var tokenFP *string
	if sess.tokenFP != "" {
		fp := sess.tokenFP
		tokenFP = &fp
		if strings.EqualFold(strings.TrimSpace(os.Getenv("PROBE_TOKEN_FP_MODE")), "off") {
			tokenFP = nil
		}
	}

	// P17-02 (§3): version comes from the relay's own metadata stamp —
	// honest absence (null) for a pre-extension relay, never defaulted.
	if sess.metadata != nil && sess.metadata.Version != "" {
		v := sess.metadata.Version
		version = &v
	}

	entry := serverEntry{
		ID:               id,
		Name:             id, // peer-reported name arrives with P2
		Role:             rolePeer,
		ListenAddr:       addr,
		ListenAddrRaw:    raw,
		ListenAddrSource: source,
		Version:          version,
		UptimeSeconds:    nil,
		State:            "up",
		LastSeen:         lastSeen.UTC().Format(time.RFC3339),
		StateReason:      stateReasonSocketOpen,
		DownSince:        nil,
		Transports:       peerTransports(sess, wsStateOpen),
		Counts:           serverCounts{RelayedAgents: relayed},
		ForwardPolicy:    nil,
		MaxAgents:        maxAgents,
		TokenFP:          tokenFP,
		TokenFPVerified:  false, // the shared token cannot identify a peer (D2)
		TokenFPScope:     "shared",
		PeerMeta:         peerMetaFromSession(sess.metadata),
	}
	// §3: an inbound relay that WE did not configure carries no config_ref
	// (a config_ref here would be a forgery of operator intent); its
	// link_state is the socket-open evidence the row already holds.
	entry.LinkState = stringPtr(stateReasonSocketOpenMapped(sess))
	entry.ConfigRef = s.configRefFor(id)
	return entry
}

// stateReasonSocketOpenMapped is the §4 vocabulary for an inbound session's
// link_state: the socket is open by the fact of the row being live.
func stateReasonSocketOpenMapped(*relaySession) string { return peerStateConnected }

// stringPtr is the one-word pointer helper for row fields.
func stringPtr(s string) *string { return &s }

// configRefFor reports whether id is a configured default_peer (§3: the ref
// is present ONLY when this peer was dialed BY us).
func (s *Server) configRefFor(id string) *configRef {
	st := s.inventory()
	st.load()
	st.mu.Lock()
	defer st.mu.Unlock()
	if _, ok := st.doc.DefaultPeers[id]; ok {
		return &configRef{ID: id, Source: "default_peers"}
	}
	return nil
}

// peerName: peer_hello.peer.name is P2; until then the id is the label. It is
// never the bind address.
func peerName(rec *peerRecord) string {
	if rec.Name != "" {
		return rec.Name
	}
	return rec.ID
}

// peerListenAddr renders the stored raw listen string and never invents a port.
func peerListenAddr(rec *peerRecord) string {
	addr, _, _ := dialableAddrParts("", rec.ListenAddrRaw)
	return addr
}

func peerListenSource(rec *peerRecord) string {
	_, _, source := dialableAddrParts("", rec.ListenAddrRaw)
	return source
}

func closedTransports(in []serverTransport) []serverTransport {
	if len(in) == 0 {
		return []serverTransport{}
	}
	out := make([]serverTransport, 0, len(in))
	for _, t := range in {
		if t.Kind == transportKindListen {
			t.WSState = wsStateClosed
		} else {
			t.WSState = wsStateUnknown // an uplink we no longer hold cannot be claimed open
		}
		out = append(out, t)
	}
	return out
}

func envDuration(key string, def time.Duration) time.Duration {
	raw := strings.TrimSpace(os.Getenv(key))
	if raw == "" {
		return def
	}
	if d, err := time.ParseDuration(raw); err == nil && d > 0 {
		return d
	}
	return def
}

func envInt(key string, def int) int {
	raw := strings.TrimSpace(os.Getenv(key))
	if raw == "" {
		return def
	}
	if n, err := strconv.Atoi(raw); err == nil && n > 0 {
		return n
	}
	return def
}

// statusText is used by tests and logs to describe an entry in one line.
func (e serverEntry) statusText() string {
	return fmt.Sprintf("%s/%s/%s", e.ID, e.Role, e.State)
}
