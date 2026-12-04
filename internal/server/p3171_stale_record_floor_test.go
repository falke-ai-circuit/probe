package server

// P31-71 — A STALE L3 RECORD MUST NOT SATISFY THE `require` FLOOR (P31-68 B3).
//
// P31-56 §4.2 mechanism 5 refuses a peer that never reached v1 BEFORE it is
// registered. The predicate that decides it asks whether the id HAS a record:
//
//	internal/server/payload_seal_posture.go:116
//	    if rec := s.l3Session(agentID); rec != nil { return nil }   <-- PRESENCE ONLY
//
// "Present in the map" is not "backed by a transport". P31-68 B4b/M9 measured
// the gap that makes the difference exploitable: a direct arrival whose
// sec_sealed write fails leaves the L3 record installed with nothing behind it
// (agent_sec.go has no dropL3 on that arm; the relayed twin at relay_sec.go:456
// does). A peer arriving under that name — V0, holding no keys at all — is then
// admitted at v0 because a record nobody serves exists, which is the posture
// bypass this unit closes.
//
// THE CELLS ARE OPPOSITE ARMS and the second is not optional: a fix that
// refused every peer with a record would pass the first and break the fleet.
//
//	TestP3171_StaleRecordDoesNotSatisfyRequire
//	    posture=require; an arrival COMPLETES the handshake (so the record is
//	    installed) and then goes away before registering; a second arrival under
//	    the same id, v0, is REFUSED. RED at 3110ac4: it is admitted.
//	TestP3171_LiveRecordStillAdmitted
//	    the CONTROL: a peer that completes the handshake and then REGISTERS on
//	    the same transport is admitted, registry row present, payload_seal=v1.
//
// WHY THE CELLS ARE PURE WIRE. Neither cell calls payloadSealFloorRefusal
// directly, so both compile and run identically before and after the fix — the
// RED below is a refused-vs-admitted measurement, not a compile error wearing a
// RED's clothes. The peer side is P31-10's rig (p3110Dial / p3110Handshake /
// p3110SendInfo / p3110SendSealedInfo); no second implementation of §4.1.

import (
	"strings"
	"testing"
	"time"
)

const (
	p3171Minter = "srv-test"
	p3171ID     = "p3171-abandoned"
)

// TestP3171_StaleRecordDoesNotSatisfyRequire is the acceptance cell.
//
// MUTATION (run, quoted, reverted in the artefact): remove the liveness
// conjunct from the floor → the second arrival is admitted again and this cell
// goes RED.
func TestP3171_StaleRecordDoesNotSatisfyRequire(t *testing.T) {
	srv, ts, cleanup := p3110Server(t)
	defer cleanup()
	if err := srv.SetAgentSec(AgentSecDual); err != nil {
		t.Fatalf("SetAgentSec(dual): %v", err)
	}
	if err := srv.SetPayloadSeal(PayloadSealRequire); err != nil {
		t.Fatalf("SetPayloadSeal(require): %v", err)
	}

	peer := p3110NewPeer(t, p3171ID, p3171Minter)
	if err := srv.SetAgentSecPin(peer.id, peer.ident.Pub); err != nil {
		t.Fatalf("pin K2 for %q: %v", peer.id, err)
	}

	// (1) THE DEFECT'S SHAPE. A real arrival completes the handshake, so the
	// payload record IS installed — negotiateSealedHandshakeOver writes it
	// before it writes sec_sealed, and p3110Handshake returns only after
	// reading sec_sealed, so the ordering is proven rather than assumed. The
	// socket then closes before any agent_info: the arrival is gone, the record
	// stays (that is B4b, and B4b is P31-72 — this unit does not fix it).
	first := p3110Dial(t, ts)
	if _, keys := p3110Handshake(t, first, peer, peer.ident); keys == nil {
		t.Fatalf("FIXTURE: the exchange produced no L3 payload keys, so no record was installed")
	}
	if err := first.Close(); err != nil {
		t.Fatalf("FIXTURE: close the abandoned arrival: %v", err)
	}
	if srv.l3Session(peer.id) == nil {
		t.Fatalf("FIXTURE: no L3 record under %q after a completed handshake — the stale state this cell needs was not reached", peer.id)
	}
	srv.mu.RLock()
	_, conned := srv.conns[peer.id]
	srv.mu.RUnlock()
	if conned {
		t.Fatalf("FIXTURE: a conns entry exists for %q before any registration — the abandoned arrival registered for some reason", peer.id)
	}

	// (2) THE PEER THE FLOOR MUST REFUSE. Same id, v0 — it offers no sec_hello
	// and holds no key material at all. Its payloads, if admitted, would be
	// sealed with the shared operator token that a relay holds.
	second := p3110Dial(t, ts)
	defer second.Close()
	p3110SendInfo(t, second, peer.id)

	env, ok := p3110ReadEnvelope(t, second, 3*time.Second)
	if !ok {
		t.Fatalf("P31-68 B3: a v0 peer arrived under posture %q while a STALE L3 record for %q existed (the record's transport is gone: no conns entry, the arrival that installed it never registered) and was ADMITTED — no refusal reached it, registry row=%v, payload_seal=%q. The floor asks PRESENCE only, so a record left behind by a dead session admits a peer holding nothing",
			srv.PayloadSealPosture(), peer.id, p2104RegistryHas(srv, peer.id), srv.AgentPayloadSeal(peer.id))
	}
	if env.Type != "error" || env.Error == nil {
		t.Fatalf("P31-68 B3: the answer to the v0 arrival was %q, not a named refusal — the peer was admitted against a stale record", env.Type)
	}
	if env.Error.Code != RefusalAgentSecPinMismatch {
		t.Fatalf("refusal code = %q, want %q — the stale-record arm shares the floor's one wire code (the peer does not get to learn which of its problems blocked it)",
			env.Error.Code, RefusalAgentSecPinMismatch)
	}
	// The LOG must distinguish this from "never negotiated v1": same code, but
	// an operator reading either the wire reason or the log line has to be able
	// to tell a stale record (a bug, or a teardown that leaked) from a peer that
	// offered nothing (an attack shape).
	if !strings.Contains(env.Error.Message, "STALE") {
		t.Fatalf("the refusal does not name the cause as a STALE record: message=%q — an operator cannot tell this from a peer that never negotiated v1", env.Error.Message)
	}
	if !strings.Contains(env.Error.Message, peer.id) {
		t.Fatalf("the refusal does not name the id it refused: message=%q, want it to contain %q", env.Error.Message, peer.id)
	}
	if !strings.Contains(env.Error.Message, PayloadSealRequire) {
		t.Fatalf("the refusal does not name the posture it enforced: message=%q", env.Error.Message)
	}

	// "Refused" and "admitted at v0" must not look the same.
	if p2104RegistryHas(srv, peer.id) {
		t.Fatalf("a REFUSED peer holds a registry row for %q — the refusal created the identity it refused", peer.id)
	}
	srv.mu.RLock()
	_, live := srv.conns[peer.id]
	srv.mu.RUnlock()
	if live {
		t.Fatalf("a REFUSED peer holds a live conn under %q", peer.id)
	}
	t.Logf("require REFUSED a v0 peer holding a stale record: code=%s reason=%q", env.Error.Code, env.Error.Message)
}

// TestP3171_LiveRecordStillAdmitted is the CONTROL. Same posture, same rig,
// same id — but the peer that completed the handshake is the peer that
// registers, on the transport that holds the keys. The SAME predicate must
// return nil, or the fix is "refuse everything" and this cell is what says so.
func TestP3171_LiveRecordStillAdmitted(t *testing.T) {
	srv, ts, cleanup := p3110Server(t)
	defer cleanup()
	if err := srv.SetAgentSec(AgentSecDual); err != nil {
		t.Fatalf("SetAgentSec(dual): %v", err)
	}
	if err := srv.SetPayloadSeal(PayloadSealRequire); err != nil {
		t.Fatalf("SetPayloadSeal(require): %v", err)
	}

	const live = "p3171-live"
	peer := p3110NewPeer(t, live, p3171Minter)
	if err := srv.SetAgentSecPin(peer.id, peer.ident.Pub); err != nil {
		t.Fatalf("pin K2 for %q: %v", peer.id, err)
	}

	conn := p3110Dial(t, ts)
	defer conn.Close()
	_, keys := p3110Handshake(t, conn, peer, peer.ident)
	if keys == nil {
		t.Fatalf("FIXTURE: the exchange produced no L3 keys")
	}
	// The registration travels L3-sealed under the keys this exchange derived —
	// the shape P31-65 shipped and the only one this server admits on a sealed
	// session.
	p3110SendSealedInfo(t, conn, keys, peer.id)

	p2104Wait(t, "the live negotiated peer's registration under posture require", func() bool {
		return p2104RegistryHas(srv, peer.id)
	})
	// payload_seal=v1 is a fact about the record AND the live conn under it,
	// written in sequence at registration; poll instead of sampling the window.
	p2108WaitFor(t, 5*time.Second, "the admitted id labelled payload_seal=v1", func() bool {
		return srv.AgentPayloadSeal(peer.id) == PayloadSealV1
	})
	if rec := srv.l3Session(peer.id); rec == nil {
		t.Fatalf("FIXTURE: no L3 record under %q for the admitted peer", peer.id)
	}
	t.Logf("require ADMITTED the live negotiated peer %q: payload_seal=%q", peer.id, srv.AgentPayloadSeal(peer.id))
}
