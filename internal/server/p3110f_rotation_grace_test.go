package server

// P31-110F — rotation must RETIRE the fleet token on that node, not keep it as
// a grace principal.
//
// THE DEFECT THIS CELL MEASURES. A relay's FIRST sight is an adopt: presenting
// the shared fleet token (or nothing) records the node with secret=s.token and
// scope=shared (relay_identity.go:214-232). The operator then rotates it. The
// rotate path takes `prev = tokenFingerprint(relaySecrets[relayID][0])`
// (:364-371) and — for a node that was adopted under the fleet token — that value
// IS the fleet token's fingerprint. It is written to PreviousTokenFP and nothing
// in internal/server ever clears it (assigned :370 only; read :284 and :427).
//
// The admit branch (:283-285) treats `matchesCurrent || matchesPrevious` as
// sufficient. So AFTER a rotation, a holder of the shared fleet credential
// presents it, matches the grace branch, and is admitted — attributed as THAT
// node (relay_ws.go:483 writes session.tokenFP from the record, and
// p3125b_principal.go:117-127 lets that arrival displace the incumbent). The
// rotation genuinely minted a new fingerprint; what fails is that the old
// principal survived it.
//
// WHY THE EXISTING SUITE IS GREEN WHILE THIS IS LIVE.
// TestP3154_RotationGraceSurvivesRestart seeds a FIXTURE previous credential
// (oldCred = "p3154-credential-before-rotation"), never the fleet token. A
// fixture previous credential is exactly the case the grace is FOR. This cell
// adds the case the suite never had: previous == the shared token.
//
// THE TWO HALVES OF THIS CELL ARE BOTH REQUIRED.
//   - the fleet token is REFUSED on the rotated id (the defect), and
//   - a node presenting its OWN previous per-node credential is still ADMITTED
//     (the grace the restart test protects). A "fix" that deletes the grace
//     fails the second half, so this file cannot be satisfied by removing it.
//
// NOT PROVEN HERE: no live deployment credential is rotated (code fix only), and
// no assertion is made about the grace EXPIRY — see the artefact's finding.

import (
	"encoding/json"
	"net/http"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/gorilla/websocket"
)

// p3110fRotateAdoptFleetToken drives the live shape in-process: adopt under the
// fleet token, then rotate, and returns the record and the minted credential.
// It asserts only what must be true on BOTH sides of the fix — the adopt lands
// shared-scope on the fleet fingerprint, and the rotation mints a distinct
// per-node fingerprint. The grace value itself is NOT asserted here: before the
// fix it is the fleet fingerprint (that IS the defect), after the fix it is
// empty (the fleet token is retired at rotation), so asserting either would
// make this cell pass-or-fail on a premise instead of on the admission it is
// measuring.
func p3110fAdoptAndRotate(t *testing.T, srv *Server, relayID string) (RelayIdentity, string) {
	t.Helper()
	fleetFP := tokenFingerprint("test-token")

	// ADOPT: the node's first sight presents the shared fleet token, exactly as
	// a default fleet relay does (relay_identity.go:214-232).
	ident, err := srv.bindRelayIdentity(relayID, "test-token", "")
	if err != nil {
		t.Fatalf("%s: adopt under the fleet token was refused: %v", relayID, err)
	}
	if ident.TokenFPScope != CredentialScopeShared {
		t.Fatalf("%s: PRECONDITION: adopted under the fleet token with scope=%q, want %q — the defect premise is a shared-scope adopt", relayID, ident.TokenFPScope, CredentialScopeShared)
	}
	if ident.TokenFP != fleetFP {
		t.Fatalf("%s: PRECONDITION: adopted token_fp=%q, want the fleet fingerprint %q", relayID, ident.TokenFP, fleetFP)
	}

	// ROTATE: the operator's rotate. The grace value it writes is the
	// pre-rotation secret's fingerprint — the fleet token's.
	rec, minted, err := srv.rotateRelayCredential(relayID)
	if err != nil {
		t.Fatalf("%s: rotateRelayCredential: %v", relayID, err)
	}
	if rec.TokenFP == "" || rec.TokenFP == fleetFP {
		t.Fatalf("%s: PRECONDITION: rotation produced token_fp=%q, want a distinct new fingerprint", relayID, rec.TokenFP)
	}
	t.Logf("%s: after rotation token_fp=%q previous_token_fp=%q scope=%q rotations=%d (fleet fp %q)",
		relayID, rec.TokenFP, rec.PreviousTokenFP, rec.TokenFPScope, rec.CredentialRotations, fleetFP)
	return rec, minted
}

// TestP3110F_PoisonedGraceOnDiskIsNotAGrace is the MIGRATION half of the fix.
//
// Fix shape (a) stops new records from being written with the fleet token as
// their grace value; it cannot reach a record the fleet already holds. A record
// produced before this unit carries token_fp=<minted> and
// previous_token_fp=<fleet fp> on disk, and the restart branch (:281-291) is the
// only admission path that consults PreviousTokenFP when the credential list is
// empty — i.e. after every bounce. Without the admit-time guard, such a record
// would be safe in the first process and open again in the next, so the
// guarantee would hold everywhere except the case it is about.
//
// This cell writes that exact record by hand (fingerprints only: what the fix
// has to read) and restarts over the same directory.
func TestP3110F_PoisonedGraceOnDiskIsNotAGrace(t *testing.T) {
	rig := p3153NewRig(t)
	const relayID = "p3110f-prefix-record"

	fleetFP := tokenFingerprint("test-token")
	mintedFP := tokenFingerprint("p3110f-minted-after-rotation")
	if mintedFP == fleetFP {
		t.Fatalf("fixture collision: minted fp equals the fleet fp %q", fleetFP)
	}

	// The record a rotation of an adopt-under-the-fleet-token node wrote BEFORE
	// this unit: per-node scope, minted current fp, fleet fp as the grace value.
	doc := relayIdentityDoc{Relays: []RelayIdentity{{
		ID:                  relayID,
		TokenFP:             mintedFP,
		PreviousTokenFP:     fleetFP,
		TokenFPScope:        CredentialScopePerNode,
		TokenFPVerified:     true,
		CredentialRotations: 1,
		IssuedAt:            "2026-12-06T00:00:00Z",
		RotatedAt:           "2026-12-06T00:00:01Z",
	}}}
	raw, err := json.Marshal(doc)
	if err != nil {
		t.Fatalf("marshal the pre-fix record: %v", err)
	}
	if err := os.WriteFile(p3153IdentityPath(rig.dir), raw, 0o600); err != nil {
		t.Fatalf("write %s: %v", p3153IdentityPath(rig.dir), err)
	}

	restarted := p3154Restart(t, rig)
	pre, ok := p3153IdentityRecord(t, rig.dir, relayID)
	if !ok || pre.PreviousTokenFP != fleetFP {
		t.Fatalf("PRECONDITION: the hand-written record did not survive the restart as written: %+v", pre)
	}

	// The fleet token presents on this id. The grace value on disk IS its
	// fingerprint, so this is exactly the admission the old code granted.
	ctrl, closed := p3153Dial(t, restarted.ts, relayID, "test-token")
	gotType, _ := ctrl["type"].(string)
	gotCode, _ := ctrl["code"].(string)
	t.Logf("restarted over a poisoned grace (previous_token_fp==fleet) + fleet token -> type=%q code=%q closed=%v", gotType, gotCode, closed)
	if gotType != "forward_refused" || gotCode != RefusalCredential {
		t.Fatalf("a fleet-token grace on disk admitted the SHARED fleet token after a restart: type=%q code=%q — the rotate-time fix does not cover records the fleet already holds", gotType, gotCode)
	}

	// And the node's OWN minted credential is still admitted: the guard must
	// remove the fleet grace, not the record's current credential.
	ownConn := p3142RegisterPeer(t, restarted.ts, relayID, "p3110f-minted-after-rotation")
	defer ownConn.Close()
	if got := p3142SessionFP(t, restarted.srv, relayID); got != mintedFP {
		t.Fatalf("the node's own credential landed token_fp=%q, want %q", got, mintedFP)
	}
}

// TestP3110F_GraceExpiresOnCurrentCredential pins item 4's expiry half.
//
// A grace granted "until the node reconnects" was kept forever: nothing cleared
// PreviousTokenFP, so a node that never returned left the retired credential
// admissible indefinitely (and a record that carried the fleet fingerprint in
// that field carried the fleet's admission — the defect). The expiry implemented
// is EVENT-based, not clock-based: the moment the node presents the CURRENT
// credential it has demonstrably taken the rotation, and the grace is spent.
//
// This cell does not weaken the grace: a node presenting its own previous
// credential is still admitted and the grace is still there afterwards.
func TestP3110F_GraceExpiresOnCurrentCredential(t *testing.T) {
	rig := p3153NewRig(t)

	const (
		relayID = "p3110f-grace-expiry"
		oldCred = "p3110f-expiry-credential-before"
		newCred = "p3110f-expiry-credential-after"
	)
	if tokenFingerprint(oldCred) == tokenFingerprint("test-token") || tokenFingerprint(newCred) == tokenFingerprint("test-token") {
		t.Fatalf("fixture collision with the fleet fingerprint")
	}

	p3142SeedCredential(rig.srv, relayID, oldCred)
	conn := p3142RegisterPeer(t, rig.ts, relayID, oldCred)
	defer conn.Close()

	rec, minted, err := rig.srv.rotateRelayCredential(relayID)
	if err != nil {
		t.Fatalf("rotateRelayCredential: %v", err)
	}
	if minted == "" {
		t.Fatalf("rotation returned no minted credential")
	}
	if tokenFingerprint(minted) != rec.TokenFP {
		t.Fatalf("the minted credential's fingerprint %q is not the record's token_fp %q", tokenFingerprint(minted), rec.TokenFP)
	}
	if rec.PreviousTokenFP != tokenFingerprint(oldCred) {
		t.Fatalf("PRECONDITION: previous_token_fp=%q, want the pre-rotation per-node credential's %q", rec.PreviousTokenFP, tokenFingerprint(oldCred))
	}

	// A grace reconnect (the OLD credential) must NOT spend the grace: the node
	// has not proven it took the rotation.
	graceConn := p3142RegisterPeer(t, rig.ts, relayID, oldCred)
	defer graceConn.Close()
	mid, ok := p3153IdentityRecord(t, rig.dir, relayID)
	if !ok {
		t.Fatalf("the record vanished after the grace reconnect")
	}
	t.Logf("after a grace reconnect: token_fp=%q previous=%q", mid.TokenFP, mid.PreviousTokenFP)
	if mid.PreviousTokenFP != tokenFingerprint(oldCred) {
		t.Fatalf("a grace reconnect CLEARED the grace (previous=%q) — the grace must survive for a node still on the old credential", mid.PreviousTokenFP)
	}

	// Now the node presents the CURRENT credential (the minted one): it has taken
	// the rotation, so the grace is spent and the record names one credential.
	mintedConn := p3142RegisterPeer(t, rig.ts, relayID, minted)
	defer mintedConn.Close()
	post, ok := p3153IdentityRecord(t, rig.dir, relayID)
	if !ok {
		t.Fatalf("the record vanished after the current-credential reconnect")
	}
	t.Logf("after presenting the CURRENT credential: token_fp=%q previous=%q", post.TokenFP, post.PreviousTokenFP)
	if post.PreviousTokenFP != "" {
		t.Fatalf("the grace was never spent: previous_token_fp=%q after the node reconnected with its current credential — an unexpiring grace is an open door on a node that never returns", post.PreviousTokenFP)
	}

	// And with the grace spent, the retired credential is refused: rotation is
	// complete on this node.
	//
	// The refusal arrives at the /ws GATE, not as a registration frame: with the
	// grace cleared, the retired value is neither in relaySecrets nor the
	// fingerprint of any per-node record, so the upgrade is answered 401 and the
	// socket never reaches the register handler. p3153Dial fatals on a handshake
	// error by design (it is a registration helper), so the dial is done here and
	// a failed handshake IS the refusal being asserted. If the gate ever admits
	// it again, the dial succeeds and the register frame must then say
	// forward_refused — either way this cell cannot pass by silence.
	wsURL := "ws" + strings.TrimPrefix(rig.ts.URL, "http") + "/ws"
	retired, _, dialErr := websocket.DefaultDialer.Dial(wsURL, http.Header{
		"Authorization": []string{"Bearer " + oldCred},
	})
	if dialErr != nil {
		t.Logf("retired credential after the grace was spent -> refused at the /ws gate: %v", dialErr)
		return
	}
	defer retired.Close()
	reg := []byte(`{"type":"relay_register","relay_id":"` + relayID + `","metadata":{"listen_addr":"127.0.0.1:0","max_agents":4,"host_id":"` + relayID + `-host"}}`)
	if err := retired.WriteMessage(websocket.BinaryMessage, makeRelayFrame(p3111PeerMagic, 0, reg)); err != nil {
		t.Fatalf("send relay_register with the retired credential: %v", err)
	}
	retired.SetReadDeadline(time.Now().Add(3 * time.Second))
	_, data, err := retired.ReadMessage()
	if err != nil {
		t.Fatalf("the retired credential got past the /ws gate and then produced no answer: %v", err)
	}
	_, _, body, perr := parseRelayFrame(data)
	if perr != nil {
		t.Fatalf("the answer is not a control frame: %v", perr)
	}
	var ctrl map[string]interface{}
	if err := json.Unmarshal(body, &ctrl); err != nil {
		t.Fatalf("the answer is not JSON: %s", body)
	}
	if typ, _ := ctrl["type"].(string); typ != "forward_refused" {
		t.Fatalf("after the grace was spent the retired credential was answered %q, want forward_refused", typ)
	}
}

// falsifying cell. Against the code at 47b6a38 it FAILS at the fleet-token
// assertion below — the presented fleet credential matches previous_token_fp and
// is admitted, so the rotated node is reachable with the credential rotation was
// supposed to retire on it.
func TestP3110F_RotationRetiresFleetToken(t *testing.T) {
	rig := p3153NewRig(t)

	const (
		relayID     = "p3110f-adopted-then-rotated"
		ownPrevID   = "p3110f-own-per-node-previous"
		ownPrevCred = "p3110f-credential-before-rotation"
	)
	fleetFP := tokenFingerprint("test-token")

	rec, minted := p3110fAdoptAndRotate(t, rig.srv, relayID)
	// The premise, named: before the fix this grace value IS the fleet
	// fingerprint (which is why the grace branch admitted the fleet token); after
	// it, the fleet token is retired at rotation so no grace value is written.
	// Either way the admission below must refuse — the assertion is the
	// behaviour, not the field.
	t.Logf("grace value after rotating an adopt-under-the-fleet-token node: previous_token_fp=%q (fleet fp %q)", rec.PreviousTokenFP, fleetFP)
	if rec.PreviousTokenFP != "" && rec.PreviousTokenFP != fleetFP {
		t.Fatalf("previous_token_fp=%q is neither empty nor the fleet fingerprint — this cell does not know which shape it is measuring", rec.PreviousTokenFP)
	}

	// THE FALSIFYING ASSERTION, live path: a holder of the shared fleet
	// credential presents it on the rotated id. It must be refused, because the
	// fleet token is precisely what rotation retired on this node.
	ctrl, closed := p3153Dial(t, rig.ts, relayID, "test-token")
	gotType, _ := ctrl["type"].(string)
	gotCode, _ := ctrl["code"].(string)
	t.Logf("rotated node + shared fleet token -> type=%q code=%q closed=%v reason=%v", gotType, gotCode, closed, ctrl["reason"])
	if gotType != "forward_refused" {
		t.Fatalf("after rotation a holder of the SHARED fleet token was answered %q on relay %s, want forward_refused — rotation must retire the fleet token as a principal on this node (previous_token_fp=%q IS the fleet fingerprint)", gotType, relayID, rec.PreviousTokenFP)
	}
	if gotCode != RefusalCredential {
		t.Fatalf("refusal code %q, want %q", gotCode, RefusalCredential)
	}
	if !closed {
		t.Errorf("the refusal did not close the socket — a refused registration must not stay live")
	}

	// The rotation's own outcome is not undone by the refusal.
	post, ok := p3153IdentityRecord(t, rig.dir, relayID)
	if !ok {
		t.Fatalf("the identity record for %s vanished", relayID)
	}
	t.Logf("record after the refused fleet token: token_fp=%q previous=%q scope=%q rotations=%d", post.TokenFP, post.PreviousTokenFP, post.TokenFPScope, post.CredentialRotations)
	if post.TokenFP != rec.TokenFP {
		t.Fatalf("the refusal REWROTE the rotation: token_fp=%q, want the minted %q", post.TokenFP, rec.TokenFP)
	}
	if post.TokenFPScope != CredentialScopePerNode {
		t.Fatalf("the rotated record reads scope=%q, want %q", post.TokenFPScope, CredentialScopePerNode)
	}

	// THE LEGITIMATE GRACE, second half: a node that rotated and presents its
	// OWN previous per-node credential is still admitted with the record's
	// fingerprint. Without this half, deleting the grace entirely would pass.
	const ownID = "p3110f-own-per-node-previous"
	p3142SeedCredential(rig.srv, ownID, ownPrevCred)
	ownConn := p3142RegisterPeer(t, rig.ts, ownID, ownPrevCred)
	defer ownConn.Close()
	ownRec, mintedOwn, err := rig.srv.rotateRelayCredential(ownID)
	if err != nil {
		t.Fatalf("%s: rotateRelayCredential: %v", ownID, err)
	}
	if ownRec.PreviousTokenFP != tokenFingerprint(ownPrevCred) {
		t.Fatalf("%s: PRECONDITION: previous_token_fp=%q, want the pre-rotation per-node credential's %q", ownID, ownRec.PreviousTokenFP, tokenFingerprint(ownPrevCred))
	}
	if ownRec.PreviousTokenFP == fleetFP {
		t.Fatalf("%s: PRECONDITION: this fixture's previous fp equals the fleet fp", ownID)
	}
	t.Logf("%s: rotated to %q (minted len %d), previous=%q — a per-node node's own grace, not the fleet's", ownID, ownRec.TokenFP, len(mintedOwn), ownRec.PreviousTokenFP)

	// Re-present the OLD (pre-rotation) per-node credential: the grace must
	// still admit it. It displaces the incumbent link, which is the same
	// behaviour the restart test observes.
	graceConn := p3142RegisterPeer(t, rig.ts, ownID, ownPrevCred)
	defer graceConn.Close()
	if got := p3142SessionFP(t, rig.srv, ownID); got != ownRec.TokenFP {
		t.Fatalf("%s: grace credential's session token_fp=%q, want the record's %q — the legit rotation grace must survive the fix", ownID, got, ownRec.TokenFP)
	}
	// And the fleet token is NOT admitted on that node either.
	ctrlOwn, _ := p3153Dial(t, rig.ts, ownID, "test-token")
	ownType, _ := ctrlOwn["type"].(string)
	t.Logf("%s + shared fleet token -> type=%q", ownID, ownType)
	if ownType != "forward_refused" {
		t.Fatalf("%s: the shared fleet token was answered %q on a per-node record, want forward_refused", ownID, ownType)
	}
	_ = minted
}
