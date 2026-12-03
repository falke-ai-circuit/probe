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
// LOOPS: a received revocation IS re-originated, and the rule that makes that
// safe is one line — forward to every link EXCEPT the one the frame arrived on,
// and only when the apply returned true (P31-44). Propagation therefore reaches
// the whole connected component, not just the directly linked peers: in a chain
// A—B—C a revocation on A reaches C. No epoch, no seen-set and no hop budget is
// needed, because the gate is the deny set itself: each (node, name) transitions
// absent -> present exactly once, that single transition is the only one that
// forwards, and every later copy finds the id already in force and stops. The
// message count is bounded by |names| x |edges| per revocation and the process
// quiesces on its own. The exclude-the-arrival-link half is what keeps a cycle
// from sending a frame straight back down the wire it came from.
//
// REMOVALS ARE NOT COVERED: additions commute, so an order-free rule converges;
// a removal needs a sequence, and this unit does not build one (P31-47).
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
	// Seq is the PER-ORIGIN sequence number this claim was decided at (P31-46).
	//
	// It is allocated on the DECIDING server, persisted there with the claim, and
	// only then put on the wire — so the value in this field names a number that
	// exists in the sender's document. A receiver records it in its own
	// revokeClaim.Seq and validates nothing about it: a peer may claim any number
	// it likes (see RevokeAs).
	//
	// omitempty so a frame from a build that predates this field is
	// byte-identical to what it always sent; the receiver reads 0 = "not
	// allocated" rather than inventing one.
	Seq int    `json:"seq,omitempty"`
	At  string `json:"at,omitempty"`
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
	mu        sync.RWMutex
	sent      int
	received  int
	applied   int
	refused   int
	forwarded int
}

// RevocationPropagationStats is the read-only shape returned to callers.
//
// Forwarded (P31-44) counts frames RE-ORIGINATED, one increment per link a
// received frame was written out on. It is deliberately separate from Sent: Sent
// counts locally-originated revocations (one per operator action), Forwarded
// counts the hops a received frame was passed on. Without it a converging
// topology and a topology that never propagated can report the same Sent.
type RevocationPropagationStats struct {
	Sent      int `json:"sent"`
	Received  int `json:"received"`
	Applied   int `json:"applied"`
	Refused   int `json:"refused"`
	Forwarded int `json:"forwarded"`
}

// PropagationStats reports what this server has sent and applied. Exported so
// the acceptance run can prove the frame crossed the wire instead of inferring
// it from a deny that might have been local.
func (s *Server) PropagationStats() RevocationPropagationStats {
	s.revocationProp.mu.RLock()
	defer s.revocationProp.mu.RUnlock()
	return RevocationPropagationStats{
		Sent:      s.revocationProp.sent,
		Received:  s.revocationProp.received,
		Applied:   s.revocationProp.applied,
		Refused:   s.revocationProp.refused,
		Forwarded: s.revocationProp.forwarded,
	}
}

// revokeArrival names the link a revocation frame arrived on, so the
// re-origination can exclude exactly that link and no other.
//
// It is a VALUE, threaded through the call that decoded the frame, rather than
// a value read from ambient server state at forward time: the arrival link is a
// fact about ONE frame, and the link set can change between the read and the
// write (a peer reconnects, an uplink is retired and rebuilt). Guessing it from
// "the only link there is" would forward a frame back down its own arrival link
// the moment a second link exists — which is the loop this unit removes.
//
// Exactly one field is set:
//
//	session  the downstream link this server accepted the peer on
//	linkID   the upstream link id this server dialled (UplinkForwarder.LinkID)
//
// Both empty means "locally originated": there is no arrival link to exclude,
// which is the operator-revocation path.
type revokeArrival struct {
	session *relaySession
	linkID  string
}

// String names the arrival link for a log line. It is not a wire spelling.
func (a revokeArrival) String() string {
	switch {
	case a.session != nil:
		return "downstream link " + a.session.relayID
	case a.linkID != "":
		return "uplink " + a.linkID
	}
	return "local"
}

// isUplink reports whether the frame arrived on the uplink carrying linkID.
func (a revokeArrival) isUplink(linkID string) bool {
	return a.session == nil && a.linkID != "" && a.linkID == linkID
}

// assertedBy is the principal this link can be held to: the fingerprint of the
// credential its socket was ADMITTED with, never anything the frame says.
//
// P31-42 — THE SOURCE. session.tokenFP is written once, at registration, from
// the RelayIdentity bindRelayIdentity returned (relay_ws.go:417 ←
// relay_identity.go:202), and bindRelayIdentity reads the credential the socket
// presented in its Bearer header — not the registration body, which P31-21 (F5)
// removed from the identity path. So this value is evidence of possession of a
// credential, and the frame's `origin` is only a claim about it.
//
// What it is NOT, stated here rather than discovered later: with the default
// deployment's shared fleet token, bindRelayIdentity records scope "shared" and
// verified=false for every peer (relay_identity.go:222), so every link presents
// the SAME fingerprint. That makes this value a fleet-wide principal, not a
// per-peer one — it cannot tell two peers apart. It is still strictly stronger
// than a self-declared string: a link that did not hold the credential could not
// present it. Per-peer uniqueness is a later unit's problem.
//
// Empty in two honest cases: an uplink arrival (the socket is one WE dialled, so
// no peer credential was presented to us and there is nothing to fingerprint),
// and a server running with authentication disabled (no credential in force).
// Neither case invents a principal to fill the gap.
func (a revokeArrival) assertedBy() string {
	if a.session == nil {
		return ""
	}
	return a.session.tokenFP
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

// p3146FrameTap observes a revocation frame at the instant it has been
// marshalled and has reached nothing yet. It is the seam
// TestP3146_SeqIsOnDiskBeforeTheFrameIsMarshalled uses to read the FILE at that
// moment, which is how "durable before marshalled" is observed rather than
// inferred from the source order. nil in production, exactly like
// atomicWriteStageHook (atomic_write.go:24) — a fault injector, not a feature.
var p3146FrameTap func(payload []byte)

// p3146TapFrame hands a marshalled revocation frame to the tap, if one is
// installed. Declared in production code because the production path calls it:
// a seam defined only in a _test.go file would not compile into the binary.
func p3146TapFrame(payload []byte) {
	if p3146FrameTap != nil {
		p3146FrameTap(payload)
	}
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
	// P31-46 — THE SEQ IS READ BACK FROM THE CLAIM, NOT PASSED IN.
	//
	// This function is called only after the local write returned nil, and the
	// write adopted the claim in memory as its last act. Reading the number here
	// (rather than threading it from the caller) is what makes "on disk before
	// on the wire" a property of the code shape: there is no in-scope variable
	// holding a seq that could have been produced before the write succeeded.
	// An id with no claim is the honest 0 — the frame still carries the
	// revocation, and a receiver records "not allocated".
	seqNo := 0
	if claim, ok := s.revokedAgents.Provenance(agentID); ok {
		seqNo = claim.Seq
	}
	payload, err := json.Marshal(revocationFrame{
		Type:    frameRevocation,
		V:       revocationFrameVersion,
		AgentID: bare,
		Origin:  s.ownServerID(),
		Seq:     seqNo,
		At:      time.Now().UTC().Format(time.RFC3339),
	})
	if err != nil {
		log.Printf("[revoke] agent %s: propagation frame not marshalled: %v", bare, err)
		return
	}
	// P31-46 test seam: the bytes exist and have reached nothing yet. The only
	// caller is a test that wants to see what the FILE said at the instant this
	// frame was built — which is how the "durable before marshalled" ordering is
	// observed instead of read off the source. nil in production.
	p3146TapFrame(payload)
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
//
// P31-44: linkID is the uplink the frame arrived on. The forwarder knows its own
// id and states it, so the arrival link is threaded from the read that decoded
// the frame instead of being guessed here from whichever link exists.
func (s *Server) handlePeerControl(linkID string, payload []byte) {
	var head struct {
		Type string `json:"type"`
	}
	if err := json.Unmarshal(payload, &head); err != nil {
		return
	}
	switch head.Type {
	case frameRevocation, frameRevocationSync:
		s.handleRevocationFrame(payload, revokeArrival{linkID: linkID})
	}
}

// handleRevocationFrame decodes and applies one revocation or sync frame. Both
// frame types land in the same apply function, so there is exactly one place a
// peer-supplied id can enter the deny set.
//
// P31-44 — THE LOOP RULE. A frame is re-originated to every link EXCEPT the one
// it arrived on, and ONLY when an apply actually transitioned something from
// absent to present. Nothing else forwards. That single rule is what makes a
// storm structurally impossible rather than bounded by a budget:
//
//	each (node, name) transitions absent -> present exactly once,
//	only that transition forwards,
//	so the message count is bounded by |names| x |edges| per revocation
//	and the process quiesces with no epoch, no seen-set and no hop budget.
//
// A duplicate copy, a replayed sync chunk and a frame coming back around a cycle
// all find the id already in force, applyPeerRevocation answers false, and the
// frame stops there. The exclude-arrival-link half keeps a two-node link from
// echoing a frame straight back to its sender even in the one case where the
// apply DID succeed (the sender's copy of its own frame is dropped by the origin
// check, but a cycle with three nodes would otherwise bounce a frame back down
// the first hop, and that is traffic with no purpose).
//
// arrived names the link the frame came in on and is threaded from the call site
// that owns the socket; it is never derived from ambient state here.
func (s *Server) handleRevocationFrame(payload []byte, arrived revokeArrival) {
	var head struct {
		Type   string   `json:"type"`
		V      int      `json:"v"`
		Origin string   `json:"origin"`
		ID     string   `json:"agent_id"`
		IDs    []string `json:"agent_ids"`
		// P31-46: the per-origin number the DECIDING server allocated. Read and
		// recorded, never validated and never used as a gate — see the apply
		// call below. Absent on a pre-P31-46 frame and on every sync chunk,
		// which is why the zero value means "not allocated".
		Seq int `json:"seq"`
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

	// P31-42: the asserting principal is the ARRIVAL CREDENTIAL, resolved once
	// here from the link the frame came off (revokeArrival.assertedBy), not the
	// self-declared head.Origin. Both are passed: origin is kept as the claim
	// the frame makes, assertedBy is what the link actually presented, and the
	// attribution lines record the two side by side. On an uplink arrival
	// assertedBy is "" — no peer credential was presented to us on a socket we
	// dialled — and the frame is attributed exactly as before, never to an
	// invented principal.
	assertedBy := arrived.assertedBy()
	switch head.Type {
	case frameRevocation:
		// P31-46: head.Seq is the DECIDER's number, handed to the write so the
		// claim records it. It is NOT an ordering gate and nothing compares it to
		// the set: an id that is absent still lands regardless of what number the
		// frame carries, including one LOWER than an id already in force. That is
		// deliberate — additions commute, so a lower seq must not be a refusal,
		// or this unit would have changed deny semantics and broken D7.
		if s.applyPeerRevocation(head.ID, head.Origin, assertedBy, head.Seq) {
			s.forwardRevocationFrame(payload, arrived)
		}
	case frameRevocationSync:
		// One increment per id that actually landed. A sync chunk is a full-
		// state statement, so it is re-originated ONCE when any id in it was
		// new here — re-sending the chunk per id would multiply the frame by
		// its own length. A chunk whose ids are all already in force forwards
		// nothing, which is the convergence case on every reconnect.
		//
		// P31-46: a sync carries no per-entry seq (the frame lists ids, not
		// records), so each id applied here is recorded as 0 = "not allocated".
		// That is the smaller change and it costs removal nothing: a removal
		// ordered against a 0 is the same case as one ordered against a claim
		// loaded from a v1 document, which P31-43 already defines, and the
		// absence is honest — this frame genuinely does not carry the number.
		applied := false
		for _, id := range head.IDs {
			if s.applyPeerRevocation(id, head.Origin, assertedBy, 0) {
				applied = true
			}
		}
		if applied {
			s.forwardRevocationFrame(payload, arrived)
		}
	}
}

// forwardRevocationFrame re-originates ONE received frame to every peer link
// except the link it arrived on.
//
// Called only from handleRevocationFrame, only after an apply returned true, so
// the caller has already established that this (node, name) transition is new.
// The ORIGINAL bytes go out unchanged: origin and the sync-vs-single type are
// provenance, and a re-marshalled frame that dropped or rewrote them would let a
// far node mistake a relayed revocation for a local one — and would break the
// echo check that stops a node applying its own decision twice.
//
// Failure to write one link is not a failure of the revocation: the id is
// already in this server's deny set, and the next link establishment carries it
// in revocation_sync. Every failure is logged with that repair named, exactly as
// propagateRevoke does for a locally originated revocation.
func (s *Server) forwardRevocationFrame(payload []byte, arrived revokeArrival) {
	links := 0
	// Downstream links: peers that registered with US. The arrival link is
	// skipped by IDENTITY (the *relaySession the frame came off), not by id
	// string: a peer that reconnected between the read and this write is a
	// different session holding the same relay id, and writing to the new
	// session is correct — it is not the wire the frame arrived on.
	s.relayMu.RLock()
	sessions := make([]*relaySession, 0, len(s.relays))
	for _, rs := range s.relays {
		if rs == arrived.session {
			continue
		}
		sessions = append(sessions, rs)
	}
	s.relayMu.RUnlock()
	for _, session := range sessions {
		if err := s.sendDownstreamControl(session, payload); err != nil {
			log.Printf("[revoke] forwarded frame not written to link %s: %v (carried by the next revocation_sync)", session.relayID, err)
			continue
		}
		links++
	}
	// Our uplink: the peer we dialled, unless that is the link the frame
	// arrived on. Never created here for its own sake — uplinkForward returns
	// nil on a server with no forward target, which is a chain root.
	if f := s.uplinkForward(); f != nil && !arrived.isUplink(f.LinkID()) {
		if err := f.SendControl(payload, s.handlePeerControl); err != nil {
			log.Printf("[revoke] forwarded frame not written upstream via %s: %v (carried by the next revocation_sync)", f.LinkID(), err)
		} else {
			links++
		}
	}

	if links > 0 {
		s.revocationProp.mu.Lock()
		s.revocationProp.forwarded += links
		s.revocationProp.mu.Unlock()
	}
	log.Printf("[revoke] received frame re-originated from %s to %d link(s)", arrived, links)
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
// revokeAttribution renders the two principals one frame carries, in one
// spelling, for every log line that records an apply or a refusal.
//
// P31-42 — TWO VALUES, ONE AUTHORITY. origin is what the FRAME claims; it is
// a self-declared string a peer writes at will (propagateRevoke fills it from
// ownServerID, but nothing checks it). assertedBy is what the LINK presented:
// the fingerprint of the credential the arrival socket was admitted with.
// Where the two disagree, assertedBy is authoritative for "who asserted this".
//
// Neither is presented as verified. With a shared fleet token, every peer's
// scope is "shared" and verified is false (relay_identity.go:222), so
// assertedBy names the FLEET, not the node. An empty assertedBy is honest too:
// an uplink arrival presented no credential to us, and an auth-disabled server
// has none in force.
func revokeAttribution(origin, assertedBy string) string {
	return fmt.Sprintf(`(origin %q) asserted_by=%q`, origin, assertedBy)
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
//
// P31-42 — WHAT CHANGED AND WHAT DID NOT. origin (the frame's claim) is kept
// and still logged; assertedBy (the arrival credential's fingerprint) is the
// principal this apply is attributed to and is passed by the CALLER from the
// arrival session, never re-derived from ambient server state here. The deny
// set itself is unchanged: it is a set of NAMES (map[string]bool), so it has
// no field to hold attribution and this unit does not add one — widening the
// document is the doc-v2 unit's job (P31-43). The record of who asserted an
// entry is therefore the log line, which now carries both values.
//
// Admission, the deny decision, revocationsInForce and every fail-closed
// branch below are untouched: this changes WHICH value is called the asserting
// principal, not whether an id lands.
// P31-46 — THE SEQ IS RECORDED, NOT GATED. seq is the number the deciding peer
// allocated (0 when its frame carried none). It is handed to the write so the
// persisted claim records the decider's ordering, and it is not compared with
// anything: whether an id lands is decided by `IsAgentRevoked` above, which asks
// only membership. A frame carrying a LOWER seq than an entry already in force
// still lands, because additions commute and ordering exists for REMOVAL
// (P31-47). Adding an ordering check here would change deny semantics.
//
// Nothing validates seq either. A peer can claim any number it likes, including
// one it never allocated or a repeat of its own earlier frame, and this server
// records the claim as stated. Same honesty P31-42 applied to asserted_by: the
// field is provenance, not proof.
func (s *Server) applyPeerRevocation(name, origin, assertedBy string, seq int) bool {
	name = strings.TrimSpace(name)
	// A frame naming nobody is malformed, not a no-op: count it as refused so
	// an operator can see a peer sending junk instead of a silent zero.
	if name == "" {
		log.Printf("[revoke] peer revocation REFUSED %s: frame carries no agent_id", revokeAttribution(origin, assertedBy))
		s.revocationProp.mu.Lock()
		s.revocationProp.refused++
		s.revocationProp.mu.Unlock()
		return false
	}
	if reason, ok := propagatableName(name); !ok {
		log.Printf("[revoke] peer revocation REFUSED %s (id %q): %s", revokeAttribution(origin, assertedBy), name, reason)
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
		log.Printf("[revoke] peer revocation for %q %s already in force — no-op", name, revokeAttribution(origin, assertedBy))
		return false
	}
	// P31-43: the persisted entry carries the provenance this frame arrived
	// with — origin (the claim) and assertedBy (the arrival credential) — not
	// the operator default Revoke() writes. Whether the id lands is unchanged:
	// RevokeAs is Revoke with two extra strings and the same write-before-adopt
	// rule, which is why the deny half of this function did not move.
	//
	// P31-46: and it carries the seq the DECIDER allocated (seq, possibly 0).
	// This call does not allocate, so the number recorded here is a fact about
	// the peer's decision, not this server's arrival order.
	if err := s.revokedAgents.RevokeAs(name, origin, assertedBy, seq); err != nil {
		// The peer's revocation did NOT take (an unreadable local document,
		// or a failed write) and saying otherwise would be a lie about a
		// security control. The local set is untouched, exactly as a failed
		// operator revocation leaves it.
		log.Printf("[revoke] peer revocation for %q %s NOT applied: %v", name, revokeAttribution(origin, assertedBy), err)
		s.revocationProp.mu.Lock()
		s.revocationProp.refused++
		s.revocationProp.mu.Unlock()
		return false
	}
	// The live half, by the same call the operator path makes: a peer
	// revocation terminates the session now, not at the next reconnect.
	if dropped := s.closeSessionsFor(name); dropped > 0 {
		log.Printf("[revoke] peer revocation %q %s: %d live session(s) terminated", name, revokeAttribution(origin, assertedBy), dropped)
	}
	s.revocationProp.mu.Lock()
	s.revocationProp.applied++
	s.revocationProp.mu.Unlock()
	// The applied line keeps `(origin "<value>")` first and contiguous: P31-45's
	// cell reads the attributed origin back out of exactly this position
	// (p3145OriginOf), so the shape is a contract with a landed unit, not a
	// formatting preference. asserted_by is appended, never substituted.
	log.Printf("[revoke] peer revocation applied: agent %s %s — deny-list entry written through the same set a local revocation uses", name, revokeAttribution(origin, assertedBy))
	return true
}
