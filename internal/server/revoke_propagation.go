package server

// P31-11 — a revocation written here is a revocation everywhere this server is
// linked to.
//
// Measured defect at 1d6e248: revocation is LOCAL. The operator handler calls
// s.revokedAgents.Revoke(agentID) (enrollment.go:747) and nothing sends it
// anywhere; `grep -rn "onsolidat" --include=*.go internal/ | grep -v _test`
// answers 0. The consequence is not cosmetic: an agent revoked on THIS server
// is invisible to a peer, so the same agent can arrive through a relay and be
// admitted there, answering to that peer's deny list instead of to ours.
//
// TRANSPORT: the existing peer control path, and nothing else. Every peer link
// this server holds already carries typed frames on control channel 0 of the
// 5-byte relay framing header:
//
//   - downstream links (a peer relayed INTO us): relay_ws.go:412/1093 writes
//     peer_hello down session.conn; relay_ws.go:454 routes inbound channel-0
//     frames to handleRelayControl (relay_ws.go:737).
//   - our uplink (we dialled a peer): forward_uplink.go:282 writes the
//     registration frame on channel 0; forward_uplink.go:371 reads channel-0
//     frames back in dispatch().
//
// Two frame types are added to that family, and no listener, port, socket or
// credential is invented:
//
//	revocation       {agent_id, origin, at, v}      one revocation, sent at the
//	                                                moment the operator writes it
//	revocation_sync  {agent_ids[], batch, batches}  the whole deny list, sent on
//	                                                every link establishment
//
// EMIT: handleV1RevokeAgent (enrollment.go:759) -> (*Server).propagateRevoke
//   -> sendDownstreamRevocation (relay_ws.go sessions) and
//      (*UplinkForwarder).SendControl (forward_uplink.go).
// RECEIVE: handleRelayControl case "revocation"/"revocation_sync"
//   (relay_ws.go:754) and UplinkForwarder.dispatch's control branch
//   (forward_uplink.go:384) -> (*Server).applyPeerRevocation.
//
// APPLY goes through the SAME path a local revocation uses, which is the whole
// point: the id lands in s.revokedAgents (the set P30-04 made durable) and the
// live sessions are torn down by s.closeSessionsFor, exactly as
// handleV1RevokeAgent does. The deny QUESTION is then answered by
// denyDecision (revoke_enforcement.go:113) — the same union resolver a local
// revocation is judged by, on both transports. A peer revocation that landed in
// a different lookup would be a second opinion, not propagation.
//
// DISCONNECTED PEER — CLOSED, and the closing mechanism is the set itself. A
// revocation written while a link is down is still written locally, so the
// next link establishment carries it in revocation_sync: the deny list is the
// queue, there is no separate outbox to drift out of sync with it. This also
// heals a peer restart, a link flap and a missed frame, because the sync is a
// full state statement rather than a delta replay.
//
// LOOPS: a received revocation is applied and NOT re-originated. Propagation
// therefore reaches DIRECTLY LINKED peers only — in a chain A—B—C a revocation
// on A reaches B and stops. That is a stated limit, not an oversight; the
// alternative (forwarding received revocations) needs an origin/epoch scheme
// this unit does not build, and a loop here would be a write storm on a
// security-critical file.
//
// TRUST BOUNDARY — stated plainly. Any peer that completes relay registration
// (bindRelayIdentity, relay_ws.go:353, on the shared fleet token) can push a
// revocation that denies ANY bare agent name on this server, including a name
// belonging to an agent that lives on another server: the deny list is a flat
// bare-name set with no namespace column, so an admitted peer can revoke across
// namespaces. That is a real limit and it is the price of the shared-token
// model the fleet already runs. It is not made worse here: a received name that
// cannot be a bare name (empty, contains '/', over maxBareNameLen) is refused
// rather than stored, so a peer cannot inject a composed or otherwise
// unnameable spelling into the deny list.

import (
	"encoding/json"
	"fmt"
	"log"
	"strings"
	"sync"
	"time"

	"github.com/gorilla/websocket"
)

// Frame types on control channel 0. One spelling each, used by the emitter and
// the receiver; a second literal is how the two drift apart.
const (
	frameRevocation     = "revocation"
	frameRevocationSync = "revocation_sync"
)

// revocationFrameVersion is the wire version of both frames. A receiver
// refuses a version it does not read rather than guessing at the fields.
const revocationFrameVersion = 1

// revocationSyncBatch bounds one sync frame. A sync is chunked rather than
// capped-and-dropped: dropping the tail would reopen exactly the gap the sync
// exists to close, and a bounded frame keeps a large deny list from becoming a
// single write that a relay's read deadline can time out on.
const revocationSyncBatch = 256

// revocationFrame is the single-revocation control frame.
//
// AgentID is the CANONICAL BARE name. The sender resolves the operator's id
// through canonicalAgentID before it puts it on the wire (propagateRevoke), so
// a composed-id revocation travels as the identity it names. That choice is
// what makes the frame work against a peer that has never seen the agent: the
// bare spelling is a literal hit in the peer's deny set, while a composed
// spelling is link-scoped to a link the peer does not have (identitySpellings,
// agent_identities.go:154). It is also why propagation does not widen the
// P31-09A cold-pairing hole — see the interaction note in
// P31-11_REVOCATION_PROPAGATION.md.
type revocationFrame struct {
	Type    string `json:"type"`
	V       int    `json:"v"`
	AgentID string `json:"agent_id"`
	Origin  string `json:"origin,omitempty"`
	At      string `json:"at,omitempty"`
}

// revocationSyncFrame is the full deny list, chunked. Batch/Batches are for
// the log line only; a receiver applies every chunk it gets and needs no
// ordering between them because the apply is idempotent.
type revocationSyncFrame struct {
	Type     string   `json:"type"`
	V        int      `json:"v"`
	AgentIDs []string `json:"agent_ids"`
	Batch    int      `json:"batch"`
	Batches  int      `json:"batches"`
	Origin   string   `json:"origin,omitempty"`
	At       string   `json:"at,omitempty"`
}

// revocationPropagation holds the counters an operator surface and the
// acceptance run read. Written under its own mutex; nothing branches on it.
type revocationPropagation struct {
	mu       sync.RWMutex
	sent     int
	received int
	applied  int
	refused  int
}

// RevocationPropagationStats is the read-only shape returned to callers.
type RevocationPropagationStats struct {
	Sent     int `json:"sent"`
	Received int `json:"received"`
	Applied  int `json:"applied"`
	Refused  int `json:"refused"`
}

// PropagationStats reports what this server has sent and applied. Exported so
// the acceptance run can prove the frame crossed the wire instead of inferring
// it from a deny that might have been local.
func (s *Server) PropagationStats() RevocationPropagationStats {
	s.revocationProp.mu.RLock()
	defer s.revocationProp.mu.RUnlock()
	return RevocationPropagationStats{
		Sent:     s.revocationProp.sent,
		Received: s.revocationProp.received,
		Applied:  s.revocationProp.applied,
		Refused:  s.revocationProp.refused,
	}
}

// ownServerID is the name this server declares to peers. Frames carry it so a
// receiver can drop its own echo — which happens on a link where both ends
// consider the other a peer.
func (s *Server) ownServerID() string {
	if id := s.peerIdentitySnapshot(); id != nil {
		return id.ID
	}
	return ""
}

// canonicalBareForRevocation turns the id an operator revoked into the spelling
// that travels. The mint registry resolves a composed or minted id to the
// identity it belongs to (the same resolution denyDecision performs); an id the
// registry does not know is passed through unchanged, because a bare name needs
// no resolution and a composed id the registry never saw cannot be resolved
// into one honestly.
func (s *Server) canonicalBareForRevocation(agentID string) string {
	if bare, ok := s.canonicalAgentID(agentID, ""); ok && bare != "" {
		return bare
	}
	return agentID
}

// propagatableName reports whether a name may cross a link, and names the
// reason when it may not.
//
// The rule is the admission rule read backwards: an agent can only be admitted
// under a name relayShapeRefusal accepts (revoke_enforcement.go:67), so a name
// that rule refuses can never identify an agent on the peer either. Storing one
// would not deny anything — it would only put an unnameable string in the deny
// document. The specific cases:
//
//   - empty: nothing to deny, and the peer's denyDecision refuses every
//     nameless arrival anyway (revoke_enforcement.go:114).
//   - '/': a composed spelling is link-scoped to the ISSUER's link id. The peer
//     has a different link id, so the spelling names nothing there; identity
//     scope (the only scope that crosses links) is what the sender resolves to
//     before sending.
//   - over maxBareNameLen: cannot be an admitted name, so refusing it keeps
//     the deny document free of entries that could never match.
func propagatableName(name string) (string, bool) {
	name = strings.TrimSpace(name)
	switch {
	case name == "":
		return "", true
	case len(name) > maxBareNameLen:
		return fmt.Sprintf("agent id is longer than %d bytes", maxBareNameLen), false
	case strings.ContainsRune(name, '/'):
		return "agent id contains '/' — composed ids are link-scoped to the issuer and name nothing here; send the canonical bare name", false
	}
	return "", true
}

// propagateRevoke fans one revocation out to every peer link this server holds.
// Called by handleV1RevokeAgent AFTER the local write succeeded, so a peer is
// never told about a revocation this server did not keep.
//
// Failure to send is not a failure of the revocation: the local set already
// holds it, and the next link establishment carries it in revocation_sync.
// Every send failure is logged with that repair named rather than swallowed.
func (s *Server) propagateRevoke(agentID string) {
	bare := s.canonicalBareForRevocation(agentID)
	if reason, ok := propagatableName(bare); !ok {
		log.Printf("[revoke] agent %s revoked locally but NOT propagated: %s (the local deny-list entry stands; it does not cross a link)", agentID, reason)
		return
	}
	payload, err := json.Marshal(revocationFrame{
		Type:    frameRevocation,
		V:       revocationFrameVersion,
		AgentID: bare,
		Origin:  s.ownServerID(),
		At:      time.Now().UTC().Format(time.RFC3339),
	})
	if err != nil {
		log.Printf("[revoke] agent %s: propagation frame not marshalled: %v", bare, err)
		return
	}
	if bare != agentID {
		log.Printf("[revoke] agent %s revoked as identity %s (registry resolution): propagating the identity", agentID, bare)
	}

	linkCount := 0
	// Downstream links: peers that registered with US.
	s.relayMu.RLock()
	sessions := make([]*relaySession, 0, len(s.relays))
	for _, rs := range s.relays {
		sessions = append(sessions, rs)
	}
	s.relayMu.RUnlock()
	for _, session := range sessions {
		if err := s.sendDownstreamControl(session, payload); err != nil {
			log.Printf("[revoke] %s not pushed to link %s: %v (carried by the next revocation_sync)", bare, session.relayID, err)
			continue
		}
		linkCount++
	}
	// Our uplink: the peer we dialled. Created on use, exactly as the forward
	// path creates it (uplinkForward, forward_policy.go:538) — propagation
	// does not add a second way to dial.
	if f := s.uplinkForward(); f != nil {
		if err := f.SendControl(payload, s.handlePeerControl); err != nil {
			log.Printf("[revoke] %s not pushed upstream via %s: %v (carried by the next revocation_sync)", bare, f.LinkID(), err)
		} else {
			linkCount++
		}
	}

	s.revocationProp.mu.Lock()
	s.revocationProp.sent++
	s.revocationProp.mu.Unlock()
	if linkCount == 0 {
		log.Printf("[revoke] agent %s revoked locally; no live peer link to carry it now (delivered on the next link establishment, which syncs the full deny list)", bare)
		return
	}
	log.Printf("[revoke] agent %s propagated to %d peer link(s)", bare, linkCount)
}

// sendDownstreamControl writes one control frame on a peer link that
// registered with this server. Same framing and same write mutex every other
// channel-0 write on that socket uses (sendPeerHello, relay_ws.go:1110), so a
// data frame and this one can never interleave on the wire.
func (s *Server) sendDownstreamControl(session *relaySession, payload []byte) error {
	if session == nil || session.conn == nil {
		return fmt.Errorf("link has no live socket")
	}
	frame := makeRelayFrame(session.magic, 0, payload)
	session.writeMu.Lock()
	defer session.writeMu.Unlock()
	return session.conn.WriteMessage(websocket.BinaryMessage, frame)
}

// revocationsSnapshot is the deny list as a link-sync payload, in the shape
// (*UplinkForwarder).SetPeerControlHandler expects. ok=false when the local
// document cannot be read: there is no honest snapshot of a set we cannot
// parse, and sending an empty list would tell the peer "nothing is revoked" —
// the one answer a compromised list must never produce.
func (s *Server) revocationsSnapshot() ([]string, bool) {
	if s.revokedAgents == nil || s.RevocationCompromised() {
		return nil, false
	}
	return s.revokedAgents.List(), true
}

// sendDenyListSync pushes this server's whole deny list down one link,
// chunked. Called at link establishment — handleRelayConnection after
// peer_hello, and UplinkForwarder.connect after registration — so a peer that
// was disconnected while a revocation was written converges without an outbox.
//
// An EMPTY deny list sends nothing at all: that is the state every deployment
// starts in, and a no-op frame on every link-up would be wire noise in exactly
// the case where there is nothing to converge.
func (s *Server) sendDenyListSync(session *relaySession) {
	if s.revokedAgents == nil || s.RevocationCompromised() {
		// A compromised document is not a list of revocations we can read, so
		// there is no honest snapshot to send. The local side already refuses
		// everything; the peer is not told "nothing is revoked".
		return
	}
	ids := s.revokedAgents.List()
	if len(ids) == 0 {
		return
	}
	batches := (len(ids) + revocationSyncBatch - 1) / revocationSyncBatch
	origin := s.ownServerID()
	at := time.Now().UTC().Format(time.RFC3339)
	for b := 0; b < batches; b++ {
		lo := b * revocationSyncBatch
		hi := lo + revocationSyncBatch
		if hi > len(ids) {
			hi = len(ids)
		}
		payload, err := json.Marshal(revocationSyncFrame{
			Type:     frameRevocationSync,
			V:        revocationFrameVersion,
			AgentIDs: ids[lo:hi],
			Batch:    b,
			Batches:  batches,
			Origin:   origin,
			At:       at,
		})
		if err != nil {
			log.Printf("[revoke] deny-list sync to link %s: marshal batch %d: %v", session.relayID, b, err)
			return
		}
		if err := s.sendDownstreamControl(session, payload); err != nil {
			log.Printf("[revoke] deny-list sync to link %s: batch %d/%d not sent: %v", session.relayID, b+1, batches, err)
			return
		}
	}
	log.Printf("[revoke] deny-list synced to link %s: %d entr(y/ies) in %d batch(es)", session.relayID, len(ids), batches)
}

// handlePeerControl is the receiver for control frames arriving on OUR uplink
// (forward_uplink.go dispatch, channel 0). It is passed to the forwarder as a
// callback so the forwarder keeps no *Server and the coupling stays one-way.
func (s *Server) handlePeerControl(payload []byte) {
	var head struct {
		Type string `json:"type"`
	}
	if err := json.Unmarshal(payload, &head); err != nil {
		return
	}
	switch head.Type {
	case frameRevocation, frameRevocationSync:
		s.handleRevocationFrame(payload)
	}
}

// handleRevocationFrame decodes and applies one revocation or sync frame. Both
// frame types land in the same apply function, so there is exactly one place a
// peer-supplied id can enter the deny set.
func (s *Server) handleRevocationFrame(payload []byte) {
	var head struct {
		Type   string `json:"type"`
		V      int    `json:"v"`
		Origin string `json:"origin"`
		ID     string `json:"agent_id"`
		IDs    []string `json:"agent_ids"`
	}
	if err := json.Unmarshal(payload, &head); err != nil {
		log.Printf("[revoke] peer revocation frame unparseable: %v", err)
		return
	}
	s.revocationProp.mu.Lock()
	s.revocationProp.received++
	s.revocationProp.mu.Unlock()

	if head.V != 0 && head.V != revocationFrameVersion {
		log.Printf("[revoke] peer revocation frame refused: wire version %d, this build reads %d", head.V, revocationFrameVersion)
		s.revocationProp.mu.Lock()
		s.revocationProp.refused++
		s.revocationProp.mu.Unlock()
		return
	}
	// Our own echo: a link where both ends treat the other as a peer can carry
	// this back. Applying it is harmless (the id is already present) but the
	// log would claim a peer decision that was ours.
	if origin := strings.TrimSpace(head.Origin); origin != "" && origin == s.ownServerID() {
		log.Printf("[revoke] peer revocation frame ignored: origin %s is this server (echo)", origin)
		return
	}

	switch head.Type {
	case frameRevocation:
		s.applyPeerRevocation(head.ID, head.Origin)
	case frameRevocationSync:
		for _, id := range head.IDs {
			s.applyPeerRevocation(id, head.Origin)
		}
	}
}

// applyPeerRevocation writes one peer-supplied id into the local deny set and
// tears down any live session it names — the two halves a local revocation has
// (enrollment.go:747 and :759), reached by the same functions.
//
// IDEMPOTENT: an id already in the set is reported as a no-op with no error and
// no second write. That is what makes a retried frame, a duplicate sync chunk
// and a replayed link-establishment sync all safe — and it is the property the
// "same revocation twice leaves one entry" acceptance rests on.
//
// The deny question itself needs no code here: once the id is in
// s.revokedAgents, denyDecision (revoke_enforcement.go:113) answers for it on
// both transports, because it consults exactly this set.
func (s *Server) applyPeerRevocation(name, origin string) bool {
	name = strings.TrimSpace(name)
	// A frame naming nobody is malformed, not a no-op: count it as refused so
	// an operator can see a peer sending junk instead of a silent zero.
	if name == "" {
		log.Printf("[revoke] peer revocation REFUSED (origin %q): frame carries no agent_id", origin)
		s.revocationProp.mu.Lock()
		s.revocationProp.refused++
		s.revocationProp.mu.Unlock()
		return false
	}
	if reason, ok := propagatableName(name); !ok {
		log.Printf("[revoke] peer revocation REFUSED (origin %q, id %q): %s", origin, name, reason)
		s.revocationProp.mu.Lock()
		s.revocationProp.refused++
		s.revocationProp.mu.Unlock()
		return false
	}
	if s.revokedAgents == nil {
		return false
	}
	if s.IsAgentRevoked(name) {
		// Already denied here: a local revocation, an earlier copy of this
		// frame, or a compromised document (which denies everything). No
		// write, no error, no second teardown.
		log.Printf("[revoke] peer revocation for %q (origin %q) already in force — no-op", name, origin)
		return false
	}
	if err := s.revokedAgents.Revoke(name); err != nil {
		// The peer's revocation did NOT take (an unreadable local document,
		// or a failed write) and saying otherwise would be a lie about a
		// security control. The local set is untouched, exactly as a failed
		// operator revocation leaves it.
		log.Printf("[revoke] peer revocation for %q (origin %q) NOT applied: %v", name, origin, err)
		s.revocationProp.mu.Lock()
		s.revocationProp.refused++
		s.revocationProp.mu.Unlock()
		return false
	}
	// The live half, by the same call the operator path makes: a peer
	// revocation terminates the session now, not at the next reconnect.
	if dropped := s.closeSessionsFor(name); dropped > 0 {
		log.Printf("[revoke] peer revocation %q (origin %q): %d live session(s) terminated", name, origin, dropped)
	}
	s.revocationProp.mu.Lock()
	s.revocationProp.applied++
	s.revocationProp.mu.Unlock()
	log.Printf("[revoke] peer revocation applied: agent %s (origin %q) — deny-list entry written through the same set a local revocation uses", name, origin)
	return true
}
