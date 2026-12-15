package server

// P30-17 — ONE server-to-server uplink per host.
//
// The measured defect (OVH, 2026-11-30): one host (Radxa) held four independent
// registrations — the peer `radxa-e54c` plus the containers `probe-relayd:7800`,
// `probe-relay443:7801` and `probe-relay`, all dialling
// ws://139.99.209.235:7701/ws. Every one of them is a real socket, so the live
// peer map held four rows, the operator saw four servers where there is one
// machine, and removing the three extras was a manual act with no guarantee it
// would stay removed: nothing in the engine noticed the second registration.
//
// The engine now notices. A registration that claims the same HOST as a live
// registration, and that would be a SECOND uplink of that host, is refused with
// a typed code on the wire (A2) — never silently dropped and never listed
// beside its twin (A1).
//
// What counts as "the same uplink of the same host":
//
//	host_id   both registrations declare the same non-empty host_id — the
//	          machine id the process declares for itself (relay.go stamps it
//	          from os.Hostname; forward_uplink.go from ownHostID). This is the
//	          ONLY machine identity a relay has, so it is the only one
//	          consulted. token_fp is not identity (it names the fleet
//	          credential — see topology_identity.go's header), and a source
//	          address is not identity either: every container on a host
//	          reaches the upstream through the same NAT, and so does an
//	          unrelated host behind one gateway.
//
//	listener  BOTH registrations declare a listen_addr. A registration that
//	          declares no listener is not a second uplink of the host: it is
//	          the host's own link (a forwarder/mirror link, P30-01/P30-11),
//	          which the topology folds into the server node it belongs to.
//	          Refusing it would break the two-role deployment this tree
//	          depends on — a dialling server that forwards a client upstream
//	          while its own peer link is up — so it is exempt, and the
//	          exemption is symmetric: whoever arrives second, the pair
//	          {listener, no listener} is ONE uplink, not two.
//
// Two registrations that both own a listener on one declared host is the shape
// that was measured four times over: two ports on one box, each its own
// registration. The first one wins (it is already serving); every later one is
// refused and told why, in its own log, by name.
//
// Refusal, not collapse, is deliberate. Collapsing means displacing a live link
// every time a duplicate process starts or a container restarts, so the two
// processes would take turns evicting each other — the health of the survivor
// would depend on the other one's restart cadence. A duplicate cannot be made
// correct by reconnecting (the host is the same host on every attempt), which
// is why the code carries the FORWARD_ family prefix: the relay classifies it
// terminal (relay/refusal.go), logs it as `upstream refused registration: …`
// and stops retrying, and the server-side peer backend files it as
// `refusal_code`/`refusal_reason` in state `auth-rejected` (peers.go §4).
//
// Scope, stated: this gates ADMISSION. A server that is already holding four
// registrations at upgrade time is not retroactively pruned — the next dial of
// each duplicate is what refuses, so the set converges to one as the duplicates
// reconnect, without this code ever closing a socket somebody else owns.

import (
	"fmt"
	"sort"
	"strings"
)

// RefusalDuplicateHostUplink names the refusal: the host already holds one
// live server-to-server uplink. Distinct from RefusalPolicyDenied so an
// operator (and the dialling server's log) can tell "the fleet says no" from
// "this host is already here".
const RefusalDuplicateHostUplink = "FORWARD_DUPLICATE_HOST_UPLINK"

// uplinkCollisionFor returns the LIVE registration that already holds the
// uplink this one asks for, or nil when the newcomer is free to register.
//
// Caller contract: relayID and meta are the arriving registration's own id and
// decoded metadata; meta may be nil (a producer too old to send any). The
// return value is read-only — the caller composes the reason and refuses; it
// must not mutate the incumbent.
//
// It takes relayMu for the walk and releases it before returning (P15-12: no
// other lock is taken here, and channelsMu is never touched). Several
// incumbents is a state only an upgrade can produce (a server already holding
// duplicates); the walk is ordered by id so the reason names the same survivor
// on every attempt instead of whichever the map yielded first.
func (s *Server) uplinkCollisionFor(relayID string, meta *relayMetadata) *relaySession {
	if meta == nil {
		return nil
	}
	host := strings.TrimSpace(meta.HostID)
	listen := strings.TrimSpace(meta.ListenAddr)
	// No host claim (an older relay) or no listener of its own (the host's own
	// link): neither is a second uplink. See the file header.
	if host == "" || listen == "" {
		return nil
	}

	s.relayMu.RLock()
	ids := make([]string, 0, len(s.relays))
	for id := range s.relays {
		if id != relayID {
			ids = append(ids, id)
		}
	}
	sort.Strings(ids)
	for _, id := range ids {
		rs := s.relays[id]
		if rs == nil || rs.metadata == nil {
			continue
		}
		// P31-168G: a link that is already tearing down is not a live uplink.
		// P22-02 keeps it in the map until its down record is written, so map
		// presence alone answered "live" for the length of a store write — and
		// the refusal below is terminal for the dialler (relay/refusal.go), so
		// a host that redialled in that window would be refused its own name
		// for good instead of being told its old socket is gone.
		if rs.isDown() {
			continue
		}
		if strings.TrimSpace(rs.metadata.HostID) != host {
			continue
		}
		// The incumbent's own listener is what makes it a real uplink of the
		// host rather than one of its servers' outbound links.
		if strings.TrimSpace(rs.metadata.ListenAddr) == "" {
			continue
		}
		s.relayMu.RUnlock()
		return rs
	}
	s.relayMu.RUnlock()
	return nil
}

// refuseDuplicateHostUplink answers the arriving registration nil when it is
// admissible, or the typed refusal to send it when the host already holds one
// uplink. The reason names the registration that won, its listener, and the
// machine id both sides agree on — the second dialling server must be able to
// read WHICH registration survived out of its own log, not merely learn that it
// was refused (A2).
func (s *Server) refuseDuplicateHostUplink(relayID string, meta *relayMetadata) error {
	inc := s.uplinkCollisionFor(relayID, meta)
	if inc == nil {
		return nil
	}
	host := strings.TrimSpace(meta.HostID)
	return &ForwardRefusalError{
		Code:    RefusalDuplicateHostUplink,
		AgentID: relayID,
		Reason: fmt.Sprintf("one uplink per host: host_id %q already holds the live uplink %q (listen %q, up since %s); this registration as %q (listen %q) is refused — stop the duplicate uplink, or declare a distinct host_id for it",
			host, inc.relayID, strings.TrimSpace(inc.metadata.ListenAddr), inc.startedAt, relayID, strings.TrimSpace(meta.ListenAddr)),
	}
}
