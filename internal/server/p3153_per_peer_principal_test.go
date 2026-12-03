package server

// P31-53 — a per-node credential yields a PER-PEER principal.
//
// WHAT P31-42 LEFT OPEN. P31-42 moved the revocation principal from the frame to
// the arrival CREDENTIAL (relay_ws.go:424 writes session.tokenFP once, from the
// RelayIdentity bindRelayIdentity returned; revoke_propagation.go:253-257 reads
// it into revokeArrival.assertedBy; the apply path persists it at
// revoke_persist.go:389). That is necessary and it is not sufficient: under the
// shipped default every peer presents the SAME fleet token, so every peer records
// the SAME fingerprint and asserted_by names THE FLEET, not the node. The
// mechanism for a per-peer principal exists in relay_identity.go — a per-node
// secret yields a distinct fingerprint (scope per-node, verified=true) and one
// credential may not be adopted by two ids — and nothing PINNED it. That is what
// these cells are for: they are gates against a future change that re-collapses
// every principal back onto the fleet fingerprint.
//
// THE THREE CELLS AND WHAT EACH ONE CAN AND CANNOT SEE:
//
//  1. TestP3153_PerNodeCredentialsYieldDistinctPersistedPrincipals (the
//     property). Two links, two DISTINCT per-node credentials, two revocation
//     frames carrying the SAME self-declared origin. Each PERSISTED claim's
//     asserted_by is the fingerprint of the credential its own link presented,
//     and the two values differ. Read from the FILE (revoked_agents.json), not
//     from a log line and not from the in-memory map: the acceptance is about
//     what survives a restart, so the on-disk document is the record.
//
// A NOTE ON "THE SAME NAME", stated rather than fudged. The brief for this unit
// says the two links present frames "for the same name". Two APPLIES of one id
// cannot both produce a claim: applyPeerRevocation answers false for an id
// already in force (revoke_propagation.go:757) — that idempotency is the
// property P31-11 rests on and this unit does not touch it. So the same-name
// shape is pinned the only way it is observable: after both links have landed,
// the FIRST link's id is presented AGAIN by the SECOND link, and the persisted
// claim keeps its original asserted_by (a later peer cannot re-attribute an
// existing denial). Everything else uses two victim names and ONE origin claim,
// which is the shape a self-declared principal cannot tell apart.
//
//  2. TestP3153_SharedTokenIsRefusedLive_ButReBindsAPerNodeRecordToTheFleetFPAfterRestart
//     (the regression guard). One relay id whose record is PER-NODE presents the
//     SHARED fleet token. The honest answer is two different answers depending
//     on which side of a restart the registration happens, and this cell pins
//     both because both are what the code does:
//       - LIVE (secrets in memory): the fleet token is ADMITTED by the /ws gate
//         (it is the server token) and then REFUSED by bindRelayIdentity with
//         RELAY_CREDENTIAL_DENIED, because the presented value is not the
//         credential bound to that id. A per-node node cannot downgrade itself
//         to the fleet principal while the process still holds its secret.
//       - AFTER A RESTART (credentials did not survive; only fingerprints did):
//         the same registration is ADMITTED and the record is RE-BOUND to the
//         fleet fingerprint (verified=false), while TokenFPScope remains
//         "per-node" — so the label says per-node and the value names the
//         fleet. That is the limitation, asserted rather than hidden, and the
//         cell name says it.
//     The cell is a gate, not decoration: the live half answers differently for
//     a per-node credential (accepted) than for the fleet token (refused), so it
//     cannot pass identically whichever credential is presented.
//
//  3. TestP3153_PerNodeDistinctnessSurvivesReload (guard). The two distinct
//     per-node fingerprints are still distinct after the identity records are
//     reloaded from disk into a fresh Server. Attribution is only durable if it
//     survives the process; P31-46 taught that "durable by construction" needs
//     observing.
//
// WHAT NONE OF THESE CELLS PROVE, said here so a reader does not infer it:
//   - Nothing here rotates a LIVE deployment credential. A live rotation needs
//     SSH egress (P31-31) and is not this unit's.
//   - Nothing here makes per-node credentials DEPLOYED. The default fleet token
//     still produces one shared fingerprint for every peer, and cell 2's restart
//     half shows that a reloaded per-node record re-binds to whatever credential
//     is presented — which, with secrets never persisted, is the fleet token.
//   - asserted_by is evidence of which LINK presented a frame, never authority.
//     No admission, deny, removal or seq semantics are touched by this unit: the
//     diff is a test file and (if needed) a read-only accessor.

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/gorilla/websocket"
)

// p3153Rig is one server over a PRIVATE store directory: registry.json,
// relay_identities.json and revoked_agents.json all live in dir, so "the claim
// this process persisted" and "the identity records a restart reads" are
// questions with one answer each. Modelled on p3018NewRig / p3108NewRig —
// including the teardown: peer-down writes land from the relay read-loop
// goroutine AFTER a socket closes, so the temp dir must not be removed until
// every session has left s.relays (waiting, not sleeping).
type p3153Rig struct {
	srv *Server
	ts  *httptest.Server
	dir string
}

func p3153NewRig(t *testing.T) *p3153Rig {
	t.Helper()
	return p3153RigOver(t, t.TempDir())
}

func p3153RigOver(t *testing.T, dir string) *p3153Rig {
	t.Helper()
	srv := NewServer("", "test-token", filepath.Join(dir, "registry.json"))
	srv.mux = http.NewServeMux()
	srv.registerRoutes()
	if err := srv.SetRelayIdentityPath(p3153IdentityPath(dir)); err != nil {
		t.Fatalf("SetRelayIdentityPath: %v", err)
	}
	ts := httptest.NewServer(srv.mux)
	rig := &p3153Rig{srv: srv, ts: ts, dir: dir}
	t.Cleanup(func() {
		p3153Quiesce(rig)
		ts.Close()
		srv.registry.Stop()
	})
	return rig
}

func p3153IdentityPath(dir string) string { return filepath.Join(dir, "relay_identities.json") }

// p3153Quiesce closes every socket the server still holds and waits, bounded,
// until the teardown has finished writing into the store directory. Used before
// a restart (so the file on disk is final) and at cleanup (so TempDir removal
// cannot race a write and report it as a cell failure whose assertions passed).
func p3153Quiesce(rig *p3153Rig) {
	rig.ts.CloseClientConnections()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		rig.srv.relayMu.RLock()
		n := len(rig.srv.relays)
		rig.srv.relayMu.RUnlock()
		if n == 0 {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
}

// p3153Dial sends one relay_register on a socket presenting `credential` and
// returns the single answer frame's control map plus whether the socket was
// CLOSED by the server after it.
//
// p3142RegisterPeer (same package) fatals on any read error and so can only
// express an ACCEPTED registration. Cell 2 needs the refusal half — a
// forward_refused frame followed by a close — which is a first-class outcome
// here, not a test failure.
func p3153Dial(t *testing.T, ts *httptest.Server, relayID, credential string) (map[string]interface{}, bool) {
	t.Helper()
	wsURL := "ws" + strings.TrimPrefix(ts.URL, "http") + "/ws"
	conn, _, err := websocket.DefaultDialer.Dial(wsURL, http.Header{
		"Authorization": []string{"Bearer " + credential},
	})
	if err != nil {
		t.Fatalf("%s: dial %s: %v", relayID, wsURL, err)
	}
	defer conn.Close()
	reg := []byte(`{"type":"relay_register","relay_id":"` + relayID + `","metadata":{"listen_addr":"127.0.0.1:0","max_agents":4,"host_id":"` + relayID + `-host"}}`)
	if err := conn.WriteMessage(websocket.BinaryMessage, makeRelayFrame(p3111PeerMagic, 0, reg)); err != nil {
		t.Fatalf("%s: send relay_register: %v", relayID, err)
	}
	conn.SetReadDeadline(time.Now().Add(3 * time.Second))
	_, data, err := conn.ReadMessage()
	if err != nil {
		t.Fatalf("%s: no answer to relay_register: %v", relayID, err)
	}
	_, chanID, body, perr := parseRelayFrame(data)
	if perr != nil || chanID != 0 {
		t.Fatalf("%s: the registration answer is not a control frame", relayID)
	}
	var ctrl map[string]interface{}
	if err := json.Unmarshal(body, &ctrl); err != nil {
		t.Fatalf("%s: the answer is not JSON: %s", relayID, body)
	}
	// Does the server hang up after answering? A refusal closes; an acceptance
	// keeps the link. One short read distinguishes them without a sleep loop.
	closed := false
	conn.SetReadDeadline(time.Now().Add(500 * time.Millisecond))
	if _, _, rerr := conn.ReadMessage(); rerr != nil {
		closed = true
	}
	return ctrl, closed
}

// p3153IdentityRecord reads one relay's persisted identity record from the
// on-disk document — the thing a restart reads. ok=false means the id has no
// row at all, which is a different statement from "a row with an empty fp".
func p3153IdentityRecord(t *testing.T, dir, relayID string) (RelayIdentity, bool) {
	t.Helper()
	raw, err := os.ReadFile(p3153IdentityPath(dir))
	if err != nil {
		t.Fatalf("read %s: %v", p3153IdentityPath(dir), err)
	}
	var doc relayIdentityDoc
	if err := json.Unmarshal(raw, &doc); err != nil {
		t.Fatalf("parse %s %q: %v", p3153IdentityPath(dir), raw, err)
	}
	for _, rec := range doc.Relays {
		if rec.ID == relayID {
			return rec, true
		}
	}
	return RelayIdentity{}, false
}

// p3153Reload builds a fresh Server over the same store directory and loads the
// identity records from disk. No registry path and no HTTP surface are needed:
// this cell asks only what a restart READS, and giving it a second registry over
// registry.json would add a writer to a question about a reader.
func p3153Reload(t *testing.T, dir string) *Server {
	t.Helper()
	srv := NewServer("", "test-token", "")
	if err := srv.SetRelayIdentityPath(p3153IdentityPath(dir)); err != nil {
		t.Fatalf("reload SetRelayIdentityPath: %v", err)
	}
	return srv
}

// TestP3153_PerNodeCredentialsYieldDistinctPersistedPrincipals is acceptance 1:
// two links holding two DIFFERENT per-node credentials produce two DIFFERENT
// asserted_by values, each equal to the fingerprint of the credential its own
// link presented, read back out of the persisted deny document.
//
// Falsification (performed, see the artefact): make the adopt path take the
// `secret == s.token` branch for EVERY presented secret (relay_identity.go,
// one-line mutation). Both links then bind the fleet fingerprint, so both
// persisted claims record it, and this cell fails twice over: the session field
// no longer equals the per-node credential's fingerprint, and the two recorded
// principals stop differing.
func TestP3153_PerNodeCredentialsYieldDistinctPersistedPrincipals(t *testing.T) {
	rig := p3153NewRig(t)

	const (
		linkA = "p3153-link-a"
		linkB = "p3153-link-b"
		credA = "p3153-per-node-credential-alpha"
		credB = "p3153-per-node-credential-bravo"
		// ONE claim string over both frames: two peers making the same claim is
		// exactly the shape a self-declared principal cannot distinguish.
		claim  = "p3153-claimed-origin"
		victim = "p3153-victim-a"
		victimB = "p3153-victim-b"
	)
	p3142SeedCredential(rig.srv, linkA, credA)
	p3142SeedCredential(rig.srv, linkB, credB)

	connA := p3142RegisterPeer(t, rig.ts, linkA, credA)
	defer connA.Close()
	connB := p3142RegisterPeer(t, rig.ts, linkB, credB)
	defer connB.Close()

	// The source of the principal, before any frame: the session's fingerprint.
	// Read from the session, not recomputed from the credential, so a product
	// change that stops writing session.tokenFP fails here rather than passing
	// on a test-local recomputation.
	fpA := p3142SessionFP(t, rig.srv, linkA)
	fpB := p3142SessionFP(t, rig.srv, linkB)
	wantA := tokenFingerprint(credA)
	wantB := tokenFingerprint(credB)
	fleetFP := tokenFingerprint("test-token")
	t.Logf("link A: credential %q -> session token_fp=%q (want %q)", credA, fpA, wantA)
	t.Logf("link B: credential %q -> session token_fp=%q (want %q)", credB, fpB, wantB)
	if fpA != wantA {
		t.Fatalf("link A session fingerprint %q, want the fingerprint of the credential it presented %q — the principal did not come from the per-node credential", fpA, wantA)
	}
	if fpB != wantB {
		t.Fatalf("link B session fingerprint %q, want the fingerprint of the credential it presented %q", fpB, wantB)
	}
	if fpA == fleetFP || fpB == fleetFP {
		t.Fatalf("a per-node link carries the FLEET fingerprint %q (A=%q B=%q): the principal names the fleet, not the peer", fleetFP, fpA, fpB)
	}
	if fpA == fpB {
		t.Fatalf("two distinct per-node credentials produced the SAME fingerprint %q — per-peer attribution is impossible", fpA)
	}

	p3111SendControl(t, connA, p3111RevocationPayload(victim, claim))
	p2108WaitFor(t, 5*time.Second, "the frame from link A to be applied", func() bool {
		return rig.srv.IsAgentRevoked(victim)
	})
	p3111SendControl(t, connB, p3111RevocationPayload(victimB, claim))
	p2108WaitFor(t, 5*time.Second, "the frame from link B to be applied", func() bool {
		return rig.srv.IsAgentRevoked(victimB)
	})

	// The PERSISTED claim, read out of the document on disk. The in-memory map
	// agreeing with itself proves nothing about what a restart would find.
	doc := p3143ReadDoc(t, rig.dir)
	claimA, okA := p3143ClaimFor(doc, victim)
	claimB, okB := p3143ClaimFor(doc, victimB)
	if !okA || !okB {
		t.Fatalf("the deny document does not carry both claims (A ok=%v B ok=%v); doc=%+v", okA, okB, doc)
	}
	t.Logf("persisted claim A: {agent_id:%q origin:%q seq:%d asserted_by:%q}", claimA.AgentID, claimA.Origin, claimA.Seq, claimA.AssertedBy)
	t.Logf("persisted claim B: {agent_id:%q origin:%q seq:%d asserted_by:%q}", claimB.AgentID, claimB.Origin, claimB.Seq, claimB.AssertedBy)

	if claimA.AssertedBy != wantA {
		t.Fatalf("persisted asserted_by for %q = %q, want the fingerprint of the credential ITS link presented (%q)", victim, claimA.AssertedBy, wantA)
	}
	if claimB.AssertedBy != wantB {
		t.Fatalf("persisted asserted_by for %q = %q, want the fingerprint of the credential ITS link presented (%q)", victimB, claimB.AssertedBy, wantB)
	}
	if claimA.AssertedBy == claimB.AssertedBy {
		t.Fatalf("both persisted claims record the SAME principal %q — attribution collapses to one value (the fleet), so a removal cannot tell the two peers apart", claimA.AssertedBy)
	}
	// The claim string is preserved, never substituted by the principal.
	if claimA.Origin != claim || claimB.Origin != claim {
		t.Fatalf("the origin CLAIM was rewritten: A=%q B=%q, both frames carried %q", claimA.Origin, claimB.Origin, claim)
	}

	// THE SAME-NAME HALF. Link B presents a frame naming an id link A already
	// revoked. It is a no-op by design (an id already in force), and the
	// recorded attribution must NOT move to link B: a later peer cannot
	// re-attribute an existing denial.
	beforeApplied := rig.srv.PropagationStats().Applied
	p3111SendControl(t, connB, p3111RevocationPayload(victim, claim))
	time.Sleep(200 * time.Millisecond) // bounded: prove the absence of a write, not race it
	after := p3143ReadDoc(t, rig.dir)
	again, okAgain := p3143ClaimFor(after, victim)
	if !okAgain {
		t.Fatalf("the first claim disappeared after a duplicate frame from the other link")
	}
	if again.AssertedBy != wantA {
		t.Fatalf("a second link RE-ATTRIBUTED an existing denial: asserted_by %q, was %q (the principal moved to whoever spoke last)", again.AssertedBy, wantA)
	}
	if got := rig.srv.PropagationStats().Applied; got != beforeApplied {
		t.Fatalf("the duplicate frame was counted as applied: applied %d -> %d", beforeApplied, got)
	}
	t.Logf("same name from link B: no-op, asserted_by stays %q (link B is %q); applied stays %d", again.AssertedBy, fpB, beforeApplied)

	// Deny half untouched: both ids are refused by the one resolver every
	// denial uses.
	for _, id := range []string{victim, victimB} {
		if !rig.srv.denyDecision("", id) {
			t.Fatalf("%s is not refused by denyDecision after the apply", id)
		}
	}
}

// TestP3153_SharedTokenIsRefusedLiveAndAfterRestart is acceptance 2: the
// shared-token-on-a-per-node-record case, pinned on BOTH sides of a restart —
// and since P31-54 both sides answer the same way.
//
// LIVE: refused. The /ws gate admits "test-token" because it IS the server
// token, and bindRelayIdentity then refuses the registration with
// RELAY_CREDENTIAL_DENIED because the presented value is not the credential
// bound to that id (relay_identity.go, the mismatch branch). The record is left
// as it was.
//
// AFTER A RESTART: REFUSED, with the same code and with the record untouched.
// Until P31-54 this half pinned the opposite — the registration was ADMITTED,
// the record RE-BOUND to the fleet fingerprint with verified=false while
// TokenFPScope still read "per-node", and this cell's name said so
// (…_ButReBindsAPerNodeRecordToTheFleetFPAfterRestart). P31-54 made the restart
// branch verify the presented credential against the persisted fingerprint
// instead of adopting it, so that collapse no longer happens and the old
// assertion could not stay: pinning it would be pinning the defect. The change
// to this cell is deliberate and is recorded as finding F1 in
// P31-54_RELAY_SECRET_DURABILITY.md; the LIVE half above is unchanged byte for
// byte and is the half that was never in doubt.
func TestP3153_SharedTokenIsRefusedLiveAndAfterRestart(t *testing.T) {
	rig := p3153NewRig(t)

	const (
		liveID   = "p3153-downgrade-live"
		liveCred = "p3153-per-node-credential-downgrade"
		restartID = "p3153-restart-pernode"
		restartCred = "p3153-per-node-credential-restart"
	)
	p3142SeedCredential(rig.srv, liveID, liveCred)
	p3142SeedCredential(rig.srv, restartID, restartCred)

	// The record exists and is per-node, proved before the attempted downgrade.
	live := p3142RegisterPeer(t, rig.ts, liveID, liveCred)
	defer live.Close()
	wantLive := tokenFingerprint(liveCred)
	if got := p3142SessionFP(t, rig.srv, liveID); got != wantLive {
		t.Fatalf("PRECONDITION: live link bound %q, want its per-node credential's %q", got, wantLive)
	}

	// LIVE DOWNGRADE ATTEMPT: same id, the SHARED fleet token.
	ctrl, closed := p3153Dial(t, rig.ts, liveID, "test-token")
	gotType, _ := ctrl["type"].(string)
	gotCode, _ := ctrl["code"].(string)
	t.Logf("live per-node record + shared token -> type=%q code=%q closed=%v reason=%v", gotType, gotCode, closed, ctrl["reason"])
	if gotType != "forward_refused" {
		t.Fatalf("a per-node record presenting the SHARED fleet token was answered %q, want forward_refused — an admitted downgrade turns a per-node identity into a fleet one", gotType)
	}
	if gotCode != RefusalCredential {
		t.Fatalf("refusal code %q, want %q", gotCode, RefusalCredential)
	}
	if !closed {
		t.Errorf("the refusal did not close the socket — a refused registration must not stay live")
	}
	// And the record is untouched: the refused attempt wrote nothing.
	if rec, ok := p3153IdentityRecord(t, rig.dir, liveID); !ok {
		t.Fatalf("the refused attempt DELETED the identity record for %q", liveID)
	} else if rec.TokenFP != wantLive {
		t.Fatalf("the refused attempt REWROTE the record: token_fp %q, want %q", rec.TokenFP, wantLive)
	} else {
		t.Logf("record after the refusal: token_fp=%q scope=%q verified=%v (unchanged)", rec.TokenFP, rec.TokenFPScope, rec.TokenFPVerified)
	}

	// A second per-node record, so the restart half has something to collapse.
	restartConn := p3142RegisterPeer(t, rig.ts, restartID, restartCred)
	defer restartConn.Close()
	wantRestart := tokenFingerprint(restartCred)
	if got := p3142SessionFP(t, rig.srv, restartID); got != wantRestart {
		t.Fatalf("PRECONDITION: %s bound %q, want %q", restartID, got, wantRestart)
	}

	// RESTART: the socket closes, the process's credentials go with it.
	p3153Quiesce(rig)
	restarted := p3153RigOver(t, rig.dir)

	preRec, ok := p3153IdentityRecord(t, rig.dir, restartID)
	if !ok || preRec.TokenFP != wantRestart || preRec.TokenFPScope != CredentialScopePerNode {
		t.Fatalf("PRECONDITION: the per-node record did not survive the restart as per-node: %+v (want fp %q)", preRec, wantRestart)
	}

	fleetFP := tokenFingerprint("test-token")
	if fleetFP == wantRestart {
		t.Fatalf("test fixture collision: the fleet fingerprint equals the per-node one")
	}

	// The reloaded per-node node presents the SHARED fleet token. Since P31-54
	// the restart branch VERIFIES the presented credential against the persisted
	// fingerprint instead of adopting it, so this is the same answer the live
	// half gives — and the record is not touched.
	ctrl2, closed2 := p3153Dial(t, restarted.ts, restartID, "test-token")
	type2, _ := ctrl2["type"].(string)
	code2, _ := ctrl2["code"].(string)
	t.Logf("after restart, per-node record + shared token -> type=%q code=%q closed=%v reason=%v", type2, code2, closed2, ctrl2["reason"])
	if type2 != "forward_refused" {
		t.Fatalf("after a restart a per-node record presenting the shared token was answered %q, want forward_refused — admission here re-binds the principal to the fleet on every bounce (P31-54)", type2)
	}
	if code2 != RefusalCredential {
		t.Fatalf("after-restart refusal code %q, want %q", code2, RefusalCredential)
	}
	postRec, ok := p3153IdentityRecord(t, rig.dir, restartID)
	if !ok {
		t.Fatalf("the identity record vanished from the document")
	}
	t.Logf("after restart: token_fp=%q scope=%q verified=%v  (fleet fp is %q, its own was %q)",
		postRec.TokenFP, postRec.TokenFPScope, postRec.TokenFPVerified, fleetFP, wantRestart)
	if postRec.TokenFP != wantRestart {
		t.Fatalf("the refused attempt REWROTE the record: token_fp %q, want the fingerprint it was issued %q", postRec.TokenFP, wantRestart)
	}
	if postRec != preRec {
		t.Fatalf("the refused attempt changed the persisted record:\n before %+v\n after  %+v", preRec, postRec)
	}

	// THE DISCRIMINATION still holds, now from the other side: the reloaded
	// PER-NODE record reads per-node and its own fingerprint, while a fresh id
	// on the shared token reads scope=shared and the fleet fingerprint. The two
	// are distinguishable in the document without consulting the label alone.
	freshCtrl, _ := p3153Dial(t, restarted.ts, "p3153-fresh-shared", "test-token")
	if type3, _ := freshCtrl["type"].(string); type3 != "peer_hello" {
		t.Fatalf("a fresh id presenting the shared token was answered %q, want peer_hello", type3)
	}
	freshRec, ok := p3153IdentityRecord(t, rig.dir, "p3153-fresh-shared")
	if !ok {
		t.Fatalf("the fresh shared-scope record was not persisted")
	}
	t.Logf("fresh id on the shared token: token_fp=%q scope=%q verified=%v", freshRec.TokenFP, freshRec.TokenFPScope, freshRec.TokenFPVerified)
	if freshRec.TokenFPScope != CredentialScopeShared {
		t.Fatalf("a fresh id on the shared token recorded scope %q, want %q", freshRec.TokenFPScope, CredentialScopeShared)
	}
	if freshRec.TokenFP != fleetFP {
		t.Fatalf("a fresh id on the shared token recorded fp %q, want the fleet's %q", freshRec.TokenFP, fleetFP)
	}
	if freshRec.TokenFPScope == postRec.TokenFPScope && freshRec.TokenFP == postRec.TokenFP {
		t.Fatalf("the reloaded per-node record and the fresh shared record are indistinguishable — the per-node label would be a lie in a way no reader could detect")
	}
}

// TestP3153_PerNodeDistinctnessSurvivesReload is acceptance 3: the two
// per-node fingerprints that made cell 1's attribution per-peer are still
// distinct after the identity records come back off disk into a fresh Server.
//
// It reads BOTH surfaces on purpose: the document (what is written) and the
// reloaded server's records (what a restart would bind). A reload that quietly
// collapsed both rows onto one value would still pass a hash-only check against
// the file, so the values are quoted and compared, not counted.
func TestP3153_PerNodeDistinctnessSurvivesReload(t *testing.T) {
	rig := p3153NewRig(t)

	const (
		linkA = "p3153-reload-a"
		linkB = "p3153-reload-b"
		credA = "p3153-reload-credential-alpha"
		credB = "p3153-reload-credential-bravo"
	)
	p3142SeedCredential(rig.srv, linkA, credA)
	p3142SeedCredential(rig.srv, linkB, credB)

	connA := p3142RegisterPeer(t, rig.ts, linkA, credA)
	defer connA.Close()
	connB := p3142RegisterPeer(t, rig.ts, linkB, credB)
	defer connB.Close()

	wantA := tokenFingerprint(credA)
	wantB := tokenFingerprint(credB)
	p3153Quiesce(rig) // the document is final before it is read

	for _, tc := range []struct{ id, want string }{{linkA, wantA}, {linkB, wantB}} {
		rec, ok := p3153IdentityRecord(t, rig.dir, tc.id)
		if !ok {
			t.Fatalf("no persisted identity record for %q", tc.id)
		}
		if rec.TokenFP != tc.want {
			t.Fatalf("persisted record %q: token_fp=%q, want %q", tc.id, rec.TokenFP, tc.want)
		}
		if rec.TokenFPScope != CredentialScopePerNode {
			t.Fatalf("persisted record %q: scope=%q, want %q", tc.id, rec.TokenFPScope, CredentialScopePerNode)
		}
		t.Logf("on disk: %s token_fp=%q scope=%q verified=%v", tc.id, rec.TokenFP, rec.TokenFPScope, rec.TokenFPVerified)
	}

	reloaded := p3153Reload(t, rig.dir)
	reloaded.relayIdentityMu.Lock()
	recA, okA := reloaded.relayIdentities[linkA]
	recB, okB := reloaded.relayIdentities[linkB]
	var fpA, fpB, scopeA, scopeB string
	if okA {
		fpA, scopeA = recA.TokenFP, recA.TokenFPScope
	}
	if okB {
		fpB, scopeB = recB.TokenFP, recB.TokenFPScope
	}
	reloaded.relayIdentityMu.Unlock()
	if !okA || !okB {
		t.Fatalf("the reload did not restore both identity records (A ok=%v B ok=%v)", okA, okB)
	}
	t.Logf("reloaded: %s token_fp=%q scope=%q | %s token_fp=%q scope=%q", linkA, fpA, scopeA, linkB, fpB, scopeB)
	if fpA != wantA || fpB != wantB {
		t.Fatalf("reloaded fingerprints changed: A=%q (want %q) B=%q (want %q)", fpA, wantA, fpB, wantB)
	}
	if fpA == fpB {
		t.Fatalf("the two per-node principals COLLAPSED across the reload: both read %q — attribution would not survive the process", fpA)
	}
	if fpA == tokenFingerprint("test-token") || fpB == tokenFingerprint("test-token") {
		t.Fatalf("a reloaded per-node record reads the fleet fingerprint (%q / %q)", fpA, fpB)
	}
	// MEASURED, NOT ASSUMED: the verified FLAG is persisted with the record and
	// comes back exactly as it was written (true here, because both credentials
	// were presented and checked before the restart). So after a reload
	// token_fp_verified means "this record was verified before it was written",
	// NOT "this process checked a credential". Pinned so the distinction is
	// recorded rather than discovered: a reader must not treat the flag on a
	// reloaded record as live evidence. (P31-53 measured this; the brief
	// expected a false flag and the code says otherwise.)
	if !recA.TokenFPVerified || !recB.TokenFPVerified {
		t.Fatalf("reloaded records read verified=%v / %v, want the persisted true — the flag travels with the record", recA.TokenFPVerified, recB.TokenFPVerified)
	}
}
