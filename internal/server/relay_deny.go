package server

// P31-F3, main-side helper — a revoked agent arriving THROUGH A RELAY.
//
// Main's shape for this release was a standalone relay_deny.go holding the
// canonicaliser, the typed refusal and this predicate. The p30-01 line already
// carries all three (revoke_enforcement.go: canonicalAgentID, revokeRefusal,
// denyDecision, agentDenyForChannel, agentRevoked), so at the P31-109 merge the
// duplicated declarations collide and only the one the branch does NOT have is
// kept here.
//
// This is that one, unchanged from 9d3b4a4: it is the helper main's own cells
// exercise (TestP3130_DeniedFailsClosed), and its semantics differ from the
// branch's on purpose — the branch asks denyDecision, whose two arguments are
// the composed id and the BARE name recorded at admission, while this answers
// from the composed id alone by canonicalising it. Both fail closed; the branch
// form is the one the production admission paths call (relay_ws.go:1304), so
// nothing outside this file's cells uses this one.
//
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
