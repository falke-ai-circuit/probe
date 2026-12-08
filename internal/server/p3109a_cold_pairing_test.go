package server

// P31-09A — the union deny must not depend on having OBSERVED the pairing.
//
// P31-09's union (identitySpellings, revoke_enforcement.go:154) answers from the
// MINT REGISTRY: it asks IDsOf(canonical) for the spellings recorded for this
// identity, and returns nil when the registry holds none. A revocation written
// against a composed id `relay/<link>/<name>` BEFORE that agent was ever
// admitted therefore has no bare candidate to be tested against, and the arrival
// is admitted. Measured at 226eb46, empty registry, deny list holding
// relay/p3109a-link/p3109a-cold:
//
//	denyDecision("relay/p3109a-link/p3109a-cold", "p3109a-cold") -> true   (exact hit)
//	denyDecision("",                                "p3109a-cold") -> false  (ADMITTED)
//	identitySpellings(composed, bare)                              -> []     (registry cold)
//
// The fix is the deny list's OWN STRUCTURE as a second source of bare
// candidates, scoped to the DIRECT arrival — the scope the design already gives
// a composed-id revocation (instance -> the same principal arriving bare, but
// never a sibling link: agent_identities.go:29-39).

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/falke-ai-circuit/probe/internal/protocol"
)

// p3109aColdServer is the precondition every cell in this file shares: a server
// whose mint registry has never seen the pairing. newV1TestServer has no store
// dir, so the registry is memory-only and empty — asserted, not assumed.
func p3109aColdServer(t *testing.T) (*Server, func()) {
	t.Helper()
	srv, cleanup := newV1TestServer(t)
	if agents, ids := srv.identities.Len(); agents != 0 || ids != 0 {
		t.Fatalf("PRECONDITION: mint registry is not cold (agents=%d ids=%d) — the cell would prove nothing", agents, ids)
	}
	return srv, cleanup
}

// TestP3109A_ColdComposedRevokeDeniesBareLookup is acceptance 1, at the deny
// answer. RED at 226eb46: the registry has never seen the pairing, so the union
// returns nil and the bare lookup is a literal miss.
func TestP3109A_ColdComposedRevokeDeniesBareLookup(t *testing.T) {
	srv, cleanup := p3109aColdServer(t)
	defer cleanup()

	const (
		bare    = "p3109a-cold"
		composed = relayIDPrefix + "p3109a-link/" + bare
	)

	// The operator revokes the composed id before the agent has ever arrived.
	p3120Deny(t, srv, composed)
	if agents, _ := srv.identities.Len(); agents != 0 {
		t.Fatalf("PRECONDITION: revoking %q populated the mint registry", composed)
	}
	if spells := srv.identitySpellings(composed, bare); len(spells) != 0 {
		t.Fatalf("PRECONDITION: union already answers %v for a cold pairing — the hole is not the one being fixed", spells)
	}

	if denied := srv.denyDecision("", bare); !denied {
		t.Fatalf("denyDecision(%q, %q) = ADMITTED with an empty mint registry while %q is on the deny list — "+
			"a revocation recorded BEFORE first admission must deny the bare arrival", "", bare, composed)
	}
	// The cold entry must ALSO still deny the instance it names (exact hit), and
	// must not have become a bare-name revocation in the process: a DIFFERENT
	// name is still admitted.
	if denied := srv.denyDecision(composed, bare); !denied {
		t.Fatalf("denyDecision(%q, %q) = admitted for the revoked instance itself", composed, bare)
	}
	if denied := srv.denyDecision("", "p3109a-innocent"); denied {
		t.Fatalf("denyDecision(%q, %q) = denied for an agent nobody revoked — the structural lookup over-matched",
			"", "p3109a-innocent")
	}
}

// TestP3109A_ColdComposedRevokeDeniesFirstAdmission is acceptance 1 on the
// WIRE: the cold revocation must refuse the agent when it first arrives, not
// only answer a lookup operator surfaces ask. RED at 226eb46: the direct
// arrival registers under its bare name.
func TestP3109A_ColdComposedRevokeDeniesFirstAdmission(t *testing.T) {
	srv, ts, cleanup := p2104Server(t)
	defer cleanup()

	const (
		bare     = "p3109a-first"
		composed = relayIDPrefix + "p3109a-linkA/" + bare
	)
	p3120Deny(t, srv, composed)
	if agents, _ := srv.identities.Len(); agents != 0 {
		t.Fatalf("PRECONDITION: revoking %q populated the mint registry", composed)
	}

	conn := p2104DialAgent(t, ts, bare)
	defer conn.Close()

	// P31-122: the refusal is now DELIVERED, not silent (the silence was only
	// consistent while the relay leg was mute too; see
	// TestP3120_DirectRevokedAgentStillRefused for the contract change). The
	// proof this cell needs is unchanged in substance — the arrival is refused
	// AND the socket dies — so it reads one frame and requires it to be the
	// named refusal before the close. A CONTROL arrival on the same server
	// proves the negative is a refusal and not a server that stopped admitting:
	// it registers while `bare` does not.
	conn.SetReadDeadline(time.Now().Add(2 * time.Second))
	_, data, err := conn.ReadMessage()
	conn.SetReadDeadline(time.Time{})
	if err != nil {
		t.Fatalf("the refused arrival %q was closed WITHOUT a refusal (%v) — a revoked agent must be told why, "+
			"on this leg as on the relayed one", bare, err)
	}
	var denied protocol.Envelope
	if jerr := json.Unmarshal(data, &denied); jerr != nil || denied.Error == nil || denied.Error.Code != RefusalAgentRevoked {
		t.Fatalf("the refused arrival %q was answered with something other than %s: %v (%q)",
			bare, RefusalAgentRevoked, jerr, data)
	}
	// Terminal: told, then closed.
	conn.SetReadDeadline(time.Now().Add(2 * time.Second))
	_, _, cerr := conn.ReadMessage()
	conn.SetReadDeadline(time.Time{})
	if cerr == nil {
		t.Fatalf("the refused arrival %q was told but its socket stayed open", bare)
	}
	time.Sleep(400 * time.Millisecond)
	if p2104RegistryHas(srv, bare) {
		t.Fatalf("agent %q registered on the direct transport on its FIRST admission while its composed id %q "+
			"was already revoked — the deny was conditional on an observed pairing", bare, composed)
	}
	ctl := p2104DialAgent(t, ts, "p3109a-first-control")
	defer ctl.Close()
	p2104Wait(t, "the control agent to register after the refused arrival", func() bool {
		return p2104RegistryHas(srv, "p3109a-first-control")
	})
}

// TestP3109A_ObservedPairingStillDenies is acceptance 2 as a standing pin: the
// path P31-09 already shipped (pairing recorded at admission) keeps denying.
// GREEN at 226eb46 too — this is a non-regression cell, not a RED one.
func TestP3109A_ObservedPairingStillDenies(t *testing.T) {
	srv, cleanup := p3109aColdServer(t)
	defer cleanup()

	const (
		bare     = "p3109a-observed"
		composed = relayIDPrefix + "p3109a-linkB/" + bare
	)
	// The registry records the pairing the server itself builds at admission.
	if err := srv.identities.Record(bare, composed); err != nil {
		t.Fatalf("Record(%q, %q): %v", bare, composed, err)
	}
	p3120Deny(t, srv, composed)

	if denied := srv.denyDecision("", bare); !denied {
		t.Fatalf("denyDecision(%q, %q) = admitted for an OBSERVED pairing — P31-09 acceptance 2 regressed",
			"", bare)
	}
	if _, revoked := srv.agentDenyForChannel(composed, bare, "p3109a-linkB"); !revoked {
		t.Fatalf("agentDenyForChannel(%q, %q, %q) = admitted for the revoked instance itself",
			composed, bare, "p3109a-linkB")
	}
}

// TestP3109A_ColdComposedRevokeDoesNotCrossLinks is acceptance 3 with a COLD
// registry: structure alone must not carry a composed-id revocation to another
// relay link. The design (agent_identities.go:29-39, TestP3132_ComposedIdIsServerBuilt
// (b)) scopes a composed-id revocation to its instance plus the same principal
// arriving bare — never to a sibling link.
func TestP3109A_ColdComposedRevokeDoesNotCrossLinks(t *testing.T) {
	srv, ts, cleanup := p2104Server(t)
	defer cleanup()

	const (
		name     = "p3109a-twin"
		linkA    = "p3109a-twinA"
		linkB    = "p3109a-twinB"
	)
	composedA := relayIDPrefix + linkA + "/" + name
	composedB := relayIDPrefix + linkB + "/" + name

	// Cold: NOBODY has been admitted. The only information about the pairing is
	// the deny list entry's own structure.
	p3120Deny(t, srv, composedA)
	if agents, _ := srv.identities.Len(); agents != 0 {
		t.Fatalf("PRECONDITION: mint registry is not cold")
	}

	if denied := srv.denyDecision(composedB, name); denied {
		t.Fatalf("denyDecision(%q, %q) = DENIED on structure alone: a composed-id revocation crossed relay "+
			"links and would refuse a different machine advertising the same name (P31-32 contract)", composedB, name)
	}

	// On the wire: the same bare name on link B must register.
	connB := p3120RelayRegistration(t, ts, 0x7a, linkB)
	defer connB.Close()
	p3120OpenChannel(t, connB, 0x7a, 91, name)
	p2104Wait(t, "the same bare name on a different link to register with a cold registry", func() bool {
		return p2104RegistryHas(srv, composedB)
	})

	// ...while the SAME principal arriving bare is denied (the asymmetry the
	// design already states: instance-scoped, and the bare arrival is that
	// instance's principal).
	if denied := srv.denyDecision("", name); !denied {
		t.Fatalf("denyDecision(%q, %q) = admitted: a composed-id revocation must deny the same principal "+
			"arriving bare even when the pairing was never observed", "", name)
	}
}

// TestP3109A_StructuralLookupPreservesFailClosed pins acceptance 4 against the
// new lookup: an unnamed peer and a corrupt identity map still deny, and the
// structural source cannot turn either into an admission. The live cells are
// named so a reader can run them.
func TestP3109A_StructuralLookupPreservesFailClosed(t *testing.T) {
	// (a) empty bare denies, with a cold deny list holding a composed entry.
	srv, cleanup := p3109aColdServer(t)
	defer cleanup()
	p3120Deny(t, srv, relayIDPrefix+"p3109a-linkC/anything")
	if !srv.denyDecision("", "") {
		t.Fatal(`denyDecision("", "") = admitted; the nameless refusal (P31-33/P31-35) must not be weakened`)
	}
	if !srv.denyDecision(relayIDPrefix+"p3109a-linkC/anything", "") {
		t.Fatal("denyDecision with an empty bare name = admitted; fail-closed must not depend on composed")
	}

	// (b) a corrupt identity map denies everything — including an id the
	// structural lookup would have parsed.
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "agent_identities.json"), []byte("{ not json"), 0o600); err != nil {
		t.Fatalf("seed corrupt identity document: %v", err)
	}
	srv2, cleanup2 := p3004Server(t, dir)
	defer cleanup2()
	defer srv2.registry.Stop()
	if !srv2.identities.Compromised() {
		t.Fatal("PRECONDITION: registry did not mark itself compromised")
	}
	if !srv2.denyDecision("", "p3109a-anyone") {
		t.Fatal("denyDecision admitted an arrival while the identity map was unreadable — Compromised() must still deny")
	}
	// The live cells this guards, named so a reader can run them:
	//   TestP3135_NamelessDirectAgentIsRefused   (direct transport)
	//   TestP3133_NamelessAgentIsRefused         (relay transport)
	//   TestP3109_CompromisedRegistryFailsClosed (corrupt document)
	//   TestP3109_FailClosedUnnamedPreserved     (empty bare)
}
