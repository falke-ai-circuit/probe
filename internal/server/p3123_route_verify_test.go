package server

// P31-23 — the route claim is COMPARED, under a posture that ships OFF.
//
// P31-22 proved the header was inert. These cells prove the other half of the
// contract without weakening that one:
//
//	default is off   no comparison runs, and the claim still decides nothing
//	warn             the comparison runs, the named code is recorded and
//	                 logged, the channel is ADMITTED
//	enforce          a mismatch REFUSES the channel with AGENT_ROUTE_ID_MISMATCH
//	namespace        a claim naming a namespace its minter does not own is a
//	                 mismatch EVEN WHEN the agent_id matches the admitted id
//	absence          a peer that sends no claim is not a mismatch
//
// The sharpest cell is TestP3123_NamespaceRuleWithoutAnIDMismatch: the id the
// peer declared IS the id this server built, so only the namespace rule can
// fire — if that cell ever goes green by refusing for the id instead, the
// namespace check has been silently dropped.

import (
	"encoding/json"
	"log"
	"strings"
	"testing"

	"github.com/falke-ai-circuit/probe/internal/protocol"
)

// p3123Claim builds the wire claim a relay would send for a bare name on a
// link. The relaying server composes relay/<link>/<name> (relay.go:73), which
// is the id this unit compares against.
func p3123Claim(relayID, name string) map[string]interface{} {
	return map[string]interface{}{
		"agent_id": relayIDPrefix + relayID + "/" + name, "minter_id": relayID, "v": 1,
	}
}

// ---------------------------------------------------------------------------
// (1) ACCEPTANCE 1: the default posture is OFF, and it stays off.
// ---------------------------------------------------------------------------

// TestP3123_DefaultPostureIsOff pins the shipped default. If this cell is ever
// changed to expect `enforce`, the release that introduced the mechanism has
// also flipped it — the exact shape §10 R2/R3 says must be two releases.
func TestP3123_DefaultPostureIsOff(t *testing.T) {
	if DefaultRouteVerify != RouteVerifyOff {
		t.Fatalf("DefaultRouteVerify = %q, want %q", DefaultRouteVerify, RouteVerifyOff)
	}
	srv, _, cleanup := p2104Server(t)
	defer cleanup()
	if got := srv.RouteVerifyPosture(); got != RouteVerifyOff {
		t.Fatalf("a server built without SetRouteVerify reports posture %q, want %q", got, RouteVerifyOff)
	}

	// An unknown value must be refused, never coerced to off: an operator who
	// typo'd an enforcement switch would otherwise believe it was active.
	if err := srv.SetRouteVerify("yolo"); err == nil {
		t.Fatalf("SetRouteVerify(\"yolo\") returned nil — a typo would silently mean off")
	}

	// The vocabulary parses case-insensitively and through the env/flag shape.
	for want, in := range map[string]string{
		"warn":    "warn",
		"enforce": "ENFORCE",
		"off":     "",
	} {
		if err := srv.SetRouteVerify(in); err != nil {
			t.Fatalf("SetRouteVerify(%q): %v", in, err)
		}
		if got := srv.RouteVerifyPosture(); got != want {
			t.Fatalf("SetRouteVerify(%q) -> posture %q, want %q", in, got, want)
		}
	}
	t.Logf("default=%s, vocabulary=off|warn|enforce, unknown rejected", DefaultRouteVerify)
}

// ---------------------------------------------------------------------------
// (2) ACCEPTANCE 1 (the mechanism): OFF performs no comparison at all.
// ---------------------------------------------------------------------------

// TestP3123_OffComparesNothing is the proof that `off` is really off, at the
// level below P3122's inert cells: a claim that WOULD be a mismatch under warn
// is admitted, records no verdict, and emits no mismatch line.
func TestP3123_OffComparesNothing(t *testing.T) {
	var buf p3122LogBuf
	prev := log.Writer()
	prevFlags := log.Flags()
	log.SetOutput(&buf)
	log.SetFlags(0)
	defer func() {
		log.SetOutput(prev)
		log.SetFlags(prevFlags)
	}()

	srv, ts, cleanup := p2104Server(t)
	defer cleanup()

	const (
		relayID = "p3123-off"
		bare    = "off-agent"
	)
	conn := p3120RelayRegistration(t, ts, 0x81, relayID)
	defer conn.Close()

	// Names a DIFFERENT agent, with an id the server would never build.
	p3122OpenWithClaim(t, conn, 0x81, 71, relayID, bare, map[string]interface{}{
		"agent_id": relayIDPrefix + relayID + "/somebody-else", "minter_id": relayID, "v": 1,
	})

	composed := relayIDPrefix + relayID + "/" + bare
	p2104Wait(t, "admission under the default posture", func() bool { return p2104RegistryHas(srv, composed) })

	claim := p3122RouteClaimOf(srv, relayID, 71)
	if claim == nil {
		t.Fatalf("the claim was not recorded under off — P31-22's record is gone")
	}
	if claim.Verified {
		t.Fatalf("off COMPARED the claim (Verified=true) — off must not run the check: %+v", *claim)
	}
	if claim.Mismatch != "" || claim.Posture != "" {
		t.Fatalf("off wrote a verdict onto the record: %+v", *claim)
	}
	if got := buf.String(); strings.Contains(got, RefusalAgentRouteIDMismatch) {
		t.Fatalf("off emitted %s — the comparison ran:\n%s", RefusalAgentRouteIDMismatch, got)
	}
	// P31-22's own line still fires, saying the disagreement was ignored.
	var line string
	for _, l := range strings.Split(buf.String(), "\n") {
		if strings.Contains(l, "route claim") && strings.Contains(l, bare) {
			line = l
		}
	}
	if !strings.Contains(line, "IGNORED") {
		t.Fatalf("P31-22's admission line changed under off: %q", line)
	}
	t.Logf("off: admitted %s, record Verified=false, no named code; P31-22 line intact", composed)
}

// ---------------------------------------------------------------------------
// (3) ACCEPTANCE 2: ENFORCE refuses a mismatch with the named code.
// ---------------------------------------------------------------------------

// TestP3123_EnforceRefusesClaimedAgentItDoesNotOwn is the acceptance's centre:
// a peer claiming an agent it does not own is refused by name, and nothing it
// claimed becomes live.
func TestP3123_EnforceRefusesClaimedAgentItDoesNotOwn(t *testing.T) {
	srv, ts, cleanup := p2104Server(t)
	defer cleanup()
	if err := srv.SetRouteVerify(RouteVerifyEnforce); err != nil {
		t.Fatalf("set posture: %v", err)
	}

	const (
		relayID  = "p3123-enforce"
		bare     = "honest-name"
		impostor = "impostor-agent"
	)
	conn := p3120RelayRegistration(t, ts, 0x82, relayID)
	defer conn.Close()

	p3122OpenWithClaim(t, conn, 0x82, 72, relayID, bare, map[string]interface{}{
		"agent_id": relayIDPrefix + relayID + "/" + impostor, "minter_id": relayID, "v": 1,
	})

	ctrl := p2104ReadControl(t, conn)
	if ctrl["code"] != RefusalAgentRouteIDMismatch {
		t.Fatalf("refusal code = %v, want %s", ctrl["code"], RefusalAgentRouteIDMismatch)
	}
	reason, _ := ctrl["reason"].(string)
	composed := relayIDPrefix + relayID + "/" + bare
	forged := relayIDPrefix + relayID + "/" + impostor
	if !strings.Contains(reason, impostor) {
		t.Errorf("refusal reason %q does not name the claimed id %q", reason, forged)
	}
	if !strings.Contains(reason, composed) {
		t.Errorf("refusal reason %q does not name the admitted id %q", reason, composed)
	}

	// Nothing became live: no identity, no route, no channel record.
	if p2104RegistryHas(srv, composed) {
		t.Fatalf("the refused channel registered %s", composed)
	}
	if p2104RegistryHas(srv, forged) {
		t.Fatalf("the claimed id %s became an identity", forged)
	}
	if _, ok := srv.relayRouteFor(composed); ok {
		t.Fatalf("the refused channel left a route for %s", composed)
	}
	if c := p3122RouteClaimOf(srv, relayID, 72); c != nil {
		t.Fatalf("the refused channel is still in the session channel map: %+v", *c)
	}
	t.Logf("enforce refused channel 72: %s — %s", ctrl["code"], reason)
}

// ---------------------------------------------------------------------------
// (4) ACCEPTANCE 3: WARN admits AND records.
// ---------------------------------------------------------------------------

// TestP3123_WarnAdmitsAndRecordsMismatch proves the observation rung: the
// channel is served, and the disagreement is visible in the record, the log and
// the topology surface — which is what makes `enforce` a decision an operator
// can take with evidence instead of a leap.
func TestP3123_WarnAdmitsAndRecordsMismatch(t *testing.T) {
	var buf p3122LogBuf
	prev := log.Writer()
	prevFlags := log.Flags()
	log.SetOutput(&buf)
	log.SetFlags(0)
	defer func() {
		log.SetOutput(prev)
		log.SetFlags(prevFlags)
	}()

	srv, ts, cleanup := p2104Server(t)
	defer cleanup()
	if err := srv.SetRouteVerify(RouteVerifyWarn); err != nil {
		t.Fatalf("set posture: %v", err)
	}

	const (
		relayID = "p3123-warn"
		bare    = "warned-agent"
	)
	conn := p3120RelayRegistration(t, ts, 0x83, relayID)
	defer conn.Close()

	p3122OpenWithClaim(t, conn, 0x83, 73, relayID, bare, map[string]interface{}{
		"agent_id": relayIDPrefix + relayID + "/somebody-else", "minter_id": relayID, "v": 1,
	})

	composed := relayIDPrefix + relayID + "/" + bare
	// ADMITTED — the half warn must not change.
	p2104Wait(t, "admission under warn", func() bool { return p2104RegistryHas(srv, composed) })

	// RECORDED — the half warn exists for.
	claim := p3122RouteClaimOf(srv, relayID, 73)
	if claim == nil || !claim.Verified {
		t.Fatalf("warn did not record a verdict: %+v", claim)
	}
	if claim.Mismatch != RefusalAgentRouteIDMismatch {
		t.Fatalf("warn recorded mismatch %q, want %q", claim.Mismatch, RefusalAgentRouteIDMismatch)
	}
	if claim.Posture != RouteVerifyWarn {
		t.Fatalf("record carries posture %q, want %q", claim.Posture, RouteVerifyWarn)
	}
	if claim.MismatchReason == "" {
		t.Fatalf("warn recorded the code with no reason: %+v", *claim)
	}

	// LOGGED — one named line, and it says it admitted.
	var line string
	for _, l := range strings.Split(buf.String(), "\n") {
		if strings.Contains(l, RefusalAgentRouteIDMismatch) && strings.Contains(l, bare) {
			line = l
		}
	}
	if line == "" {
		t.Fatalf("warn emitted no %s line; log was:\n%s", RefusalAgentRouteIDMismatch, buf.String())
	}
	if !strings.Contains(line, "admitted (warn posture)") {
		t.Fatalf("warn's line does not say the channel was admitted: %q", line)
	}

	// PUBLISHED — the operator's existing surface carries it.
	child := p3122Child(t, srv, composed)
	if child == nil {
		t.Fatalf("%s absent from topology under warn", composed)
	}
	if child["claimed_route_mismatch"] != RefusalAgentRouteIDMismatch {
		t.Errorf("topology claimed_route_mismatch = %v, want %q", child["claimed_route_mismatch"], RefusalAgentRouteIDMismatch)
	}
	if child["claimed_route_verified"] != true {
		t.Errorf("topology claimed_route_verified = %v, want true", child["claimed_route_verified"])
	}
	t.Logf("warn admitted %s and recorded: %s", composed, line)
}

// ---------------------------------------------------------------------------
// (5) ACCEPTANCE 4: the NAMESPACE rule, independent of the id check.
// ---------------------------------------------------------------------------

// TestP3123_NamespaceRuleWithoutAnIDMismatch is the cell that isolates the
// namespace rule. The claim's agent_id is EXACTLY the id this server built, so
// check (1) agrees; what disagrees is that the declared minter is not the peer
// this link authenticated as, and does not own the namespace the id names.
//
// Under enforce this must be refused. If a future refactor drops the namespace
// checks and keeps only the id comparison, this cell goes GREEN by admitting —
// and that is the failure it exists to catch.
func TestP3123_NamespaceRuleWithoutAnIDMismatch(t *testing.T) {
	srv, ts, cleanup := p2104Server(t)
	defer cleanup()
	if err := srv.SetRouteVerify(RouteVerifyEnforce); err != nil {
		t.Fatalf("set posture: %v", err)
	}

	const (
		relayID = "p3123-ns"
		bare    = "ns-agent"
		other   = "p3123-ns-other"
	)
	conn := p3120RelayRegistration(t, ts, 0x84, relayID)
	defer conn.Close()

	// agent_id == the admitted id (relay/<link>/<name>); minter_id is a
	// DIFFERENT server — it neither owns that namespace nor is this link.
	p3122OpenWithClaim(t, conn, 0x84, 74, relayID, bare, map[string]interface{}{
		"agent_id": relayIDPrefix + relayID + "/" + bare, "minter_id": other, "v": 1,
	})

	ctrl := p2104ReadControl(t, conn)
	if ctrl["code"] != RefusalAgentRouteIDMismatch {
		t.Fatalf("refusal code = %v, want %s — the namespace rule did not fire (the id matched, so only the namespace can refuse this)",
			ctrl["code"], RefusalAgentRouteIDMismatch)
	}
	reason, _ := ctrl["reason"].(string)
	if !strings.Contains(reason, other) || !strings.Contains(reason, relayID) {
		t.Fatalf("refusal reason %q does not name both the declared minter %q and the namespace %q", reason, other, relayID)
	}
	if p2104RegistryHas(srv, relayIDPrefix+relayID+"/"+bare) {
		t.Fatalf("a claim in a namespace its minter does not own was admitted")
	}
	t.Logf("namespace rule refused channel 74: %s", reason)
}

// TestP3123_HonestClaimPassesEnforce is the control: under enforce, a claim the
// server agrees with is admitted and records a clean verdict. Without it, the
// refusing cells could be passing because enforce refuses everything.
func TestP3123_HonestClaimPassesEnforce(t *testing.T) {
	srv, ts, cleanup := p2104Server(t)
	defer cleanup()
	if err := srv.SetRouteVerify(RouteVerifyEnforce); err != nil {
		t.Fatalf("set posture: %v", err)
	}

	const (
		relayID = "p3123-honest"
		bare    = "honest-agent"
	)
	conn := p3120RelayRegistration(t, ts, 0x85, relayID)
	defer conn.Close()
	p3122OpenWithClaim(t, conn, 0x85, 75, relayID, bare, p3123Claim(relayID, bare))

	composed := relayIDPrefix + relayID + "/" + bare
	p2104Wait(t, "honest claim admitted under enforce", func() bool { return p2104RegistryHas(srv, composed) })

	claim := p3122RouteClaimOf(srv, relayID, 75)
	if claim == nil || !claim.Verified || claim.Mismatch != "" {
		t.Fatalf("honest claim under enforce: %+v, want Verified with no mismatch", claim)
	}
	child := p3122Child(t, srv, composed)
	if child == nil {
		t.Fatalf("%s absent from topology", composed)
	}
	if _, present := child["claimed_route_mismatch"]; present {
		t.Fatalf("a matched claim published a mismatch key: %v", child)
	}
	t.Logf("honest claim admitted under enforce: %s (Verified, no mismatch)", composed)
}

// TestP3123_AbsentClaimIsNotAMismatch proves absence is tolerated under the
// strictest posture: a pre-P31-22 peer sends no route header and must keep
// working. Refusing it would brick every relay in the field on the release that
// turned enforcement on.
func TestP3123_AbsentClaimIsNotAMismatch(t *testing.T) {
	srv, ts, cleanup := p2104Server(t)
	defer cleanup()
	if err := srv.SetRouteVerify(RouteVerifyEnforce); err != nil {
		t.Fatalf("set posture: %v", err)
	}

	const (
		relayID = "p3123-legacy-enforce"
		bare    = "legacy-under-enforce"
	)
	conn := p3120RelayRegistration(t, ts, 0x86, relayID)
	defer conn.Close()
	p3120OpenChannel(t, conn, 0x86, 76, bare) // no `route` key at all

	composed := relayIDPrefix + relayID + "/" + bare
	p2104Wait(t, "claim-less peer admitted under enforce", func() bool { return p2104RegistryHas(srv, composed) })
	if claim := p3122RouteClaimOf(srv, relayID, 76); claim != nil {
		t.Fatalf("a claim-less channel recorded a claim: %+v", *claim)
	}
	t.Logf("no claim, posture=enforce: admitted %s (absence is not a mismatch)", composed)
}

// TestP3123_EnforceDoesNotWeakenTheNamelessRefusal proves the ordering: the
// name-shape refusal runs BEFORE the route check, so turning enforcement on
// cannot convert a named admission refusal into a route refusal — and cannot
// launder a nameless client past the deny list either.
func TestP3123_EnforceDoesNotWeakenTheNamelessRefusal(t *testing.T) {
	srv, ts, cleanup := p2104Server(t)
	defer cleanup()
	if err := srv.SetRouteVerify(RouteVerifyEnforce); err != nil {
		t.Fatalf("set posture: %v", err)
	}
	// Any revocation in force is what makes an empty name a refusal (P31-33).
	p3120Deny(t, srv, "some-other-client")

	const relayID = "p3123-nameless"
	conn := p3120RelayRegistration(t, ts, 0x87, relayID)
	defer conn.Close()

	p3122OpenWithClaim(t, conn, 0x87, 77, relayID, "", p3123Claim(relayID, "whatever"))
	ctrl := p2104ReadControl(t, conn)
	if ctrl["code"] != RefusalAgentNameShape {
		t.Fatalf("refusal code = %v, want %s — enforce changed the nameless refusal", ctrl["code"], RefusalAgentNameShape)
	}
	t.Logf("nameless refusal preserved under enforce: %v", ctrl["code"])
}

// ---------------------------------------------------------------------------
// (6) The refusal is classified, on the peer side, as terminal.
// ---------------------------------------------------------------------------

// TestP3123_RefusalCodeIsTerminalAndNamed proves the wire code is not a dead
// string: the agent's read loop only prints (and only treats as non-retryable)
// codes it recognises. Asserted here through the same classifier the agent and
// relay use, so the two ends cannot drift.
func TestP3123_RefusalCodeIsTerminalAndNamed(t *testing.T) {
	if !protocol.IsTerminalRefusalCode(RefusalAgentRouteIDMismatch) {
		t.Fatalf("%s is not classified terminal — a redial would retry a permanent statement",
			RefusalAgentRouteIDMismatch)
	}
	if protocol.IsForwardRefusalCode(RefusalAgentRouteIDMismatch) {
		t.Fatalf("%s must not join the FORWARD_ family: it is an identity refusal, not a capacity decision",
			RefusalAgentRouteIDMismatch)
	}
	remediation := protocol.RefusalRemediation(RefusalAgentRouteIDMismatch)
	if !strings.Contains(remediation, "namespace") {
		t.Fatalf("remediation for %s does not name the fix: %q", RefusalAgentRouteIDMismatch, remediation)
	}
	// The code on the wire is the design's spelling, byte for byte.
	if RefusalAgentRouteIDMismatch != "AGENT_ROUTE_ID_MISMATCH" {
		t.Fatalf("wire code = %q, want AGENT_ROUTE_ID_MISMATCH", RefusalAgentRouteIDMismatch)
	}
}

// p3123VerdictJSON is a tiny guard that the record's new fields are values, not
// a second wire shape: the topology surface is built from them and a rename
// would silently drop the operator's view.
func TestP3123_VerdictIsInTheRecordNotTheWire(t *testing.T) {
	rec := recordedRouteClaim{
		AgentID: "relay/x/y", MinterID: "x", V: 1,
		Verified: true, Posture: RouteVerifyWarn, Mismatch: RefusalAgentRouteIDMismatch,
	}
	blob, err := json.Marshal(rec)
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	// recordedRouteClaim is internal state; it must not carry json tags that
	// would turn it into a published shape by accident.
	if strings.Contains(string(blob), "claimed_route") {
		t.Fatalf("record tags leaked into a wire shape: %s", blob)
	}
	if !strings.Contains(string(blob), "Verified") {
		t.Fatalf("record lost its verdict fields: %s", blob)
	}
}
