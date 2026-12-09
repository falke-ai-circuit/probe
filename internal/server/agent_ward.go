package server

// P31-128 (phases 1-2, decision table corrected by P31-132) — ONE writer owns
// the agent-ward key decision.
//
// The defect this file removes is not four wrong call sites; it is that the
// CALLER could state the answer. `writeForwardRefusal` took a `peerSeals bool`
// — a key choice wearing a testimony's clothes — and the relayed pong never
// asked at all, taking the fleet branch by default. Both were wrong for the
// same peer: one that negotiated its own L3 record, opens L3 FIRST with no
// fleet fallback (internal/agent/agent.go openInboundFrame, pinned by
// TestP3167_NoFleetFallbackAfterRecord), and reads a fleet-sealed frame as a
// seq fault that kills the link.
//
// So the peer is described by FACTS and the key is derived here, once:
//
//	l3RecordKey  — the map key this peer's record is filed under
//	l3Transport  — the socket that must carry the frame
//	fleetProven  — the evidence that this peer holds the posture key
//
// No method returns a key, an arm or a preference, so no call site can express
// "seal this under the fleet key". That is the property the unit exists for.

import (
	"encoding/json"
	"log"

	"github.com/falke-ai-circuit/probe/internal/protocol"
	"github.com/gorilla/websocket"
)

// agentWardPeer is everything the ONE agent-ward writer is allowed to know
// about the peer it is addressing. Every method returns a FACT about the peer
// or the socket the frame must travel on. None returns a key, an arm or a
// preference: the key is DERIVED from these facts inside sealAgentWard and
// nowhere else, so no call site can express "seal this under the fleet key".
type agentWardPeer interface {
	// l3RecordKey is the map key this peer's L3 record is filed under:
	// hello.AgentID on the direct leg, vc.composedID() (relay/<link>/<name>) on
	// a relayed channel. "" means this peer never NAMED one — the pre-handshake
	// relayed channel and every unreadPeer. It is a name, not a claim: whether a
	// record exists under it is a separate question (l3Session /
	// l3SessionLiveFor).
	l3RecordKey() string

	// l3Transport is the socket this frame must travel on, as the SAME value
	// recordL3Session stored as the record's owner: the raw *websocket.Conn on
	// the direct leg (agent_sec.go directHandshakeRecords), the *virtualConn on
	// a relayed channel (relay_sec.go recordRelayedL3Session). The writer
	// answers "is that record mine?" by comparing it against the record's token
	// with l3SessionLiveFor. nil = no socket to name; such a peer is never live
	// for any record (l3_terminus.go l3SessionLiveFor).
	l3Transport() Conn

	// fleetProven is the evidence that this peer holds the posture (fleet) key:
	// bytes it sent already opened under it. It is NOT "the posture is active",
	// and it is consulted only when the posture IS active.
	fleetProven() bool
}

// unreadPeer — a socket refused before any key material existed: the plaintext
// hello on an E2E-active server (server_ws.go, the E2E_KEY_REQUIRED refusal).
// It has proved nothing and names no record.
type unreadPeer struct{}

func (unreadPeer) l3RecordKey() string { return "" }
func (unreadPeer) l3Transport() Conn   { return nil }
func (unreadPeer) fleetProven() bool   { return false }

// directPeer — a direct arrival after its first frame opened. agentID is the id
// the SERVER admitted (server_ws.go), which is also the record key on this leg
// (the registration arm requires hello.AgentID == agentID before a session is
// recorded).
//
// transport is the socket the handshake recorded the record under. Callers
// pass whatever handle they hold — often the *directConn wrapper — and
// l3OwnerOf maps it back onto the raw socket the record stores.
//
// proven is a measurement, not an opinion: with the posture active, reaching
// any site that constructs this peer requires the arrival's first frame to
// have opened under the posture key — a plaintext hello is refused before the
// record question is ever asked. With the posture inactive, proven is never
// consulted (rows R1/R4/R7).
type directPeer struct {
	agentID   string
	transport Conn
	proven    bool
}

func (p directPeer) l3RecordKey() string { return p.agentID }
func (p directPeer) l3Transport() Conn   { return p.transport }
func (p directPeer) fleetProven() bool   { return p.proven }

// directPeerFor builds a direct arrival's peer facts at the arrival path, where
// the key question has already been MEASURED rather than assumed: with the
// posture active, reaching any of these sites requires the arrival's first
// frame to have opened under the posture key — a plaintext hello is refused
// before the record question is asked (server_ws.go, E2E_KEY_REQUIRED). So
// proven is true by construction at these sites, not by preference.
//
// The transport passed is the socket the caller holds (often the *directConn
// wrapper); l3OwnerOf maps it onto the raw socket the record stores.
func directPeerFor(agentID string, transport Conn) directPeer {
	return directPeer{agentID: agentID, transport: transport, proven: true}
}

// Relay-side peer facts. Both already exist on the channel: composedID() is
// written only by a completed exchange on THIS channel and is never cleared by
// abort/clearPhase, and sealedTraffic is this channel's own evidence that its
// client seals.
func (vc *virtualConn) l3RecordKey() string { return vc.composedID() }
func (vc *virtualConn) l3Transport() Conn   { return vc }
func (vc *virtualConn) fleetProven() bool   { return vc.sealedTraffic() }

// l3OwnerOf maps a transport the writer was handed onto the value the record
// stores as its owner. A direct record's owner is the RAW socket: the handshake
// installs it before newDirectConn exists, so every later agent-ward write hands
// the writer the *directConn wrapper. Comparing the wrapper to the record's
// token directly would make every direct record read as "not mine" and send the
// entire direct leg to the posture arm. Relay-side values pass through
// untouched (*virtualConn is what the relayed record stored).
func l3OwnerOf(c Conn) Conn {
	if dc, ok := c.(*directConn); ok {
		return dc.ws
	}
	return c
}

// agentWardArm is WHICH key produced an agent-ward frame, or that none did. The
// vocabulary is closed and returned (not only logged) so a cell can assert the
// arm and so no caller has to re-derive "was it sealed".
type agentWardArm int

const (
	// agentWardArmNone — nothing delivered.
	agentWardArmNone agentWardArm = iota
	// agentWardArmPlaintext — raw JSON: the peer holds no key this hop can name
	// (posture inactive, or the peer proved none while the posture is active).
	// The refusal CODE stays readable, which is the point of the arm.
	agentWardArmPlaintext
	// agentWardArmFleet — the posture (fleet) key. The peer demonstrably seals
	// but has no record of its own, so the fleet key is the one it holds.
	agentWardArmFleet
	// agentWardArmL3 — the peer's own record, k_s2c. The ONLY arm that allocates
	// a seq, and the only one that can be read by a peer that negotiated L3.
	agentWardArmL3
)

func (a agentWardArm) String() string {
	switch a {
	case agentWardArmPlaintext:
		return "plaintext"
	case agentWardArmFleet:
		return "fleet"
	case agentWardArmL3:
		return "l3"
	}
	return "none"
}

// sealed reports whether this arm wrote a SEALED frame. The log line "refusal
// sealed for the agent under the %s key" is gated on it: a plaintext frame is
// not sealed, and saying so would be the same class of lie the old
// refusalArmL3NoRecord arm told when it claimed nothing had been authored.
func (a agentWardArm) sealed() bool { return a == agentWardArmFleet || a == agentWardArmL3 }

// agentWardUnavailable is returned when a caller cannot be served for a FAILURE
// reason (nil peer, nil sink, seal error, deliver error). It is a value, not a
// silent nil: an arm that authorises nothing is a verdict every caller must
// handle.
//
// P31-132 D2 amended: no ROW authors nothing any more — every peer lands in
// plaintext, fleet or L3 — so this type narrows to the failure role. The
// un-ignorable typed error is still what a caller receives when nothing can be
// authored for a failure reason, which is what refusalArmL3NoRecord failed to
// be when it was returned as (nil, arm) and consumed by nobody.
type agentWardUnavailable struct {
	PeerKey string // the l3 map key that was expected — "" if the peer named none
	Why     string
}

func (e *agentWardUnavailable) Error() string {
	return "agent-ward frame unavailable (peer " + e.PeerKey + "): " + e.Why
}

// sealAgentWard is the ONE agent-ward key decision. Given peer facts, it picks
// the key, seals, and delivers exactly once. It is the only place in the server
// that answers "under which key does this agent-ward frame travel".
//
// THE TABLE (P31-132 §1.2, every reachable row):
//
//	key   live-for-this-peer  posture   proven  arm
//	""    —                   inactive  any     Plaintext     R1
//	""    —                   active    false   Plaintext     R2   (E2E_KEY_REQUIRED's row)
//	""    —                   active    true    Fleet         R3
//	!= "" none                inactive  any     Plaintext     R4/R7
//	!= "" none                active    false   Plaintext     R5/R8
//	!= "" none                active    true    Fleet         R6/R9
//	!= "" YES                 any       any     L3            R10 ★
//
// The question that selects is LIVENESS, not `key != ""` (B1: the whole direct
// population under --agent-sec=off names an id and holds no record) and not
// presence (B2: a record filed for an id that this peer's transport never
// negotiated is a record it has no keys for). Presence is consulted only to
// name the log CAUSE, exactly as payload_seal_posture.go's floor does.
func (s *Server) sealAgentWard(
	peer agentWardPeer,
	env protocol.Envelope,
	deliver func(msgType int, payload []byte) error,
) (agentWardArm, error) {
	if peer == nil {
		return agentWardArmNone, &agentWardUnavailable{
			Why: "nil agentWardPeer — no frame can be addressed",
		}
	}
	if deliver == nil {
		return agentWardArmNone, &agentWardUnavailable{
			PeerKey: peer.l3RecordKey(),
			Why:     "nil deliver — the writer has no sink for the frame",
		}
	}

	key := peer.l3RecordKey()
	if key != "" {
		if rec := s.l3SessionLiveFor(key, l3OwnerOf(peer.l3Transport())); rec != nil {
			// R10 — the peer's own live record. Delegated, unchanged: the
			// allocate-seq → seal → deliver order under rec.outMu is
			// sealAgentFrameFor's and is not re-implemented here.
			plain, err := json.Marshal(env)
			if err != nil {
				return agentWardArmNone, err
			}
			if err := s.sealAgentFrameFor(rec, deliver, env, plain); err != nil {
				return agentWardArmNone, err
			}
			return agentWardArmL3, nil
		}
		// The record exists but is not this peer's. Presence names the CAUSE
		// here and never selects the arm: the arm above is the only L3 arm.
		if rec := s.l3Session(key); rec != nil {
			log.Printf("[server] agent-ward: %q has a record that its transport did not negotiate — sealing under the key this peer demonstrably holds (stale fact, not the arm)", key)
		}
	}

	if s.e2eMgr == nil || !s.e2eMgr.IsActive() {
		// R1/R4/R7 — the posture is inactive, so plaintext IS the answer, and
		// encryptAgentFrame stays the single author of that dual branch.
		mt, payload, err := s.encryptAgentFrame(env)
		if err != nil {
			return agentWardArmNone, err
		}
		if err := deliver(mt, payload); err != nil {
			return agentWardArmNone, err
		}
		return agentWardArmPlaintext, nil
	}

	if !peer.fleetProven() {
		// R2/R5/R8 — the posture is active but this peer never showed the key.
		// Plaintext carrying the TRUE code is the only frame it can read
		// (E2E_KEY_REQUIRED's row). Sealing here would answer a peer that
		// holds no key with "authentication failed" instead of the code that
		// says what to change. NOT delegated to encryptAgentFrame: that helper
		// seals under an active posture, which is exactly wrong for this peer.
		plain, err := json.Marshal(env)
		if err != nil {
			return agentWardArmNone, err
		}
		if err := deliver(websocket.TextMessage, plain); err != nil {
			return agentWardArmNone, err
		}
		return agentWardArmPlaintext, nil
	}

	// R3/R6/R9 — a peer that demonstrably holds the posture key and has no
	// record of its own. sealAgentFrameFor's rec == nil arm is the fleet seal:
	// byte-identical to what the pre-P31-128 fleet writers produced, with no
	// seq allocated (there is no ledger this peer could be wrong about).
	if err := s.sealAgentFrameFor(nil, deliver, env, nil); err != nil {
		return agentWardArmNone, err
	}
	return agentWardArmFleet, nil
}
