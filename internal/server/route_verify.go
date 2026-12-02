package server

// P31-23 — the route claim becomes CHECKABLE.
//
// P31-22 put the claim on the wire and consented to nothing: it was recorded
// and logged, and no expression in the admission path could consume it. That
// made the header un-forgeable-into-an-identity, but it also left the operator
// with a disagreement and no posture to act on it. This file adds the posture.
//
// Two comparisons, neither of which trusts the claim:
//
//	id        route.agent_id must equal the id THIS server built for the
//	          channel (relay/<link>/<name>, the value it admitted).
//	namespace route.minter_id must own the namespace the claim names, and
//	          must be the peer this link authenticated as. P31-03 §6.3: "a
//	          relay cannot assert an agent in another server's namespace."
//
// Namespace is read from the id's first segment after "relay/" — the same
// composition internal/relay/clientID writes (relay/relay.go:73). An id that
// carries no relay/ namespace (a future hash-shaped id) has no namespace to
// check; that is stated rather than guessed, and the id check still applies.
//
// POSTURE. Design §10 gives the flag its own name and values: P31-07 ships
// `--route-verify=off|enforce`. This unit adds `warn` between them — the
// design's own `dual` -> `enforce` sequencing (§8, §10 R2/R3) needs a rung
// where the comparison RUNS and the channel is still ADMITTED, or the first
// enforcing release is also the first observation of every heterogeneous fleet.
//
//	off      today's behaviour (P31-22): recorded, nothing compared. DEFAULT.
//	warn     compare, record, log the named code, ADMIT.
//	enforce  compare, record, REFUSE the channel with AGENT_ROUTE_ID_MISMATCH.
//
// The default is OFF and MUST stay off in the release that introduces the
// mechanism: flipping enforcement on in the same release turns every peer
// whose claim is merely stale into an outage, and the operator has no
// observation window. `off` performs no comparison at all — it returns before
// reading the claim — so P31-22's inert cells are the proof that off is off.
//
// ABSENCE IS NOT A MISMATCH. A peer too old to send `route` makes no claim;
// refusing it would break every v1.20.5 relay in the field. Only a claim that
// was MADE and disagrees with this server's own construction is a mismatch.
//
// This file writes no identity, routes nothing, and admits nothing: under
// `off` and `warn` the admission decision is unchanged, and under `enforce` the
// only new outcome is a refusal — it can never widen access.

import (
	"fmt"
	"log"
	"strings"

	"github.com/falke-ai-circuit/probe/internal/protocol"
)

// Route verification postures. The strings are the wire/flag vocabulary; the
// int32 is what the Server stores (atomic: a posture set by an operator from
// the API must not race the relay read loop).
const (
	RouteVerifyOff     = "off"
	RouteVerifyWarn    = "warn"
	RouteVerifyEnforce = "enforce"

	// DefaultRouteVerify is the shipped default. Named, not inlined, so a cell
	// can assert it and a reader cannot miss it.
	DefaultRouteVerify = RouteVerifyOff
)

const (
	routeVerifyOffPosture int32 = iota
	routeVerifyWarnPosture
	routeVerifyEnforcePosture
)

// RefusalAgentRouteIDMismatch is the design's own code (P31-03 §6.3 / §8.3):
// the id derived from the channel's own registration is not the id the peer
// declared on its route header, or the minter does not own the namespace it
// names. It travels the existing one-frame refusal answer and is classified as
// TERMINAL on the peer side: redialing cannot change whether a relay owns the
// namespace it named.
//
// Aliased to the protocol constant, not spelled twice: the relay and the agent
// classify on that string, and two literals would drift.
const RefusalAgentRouteIDMismatch = protocol.CodeAgentRouteIDMismatch

// parseRouteVerifyPosture maps the flag vocabulary to the stored value. An
// unknown value is an ERROR, never a silent fallback: a typo in an enforcement
// switch that quietly means "off" is how an operator believes a posture is
// active when it is not.
func parseRouteVerifyPosture(v string) (int32, error) {
	switch strings.ToLower(strings.TrimSpace(v)) {
	case "", RouteVerifyOff:
		return routeVerifyOffPosture, nil
	case RouteVerifyWarn:
		return routeVerifyWarnPosture, nil
	case RouteVerifyEnforce:
		return routeVerifyEnforcePosture, nil
	}
	return routeVerifyOffPosture, fmt.Errorf("route-verify: %q is not a posture (want %s, %s or %s)",
		v, RouteVerifyOff, RouteVerifyWarn, RouteVerifyEnforce)
}

// routeVerifyName renders the stored posture for logs and the topology
// surface.
func routeVerifyName(p int32) string {
	switch p {
	case routeVerifyWarnPosture:
		return RouteVerifyWarn
	case routeVerifyEnforcePosture:
		return RouteVerifyEnforce
	}
	return RouteVerifyOff
}

// SetRouteVerify installs the posture. Validated here (not in main) so the
// server entrypoint and any future API path share one rule.
func (s *Server) SetRouteVerify(v string) error {
	p, err := parseRouteVerifyPosture(v)
	if err != nil {
		return err
	}
	s.routeVerify.Store(p)
	return nil
}

// RouteVerifyPosture reports the posture this server is running, as the flag
// vocabulary. "off" for a Server built without a call to SetRouteVerify.
func (s *Server) RouteVerifyPosture() string {
	return routeVerifyName(s.routeVerify.Load())
}

// routeVerifyVerdict is one comparison's outcome. Checked=false means no
// comparison ran (posture off, or the peer made no claim) — which is different
// from a comparison that ran and agreed.
type routeVerifyVerdict struct {
	Checked  bool
	Mismatch bool
	Code     string
	Reason   string
}

// claimedNamespace returns the namespace segment of a relayed agent id —
// "relay/<this>/..." -> "<this>" — or "" when the id carries no relay
// namespace. It reads the FIRST segment only: a name containing '/' is refused
// at admission by P31-32, so there is exactly one legal shape here.
func claimedNamespace(agentID string) string {
	if !strings.HasPrefix(agentID, relayIDPrefix) {
		return ""
	}
	rest := strings.TrimPrefix(agentID, relayIDPrefix)
	if i := strings.Index(rest, "/"); i > 0 {
		return rest[:i]
	}
	return ""
}

// verifyRouteClaim compares a claim against what the server itself knows. Pure
// function: no locks, no state, no log — the caller decides what to do with the
// answer, which is what makes the posture the only thing that can change an
// outcome.
//
// admittedID is the id this server built for the channel; linkRelayID is the
// relay id of the session that authenticated this link (bindRelayIdentity,
// relay_ws.go:347). Both are server-side facts.
func verifyRouteClaim(claim *recordedRouteClaim, admittedID, linkRelayID string) routeVerifyVerdict {
	v := routeVerifyVerdict{Checked: true, Code: RefusalAgentRouteIDMismatch}
	if claim == nil {
		return routeVerifyVerdict{}
	}
	var problems []string

	// (1) The id the peer named is not the id this server built.
	if claim.AgentID != admittedID {
		problems = append(problems, fmt.Sprintf(
			"claimed agent_id %q is not the id this server admitted (%q)", claim.AgentID, admittedID))
	}

	// (2) Namespace ownership. A claim that names relay/<ns>/... while
	// declaring a different minter is asserting an id in a namespace its own
	// minter does not own. Checked only when the claim states a minter AND
	// carries a namespace: absence of either is not a disagreement, it is an
	// older/other shape the design does not yet mint.
	if claim.MinterID != "" {
		if ns := claimedNamespace(claim.AgentID); ns != "" && ns != claim.MinterID {
			problems = append(problems, fmt.Sprintf(
				"claim names namespace %q but minter_id is %q — a minter cannot name a namespace it does not own",
				ns, claim.MinterID))
		}
		// (3) Link accountability (§6.3): the minter must be the peer this
		// link authenticated as, unless it is self (a local mint, which no
		// relayed channel carries today).
		if linkRelayID != "" && claim.MinterID != linkRelayID {
			problems = append(problems, fmt.Sprintf(
				"minter_id %q is not the peer this link authenticated as (%q) — a relay cannot assert an agent in another server's namespace",
				claim.MinterID, linkRelayID))
		}
	}

	if len(problems) > 0 {
		v.Mismatch = true
		v.Reason = strings.Join(problems, "; ")
	}
	return v
}

// applyRouteVerify is the ONE call site that gives the posture an effect. It
// runs at admission, after the deny question and before admitInbound, so a
// refusal here costs no admission slot, mints no identity, writes no route and
// installs no conn — the channel is answered by name and never becomes live.
//
// Returns the refusal to send when the posture is `enforce` and the claim
// mismatches. Returns nil in every other case, including a mismatch under
// `warn` (admitted, recorded, logged).
func (s *Server) applyRouteVerify(session *relaySession, chanID uint32, vc *virtualConn, admittedID string) *ForwardRefusalError {
	posture := s.routeVerify.Load()
	if posture == routeVerifyOffPosture {
		// Today's behaviour, byte for byte: the claim is not even read. This
		// early return is the mechanism behind "off is really off", and
		// P3122's inert cells are its guard.
		return nil
	}
	claim := routeClaimOf(session, vc)
	if claim == nil {
		// No claim made (pre-P31-22 peer). Absence is not a disagreement.
		return nil
	}
	verdict := verifyRouteClaim(claim, admittedID, session.relayID)

	// Record the comparison on the channel the operator already reads. Written
	// under channelsMu, the same lock route_claim.go uses, because topology
	// reads this from a request goroutine.
	session.channelsMu.Lock()
	if vc.routeClaim != nil {
		vc.routeClaim.Verified = true
		vc.routeClaim.Posture = routeVerifyName(posture)
		vc.routeClaim.Mismatch = ""
		vc.routeClaim.MismatchReason = ""
		if verdict.Mismatch {
			vc.routeClaim.Mismatch = verdict.Code
			vc.routeClaim.MismatchReason = verdict.Reason
		}
	}
	session.channelsMu.Unlock()

	if !verdict.Mismatch {
		return nil
	}

	action := "admitted (warn posture)"
	if posture == routeVerifyEnforcePosture {
		action = "REFUSED"
	}
	log.Printf("[server] route verify on relay %s channel %d: %s — %s; %s: claimed agent_id=%q minter_id=%q, admitted id=%q",
		session.relayID, chanID, RefusalAgentRouteIDMismatch, verdict.Reason, action,
		claim.AgentID, claim.MinterID, admittedID)

	if posture != routeVerifyEnforcePosture {
		return nil
	}
	return &ForwardRefusalError{
		Code:    RefusalAgentRouteIDMismatch,
		AgentID: admittedID,
		Reason:  fmt.Sprintf("relayed on link %s channel %d: %s", session.relayID, chanID, verdict.Reason),
	}
}
