package server

// P31-42 — the asserting principal comes from the CREDENTIAL, not the frame.
//
// THE GAP. applyPeerRevocation took `origin` straight from the frame
// (revoke_propagation.go:577 at 59bb844, call sites :488 and :499, both passing
// head.Origin). `origin` is therefore a SELF-DECLARED STRING: a peer writes
// whatever it likes and the deny entry is attributed to that claim.
//
// THE FIX UNDER TEST. The principal is resolved from the ARRIVAL LINK's
// credential — relaySession.tokenFP, written at registration from the
// RelayIdentity bindRelayIdentity produced (relay_ws.go:417), which itself reads
// the Bearer credential the socket presented. The frame's origin is KEPT and
// still logged, as a claim. Both values are recorded together.
//
// WHAT THESE CELLS DO AND DO NOT PROVE.
//   - They prove the attribution follows the LINK, not the frame: the same
//     origin string sent over two links holding two different per-node
//     credentials is recorded under two different asserted_by values
//     (TestP3142_PrincipalFollowsCredentialNotFrame). That is falsifiable by
//     re-passing head.Origin as the principal — both links would then record
//     the same value and the discrimination assertion fails.
//   - They prove the change is inert for frames that carry no origin at all:
//     an origin-less frame that was applied before is still applied, and an
//     origin-less frame naming nobody is still refused, with the same counters
//     (TestP3142_OriginlessFrameBehavesAsBefore).
//   - They do NOT prove per-peer uniqueness. In the default deployment every
//     peer presents the shared fleet token, so bindRelayIdentity records scope
//     "shared" and verified=false and every link's tokenFP is the SAME value
//     (relay_identity.go:222). asserted_by then names the FLEET, not the node.
//     That is stated in the product docstring and repeated here so no reader of
//     these cells mistakes "from the credential" for "unique per peer".
//   - Nothing here asserts the frame's origin was VERIFIED. It is not, and no
//     code claims it is.

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/gorilla/websocket"
)

// p3142RegisterPeer registers a peer link to ts with a chosen credential and
// returns the live socket. It is p3111RegisterPeer with the credential lifted
// into a parameter, because the credential is the variable under test: the
// fingerprint the server binds is a function of exactly this string.
//
// The credential must already be in the server's relaySecrets or the /ws gate
// refuses the socket (isValidRelayCredential) — the caller seeds it, exactly as
// rotateRelayCredential leaves it.
func p3142RegisterPeer(t *testing.T, ts *httptest.Server, relayID, credential string) *websocket.Conn {
	t.Helper()
	wsURL := "ws" + strings.TrimPrefix(ts.URL, "http") + "/ws"
	conn, _, err := websocket.DefaultDialer.Dial(wsURL, http.Header{
		"Authorization": []string{"Bearer " + credential},
	})
	if err != nil {
		t.Fatalf("dial %s as %s: %v", wsURL, relayID, err)
	}
	reg, _ := json.Marshal(map[string]interface{}{
		"type":     "relay_register",
		"relay_id": relayID,
		"metadata": map[string]interface{}{
			"listen_addr": "127.0.0.1:0",
			"max_agents":  4,
			"host_id":     relayID + "-host",
		},
	})
	if err := conn.WriteMessage(websocket.BinaryMessage, makeRelayFrame(p3111PeerMagic, 0, reg)); err != nil {
		conn.Close()
		t.Fatalf("%s: send relay_register: %v", relayID, err)
	}
	conn.SetReadDeadline(time.Now().Add(3 * time.Second))
	if _, _, err := conn.ReadMessage(); err != nil {
		conn.Close()
		t.Fatalf("%s: no answer to relay_register: %v", relayID, err)
	}
	conn.SetReadDeadline(time.Time{})
	return conn
}

// p3142SeedCredential puts a per-node credential in force for one relay id, the
// state rotateRelayCredential leaves behind: the /ws gate accepts it through
// isValidRelayCredential, and bindRelayIdentity adopts it with scope per-node.
func p3142SeedCredential(srv *Server, relayID, credential string) {
	srv.relayIdentityMu.Lock()
	if srv.relaySecrets == nil {
		srv.relaySecrets = make(map[string][]string)
	}
	srv.relaySecrets[relayID] = []string{credential}
	srv.relayIdentityMu.Unlock()
}

// p3142SessionFP reads the fingerprint the arrival session actually carries —
// the value the product code resolves into asserted_by. Read from the session,
// not recomputed from the credential, so the cell fails if the session's field
// is not the thing being used.
func p3142SessionFP(t *testing.T, srv *Server, relayID string) string {
	t.Helper()
	srv.relayMu.RLock()
	rs := srv.relays[relayID]
	srv.relayMu.RUnlock()
	if rs == nil {
		t.Fatalf("no live session for %s", relayID)
	}
	return rs.tokenFP
}

// p3142Attribution returns the origin CLAIM and the asserted_by PRINCIPAL the
// apply path recorded for one agent name, read out of the line
// applyPeerRevocation writes. The deny set is a set of names with no
// attribution field (P31-42 does not widen the document — that is P31-43), so
// the log line IS the record of attribution on this path.
//
// The applied line's shape is `... applied: agent <name> (origin "<claim>")
// asserted_by="<fp>" — ...`. origin is parsed from the same position P31-45's
// cell reads (p3145OriginOf) so a change here would break that landed cell too.
func p3142Attribution(t *testing.T, logs *p3145Log, name string) (origin string, assertedBy string, ok bool) {
	t.Helper()
	marker := "peer revocation applied: agent " + name + " (origin "
	for _, line := range strings.Split(logs.text(), "\n") {
		i := strings.Index(line, marker)
		if i < 0 {
			continue
		}
		rest := line[i+len(marker):]
		j := strings.Index(rest, `)`)
		if j < 0 {
			continue
		}
		origin = strings.Trim(strings.TrimSpace(rest[:j]), `"`)
		after := rest[j:]
		const abMark = `asserted_by="`
		k := strings.Index(after, abMark)
		if k < 0 {
			return origin, "", false
		}
		tail := after[k+len(abMark):]
		e := strings.Index(tail, `"`)
		if e < 0 {
			return origin, "", false
		}
		return origin, tail[:e], true
	}
	return "", "", false
}

// TestP3142_PrincipalFollowsCredentialNotFrame is acceptance 1: a frame whose
// origin claims X, arriving on a link whose credential fingerprint is Y, is
// attributed to Y — and the discrimination is made by sending the SAME origin
// claim over a SECOND link holding a DIFFERENT credential and showing the
// recorded principal differs.
//
// Both values are quoted in the failure paths. The claim is never silently
// overwritten: it is still on the line.
//
// Falsification: pass head.Origin as the principal (the pre-fix behaviour) and
// both links record the same string, so `fpA != fpB` fails while the frame bytes
// (origin included) are identical. Nothing else in the cell moves.
func TestP3142_PrincipalFollowsCredentialNotFrame(t *testing.T) {
	srv, ts, cleanup := p2104Server(t)
	defer cleanup()

	const (
		linkA = "p3142-link-a"
		linkB = "p3142-link-b"
		credA = "p3142-per-node-credential-aaaa"
		credB = "p3142-per-node-credential-bbbb"
		// ONE claim, sent over both links. Two peers claiming the same origin
		// is exactly the shape a self-declared principal cannot distinguish.
		claim = "p3142-claimed-principal"
	)
	p3142SeedCredential(srv, linkA, credA)
	p3142SeedCredential(srv, linkB, credB)

	logs := &p3145Log{}
	prev := logOutputSwap(logs)
	defer prev()

	connA := p3142RegisterPeer(t, ts, linkA, credA)
	defer connA.Close()
	connB := p3142RegisterPeer(t, ts, linkB, credB)
	defer connB.Close()

	fpA := p3142SessionFP(t, srv, linkA)
	fpB := p3142SessionFP(t, srv, linkB)
	t.Logf("link %s session token_fp=%q (credential %q)", linkA, fpA, credA)
	t.Logf("link %s session token_fp=%q (credential %q)", linkB, fpB, credB)
	if fpA == "" || fpB == "" {
		t.Fatalf("a per-node link carries an EMPTY credential fingerprint (A=%q B=%q): the principal source has no value", fpA, fpB)
	}
	if fpA == fpB {
		t.Fatalf("two different per-node credentials produced the SAME fingerprint (%q) — the discrimination below would be vacuous", fpA)
	}
	if fpA == claim || fpB == claim {
		t.Fatalf("a fingerprint collides with the origin claim string %q — pick another claim", claim)
	}

	// Two frames, IDENTICAL origin claim, distinct ids so both applies land
	// (a second copy of one id is a no-op, which would test idempotency again).
	const idA, idB = "p3142-victim-a", "p3142-victim-b"
	p3111SendControl(t, connA, p3111RevocationPayload(idA, claim))
	p2108WaitFor(t, 5*time.Second, "the frame from link A to be applied", func() bool {
		return srv.IsAgentRevoked(idA)
	})
	p3111SendControl(t, connB, p3111RevocationPayload(idB, claim))
	p2108WaitFor(t, 5*time.Second, "the frame from link B to be applied", func() bool {
		return srv.IsAgentRevoked(idB)
	})

	originA, assertedA, okA := p3142Attribution(t, logs, idA)
	originB, assertedB, okB := p3142Attribution(t, logs, idB)
	if !okA || !okB {
		t.Fatalf("the apply lines do not carry both values (A ok=%v B ok=%v) — log excerpt:\n%s",
			okA, okB, p3145LinesWith(logs.text(), "peer revocation"))
	}
	t.Logf("frame from link A: origin claim=%q, recorded principal (asserted_by)=%q", originA, assertedA)
	t.Logf("frame from link B: origin claim=%q, recorded principal (asserted_by)=%q", originB, assertedB)

	// The claim is preserved, not overwritten.
	if originA != claim || originB != claim {
		t.Fatalf("the origin CLAIM was rewritten: A=%q B=%q, both frames carried %q", originA, originB, claim)
	}
	// The principal is the LINK's credential fingerprint, per link.
	if assertedA != fpA {
		t.Fatalf("link A: recorded principal %q, want its session credential fingerprint %q (claim was %q)", assertedA, fpA, claim)
	}
	if assertedB != fpB {
		t.Fatalf("link B: recorded principal %q, want its session credential fingerprint %q (claim was %q)", assertedB, fpB, claim)
	}
	// THE DISCRIMINATION: same claim, different link, different principal.
	if assertedA == assertedB {
		t.Fatalf("both links recorded the same principal %q for the same claim — the recorded value is the FRAME's origin, not the credential", assertedA)
	}
	if assertedA == claim || assertedB == claim {
		t.Fatalf("a recorded principal equals the self-declared claim %q — attribution came from the frame", claim)
	}

	// The deny half is untouched: both ids are in force and deny through the
	// one resolver every denial uses.
	for _, id := range []string{idA, idB} {
		if !srv.denyDecision("", id) {
			t.Fatalf("%s is not refused by denyDecision after the apply", id)
		}
	}
}

// TestP3142_OriginlessFrameBehavesAsBefore is acceptance 2: a frame with NO
// origin at all does exactly what it did before this unit — a valid id is
// applied, a nameless frame is refused, and the counters read the same. The
// change must not make a previously-accepted frame start failing (open or
// closed) because its origin field was absent.
//
// The pre-fix path was applyPeerRevocation(id, "") — the same call with the
// same empty claim, so the only difference this cell can see is the extra
// asserted_by value on the log line, which is what it asserts.
func TestP3142_OriginlessFrameBehavesAsBefore(t *testing.T) {
	srv, ts, cleanup := p2104Server(t)
	defer cleanup()

	// The DEFAULT deployment shape on purpose: the shared fleet token. This is
	// the configuration where scope is "shared" and verified is false, so the
	// cell also pins what asserted_by means there — the fleet, not the node.
	const link = "p3142-originless"
	conn := p3142RegisterPeer(t, ts, link, "test-token")
	defer conn.Close()

	fleetFP := p3142SessionFP(t, srv, link)
	if fleetFP == "" {
		t.Fatalf("shared-credential link carries no fingerprint at all")
	}
	if want := tokenFingerprint("test-token"); fleetFP != want {
		t.Fatalf("session fingerprint %q, want the shared token's %q", fleetFP, want)
	}

	logs := &p3145Log{}
	prev := logOutputSwap(logs)
	defer prev()

	before := srv.PropagationStats()

	// (a) a valid id, NO origin key on the wire at all — the pre-P31-45 shape.
	const legacy = "p3142-originless-victim"
	frame, _ := json.Marshal(revocationFrame{
		Type:    frameRevocation,
		V:       revocationFrameVersion,
		AgentID: legacy,
	})
	if strings.Contains(string(frame), `"origin"`) {
		t.Fatalf("the origin-less frame unexpectedly carries an origin key: %s", string(frame))
	}
	p3111SendControl(t, conn, frame)
	p2108WaitFor(t, 5*time.Second, "the origin-less frame to be applied", func() bool {
		return srv.IsAgentRevoked(legacy)
	})
	if !srv.denyDecision("", legacy) {
		t.Fatalf("%s landed in the deny set but denyDecision does not refuse it", legacy)
	}

	applied := srv.PropagationStats()
	if applied.Applied != before.Applied+1 {
		t.Fatalf("origin-less valid id: applied %d -> %d, want exactly +1 (a previously-accepted frame must still be accepted)",
			before.Applied, applied.Applied)
	}
	if applied.Refused != before.Refused {
		t.Fatalf("origin-less valid id was counted REFUSED (%d -> %d): the change turned a previously-applied frame into a refusal",
			before.Refused, applied.Refused)
	}
	origin, asserted, ok := p3142Attribution(t, logs, legacy)
	if !ok {
		t.Fatalf("no attribution on the origin-less apply line — excerpt:\n%s", p3145LinesWith(logs.text(), "peer revocation"))
	}
	if origin != "" {
		t.Fatalf("the origin-less frame was attributed an origin claim %q — it carries none on the wire", origin)
	}
	if asserted != fleetFP {
		t.Fatalf("origin-less apply recorded principal %q, want the link's credential fingerprint %q", asserted, fleetFP)
	}
	t.Logf("origin absent -> APPLIED under asserted_by=%q (claim %q); applied count %d",
		asserted, origin, applied.Applied)

	// (b) a nameless frame, NO origin — refused, as before, and the refusal
	// line names both values instead of pretending there is a principal claim.
	preRefuse := srv.PropagationStats()
	nameless, _ := json.Marshal(revocationFrame{
		Type: frameRevocation,
		V:    revocationFrameVersion,
	})
	p3111SendControl(t, conn, nameless)
	p2108WaitFor(t, 5*time.Second, "the nameless origin-less frame to be refused", func() bool {
		return srv.PropagationStats().Refused > preRefuse.Refused
	})
	if srv.PropagationStats().Applied != applied.Applied {
		t.Fatalf("the nameless frame was APPLIED: applied %d -> %d", applied.Applied, srv.PropagationStats().Applied)
	}
	if !strings.Contains(logs.text(), "frame carries no agent_id") {
		t.Fatalf("the nameless refusal line is gone — excerpt:\n%s", p3145LinesWith(logs.text(), "peer revocation"))
	}
	t.Logf("origin absent + no agent_id -> REFUSED (refused count %d -> %d); nothing applied",
		preRefuse.Refused, srv.PropagationStats().Refused)
}

// TestP3142_UplinkArrivalHasNoInventedPrincipal pins the third honest case: a
// frame arriving on OUR uplink presented no credential to us (we dialled that
// socket), so asserted_by is EMPTY rather than filled in with a guess. The frame
// still applies exactly as before.
//
// The cell drives the documented empty case directly through the arrival value
// the product code resolves, and then through the real handler with an uplink
// arrival, so a later unit cannot quietly substitute a made-up principal for an
// unauthenticated path.
func TestP3142_UplinkArrivalHasNoInventedPrincipal(t *testing.T) {
	srv, _, cleanup := p2104Server(t)
	defer cleanup()

	if got := (revokeArrival{linkID: "fwd-someone"}).assertedBy(); got != "" {
		t.Fatalf("an uplink arrival resolved a principal %q — no peer credential is presented on a socket this server dialled", got)
	}

	// And the handling half: an uplink-shaped arrival applies an id and records
	// an empty principal, which reads as "not attributable to a peer credential"
	// rather than as a peer that was identified.
	logs := &p3145Log{}
	prev := logOutputSwap(logs)
	defer prev()

	const id = "p3142-uplink-victim"
	frame, _ := json.Marshal(revocationFrame{
		Type:    frameRevocation,
		V:       revocationFrameVersion,
		AgentID: id,
		Origin:  "p3142-uplink-origin",
	})
	srv.handleRevocationFrame(frame, revokeArrival{linkID: "p3142-uplink-link"})
	if !srv.IsAgentRevoked(id) {
		t.Fatalf("an uplink arrival no longer applies its frame — excerpt:\n%s", p3145LinesWith(logs.text(), "peer revocation"))
	}
	origin, asserted, ok := p3142Attribution(t, logs, id)
	if !ok {
		t.Fatalf("no attribution line for the uplink apply — excerpt:\n%s", p3145LinesWith(logs.text(), "peer revocation"))
	}
	t.Logf("uplink arrival: origin claim=%q, asserted_by=%q (empty: no peer credential presented)", origin, asserted)
	if origin != "p3142-uplink-origin" {
		t.Fatalf("uplink apply lost the origin claim: %q", origin)
	}
	if asserted != "" {
		t.Fatalf("uplink apply recorded principal %q, want \"\" — there is no peer credential on this path", asserted)
	}
}
