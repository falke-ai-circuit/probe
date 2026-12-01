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
// a direct id IS the bare name, returned unchanged. That is the shape the
// existing caller (server_ws.go:275) passes today.
//
// Fail closed: ok is false when no name can be determined — empty id, empty
// name after the prefix, or an id that does not carry this link's prefix. A
// caller must refuse rather than admit on !ok; returning the id unchanged in
// that case is exactly the "silently matches nothing" failure this function
// exists to prevent.
//
// No recursion: one hop is stripped per call. An agent whose advertised name
// is itself shaped like a relayed id is a different id to the operator, and
// inventing a second strip would let the resolver answer for names the caller
// never composed.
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

// agentRevoked answers the deny question for an id plus the relay context it
// arrived under, and returns the bare name the answer was decided on so the
// caller can log what actually matched.
//
// Both spellings are consulted: the bare name (what the operator revokes and
// what revoked_agents.json holds) and the composed id (an operator who
// revoked a specific relayed instance). Neither widens access — a hit on
// either is a deliberate denial.
//
// Fail closed in both directions: an id that cannot be canonicalised is
// answered as revoked, and RevokedAgents itself answers true for every id
// while its on-disk document is unreadable.
func (s *Server) agentRevoked(id, relayID string) (string, bool) {
	bare, ok := canonicalAgentID(id, relayID)
	if !ok {
		return "", true
	}
	return bare, s.IsAgentRevoked(bare) || s.IsAgentRevoked(id)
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
