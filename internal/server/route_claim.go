package server

// P31-22 — the route header is received, recorded, and INERT.
//
// P31-03 §6.2 puts a routing header on channel_open so a blind hop can route
// without decrypting the payload. §6.3 is equally explicit that such a header
// is FORGEABLE BY CONSTRUCTION: whoever can open a channel can name any agent
// inside it. An unauthenticated claim that looked authoritative would be worse
// than the silence it replaces — a peer could name an agent it does not own,
// and the operator would read the claim as fact.
//
// So this file does one thing and refuses the rest:
//
//	receives  the `route` object on channel_open (relay.RouteClaim)
//	records   it beside the channel, so an operator can read what was claimed
//	logs      one line at admission naming both the claim and the admitted id
//	and then  CONSENTS TO NOTHING
//
// P31-23 changed the last line of that list. The claim is now COMPARED against
// the id the server built, but only under a posture the operator sets:
//
//	--route-verify=off      (DEFAULT, this file's behaviour as written above)
//	--route-verify=warn     comparison runs, the named code is recorded and
//	                        logged, the channel is still admitted
//	--route-verify=enforce  a mismatch REFUSES the channel with
//	                        AGENT_ROUTE_ID_MISMATCH
//
// See route_verify.go. Nothing here reads the verdict: applyRouteVerify runs
// BEFORE admission and can only refuse — it cannot admit, name, route or mint.
// Under the shipped default the comparison does not run at all, so every
// statement above about the claim being an input to nothing still holds, and
// TestP3122_HostileClaimChangesNoOutcome is the cell that keeps it true.
//
// Ordering (accepted risk, stated rather than discovered): channel_open is read
// on the session's main read loop (relay_ws.go:426), which is only reachable
// AFTER handleRelayConnection has run relayAllowed → refuseDuplicateHostUplink
// → bindRelayIdentity (relay_ws.go:347) and created the session. The header is
// therefore received strictly after the credential bind — it is never needed
// before it, and no credential check was moved to make it readable earlier.
// P31-04 B4 (constant-time Bearer compares) is untouched and still unapplied.

import (
	"log"

	"github.com/falke-ai-circuit/probe/internal/relay"
)

// RouteClaim is the wire type from internal/relay, aliased here for the same
// reason AdvertisedChild is (topology_identity.go:81): one shape on the wire,
// never two structs drifting apart. Adding a property to RouteClaim adds it to
// both ends at once.
type RouteClaim = relay.RouteClaim

// RouteClaimVersion is the header version this build writes and the highest one
// it reports as understood. A claim carrying a higher v is still recorded (an
// operator should see what a newer peer said) but it is labelled as such in the
// log line rather than being silently promoted.
const RouteClaimVersion = 1

// recordedRouteClaim is what the server keeps about a claim. It is a display
// record: nothing in the identity path is allowed to read it (see the file
// comment). Kept as its own type rather than the wire struct so a future wire
// change cannot silently alter stored state.
type recordedRouteClaim struct {
	AgentID  string
	MinterID string
	V        int

	// P31-23: the comparison's outcome, written only when a posture other than
	// `off` actually ran it. Verified=false with a non-nil claim is the honest
	// "recorded, not compared" — the state every default deployment is in.
	Verified       bool
	Posture        string // off|warn|enforce, the posture that produced this
	Mismatch       string // "" when verified and matched; else AGENT_ROUTE_ID_MISMATCH
	MismatchReason string // the named disagreement, in words, for the operator
}

// recordRouteClaim stores a claim on the channel it opened. A nil claim (the
// pre-P31-22 wire, and every relay whose channel carries no readable name)
// clears the record — absence stays absence rather than becoming an empty
// claim that renders as one.
//
// Written under channelsMu, the same lock every other per-channel field uses,
// because topology reads it from the request goroutine while the read loop
// writes it.
func recordRouteClaim(session *relaySession, vc *virtualConn, claim *RouteClaim) {
	if vc == nil {
		return
	}
	var rec *recordedRouteClaim
	if claim != nil && (claim.AgentID != "" || claim.MinterID != "") {
		rec = &recordedRouteClaim{AgentID: claim.AgentID, MinterID: claim.MinterID, V: claim.V}
	}
	session.channelsMu.Lock()
	vc.routeClaim = rec
	session.channelsMu.Unlock()
}

// routeClaimLocked reads back the claim recorded for a channel. The CALLER
// must already hold session.channelsMu (read or write).
//
// Two accessors exist because one call site (relayNodeFor,
// topology_identity.go:658) walks the channel map INSIDE
// channelsMu.RLock(). A second RLock from there is not a harmless
// re-entrancy: Go's RWMutex blocks a queued reader once a writer is waiting,
// so the recursive acquire deadlocks the moment a channel opens or closes
// concurrently with a topology request — the same class as the P15-12 hang
// (relayMu/channelsMu inversion, 251 readers parked). The locked variant is
// what that loop must use.
func routeClaimLocked(vc *virtualConn) *recordedRouteClaim {
	return vc.routeClaim
}

// routeClaimOf reads back the claim recorded for a channel, taking the lock
// itself. Use this from any site that does NOT already hold channelsMu.
func routeClaimOf(session *relaySession, vc *virtualConn) *recordedRouteClaim {
	session.channelsMu.RLock()
	defer session.channelsMu.RUnlock()
	return routeClaimLocked(vc)
}

// logRouteClaim is the operator-facing record: ONE line at admission, naming
// the claim and the id the server actually admitted. When they disagree the
// line says so in words, and nothing else about the channel changes — this
// function has no return value and no caller branches on it, which is the
// cheapest possible proof that it cannot influence an outcome.
func (s *Server) logRouteClaim(session *relaySession, chanID uint32, vc *virtualConn, admittedID string) {
	claim := routeClaimOf(session, vc)
	if claim == nil {
		return
	}
	verdict := "matches the admitted id"
	if claim.AgentID != admittedID {
		verdict = "IGNORED — does not match the admitted id (a claim is not an identity)"
	}
	version := ""
	if claim.V != RouteClaimVersion {
		version = " (header version differs from this build's)"
	}
	log.Printf("[server] route claim on relay %s channel %d: claimed agent_id=%q minter_id=%q v=%d%s — %s: %q",
		session.relayID, chanID, claim.AgentID, claim.MinterID, claim.V, version, verdict, admittedID)
}
