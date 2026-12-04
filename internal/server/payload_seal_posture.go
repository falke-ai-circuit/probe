package server

// P31-56 — the payload-seal POSTURE, which is a FLOOR and never a selector.
//
// THE DISTINCTION IS THE WHOLE POINT (P31-12D §4.1). `--agent-sec` decides
// whether a handshake is negotiated; `--payload-seal` decides the minimum a peer
// must reach before it is admitted. Neither flag ever chooses a cipher. The
// cipher is chosen by whether a session record exists, which is a fact about a
// completed handshake (l3_terminus.go). A flag that selected the cipher would be
// the silent-downgrade mechanism this unit exists to remove.
//
//	off      today's behaviour. No floor is enforced; a peer that negotiates L3
//	         still gets it (the record decides), a peer that does not is admitted
//	         exactly as before.
//	dual     DEFAULT. A peer that offers v1 gets v1; a peer that offers nothing
//	         is admitted as v0 and the row SAYS SO. The upgrade is per agent, at
//	         its own next reconnect — no coordinated rollout, no reconnect storm.
//	require  a peer that does not reach v1 is REFUSED BEFORE REGISTRATION, with
//	         a named code. This is §4.2 mechanism 5, and it is a refusal rather
//	         than a log line on purpose: "admitted with a warning" is how a
//	         security posture becomes a suggestion.
//
// WHY `require` IS SHIPPABLE HERE AND `enforce` WAS NOT (the P31-10 contrast).
// AgentSecEnforce is refused by name because the mechanism it enforces does not
// exist yet at that head — a switch that promises enforcement it cannot perform
// is the lie. Payload sealing DOES exist in this build, so `require` performs
// what it says. It still ships non-default: the release that introduces a
// mechanism is not the release that turns it on.

import (
	"fmt"
	"strings"
)

const (
	PayloadSealOff     = "off"
	PayloadSealDual    = "dual"
	PayloadSealRequire = "require"

	// DefaultPayloadSeal is the shipped default. Named, not inlined, so a cell
	// asserts it rather than a reader inferring it from a literal.
	DefaultPayloadSeal = PayloadSealDual
)

const (
	payloadSealOffPosture int32 = iota
	payloadSealDualPosture
	payloadSealRequirePosture
)

// parsePayloadSealPosture maps the flag vocabulary to the stored value. An
// unknown value is an ERROR, never a silent fallback: an operator who types a
// posture must not be given a different one with no complaint.
func parsePayloadSealPosture(v string) (int32, error) {
	switch lower := strings.ToLower(strings.TrimSpace(v)); lower {
	case "":
		// Unset is the DEFAULT, and the default is dual (P31-12D §4.1): a
		// v1-capable agent gets v1, a v0 agent is admitted byte-identically to
		// the pre-P31-56 path. Mapping "" to off here would make an unset flag
		// mean the weaker rung, which the design does not.
		return payloadSealDualPosture, nil
	case PayloadSealOff:
		return payloadSealOffPosture, nil
	case PayloadSealDual:
		return payloadSealDualPosture, nil
	case PayloadSealRequire:
		return payloadSealRequirePosture, nil
	}
	return payloadSealDualPosture, fmt.Errorf("payload-seal: %q is not a posture (want %s, %s or %s)",
		v, PayloadSealOff, PayloadSealDual, PayloadSealRequire)
}

// payloadSealName renders the stored posture for logs and the settings surface.
func payloadSealName(p int32) string {
	switch p {
	case payloadSealRequirePosture:
		return PayloadSealRequire
	case payloadSealDualPosture:
		return PayloadSealDual
	default:
		return PayloadSealOff
	}
}

// SetPayloadSeal installs the posture. Validated here, not in the entrypoint, so
// every entrypoint and any future API path share one rule.
func (s *Server) SetPayloadSeal(v string) error {
	p, err := parsePayloadSealPosture(v)
	if err != nil {
		return err
	}
	s.payloadSeal.Store(p)
	return nil
}

// PayloadSealPosture reports the posture as the flag vocabulary.
func (s *Server) PayloadSealPosture() string { return payloadSealName(s.payloadSeal.Load()) }

// payloadSealRequiresV1 reports whether a peer that reached v0 must be refused.
func (s *Server) payloadSealRequiresV1() bool {
	return s.payloadSeal.Load() == payloadSealRequirePosture
}

// payloadSealFloorRefusal is the §4.2 mechanism-5 gate: under `require`, a peer
// that did not reach v1 is refused BEFORE it is registered. It returns nil when
// the peer may proceed.
//
// transport is the connection this arrival is being admitted on. P31-71: the
// floor asks whether the id has a LIVE payload session, not whether a record
// exists — the two questions differ whenever a record outlives its
// channel (P31-68 B4b), and a presence-only gate lets such a record admit a
// peer that holds nothing. l3SessionLiveFor is the one predicate both call
// sites read; this function only decides which refusal to build.
//
// The three causes are deliberately distinct in the REASON (an operator needs
// to know whether the peer offered nothing, offered and failed, or was shadowed
// by a record no transport serves) but share one wire code, which is the
// existing E6 vocabulary — the peer does not get to learn which of its problems
// was the blocking one.
func (s *Server) payloadSealFloorRefusal(agentID string, transport Conn) error {
	if !s.payloadSealRequiresV1() {
		return nil
	}
	if s.l3SessionLiveFor(agentID, transport) != nil {
		return nil
	}
	// A record that exists but is not backed by this arrival's transport is the
	// stale-record arm. It is a DIFFERENT operator fact from "never
	// negotiated": one is an attack shape, the other is a teardown that leaked
	// (or B4b's missing dropL3), and the log has to be able to tell them apart.
	if rec := s.l3Session(agentID); rec != nil {
		return &ForwardRefusalError{
			Code:    RefusalAgentSecPinMismatch,
			AgentID: agentID,
			Reason: fmt.Sprintf("payload seal posture is %s: agent %s HOLDS a STALE L3 record — a session exists for this id but no live transport backs it (the record's negotiating connection is gone; it is not this arrival), so admitting this peer would seal its payloads with the shared operator token — refused before registration",
				PayloadSealRequire, agentID),
		}
	}
	return &ForwardRefusalError{
		Code:    RefusalAgentSecPinMismatch,
		AgentID: agentID,
		Reason: fmt.Sprintf("payload seal posture is %s: agent %s did not negotiate payload_seal v1, so it would be admitted with the shared operator token sealing its payloads — refused before registration",
			PayloadSealRequire, agentID),
	}
}
