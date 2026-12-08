package server

// P31-09 — the mint registry, the canonical id, and the union deny lookup.
//
// The defect this unit closes (measured at 233b3a6, P31-04 B2b):
//   grep -rn "agent_identities" --include=*.go . | grep -v vendor | wc -l  -> 0
//
// Nothing recorded which ids belonged to which agent, so denyDecision answered
// for exactly the two strings its caller held. Two consequences, one cell each:
//
//   - a revocation written against a COMPOSED id did not deny the same agent
//     arriving BARE on the direct transport (TestP3109_ComposedRevokeDeniesBareArrival
//     is RED at 233b3a6: the bare lookup is a literal map hit and the composed
//     entry was never consulted on that path);
//   - the mapping did not survive a restart, so after a bounce the composed
//     spelling of a revoked agent was a string the next admission could never
//     present again (TestP3109_RegistrySurvivesRestart).
//
// The remaining cells are the negatives that keep the union from over-blocking:
// instance scope across relay links (the P31-32 contract), fail-closed on an
// unnamed peer, unchanged admission for an agent nobody revoked, and the
// memory-only limit asserted rather than implied.

import (
	"encoding/json"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/falke-ai-circuit/probe/internal/protocol"
	"github.com/gorilla/websocket"
)

// ---------------------------------------------------------------------------
// (1) ACCEPTANCE: a BARE-name revocation denies the agent when it reconnects
// under a freshly minted composed id on a different link.
// ---------------------------------------------------------------------------

// TestP3109_BareRevokeDeniesReconnectUnderFreshComposedID proves the reconnect,
// not just the lookup: the first session is live, the operator revokes the bare
// name through the real handler (which terminates that session), and the SAME
// agent then reconnects on a second link where the server mints a composed id
// it has never built before.
func TestP3109_BareRevokeDeniesReconnectUnderFreshComposedID(t *testing.T) {
	srv, ts, cleanup := p2104Server(t)
	defer cleanup()

	const bare = "p3109-reconnect"
	composedA := relayIDPrefix + "p3109-linkA/" + bare
	composedB := relayIDPrefix + "p3109-linkB/" + bare

	// First arrival: admitted, and the registry records the pairing the server
	// itself built.
	connA := p3120RelayRegistration(t, ts, 0x71, "p3109-linkA")
	defer connA.Close()
	p3120OpenChannel(t, connA, 0x71, 21, bare)
	p2104Wait(t, "first relayed registration", func() bool { return p2104RegistryHas(srv, composedA) })

	if got, ok := srv.identities.BareOf(composedA); !ok || got != bare {
		t.Fatalf("mint registry: BareOf(%q) = (%q, %v), want (%q, true) — the composed id the server "+
			"built is not recorded against the agent it was built for", composedA, got, ok, bare)
	}
	if ids := srv.identities.IDsOf(bare); len(ids) == 0 {
		t.Fatalf("mint registry holds no spellings for %q after an admission", bare)
	}

	// Operator revokes the BARE name through the real handler; the live
	// session must be terminated by that revoke (P31-F3), which is what makes
	// the next arrival a genuine RECONNECT rather than a second socket.
	rec := p3004Revoke(t, srv, bare)
	if rec.Code != 200 {
		t.Fatalf("revoke %q: status %d, body %s", bare, rec.Code, rec.Body.String())
	}
	p2104Wait(t, "the live relayed session to be dropped by the revoke", func() bool {
		return !p3120AgentActive(srv, composedA)
	})

	// Reconnect on a DIFFERENT link: relay/p3109-linkB/p3109-reconnect is minted
	// for this arrival and has never existed before.
	connB := p3120RelayRegistration(t, ts, 0x72, "p3109-linkB")
	defer connB.Close()
	p3120OpenChannel(t, connB, 0x72, 22, bare)

	ctrl := p2104ReadControl(t, connB)
	if ctrl["code"] != RefusalAgentRevoked {
		t.Fatalf("reconnect under a freshly minted composed id: code = %v, want %s — a bare-name "+
			"revocation must deny the agent on the id it had never built before", ctrl["code"], RefusalAgentRevoked)
	}
	if p3120AgentActive(srv, composedB) {
		t.Fatalf("revoked agent registered as %s after reconnecting", composedB)
	}
	reason, _ := ctrl["reason"].(string)
	if !containsAll(reason, bare) {
		t.Fatalf("refusal reason %q does not name the revoked identity %q", reason, bare)
	}
}

// ---------------------------------------------------------------------------
// (2) ACCEPTANCE: a revocation written against a COMPOSED id denies the same
// agent arriving BARE. RED at 233b3a6.
// ---------------------------------------------------------------------------

// TestP3109_ComposedRevokeDeniesBareArrival is the reverse direction. The
// composed id is one the server built for this agent (recorded at admission),
// the deny list holds THAT spelling only, and the agent returns on the direct
// transport under its bare name.
func TestP3109_ComposedRevokeDeniesBareArrival(t *testing.T) {
	srv, ts, cleanup := p2104Server(t)
	defer cleanup()

	const (
		bare    = "p3109-crossid"
		relayID = "p3109-linkC"
		chanID  = uint32(31)
	)
	composed := relayIDPrefix + relayID + "/" + bare

	conn := p3120RelayRegistration(t, ts, 0x73, relayID)
	defer conn.Close()
	p3120OpenChannel(t, conn, 0x73, chanID, bare)
	p2104Wait(t, "relayed registration before the revoke", func() bool { return p2104RegistryHas(srv, composed) })

	// The operator denies the relayed INSTANCE. The bare name is deliberately
	// NOT on the list: the cell proves the union, not a name hit.
	p3120Deny(t, srv, composed)
	if srv.IsAgentRevoked(bare) {
		t.Fatalf("PRECONDITION: bare name %q is itself on the deny list — the union is not being proved", bare)
	}

	// Same agent, direct transport, bare name. P31-122: the refusal is
	// delivered and then the socket closes (the silent close was the contract
	// this unit inverted — see TestP3120_DirectRevokedAgentStillRefused), so the
	// proof is the NAMED refusal, the close, and the absence of a registration.
	dconn := p2104DialAgent(t, ts, bare)
	defer dconn.Close()
	dconn.SetReadDeadline(time.Now().Add(2 * time.Second))
	_, ddata, err := dconn.ReadMessage()
	dconn.SetReadDeadline(time.Time{})
	if err != nil {
		t.Fatalf("direct arrival %q was closed WITHOUT a refusal after its composed spelling %q was "+
			"revoked (%v) — a revocation against the instance must deny, and TELL, the same agent arriving bare",
			bare, composed, err)
	}
	var denv protocol.Envelope
	if jerr := json.Unmarshal(ddata, &denv); jerr != nil || denv.Error == nil || denv.Error.Code != RefusalAgentRevoked {
		t.Fatalf("direct arrival %q after its composed spelling %q was revoked answered %q, want %s",
			bare, composed, string(ddata), RefusalAgentRevoked)
	}
	time.Sleep(100 * time.Millisecond) // let the arrival goroutine finish
	if p2104RegistryHas(srv, bare) {
		t.Fatalf("agent %q registered on the direct transport despite its composed id %q being revoked", bare, composed)
	}

	// And the deny answer itself, asked the way an operator surface would.
	if denied := srv.denyDecision("", bare); !denied {
		t.Fatalf("denyDecision(%q, %q) = admitted; the registry knows %q belongs to %q and it is revoked",
			"", bare, composed, bare)
	}
	if denied := srv.denyDecision(composed, bare); !denied {
		t.Fatalf("denyDecision(%q, %q) = admitted for the revoked instance itself", composed, bare)
	}
}

// ---------------------------------------------------------------------------
// (3) ACCEPTANCE: the registry's restart behaviour is stated AND pinned.
// It SURVIVES (durable), and the memory-only limit is asserted separately.
// ---------------------------------------------------------------------------

// TestP3109_RegistrySurvivesRestart writes the mapping, restarts the server
// over the same store directory, and proves the composed-id revocation still
// reaches the bare arrival. If the registry were memory-only this cell fails:
// the second server would have no idea relay/p3109-restart/p3109-keeper ever
// denoted the agent now arriving as p3109-keeper.
func TestP3109_RegistrySurvivesRestart(t *testing.T) {
	dir := t.TempDir()
	srv, cleanup := p3004Server(t, dir)

	const (
		bare    = "p3109-keeper"
		relayID = "p3109-restart"
		chanID  = uint32(41)
	)
	composed := relayIDPrefix + relayID + "/" + bare

	ts := httptest.NewServer(srv.mux)
	conn := p3120RelayRegistration(t, ts, 0x74, relayID)
	p3120OpenChannel(t, conn, 0x74, chanID, bare)
	p2104Wait(t, "relayed registration on the durable server", func() bool { return p2104RegistryHas(srv, composed) })
	conn.Close()
	ts.Close()

	// Deny the composed instance; the revocation is persisted (P30-04).
	p3120Deny(t, srv, composed)

	docPath := srv.agentIdentitiesPath()
	if docPath == "" {
		t.Fatal("agentIdentitiesPath() is empty on a server with a store dir — persistence is not wired")
	}
	raw, err := os.ReadFile(docPath)
	if err != nil {
		t.Fatalf("read %s: %v — the registry did not persist", docPath, err)
	}
	var doc agentIdentitiesDoc
	if err := json.Unmarshal(raw, &doc); err != nil {
		t.Fatalf("parse %s: %v", docPath, err)
	}
	if doc.Version != agentIdentitiesDocVersion {
		t.Fatalf("%s version = %d, want %d", docPath, doc.Version, agentIdentitiesDocVersion)
	}
	found := false
	for _, id := range doc.Agents[bare] {
		if id == composed {
			found = true
		}
	}
	if !found {
		t.Fatalf("%s does not name %q under %q: %v", docPath, composed, bare, doc.Agents)
	}
	info, err := os.Stat(docPath)
	if err != nil {
		t.Fatalf("stat %s: %v", docPath, err)
	}
	if perm := info.Mode().Perm(); perm != 0o600 {
		t.Fatalf("%s mode = %o, want 600 — an identity map is not public state", docPath, perm)
	}
	srv.registry.Stop()

	// THE RESTART: a second server over the same directory.
	srv2, cleanup2 := p3004Server(t, dir)
	defer cleanup2()
	defer srv2.registry.Stop()

	if got, ok := srv2.identities.BareOf(composed); !ok || got != bare {
		t.Fatalf("after restart BareOf(%q) = (%q, %v), want (%q, true) — the identity map did not "+
			"survive the bounce, so a composed-id revocation stops matching", composed, got, ok, bare)
	}
	if denied := srv2.denyDecision("", bare); !denied {
		t.Fatalf("after restart denyDecision(%q, %q) = admitted for an agent whose composed id %q is "+
			"revoked and was recorded before the bounce", "", bare, composed)
	}

	ts2 := httptest.NewServer(srv2.mux)
	defer ts2.Close()
	dconn := p2104DialAgent(t, ts2, bare)
	defer dconn.Close()
	// P31-122: the arrival is TOLD and then closed (the silent close was the
	// contract this unit inverted). A successful read is the refusal, not an
	// admission — the admission proof is the registry, asserted above and below.
	dconn.SetReadDeadline(time.Now().Add(2 * time.Second))
	_, rdata, rerr := dconn.ReadMessage()
	dconn.SetReadDeadline(time.Time{})
	if rerr != nil {
		t.Fatalf("after restart the direct arrival %q was CLOSED WITHOUT A REFUSAL despite the persisted "+
			"composed-id revocation %q (%v)", bare, composed, rerr)
	}
	var renv protocol.Envelope
	if jerr := json.Unmarshal(rdata, &renv); jerr != nil || renv.Error == nil || renv.Error.Code != RefusalAgentRevoked {
		t.Fatalf("after restart the direct arrival %q answered %q, want %s — the persisted composed-id "+
			"revocation %q must still name itself on the wire", bare, string(rdata), RefusalAgentRevoked, composed)
	}
	// Terminal: the refusal is not an invitation to stay connected.
	dconn.SetReadDeadline(time.Now().Add(2 * time.Second))
	_, _, cerr := dconn.ReadMessage()
	dconn.SetReadDeadline(time.Time{})
	if cerr == nil {
		t.Fatalf("after restart the refused arrival %q was told but kept an open socket", bare)
	}
	if p2104RegistryHas(srv2, bare) {
		t.Fatalf("after restart the refused arrival %q registered despite the persisted revocation %q", bare, composed)
	}
	cleanup()
}

// TestP3109_MemoryOnlyRegistryAssertsTheLimit pins the OTHER half of the
// restart story: a server with no store dir (a bare Server literal in a test, a
// dev run) keeps the mapping in memory only. The limit is asserted rather than
// implied — a second server over the same (nonexistent) configuration knows
// nothing, which is exactly why production must configure a store dir.
func TestP3109_MemoryOnlyRegistryAssertsTheLimit(t *testing.T) {
	srv, cleanup := newV1TestServer(t)
	defer cleanup()

	if p := srv.identities.identityPath(); p != "" {
		t.Fatalf("identityPath() = %q on a server with no store dir, want \"\" (memory-only mode)", p)
	}
	if err := srv.identities.Record("p3109-limit", "relay/p3109-linkD/p3109-limit"); err != nil {
		t.Fatalf("in-memory Record failed: %v", err)
	}
	if _, ok := srv.identities.BareOf("relay/p3109-linkD/p3109-limit"); !ok {
		t.Fatal("in-memory registry did not resolve the id it just recorded")
	}

	// The restart equivalent in memory-only mode: a second server shares
	// nothing. Asserted, not hoped for.
	srv2, cleanup2 := newV1TestServer(t)
	defer cleanup2()
	if bare, ok := srv2.identities.BareOf("relay/p3109-linkD/p3109-limit"); ok {
		t.Fatalf("memory-only registry leaked a mapping across servers (%q) — the documented limit is wrong", bare)
	}
}

// TestP3109_CompromisedRegistryFailsClosed pins the corrupt-document rule: an
// identity map that exists and cannot be read must never widen access.
func TestP3109_CompromisedRegistryFailsClosed(t *testing.T) {
	dir := t.TempDir()
	docPath := filepath.Join(dir, "agent_identities.json")
	if err := os.WriteFile(docPath, []byte("{ this is not json"), 0o600); err != nil {
		t.Fatalf("seed corrupt identity document: %v", err)
	}
	srv, cleanup := p3004Server(t, dir)
	defer cleanup()
	defer srv.registry.Stop()

	if !srv.identities.Compromised() {
		t.Fatal("registry did not mark itself compromised on a malformed document")
	}
	if srv.identitiesLoadErr == nil {
		t.Fatal("identitiesLoadErr is nil — Start/StartTLS would serve over an unreadable identity map")
	}
	if !srv.denyDecision("", "any-agent") {
		t.Fatal("denyDecision admitted an arrival while the identity map was unreadable — a broken map must fail closed")
	}
}

// ---------------------------------------------------------------------------
// (4) ACCEPTANCE: fail-closed on an unnamed peer is preserved.
// ---------------------------------------------------------------------------

// TestP3109_FailClosedUnnamedPreserved pins the branch P31-33/P31-35 depend on:
// a peer this server cannot name is refused, and the registry union does not
// turn "cannot name" into "not on the list".
func TestP3109_FailClosedUnnamedPreserved(t *testing.T) {
	srv, cleanup := newV1TestServer(t)
	defer cleanup()

	if !srv.denyDecision("", "") {
		t.Fatal(`denyDecision("", "") = admitted; an unnamed peer must be refused (P31-33/P31-35)`)
	}
	if !srv.denyDecision("relay/link-1/whatever", "") {
		t.Fatal("denyDecision with an empty bare name = admitted; the fail-closed branch must not depend on composed")
	}
	if bare, rev := srv.agentRevoked("", ""); !rev || bare != "" {
		t.Fatalf(`agentRevoked("", "") = (%q, %v), want ("", true)`, bare, rev)
	}
	// The two live cells this guards, named so a reader can run them:
	//   TestP3135_NamelessDirectAgentIsRefused   (direct transport)
	//   TestP3133_NamelessAgentIsRefused         (relay transport)
}

// ---------------------------------------------------------------------------
// (5) ACCEPTANCE: no enforcement flip — admission behaves as before.
// ---------------------------------------------------------------------------

// TestP3109_AdmissionUnchangedForUnrevokedAgents proves a populated identity
// map does not deny anybody on its own: an agent nobody revoked still registers
// on both transports, and the deny answer for it is false.
func TestP3109_AdmissionUnchangedForUnrevokedAgents(t *testing.T) {
	srv, ts, cleanup := p2104Server(t)
	defer cleanup()

	// A deny list that exists and holds somebody else: the negative control is
	// only meaningful when a revocation is genuinely in force.
	p3120Deny(t, srv, "p3109-somebody-else")

	const bare = "p3109-innocent"
	composed := relayIDPrefix + "p3109-linkE/" + bare

	conn := p3120RelayRegistration(t, ts, 0x75, "p3109-linkE")
	defer conn.Close()
	p3120OpenChannel(t, conn, 0x75, 51, bare)
	p2104Wait(t, "unrevoked relayed agent to register with the registry populated", func() bool {
		return p2104RegistryHas(srv, composed)
	})
	if denied := srv.denyDecision(composed, bare); denied {
		t.Fatalf("denyDecision(%q, %q) = denied for an agent nobody revoked", composed, bare)
	}

	dconn := p2104DialAgent(t, ts, bare)
	defer dconn.Close()
	p2104Wait(t, "unrevoked direct agent to register with the registry populated", func() bool {
		return p2104RegistryHas(srv, bare)
	})
	if denied := srv.denyDecision("", bare); denied {
		t.Fatalf("denyDecision(%q, %q) = denied for an agent nobody revoked", "", bare)
	}
}

// ---------------------------------------------------------------------------
// (6) NO OVER-BLOCKING: a composed-id revocation stays instance-scoped.
// ---------------------------------------------------------------------------

// TestP3109_ComposedRevokeDoesNotCrossLinks is the guard on the union's scope.
// P31-32 pins that an operator who revokes one relayed INSTANCE denies exactly
// that instance; extending the union across links would deny a different
// machine that merely advertises the same name. The union must therefore widen
// the BARE arrival (cell 2) and never the sibling link (this cell).
func TestP3109_ComposedRevokeDoesNotCrossLinks(t *testing.T) {
	srv, ts, cleanup := p2104Server(t)
	defer cleanup()

	const (
		name = "p3109-twin"
		linkA = "p3109-twinA"
		linkB = "p3109-twinB"
	)
	composedA := relayIDPrefix + linkA + "/" + name
	composedB := relayIDPrefix + linkB + "/" + name

	// Both instances are admitted FIRST, so the registry has recorded both
	// spellings — the union is exercised, not bypassed by an empty map.
	connA := p3120RelayRegistration(t, ts, 0x76, linkA)
	defer connA.Close()
	p3120OpenChannel(t, connA, 0x76, 61, name)
	connB := p3120RelayRegistration(t, ts, 0x77, linkB)
	defer connB.Close()
	p3120OpenChannel(t, connB, 0x77, 62, name)
	p2104Wait(t, "both instances registered", func() bool {
		return p2104RegistryHas(srv, composedA) && p2104RegistryHas(srv, composedB)
	})
	if ids := srv.identities.IDsOf(name); len(ids) < 2 {
		t.Fatalf("registry holds %v for %q; both composed spellings must be recorded before the scope "+
			"check can prove anything", ids, name)
	}

	// Deny the instance on link B only.
	p3120Deny(t, srv, composedB)
	if !srv.denyDecision(composedB, name) {
		t.Fatalf("denyDecision(%q, %q) = admitted for the revoked instance itself", composedB, name)
	}

	// The sibling LINK is a different instance and must stay admitted...
	if srv.denyDecision(composedA, name) {
		t.Fatalf("denyDecision(%q, %q) = denied: a composed-id revocation crossed relay links and would "+
			"refuse a different machine advertising the same name (P31-32 contract)", composedA, name)
	}
	// ...while the DIRECT arrival of the same identity is denied (cell 2's rule,
	// asserted here so the asymmetry is pinned in one place).
	if !srv.denyDecision("", name) {
		t.Fatalf("denyDecision(%q, %q) = admitted: the same agent arriving bare must be denied when one "+
			"of its composed instances is revoked", "", name)
	}
}

// keep the imports honest if the file is trimmed later.
var _ = strings.TrimSpace
var _ = websocket.TextMessage
var _ = protocol.AgentInfo{}
