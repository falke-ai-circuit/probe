package server

// P31-25B — ONE relay_id NAMES ONE PRINCIPAL, AND A DISPLACEMENT IS NAMED.
//
// The defect this file closes (measured at 1188690, P31-25_NAMED_OWNER.md §4):
// `handleRelayConnection` assigned `s.relays[relayID] = session` unconditionally.
// Nothing asked whether the arriving session had any claim to the id it was
// displacing, so possession of the shared fleet credential was enough to take a
// peer's record, mint into the namespace that peer was still serving, and leave
// the displaced socket alive, un-announced, and its operator row reading
// state=down with state_reason=socket_open.
//
// WHAT THIS FILE CAN AND CANNOT DECIDE — read before changing the rule.
//
// The only identity the arrival handshake carries is the id the peer DECLARES
// AS ITSELF: relay metadata ServerID (the wire's from_id since P30-01), the same
// value peerIdentityOf keys records on. That is enough to name the two sides of
// a displacement and to record them. It is NOT enough to refuse one.
//
// Refusal was the recommended shape in the brief and it is NOT available here:
// "same relay_id + different server_id + shared credential" is byte-for-byte
// the shape P31-08's TestP3108_TwoPeersOnOneLinkBothSurvive pins as ACCEPTED —
// two different peers reusing one client-supplied link id, both records kept.
// Refusing it re-opens a closed unit the brief explicitly protects. Measured,
// not argued: with a refusal in this file that cell fails with
// FORWARD_RELAY_PRINCIPAL_MISMATCH on a registration it asserts must be
// accepted.
//
// So floor 1 takes its SECOND branch, which the brief allows: the arrival is
// ADMITTED and an audit row NAMES BOTH principals. Floors 2-4 are then closed
// structurally, which is what makes the admitted split harmless rather than
// merely visible:
//
//	floor 2  no row reads down+socket_open               (downReasonForRecord, servers.go)
//	floor 3  the displaced socket receives a NAMED close  (namedClose, below)
//	floor 4  a superseded session cannot mint a channel    (relaySessionHoldsLink, below)
//
// A legitimate same-principal reconnect (same relay_id, same server_id, same
// credential — the ordinary path after a network drop) supersedes its own
// predecessor exactly as before: it is the same principal, so there is nothing
// to name and nothing to refuse.
//
// WHAT IS STILL OPEN, stated rather than papered over: under a shared-scope
// credential there is no cryptographic principal proof, so a holder of the fleet
// token who also knows a peer's server_id can present it. The displacement is
// now audited, named on the wire and unable to mint, but it is not prevented.
// Preventing it needs a per-principal credential (bindRelayIdentity's per-node
// scope) — a different unit's decision, not a guess to make here.

import (
	"fmt"
	"strings"
	"time"

	"github.com/gorilla/websocket"
)

// RefusalRelaySuperseded is the per-channel refusal a session that no longer
// holds its link gets when it tries to mint another channel. Distinct from every
// policy code: nothing about this channel was denied — the SESSION is no longer
// the one the id names.
const RefusalRelaySuperseded = "FORWARD_RELAY_SUPERSEDED"

// peerAuditPrincipalSplit is the audit action naming a displacement by a
// DIFFERENT principal. It is the whole of floor 1's chosen branch: the operator
// gets both ids in one row instead of an unexplained swap.
const peerAuditPrincipalSplit = "relay.principal_split"

// relaySessionHoldsLink reports whether session is still the session its relay
// id names. One relayMu read, released before returning (P15-12: no other lock
// is taken here, and channelsMu is never touched).
func (s *Server) relaySessionHoldsLink(session *relaySession) bool {
	if session == nil {
		return false
	}
	s.relayMu.RLock()
	cur := s.relays[session.relayID]
	s.relayMu.RUnlock()
	return cur == session
}

// relayDeclaredPrincipal is the id a session declares as ITSELF, or "" when the
// producer was too old to declare one. Never the link id: the link is where the
// registration arrived, which is the value two principals can share.
func relayDeclaredPrincipal(session *relaySession) string {
	if session == nil || session.metadata == nil {
		return ""
	}
	return strings.TrimSpace(session.metadata.ServerID)
}

// sameRelayPrincipal compares two sessions' declared principals.
//
// decidable is false when either side declared nothing: a pre-P30-01 relay is
// known only by its link id, which the two sessions share by construction, so no
// answer here is evidence. The caller then records nothing, because naming a
// split the handshake never carried would be an inference dressed as a fact.
func sameRelayPrincipal(inc, arr *relaySession) (same, decidable bool) {
	a := relayDeclaredPrincipal(inc)
	b := relayDeclaredPrincipal(arr)
	if a == "" || b == "" {
		return true, false
	}
	return a == b, true
}

// admitRelaySession installs session under its relay id, returns the session it
// replaced, and reports whether the replacement crossed principals.
//
// Decide and install happen under ONE relayMu hold. The original defect was not
// only the missing check; it was that a two-step read-then-write shape would let
// a registration slip between the check and the write and stay invisible to
// review. There is no window here to slip through.
//
// Caller contract: session.metadata is written once, before this call; the
// returned displaced session is a predecessor that must be told (floor 3).
func (s *Server) admitRelaySession(session *relaySession) (displaced *relaySession, differentPrincipal bool) {
	s.relayMu.Lock()
	inc := s.relays[session.relayID]
	s.relays[session.relayID] = session
	s.relayMu.Unlock()
	if inc == nil || inc == session {
		return nil, false
	}
	same, decidable := sameRelayPrincipal(inc, session)
	return inc, decidable && !same
}

// namedClose tells a socket WHY it is being taken down, then closes it.
//
// P31-25B floor 3: a displaced socket that receives nothing is why the
// duplicate-id defect went unnoticed — the only trace was an in-memory field,
// read at teardown, sometimes never. A close frame carrying the reason is the
// named end of that silence.
func namedClose(conn *websocket.Conn, code int, reason string) {
	if conn == nil {
		return
	}
	// The WebSocket limit is 123 bytes of UTF-8 after the 2-byte code. A longer
	// reason makes FormatCloseMessage produce a frame the peer rejects, which
	// would be silence again — the defect, not the fix.
	if len(reason) > 123 {
		reason = reason[:123]
	}
	_ = conn.WriteControl(websocket.CloseMessage,
		websocket.FormatCloseMessage(code, reason), time.Now().Add(2*time.Second))
	_ = conn.Close()
}

// announceSupersession is floor 3 + floor 1's audit half for one displacement.
//
// A same-principal reconnect is the ordinary path and gets no audit row: there
// is no split to name, and a row per network blip would bury the ones that
// matter. A cross-principal arrival is the case an operator must be able to see
// afterwards, so both ids are written before the socket is closed.
func (s *Server) announceSupersession(displaced *relaySession, arriving *relaySession, differentPrincipal bool) {
	if displaced == nil || displaced == arriving {
		return
	}
	displaced.setDownReason(stateReasonDuplicateID)
	incumbent := relayDeclaredPrincipal(displaced)
	arrivingID := relayDeclaredPrincipal(arriving)
	if differentPrincipal {
		s.auditPeer(arriving.relayID, peerAuditPrincipalSplit,
			fmt.Sprintf("relay id %q was presented by a second principal: incumbent %q, arriving %q",
				arriving.relayID, incumbent, arrivingID),
			map[string]any{
				"link_id":             arriving.relayID,
				"incumbent_peer_id":   incumbent,
				"arriving_peer_id":    arrivingID,
				"incumbent_token_fp":  displaced.tokenFP,
				"arriving_token_fp":   arriving.tokenFP,
				"incumbent_started_at": displaced.startedAt,
			})
	}
	reason := fmt.Sprintf("relay id %q was re-registered by principal %q; this socket is superseded", arriving.relayID, arrivingID)
	if differentPrincipal {
		reason = fmt.Sprintf("relay id %q was taken over by a different principal (%q) while this socket held it as %q; this socket is superseded",
			arriving.relayID, arrivingID, incumbent)
	}
	go namedClose(displaced.conn, websocket.ClosePolicyViolation, reason)
}
