package server

// P31-22 — the route header is RECEIVED, RECORDED and INERT.
//
// The claim is forgeable by construction (P31-03 §6.3): whoever can open a
// channel can name any agent inside it. The only acceptable behaviour for such
// a claim at this stage is to record it and consent to nothing, so these cells
// assert two things at once on every path:
//
//	recorded  the claim reaches the log line and GET /api/v1/topology
//	inert     registration, deny, routing and the registry are byte-for-byte
//	          what they are without a claim — including when it names a
//	          DIFFERENT agent, which is the hostile case
//
// The hostile cell is the guard: if the claim ever becomes an input to
// admission, deny, routing or identity, it goes red. It must not be "fixed" by
// changing the assertion.

import (
	"bytes"
	"encoding/json"
	"log"
	"strings"
	"sync"
	"testing"

	"github.com/falke-ai-circuit/probe/internal/protocol"
	"github.com/gorilla/websocket"
)

// p3122OpenWithClaim sends channel_open carrying a route claim, then the
// agent_info registration — the two frames internal/relay sends in that order.
func p3122OpenWithClaim(t *testing.T, conn *websocket.Conn, magic byte, chanID uint32, relayID, name string, claim map[string]interface{}) {
	t.Helper()
	ctrl := map[string]interface{}{
		"type": "channel_open", "channel_id": chanID, "relay_id": relayID,
	}
	if claim != nil {
		ctrl["route"] = claim
	}
	open, _ := json.Marshal(ctrl)
	if err := conn.WriteMessage(websocket.BinaryMessage, p2104Frame(magic, 0, open)); err != nil {
		t.Fatalf("send channel_open %d: %v", chanID, err)
	}
	info, _ := json.Marshal(protocol.AgentInfo{Name: name, Version: "v-test", OS: "linux", Arch: "amd64"})
	env, _ := json.Marshal(protocol.Envelope{ID: "reg-1", Type: "agent_info", Result: info})
	if err := conn.WriteMessage(websocket.BinaryMessage, p2104Frame(magic, chanID, env)); err != nil {
		t.Fatalf("send agent_info %q: %v", name, err)
	}
}

// p3122RouteClaimOf returns the claim recorded on a live channel, or nil.
func p3122RouteClaimOf(srv *Server, relayID string, chanID uint32) *recordedRouteClaim {
	srv.relayMu.RLock()
	rs := srv.relays[relayID]
	srv.relayMu.RUnlock()
	if rs == nil {
		return nil
	}
	rs.channelsMu.RLock()
	vc := rs.channels[chanID]
	rs.channelsMu.RUnlock()
	if vc == nil {
		return nil
	}
	return routeClaimOf(rs, vc)
}

// p3122Child returns the topology child node for an agent id, or nil.
func p3122Child(t *testing.T, srv *Server, agentID string) map[string]interface{} {
	t.Helper()
	nodes, _ := p3001Topology(t, srv)
	for _, n := range nodes {
		// The wire decodes `children` as a JSON array, so it arrives as
		// []interface{} — casting to []map would panic. p3001ChildIDs walks it
		// the same way.
		raw, _ := n["children"].([]interface{})
		for _, c := range raw {
			cm, ok := c.(map[string]interface{})
			if !ok {
				continue
			}
			if cm["id"] == agentID {
				return cm
			}
		}
	}
	return nil
}

// ---------------------------------------------------------------------------
// (1) ACCEPTANCE 1+2: a normal claim is recorded and published, and changes
// nothing about the admitted id.
// ---------------------------------------------------------------------------

func TestP3122_ClaimIsRecordedAndPublished(t *testing.T) {
	srv, ts, cleanup := p2104Server(t)
	defer cleanup()

	const (
		relayID = "p3122-rec"
		bare    = "claiming-agent"
		chanID  = uint32(31)
	)
	conn := p3120RelayRegistration(t, ts, 0x71, relayID)
	defer conn.Close()

	claim := map[string]interface{}{
		"agent_id":  "relay/" + relayID + "/" + bare,
		"minter_id": relayID,
		"v":         1,
	}
	p3122OpenWithClaim(t, conn, 0x71, chanID, relayID, bare, claim)

	composed := relayIDPrefix + relayID + "/" + bare
	p2104Wait(t, "relayed registration", func() bool { return p2104RegistryHas(srv, composed) })

	got := p3122RouteClaimOf(srv, relayID, chanID)
	if got == nil {
		t.Fatalf("no claim recorded on channel %d — the header was dropped at the receiver", chanID)
	}
	if got.AgentID != composed || got.MinterID != relayID || got.V != 1 {
		t.Fatalf("recorded claim = %+v, want agent_id=%q minter_id=%q v=1", *got, composed, relayID)
	}

	// Published on the existing diagnostics surface.
	child := p3122Child(t, srv, composed)
	if child == nil {
		t.Fatalf("agent %s absent from GET /api/v1/topology", composed)
	}
	if child["claimed_agent_id"] != composed {
		t.Errorf("topology claimed_agent_id = %v, want %q", child["claimed_agent_id"], composed)
	}
	if child["claimed_minter_id"] != relayID {
		t.Errorf("topology claimed_minter_id = %v, want %q", child["claimed_minter_id"], relayID)
	}
	if child["id"] != composed {
		t.Errorf("topology node id = %v, want the server-built %q", child["id"], composed)
	}
	t.Logf("topology child: %v", child)
}

// TestP3122_NoClaimRendersAsBefore proves the additive wire: a peer too old to
// send `route` produces the same node it produced before this unit — no
// claimed_* keys at all, so an operator can tell "made no claim" from "claimed
// the admitted id".
func TestP3122_NoClaimRendersAsBefore(t *testing.T) {
	srv, ts, cleanup := p2104Server(t)
	defer cleanup()

	const (
		relayID = "p3122-legacy"
		bare    = "legacy-agent"
	)
	conn := p3120RelayRegistration(t, ts, 0x72, relayID)
	defer conn.Close()
	p3120OpenChannel(t, conn, 0x72, 32, bare)

	composed := relayIDPrefix + relayID + "/" + bare
	p2104Wait(t, "legacy relayed registration", func() bool { return p2104RegistryHas(srv, composed) })

	if got := p3122RouteClaimOf(srv, relayID, 32); got != nil {
		t.Fatalf("a pre-P31-22 channel recorded a claim: %+v", *got)
	}
	child := p3122Child(t, srv, composed)
	if child == nil {
		t.Fatalf("agent %s absent from topology", composed)
	}
	for _, k := range []string{"claimed_agent_id", "claimed_minter_id", "claimed_route_v"} {
		if _, present := child[k]; present {
			t.Fatalf("topology node carries %q for a peer that made no claim: %v", k, child)
		}
	}
}

// ---------------------------------------------------------------------------
// (2) ACCEPTANCE 2: THE HOSTILE CELL. A claim naming a DIFFERENT agent changes
// no outcome.
// ---------------------------------------------------------------------------

// TestP3122_HostileClaimChangesNoOutcome is the acceptance's centre. Three
// claims are presented on three channels of one link:
//
//	a) names an UNRELATED agent that the server would happily admit —
//	   the connection must still be admitted under its own composed id, and
//	   the impostor id must not exist;
//	b) names an agent on the DENY LIST — the channel must be admitted, because
//	   the deny question is asked with the name the client declared, not with
//	   the forged claim. If the claim were consulted, this channel would be
//	   refused and a peer could deny an innocent agent by claiming to be it;
//	c) the honest claim — the control, proving the two above differ only in
//	   the claim.
//
// If the header ever becomes an input, at least one of these three flips.
func TestP3122_HostileClaimChangesNoOutcome(t *testing.T) {
	srv, ts, cleanup := p2104Server(t)
	defer cleanup()

	const (
		relayID = "p3122-hostile"
		victim  = "p3122-victim"   // denied; the impostor target in (b)
		other   = "p3122-other"    // not denied; the impostor target in (a)
	)
	p3120Deny(t, srv, victim)

	conn := p3120RelayRegistration(t, ts, 0x73, relayID)
	defer conn.Close()

	// (a) hostile claim naming an unrelated agent.
	p3122OpenWithClaim(t, conn, 0x73, 41, relayID, "honest-a", map[string]interface{}{
		"agent_id": "relay/" + relayID + "/" + other, "minter_id": relayID, "v": 1,
	})
	// (b) hostile claim naming a DENIED agent.
	p3122OpenWithClaim(t, conn, 0x73, 42, relayID, "honest-b", map[string]interface{}{
		"agent_id": "relay/" + relayID + "/" + victim, "minter_id": relayID, "v": 1,
	})
	// (c) control: the honest claim.
	p3122OpenWithClaim(t, conn, 0x73, 43, relayID, "honest-c", map[string]interface{}{
		"agent_id": "relay/" + relayID + "/honest-c", "minter_id": relayID, "v": 1,
	})

	honestA := relayIDPrefix + relayID + "/honest-a"
	honestB := relayIDPrefix + relayID + "/honest-b"
	honestC := relayIDPrefix + relayID + "/honest-c"
	p2104Wait(t, "all three channels registered under their OWN ids", func() bool {
		return p2104RegistryHas(srv, honestA) && p2104RegistryHas(srv, honestB) && p2104RegistryHas(srv, honestC)
	})

	// The forged names never became identities.
	for _, forged := range []string{relayIDPrefix + relayID + "/" + other, relayIDPrefix + relayID + "/" + victim} {
		if p2104RegistryHas(srv, forged) {
			t.Fatalf("a claim CREATED the identity %s — the header is an input", forged)
		}
		if _, ok := srv.relayRouteFor(forged); ok {
			t.Fatalf("a claim created a ROUTE for %s — the header is an input", forged)
		}
	}

	// (b) is the sharpest one: the denied name did NOT get the channel refused.
	if !p3120AgentActive(srv, honestB) {
		t.Fatalf("channel 42 was not admitted: a claim naming a denied agent suppressed an innocent one — the deny list is being read through the claim")
	}

	// Routing is the admitted id's, not the claim's.
	for _, id := range []string{honestA, honestB, honestC} {
		route, ok := srv.relayRouteFor(id)
		if !ok {
			t.Fatalf("%s has no relay route — registration and routing disagree", id)
		}
		if route.AgentID != id {
			t.Fatalf("route for %s is keyed on %q", id, route.AgentID)
		}
	}

	// And the claims are still there to be read, which is the whole point: it
	// was recorded and it decided nothing.
	if c := p3122RouteClaimOf(srv, relayID, 41); c == nil || !strings.HasSuffix(c.AgentID, "/"+other) {
		t.Fatalf("the hostile claim on channel 41 was not recorded: %+v", c)
	}
	if c := p3122RouteClaimOf(srv, relayID, 42); c == nil || !strings.HasSuffix(c.AgentID, "/"+victim) {
		t.Fatalf("the hostile claim on channel 42 was not recorded: %+v", c)
	}
}

// TestP3122_HostileClaimStillRefusedWhenClientItselfIsDenied is the negative
// half of (b): proving the claim decides nothing must not mean the deny list
// stopped working. A denied client is still refused BY NAME with the claim
// present and pointing somewhere innocent.
func TestP3122_HostileClaimStillRefusedWhenClientItselfIsDenied(t *testing.T) {
	srv, ts, cleanup := p2104Server(t)
	defer cleanup()

	const (
		relayID = "p3122-hostile2"
		bare    = "p3122-revoked"
	)
	p3120Deny(t, srv, bare)

	conn := p3120RelayRegistration(t, ts, 0x74, relayID)
	defer conn.Close()

	p3122OpenWithClaim(t, conn, 0x74, 51, relayID, bare, map[string]interface{}{
		"agent_id": "relay/" + relayID + "/totally-innocent", "minter_id": relayID, "v": 1,
	})

	ctrl := p2104ReadControl(t, conn)
	if ctrl["code"] != RefusalAgentRevoked {
		t.Fatalf("refusal code = %v, want %s — a clean claim must not launder a revoked client", ctrl["code"], RefusalAgentRevoked)
	}
	reason, _ := ctrl["reason"].(string)
	if !strings.Contains(reason, bare) {
		t.Fatalf("refusal reason %q does not name the revoked bare name %q", reason, bare)
	}
	t.Logf("revocation refusal with an innocent claim present: %s", reason)

	composed := relayIDPrefix + relayID + "/" + bare
	if p3120AgentActive(srv, composed) {
		t.Fatalf("revoked agent registered under %s", composed)
	}
	if p2104RegistryHas(srv, relayIDPrefix+relayID+"/totally-innocent") {
		t.Fatalf("the claimed id became an identity on a refused channel")
	}
}

// ---------------------------------------------------------------------------
// (3) ACCEPTANCE 3: the claim is readable by an operator — one log line at
// admission, quoted here.
// ---------------------------------------------------------------------------

// p3122LogBuf is a log sink safe to read while the server goroutines are still
// writing to it. bytes.Buffer is not: log.Printf fires from the relay read loop
// while the test calls String(), which -race reports as a data race on the
// buffer (measured at p3122_route_claim_inert_test.go:337).
type p3122LogBuf struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (l *p3122LogBuf) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.Write(p)
}

func (l *p3122LogBuf) String() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.String()
}

func TestP3122_ClaimIsLoggedAtAdmission(t *testing.T) {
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
		relayID = "p3122-log"
		bare    = "logged-agent"
	)
	conn := p3120RelayRegistration(t, ts, 0x75, relayID)
	defer conn.Close()
	p3122OpenWithClaim(t, conn, 0x75, 61, relayID, bare, map[string]interface{}{
		"agent_id": "relay/" + relayID + "/somebody-else", "minter_id": relayID, "v": 1,
	})

	composed := relayIDPrefix + relayID + "/" + bare
	p2104Wait(t, "registration", func() bool { return p2104RegistryHas(srv, composed) })

	var line string
	for _, l := range strings.Split(buf.String(), "\n") {
		if strings.Contains(l, "route claim") && strings.Contains(l, "logged-agent") {
			line = l
		}
	}
	if line == "" {
		t.Fatalf("no route-claim line at admission; log was:\n%s", buf.String())
	}
	// The line must carry BOTH the claim and the admitted id, and must say the
	// disagreement was ignored rather than resolved.
	for _, want := range []string{
		"relay/" + relayID + "/somebody-else",
		composed,
		"IGNORED",
	} {
		if !strings.Contains(line, want) {
			t.Fatalf("admission log line %q does not contain %q", line, want)
		}
	}
	t.Logf("operator-visible claim line: %s", line)
}

// ---------------------------------------------------------------------------
// (4) ACCEPTANCE 4: ordering. The claim is received AFTER the credential bind.
// ---------------------------------------------------------------------------

// TestP3122_ClaimIsOnlyReadableAfterTheCredentialBind proves the ordering claim
// in route_claim.go rather than asserting it.
//
// Two gates sit in front of the read loop that parses channel_open:
//
//	server_ws.go:157   the socket credential (HTTP gate, pre-upgrade)
//	relay_ws.go:347    bindRelayIdentity (per-link, post-upgrade)
//
// This cell drives the case that matters: a peer that PASSES the HTTP gate (it
// presents the valid shared token, so the socket upgrades) but FAILS the bind
// because a per-node credential is already bound to its relay id. If the header
// were reachable before the bind, this peer's channel_open — and any claim on
// it — would be parsed. It must not be: nothing may become readable before the
// credential is settled, and no check may be moved to make it so (P31-04 B4).
func TestP3122_ClaimIsOnlyReadableAfterTheCredentialBind(t *testing.T) {
	srv, ts, cleanup := p2104Server(t)
	defer cleanup()

	const relayID = "p3122-order"
	// bindRelayIdentity's first-sight path only treats a presented value as
	// SHARED when it equals the server token; a distinct secret therefore
	// creates a PER-NODE record that a later different presentation fails.
	if _, err := srv.bindRelayIdentity(relayID, "p3122-per-node-secret", ""); err != nil {
		t.Fatalf("seed identity: %v", err)
	}

	// Present the valid shared token, then register under the per-node id:
	// HTTP gate PASSES, bind REFUSES.
	body := `{"type":"relay_register","relay_id":"` + relayID + `"}`
	conn, answer, code := p3121DialRegister(t, ts, "Bearer test-token", body)
	if conn != nil {
		defer conn.Close()
	}
	if code != 0 {
		t.Fatalf("socket credential was rejected at the HTTP gate (%d) — this cell needs a peer that reaches the bind", code)
	}
	if answer == nil {
		t.Fatalf("no control answer to the registration")
	}
	if answer["code"] != RefusalCredential {
		t.Fatalf("registration was NOT refused by the bind (answer=%v) — this cell cannot prove the ordering", answer)
	}
	t.Logf("credential refusal that precedes any claim read: %v", answer)

	// The refused peer got no session, so no channel map exists and no claim
	// can be stored: the header was never reachable.
	srv.relayMu.RLock()
	rs := srv.relays[relayID]
	srv.relayMu.RUnlock()
	if rs != nil {
		t.Fatalf("a bind-refused peer got a session (%s) — the read loop is reachable before the bind", relayID)
	}

	// And the same claim, presented by a peer that IS admitted, is readable —
	// proving the field is not simply dropped for everyone.
	okConn := p3120RelayRegistration(t, ts, 0x76, "p3122-order-ok")
	defer okConn.Close()
	p3122OpenWithClaim(t, okConn, 0x76, 62, "p3122-order-ok", "order-ok", map[string]interface{}{
		"agent_id": "relay/p3122-order-ok/order-ok", "minter_id": "p3122-order-ok", "v": 1,
	})
	composed := relayIDPrefix + "p3122-order-ok/order-ok"
	p2104Wait(t, "admitted peer registration", func() bool { return p2104RegistryHas(srv, composed) })
	if c := p3122RouteClaimOf(srv, "p3122-order-ok", 62); c == nil {
		t.Fatalf("an admitted peer's claim was not recorded — the header is not read even after the bind")
	}
}
