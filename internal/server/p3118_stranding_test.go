package server

// P31-118 — a grace reconnect must not lock the node out of its OWN current
// credential.
//
// THE DEFECT THIS CELL MEASURES (P31-110F gate finding A2, reproduced here as a
// cell). A relay rotates, misses the credential_rotate push, and the server
// restarts. relaySecrets is in memory only, so the list for that id is empty and
// the restart branch runs. If the node arrives on its PREVIOUS credential, the
// branch admits it (rotation grace) and rewrites the list as exactly that
// presented value (`relay_identity.go`, restart branch: `[]string{candidate}`).
// The live admit loop then compares ONLY against that list, so the node's
// CURRENT credential — the one the operator minted and the record names — is
// refused with RELAY_CREDENTIAL_DENIED until one more bounce empties the list
// again and the restart branch gets a second look.
//
// Measured by the gate at HEAD and at base 47b6a38, i.e. PRE-EXISTING:
//
//	step 4 (previous credential after restart): admitted; in_memory_len=1
//	step 5 (CURRENT credential, same process):  forward_refused RELAY_CREDENTIAL_DENIED
//	step 6 (same CURRENT credential, one more bounce): peer_hello
//
// WHY IT COSTS: the relay's credential is memory-only on the node side too, so
// the only value it can hold is what the push gave it (or the value it arrived
// with). A lost push plus a bounce therefore leaves the operator's new
// credential unusable on a node that is otherwise healthy — an outage that
// reads as a credential failure.
//
// WHAT THIS CELL PINS, in order, all in ONE process after ONE restart:
//
//	(4) the previous credential is ADMITTED and the list narrows to one entry
//	    (the cause, asserted so a future change that stops narrowing is visible);
//	(5) the CURRENT credential is ADMITTED in that same process — the defect;
//	(6) control: after one more bounce the same current credential is still
//	    admitted, so a failure at (5) is not a bad credential or a dead server.
//
// WHAT THIS DOES NOT DO: it does not rotate a live deployment credential, does
// not bounce a container, and does not re-assert P31-110F's own guarantees
// (item 3 of this unit's acceptance re-runs those cells). The two negative
// cells below do NOT restate P31-110F: they pin the LIMITS that make the
// admission widening safe, which is a different property from "the fleet door
// stays shut on the paths P31-110F measured".

import (
	"encoding/json"
	"os"
	"testing"
)

// TestP3118_CurrentCredentialAdmittedAfterGraceReconnect is acceptance item 1:
// FAILS at 47b6a38/e4caa86 (step 5 answers forward_refused/RELAY_CREDENTIAL_DENIED),
// PASSES once the live admit loop can recognise the record's own current
// credential by fingerprint.
func TestP3118_CurrentCredentialAdmittedAfterGraceReconnect(t *testing.T) {
	rig := p3153NewRig(t)

	const (
		relayID = "p3118-stranded-node"
		oldCred = "p3118-credential-before-rotation"
	)
	if tokenFingerprint(oldCred) == tokenFingerprint("test-token") {
		t.Fatalf("fixture collision: the pre-rotation credential hashes to the fleet fingerprint")
	}

	// A node holding its OWN per-node credential, then the operator's rotate.
	// The push is then assumed LOST (that is the premise: nothing else changes).
	p3142SeedCredential(rig.srv, relayID, oldCred)
	conn := p3142RegisterPeer(t, rig.ts, relayID, oldCred)
	defer conn.Close()

	rec, minted, err := rig.srv.rotateRelayCredential(relayID)
	if err != nil {
		t.Fatalf("rotateRelayCredential: %v", err)
	}
	if minted == "" || tokenFingerprint(minted) != rec.TokenFP {
		t.Fatalf("PRECONDITION: rotation minted %q whose fingerprint is not the record's token_fp %q", minted, rec.TokenFP)
	}
	if rec.PreviousTokenFP != tokenFingerprint(oldCred) {
		t.Fatalf("PRECONDITION: previous_token_fp=%q, want the pre-rotation credential's %q", rec.PreviousTokenFP, tokenFingerprint(oldCred))
	}
	t.Logf("premise: rotated to token_fp=%q previous=%q, and the credential_rotate push is assumed LOST", rec.TokenFP, rec.PreviousTokenFP)

	// THE BOUNDARY.
	restarted := p3154Restart(t, rig)
	if n := p3154CredentialCount(restarted.srv, relayID); n != 0 {
		t.Fatalf("the restarted process still holds %d credential(s) for %s — this is not a restart boundary", n, relayID)
	}
	t.Logf("after restart: in_memory_len=0, record token_fp=%q previous=%q", rec.TokenFP, rec.PreviousTokenFP)

	// (4) THE GRACE RECONNECT. The node arrives on the credential it still holds,
	// because the push never landed. Admitted — this is the grace, not the bug.
	graceConn := p3142RegisterPeer(t, restarted.ts, relayID, oldCred)
	defer graceConn.Close()
	n4 := p3154CredentialCount(restarted.srv, relayID)
	fp4 := p3142SessionFP(t, restarted.srv, relayID)
	t.Logf("step 4 (previous credential after restart): admitted; in_memory_len=%d session_token_fp=%q (current %q)", n4, fp4, rec.TokenFP)
	if n4 == 0 {
		t.Fatalf("PRECONDITION: step 4 was admitted but the restarted process holds no credential for %s — this cell is not measuring the narrowing it is about", relayID)
	}
	if fp4 != rec.TokenFP {
		t.Fatalf("step 4's session carries token_fp=%q, want the record's %q — a grace reconnect must not re-label the link with the pre-rotation fingerprint", fp4, rec.TokenFP)
	}

	// (5) THE DEFECT. The node now presents the CURRENT credential in the SAME
	// process: the one the record names, that the /ws gate admits by fingerprint
	// (isPersistedPerNodeCredential), and that the operator minted. It must be
	// ADMITTED. Before this unit the live loop compared only against the
	// narrowed list, so this answered forward_refused/RELAY_CREDENTIAL_DENIED.
	ctrl, closed := p3153Dial(t, restarted.ts, relayID, minted)
	gotType, _ := ctrl["type"].(string)
	gotCode, _ := ctrl["code"].(string)
	t.Logf("step 5 (CURRENT credential, same process): type=%q code=%q closed=%v in_memory_len=%d", gotType, gotCode, closed, p3154CredentialCount(restarted.srv, relayID))
	if gotType == "forward_refused" && gotCode == RefusalCredential {
		t.Fatalf("step 5: the CURRENT credential was refused (%s) on its own record after a grace reconnect — the node is locked out of the credential the operator minted until another bounce empties the list. in_memory_len=%d, record token_fp=%q", RefusalCredential, p3154CredentialCount(restarted.srv, relayID), rec.TokenFP)
	}
	if gotType != "peer_hello" {
		t.Fatalf("step 5: the CURRENT credential was answered %q, want peer_hello (a refusal or any other frame means this cell did not measure admission)", gotType)
	}
	// `closed` is NOT asserted for an accepted registration: p3153Dial reads once
	// with a 500 ms deadline, so a timeout (the server says nothing more on a
	// live link) and a hang-up are indistinguishable there. It is a refusal
	// signal only — P31-110F's cells use it that way. Logged, not pinned.
	t.Logf("step 5 admission: closed=%v (informational; a read deadline expires on any live accepted link)", closed)
	if got := p3142SessionFP(t, restarted.srv, relayID); got != rec.TokenFP {
		t.Fatalf("step 5: the admitted session carries token_fp=%q, want the record's %q", got, rec.TokenFP)
	}
	if post, ok := p3153IdentityRecord(t, rig.dir, relayID); !ok || post.TokenFP != rec.TokenFP {
		t.Fatalf("step 5: the record was rewritten by the admission: %+v (want token_fp %q)", post, rec.TokenFP)
	} else {
		t.Logf("step 5 record after admission: token_fp=%q previous=%q verified=%v", post.TokenFP, post.PreviousTokenFP, post.TokenFPVerified)
	}

	// (6) CONTROL. One more bounce and the same credential is admitted — the
	// behaviour the operator is currently told to use. Present on both sides of
	// the fix, which is what makes it a control: it shows the credential itself
	// is good, so a failure at (5) is the stranding and nothing else.
	bounced := p3154Restart(t, restarted)
	if n := p3154CredentialCount(bounced.srv, relayID); n != 0 {
		t.Fatalf("the second bounce did not empty the credential list (%d entries) — not a restart boundary", n)
	}
	ctrl6, _ := p3153Dial(t, bounced.ts, relayID, minted)
	gotType6, _ := ctrl6["type"].(string)
	t.Logf("step 6 (same CURRENT credential after one more bounce): type=%q", gotType6)
	if gotType6 != "peer_hello" {
		t.Fatalf("step 6: after a bounce the CURRENT credential was answered %q, want peer_hello — the control that proves the credential is not the variable", gotType6)
	}
}

// TestP3118_FleetExclusionRefusesFleetFingerprintRecord pins the FIRST limit on
// the admission widening: `admitByRecord` must carry
// `rec.TokenFP != tokenFingerprint(s.token)` (relay_identity.go:403).
//
// THE STATE, and why it is built here rather than driven through the public
// surface. `admitByRecord` admits a value that hashes to the record's CURRENT
// fingerprint. The exclusion only matters when that current fingerprint IS the
// fleet token's, i.e. a per-node record whose grace is the node's own prior
// credential. No public surface mints that record — adopt forces `scope=shared`
// for the fleet value, rotation mints a random per-node credential — so the
// record is written to disk directly, exactly as the P31-118 gate's attack 1
// wrote it. Everything after the write is the product's own path: a restart, a
// grace reconnect on the node's own previous credential (the restart branch
// admits it and narrows the list away from the fleet fingerprint), then the
// fleet token presented on that id.
//
// WHAT IT ASSERTS: the fleet token is REFUSED with RELAY_CREDENTIAL_DENIED. It
// is refused at head only because of :403 — `presentedIsCurrent` is true by
// construction here and the scope is per-node, so the exclusion is the only
// conjunct that can refuse.
//
// FALSIFICATION (performed with `go test -overlay`, quoted in the unit
// artefact): delete the `rec.TokenFP != tokenFingerprint(s.token)` conjunct and
// this cell FAILS — `type="peer_hello"`, the fleet token admitted as this node
// by fingerprint. Before this cell existed, that mutation left the whole
// targeted set green.
func TestP3118_FleetExclusionRefusesFleetFingerprintRecord(t *testing.T) {
	rig := p3153NewRig(t)

	const (
		relayID  = "p3118r-fleet-fp-record"
		prevCred = "p3118r-own-previous-credential"
	)
	fleetFP := tokenFingerprint("test-token")
	ownFP := tokenFingerprint(prevCred)
	if ownFP == fleetFP {
		t.Fatalf("fixture collision: the node's own credential hashes to the fleet fingerprint")
	}

	// The record: per-node, current fingerprint IS the fleet's, grace is the
	// node's own prior credential. Reachable on disk only (see the doc comment).
	doc := relayIdentityDoc{Relays: []RelayIdentity{{
		ID:                  relayID,
		TokenFP:             fleetFP,
		PreviousTokenFP:     ownFP,
		TokenFPScope:        CredentialScopePerNode,
		TokenFPVerified:     true,
		CredentialRotations: 1,
		IssuedAt:            "2026-12-06T00:00:00Z",
		RotatedAt:           "2026-12-06T00:00:01Z",
	}}}
	raw, err := json.Marshal(doc)
	if err != nil {
		t.Fatalf("marshal record: %v", err)
	}
	if err := os.WriteFile(p3153IdentityPath(rig.dir), raw, 0o600); err != nil {
		t.Fatalf("write record: %v", err)
	}

	restarted := p3154Restart(t, rig)
	if n := p3154CredentialCount(restarted.srv, relayID); n != 0 {
		t.Fatalf("the restarted process holds %d credential(s) for %s — this is not a restart boundary", n, relayID)
	}

	// The grace reconnect: the node arrives on the credential it still holds.
	// The restart branch admits it through matchesPrevious (own fp, not the
	// fleet's) and narrows the live list to exactly that value — so the fleet
	// token is now absent from the list, which is what makes the next dial a
	// record-only decision.
	grace := p3142RegisterPeer(t, restarted.ts, relayID, prevCred)
	defer grace.Close()
	if n := p3154CredentialCount(restarted.srv, relayID); n != 1 {
		t.Fatalf("PRECONDITION: after the grace reconnect the rewrite left %d credential(s), want exactly the 1 the restart branch writes", n)
	}

	ctrl, closed := p3153Dial(t, restarted.ts, relayID, "test-token")
	gotType, _ := ctrl["type"].(string)
	gotCode, _ := ctrl["code"].(string)
	t.Logf("fleet token on a per-node record whose current fp IS the fleet fp, list narrowed: type=%q code=%q closed=%v list_len=%d",
		gotType, gotCode, closed, p3154CredentialCount(restarted.srv, relayID))
	if gotType != "forward_refused" || gotCode != RefusalCredential {
		t.Fatalf("the FLEET token was admitted as %s (type=%q code=%q closed=%v): `admitByRecord` admitted a value by a fingerprint that names the fleet, so `rec.TokenFP != tokenFingerprint(s.token)` is not holding on this path",
			relayID, gotType, gotCode, closed)
	}
}

// TestP3118_SharedScopeRecordNotAdmittedByRecord pins the SECOND limit:
// `admitByRecord` must require `rec.TokenFPScope == CredentialScopePerNode`
// (relay_identity.go:402).
//
// WHAT A SHARED RECORD MEANS: its fingerprint names the fleet, not one node
// (relay_identity.go:50-57). admitByRecord exists to prove a NODE holds its own
// credential; a fleet-scope fingerprint proves only that the presenter holds a
// fleet-level secret, so it must not admit a registration to a specific id by
// fingerprint.
//
// THE STATE. A shared-scope record whose current fp names a server-level extra
// token (`SetExtraTokens` — a real operator surface, and one the /ws gate admits
// ahead of any relay logic), with the in-memory list for that id narrowed onto a
// different value so the list walk cannot admit it. The record is written to
// disk because no public surface mints a shared record naming a non-primary
// server credential (adopt labels every non-primary credential per-node); the
// narrowing is a direct list write (p3142SeedCredential) because relaySecrets
// has no on-disk writer. Both halves are state construction, not product
// behaviour — stated here so nobody reads this cell as evidence that the state
// is reachable in the field.
//
// WHAT IT ASSERTS: the presentation is REFUSED with RELAY_CREDENTIAL_DENIED.
// With the scope conjunct in place the record-only evidence is unavailable and
// the narrowed list has no match, so the refusal is the complete decision.
//
// FALSIFICATION (performed with `go test -overlay`, quoted in the unit
// artefact): delete the `rec.TokenFPScope == CredentialScopePerNode` conjunct
// and this cell FAILS — `type="peer_hello"`, a fleet-scope fingerprint admitting
// a registration to one id. Before this cell existed, that mutation left the
// whole targeted set green.
func TestP3118_SharedScopeRecordNotAdmittedByRecord(t *testing.T) {
	rig := p3153NewRig(t)

	const (
		relayID      = "p3118r-shared-scope-record"
		fleetCred    = "p3118r-server-level-extra-token"
		narrowedCred = "p3118r-narrowed-list-credential"
	)
	fpFleet := tokenFingerprint(fleetCred)
	if fpFleet == tokenFingerprint("test-token") || fpFleet == tokenFingerprint(narrowedCred) {
		t.Fatalf("fixture collision between the extra token, the primary token and the narrowed credential")
	}

	doc := relayIdentityDoc{Relays: []RelayIdentity{{
		ID:              relayID,
		TokenFP:         fpFleet,
		TokenFPScope:    CredentialScopeShared,
		TokenFPVerified: false,
		IssuedAt:        "2026-12-06T00:00:00Z",
	}}}
	raw, err := json.Marshal(doc)
	if err != nil {
		t.Fatalf("marshal record: %v", err)
	}
	if err := os.WriteFile(p3153IdentityPath(rig.dir), raw, 0o600); err != nil {
		t.Fatalf("write record: %v", err)
	}

	restarted := p3154Restart(t, rig)
	// The presented value must pass the /ws gate before bindRelayIdentity can be
	// asked anything; an extra server token is admitted by isValidToken, so the
	// socket upgrades and the decision under test is the binding one.
	restarted.srv.SetExtraTokens([]string{fleetCred})
	// The narrowed list: a different credential in force for this id.
	p3142SeedCredential(restarted.srv, relayID, narrowedCred)

	rec, ok := p3153IdentityRecord(t, restarted.dir, relayID)
	if !ok {
		t.Fatalf("PRECONDITION: the restarted process did not read the shared record back off disk")
	}
	t.Logf("record at dial time: token_fp=%q scope=%q, list_len=%d", rec.TokenFP, rec.TokenFPScope, p3154CredentialCount(restarted.srv, relayID))

	ctrl, closed := p3153Dial(t, restarted.ts, relayID, fleetCred)
	gotType, _ := ctrl["type"].(string)
	gotCode, _ := ctrl["code"].(string)
	t.Logf("shared-scope record, its own credential presented with the list narrowed: type=%q code=%q closed=%v", gotType, gotCode, closed)
	if gotType != "forward_refused" || gotCode != RefusalCredential {
		t.Fatalf("a SHARED-scope record admitted a registration by fingerprint (type=%q code=%q closed=%v, scope=%q): a fleet-scope fingerprint proves no node identity, so `rec.TokenFPScope == CredentialScopePerNode` is not holding",
			gotType, gotCode, closed, rec.TokenFPScope)
	}
}
