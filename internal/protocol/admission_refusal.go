package protocol

// P22-03 — an admission refusal is a frame, not an HTTP status.
//
// A WebSocket client cannot read a 429: the handshake fails before a frame
// exists, and gorilla reports every non-101 answer as ErrBadHandshake
// ("websocket: bad handshake"). An agent refused for policy reasons therefore
// looks identical to one refused for a bad token or a TLS mismatch, and the
// reason never leaves the refusing process.
//
// The refusal below instead rides on a socket that has already upgraded. It is
// the protocol's own error envelope — a shape every agent already decodes —
// with a stable code and the numbers the decision was made from.

import (
	"encoding/json"
	"strings"
)

// CodeForwardMaxAgents is the wire code for the max_agents refusal. The
// forwarding path names the same refusal (server.RefusalLinkMaxAgents); this is
// the single spelling both sides agree on.
const CodeForwardMaxAgents = "FORWARD_MAX_AGENTS"

// CodeAgentRouteIDMismatch is P31-03 §6.3's identity refusal: the id a peer
// declared on a channel's route header is not the id this server built for that
// channel, or the peer is naming a namespace it does not own. Defined here,
// beside the other wire codes, because the RELAY and the AGENT must recognise
// the same string the SERVER sends — server.RefusalAgentRouteIDMismatch is an
// alias of this constant, never a second literal.
const CodeAgentRouteIDMismatch = "AGENT_ROUTE_ID_MISMATCH"

// CodePeerAdmittedDenied is P31-03 §11 E6's identity refusal: a peer presented
// a key that is not the one pinned for it, or a signature that does not verify
// over the handshake transcript. Defined here beside the other wire codes so
// the SERVER that refuses and the AGENT that classifies agree on one string —
// the same reason CodeAgentRouteIDMismatch lives here. §8.3/D13: one code for
// both causes, because telling a peer which half it got wrong is an oracle.
const CodePeerAdmittedDenied = "PEER_ADMITTED_DENIED"

// CodePeerSecRequired is the posture statement P31-12 speaks on L1 and P31-10A
// speaks on the AGENT half of the sealed L2 handshake: "this peer demands a
// sealed session and the other side cannot give it". Defined here beside the
// other wire codes because the server that refuses and the agent that
// classifies must agree on ONE string — server.RefusalPeerSecRequired is an
// alias of this constant, never a second literal.
//
// It is a POSTURE code, not an identity one: the peer is not wrong, it is too
// old (or unconfigured) for what the posture demands. Redialing cannot change
// the answer, which is why IsTerminalRefusalCode names the family.
const CodePeerSecRequired = "PEER_SEC_REQUIRED"

// CodeAgentSecKeyUnavailable is P31-10A's own fail-closed code: a client holding
// an `off`-excluded duty to offer a sealed session could not read or persist its
// K2, so it refuses to register rather than present an identity that will not
// survive a restart. One code, distinct from PEER_SEC_REQUIRED, because the fix
// is different: this one is "this host's state directory is unwritable", the
// other is "the peer does not speak sealing".
const CodeAgentSecKeyUnavailable = "AGENT_SEC_KEY_UNAVAILABLE"

// CodeEnrollK2Mismatch is P31-13's enrolment refusal: the agent presented a K2
// public key different from the one this name already enrolled with. It is a
// REFUSAL, never a rotation — the recorded binding is untouched, and the answer
// names both fingerprints so the operator can see which key is which. Distinct
// from AGENT_SEC_KEY_UNAVAILABLE because the fix is different: that one is "this
// host cannot persist its key", this one is "this is not the key this agent
// enrolled with".
const CodeEnrollK2Mismatch = "ENROLL_K2_MISMATCH"

// AdmissionRefusal builds the typed refusal frame: the stable code, the human
// reason (which quotes the limit and the link), and limit/current as structured
// detail so a reader does not have to parse prose.
func AdmissionRefusal(code, reason string, limit, current int) Envelope {
	return Envelope{
		Type: "error",
		Error: &ErrorInfo{
			Code:    code,
			Message: reason,
			Detail: map[string]interface{}{
				"limit":   limit,
				"current": current,
			},
		},
	}
}

// IsForwardRefusalCode reports whether code belongs to the forwarding path's
// named refusals. The family shares the FORWARD_ prefix, so a new refusal code
// is classified without a second table to keep in sync.
func IsForwardRefusalCode(code string) bool {
	return strings.HasPrefix(code, "FORWARD_")
}

// IsPeerRefusalCode reports whether code belongs to the PEER_* refusal family
// (P32-02 design §2.1 P1/P2): the peer refused this client (e.g.
// PEER_ADMITTED_DENIED, PEER_SEC_REQUIRED). One prefix classifier, no
// combinator — a combinator would shadow the FORWARD_* branch that prints the
// admission-refused line with its limit/current detail.
func IsPeerRefusalCode(code string) bool {
	return strings.HasPrefix(code, "PEER_")
}

// IsTerminalRefusalCode reports whether a refusal code is a POSTURE statement
// rather than a transient admission decision: the peer is telling this client
// that the shape of its configuration is not acceptable at this endpoint.
//
// P28-03: E2E_KEY_REQUIRED is the case that matters. Redialing cannot change
// the answer — the client either speaks E2E or it does not — so the reconnect
// loop must not treat the refusal as a fault to retry at zero delay. The whole
// E2E_ family is posture by construction (the server either requires the key
// or it does not), which is why the family prefix is the classifier.
//
// P31-23: AGENT_ROUTE_ID_MISMATCH joins it for the same reason. The relay that
// named a channel it does not own will name it again on the next dial; the
// refusal is a statement about the peer's namespace discipline, not about
// capacity. Without this branch the code would reach the client and be
// discarded by policyRefusalLine as "not a refusal" — the P31-33 defect class
// (a code on the wire that reaches nobody it is about) re-created.
func IsTerminalRefusalCode(code string) bool {
	return strings.HasPrefix(code, "E2E_") || code == CodeAgentRouteIDMismatch
}

// RefusalRemediation is the operator-facing fix for a terminal refusal, or ""
// when the code is not one this build can name. It is carried into the agent's
// log line so an exit-shaped posture refusal says what to change, not only that
// something refused.
func RefusalRemediation(code string) string {
	switch {
	case code == "E2E_KEY_REQUIRED":
		return "enable end-to-end encryption on this client (config e2e_enabled=true, or --e2e) or point it at an endpoint whose posture accepts plaintext"
	case code == CodeAgentRouteIDMismatch:
		return "the relay behind this client named an agent id it does not mint in its own namespace; fix the relay's route header rather than retrying"
	case IsTerminalRefusalCode(code):
		return "the endpoint's encryption posture does not accept this client's configuration; fix the client posture rather than retrying"
	}
	return ""
}

// DetailInt reads an integer out of ErrorInfo.Detail. A detail value that
// travelled over the wire decodes as float64; the normalisation lives here so
// every caller does not re-derive it.
func (e *ErrorInfo) DetailInt(key string) (int, bool) {
	if e == nil || e.Detail == nil {
		return 0, false
	}
	switch v := e.Detail[key].(type) {
	case float64:
		return int(v), true
	case int:
		return v, true
	case json.Number:
		n, err := v.Int64()
		if err != nil {
			return 0, false
		}
		return int(n), true
	}
	return 0, false
}
