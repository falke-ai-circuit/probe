package server

// P17-02 (spec P17-01 §1–§7) — the peer backend.
//
// One peerManager for the process, one lifecycle goroutine per enabled
// default_peer entry. In-process relay uplink (spec §1 decision): the
// component imports internal/relay and runs RunUplinkOnly; the retry loop,
// the state machine (§4) and live apply (FM-1.3) live here.
//
// Binding invariants (the spec's list, restated as bindings):
//   - FM-1.1  a relay panic never crosses this boundary: link down + audit
//     peer.panic, then the §4 loop respawns into retrying.
//   - FM-1.2  this file never takes a session's channelsMu while holding
//     relayMu (P15-12 order, new caller, same contract). It takes neither:
//     its state is its own map, the inventory store is only touched through
//     the serversStore lock.
//   - FM-1.3  PUT/DELETE apply live; a re-apply of identical config is a
//     no-op (config equality), never a second goroutine set. peerManager is
//     the single owner: one runtime per id, spawn replaces, never doubles.
//   - FM-1.4  boot never blocks: spawns are goroutines behind a stagger.
//   - §4      terminal states (auth-rejected, version-mismatch) never
//     auto-retry; connected requires peer_hello; restart always spawns as
//     retrying (never persisted as connected).
//   - §6      token sealed BEFORE the doc write; appears once in a POST/PUT
//     body; never in GET, audit, or errors.
//   - §7      redaction at the audit boundary (audit.go Log); redaction
//     failure writes {"redaction_error":true} — fail closed.
//   - Hard acceptance: a connect must bind the listen socket (nested peers
//     only) AND produce a relay_register upstream — relay.Relay's
//     adoptUpstream sends relay_register before the link counts as up and
//     RunUplinkonly returns success only after that frame was answered. A
//     route that "returns a port, binds nothing" cannot exist here: pure
//     uplink peers bind no socket by design and say so; listen-set peers
//     bind via StartDownstreamListener before the row is served.

import (
	"crypto/x509"
	"encoding/pem"
	"errors"
	"fmt"
	"log"
	"net"
	"net/url"
	"os"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/falke-ai-circuit/probe/internal/agent"
	"github.com/falke-ai-circuit/probe/internal/relay"
)

// osGetenv aliases os.Getenv so tests can shadow API paths if ever needed.
func osGetenv(key string) string { return os.Getenv(key) }

// ---------------------------------------------------------------------------
// Vocabulary (§4 — closed; anything else is a bug)
// ---------------------------------------------------------------------------

const (
	peerStateConnected       = "connected"
	peerStateRetrying        = "retrying"
	peerStateAuthRejected    = "auth-rejected"
	peerStateVersionMismatch = "version-mismatch"
)

// linkStateDetail is the state's payload on the peers view (§4: the
// version-mismatch state carries the two versions, kept honest; a refusal
// carries its code).
type linkStateDetail struct {
	PeerVersion     string `json:"peer_version,omitempty"`
	RequiredMin     string `json:"required_min,omitempty"`
	RefusalCode     string `json:"refusal_code,omitempty"`
	RefusalReason   string `json:"refusal_reason,omitempty"`
	TokenUnsealable bool   `json:"token_unsealable,omitempty"`
}

// isTerminalState reports states that never auto-retry (§4 rules).
func isTerminalPeerState(st string) bool {
	return st == peerStateAuthRejected || st == peerStateVersionMismatch
}

// ---------------------------------------------------------------------------
// Runtime records
// ---------------------------------------------------------------------------

// peerRuntime is the live record for one configured peer. All fields are
// guarded by peerManager.mu — the state machine is single-writer.
type peerRuntime struct {
	cfg     defaultPeerRecord
	relay   *relay.Relay
	state   string
	detail  linkStateDetail
	stop    chan struct{}
	stopped bool
	dialNow chan struct{} // dial-now signal (§2 action)
	// P30-20: the last peer_hello this peer's upstream pushed down, retained
	// across a reconnect. The relay object is rebuilt on every retry (§4), so
	// the runtime is the only place a DOWN link's last known upstream can
	// survive — which is what makes a degraded uplink edge name its peer
	// instead of dropping to an anonymous address.
	lastPeer  *relay.PeerHello
	lastUpAt  string
	lastError string
	// P30-16: the in-process agent this dialling server runs for the peer, so
	// the id the upstream already lists for this host resolves to a real
	// commandable agent instead of refusing AGENT_UNAVAILABLE. Owned by this
	// runtime: started on adoption, stopped by the same teardown that stops
	// the relay, so a removed peer cannot leave a live agent upstream.
	hostAgent *agent.Agent
}

// peerManager owns every configured default_peer.
type peerManager struct {
	mu        sync.Mutex
	srv       *Server
	peers     map[string]*peerRuntime
	started   bool
	credStore *CredentialStore
}

// DefaultPeersDocVersion is the serversDoc version that carries default_peers.
const DefaultPeersDocVersion = 2

// defaultPeersDocVersion is the internal spelling servers.go writes with.
const defaultPeersDocVersion = DefaultPeersDocVersion

// peerSpawnStagger spaces boot spawns (spec §5.3): an N-peer restart must
// not look like a flood to a recovering upstream.
const peerSpawnStagger = 250 * time.Millisecond

// peerBackoffInitial / peerBackoffMax are the §4 loop bounds (1s exponential
// cap 30s, reset on success).
const (
	peerBackoffInitial = time.Second
	peerBackoffMax     = 30 * time.Second
)

// ---------------------------------------------------------------------------
// Validation (§2 error family)
// ---------------------------------------------------------------------------

// validatePeerID enforces the §2 charset (identical to relay ids:
// [A-Za-z0-9._-]{1,64}).
func validatePeerID(id string) error {
	if id == "" || len(id) > 64 {
		return fmt.Errorf("peer id must be 1..64 characters")
	}
	for _, c := range id {
		switch {
		case c >= 'A' && c <= 'Z', c >= 'a' && c <= 'z', c >= '0' && c <= '9':
		case c == '.' || c == '_' || c == '-':
		default:
			return fmt.Errorf("peer id character %q not allowed ([A-Za-z0-9._-] only)", c)
		}
	}
	return nil
}

// validatePeerUpstream enforces a ws:// or wss:// URL with a host (§2).
func validatePeerUpstream(raw string) error {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil {
		return fmt.Errorf("upstream is not a valid URL")
	}
	if u.Scheme != "ws" && u.Scheme != "wss" {
		return fmt.Errorf("upstream must be a ws:// or wss:// URL")
	}
	if u.Host == "" {
		return fmt.Errorf("upstream URL carries no host")
	}
	return nil
}

// peerListenError carries the stable API error code alongside the human
// detail so handlers can reject an invalid listen with a named error.
type peerListenError struct {
	Code   string
	Detail string
}

func (e *peerListenError) Error() string { return e.Detail }

// normalizePeerListen canonicalises a peer/server listen host:port for
// collision checks. Bind aliases are compared by their semantics, not their
// spelling: "" / 0.0.0.0 / :: are the wildcard bind ("*"), localhost and the
// loopback IPs collapse to "loopback", and numeric ports are rendered in
// decimal. Empty input returns "" (no listen configured).
func normalizePeerListen(raw string) (string, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return "", nil
	}
	host, portStr, err := net.SplitHostPort(raw)
	if err != nil {
		return "", fmt.Errorf("listen %q must be host:port", raw)
	}
	port, err := strconv.Atoi(portStr)
	if err != nil || port < 0 || port > 65535 {
		return "", fmt.Errorf("listen %q has invalid port %q (want 0..65535)", raw, portStr)
	}
	host = strings.ToLower(strings.TrimSuffix(strings.TrimSpace(host), "."))
	switch host {
	case "", "0.0.0.0", "::":
		host = "*"
	case "localhost":
		host = "loopback"
	default:
		if ip := net.ParseIP(host); ip != nil {
			switch {
			case ip.IsUnspecified():
				host = "*"
			case ip.IsLoopback():
				host = "loopback"
			default:
				host = ip.String()
			}
		}
	}
	return net.JoinHostPort(host, strconv.Itoa(port)), nil
}

// peerListenCollides reports whether two normalised listen endpoints cannot
// both bind: same port and (wildcard on either side, or the same host bucket).
// Port 0 asks the OS for an ephemeral port and is never a configured
// collision.
func peerListenCollides(a, b string) bool {
	ah, ap, aerr := net.SplitHostPort(a)
	bh, bp, berr := net.SplitHostPort(b)
	if aerr != nil || berr != nil || ap != bp || ap == "0" {
		return false
	}
	return ah == "*" || bh == "*" || ah == bh
}

// validatePeerListen rejects a peer downstream listen address that is
// malformed or collides with one of this server's own listeners (--addr or
// --tls-addr). The comparison runs through normalizePeerListen, so ":7701",
// "0.0.0.0:7701" and "localhost:7701" are recognised as the same bind where
// the server owns that port.
func (s *Server) validatePeerListen(raw string) error {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return nil
	}
	got, err := normalizePeerListen(raw)
	if err != nil {
		return &peerListenError{Code: "PEER_LISTEN_INVALID", Detail: err.Error()}
	}
	for _, ownRaw := range []string{s.addr, s.tlsAddr} {
		ownRaw = strings.TrimSpace(ownRaw)
		if ownRaw == "" {
			continue
		}
		own, err := normalizePeerListen(ownRaw)
		if err != nil {
			continue // an unparseable server addr cannot be compared
		}
		if peerListenCollides(got, own) {
			return &peerListenError{
				Code:   "PEER_LISTEN_CONFLICT",
				Detail: fmt.Sprintf("peer listen %q conflicts with server listen %q", raw, ownRaw),
			}
		}
	}
	return nil
}

// validatePeerCAPEM refuses a ca_pem that carries no parseable CERTIFICATE
// block or that carries key material. Empty is valid (no CA configured: the
// relay then keeps the P19-01 wss-without-CA refusal). A self-signed leaf is
// accepted as its own anchor, matching the builder's ca_pem (P33-07F). P33-15.
func validatePeerCAPEM(pemText string) error {
	if strings.TrimSpace(pemText) == "" {
		return nil
	}
	rest := []byte(pemText)
	certs := 0
	for {
		var block *pem.Block
		block, rest = pem.Decode(rest)
		if block == nil {
			break
		}
		if strings.Contains(block.Type, "PRIVATE KEY") {
			return fmt.Errorf("ca_pem carries key material (%s); a CA certificate only", block.Type)
		}
		if block.Type != "CERTIFICATE" {
			continue
		}
		if _, err := x509.ParseCertificate(block.Bytes); err != nil {
			return fmt.Errorf("ca_pem certificate does not parse: %v", err)
		}
		certs++
	}
	if certs == 0 {
		return fmt.Errorf("ca_pem carries no parseable CERTIFICATE block")
	}
	return nil
}

// ---------------------------------------------------------------------------

// peerManagerFor returns the process-wide manager, creating it on first use.
func (s *Server) peerManagerFor() *peerManager {
	s.peersMu.Lock()
	defer s.peersMu.Unlock()
	if s.peers == nil {
		s.peers = &peerManager{srv: s, peers: make(map[string]*peerRuntime)}
	}
	return s.peers
}

// existingPeerManager returns the manager only when it already exists.
//
// P30-20: the topology endpoint reads this server's uplinks on every poll. It
// must not be the thing that CREATES the peer backend — a read-only view that
// allocates a manager (and, through it, a credential store) is a side effect on
// a GET. A server with no peer backend simply has no peer uplinks to report.
func (s *Server) existingPeerManager() *peerManager {
	s.peersMu.Lock()
	defer s.peersMu.Unlock()
	return s.peers
}

// bootstrapPeers reads the persisted default_peers and spawns every enabled
// entry, staggered (spec §5). Called from Start and StartTLS; never blocks the
// caller (FM-1.4).
func (s *Server) bootstrapPeers() {
	pm := s.peerManagerFor()
	st := s.inventory()
	st.load()
	st.mu.Lock()
	if st.loadFailed {
		st.mu.Unlock()
		// Spec §5.4: unreadable/corrupt doc = peers config absent (the
		// existing quarantine path). Server starts LOCAL-ONLY: no
		// half-federation. An uplink with a wrong or missing token would be
		// a security incident, not a degraded state.
		log.Printf("[peers] peers config unavailable — local mode")
		pm.mu.Lock()
		pm.started = true
		pm.mu.Unlock()
		return
	}
	ids := make([]string, 0, len(st.doc.DefaultPeers))
	records := make(map[string]defaultPeerRecord, len(st.doc.DefaultPeers))
	for id, rec := range st.doc.DefaultPeers {
		ids = append(ids, id)
		records[id] = *rec
	}
	st.mu.Unlock()
	sort.Strings(ids)

	pm.mu.Lock()
	pm.started = true
	pm.mu.Unlock()

	// Every entry gets a runtime record (disabled ones so the API view is
	// complete); only enabled ones get a lifecycle goroutine.
	for _, id := range ids {
		rec := records[id]
		pm.registerRuntime(rec)
	}
	for i, id := range ids {
		if !records[id].Enabled {
			continue
		}
		if err := s.validatePeerListen(records[id].Listen); err != nil {
			// P48-01: a persisted listen that collides with this server's own
			// listener is a config-time fatal error, not a bind retry loop.
			// Name it once and do not spawn the peer.
			log.Printf("[peers] %s: fatal config error: %v — peer not started", id, err)
			continue
		}
		if i > 0 {
			time.Sleep(peerSpawnStagger)
		}
		go pm.spawnLoop(id)
	}
}

// registerRuntime creates (or leaves) the runtime record for one config
// entry. Idempotent: the existing runtime is the truth (FM-1.3 single owner).
func (pm *peerManager) registerRuntime(rec defaultPeerRecord) *peerRuntime {
	pm.mu.Lock()
	defer pm.mu.Unlock()
	if rt := pm.peers[rec.ID]; rt != nil && !rt.stopped {
		return rt
	}
	rt := &peerRuntime{
		cfg:     rec,
		stop:    make(chan struct{}),
		dialNow: make(chan struct{}, 1),
		state:   peerStateRetrying, // §5.2: spawn is always retrying first
	}
	if !rec.Enabled {
		rt.state = "" // disabled: outside the §4 machine, honest absence on the wire
	}
	pm.peers[rec.ID] = rt
	return rt
}

// ---------------------------------------------------------------------------
// Credential sealing (§6)
// ---------------------------------------------------------------------------

// sealPeerToken seals a raw token for at-rest storage via the existing
// CredentialStore derivation (AES-256-GCM; 0600 files owned by the store).
// RETURNS the blob + fingerprint; the plaintext never leaves the call chain.
func sealPeerToken(store *CredentialStore, raw string) (sealed, fp string, err error) {
	sealed, err = store.seal([]byte(raw))
	if err != nil {
		return "", "", err
	}
	return sealed, tokenFingerprint(raw), nil
}

// unsealPeerToken reverses it for the next dial. Failure is the
// PEER_TOKEN_UNSEALABLE state (spec §5.1): entry marked, NO retry, operator
// fix — a mismatch loop against a token that can never succeed is the
// defect this avoids.
func unsealPeerToken(store *CredentialStore, sealed string) (string, error) {
	raw, err := store.open(sealed)
	if err != nil {
		return "", err
	}
	return string(raw), nil
}

// peerCredentials resolves the CredentialStore for peer tokens. The default
// store is shared with the P8-07 vault; PROBE_PEER_SECRET_STORE moves peer
// tokens to their own file when an operator wants the split.
func (s *Server) peerCredentials() (*CredentialStore, error) {
	pm := s.peerManagerFor()
	pm.mu.Lock()
	if pm.credStore != nil {
		st := pm.credStore
		pm.mu.Unlock()
		return st, nil
	}
	pm.mu.Unlock()
	if env := strings.TrimSpace(getenvDefault("PROBE_PEER_SECRET_STORE", "")); env != "" {
		st, err := OpenCredentialStore(env)
		if err != nil {
			return nil, err
		}
		pm.mu.Lock()
		pm.credStore = st
		pm.mu.Unlock()
		return st, nil
	}
	st, err := s.credentials()
	if err != nil {
		return nil, err
	}
	pm.mu.Lock()
	pm.credStore = st
	pm.mu.Unlock()
	return st, nil
}

// ---------------------------------------------------------------------------
// Spawn loop (§4) — owns retry pacing, terminal gating, panic conversion
// ---------------------------------------------------------------------------

// spawnLoop is the lifecycle per peer. Serialised by single ownership: one
// goroutine per id, replacement stops the old one first (FM-1.3).
func (pm *peerManager) spawnLoop(id string) {
	defer func() {
		// FM-1.1 extends to the caller side: even the lifecycle wrapper
		// cannot crash the server.
		if p := recover(); p != nil {
			log.Printf("[peers] %s: lifecycle panic recovered: %v", id, p)
			pm.srv.auditPeer(id, "peer.panic", fmt.Sprintf("lifecycle panic recovered: %v", p), map[string]any{})
		}
	}()
	backoff := peerBackoffInitial
	for {
		rl, err := pm.buildRelay(id)
		if err != nil {
			// Unsealable token (§5.1): mark auth-rejected, NO retry.
			pm.transition(id, peerStateAuthRejected, linkStateDetail{TokenUnsealable: true})
			pm.srv.auditPeer(id, "peer.refused", "token unsealable: credential store rejected the sealed blob",
				map[string]any{"state": peerStateAuthRejected, "reason": "PEER_TOKEN_UNSEALABLE"})
			log.Printf("[peers] %s: token unsealable — no retry (operator fix required)", id)
			return
		}
		pm.attachRelay(id, rl)

		runErr := rl.RunUplinkOnly()

		pm.mu.Lock()
		rt := pm.peers[id]
		if rt == nil || rt.stopped {
			pm.mu.Unlock()
			return // deleted or replaced while we ran
		}
		// Terminal states keep their state; nothing here may clear them
		// (§4: terminal means hopeless, not broken).
		if isTerminalPeerState(rt.state) {
			pm.mu.Unlock()
			return
		}
		// A typed policy refusal is the upstream's answer (P22-05): terminal.
		if rf := rl.LastRefusal(); rf != nil {
			rt.detail = linkStateDetail{RefusalCode: rf.Code, RefusalReason: rf.Reason}
			if !rf.Retryable() {
				rt.state = peerStateAuthRejected
				pm.mu.Unlock()
				pm.srv.auditPeer(id, "peer.refused", rf.Reason,
					map[string]any{"state": peerStateAuthRejected, "code": rf.Code})
				return // terminal: no retry, ever
			}
		}
		// Transport drop after having been up → retrying (§4).
		rt.state = peerStateRetrying
		rt.detail = linkStateDetail{}
		// P30-20: name the failure for the network view. The relay object is
		// about to be replaced, and its own error text goes with it.
		if runErr != nil {
			rt.lastError = runErr.Error()
		} else if rt.lastError == "" {
			rt.lastError = "peer link dropped and is retrying"
		}
		pm.mu.Unlock()
		_ = runErr // the state machine above IS the handling of the return

		// Dial-now short-circuits the remaining backoff and resets it (§2).
		select {
		case <-rt.stop:
			return
		case <-rt.dialNow:
			backoff = peerBackoffInitial
			continue
		case <-time.After(backoff):
		}
		backoff *= 2
		if backoff > peerBackoffMax {
			backoff = peerBackoffMax
		}
	}
}

// buildRelay constructs the relay for a peer's CURRENT config, unsealing the
// token fresh each spawn (a PUT rotation must take effect on the next dial
// without a restart).
func (pm *peerManager) buildRelay(id string) (*relay.Relay, error) {
	pm.mu.Lock()
	rt := pm.peers[id]
	if rt == nil || rt.stopped {
		pm.mu.Unlock()
		return nil, errors.New("peer not running")
	}
	rec := rt.cfg
	storeRef := pm.credStore
	pm.mu.Unlock()

	store := storeRef
	if store == nil {
		var err error
		store, err = pm.srv.peerCredentials()
		if err != nil {
			return nil, err
		}
	}
	raw, err := unsealPeerToken(store, rec.TokenSealed)
	if err != nil {
		return nil, err
	}
	// P31-12 (P31-03 §5.1): the L1 material is resolved HERE, once per dial,
	// and only when the posture demands a handshake. Under the shipped
	// allow-plaintext default every field below stays empty and no key file is
	// opened — the same laziness rule P31-10 applied to secLedgerOf.
	l1 := pm.l1ConfigFor(rec)
	serverName := ""
	if pm.srv != nil {
		serverName = pm.srv.canonicalHostname()
	}
	return relay.New(relay.Config{
		UpstreamURL: rec.Upstream,
		RelayID:     rec.ID,
		ServerName:  serverName,
		Token:       raw,
		MaxAgents:   rec.MaxAgents,
		ListenAddr:  rec.Listen,
		// P19-01 compat: peer records carry no downstream agent-token field,
		// so a nested-relay peer keeps its pre-P19-01 admission. The gap —
		// per-peer downstream tokens for nested relays — is flagged for
		// P19-02, which owns the protocol work this unit defers.
		AllowAnyDownstream: true,

		// P33-15: the peer record's ca_pem is the wss:// verification anchor;
		// empty keeps the P19-01 loud refusal (never an unverified dial).
		UpstreamCAPEM: []byte(rec.CAPEM),

		// P31-12: empty under allow-plaintext (the default) — see l1ConfigFor.
		UplinkSec:    l1.UplinkSec,
		L1Identity:   l1.Identity,
		L1FromID:     l1.FromID,
		L1ToID:       l1.ToID,
		L1ToPin:      l1.ToPin,
		L1SealedFunc: l1.OnSealed,
	}), nil
}

// attachRelay installs the relay + hooks and moves the runtime into
// retrying. Hook callbacks capture id, not the pointer, and re-resolve under
// the lock — a replaced runtime must never be mutated by a stale hook.
func (pm *peerManager) attachRelay(id string, rl *relay.Relay) {
	pm.mu.Lock()
	rt := pm.peers[id]
	if rt == nil || rt.stopped {
		pm.mu.Unlock()
		return
	}
	rt.relay = rl
	rt.state = peerStateRetrying
	rt.detail = linkStateDetail{}
	pm.mu.Unlock()

	// §4 connected: registration accepted + peer_hello consumed. The
	// version check below reads the UPSTREAM's version from peer_hello
	// (spec: relay-side mismatch = upstream older than the minimum that
	// carries the frame types we send).
	rl.SetUplinkUpCallback(func() {
		hello := rl.PeerHelloSnapshot()
		peerVer := ""
		if hello != nil {
			peerVer = hello.Version
		}
		// P30-20: retain the last known upstream on the RUNTIME. The relay
		// that reported it is rebuilt on the next retry, so without this the
		// network view loses the identity the moment the link drops — the
		// degraded edge would name an address with no peer, which is the
		// half-answer the P21-03 comment promises not to give.
		pm.mu.Lock()
		if rt := pm.peers[id]; rt != nil {
			if hello != nil {
				cp := *hello
				rt.lastPeer = &cp
			}
			rt.lastUpAt = time.Now().UTC().Format(time.RFC3339Nano)
			rt.lastError = ""
		}
		pm.mu.Unlock()

		if peerVersionMismatch(peerVer) {
			pm.transition(id, peerStateVersionMismatch, linkStateDetail{
				PeerVersion: peerVer, RequiredMin: peerReadyLevelMin,
			})
			// §4: version-mismatch is operator-gated; the link itself stays
			// connected-shaped, but the state records the halt. The dial
			// remains up (degraded vocabulary: an old peer still connects);
			// only the FRAME exchanges it cannot have are withheld by the
			// sender-side gates already in the wire code.
			pm.srv.auditPeer(id, "peer.registered",
				"registration accepted, version negotiation flagged mismatch",
				map[string]any{"state": peerStateVersionMismatch,
					"peer_version": peerVer, "required_min": peerReadyLevelMin})
			return
		}
		pm.transition(id, peerStateConnected, linkStateDetail{})
		// P25-05R: adoption is the moment the forward policy learns its
		// uplink. A peer flagged `uplink` wires THIS server's forwardURL to
		// the adopted peer's server URL + token, so relay/relay_all stop
		// deferring on chain root the moment the peer is live. Idempotent
		// per value: re-adopting the same target is a logged no-op.
		// Config is re-read by id inside applyPeerUplink (hook contract:
		// capture id, never the runtime pointer).
		pm.applyPeerUplink(id)
		pm.startHostAgent(id)
		pm.srv.auditPeer(id, "peer.registered", "", map[string]any{"state": peerStateConnected})
	})

	// FM-1.1: machine-side panic hook.
	rl.SetPanicCallback(func(msg string) {
		pm.transition(id, peerStateRetrying, linkStateDetail{})
		pm.srv.auditPeer(id, "peer.panic", "panic recovered on uplink loop: "+msg,
			map[string]any{"state": peerStateRetrying})
	})

	// Downstream listener for nested-relay peers (FM-1.5). A peer
	// configured to accept agents MUST bind its socket — the hard
	// acceptance line's defect class ("returns a port, binds nothing") is
	// refused here by construction for the listen-set case.
	//
	// P31-170: the bind is retried while the peer is live, because a
	// one-shot bind turned a momentary holder of the port (another process
	// starting up, a sibling peer, an operator's own probe) into a
	// permanently unbound peer: ListenAndServe returns EADDRINUSE at once,
	// the error was only logged, the peer still reported connected, and
	// nothing ever tried again. Measured as
	// TestP1702ListenSetBindsSocket red under `go test ./...` (cross-package
	// parallelism on 6 CPUs) and green when the package ran alone. A nested
	// relay lives behind exactly that contention in production, so the
	// retry is the product behaviour, not a test accommodation: the socket
	// is taken when it is free, and giving up is a logged, bounded event.
	if rt.cfg.Listen != "" {
		go func() {
			defer func() {
				if p := recover(); p != nil {
					log.Printf("[peers] %s: downstream listener panic recovered: %v", id, p)
				}
			}()
			const bindWindow, bindMin, bindMax = 15 * time.Second, 20 * time.Millisecond, 500 * time.Millisecond
			deadline := time.Now().Add(bindWindow)
			backoff := bindMin
			for attempt := 1; ; attempt++ {
				err := rl.StartDownstreamListener()
				if err == nil {
					return // the listener served and exited: the relay was stopped
				}
				if time.Now().After(deadline) || !pm.ownsLiveRuntime(id) {
					log.Printf("[peers] %s: downstream listener: %v (gave up after %d attempts in %s)",
						id, err, attempt, bindWindow)
					return
				}
				if attempt == 1 || attempt%10 == 0 {
					log.Printf("[peers] %s: downstream listener attempt %d: %v (retrying)", id, attempt, err)
				}
				time.Sleep(backoff)
				if backoff < bindMax {
					if backoff *= 2; backoff > bindMax {
						backoff = bindMax
					}
				}
			}
		}()
	}
}

// ownsLiveRuntime answers whether this peer still has a runtime that has not
// been stopped, so a retry loop can stop with the peer instead of outliving it.
func (pm *peerManager) ownsLiveRuntime(id string) bool {
	pm.mu.Lock()
	defer pm.mu.Unlock()
	rt := pm.peers[id]
	return rt != nil && !rt.stopped
}

// applyPeerUplink wires the server's forward target to an adopted peer's
// server URL + token (P25-05R). A no-op unless the peer's config carries
// uplink:true. The token is unsealed here, inside the adoption path, and
// handed to SetUplinkForwardTarget; sealed bytes never leave the call
// chain (§6).
//
// P30-13: the no-op is keyed on the WHOLE declaration — target, token and the
// server name a link registers — never on the target alone. A peer record can
// be renamed (delete + create under a new id) while the upstream URL stays
// put; the upstream has already recorded the OLD name against this link id, so
// returning on target equality left a live link declaring a name no node
// carries, and mergeProof's absent-name branch then kept it as its own node
// forever. The name is not the target: same target, different declaration, is
// a change.
//
// The name is sent at REGISTRATION and cannot be repaired on a live socket,
// so a changed name under an unchanged target retires the link instead of
// re-setting the target: the next forward dials a link that declares the
// current name. Re-setting the target would take the P21-04 teardown path,
// which closes the forwarder but leaves the pointer, and every later
// uplinkForward() would hand back that dead link.
func (pm *peerManager) applyPeerUplink(id string) {
	pm.mu.Lock()
	rt := pm.peers[id]
	if rt == nil || rt.stopped || !rt.cfg.Uplink {
		pm.mu.Unlock()
		return
	}
	peerURL := rt.cfg.Upstream
	sealed := rt.cfg.TokenSealed
	pm.mu.Unlock()

	cur, curTok, curName := pm.srv.uplinkForwardState()

	store, err := pm.srv.peerCredentials()
	if err != nil {
		log.Printf("[peers] %s: uplink wiring skipped, credential store unavailable: %v", id, err)
		return
	}
	raw, err := unsealPeerToken(store, sealed)
	if err != nil {
		log.Printf("[peers] %s: uplink wiring skipped, token unsealable: %v", id, err)
		return
	}

	// B4 (P30-15): the token half is an EQUALITY test against the unsealed
	// credential, not a presence test. `curTok != ""` read "a token exists" as
	// "the token is right", so a record deleted and recreated under the same id
	// and upstream with a ROTATED token took the early return: the live link kept
	// the retired credential and connect()'s re-dial after any drop presented it.
	// The name half is unchanged and stays correct — an unchanged name is not a
	// declaration change (P30-14 axis 3), so only the rotated-token case changes
	// behaviour here.
	sameDeclaration := cur == peerURL && curTok != "" && curName == id && curTok == raw

	// Same target, different declaration under it. Two shapes, one repair: a
	// changed NAME (retire and re-declare it) and a changed CREDENTIAL (rebuild
	// the link on the new secret). Both are the same operation, and the third
	// shape — no link wired at all — is the ordinary adoption.
	nameChangedUnderSameTarget := cur == peerURL && curName != id
	credentialRotated := cur == peerURL && curTok != "" && curTok != raw
	firstWiring := cur != peerURL || curTok == ""

	if sameDeclaration {
		return
	}

	// P30-15 (B1): retirement and re-declaration are ONE operation. Retiring
	// alone left every client already forwarded on the link stranded — open
	// socket, local row still "relayed", every frame refused MirrorStale, and
	// s.forwardLinks still holding the retired link so the operator's own
	// repair affordance answered "already forwarded". ReDeclareUpstream stores
	// the new declaration AND carries those clients onto the new link.
	n, rerr := pm.srv.ReDeclareUpstream(peerURL, raw, id)
	switch {
	case nameChangedUnderSameTarget:
		log.Printf("[peers] %s: uplink re-declared — retired the live link, next forward names %s, %d carried client(s) re-forwarded", id, id, n)
	case credentialRotated:
		log.Printf("[peers] %s: uplink credential rotated — link rebuilt on the new token, %d carried client(s) re-forwarded", id, n)
	case firstWiring:
		log.Printf("[peers] %s: uplink wired — forward target set to %s (peer adoption), %d carried client(s) re-forwarded", id, peerURL, n)
	default:
		log.Printf("[peers] %s: uplink re-declared — %d carried client(s) re-forwarded", id, n)
	}
	if rerr != nil {
		log.Printf("[peers] %s: %d carried client(s) could not be re-forwarded: %v", id, n, rerr)
	}
}

// transition updates the state machine with the §7 audit trail. Safe to call
// from any goroutine; no-ops when the peer is gone or state+detail unchanged.
func (pm *peerManager) transition(id, state string, detail linkStateDetail) (from string, changed bool) {
	pm.mu.Lock()
	rt := pm.peers[id]
	if rt == nil || rt.stopped {
		pm.mu.Unlock()
		return "", false
	}
	from = rt.state
	if from == state && rt.detail == detail {
		pm.mu.Unlock()
		return from, false
	}
	rt.state = state
	rt.detail = detail
	pm.mu.Unlock()
	pm.srv.auditPeer(id, "peer.state_changed", "",
		map[string]any{"from": from, "to": state, "detail": detail})
	return from, true
}

// stopRuntime tears one peer's live link down (disable/delete). The runtime
// record is removed from the map; the §2 rule that runtime peerRecord rows
// follow their own retention is untouched (they live in serversDoc.Peers).
func (pm *peerManager) stopRuntime(id string) {
	pm.mu.Lock()
	rt := pm.peers[id]
	if rt == nil || rt.stopped {
		pm.mu.Unlock()
		return
	}
	rt.stopped = true
	close(rt.stop)
	rl := rt.relay
	a := rt.hostAgent
	rt.hostAgent = nil
	delete(pm.peers, id)
	pm.mu.Unlock()
	if a != nil {
		a.Stop()
	}
	if rl != nil {
		rl.Stop()
	}
}

// applyConfig is the FM-1.3 live-apply: called by PUT/POST/action after the
// document is persisted. Equality check first (no-op on identical config),
// then replace: stop the old runtime, register the new, spawn when enabled.
// peerManager remains the single owner — this is the ONLY path that creates
// lifecycle goroutines besides boot.
func (pm *peerManager) applyConfig(rec defaultPeerRecord) {
	pm.mu.Lock()
	rt := pm.peers[rec.ID]
	if rt != nil && !rt.stopped && rt.cfg.equal(rec) {
		// Identical config re-apply: no-op (fork-bomb guard). Link an
		// enable/disable change through even when the rest is identical.
		if rt.cfg.Enabled == rec.Enabled {
			pm.mu.Unlock()
			return
		}
	}
	if rt != nil && !rt.stopped {
		rt.stopped = true
		close(rt.stop)
		if rt.relay != nil {
			rt.relay.Stop()
		}
	}
	// P30-16: a replaced config is a new lifetime for this peer id. The host
	// agent belongs to the OLD one — left running it would keep presenting the
	// retired id (and, after a rename, the retired credential) upstream while
	// the new runtime starts its own.
	var superseded *agent.Agent
	if rt != nil {
		superseded = rt.hostAgent
		rt.hostAgent = nil
	}
	pm.mu.Unlock()
	if superseded != nil {
		superseded.Stop()
	}

	if !rec.Enabled {
		pm.mu.Lock()
		delete(pm.peers, rec.ID)
		rt2 := &peerRuntime{cfg: rec, stop: make(chan struct{}), dialNow: make(chan struct{}, 1)}
		rt2.stopped = false
		rt2.state = "" // disabled: outside the §4 machine
		pm.peers[rec.ID] = rt2
		pm.mu.Unlock()
		return
	}

	pm.registerRuntime(rec)
	go pm.spawnLoop(rec.ID)
}

// dialNow forces an immediate reconnect with backoff reset (§2 action).
func (pm *peerManager) dialNow(id string) bool {
	pm.mu.Lock()
	rt := pm.peers[id]
	if rt == nil || rt.stopped {
		pm.mu.Unlock()
		return false
	}
	select {
	case rt.dialNow <- struct{}{}:
	default:
	}
	rl := rt.relay
	pm.mu.Unlock()
	if rl != nil {
		rl.Redial() // drop a live link so the loop redials immediately
	}
	return true
}

// registerConnector creates the runtime for a NEW config entry and spawns it
// when enabled. POST path.
func (pm *peerManager) registerConnector(rec defaultPeerRecord) {
	if !rec.Enabled {
		pm.mu.Lock()
		rt := &peerRuntime{cfg: rec, stop: make(chan struct{}), dialNow: make(chan struct{}, 1)}
		pm.peers[rec.ID] = rt
		pm.mu.Unlock()
		return
	}
	pm.registerRuntime(rec)
	go pm.spawnLoop(rec.ID)
}

// peerUplinkReadings renders every configured peer's uplink for the server's
// own network view (P30-20).
//
// The reading comes from the running relay, not from the config record: the
// record says where the operator WANTS this peer to go, the relay says where
// this process actually dialled and whether that socket is live. A peer that is
// enabled but has not dialled yet is reported down with the reason the dialling
// path is not up, which is the honest answer and the one an operator acts on.
//
// A disabled peer is not a configured-but-down link — the operator turned it
// off — so it publishes nothing (absence stays absence).
func (pm *peerManager) peerUplinkReadings() []uplinkReading {
	pm.mu.Lock()
	type peerSnapshot struct {
		id       string
		upstream string
		rl       *relay.Relay
		state    string
		peer     *relay.PeerHello
		upAt     string
		lastErr  string
	}
	snaps := make([]peerSnapshot, 0, len(pm.peers))
	for id, rt := range pm.peers {
		if rt == nil || rt.stopped || !rt.cfg.Enabled {
			continue
		}
		var peerCopy *relay.PeerHello
		if rt.lastPeer != nil {
			p := *rt.lastPeer
			peerCopy = &p
		}
		snaps = append(snaps, peerSnapshot{
			id: id, upstream: rt.cfg.Upstream, rl: rt.relay, state: rt.state,
			peer: peerCopy, upAt: rt.lastUpAt, lastErr: rt.lastError,
		})
	}
	pm.mu.Unlock()

	out := make([]uplinkReading, 0, len(snaps))
	for _, sn := range snaps {
		r := uplinkReading{
			Upstream:    normalizeUpstreamURL(sn.upstream),
			State:       "down",
			StateReason: "peer link is dialling: no registration completed yet",
			ConnectedAt: sn.upAt,
		}
		if sn.peer != nil {
			r.Peer = &peerIdentity{
				ID:         sn.peer.ID,
				Name:       sn.peer.Name,
				Version:    sn.peer.Version,
				ListenAddr: sn.peer.ListenAddr,
			}
			r.Version = sn.peer.Version
		}
		if sn.lastErr != "" {
			r.StateReason = sn.lastErr
		}
		// The live relay is the authority on liveness while it exists.
		if sn.rl != nil && sn.rl.UplinkConnected() {
			r.State = "up"
			r.StateReason = ""
		}
		r.To, r.Name = uplinkNodeIdentity(r)
		out = append(out, r)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Upstream < out[j].Upstream })
	return out
}

// snapshot renders the peers view: config (fp only — never the secret) +
// live §4 state. Every config key emitted (R3 discipline).
func (pm *peerManager) snapshot() []peerConfigView {
	pm.mu.Lock()
	defer pm.mu.Unlock()
	ids := make([]string, 0, len(pm.peers))
	for id := range pm.peers {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	out := make([]peerConfigView, 0, len(ids))
	for _, id := range ids {
		rt := pm.peers[id]
		if rt == nil {
			continue
		}
		out = append(out, peerConfigView{
			ID:           rt.cfg.ID,
			Upstream:     rt.cfg.Upstream,
			TokenFP:      rt.cfg.TokenFP,
			TokenPresent: rt.cfg.TokenSealed != "",
			Enabled:      rt.cfg.Enabled,
			Uplink:       rt.cfg.Uplink,
			Listen:       rt.cfg.Listen,
			MaxAgents:    rt.cfg.MaxAgents,
			CreatedAt:    rt.cfg.CreatedAt,
			UpdatedAt:    rt.cfg.UpdatedAt,
			LinkState:    rt.state,
			StateDetail:  rt.detail,
			IdentityFP:   rt.cfg.IdentityFP,
			CAPEM:        rt.cfg.CAPEM,
		})
	}
	return out
}

// configView fetches one peer's view (nil when absent).
func (pm *peerManager) configView(id string) *peerConfigView {
	all := pm.snapshot()
	for i := range all {
		if all[i].ID == id {
			return &all[i]
		}
	}
	return nil
}

// ---------------------------------------------------------------------------
// peerConfigView — the API projection. §6: token_present + token_fp, never
// the secret. Every config key is emitted (R3 discipline).
// ---------------------------------------------------------------------------

type peerConfigView struct {
	ID           string `json:"id"`
	Upstream     string `json:"upstream"`
	TokenFP      string `json:"token_fp"`
	TokenPresent bool   `json:"token_present"`
	Enabled      bool   `json:"enabled"`
	// P25-05R: true when this peer is wired as the server's forward uplink
	// on adoption (R3: every config key is emitted).
	Uplink      bool            `json:"uplink"`
	Listen      string          `json:"listen"`
	MaxAgents   int             `json:"max_agents"`
	CreatedAt   string          `json:"created_at"`
	UpdatedAt   string          `json:"updated_at"`
	LinkState   string          `json:"link_state"`
	StateDetail linkStateDetail `json:"state_detail"`
	// P31-12: the pin in force for this peer (§5.3 D14). Emitted because every
	// config key this build stores is emitted (R3 discipline) and because an
	// operator re-pinning needs to read what is there now. Empty = no pin yet.
	IdentityFP string `json:"identity_fp,omitempty"`
	// P33-15: the CA PEM in force for a wss:// upstream (public material).
	// Empty = no CA configured (wss refuses loudly unless skip-verify is set).
	CAPEM string `json:"ca_pem,omitempty"`
}

// getenvDefault is the local env fallback (no global import churn in tests).
func getenvDefault(key, def string) string {
	if v := strings.TrimSpace(osGetenv(key)); v != "" {
		return v
	}
	return def
}

// equal is the FM-1.3 config-equality predicate (spec: "Config equality").
func (r defaultPeerRecord) equal(other defaultPeerRecord) bool {
	return r.ID == other.ID && r.Upstream == other.Upstream &&
		r.TokenFP == other.TokenFP && r.Enabled == other.Enabled &&
		r.Listen == other.Listen && r.MaxAgents == other.MaxAgents &&
		r.Uplink == other.Uplink && r.CAPEM == other.CAPEM
}
