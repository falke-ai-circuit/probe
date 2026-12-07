package server

// P31-14A — the observability surface: sealing postures and the tallies of the
// decisions that produced them.
//
// WHY THIS FILE EXISTS. The programme shipped three sealing postures and five
// refusal/adoption paths, and every one of them was observable only as a log
// line (agent_sec.go's refusal log, the k2-adoption log) or as a counter with a
// test-only reader (forward_policy.go's forwardCounters). An operator reading
// every surface this server has could not answer "is this server trying to
// seal, and are peers being refused at the pin". This file is the single store
// and the single accessor pair that answers it, served on GET /api/v1/settings
// (settings_api.go).
//
// SHAPE RULES, all load-bearing (P31-14A §3.3, §5, §6):
//
//   - secCounters holds atomic.Int64 and NOTHING ELSE. No string, no map, no
//     per-entity key. The moment a string field exists here, a fingerprint or a
//     refusal reason becomes representable, and the never-expose list acquires
//     a place to hide. A cell (TestP3114A_NoSecretInSecBlock) and a one-line
//     probe both fire if this is violated.
//   - secStateCounters is string/int64 only, so the response type cannot carry
//     key material even if a future caller populates it wrongly.
//   - No counter carries an entity identifier as a label. Every bucket below is
//     a member of a closed vocabulary already enumerated in this tree
//     (identity.go's error taxonomy, forward_policy.go's four admission arms,
//     enrollment.go's refusal sites), so the block is CONSTANT SIZE: it does
//     not grow with agents, relays or time. totalKeys is that bound, asserted.
//   - `since` is mandatory. Every counter resets at process start; a bare zero
//     is unreadable. This is linkcounters.go's own lesson (:22-31) applied.
//
// ONE ACCESSOR, READ TWICE (P31-14A §7). SecCounters() is the only function the
// handler calls and the only function the cells assert on. The handler does no
// arithmetic and no formatting of counted values, so the number a test observes
// and the number an operator reads cannot drift: they are the same call on the
// same live state.

import (
	"sync/atomic"
	"time"
)

// secBlockKeyCount is the number of keys in the served `sec` object: three
// posture strings, five counter groups (5+4+4+3+1 = 17 keys), and `since`.
// Asserted by TestP3114A_NoSecretInSecBlock so a future per-entity addition is a
// red cell rather than a review comment.
//
// P31-50 added the fifth group (l1_listener, one key). It is a fixed scalar
// bucket in a closed vocabulary, not a per-entity field, so the block stays
// constant size — the property the cell actually guards.
const secBlockKeyCount = 3 + 5 + 4 + 4 + 3 + 1 + 1 + 1

// Pin-origin vocabulary (P31-14A §4.4). `none` is a REPORTED VALUE, not an
// absence: an agent with neither an operator pin nor an enrolment binding is the
// population that will fail `refused_no_pin` on its next dial.
const (
	PinSourceOperator = "operator"
	PinSourceEnrolled = "enrolled"
	PinSourceNone     = "none"
)

// sealRefusalKind is the closed classification of a refused L2 handshake. The
// taxonomy is session's own (identity.go:34-40) plus one `other` bucket for
// faults whose operator action is identical (malformed frame, silent peer,
// transport failure), so five buckets answer five different questions.
type sealRefusalKind int

const (
	sealRefusalNoPin sealRefusalKind = iota
	sealRefusalPinMismatch
	sealRefusalTranscript
	sealRefusalOther
)

// enrollKind is the closed classification of one enrolment outcome: the two
// successful shapes and the two refusal shapes enrollment.go can produce.
type enrollKind int

const (
	enrollOKK2 enrollKind = iota
	enrollOKNoK2
	enrollRefusedK2Mismatch
	enrollRefusedK2Unpersisted
)

// secCounters is the writer side. atomic.Int64 only — see the shape rules
// above. The zero value is usable, so a Server that never seals still answers
// correctly (the property linkcounters.go:105-106 states for its own store).
type secCounters struct {
	l2Negotiated atomic.Int64
	l2NoPin      atomic.Int64
	l2Mismatch   atomic.Int64
	l2Transcript atomic.Int64
	l2Other      atomic.Int64

	enrollOKK2          atomic.Int64
	enrollOKNoK2        atomic.Int64
	enrollRefusedMismatch    atomic.Int64
	enrollRefusedUnpersisted atomic.Int64

	// P31-50 — the L1 listener's own tally. One bucket: an admission of a
	// peer that HOLDS A PIN on a link that negotiated nothing. It is a count
	// of one named fact, not a per-entity key — no peer id, no fingerprint,
	// no pin value lives here (the shape rule above; the served block stays
	// constant size, which secBlockKeyCount asserts).
	l1PinnedUnsealed atomic.Int64
}

// secL2Handshake is the served view of the L2 refusal tally.
type secL2Handshake struct {
	Negotiated         int64 `json:"negotiated"`
	RefusedNoPin       int64 `json:"refused_no_pin"`
	RefusedPinMismatch int64 `json:"refused_pin_mismatch"`
	RefusedTranscript  int64 `json:"refused_transcript"`
	RefusedOther       int64 `json:"refused_other"`
}

// secEnrollment is the served view of the enrolment tally. ok_no_k2 is kept
// because it is the DENOMINATOR: without it, ok_k2 alone cannot answer what
// fraction of the fleet can seal at all.
type secEnrollment struct {
	OKK2                  int64 `json:"ok_k2"`
	OKNoK2                int64 `json:"ok_no_k2"`
	RefusedK2Mismatch     int64 `json:"refused_k2_mismatch"`
	RefusedK2Unpersisted  int64 `json:"refused_k2_unpersisted"`
}

// secAdmission is the served view of the relayed-path admission parity tally.
// The writers already existed (forward_policy.go:724-730); this type is the
// reader they never had.
type secAdmission struct {
	AdmittedDirect  int64 `json:"admitted_direct"`
	AdmittedRelayed int64 `json:"admitted_relayed"`
	DeniedDirect    int64 `json:"denied_direct"`
	DeniedRelayed   int64 `json:"denied_relayed"`
}

// secPinCounts is the fleet-scope sum over the per-agent pin_source field.
type secPinCounts struct {
	Operator int64 `json:"operator"`
	Enrolled int64 `json:"enrolled"`
	None     int64 `json:"none"`
}

// secL1Listener is the served view of the L1 listener's admission tally.
//
// P31-50: `pinned_unsealed_admitted` counts admissions of a peer for which a
// pin is IN FORCE on a link that negotiated no handshake. It is the number that
// makes the downgrade auditable instead of a string in a log nobody reads: a
// non-zero value on a server running allow-plaintext says "pinned peers are
// arriving unsealed", and a zero on a fleet with pins says they are not.
//
// The denominator an operator needs is already on the surface as
// sec.uplink_sec (which posture was running) — no second field for it.
type secL1Listener struct {
	PinnedUnsealedAdmitted int64 `json:"pinned_unsealed_admitted"`
}

// secStateCounters is the served snapshot AND the wire type. Its JSON shape is
// P31-14A §3.3 verbatim. Every field is string or int64 by construction.
type secStateCounters struct {
	AgentSec    string        `json:"agent_sec"`
	UplinkSec   string        `json:"uplink_sec"`
	RouteVerify string        `json:"route_verify"`
	L2Handshake secL2Handshake `json:"l2_handshake"`
	Enrollment  secEnrollment  `json:"enrollment"`
	Admission   secAdmission   `json:"admission"`
	Pin         secPinCounts   `json:"pin"`
	// P31-120 — the counter P31-15's gate names: how many registered agents
	// hold the SHARED fleet key as the credential in force on their live
	// transport, rather than a per-agent credential. Derived on every read
	// from the live transports (legacy_key.go), never persisted, and scalar
	// by construction — it is one number for the fleet, not a row per agent,
	// so the block stays constant size. Always present (no omitempty): zero
	// must read as "no live agent is on the fleet key", never as "this build
	// does not report it".
	AgentsOnLegacyKey int64 `json:"agents_on_legacy_key"`
	// P31-50: the L1 listener's one-bucket admission tally. Always present
	// (no omitempty) — a zero must be readable as "no pinned peer arrived
	// unsealed since `since`", never as "this build does not report it".
	L1Listener secL1Listener `json:"l1_listener"`
	Since      string        `json:"since"`
}

// SecPosture reports the three postures this process is running, from the same
// accessors the enforcement paths call — never a re-read of the stored atomics,
// so a wrong posture cannot be right in one place and wrong in the other.
func (s *Server) SecPosture() (agentSec, uplinkSec, routeVerify string) {
	return s.AgentSecPosture(), s.UplinkSecPosture(), s.RouteVerifyPosture()
}

// noteSealHandshake records one L2 handshake outcome. Writer for the refusal
// classifier and the negotiation success path.
func (s *Server) noteSealHandshake(kind sealRefusalKind) {
	switch kind {
	case sealRefusalNoPin:
		s.secStats.l2NoPin.Add(1)
	case sealRefusalPinMismatch:
		s.secStats.l2Mismatch.Add(1)
	case sealRefusalTranscript:
		s.secStats.l2Transcript.Add(1)
	default:
		s.secStats.l2Other.Add(1)
	}
}

// noteNegotiatedSeal records a COMPLETED negotiation. Called after the session
// record is written and before the ack is sent, so a peer that drops mid-ack
// still counts — the negotiation did complete, and reporting otherwise would
// make the tally understate the only thing it is good for.
func (s *Server) noteNegotiatedSeal() { s.secStats.l2Negotiated.Add(1) }

// noteL1PinnedPlaintextAdmission records P31-50's fact: an admission of a peer
// that holds a pin, on a link that negotiated nothing. One writer, one call
// site — l1AdmitListener's plaintext branch, immediately beside the log line
// that states the same fact in words, so the number and the string cannot
// disagree about whether it happened.
func (s *Server) noteL1PinnedPlaintextAdmission() { s.secStats.l1PinnedUnsealed.Add(1) }

// noteEnrollment records one enrolment outcome. Called before writeJSON on the
// success paths and inside each refusal branch, so a 409 the client saw is a
// number the server kept.
func (s *Server) noteEnrollment(kind enrollKind) {
	switch kind {
	case enrollOKK2:
		s.secStats.enrollOKK2.Add(1)
	case enrollOKNoK2:
		s.secStats.enrollOKNoK2.Add(1)
	case enrollRefusedK2Mismatch:
		s.secStats.enrollRefusedMismatch.Add(1)
	case enrollRefusedK2Unpersisted:
		s.secStats.enrollRefusedUnpersisted.Add(1)
	}
}

// SecCounters returns the finished snapshot: every counter read at call time,
// the three postures from SecPosture(), and `since` from the process start
// instant. This is the ONLY function the handler calls and the ONLY function the
// cells assert on (P31-14A §7.2) — one accessor, read twice, so the number a
// test proves and the number an operator reads cannot disagree.
func (s *Server) SecCounters() secStateCounters {
	agentSec, uplinkSec, routeVerify := s.SecPosture()
	out := secStateCounters{
		AgentSec:    agentSec,
		UplinkSec:   uplinkSec,
		RouteVerify: routeVerify,
		L2Handshake: secL2Handshake{
			Negotiated:         s.secStats.l2Negotiated.Load(),
			RefusedNoPin:       s.secStats.l2NoPin.Load(),
			RefusedPinMismatch: s.secStats.l2Mismatch.Load(),
			RefusedTranscript:  s.secStats.l2Transcript.Load(),
			RefusedOther:       s.secStats.l2Other.Load(),
		},
		Enrollment: secEnrollment{
			OKK2:                 s.secStats.enrollOKK2.Load(),
			OKNoK2:               s.secStats.enrollOKNoK2.Load(),
			RefusedK2Mismatch:    s.secStats.enrollRefusedMismatch.Load(),
			RefusedK2Unpersisted: s.secStats.enrollRefusedUnpersisted.Load(),
		},
		// The writers are forward_policy.go's own; this reader adds no writer,
		// which is the point of step 6: a counter that exists and is invisible
		// becomes visible without a second computation of the same number.
		Admission: secAdmission{
			AdmittedDirect:  s.forwardStats.admittedDirect.Load(),
			AdmittedRelayed: s.forwardStats.admittedRelayed.Load(),
			DeniedDirect:    s.forwardStats.deniedDirect.Load(),
			DeniedRelayed:   s.forwardStats.deniedRelayed.Load(),
		},
		Pin:   s.pinCounts(),
		// P31-120: the counter P31-15 gates on. Derived here, on every read,
		// from the same live transports the admission paths wrote — no writer,
		// no cached copy, no second computation for the gate to disagree with.
		AgentsOnLegacyKey: s.agentsOnLegacyKey(),
		// P31-50: the one number that makes the silent downgrade countable.
		L1Listener: secL1Listener{
			PinnedUnsealedAdmitted: s.secStats.l1PinnedUnsealed.Load(),
		},
		Since: startTime.UTC().Format(time.RFC3339),
	}
	return out
}

// pinCounts sums the per-agent pin_source field: the row is the truth, this is
// its sum (P31-14A §4.6). It reads the live ledger and the live registry, never
// a boot-time copy.
//
// Lock order: the origin map is copied under secLedger.mu and the lock is
// RELEASED before the registry is walked, so this read cannot participate in a
// ledger↔registry cycle (nothing here is acquired while another lock is held).
func (s *Server) pinCounts() secPinCounts {
	origins := map[string]string{}
	if led := s.sec; led != nil {
		led.mu.RLock()
		for id, origin := range led.pinOrigin {
			origins[id] = origin
		}
		led.mu.RUnlock()
	}
	var out secPinCounts
	for _, rec := range s.registry.ListAgents() {
		switch origins[rec.AgentID] {
		case PinSourceOperator:
			out.Operator++
		case PinSourceEnrolled:
			out.Enrolled++
		default:
			out.None++
		}
	}
	return out
}

// AgentPinSource reports where the pin in force for agentID came from:
// "operator" (the D14 act, SetAgentSecPin), "enrolled" (adopted from the K2
// binding recorded at enrolment, agent_sec.go's adoption site), or "none".
//
// `none` is a reported value: absence of both is the population that will be
// refused on its next sealed dial, and it is answerable only here. It is derived
// on every read, never persisted, for the same reason SecState is — provenance
// of a pin in a previous process is not provenance of the pin in force now.
func (s *Server) AgentPinSource(agentID string) string {
	if agentID == "" {
		return PinSourceNone
	}
	led := s.sec
	if led == nil {
		return PinSourceNone
	}
	led.mu.RLock()
	origin := led.pinOrigin[agentID]
	led.mu.RUnlock()
	switch origin {
	case PinSourceOperator, PinSourceEnrolled:
		return origin
	}
	return PinSourceNone
}

// notePinOrigin records the provenance of a pin, under the ledger mutex the
// ledger already has (no new lock, no lock-order question). Called by the only
// two pin writers in the tree: SetAgentSecPin and the enrolment-adoption site.
func (led *secLedger) notePinOrigin(agentID, origin string) {
	if agentID == "" {
		return
	}
	led.mu.Lock()
	if led.pinOrigin == nil {
		led.pinOrigin = make(map[string]string)
	}
	led.pinOrigin[agentID] = origin
	led.mu.Unlock()
}
