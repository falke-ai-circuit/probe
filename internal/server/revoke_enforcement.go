package server

// P31-F3 — the deny list is an IDENTITY check, and identity is transport-blind.
//
// Measured defect at 198fd0b: IsAgentRevoked had exactly one production call
// site, the DIRECT arrival path (server_ws.go:275). An agent that arrives
// through a relay registered and ran no matter what the deny list held. The
// relay path cannot simply call IsAgentRevoked with the id it composes,
// because it composes `relay/<relayID>/<name>` (relay_ws.go:495) while the
// deny list carries BARE names (revoked_agents.json). A check on the composed
// id would answer "not revoked" forever — a fix that looks right and never
// fires. This file supplies the missing canonicalisation and the live-session
// teardown that makes "revoked" mean terminated now, not "refused next time".
//
// Both halves are deliberately transport-blind: the same canonical name is
// what the operator revoked, so the same name is what the relay path checks
// and what the revoke handler tears down.

import (
	"fmt"
	"log"
	"strings"
)

// relayIDPrefix is the namespace this server puts in front of a relayed
// agent's id. One spelling, used by the composer (relay_ws.go) and the
// resolver below; a second literal is how the two drift apart.
const relayIDPrefix = "relay/"

// maxBareNameLen bounds an advertised name. The shape rule below is about
// WHICH characters a bare name may contain; this bound keeps a name from
// becoming its own log-flood (the refusal quotes the name it refused).
const maxBareNameLen = 128

// relayShapeRefusal reports whether an ADVERTISED name is one this server must
// refuse, and names the offending byte if so.
//
// P31-32 — this is the defence that does not depend on parsing. One hop of
// canonicalisation is sound only when the id it strips was built by THIS
// server; it is worthless while the name inside that id is chosen by the
// client, because the client can simply spell its way into a namespace the
// deny list does not hold. Measured at 8b01c2e: a revoked agent that set its
// config `name` to "relay/x/offender" registered on both transports.
//
// Three properties, and they are the whole reason this is a shape rule rather
// than another strip:
//
//   - A name may not contain "relay/" at all. A composed id is something the
//     server writes when it knows both halves — the link it is speaking on and
//     the name it was told — and a client that writes one itself is claiming a
//     topology position it does not hold. That claim is not a naming taste: on
//     the direct path it lands in the same conns/registry key space as a real
//     relayed client (relay/<link>/<name>), so it can displace or shadow one.
//   - A name may not contain '/' at all. Any slash in an advertised name is a
//     separator this server did not put there, and the deny list keys on the
//     exact string the operator revoked; every slash is one more way to spell
//     a name the operator never revoked. Refusing the character removes the
//     whole family rather than the one spelling that was measured.
//   - The refusal is named. An operator sees the code, the offending name and
//     the remediation; an honest client that picked "prod/db-01" learns why in
//     one line instead of being dropped silently.
//
// This is an admission rule for ADVERTISED names on both transports. It is not
// a substitute for binding name->authenticated session (P31-07, P31-23): an
// attacker who names itself "offender-2" is still a different string to the
// deny list. See P31-32_F3_BYPASS_FIX.md — MITIGATION, not closure.
func relayShapeRefusal(name string) (string, bool) {
	switch {
	case name == "":
		// An empty name makes no shape claim. Both transports substitute a
		// server-built id for it (a0-<hostname> direct, relay-<link>-ch<n>
		// relayed) and that substituted id is what identity uses, so the
		// backward-compatible fallback is not a bypass: the client did not
		// choose it.
		return "", false
	case len(name) > maxBareNameLen:
		return fmt.Sprintf("advertised agent name is longer than %d bytes", maxBareNameLen), true
	case strings.Contains(name, relayIDPrefix):
		return fmt.Sprintf("advertised agent name %q contains %q — a relayed id is composed by the server, never by the client", name, relayIDPrefix), true
	case strings.ContainsRune(name, '/'):
		return fmt.Sprintf("advertised agent name %q contains '/' — names are bare; the server composes relay/<link>/<name> itself", name), true
	}
	return "", false
}

// denyDecision is the ONE place the deny question is answered for a name this
// server holds.
//
// composed is the id the server built for the peer ("" when nothing was
// composed, i.e. the direct transport); bare is the name the server recorded at
// admission. The bare spelling is consulted because that is what an operator
// revokes and what revoked_agents.json holds; the composed spelling second,
// because an operator who revoked one relayed instance should deny exactly that
// instance. Neither widens access — a hit on either is a denial.
//
// Callers pass a bare value that came from admission bookkeeping, never one
// re-derived from an id the client supplied: re-deriving is what made the
// 8b01c2e bypass possible.
// P31-09 adds the third lookup: the MINT REGISTRY's spellings for this
// identity. Before it, this function answered for exactly the two strings its
// caller happened to hold, which left two holes: a revocation written against
// the composed id did not deny the same agent arriving BARE on the direct
// transport (the bare lookup is a literal map hit and the composed entry was
// never consulted there), and a revocation written against a minted fallback id
// could not name the agent's other ids. identitySpellings below is that union;
// its scope rule — and why a composed-id revocation still does not cross relay
// links (TestP3132_ComposedIdIsServerBuilt (b)) — is documented on
// agent_identities.go.
//
// Callers pass a bare value that came from admission bookkeeping, never one
// re-derived from an id the client supplied: re-deriving is what made the
// 8b01c2e bypass possible.
func (s *Server) denyDecision(composed, bare string) bool {
	if bare == "" {
		// Cannot name the peer, so cannot prove it is not the revoked agent.
		// P31-33/P31-35 depend on this refusal; it is not weakened to "admit
		// when unsure" by anything below.
		return true
	}
	if s.identities != nil && s.identities.Compromised() {
		// P31-09: an identity map we cannot read cannot prove the arrival is
		// not the composed spelling of a revoked agent. Same fail-closed rule
		// the deny-list applies to its own corrupt document.
		return true
	}
	if s.IsAgentRevoked(bare) {
		return true
	}
	if composed != "" && composed != bare && s.IsAgentRevoked(composed) {
		return true
	}
	if composed == "" && s.revokedComposedFor(bare) {
		// P31-09A: the deny list's OWN STRUCTURE, not the mint registry. The
		// registry-sourced union below answers only for a pairing this server
		// has ADMITTED; a revocation recorded before first admission left it
		// with nothing to test and the bare arrival was admitted. A composed
		// entry `relay/<link>/<name>` names its bare principal, so a deny set
		// entry that the registry cannot explain can still be read.
		//
		// DIRECT ARRIVALS ONLY. A relayed arrival carries a composed id of its
		// own, and consulting another link's composed entry there would cross
		// relay links — the instance scope agent_identities.go:29-39 states and
		// TestP3132_ComposedIdIsServerBuilt (b) pins. The direct transport has
		// no link, and the design already lets a composed-id revocation follow
		// the agent to that transport (P31-09 acceptance 2); this branch is that
		// same rule for a pairing nobody observed.
		return true
	}
	for _, id := range s.identitySpellings(composed, bare) {
		if id != bare && id != composed && s.IsAgentRevoked(id) {
			return true
		}
	}
	return false
}

// revokedComposedFor reports whether the deny list holds a COMPOSED id whose
// bare principal is `bare`.
//
// Why this exists — P31-09A. P31-09's union (identitySpellings) answers from
// the mint registry, which is populated at ADMISSION. A revocation recorded
// before the agent was ever admitted therefore has no counterpart in the
// registry, the union returns nil, and the bare arrival is admitted even though
// the deny list holds a composed id naming exactly that principal. Measured at
// 226eb46, empty registry, deny list holding relay/x/offender:
//
//	denyDecision("relay/x/offender", "offender") -> true   (the composed literal)
//	denyDecision("", "offender")                 -> false  (ADMITTED — the hole)
//
// The deny list entry's OWN STRUCTURE carries the answer: a composed id is
// written by this server, one hop, as relay/<relayID>/<name>, so the segment
// after the prefix IS the bare principal (canonicalAgentID's argument, applied
// to a stored entry rather than to a live arrival).
//
// SCOPE — why this is the DIRECT call only, and why it does not loosen the shape
// rule. The caller passes composed == "" only. A relayed arrival's id belongs to
// the link it came in on, and matching another link's composed entry there is
// exactly the cross-link widening agent_identities.go:29-39 forbids and
// TestP3132_ComposedIdIsServerBuilt (b) pins. A direct arrival has no link, so
// there is nothing to cross: the design already says a composed-id revocation
// follows the agent to the bare transport (P31-09 acceptance 2), and this is the
// same rule for a pairing nobody observed.
//
// The shape rule itself is untouched: relayShapeRefusal still forbids a
// client-supplied '/' or "relay/", so a client cannot spell its way into or out
// of this lookup — the only composed ids it sees are ones the server built.
//
// Fail-closed behaviour is inherited, not reimplemented: an unreadable deny
// document makes IsAgentRevoked answer true for EVERY id (revoke_persist.go:406),
// so this loop's first test denies regardless of what it parses.
//
// Cost: one pass over the deny list per direct arrival, and only after the three
// literal lookups above have already missed. The list is an operator-written
// document, not a client-controlled set.
func (s *Server) revokedComposedFor(bare string) bool {
	if s.revokedAgents == nil || bare == "" {
		return false
	}
	for _, id := range s.revokedAgents.List() {
		if !strings.HasPrefix(id, relayIDPrefix) {
			// A bare entry is a literal hit; the caller already asked.
			continue
		}
		// relay/<relayID>/<name>: the NAME is the segment after the last '/'.
		// Last, not first, because a relayID may itself contain slashes — a
		// nested relay registers as "<outer>/relay/<inner>" (relay.go:875) — and
		// the name can never contain one (relayShapeRefusal refuses '/' in an
		// advertised name). Splitting at the last separator is therefore the
		// same one hop canonicalAgentID strips, without needing this call site
		// to know the link.
		//
		// The rest must still hold a separator: "relay/<relayID>" names a LINK,
		// not a principal, and reading its tail as a bare name would deny an
		// agent whose name happens to equal the link id.
		rest := strings.TrimPrefix(id, relayIDPrefix)
		if !strings.Contains(rest, "/") {
			continue
		}
		i := strings.LastIndex(id, "/")
		if i < 0 || i == len(id)-1 {
			// No name after the prefix: nothing to match a principal against.
			continue
		}
		if id[i+1:] == bare {
			return true
		}
	}
	return false
}

// identitySpellings returns the ids the mint registry holds for the identity
// this arrival denotes, in the scope that arrival is allowed to be judged in.
//
//   - direct arrival (composed == ""): the bare name IS the identity, so every
//     spelling recorded for it counts. This is what makes a revocation written
//     against a COMPOSED id deny the same agent when it comes back bare —
//     acceptance 2 of P31-09.
//   - relayed arrival (composed != ""): instance scope. Another link's composed
//     spelling names ANOTHER instance; extending a composed-id revocation
//     across links would deny an innocent peer that happens to advertise the
//     same name, and TestP3132_ComposedIdIsServerBuilt (b) pins that it must
//     not. Non-composed spellings (the server's minted fallbacks) are
//     per-agent rather than per-link, so they stay in the union: a revocation
//     against a minted id finds the agent's other ids, which is B2b.
func (s *Server) identitySpellings(composed, bare string) []string {
	if s.identities == nil {
		return nil
	}
	canonical := bare
	if c, ok := s.identities.BareOf(bare); ok {
		canonical = c
	}
	recorded := s.identities.IDsOf(canonical)
	if len(recorded) == 0 {
		return nil
	}
	if composed == "" {
		return recorded
	}
	scoped := make([]string, 0, len(recorded))
	for _, id := range recorded {
		if strings.HasPrefix(id, relayIDPrefix) {
			// A composed spelling from a relay link: instance-scoped.
			continue
		}
		scoped = append(scoped, id)
	}
	return scoped
}

// canonicalAgentID recovers the BARE agent name an id denotes.
//
// A relayed client's id is composed as relay/<relayID>/<name>, so the bare
// name is what follows the exact prefix the link under inspection would have
// written. The prefix is matched against the caller's own relayID rather than
// split on '/' because a relayID may itself contain slashes (a nested relay
// registers as "<outer>/relay/<inner>", relay.go:875) — splitting would strip
// the wrong number of segments and hand back a name the deny list cannot
// match.
//
// relayID == "" means the caller has no relay context: the id is direct, and
// a direct id IS the bare name, returned unchanged.
//
// Fail closed: ok is false when no name can be determined — empty id, empty
// name after the prefix, or an id that does not carry this link's prefix. A
// caller must refuse rather than admit on !ok.
//
// No recursion: one hop is stripped per call. That is sound ONLY because the
// id being stripped is server-built — an advertised name may not contain
// "relay/" at all (relayShapeRefusal), so there is no client-supplied nested
// name for a second strip to answer for. Before P31-32 the "no recursion"
// argument was stated without that premise and was false: the name was
// self-chosen, so one hop let "relay/x/offender" through on both transports.
func canonicalAgentID(id, relayID string) (string, bool) {
	if id == "" {
		return "", false
	}
	if relayID == "" {
		// Direct transport: the id is already the bare name.
		return id, true
	}
	prefix := relayIDPrefix + relayID + "/"
	if !strings.HasPrefix(id, prefix) {
		return "", false
	}
	bare := strings.TrimPrefix(id, prefix)
	if bare == "" {
		return "", false
	}
	return bare, true
}

// canonicalAgentID (method) is the resolver production paths use: the mint
// registry FIRST, the shape rule above as the fallback.
//
// The order is the point of P31-09. Shape alone can only answer for an id that
// still carries the prefix of the link it arrived on, and it answers with a
// name it parsed — never with a name the server RECORDED. The registry knows
// the pairing the server itself built at admission (composed id -> bare name,
// minted fallback -> the agent it belongs to), so an id whose link context is
// gone — a reconnect on another link, a teardown sweep holding only an id —
// resolves to the SAME canonical identity, and that identity is the one an
// operator's revocation names.
//
// Fail-closed is unchanged: an id the registry has never seen and whose shape
// carries no known link prefix still returns ok=false, and every caller must
// refuse on !ok rather than admit.
func (s *Server) canonicalAgentID(id, relayID string) (string, bool) {
	if id == "" {
		return "", false
	}
	if s.identities != nil {
		if bare, ok := s.identities.BareOf(id); ok {
			return bare, true
		}
	}
	return canonicalAgentID(id, relayID)
}

// agentDenyForChannel is the relayed path's deny answer: the composed id the
// server built, plus the BARE name the server recorded at admission. It returns
// the bare name the answer was decided on and whether the peer is denied.
//
// The bare value comes from admission bookkeeping (virtualConn.bareName), not
// from canonicalAgentID(composed, relayID) — with the shape rule in place the
// two agree, but only the recorded one cannot be steered by the client, and
// that is the property the fix exists to hold. It falls back to the resolver
// when a virtualConn predates the field (a link that reconnects keeps its
// channels), where the shape rule has already refused a self-composed name.
func (s *Server) agentDenyForChannel(composed, bare, relayID string) (string, bool) {
	if bare == "" {
		resolved, ok := s.canonicalAgentID(composed, relayID)
		if !ok {
			// Cannot name it, so cannot prove it is not the revoked agent.
			return "", true
		}
		bare = resolved
	}
	return bare, s.denyDecision(composed, bare)
}

// agentRevoked answers the deny question for an id plus the relay context it
// arrived under, and returns the bare name the answer was decided on so the
// caller can log what actually matched.
//
// P31-09: the resolution and the union both go through the registry-aware
// forms, so an id whose link context is gone (a reconnect on another link, a
// sweep holding only an id) still resolves to the identity a revocation names.
//
// Retained for the resolver cells and for callers that hold only an id; the
// admission paths prefer denyRefusalForChannel/denyRefusalAtArrival, which take
// the bare name from bookkeeping instead of re-deriving it.
func (s *Server) agentRevoked(id, relayID string) (string, bool) {
	bare, ok := s.canonicalAgentID(id, relayID)
	if !ok {
		return "", true
	}
	return bare, s.denyDecision(id, bare)
}

// revokeRefusal builds the named refusal a revoked agent gets on the relay
// path. The reason names BOTH ids: the composed one the relay knows the
// channel by and the bare one the deny list matched, so an operator reading
// the log can connect the refusal to the entry they created.
func revokeRefusal(relayedID, bare string) error {
	named := bare
	if named == "" {
		named = "(unresolved)"
	}
	return &ForwardRefusalError{
		Code:    RefusalAgentRevoked,
		AgentID: relayedID,
		Reason: fmt.Sprintf("agent %s is on the deny list (relayed id %s, matched bare name %s)",
			named, relayedID, named),
	}
}

// revocationsInForce reports whether this server holds a deny list at all: a
// non-empty one, or one whose document could not be read (which fails closed
// for every id).
//
// P31-33: it exists because a NAMELESS relayed client is admitted under a
// server-minted id (relay-<link>-ch<n>) that is unique per channel and
// therefore can never appear on a bare-name deny list. While no revocation
// exists there is nothing for that to evade and the backward-compatible
// admission stands; the moment a deny list is in force the minted id is
// precisely the unaskable spelling, so the declaration has to be refused.
func (s *Server) revocationsInForce() bool {
	if s.revokedAgents == nil {
		return false
	}
	if s.RevocationCompromised() {
		return true
	}
	return len(s.revokedAgents.List()) > 0
}

// closeSessionsFor terminates every LIVE session this server holds for a
// bare agent name, and reports how many it dropped.
//
// P30-04 made a revocation durable, but a durable revocation only refuses the
// NEXT connection: the revoked agent that is connected right now keeps every
// capability it was admitted with (revoke handler, enrollment.go:737-755,
// closed no socket). This is the missing half — revoke means terminated, not
// "will be refused next time".
//
// Two transports, one rule:
//
//   - direct — the socket is closed and handleMessages' defer owns the
//     bookkeeping (unregister, session removal, token expiry, the job
//     escalation). The conns entry is deliberately NOT deleted here: that
//     defer treats a foreign entry as "a newer agent owns this id" and would
//     skip the unregister, leaving a stale registry row behind.
//   - relayed — the channel is torn down exactly as channel_close tears one
//     down (relay_ws.go:676-711): removed from the session, its conns and
//     write-mutex entries dropped only when this channel still owns them, its
//     route tombstoned, its link counters closed, its registry row and session
//     context removed. Once the channel is gone, later frames on it are
//     refused as an unknown channel — the session is over, not merely flagged.
func (s *Server) closeSessionsFor(agentID string) int {
	if agentID == "" {
		return 0
	}
	closed := 0

	// P31-10: the negotiated keys and the "sealed" label are session state, and
	// a revocation that closes the socket but leaves them behind is the F3
	// class again — the record says terminated while a sealed session still
	// exists for the id. Dropped FIRST, before any transport teardown, so no
	// window exists in which the socket is gone and the keys are not.
	//
	// TestP3110_RevokeClosesLiveSealedSession proves the socket, not the
	// record: after the revoke the agent's next read fails and its reconnect
	// is refused, and AgentSecState answers "plaintext" because no sealed
	// session survives.
	if s.dropSealedSession(agentID) {
		log.Printf("[server] revoke: dropped sealed session state for %s", agentID)
		closed++
	}
	// P31-56: the payload keys go with the handshake keys, and for the same
	// reason — a revoked agent whose L3 record survived would keep a socket
	// open under a key the operator believes is gone, and the F3 class is
	// exactly "the record says terminated, the session keeps running".
	if s.dropL3Session(agentID) {
		log.Printf("[server] revoke: dropped L3 payload keys for %s", agentID)
		closed++
	}

	// Direct transport. One lookup; a relayed conn answering to the bare name
	// is handled by the relay sweep below, where its channel bookkeeping is.
	s.mu.RLock()
	conn := s.conns[agentID]
	s.mu.RUnlock()
	if conn != nil {
		if _, relayed := conn.(*virtualConn); !relayed {
			if err := conn.Close(); err != nil {
				log.Printf("[server] revoke: closing direct session %s: %v", agentID, err)
			}
			closed++
		}
	}

	// Relayed transport: every channel whose canonical bare name is the
	// revoked name, across every live link.
	s.relayMu.RLock()
	sessions := make([]*relaySession, 0, len(s.relays))
	for _, rs := range s.relays {
		sessions = append(sessions, rs)
	}
	s.relayMu.RUnlock()

	for _, session := range sessions {
		session.channelsMu.RLock()
		victims := make([]*virtualConn, 0, 1)
		for _, vc := range session.channels {
			if vc.agentID == "" {
				continue
			}
			bare, ok := canonicalAgentID(vc.agentID, session.relayID)
			if !ok {
				// Cannot name it, so cannot prove it is not the revoked agent.
				// The registration path refuses such an id; a channel already
				// live under one is not this function's to guess about.
				continue
			}
			if bare == agentID {
				victims = append(victims, vc)
			}
		}
		session.channelsMu.RUnlock()

		for _, vc := range victims {
			session.channelsMu.Lock()
			if session.channels[vc.channelID] == vc {
				delete(session.channels, vc.channelID)
			}
			session.channelsMu.Unlock()

			s.mu.Lock()
			owned := s.conns[vc.agentID] == Conn(vc)
			if owned {
				delete(s.conns, vc.agentID)
				if s.connWriteMu[vc.agentID] == &vc.session.writeMu {
					delete(s.connWriteMu, vc.agentID)
				}
			}
			s.mu.Unlock()

			s.dropRelayRoute(vc.agentID)
			if session.link != nil {
				session.link.agentGone(vc.agentID)
			}
			// P31-33: tell the RELAY that this channel is over, so it closes
			// the agent's own socket. Without this the server-side teardown was
			// complete and the client was still reading an open socket —
			// P31-29's "terminated server-side only / orphaned at the client"
			// finding, and its measured `POST-REVOKE agent socket: i/o timeout`.
			// The named code is the same one a reconnect would get.
			forAgent, arm, aerr := s.agentRefusalBytesForVC(session, vc, revokeRefusal(vc.agentID, agentID))
			if aerr != nil {
				log.Printf("[server] revoke: refusal for %s could not be authored (%s): %v", vc.agentID, arm, aerr)
			}
			if arm.sealed() {
				log.Printf("[server] revoke: refusal for %s sealed under the %s key", vc.agentID, arm)
			}
			s.notifyRelayChannelRefused(session, vc.channelID, revokeRefusal(vc.agentID, agentID), forAgent)
			s.registry.Unregister(vc.agentID)
			s.sessions.RemoveSession(vc.agentID)
			s.ClearTokenExpiry(vc.agentID)
			if vc.onClose != nil {
				vc.onClose()
			}
			closed++
			log.Printf("[server] revoke: dropped live relayed session %s (link %s channel %d, bare name %s)",
				vc.agentID, session.relayID, vc.channelID, agentID)
		}
	}

	return closed
}
