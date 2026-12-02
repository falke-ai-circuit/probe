package server

// P31-12 — peer identity pins: the D14 "pinned-at-create" store for the L1 link,
// and the named key-change refusal that rides on it.
//
// WHERE THE PIN LIVES, AND WHY THERE. P31-03 §5.3 says the pin exists before the
// first dial — "when an operator creates a peer record, they paste B's
// identity_fp". The record that already exists for a configured peer is
// `servers.json` → `default_peers[...]`, and P31-08 already added the OBSERVED
// identity fields to `peerRecord`. This unit adds the pin to BOTH, in the two
// roles the design distinguishes and this tree keeps separate:
//
//	defaultPeerRecord.IdentityFP   operator intent — who we expect to reach.
//	                               Additive (omitempty), so an old binary still
//	                               reads the file and a record that never pinned
//	                               anything writes nothing.
//	peerRecord.IdentityFP etc.     observation — who we actually reached, plus
//	                               IdentityFPPrevious on a rotation (§8.2's
//	                               exact field name).
//
// §5.3's refusal is the one case §8.3 does not collapse ON THE LOCAL SURFACE: a
// changed pin is an operator-actionable fact, so `SecRefusal` on the peer record
// carries PEER_KEY_CHANGED and both fingerprints while the WIRE answers only
// PEER_ADMITTED_DENIED. Both halves are cells (TestP3112_*).

import (
	"log"
	"time"
)

// peerKeyChange is the fact a pin mismatch produces, as the record holds it.
type peerKeyChange struct {
	peerID   string
	previous string
	current  string
	at       string
}

// peerIdentityPin returns the pin in force for a peer, from the OBSERVED record
// first and the operator's configured record second. Observed-first is the
// honest order: a pin adopted at first contact is the one the fleet has been
// running under, and re-reading intent would make a config edit silently un-pin
// a live trust relationship.
func (s *Server) peerIdentityPin(peerID string) (string, bool) {
	if peerID == "" {
		return "", false
	}
	st := s.inventory()
	st.load()
	st.mu.Lock()
	defer st.mu.Unlock()
	if rec := st.doc.Peers[peerID]; rec != nil && rec.IdentityFP != "" {
		return rec.IdentityFP, true
	}
	if cfg := st.doc.DefaultPeers[peerID]; cfg != nil && cfg.IdentityFP != "" {
		return cfg.IdentityFP, true
	}
	return "", false
}

// pinPeerIdentity records the pin adopted at first sealed contact. It writes
// BOTH surfaces when they exist: the observed record always (that is the one the
// next handshake reads), and the configured record when this peer is operator-
// configured, so an operator reading `servers.json` sees the pin that is now in
// force rather than an empty intent field.
//
// It never overwrites a pin. A change goes through recordPeerKeyChange and an
// explicit operator re-pin, which is the whole point of §5.3.
func (s *Server) pinPeerIdentity(peerID, fp string) {
	if peerID == "" || fp == "" {
		return
	}
	now := time.Now().UTC().Format(time.RFC3339)
	st := s.inventory()
	st.load()
	st.mu.Lock()
	defer st.mu.Unlock()
	changed := false
	rec := st.doc.Peers[peerID]
	if rec == nil {
		// The pin is adopted at the HANDSHAKE, which runs before relay_register
		// is read (§5.1 step 0-4 then step 5), so on a first sealed contact
		// there is no record yet. Create the stub here rather than dropping the
		// pin: the alternative is worse in a way this unit measured — the pin
		// was written to a nil map entry, the registration then created the
		// record without it, and the peer came up UNPINNED while the log said
		// "pinned at first sealed contact".
		//
		// peerRegistered fills the rest (state, transports, admission) when the
		// registration lands, and inherits these fields when it does — see the
		// pin carry-over there.
		rec = &peerRecord{
			ID:        peerID,
			PeerID:    peerID,
			Name:      peerID,
			FirstSeen: now,
		}
		st.doc.Peers[peerID] = rec
	}
	if rec.IdentityFP == "" {
		rec.IdentityFP = fp
		rec.PinnedAt = now
		changed = true
	}
	if cfg := st.doc.DefaultPeers[peerID]; cfg != nil && cfg.IdentityFP == "" {
		cfg.IdentityFP = fp
		cfg.UpdatedAt = now
		changed = true
	}
	if changed {
		st.dirty = true
		st.writeLocked(true)
	}
}

// recordPeerKeyChange writes the REFUSAL FACT: the previous pin, the presented
// fingerprint, the local reason and the moment. §5.3: "log both fingerprints at
// the refusing side, expose identity_fp_previous in servers.json, and require an
// explicit operator re-pin. Never auto-accept."
//
// The observed record is the one that must carry it: a refused peer never
// reaches peerRegistered, so without this write the operator would see a peer
// that simply stopped connecting with no cause on any surface.
func (s *Server) recordPeerKeyChange(peerID, previous, current string) {
	if peerID == "" {
		return
	}
	now := time.Now().UTC().Format(time.RFC3339)
	st := s.inventory()
	st.load()
	st.mu.Lock()
	defer st.mu.Unlock()
	rec := st.doc.Peers[peerID]
	if rec == nil {
		// A refused peer may have no record at all (first contact under a pin
		// an operator configured ahead of time). Create one so the fact has
		// somewhere to live — it is the ONLY surface where the reason is
		// visible, since the wire deliberately says nothing.
		rec = &peerRecord{
			ID:        peerID,
			PeerID:    peerID,
			Name:      peerID,
			FirstSeen: now,
		}
		st.doc.Peers[peerID] = rec
	}
	rec.IdentityFPPrevious = previous
	rec.SecState = peerSecStatePlaintext
	rec.SecRefusal = RefusalPeerKeyChanged
	rec.LastSeen = now
	st.dirty = true
	st.writeLocked(true)
	log.Printf("[l1] recorded PEER_KEY_CHANGED for %s: previous=%s presented=%s", peerID, previous, current)
}

// clearPeerSecRefusal removes a stale key-change fact after an operator re-pin,
// so a peer that has been re-pinned does not keep reporting the old refusal.
func (s *Server) clearPeerSecRefusal(peerID string) {
	st := s.inventory()
	st.load()
	st.mu.Lock()
	defer st.mu.Unlock()
	rec := st.doc.Peers[peerID]
	if rec == nil {
		return
	}
	if rec.SecRefusal == "" && rec.IdentityFPPrevious == "" {
		return
	}
	rec.SecRefusal = ""
	rec.IdentityFPPrevious = ""
	st.dirty = true
	st.writeLocked(true)
}

// repinPeerIdentity is the explicit operator act §5.3 requires after a key
// change: it replaces the pin and clears the refusal. It is deliberately NOT
// reachable from the handshake path — nothing in this file calls it on a
// mismatch, because auto-accept would make the pin decorative.
func (s *Server) repinPeerIdentity(peerID, fp string) {
	if peerID == "" || fp == "" {
		return
	}
	now := time.Now().UTC().Format(time.RFC3339)
	st := s.inventory()
	st.load()
	st.mu.Lock()
	defer st.mu.Unlock()
	if rec := st.doc.Peers[peerID]; rec != nil {
		rec.IdentityFP = fp
		rec.IdentityFPPrevious = ""
		rec.SecRefusal = ""
		rec.PinnedAt = now
	}
	if cfg := st.doc.DefaultPeers[peerID]; cfg != nil {
		cfg.IdentityFP = fp
		cfg.UpdatedAt = now
	}
	st.dirty = true
	st.writeLocked(true)
}
