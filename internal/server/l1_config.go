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
