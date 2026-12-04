package server

import "fmt"

// P31-61 — the relayed ENDPOINT's payload dispatch: the same L3 question the
// direct arrival path asks, asked on the one branch that still bypasses it.
//
// WHAT WAS HERE UNTIL THIS UNIT. The endpoint half of a relayed channel opened
// its frames with `decryptAgentPayload` — the fleet-global sha256(operator
// token) key. The direct path (server_ws.go:685) had already moved to
// `decryptAgentPayloadL3` in P31-56, so the relayed terminus was the last place
// a fleet key decided whether a payload was readable. This file is the dispatch
// that branch now uses, in the shape of the direct path's:
//
//	decryptAgentPayloadL3(id, payload) first — an L3 record wins when present;
//	isL3LinkFault(derr)   → the CHANNEL dies (this is a relayed channel, so the
//	                        link that can be closed is the virtual conn, torn
//	                        down exactly as channel_close tears one down);
//	l3 && derr != nil     → the frame is DROPPED and never parsed;
//	!l3                   → the v0 floor, byte-for-byte the legacy open.
//
// WHY THE CHANNEL AND NOT THE FRAME FOR A SEQ FAULT. The ledger is per
// (channel, direction) and exactly-next: a reuse or a gap leaves it permanently
// wrong, so every later honest frame would be refused too and the channel would
// be dead while still counting bytes. That is P31-12D §3.2's rule, and it is
// the same reason the direct path returns out of its read loop.
//
// THE IDENTITY IS THE CHANNEL, and a channel has two names before the first
// frame opens. P31-23A assigned every relayed channel a principal built from
// server-side facts — relay/<link>/ch<n>. Once the payload opens, the same
// channel is recorded under the composed id relay/<link>/<name>. A record can
// therefore be keyed under EITHER, and a dispatch that asked only one of them
// would fall back to the fleet token while an L3 record existed for the very
// channel it is serving — a silent downgrade wearing the v0 floor's clothes.
// So both are asked, principal first, and the first live record wins. Nothing
// here guesses: both ids are server-side compositions of facts, never a string
// read out of the sealed region.
//
// WHAT THIS DOES NOT DO. It derives nothing and holds no key. It does not reach
// the CARRY branch: a hop forwarding a channel still consults no key at all
// (relay_ws.go, the blind branch), which is the property TestP3151 asserts
// about a forwarding relay. And it cannot make a fleet-sealed frame readable as
// L3 — a frame that does not authenticate under the agent's k_c2s is dropped,
// with no second attempt under the token.

// relayedOpenVerdict is what the endpoint dispatch decided about ONE frame, so
// the two call sites keep their own (pre-existing, different) answers for the
// legacy cases instead of a shared compromise.
type relayedOpenVerdict int

const (
	// relayedOpenOK — the frame opened; the caller parses it as an envelope.
	relayedOpenOK relayedOpenVerdict = iota
	// relayedOpenL3Drop — an L3 frame that did not authenticate. It is not a
	// frame: dropped, never parsed, channel untouched.
	relayedOpenL3Drop
	// relayedOpenFault — the seq ledger says this channel is unrecoverable.
	// The CHANNEL is torn down by the caller.
	relayedOpenFault
	// relayedOpenNoKey — no key material at all for a sealed payload (the v0
	// posture is inactive, or the legacy open failed). Site 1 refuses the
	// channel by name for this; site 2 drops the frame. Both unchanged.
	relayedOpenNoKey
	// relayedOpenNotEnvelope — the bytes opened but are not an envelope.
	// Site 1 refuses the channel by name for this; site 2 drops. Unchanged.
	relayedOpenNotEnvelope
)

// openRelayedEndpointFrame resolves one arrived payload for a channel this
// server TERMINATES.
//
// ids are the channel's names, most-authoritative first: the P31-23A principal
// (relay/<link>/ch<n>, assigned from server-side facts before anything is read)
// and, once a channel is admitted, the composed id the registration built. The
// FIRST id that owns a live L3 record decides the dispatch; when none does, the
// first id is used for the legacy v0 open, so the floor is reached by exactly
// the bytes the old code reached it with.
//
// Resolving the record BEFORE the open is what keeps one ledger per channel:
// calling the dispatch twice for one frame under two ids would let the second
// call open what the first refused.
//
// The returned error is for the log line — it is never written to the peer.
func (s *Server) openRelayedEndpointFrame(payload []byte, ids ...string) (relayedFrame, relayedOpenVerdict, error) {
	if len(ids) == 0 {
		return relayedFrame{}, relayedOpenNoKey, fmt.Errorf("no channel identity supplied for a relayed endpoint frame")
	}
	key := ids[0]
	for _, id := range ids {
		if id == "" {
			continue
		}
		if s.l3Session(id) != nil {
			key = id
			break
		}
	}

	plain, l3, derr := s.decryptAgentPayloadL3(key, payload)
	if derr != nil {
		if isL3LinkFault(derr) {
			return relayedFrame{}, relayedOpenFault, derr
		}
		if l3 {
			// NO FALLBACK. A frame that did not authenticate under the agent's
			// key does not get a second attempt under the shared token.
			return relayedFrame{}, relayedOpenL3Drop, derr
		}
		return relayedFrame{}, relayedOpenNoKey, derr
	}
	if !l3 && (s.e2eMgr == nil || !s.e2eMgr.IsActive()) {
		// decryptAgentPayload's "active" is false here: it handed the bytes
		// back untouched. A sealed frame with no posture is a frame this
		// endpoint holds no key for, which is the legacy answer.
		return relayedFrame{}, relayedOpenNoKey, nil
	}
	f := readRelayedFrame(plain)
	if !f.Cleartext {
		return relayedFrame{}, relayedOpenNotEnvelope, nil
	}
	return f, relayedOpenOK, nil
}
