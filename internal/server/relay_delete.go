package server

// P30-18 — DELETE for a relay row that is gone.
//
// Measured defect (probe-radxa v1.20.4, the same two rows P30-01 measured):
// `api_v1.go:542-543` registered GET /api/v1/relays and
// POST /api/v1/relays/{id}/rotate and nothing else, so
//
//	DELETE /api/v1/relays/radxa-relay   -> 404
//	DELETE /api/v1/servers/radxa-relay  -> 404
//
// and the two rows with connected=false could not be cleared without a full
// restart — which is not a fix either: a restart wipes the in-memory
// revocation list. The operator's only escape from a dead row cost a security
// property.
//
// The row is not one record. A relay an operator can see in the inventory is
// up to three separate truths, and a delete that clears one of them is the
// same defect in a smaller font:
//
//   - relayIdentities[id] (relay_identities.json) — the identity row GET
//     /api/v1/relays renders. Its in-memory relaySecrets[id] is the credential
//     list that /ws admission consults, so it is cleared with the row: a
//     deleted relay that still presents an accepted credential is a row the
//     operator deleted and the server kept honouring.
//   - servers.doc.Peers[id] (servers.json) — the peer record GET /api/v1/servers
//     renders as state=down once the socket is gone. This is the row that
//     survives a restart, so the delete is durable only if the document is
//     rewritten here.
//   - forwardPolicies rows keyed by the link — left behind they are orphaned
//     policy with no agent to apply to.
//
// Refusal honesty (P30-03 shape, deliberately not a second convention): a
// CONNECTED relay is refused 409 with a code and a sentence naming the relay,
// exactly as handleV1DeleteAgent refuses AGENT_CONNECTED. Silently dropping a
// live relay's row would leave the peer running with no row to name it, and
// its agents routing into a link the inventory no longer admits exists.
//
// Scope boundary: this deletes a row. It does not rotate, mint, or inspect a
// credential (P21-07), and it does not close a socket — a connected relay is
// refused, not disconnected.

import (
	"fmt"
	"log"
	"net/http"
	"strings"
)

// relayPolicyKeysFor returns the forward-policy keys that belong unambiguously
// to one deleted link: the link's own id and every relayed agent id it
// namespaced (`relay/<link>/<name>`).
//
// A BARE agent name is deliberately NOT a candidate. forwardPolicyFor falls
// back to the trailing name, so a key like "eas1" can serve an agent of that
// name on a DIFFERENT link; deleting it would silently change a live agent's
// policy to the default. The namespaced key is the only one that names this
// link by construction.
func relayPolicyKeysFor(policies map[string]string, relayID string) []string {
	prefix := "relay/" + relayID + "/"
	out := make([]string, 0, 4)
	for key := range policies {
		if key == relayID || strings.HasPrefix(key, prefix) {
			out = append(out, key)
		}
	}
	return out
}

// deleteRelayRows removes every record that makes one relay visible, and
// reports how many policy rows went with it.
//
// Caller has already refused a connected relay. Each store is written through
// its own lock and its own atomic writer — no new mechanism, no second
// document. Persistence failures are returned rather than swallowed: an
// answer that claims a row is gone while servers.json still carries it is the
// "succeeds now, returns on restart" defect P28-35 removed from the policy
// setter.
func (s *Server) deleteRelayRows(relayID string) (policiesRemoved int, found bool, err error) {
	// 1. The identity row, and the credential list bound to it.
	s.relayIdentityMu.Lock()
	if _, ok := s.relayIdentities[relayID]; ok {
		found = true
		delete(s.relayIdentities, relayID)
	}
	if _, ok := s.relaySecrets[relayID]; ok {
		delete(s.relaySecrets, relayID)
		found = true
	}
	s.persistRelayIdentitiesLocked()
	s.relayIdentityMu.Unlock()

	// 2. The peer record. Written with force: a delete is a state transition,
	// not a poll, and the coalescing floor must not defer the evidence. The
	// write happens only when the map actually changed — a 404 path must not
	// rewrite the document.
	//
	// P31-08: the map is keyed on the admitted peer id, so the record for a
	// LINK is found two ways — the id itself (the pre-P31-08 shape, and the
	// shape of a peer that declares no ServerID and falls back to its link id)
	// and any record whose LinkID is this link. The second is the ordinary case
	// now: an operator deletes a relay row by the link they see, and the record
	// that link produced is keyed by the peer id.
	st := s.inventory()
	st.load()
	st.mu.Lock()
	doomed := make([]string, 0, 2)
	if _, ok := st.doc.Peers[relayID]; ok {
		doomed = append(doomed, relayID)
	}
	for id, rec := range st.doc.Peers {
		if rec != nil && rec.LinkID == relayID && id != relayID {
			doomed = append(doomed, id)
		}
	}
	if len(doomed) > 0 {
		found = true
		for _, id := range doomed {
			delete(st.doc.Peers, id)
		}
		st.dirty = true
		st.writeLocked(true)
	}
	st.mu.Unlock()

	// 3. The link-counter record. It outlives a SESSION by design (a reconnect
	// inherits its counters) but must not outlive a ROW: GET /api/v1/chain
	// replays the last observed chain for every id still in that store, so a
	// record left behind renders a degraded chain for a relay the inventory no
	// longer admits exists. Measured red without this line.
	if s.linkStats.drop(relayID) {
		found = true
	}

	// 4. Orphaned policy rows for this link.
	keys := relayPolicyKeysFor(s.GetForwardPolicies(), relayID)
	if len(keys) > 0 {
		s.forwardMu.Lock()
		candidate := make(map[string]string, len(s.forwardPolicies))
		for id, pol := range s.forwardPolicies {
			candidate[id] = pol
		}
		for _, k := range keys {
			delete(candidate, k)
		}
		if path := s.forwardPoliciesPath(); path != "" {
			if werr := s.saveForwardPoliciesLocked(path, candidate); werr != nil {
				s.forwardMu.Unlock()
				return 0, found, fmt.Errorf("relay %s deleted, but its policy rows were NOT removed: %w", relayID, werr)
			}
		}
		s.forwardPolicies = candidate
		s.forwardMu.Unlock()
		policiesRemoved = len(keys)
	}

	return policiesRemoved, found, nil
}

// handleV1DeleteRelay answers DELETE /api/v1/relays/{id} and
// DELETE /api/v1/servers/{id}.
//
// 200: the row existed and is gone from both inventories, and its policy rows
// and credential binding went with it.
//
// 409: the relay holds a live session. Refused, not disconnected — the caller
// must disconnect it first, so the row never disappears under a running peer.
//
// 404: nothing by that id in either inventory.
func (s *Server) handleV1DeleteRelay(w http.ResponseWriter, r *http.Request) {
	relayID := r.PathValue("id")
	if _, ok := s.v1CheckAuth(w, r, "exec"); !ok {
		return
	}
	if relayID == "" {
		writeError(w, http.StatusBadRequest, "BAD_REQUEST", "relay id required")
		return
	}

	// A live session is the same refusal handleV1DeleteAgent makes for an
	// agent holding a transport: presence in the map means a socket exists,
	// whatever the record says.
	s.relayMu.RLock()
	sess := s.relays[relayID]
	s.relayMu.RUnlock()
	if sess != nil {
		writeError(w, http.StatusConflict, "RELAY_CONNECTED",
			fmt.Sprintf("relay %s is connected; disconnect it before deleting", relayID))
		return
	}

	policiesRemoved, found, err := s.deleteRelayRows(relayID)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "RELAY_DELETE_FAILED", err.Error())
		return
	}
	if !found {
		writeError(w, http.StatusNotFound, "RELAY_NOT_FOUND",
			fmt.Sprintf("relay %s not found in relays or servers", relayID))
		return
	}
	// P41-06: a server/relay decommission must also tear down this server's
	// forward-uplink wiring; otherwise the deleted peer record can be re-adopted
	// by an old link. RetireForwarder drops the live link without changing the
	// configured target (forward_policy.go:367).
	s.RetireForwarder()
	s.auditPeer(relayID, "relay.deleted", "", map[string]any{
		"policies_removed": policiesRemoved,
	})
	log.Printf("[server] relay row deleted id=%s policies_removed=%d", relayID, policiesRemoved)
	writeJSON(w, http.StatusOK, map[string]interface{}{
		"removed":          relayID,
		"policies_removed": policiesRemoved,
	})
}

// handleV1ServersIDNotFound answers every verb other than DELETE on
// /api/v1/servers/{id} with 404.
//
// P30-24: it exists because the DELETE route above is the only registration
// for that path shape, and a method-constrained registration makes Go's
// ServeMux answer the other verbs with 405 + Allow. The P22-02 contract reads
// that 405 as "a second endpoint lives here" — GET /api/v1/servers/summary must
// be indistinguishable from an unregistered path. This handler is registered
// method-agnostically on the same pattern, so it is the fall-through for
// non-DELETE verbs; the body is the same plain-text NotFound the mux writes for
// a path it has never heard of, deliberately not the v1 JSON envelope: an
// unknown path is not a v1 endpoint and must not look like one.
//
// Caller contract: registered by registerV1Routes only. DELETE never reaches it
// (the method-specific pattern is more specific and wins).
func handleV1ServersIDNotFound(w http.ResponseWriter, r *http.Request) {
	http.NotFound(w, r)
}
