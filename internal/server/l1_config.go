package server

// P31-12 — assembling the dialing side's L1 material from the peer record.
//
// One function, one rule: under the shipped default (--uplink-sec=allow-plaintext)
// this returns an EMPTY struct and the relay is built with no sealing material
// at all. Nothing is read from disk, no key file is opened, no pin is consulted,
// and the dial writes exactly the bytes v1.20.5 writes. A unit that claimed
// "the default is byte-identical" while loading a key on every dial would be
// right about the wire and wrong about the behaviour.
//
// Under `require` it resolves the four values §5.1 needs from the two records
// this tree already keeps — never from a new secret store:
//
//	identity   this server's K1 (P31-07's §3 path, beside servers.json)
//	from_id    servers.json → local.id (P31-07 F6: persisted, stable, unique)
//	to_id      the peer's id, which is the id the operator listed it by
//	to_pin     default_peers[...].identity_fp, else the observed pin

import (
	"log"
	"sort"
	"strings"

	"github.com/falke-ai-circuit/probe/internal/relay"
	"github.com/falke-ai-circuit/probe/internal/session"
)

// l1RelayConfig is the resolved L1 material for one dial.
type l1RelayConfig struct {
	UplinkSec string
	Identity  *session.Identity
	FromID    string
	ToID      string
	ToPin     string
	OnSealed  func(peerFP, transcript string)
}

// l1ConfigFor resolves the L1 material for a peer record. Errors are LOGGED and
// degrade to "no identity", which the relay then refuses by name under
// `require` — the honest failure. A missing K1 must not silently produce a
// plaintext dial on a server that asked for sealing.
func (pm *peerManager) l1ConfigFor(rec defaultPeerRecord) l1RelayConfig {
	srv := pm.srv
	if srv == nil || !srv.uplinkSecRequires() {
		// The default path: no posture, no material, no disk. This early return
		// IS the byte-identical guarantee.
		return l1RelayConfig{}
	}

	out := l1RelayConfig{
		UplinkSec: relay.UplinkSecRequire,
		ToID:      rec.ID,
	}
	if id := srv.ownServerID(); strings.TrimSpace(id) != "" {
		out.FromID = id
	}
	if pin, ok := srv.peerIdentityPin(rec.ID); ok {
		out.ToPin = pin
	}
	ident, err := srv.serverK1Identity()
	if err != nil {
		log.Printf("[l1] %s: cannot resolve this server's K1 identity: %v — the sealed dial will be refused by name", rec.ID, err)
		return out
	}
	out.Identity = &ident
	out.OnSealed = func(peerFP, transcript string) {
		srv.pinPeerIdentity(rec.ID, peerFP)
	}
	return out
}

// l1ForwardMaterial resolves the L1 material for THIS server's forward uplink
// (P31-40). It is the forwarder's twin of l1ConfigFor, and it exists because
// the forward link is a SECOND dialer: the peer backend dials a peer for its own
// reasons, the forward policy dials the upstream it carries clients into, and
// before this function only the first one could seal — so a server running
// --uplink-sec=require spoke plaintext on its own outbound leg while refusing
// plaintext on its inbound one. The flag was enforced on one side only.
//
// The rule is l1ConfigFor's, restated for the record shape the forwarder has:
//
//	allow-plaintext (default)  an EMPTY config, and the caller's early return is
//	                           the byte-identical guarantee: no identity is
//	                           loaded, no key file is opened, no pin is
//	                           consulted, no marker is sent.
//	require                    this server's K1, its own id as from_id, and the
//	                           peer id + pin resolved from the configured peer
//	                           whose Upstream is the address this link dials.
//
// WHY THE PEER IS FOUND BY UPSTREAM ADDRESS. The forward target is an address
// set by adoption (peers.go applyPeerUplink copies peer.Upstream into it), so
// the address is the only value the two paths share. A target with no matching
// peer record has no to_id to name, and the handshake refuses it by name rather
// than dialling with an empty to_id — the honest failure, and the same outcome
// the relay reports when its own record names no peer.
//
// Nothing here loads a key under the default: the posture check is first and it
// returns before any store is touched.
func (s *Server) l1ForwardMaterial() relay.L1DialerConfig {
	if s == nil || !s.uplinkSecRequires() {
		// The default path: no posture, no material, no disk. This early return
		// IS the byte-identical guarantee A2 asserts on the wire.
		return relay.L1DialerConfig{}
	}
	out := relay.L1DialerConfig{}
	if id := s.ownServerID(); strings.TrimSpace(id) != "" {
		out.FromID = id
	}
	if peerID, pin := s.forwardPeerIdentity(); peerID != "" {
		out.ToID = peerID
		out.ToPin = pin
	}
	ident, err := s.serverK1Identity()
	if err != nil {
		// P31-140F: the wording states the consequence that actually happens.
		// Before the fix the promise in this line was false — the forwarder
		// gated its handshake on the identity, so "refused by name" was a dial
		// that went out plaintext. The gate is the POSTURE now, this cfg's nil
		// identity reaches the handshake, and the handshake's first check is
		// the named refusal. Same sentence, now true.
		log.Printf("[l1] forward uplink: cannot resolve this server's K1 identity: %v — refusing the dial with PEER_SEC_REQUIRED rather than registering plaintext", err)
		return out
	}
	out.Identity = &ident
	return out
}

// forwardPeerIdentity names the peer this server's forward target points at,
// and the pin in force for it.
//
// The lookup is by ADDRESS because that is the only value the forward policy
// and the peer records share (adoption copies peer.Upstream into forwardURL).
// Both spellings are normalised through normalizeUpstreamURL, so a configured
// "host:7701" and a record's "ws://host:7701/ws" match — a raw string compare
// would answer "no peer" for a link that has one, and the handshake would then
// refuse a dial that could have sealed.
//
// An ambiguous answer (two enabled records naming one address) is NOT guessed
// at: it returns the first by id order, because both records name a peer this
// server has configured and either is a truthful to_id. A wrong to_id is
// refused by the listener, which is the check that exists for it.
func (s *Server) forwardPeerIdentity() (peerID, pin string) {
	target := normalizeUpstreamURL(s.forwardTargetNow())
	if target == "" {
		return "", ""
	}
	st := s.inventory()
	st.load()
	st.mu.Lock()
	ids := make([]string, 0, len(st.doc.DefaultPeers))
	for id, rec := range st.doc.DefaultPeers {
		if rec == nil || !rec.Enabled {
			continue
		}
		if normalizeUpstreamURL(rec.Upstream) != target {
			continue
		}
		ids = append(ids, id)
	}
	st.mu.Unlock()
	// Sorted for determinism: two records on one address must answer the same
	// way on every dial, or a link's to_id changes between reconnects.
	sort.Strings(ids)
	if len(ids) == 0 {
		return "", ""
	}
	p, _ := s.peerIdentityPin(ids[0])
	return ids[0], p
}

// forwardTargetNow reads the configured forward address under its own lock.
func (s *Server) forwardTargetNow() string {
	s.forwardMu.RLock()
	defer s.forwardMu.RUnlock()
	return s.forwardURL
}
