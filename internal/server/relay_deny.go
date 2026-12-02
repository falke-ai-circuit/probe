package server

// P31-F3 (ported to main) — a revoked agent arriving THROUGH A RELAY is
// refused before admission.
//
// Main carries the DIRECT deny check at exactly one place (server_ws.go, the
// arrival path) and none at all on the relay path: the deny list is consulted
// for a socket that reached this server itself, and never for a client a relay
// carried in. A revoked agent therefore reconnects through any relay and
// registers — the hole this file closes.
//
// The trick is canonicalisation. The relay composes the id it registers as
// relay/<relayID>/<name> while the deny list holds BARE names, so
// IsAgentRevoked("relay/r1/victim") answers false forever and a check written
// that way never fires. canonicalAgentID recovers the bare name by matching the
// EXACT prefix the link under inspection would have written, never by splitting
// on '/': a nested relay registers as "<outer>/relay/<inner>", so a naive split
// strips the wrong number of segments and hands back a name no operator
// revoked. Fail closed on every shape it cannot name — empty id, empty name
// after the prefix, or an id that does not carry this link's prefix — because
// "cannot name the peer" must never read as "the peer is fine".
//
// No recursion: one prefix is stripped per call. Sound here because the id is
// SERVER-BUILT from a relayID the registration frame chose and a name the
// client chose — the prefix is the server's own composition, so there is no
// second server-written hop for a client to hide behind.

import "fmt"

// RefusalAgentRevoked is the typed refusal a revoked agent gets on the relay
// path. Same wire code the p30-01 line used, so a relay/client already reading
// it needs no change.
const RefusalAgentRevoked = "FORWARD_AGENT_REVOKED"

// canonicalAgentID recovers the BARE agent name an id denotes, for the link
// identified by relayID.
//
// relayID == "" means the caller has no relay context: the id is direct, and a
// direct id IS the bare name, returned unchanged.
//
// ok is false when no name can be determined. A caller must refuse on !ok
// rather than admit.
func canonicalAgentID(id, relayID string) (string, bool) {
	if id == "" {
		return "", false
	}
	if relayID == "" {
		return id, true
	}
	prefix := "relay/" + relayID + "/"
	if len(id) <= len(prefix) || id[:len(prefix)] != prefix {
		return "", false
	}
	bare := id[len(prefix):]
	if bare == "" {
		return "", false
	}
	return bare, true
}

// relayedAgentDenied answers the deny question for a relayed id: the composed
// id the server built, plus the BARE name derived from it. It returns the bare
// name the answer was decided on (so a caller can log what actually matched)
// and whether the peer is denied.
//
// The composed spelling is consulted too, so an operator who revoked one
// relayed instance denies exactly that instance and nothing else.
func (s *Server) relayedAgentDenied(composed, relayID string) (string, bool) {
	bare, ok := canonicalAgentID(composed, relayID)
	if !ok {
		// Cannot name it, so cannot prove it is not the revoked agent.
		return "", true
	}
	return bare, s.IsAgentRevoked(bare) || s.IsAgentRevoked(composed)
}

// revokeRefusal builds the named refusal a revoked agent gets on the relay
// path. The reason names BOTH ids — the composed one the relay knows the
// channel by and the bare one the deny list matched — so an operator reading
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
