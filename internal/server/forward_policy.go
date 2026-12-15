package server

// P21-04 — forward_policy is enforced, not merely stored.
//
// The policy surface existed since Step 11 (protocol.TypeForwardPolicy and
// POST/GET /api/v1/agents/{id}/forward-policy) but routing ignored it: every
// arriving client was registered on whichever server it reached. This file is
// the decision layer that runs BEFORE registration, plus the guards the
// forwarding path needs and the read-only mirror a downstream server keeps so
// its own UI can still show a forwarded agent as `relayed`.
//
// Three policies, one meaning each:
//   - local      register on the server the client reached. Nothing is
//                forwarded, even when an uplink exists.
//   - relay      the client registers UPSTREAM; this server keeps a read-only
//                mirror record (relayed=true, via=<forwarder id>).
//   - relay_all  as relay, and recursion is allowed to continue up the chain
//                until a server with `local` or a chain root (no uplink).
//
// Two properties are load-bearing and are why the guards ship here:
//   - a chain root (no uplink configured) TERMINATES the policy: relay and
//     relay_all register locally there. Without that rule the default policy
//     would refuse every agent on a standalone server.
//   - refusals are named. "forwarding failed" is the defect this unit removes;
//     every refusal carries one of the codes below and its own error string.

import (
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"os"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/gorilla/websocket"

	"github.com/falke-ai-circuit/probe/internal/protocol"
)

const (
	// PolicyLocal, PolicyRelay and PolicyRelayAll are the three enforcement
	// policies. The zero/unknown value is never treated as a policy.
	PolicyLocal    = "local"
	PolicyRelay    = "relay"
	PolicyRelayAll = "relay_all"

	// DefaultLinkMaxAgents is the relay default a per-link limit falls back
	// to when none is configured (internal/relay/relay.go:57).
	DefaultLinkMaxAgents = 100

	// MaxForwardHops bounds a chain even when no id repeats: a hop counter is
	// a backstop for a chain that grows without a cycle (misconfiguration,
	// relay spam), not a substitute for the traversed set.
	MaxForwardHops = 8
)

// Refusal codes for the forwarding path. Distinct per cause so a caller can
// tell policy denial from a limit, a loop, or an allowlist miss.
const (
	RefusalPolicyDenied  = "FORWARD_POLICY_DENIED"
	RefusalLinkMaxAgents = "FORWARD_MAX_AGENTS"
	RefusalLoop          = "FORWARD_LOOP"
	RefusalAllowlist     = "FORWARD_ALLOWLIST_DENIED"
	RefusalMirrorStale   = "FORWARD_MIRROR_HAS_NO_LIVE_UPSTREAM"
	// RefusalAgentRevoked is the deny-list refusal. It carries the FORWARD_
	// family marker (internal/relay.IsForwardRefusalCode) because it travels
	// the same one-frame answer as every other forwarding refusal, and it is
	// named separately from FORWARD_POLICY_DENIED so an operator can tell "a
	// policy kept this client local" from "this identity is denied".
	RefusalAgentRevoked = "FORWARD_AGENT_REVOKED"
	// RefusalAgentNameShape is the P31-32 admission refusal for an advertised
	// name that claims a topology position the client does not hold — a name
	// carrying "relay/" or any '/' at all. Separate from RefusalAgentRevoked
	// because the fix is different: this client was not denied, it was told
	// to stop composing ids. It stays in the FORWARD_ family so it rides the
	// same one-frame answer and lands in the agent's own policy log line.
	RefusalAgentNameShape = "FORWARD_AGENT_NAME_SHAPE"
)

// ForwardRefusalError is a named refusal from the forwarding path. Code is
// stable; Error() is the human string quoted in tests and logs.
type ForwardRefusalError struct {
	Code    string
	AgentID string
	Reason  string
}

func (e *ForwardRefusalError) Error() string { return e.Code + ": " + e.Reason }

// refPolicyDenied builds the policy refusal.
func refPolicyDenied(agentID, policy string) error {
	return &ForwardRefusalError{
		Code:    RefusalPolicyDenied,
		AgentID: agentID,
		Reason:  fmt.Sprintf("policy denies forwarding for agent %s (policy=%s)", agentID, policy),
	}
}

// refLinkMaxAgents builds the per-link limit refusal. It names the limit: an
// operator must be able to raise it without reading the source.
func refLinkMaxAgents(linkID string, limit int) error {
	return &ForwardRefusalError{
		Code:   RefusalLinkMaxAgents,
		Reason: fmt.Sprintf("max_agents limit %d reached on link %s", limit, linkID),
	}
}

// refLoop builds the loop refusal for an id already present in the chain.
func refLoop(relayID string, chain Chain) error {
	return &ForwardRefusalError{
		Code:   RefusalLoop,
		Reason: fmt.Sprintf("loop refused — relay %s already in the uplink chain %v", relayID, chain.Traversed),
	}
}

// refAllowlist builds the allowlist refusal.
func refAllowlist(relayID string) error {
	return &ForwardRefusalError{
		Code:   RefusalAllowlist,
		Reason: fmt.Sprintf("relay %s is not in the downstream allowlist", relayID),
	}
}

// refMirrorStale builds the read-only mirror refusal: a write or exec against
// a mirrored record whose upstream is gone must fail, never answer from the
// stale copy.
func refMirrorStale(agentID, via string) error {
	return &ForwardRefusalError{
		Code:    RefusalMirrorStale,
		AgentID: agentID,
		Reason:  fmt.Sprintf("mirror is read-only: agent %s relayed via %s has no live upstream", agentID, via),
	}
}

// Chain is the per-hop forwarding record: a hop counter plus the set of relay
// ids the request has already traversed. It is mutated per hop (Next) and
// carried on the wire so the receiving server can refuse a cycle.
type Chain struct {
	Hops      int      `json:"hops"`
	Traversed []string `json:"traversed,omitempty"`
}

// Has reports whether id already appears in the chain.
func (c Chain) Has(id string) bool {
	if id == "" {
		return false
	}
	for _, t := range c.Traversed {
		if t == id {
			return true
		}
	}
	return false
}

// Next returns the chain after one hop through relayID, or a loop refusal if
// that id is already present or the hop budget is spent.
func (c Chain) Next(relayID string) (Chain, error) {
	if c.Has(relayID) {
		return c, refLoop(relayID, c)
	}
	if c.Hops+1 > MaxForwardHops {
		return c, &ForwardRefusalError{
			Code:   RefusalLoop,
			Reason: fmt.Sprintf("hop budget %d exhausted at relay %s (chain %v)", MaxForwardHops, relayID, c.Traversed),
		}
	}
	next := Chain{
		Hops:      c.Hops + 1,
		Traversed: append(append([]string(nil), c.Traversed...), relayID),
	}
	return next, nil
}

// ForwardDecision is the outcome of applying the policy to one arrival.
// Forward=false always carries a Reason: "registered locally" is a decision,
// not an absence of one.
type ForwardDecision struct {
	Forward bool
	Policy  string
	Reason  string
}

// DecideForward applies the policy. ownID is this server's identity in the
// chain; linkID is the forwarding link (this server as an upstream client).
//
// Rules, in order:
//  1. no uplink -> chain root -> register locally (relay/relay_all terminate)
//  2. policy local -> register locally
//  3. own id already in the chain -> loop refusal (never forward into
//     ourselves)
//  4. relay / relay_all -> forward
func DecideForward(agentID, policy, ownID, linkID string, uplinkConfigured bool, chain Chain) (ForwardDecision, error) {
	if policy == "" {
		// GetForwardPolicy's documented default is relay: to be explicit
		// about recursion, an unset policy means relay_all semantics.
		policy = PolicyRelayAll
	}
	switch policy {
	case PolicyLocal, PolicyRelay, PolicyRelayAll:
	default:
		return ForwardDecision{Policy: policy}, refPolicyDenied(agentID, policy)
	}
	if !uplinkConfigured {
		return ForwardDecision{Policy: policy, Reason: "chain root: no uplink configured, registered locally"}, nil
	}
	if policy == PolicyLocal {
		return ForwardDecision{Policy: policy, Reason: "policy local: not forwarded"}, nil
	}
	if chain.Has(ownID) {
		return ForwardDecision{Policy: policy}, refLoop(ownID, chain)
	}
	if _, err := chain.Next(linkID); err != nil {
		return ForwardDecision{Policy: policy}, err
	}
	return ForwardDecision{Forward: true, Policy: policy, Reason: "policy " + policy + ": forwarded upstream"}, nil
}

// RelayAllowlist is the P7-owned allowlist mechanics behind one call. This
// unit must CALL it and refuse on a miss; it does not own its storage.
type RelayAllowlist interface {
	// Allows reports whether the relay identity may forward downstream
	// clients into this server. fingerprint may be empty for deployments
	// that key on id only.
	Allows(relayID, fingerprint string) bool
}

// MirroredAgent is the downstream server's read-only record of an agent it
// forwarded upstream. It is a mirror, not a registration: it never carries a
// write path and never answers a command.
type MirroredAgent struct {
	AgentID        string   `json:"agent_id"`
	Via            string   `json:"via"`
	Relayed        bool     `json:"relayed"`
	Policy         string   `json:"policy,omitempty"`
	UpstreamLive   bool     `json:"upstream_live"`
	ForwardedAt    string   `json:"forwarded_at,omitempty"`
	ChainTraversed []string `json:"chain_traversed,omitempty"`
}

// mirrorStore is the guarded map behind the mirror. A separate mutex keeps
// the mirror off the hot s.mu path.
type mirrorStore struct {
	mu      sync.RWMutex
	records map[string]MirroredAgent
}

// markMirrored records (or refreshes) a mirrored agent.
func (s *Server) markMirrored(rec MirroredAgent) {
	if rec.AgentID == "" {
		return
	}
	rec.Relayed = true
	s.mirror.mu.Lock()
	if s.mirror.records == nil {
		s.mirror.records = make(map[string]MirroredAgent)
	}
	s.mirror.records[rec.AgentID] = rec
	s.mirror.mu.Unlock()
}

// setMirrorUpstreamLive flips the liveness bit of a mirrored record. When a
// forwarder loses its upstream the mirror stays visible but stale.
func (s *Server) setMirrorUpstreamLive(via string, live bool) {
	s.mirror.mu.Lock()
	for id, rec := range s.mirror.records {
		if rec.Via == via {
			rec.UpstreamLive = live
			s.mirror.records[id] = rec
		}
	}
	s.mirror.mu.Unlock()
}

// dropMirrored removes a mirror record when its forwarder is gone.
func (s *Server) dropMirrored(agentID string) {
	s.mirror.mu.Lock()
	delete(s.mirror.records, agentID)
	s.mirror.mu.Unlock()
}

// mirroredAgent returns a copy of one record.
func (s *Server) mirroredAgent(agentID string) (MirroredAgent, bool) {
	s.mirror.mu.RLock()
	defer s.mirror.mu.RUnlock()
	rec, ok := s.mirror.records[agentID]
	return rec, ok
}

// MirroredAgents returns the mirror, ordered by agent id so callers and tests
// get a stable document.
func (s *Server) MirroredAgents() []MirroredAgent {
	s.mirror.mu.RLock()
	out := make([]MirroredAgent, 0, len(s.mirror.records))
	for _, rec := range s.mirror.records {
		out = append(out, rec)
	}
	s.mirror.mu.RUnlock()
	sort.Slice(out, func(i, j int) bool { return out[i].AgentID < out[j].AgentID })
	return out
}

// MirrorWriteGuard is the read-only-by-construction check. Any write or exec
// aimed at a mirrored record is refused unless its upstream is live — and even
// then the write goes upstream, never to the mirror (the mirror has no write
// path). Returns nil for agents that are not mirrored.
func (s *Server) MirrorWriteGuard(agentID string) error {
	rec, ok := s.mirroredAgent(agentID)
	if !ok {
		return nil
	}
	if !rec.UpstreamLive {
		return refMirrorStale(agentID, rec.Via)
	}
	return &ForwardRefusalError{
		Code:    RefusalMirrorStale,
		AgentID: agentID,
		Reason:  fmt.Sprintf("mirror is read-only: agent %s is mirrored via %s; writes go upstream, not to the mirror", agentID, rec.Via),
	}
}

// serverChainID is this server's identity as a chain hop. It mirrors the id
// peerIdentitySnapshot publishes, so a peer's chain names what peers see.
func (s *Server) serverChainID() string {
	s.uplinkMu.RLock()
	id := s.serverID
	s.uplinkMu.RUnlock()
	if id != "" {
		return id
	}
	host, _ := os.Hostname()
	return "server-" + host
}

// forwardLinkID is the id this server uses when it forwards upstream. A
// forwarder may override it (SetForwarderID); the default is derived so two
// servers on one host never share an id.
func (s *Server) forwardLinkID() string {
	s.forwardMu.RLock()
	defer s.forwardMu.RUnlock()
	return s.forwardLinkIDLocked()
}

// forwardLinkIDLocked is forwardLinkID for callers already holding forwardMu.
func (s *Server) forwardLinkIDLocked() string {
	if s.forwarderID != "" {
		return s.forwarderID
	}
	return "fwd-" + s.serverChainID()
}

// uplinkForwardState returns the configured forward target AND the server id a
// link built now would declare, in one lock acquisition (P25-05R, P30-13): the
// adoption path compares all three values, and reading them under separate
// locks could compare a target from one adoption against a name from the next.
func (s *Server) uplinkForwardState() (addr, token, serverID string) {
	s.forwardMu.RLock()
	defer s.forwardMu.RUnlock()
	return s.forwardURL, s.forwardToken, s.forwardServerID
}

// RetireForwarder drops the live uplink link without touching the configured
// target, so the next forward dials a fresh one.
//
// P30-13: a link declares its owner at registration, so a name that changes
// under an unchanged target cannot be repaired on the existing socket — the
// upstream has already recorded the old name against this link id. The target
// is unchanged, which is why SetUplinkForwardTarget is NOT the tool here: it
// is the target-change path, and it leaves the retired pointer in place (see
// the P21-04 note on forwarder). Clearing the pointer is what makes the next
// uplinkForward() build a link that declares the current name.
//
// P30-15: retirement ALONE strands every client already forwarded on the link —
// it keeps an open socket and a local row that still says relayed, while every
// frame it sends is refused MirrorStale and the upstream row goes inactive. The
// retirement is therefore only half of a re-declaration; ReDeclareUpstream is
// the whole of it. This remains for callers that want the drop and nothing else.
func (s *Server) RetireForwarder() {
	s.forwardMu.Lock()
	f := s.forwarder
	s.forwarder = nil
	// P31-48: a retirement is a DECISION, so it invalidates any re-dial the
	// schedule already committed to. The generation bump is what the schedule
	// checks after its timer fires; the cancel below stops one that is waiting.
	s.forwardGen++
	s.forwardMu.Unlock()
	s.cancelUplinkReconnect()
	if f != nil {
		go f.Close()
	}
}

// ReDeclareUpstream re-points this server's uplink at (addr, token) declaring
// serverID, and carries the clients the old link served onto the new one.
//
// P30-15 (B1): a rename repairs the declaration and, done alone, strands every
// client already forwarded on the retired link — the socket stays open, the
// local row still reads relayed, and every frame is dropped with
// FORWARD_MIRROR_HAS_NO_LIVE_UPSTREAM while the operator's own repair
// affordance answers "already forwarded". Retirement and re-declaration are one
// operation, so they are one call: the target/token/name are stored, the old
// forwarder is dropped, and every s.forwardLinks entry that named it is
// re-forwarded on a link built from the new declaration.
//
// A client whose re-forward FAILS is deliberately forgotten from s.forwardLinks:
// a stale entry makes openForwardPolicy report "already forwarded" for work that
// did not happen, and a truthful "not forwarded" is what lets the operator (or
// the client's next arrival) repair it. The returned count is how many were
// carried onto the new link; the error is the first failure, already logged.
func (s *Server) ReDeclareUpstream(addr, token, serverID string) (int, error) {
	s.forwardMu.Lock()
	old := s.forwarder
	s.forwardURL = strings.TrimSpace(addr)
	s.forwardToken = token
	s.forwardServerID = strings.TrimSpace(serverID)
	s.forwarder = nil
	// P31-48: a re-declaration also invalidates a committed re-dial — the
	// schedule must not dial the target it captured before this new one was
	// configured.
	s.forwardGen++
	s.forwardMu.Unlock()
	s.cancelUplinkReconnect()
	if old != nil {
		go old.Close()
	}
	n, err := s.reforwardCarriedLinks(old)
	// P31-161: the uplink is wired NOW. Clients that landed locally because no
	// uplink existed at their arrival were never re-evaluated; reconcile them
	// here so they are re-parented without a client reconnect.
	if moved := s.reconcilePendingLandings(); moved > 0 {
		log.Printf("[forward] uplink re-declared: %d locally-landed client(s) re-parented upstream", moved)
	}
	return n, err
}

// reforwardCarriedLinks re-registers every client whose owned link was built on
// old (any link when old is nil) and rebinds it to the current forwarder. The
// client's socket and local row are untouched — only its upstream channel moves,
// which is the whole point: the client never notices a peer rename.
func (s *Server) reforwardCarriedLinks(old *UplinkForwarder) (int, error) {
	type carried struct {
		agent string
		link  *ForwardedLink
	}
	s.forwardMu.RLock()
	list := make([]carried, 0, len(s.forwardLinks))
	for agentID, link := range s.forwardLinks {
		if link == nil {
			continue
		}
		if old != nil && link.f != old {
			continue // this client is already on a newer link
		}
		list = append(list, carried{agent: agentID, link: link})
	}
	s.forwardMu.RUnlock()
	if len(list) == 0 {
		return 0, nil
	}

	var firstErr error
	done := 0
	for _, c := range list {
		if err := s.reforwardOne(c.agent); err != nil {
			// Forget the stale entry: it must never answer "already
			// forwarded" for a link that cannot carry a frame.
			s.forgetForwardLink(c.agent)
			if firstErr == nil {
				firstErr = err
			}
			log.Printf("[forward] agent %s NOT re-declared after the uplink change: %v — its stale link record is dropped so the policy can be applied again", c.agent, err)
			continue
		}
		done++
	}
	log.Printf("[forward] uplink re-declared: %d of %d carried client(s) re-forwarded", done, len(list))
	return done, firstErr
}

// reforwardOne moves ONE carried client onto the current forwarder. A direct
// client's frames are delivered to its own socket; a relayed client's inbound
// frames keep flowing through the channel's sink, which is rebound to the new
// link. Both kinds are re-registered with the same agent_info frame the arrival
// path sends, so the new link is indistinguishable from a fresh arrival.
func (s *Server) reforwardOne(agentID string) error {
	// A relayed client: its channel owns a sink, and rebinding that is the
	// whole repair (no local socket to deliver to).
	s.mu.RLock()
	conn := s.conns[agentID]
	s.mu.RUnlock()
	if vc, ok := conn.(*virtualConn); ok && vc != nil {
		link, err := s.reRegisterAgentRow(agentID, func(p []byte) {
			_ = vc.WriteMessage(websocket.TextMessage, p)
		})
		if err != nil {
			return err
		}
		vc.sink = func(p []byte) { _ = link.Send(p) }
		vc.onClose = link.Close
		return nil
	}

	deliver := func(p []byte) {
		tr, terr := s.resolveAgentTransport(agentID)
		if terr != nil {
			return
		}
		if tr.NeedsWriteLock && tr.WriteMu != nil {
			tr.WriteMu.Lock()
			defer tr.WriteMu.Unlock()
		}
		_ = tr.Conn.WriteMessage(websocket.TextMessage, p)
	}
	_, err := s.reRegisterAgentRow(agentID, deliver)
	return err
}

// SetForwardServerID names the server a forwarder link will declare as its
// owner (P30-11). It is the id the upstream already lists this box under: the
// adopted peer record's id, which is the relay id this server registers with
// upstream. Empty means "not known from a peer record", and uplinkForward then
// falls back to this server's own chain id.
//
// Set before SetUplinkForwardTarget: a target change tears the live link down,
// and the next link must be built with the name that is current at that point.
func (s *Server) SetForwardServerID(id string) {
	s.forwardMu.Lock()
	s.forwardServerID = strings.TrimSpace(id)
	s.forwardMu.Unlock()
}

// SetUplinkForwardTarget points this server at the upstream it forwards
// clients into. An empty address means no uplink: relay/relay_all terminate
// here as a chain root, which is also the default for every standalone
// deployment.
func (s *Server) SetUplinkForwardTarget(addr, token string) {
	s.forwardMu.Lock()
	s.forwardURL = strings.TrimSpace(addr)
	s.forwardToken = token
	f := s.forwarder
	s.forwardMu.Unlock()
	if f != nil {
		// A target change is a new link: stop the old one so the next
		// forward dials the configured address rather than the stale one.
		go f.Close()
	}
	// P31-161: this is the uplink coming up. Clients that landed locally under
	// DecideForward rule 1 (no uplink at arrival) are re-evaluated here, so the
	// decision flips and they are re-parented without a client reconnect. A
	// server with no waiting landing does no work and does not dial.
	if moved := s.reconcilePendingLandings(); moved > 0 {
		log.Printf("[forward] uplink wired: %d locally-landed client(s) re-parented upstream", moved)
	}
}

// uplinkForward returns the forwarder, creating it on first use. nil means
// this server has no uplink and is therefore a chain root.
func (s *Server) uplinkForward() *UplinkForwarder {
	s.forwardMu.RLock()
	f, addr := s.forwarder, s.forwardURL
	s.forwardMu.RUnlock()
	if f != nil || addr == "" {
		return f
	}
	s.forwardMu.Lock()
	defer s.forwardMu.Unlock()
	if s.forwarder == nil && s.forwardURL != "" {
		nf := NewUplinkForwarder(s.forwardURL, s.forwardToken, s.forwardLinkIDLocked())
		// P30-01: declare this box so the upstream can fold this forwarder
		// link into the peer node it already lists for the same machine.
		nf.SetHostID(s.ownHostID())
		// P30-11: and declare WHICH server this link belongs to, when this
		// server knows a name the upstream already lists — the adopted peer
		// record's id. That is the only name a link can use: an id the
		// upstream has never seen would make mergeProof refuse a fold that
		// is correct, so an unknown owner declares NOTHING and the guarded
		// host-id fallback answers instead (one candidate folds, two
		// refuse). This is why the value is not defaulted: "no claim" is a
		// truthful state, and an invented name is not.
		if s.forwardServerID != "" {
			nf.SetServerID(s.forwardServerID)
		}
		// P30-10: and declare WHICH LISTENER this link belongs to. The host
		// id above proves the box; on the measured OVH shape the box has two
		// listeners and two links, so the upstream needs the port to tell
		// them apart. This is always a truthful claim from this server —
		// it IS the listener — so unlike ServerID (which may name a peer
		// record the upstream has yet to list) it does not need a guard.
		nf.SetOwnerListen(s.ownListenAddr())
		// P31-48: the loss callback now carries the identity of the link that
		// died AND the declaration generation it was built under, because the
		// re-dial schedule must be able to tell a DROP from a DELIBERATE drop
		// (retire, re-declare). The mirror half is unchanged and still runs
		// first.
		linkGen := s.forwardGen
		nf.SetLossCallback(func() {
			s.setMirrorUpstreamLive(nf.LinkID(), false)
			s.noteUplinkLoss(nf, linkGen)
		})
		// P31-11: this link carries peer control frames in BOTH directions.
		// Inbound: a revocation or deny-list sync the peer pushes. Outbound:
		// the deny-list snapshot this server pushes at registration, so a peer
		// that was disconnected when a revocation was written converges without
		// an outbox.
		nf.SetPeerControlHandler(s.handlePeerControl, s.revocationsSnapshot)
		// P31-45: and the identity every sync this link pushes declares. It is
		// the SAME accessor the downstream twin (sendDenyListSync) reads —
		// ownServerID — passed as a function so a link built before boot
		// resolved this server's name still declares the live value. One
		// spelling of the concept, both directions.
		nf.SetOriginSource(s.ownServerID)
		// P31-40: and the L1 dialing half. Without it this link spoke
		// plaintext even on a server running --uplink-sec=require, because the
		// flag was enforced only by the LISTENER arm — a `require` server that
		// dialled OUT was unenforced on its own outbound leg. The material is
		// a function so the posture, ids and pin are read when the dial
		// happens, not when this link object was built.
		//
		// Under the shipped default l1ForwardMaterial returns an EMPTY config
		// before touching any store, and connect() then dials byte-for-byte as
		// it did before this unit (A2).
		nf.SetL1Material(s.l1ForwardMaterial)
		// P31-140F: and the POSTURE the material answers. These are two
		// setters because they are two facts: the material says what this dial
		// can seal WITH, the posture says whether it must seal AT ALL. Gating
		// on the former made the fail-open case (no readable K1 under
		// `require`) indistinguishable from the shipped default, so the dial
		// registered plaintext on a server that had asked for sealing. The
		// posture is read here as a function for the same reason the material
		// is: it is the live flag, evaluated when the dial happens.
		nf.SetL1Posture(s.uplinkSecRequires)
		// And the pin the completed handshake establishes, on the same durable
		// record the listener path writes: first sealed contact pins, exactly
		// as it does for the peer backend's relay dial.
		nf.SetOnSealed(func(peerFP, _ string) {
			if peerID, _ := s.forwardPeerIdentity(); peerID != "" {
				s.pinPeerIdentity(peerID, peerFP)
			}
		})
		s.forwarder = nf
	}
	return s.forwarder
}

// forwardArrival applies the policy to one arriving client and, when the
// policy says forward, registers it upstream and returns the live link. A nil
// link with a nil error means "registered locally" — a decision, not a
// failure. first is the client's first payload (its AgentInfo envelope), which
// is also the upstream's registration signal on the new channel.
// forwardArrivalFn, when non-nil, replaces forwardArrival for the direct
// arrival path. It exists so a test cell can pin arrival ordering with explicit
// gates instead of sleeps: each arrival signals its own arrival and then blocks
// until the cell releases it, so every precondition (armed mutex, adopted
// entry, finished refusal, completed registration) is observable before the
// next step. Test seam only: nil in production, and nil means the real policy
// engine below runs (P28-20).
var forwardArrivalFn func(agentID string, chain Chain, deliver func([]byte), first []byte) (*ForwardedLink, error)

func (s *Server) forwardArrival(agentID string, chain Chain, deliver func([]byte), first []byte) (*ForwardedLink, error) {
	if forwardArrivalFn != nil {
		return forwardArrivalFn(agentID, chain, deliver, first)
	}
	// P22-06: the policy resolver is forwardPolicyFor — the suffix-aware
	// lookup that maps a relayed row (relay/<link>/<name>) onto the
	// per-name policy row, and honours the -forward-all default. Deciding
	// from GetForwardPolicy here would lose the suffix and strand every
	// relayed client behind the untagged default.
	policy := s.forwardPolicyFor(agentID)
	f := s.uplinkForward()
	dec, err := DecideForward(agentID, policy, s.serverChainID(), s.forwardLinkID(), f != nil, chain)
	if err != nil {
		return nil, err
	}
	if !dec.Forward {
		return nil, nil
	}
	link, err := f.ForwardAgent(ForwardRegistration{
		AgentID: agentID,
		Chain:   chain,
		Deliver: deliver,
		// P22-06: a post-open refusal means the upstream registration never
		// happened, so the local twin (registry row, session, link record,
		// mirror) is torn down BEFORE the refusal travels downstream —
		// otherwise a loop refusal leaves a dual-registered row behind and
		// the chain "terminates" nowhere.
		OnRefused: func(code, reason string) {
			s.refuseTeardownForwardedAgent(agentID)
			log.Printf("[forward] upstream refused agent %s after channel open (%s: %s) — local twin torn down", agentID, code, reason)
		},
	}, first)
	if err != nil {
		return nil, err
	}
	s.markMirrored(MirroredAgent{
		AgentID:        agentID,
		Via:            link.Via,
		Relayed:        true,
		Policy:         dec.Policy,
		UpstreamLive:   true,
		ForwardedAt:    nowRFC3339(),
		ChainTraversed: append([]string(nil), chain.Traversed...),
	})
	s.noteForwardLink(agentID, link)
	return link, nil
}

// P22-06: pipeForwardedAgent is gone — a forwarded direct client now keeps
// its socket on this server (dual registration in handleWebSocket) and its
// frames mirror upstream from handleMessages, so a policy toggle can take
// effect mid-run without touching the client's connection.

// writeForwardRefusal tells a client why it was not admitted, in the protocol
// envelope shape an agent already understands, then the caller closes.
//
// P28-03: this used to write a FLAT {"type","code","error"} frame. Envelope
// declares `Error *ErrorInfo`, so a string in that slot made every refusal
// undecodable: the agent's read loop fell into its "invalid JSON" branch,
// handleCommand never ran, and the refusal was never classified — the client
// redialed at zero delay (~1,600 dials/s measured). The frame now matches the
// protocol of record.
//
// P31-122 (A1): the writer SEALS under an active E2E posture. Until this unit
// it wrote a plaintext TEXT frame unconditionally, and the client decrypts
// EVERY inbound frame whenever the posture is active — so on the shipped
// default (`--e2e=true`) the refusal reached the read loop, failed
// `openInboundFrame` with `cipher: message authentication failed`, and the
// loop `continue`d before `protocol.DecodeEnvelope` ever ran. policyRefusalLine
// never saw it: the feature worked ONLY with encryption off, which is the
// opposite of the default posture. Measured on the default posture at 9de8971:
// `7008  e2e decrypt error on server frame: decrypt: cipher: message
// authentication failed`, `FORWARD_AGENT_REVOKED` never printed; at
// `--e2e=false` the same code printed the named refusal 10 times.
//
// The seal is s.encryptAgentFrame's — the same dual helper pongs already use
// (relay_ws.go), so "sealed when active, plaintext when not" has ONE author and
// an inactive-posture regression is a change to that helper, not to a second
// copy here.
//
// P28-11 (O2): mu is the write mutex that guards conn, passed EXPLICITLY
// because ownership cannot be inferred from inside this helper and the Go mutex
// is not reentrant. Contract: the caller passes the mutex only when it does NOT
// hold it; nil means no other goroutine can write this socket. Call sites:
//
//   - plaintext-hello refusal (pre-registration): nil. The agent id is not
//     parsed yet, the socket is not in s.conns, and no deliver closure exists.
//   - arrival refusal: the mutex armed before forwardArrival, unlocked here.
//     It must be taken because the deliver closure for this arrival can
//     already have written a frame on the same socket inside ForwardAgent's
//     write-failure window.
//
// P28-13: passing the armed mutex here is independent of whether the arrival
// may delete its map entry. A delete is licensed only while no live connection
// has since registered under the id (server_ws.go refusal branch); the mutex a
// refused arrival still holds is always the right one to write under, because
// every writer for that socket resolved the same entry at arm time.
// P31-128 (D3' corrected by P31-132): the peer REPLACES the old `peerSeals
// bool`. A bool was a key choice wearing a testimony's clothes — the caller
// stated the answer instead of stating the peer, which is U1. The writer
// (sealAgentWard) derives the key from peer FACTS; this function only names the
// socket, the lock, the code and the peer.
//
// The classification of the one call site that used to pass `false` is by the
// TABLE and not by its old bool: a plaintext hello on an E2E-active server
// holds no key and never negotiated a record, so it lands in R2 → plaintext
// carrying E2E_KEY_REQUIRED, which is the byte-identical outcome the old
// literal produced and the only frame that client can read.
func (s *Server) writeForwardRefusal(conn *websocket.Conn, mu *sync.Mutex, peer agentWardPeer, code string, err error) {
	if conn == nil {
		return
	}
	env := protocol.Envelope{
		Type:  "error",
		Error: &protocol.ErrorInfo{Code: code, Message: err.Error()},
	}
	// The mutex is taken INSIDE the deliver closure, not around it: the L3 arm
	// enters sealAgentFrameFor, which holds rec.outMu across its deliver call,
	// so the order must be outMu → socket-mu — the same order sendAgentFrame
	// establishes. Locking mu out here would invert it (socket-mu → outMu) and
	// put this refusal path in a cycle with every ordinary agent-ward command.
	//
	// Ordering is unchanged in every other respect: one frame, one write, and
	// the socket's mutex still serialises it against the arrival's deliver
	// closure and the pong path (P28-11 / P28-13).
	arm, werr := s.sealAgentWard(peer, env, func(msgType int, payload []byte) error {
		if mu != nil {
			mu.Lock()
			defer mu.Unlock()
		}
		return conn.WriteMessage(msgType, payload)
	})
	if werr != nil {
		log.Printf("[server] refusal %s not written (arm=%s): %v", code, arm, werr)
	}
}

// refusalEnvelopePayload marshals a refusal as a protocol Envelope: Type
// "error", Error{Code, Message}. The pure builder exists so the wire shape has
// one author and a test can assert the exact bytes without a socket.
func refusalEnvelopePayload(code, message string) []byte {
	payload, _ := json.Marshal(protocol.Envelope{
		Type:  "error",
		Error: &protocol.ErrorInfo{Code: code, Message: message},
	})
	return payload
}

// forwardCounters instruments admission so parity between the direct and
// relayed paths is measurable instead of assumed.
type forwardCounters struct {
	admittedDirect  atomic.Int64
	admittedRelayed atomic.Int64
	deniedDirect    atomic.Int64
	deniedRelayed   atomic.Int64
}

// admitInbound applies the server's rate limiter to an inbound agent message.
// Both paths — a direct WebSocket and a channel behind a relay — call this,
// which is the parity the unit requires: a relayed client is admitted by the
// same limiter, not by an inherited accident of the transport. A nil limiter
// means unlimited (the standalone default) and is reported as admitted.
func (s *Server) admitInbound(agentID string, relayed bool) bool {
	ok := true
	if s.rateLimit != nil {
		ok = s.rateLimit.Allow(agentID)
		if ok {
			// Admission only: the slot is released immediately. Commands
			// that hold a slot hold it around their own in-flight window.
			s.rateLimit.Release()
		}
	}
	switch {
	case relayed && ok:
		s.forwardStats.admittedRelayed.Add(1)
	case relayed && !ok:
		s.forwardStats.deniedRelayed.Add(1)
	case ok:
		s.forwardStats.admittedDirect.Add(1)
	default:
		s.forwardStats.deniedDirect.Add(1)
	}
	return ok
}

// nowRFC3339 is the timestamp format the mirror uses.
func nowRFC3339() string { return time.Now().UTC().Format(time.RFC3339Nano) }

// refFingerprint normalizes a relay's self-declared fingerprint slot before
// it reaches the allowlist. Empty stays empty: P7 owns what a fingerprint is.
func refFingerprint(fp string) string { return strings.TrimSpace(fp) }

// forwardRefusalPayload marshals the one-frame refusal an agent/relay peer
// understands. Shared by the direct path (writeForwardRefusal) and the
// in-session path (handleMessages P23-14 refusal) so the wire shape has one
// author. P28-03: the shape is the protocol Envelope (nested Error), not the
// flat map that no Envelope decode could accept.
func forwardRefusalPayload(fr *ForwardRefusalError) []byte {
	return refusalEnvelopePayload(fr.Code, fr.Error())
}

// refuseRelayRegistration answers a relay registration with one
// forward_refused control frame on channel 0, then closes the socket. The
// frame carries the code, so a forwarder can surface the named refusal instead
// of a bare disconnect.
func (s *Server) refuseRelayRegistration(conn *websocket.Conn, magic byte, err error) {
	code, _ := isForwardRefusal(err)
	reason := err.Error()
	if code == "" {
		code = RefusalPolicyDenied
	}
	payload, _ := json.Marshal(map[string]string{
		"type":   "forward_refused",
		"code":   code,
		"reason": reason,
	})
	if conn == nil {
		return
	}
	conn.WriteMessage(websocket.BinaryMessage, makeRelayFrame(magic, 0, payload))
	conn.Close()
}

// refuseRelayChannel answers one channel with a forward_refused control frame
// carrying that channel's id, so the relay can fail the right client, and then
// RELEASES the channel.
//
// P31-33 (F1): the frame alone is not a refusal. A refusal that leaves the
// pending virtualConn in session.channels is a demand for one max_agents slot
// per attempt — channel_open counts len(session.channels) against the link's
// limit (relay_ws.go:669), so a client that can name itself into a refusal can
// deny every other agent on its relay. Measured at 487ca5e: 5 refusals left 5
// channels [13 14 10 11 12]; on a link declaring max_agents:4, four denied
// attempts and an innocent agent got FORWARD_MAX_AGENTS with
// registered=false. The deletion mirrors channel_close — both maps, ownership
// guarded — and is therefore a release, not a second teardown path with its
// own rules.
func (s *Server) refuseRelayChannel(session *relaySession, channelID uint32, err error) {
	// THE SEQUENCE HAS ONE OWNER: author → drop → notify → release.
	//
	// P31-128 §3 (U2). Each door used to drop the record FIRST and call this
	// function second, by which time the record the peer negotiated was gone:
	// the author fell through to the posture arm, the refusal carried no
	// payload_b64, the relay wrote its own plaintext envelope, and an L3-first
	// agent read those JSON bytes as an L3 frame and failed the link with no
	// code. Authoring FIRST is the fix — the keys are ECDH output held in the
	// record, so there is nothing to rederive once it is dropped.
	forAgent, arm, aerr := s.agentRefusalBytesForChannel(session, channelID, err)
	if aerr != nil {
		log.Printf("[server] relay %s channel %d: refusal could not be authored (%s): %v",
			session.relayID, channelID, arm, aerr)
	}
	if arm.sealed() {
		log.Printf("[server] relay %s channel %d: refusal sealed for the agent under the %s key",
			session.relayID, channelID, arm)
	}
	// THEN drop, under the record's own ownership token, so the refusal cannot
	// orphan the record that would answer RELAY_CHANNEL_ALREADY_SEALED for the
	// process life — and cannot strip a live replacement's keys either.
	s.dropRefusedChannelRecord(session, channelID)
	// THEN release, THEN notify. P31-168: the frame is the peer's only proof
	// that this channel is gone, so it must not be readable before the channel
	// IS gone. Measured at 57486a3: the write came first and the map delete
	// second, and a peer that answered the refusal with the obvious question —
	// "is it still in the map?" — could read the pre-refusal state. The window
	// is one goroutine scheduling decision wide, which is why the cell passed
	// alone and went red under load (TestP3123_EnforceRefusesClaimedAgentItDoesNotOwn,
	// "the refused channel is still in the session channel map").
	//
	// The release owns no wire step: it deletes the map entry, aborts the
	// exchange, and is the last thing that needs the entry. Nothing below reads
	// session.channels, so moving it ahead of the write cannot strand a
	// half-released channel — if the write fails (peer already gone) the
	// channel is still released, which is the state the old order also reached,
	// only earlier and unconditionally. Restored in P31-168F: commit 18b09b9
	// reverted it as an unrelated revert of forward_policy.go, and the cell it
	// was measured on went red again under load.
	s.releaseRefusedRelayChannel(session, channelID)
	s.notifyRelayChannelRefused(session, channelID, err, forAgent)
}

// dropRefusedChannelRecord forgets the record a REFUSED channel's exchange
// installed, and its sealed label with it. It is the one owner of that step for
// every door that refuses through refuseRelayChannel: the block used to be
// copy-pasted at nine sites, and the copy order (drop, then refuse) was the bug.
//
// The ownership token is P28-14/P31-72's and is not touched: a live replacement
// that already owns this composed id keeps its keys, and the sealed label is
// dropped only when the L3 drop proved the record was ours.
func (s *Server) dropRefusedChannelRecord(session *relaySession, channelID uint32) {
	if session == nil {
		return
	}
	session.channelsMu.RLock()
	vc := session.channels[channelID]
	session.channelsMu.RUnlock()
	if vc == nil {
		return
	}
	filed := vc.composedID()
	if filed == "" || !s.dropL3SessionOwnedBy(filed, vc) {
		return
	}
	s.dropSealedSession(filed)
}

// agentRefusalBytesForChannel builds the bytes the AGENT should read for this
// channel's refusal.
//
// P31-128 §2.4: the arm ORDER is the writer's now. This function only resolves
// the PEER (the channel), and sealAgentWard decides which key — one author of
// "which key" on both legs, and the relayed door can no longer re-decide it.
//
// The historical ordering fact is preserved rather than re-litigated: an L3
// session is not a posture, and a record can be live on an E2E-INACTIVE server
// (p3151's negotiating rig) where a plaintext envelope is just as fatal — the
// agent still reads those bytes as an L3 frame. sealAgentWard's table encodes
// that: R10 (live record) wins outright and never consults the posture.
func (s *Server) agentRefusalBytesForChannel(session *relaySession, channelID uint32, err error) ([]byte, agentWardArm, error) {
	if session == nil {
		return nil, agentWardArmNone, &agentWardUnavailable{Why: "nil relay session — no channel to address"}
	}
	session.channelsMu.RLock()
	vc := session.channels[channelID]
	session.channelsMu.RUnlock()
	return s.agentRefusalBytesForVC(session, vc, err)
}

// agentRefusalBytesForVC is the author itself, taking the channel rather than
// looking it up — because the REVOKE path has already removed the channel from
// session.channels by the time it notifies (revoke_enforcement.go deletes the
// entry, then writes the frame). A lookup-keyed author sees nil there and
// answers "this peer holds no key", which is how a revoked L3-live peer was
// left with a plaintext frame it reads as a seq fault. The caller that HOLDS
// the vc is the caller that can still name its key.
//
// The nil guard is BEFORE the peer is constructed: a nil *virtualConn would
// panic on the first fact method (composedID takes secMu).
func (s *Server) agentRefusalBytesForVC(session *relaySession, vc *virtualConn, err error) ([]byte, agentWardArm, error) {
	if session == nil || vc == nil {
		return nil, agentWardArmNone, &agentWardUnavailable{Why: "nil channel — no peer to address"}
	}

	code, _ := isForwardRefusal(err)
	if code == "" {
		code = RefusalPolicyDenied
	}
	env := protocol.Envelope{
		Type:  "error",
		Error: &protocol.ErrorInfo{Code: code, Message: err.Error()},
	}

	// The bytes are CAPTURED, not written: the relay carries them as
	// payload_b64 inside its control frame, so a nil error from this closure is
	// "captured", and the writer's arm is the report of which key produced them.
	var payload []byte
	arm, werr := s.sealAgentWard(vc, env, func(mt int, sealed []byte) error {
		payload = sealed
		return nil
	})
	return payload, arm, werr
}

// notifyRelayChannelRefused writes the one forward_refused control frame for a
// channel without touching any server state. The revoke teardown
// (closeSessionsFor) has already dropped its own channel and still has to tell
// the relay, so the WIRE has one author and the two callers differ only in who
// releases the slot.
//
// P31-122 (A3): the frame also carries `payload_b64` — the refusal ENVELOPE,
// sealed for the peer — whenever the caller has bytes. The relay cannot derive
// the key (it holds no fleet material, and a credential rotation makes its own
// token a per-node secret that is not the key), so the bytes the AGENT will
// read are authored HERE, by the party that already decrypted that agent's
// frame.
//
// P31-122S (F1): this function NO LONGER SEALS. It used to take an envelope and
// call encryptAgentFrame — the fleet key, unconditionally — which is how a
// relayed L3-live peer was handed a fleet-sealed frame whose AEAD header its
// L3-first reader parsed as a seq number, failing the link. The key decision now
// belongs to sealAgentFrameFor (via agentRefusalBytesForChannel); this function
// carries the resulting bytes verbatim, so there is exactly one author of "which
// key" on both legs. `forAgent` nil/empty means the peer holds no key this hop
// can name and the relay's plaintext envelope is the answer.
func (s *Server) notifyRelayChannelRefused(session *relaySession, channelID uint32, err error, forAgent []byte) {
	if session == nil || session.conn == nil {
		return
	}
	code, _ := isForwardRefusal(err)
	if code == "" {
		code = RefusalPolicyDenied
	}
	msg := map[string]interface{}{
		"type":       "forward_refused",
		"channel_id": channelID,
		"code":       code,
		"reason":     err.Error(),
	}
	// The sealed bytes travel as an opaque string: the control frame is relay
	// framing (never E2E-sealed, by construction), so the ciphertext rides
	// inside it instead of replacing it.
	if len(forAgent) > 0 {
		msg["payload_b64"] = base64.StdEncoding.EncodeToString(forAgent)
	}
	payload, _ := json.Marshal(msg)
	session.writeMu.Lock()
	writeErr := session.conn.WriteMessage(websocket.BinaryMessage, makeRelayFrame(session.magic, 0, payload))
	session.writeMu.Unlock()
	if writeErr != nil {
		// The peer is already gone; the release that follows still matters,
		// because a link can outlive one failed write (a half-closed socket).
		log.Printf("[server] relay %s: refusal frame for channel %d not delivered: %v",
			session.relayID, channelID, writeErr)
	}
}

// forwardPolicyFor resolves the policy for an agent id as this server knows
// it. A relayed client's registry id is relay/<link>/<name>; an operator sets
// the policy against the name they see on that agent, so the exact key is
// tried first and the trailing name second. Otherwise a relayed client would
// silently take the default and never recurse.
func (s *Server) forwardPolicyFor(agentID string) string {
	s.forwardMu.RLock()
	p, ok := s.forwardPolicies[agentID]
	all := s.forwardAll
	s.forwardMu.RUnlock()
	if ok {
		return p
	}
	if i := strings.LastIndex(agentID, "/"); i >= 0 && i+1 < len(agentID) {
		s.forwardMu.RLock()
		p, ok = s.forwardPolicies[agentID[i+1:]]
		s.forwardMu.RUnlock()
		if ok {
			return p
		}
	}
	if all {
		return PolicyRelayAll
	}
	return PolicyLocal
}

// SetForwarderID names this server when it acts as a forwarding hop.
func (s *Server) SetForwarderID(id string) {
	s.forwardMu.Lock()
	s.forwarderID = strings.TrimSpace(id)
	s.forwardMu.Unlock()
}

// SetRelayAllowlist installs the P7-owned allowlist called before a relay's
// downstream clients are accepted. nil means "no allowlist configured"
// (documented, not a silent pass): the gate is inactive on a standalone
// deployment that never sets it.
func (s *Server) SetRelayAllowlist(a RelayAllowlist) {
	s.forwardMu.Lock()
	s.relayAllowlist = a
	s.forwardMu.Unlock()
}

// relayAllowed calls the allowlist. It returns nil when no allowlist is
// installed, and a named refusal on a miss — never a silent accept.
func (s *Server) relayAllowed(relayID, fingerprint string) error {
	s.forwardMu.RLock()
	al := s.relayAllowlist
	s.forwardMu.RUnlock()
	if al == nil {
		return nil
	}
	if al.Allows(relayID, fingerprint) {
		return nil
	}
	return refAllowlist(relayID)
}

// isForwardRefusal reports whether err is a named forwarding refusal, and its
// code. Callers use it to answer with the right status instead of a generic
// failure string.
func isForwardRefusal(err error) (string, bool) {
	var fr *ForwardRefusalError
	if errors.As(err, &fr) {
		return fr.Code, true
	}
	return "", false
}
