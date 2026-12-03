package server

// P31-54 — a per-node PRINCIPAL survives a restart.
//
// THE DEFECT THIS PINS SHUT, measured in P31-53's cells at b92a880. relaySecrets
// is IN-MEMORY ONLY (relay_identity.go init + the two write sites), so a restart
// forgot every per-node credential the server had ever verified. On the node's
// first reconnect after that restart, bindRelayIdentity's restart branch took the
// ADOPT path: it re-bound the record to WHATEVER the node presented and kept
// TokenFPScope reading "per-node". If what the node presented was the shared
// fleet token, the record landed at token_fp=4c5dc9b7 (the fleet fingerprint)
// while still claiming per-node: the label said per-node, the value named the
// fleet.
//
// WHY THAT MATTERED. assertedBy() answers from session.tokenFP, so a revocation
// claim's asserted_by IS that fingerprint. After one bounce every node was back
// on the fleet fingerprint, i.e. peer attribution evaporated on every restart,
// and P31-47's removal — which denies LESS — would fail OPEN whenever
// "some holder of the fleet token" stood in for a named peer.
//
// WHAT WAS BUILT (Option A, persist-what-verifies). The fingerprint already
// survives (`relay_identities.json`); it is a one-way handle, so the restart can
// reach the SAME verdict the live path reaches without the secret ever being
// written down: present a credential whose sha256[:8] equals the record's
// token_fp (or the rotation-grace previous_token_fp) and it is the node's own —
// admitted, verified=true, fingerprint unchanged. Present anything else and the
// registration is REFUSED with RELAY_CREDENTIAL_DENIED and NOTHING is written.
// Option A over Option B because the data needed to verify was already on disk:
// refusing re-adoption outright (B) would lock out every per-node node after
// every bounce, since a per-node credential cannot pass the /ws gate once
// relaySecrets is empty. B therefore needed A's persisted fingerprint anyway to
// avoid a deployment outage.
//
// THE BANK IS EXACTLY ONE FINGERPRINT WIDE. Two halves, both needed:
//   - the /ws gate admits a value that hashes to a persisted per-node record's
//     fp (isPersistedPerNodeCredential) — without it the node is 401'd before
//     bindRelayIdentity ever runs, and the verify path would be dead code only
//     reachable by the fleet token, i.e. by the defect itself;
//   - bindRelayIdentity then requires the presented value to hash to THAT id's
//     record, so the gate grants no relay id: a node presenting another node's
//     per-node credential is refused at registration (pinned below).
//
// THIS FILE IS THE RESTART BOUNDARY, not a single-process assertion. The rig is
// P31-53's own p3153RigOver/p3153Quiesce: the sockets close, the process's
// credential map dies with it, and a FRESH Server reads relay_identities.json
// back off disk. Nothing is faked — the restart half asserts, first, that the
// in-memory credential list is genuinely empty in the new process, so the
// admission it observes cannot be the old process's memory answering.
//
// WHAT THIS DOES NOT PROVE: no live credential rotation, no change to deny /
// removal / seq semantics, and no claim that the shipped default is per-peer —
// under the fleet token a fresh node still records scope "shared" (P31-53).

import (
	"encoding/json"
	"testing"
)

// p3154Restart closes every socket and returns a fresh Server over the SAME
// store directory — the P31-53 restart rig, named here so the boundary is one
// call and cannot drift from the cell that first measured the defect.
func p3154Restart(t *testing.T, rig *p3153Rig) *p3153Rig {
	t.Helper()
	p3153Quiesce(rig)
	return p3153RigOver(t, rig.dir)
}

// p3154CredentialCount reports how many credentials the LIVE process holds for
// a relay id. The restart half asserts this is 0 in the new process: a cell that
// cannot see the memory go away is not observing the boundary at all.
func p3154CredentialCount(srv *Server, relayID string) int {
	srv.relayIdentityMu.Lock()
	defer srv.relayIdentityMu.Unlock()
	return len(srv.relaySecrets[relayID])
}

// TestP3154_PerNodePrincipalSurvivesRestart is acceptance 1 and 2 for this unit.
//
// FALSIFICATION (performed, quoted in the artefact): make the restart branch
// re-adopt the presented credential regardless of stored scope — the b92a880
// behaviour — by replacing the per-node check with its negation. The fleet-token
// half below then reads peer_hello instead of forward_refused, the record reads
// the fleet fingerprint while claiming per-node, and this cell FAILS. If it
// still passed under that mutation the cell would not be a gate.
func TestP3154_PerNodePrincipalSurvivesRestart(t *testing.T) {
	rig := p3153NewRig(t)

	const (
		perNodeID   = "p3154-pernode-node"
		perNodeCred = "p3154-per-node-credential-durable"
		otherID     = "p3154-other-node"
		otherCred   = "p3154-per-node-credential-other"
	)
	fleetFP := tokenFingerprint("test-token")
	wantFP := tokenFingerprint(perNodeCred)
	if wantFP == fleetFP {
		t.Fatalf("test fixture collision: the per-node fingerprint equals the fleet one (%q)", fleetFP)
	}

	// Both ids get a distinct per-node credential, the state a rotation leaves.
	p3142SeedCredential(rig.srv, perNodeID, perNodeCred)
	p3142SeedCredential(rig.srv, otherID, otherCred)

	conn := p3142RegisterPeer(t, rig.ts, perNodeID, perNodeCred)
	defer conn.Close()
	conn2 := p3142RegisterPeer(t, rig.ts, otherID, otherCred)
	defer conn2.Close()

	// PRECONDITION, LIVE HALF: while the secret is in memory the credentials
	// list is non-empty and the session carries the per-node fingerprint. This
	// is the state P31-53's live half already pinned; asserted here so the
	// restart half is a comparison, not an assumption.
	if n := p3154CredentialCount(rig.srv, perNodeID); n == 0 {
		t.Fatalf("PRECONDITION: no credential in memory for %s before the restart", perNodeID)
	}
	if got := p3142SessionFP(t, rig.srv, perNodeID); got != wantFP {
		t.Fatalf("PRECONDITION: live session fingerprint %q, want the per-node credential's %q", got, wantFP)
	}

	// THE BOUNDARY.
	restarted := p3154Restart(t, rig)

	// THE MEMORY IS GONE — otherwise the admission below could be answered from
	// the old process's map and the cell would prove nothing about durability.
	if n := p3154CredentialCount(restarted.srv, perNodeID); n != 0 {
		t.Fatalf("the restarted process still holds %d credential(s) for %s — this is not a restart boundary", n, perNodeID)
	}
	pre, ok := p3153IdentityRecord(t, rig.dir, perNodeID)
	if !ok || pre.TokenFP != wantFP || pre.TokenFPScope != CredentialScopePerNode {
		t.Fatalf("PRECONDITION: the per-node record did not survive the restart as per-node: %+v (want fp %q)", pre, wantFP)
	}

	// (1) THE DEFECT'S EXACT SHAPE: after the restart, the same id presents the
	// SHARED fleet token. Before this unit it was ADMITTED and re-bound; now it
	// must be REFUSED with a named code and must write nothing.
	ctrl, closed := p3153Dial(t, restarted.ts, perNodeID, "test-token")
	gotType, _ := ctrl["type"].(string)
	gotCode, _ := ctrl["code"].(string)
	t.Logf("after restart, per-node record + shared fleet token -> type=%q code=%q closed=%v reason=%v", gotType, gotCode, closed, ctrl["reason"])
	if gotType != "forward_refused" {
		t.Fatalf("after a restart a per-node record presenting the SHARED fleet token was answered %q, want forward_refused — an admitted re-adoption re-binds the principal to the fleet on every bounce", gotType)
	}
	if gotCode != RefusalCredential {
		t.Fatalf("refusal code %q, want %q", gotCode, RefusalCredential)
	}
	if !closed {
		t.Errorf("the refusal did not close the socket — a refused registration must not stay live")
	}
	if rec, ok := p3153IdentityRecord(t, rig.dir, perNodeID); !ok {
		t.Fatalf("the refused re-adoption DELETED the identity record for %q", perNodeID)
	} else {
		t.Logf("record after the refusal: token_fp=%q scope=%q verified=%v", rec.TokenFP, rec.TokenFPScope, rec.TokenFPVerified)
		if rec.TokenFP != wantFP {
			t.Fatalf("the refused re-adoption REWROTE the record: token_fp=%q, want the fingerprint it was issued %q (scope %q)", rec.TokenFP, wantFP, rec.TokenFPScope)
		}
		if rec.TokenFPScope != CredentialScopePerNode {
			t.Fatalf("the refused re-adoption changed the scope to %q", rec.TokenFPScope)
		}
		// "Writes nothing" compared as a WHOLE RECORD, not field by field: the
		// verified flag is true here because it travelled from the ADOPTION (this
		// node's own credential was checked live, before the restart) and the
		// refusal did not touch it. Asserting verified==false would pin a value
		// the code never holds — P31-53's reload cell records the same fact.
		if rec != pre {
			t.Fatalf("the refused re-adoption changed the persisted record:\n before %+v\n after  %+v", pre, rec)
		}
	}

	// (2) THE NODE'S OWN CREDENTIAL IS ADMITTED AND KEEPS THE PER-NODE
	// PRINCIPAL. This is the half that fails if the /ws gate is not taught about
	// the persisted fingerprint: the node gets 401 at the upgrade and never
	// reaches bindRelayIdentity. p3142RegisterPeer fatals on a refused dial, so a
	// regression here surfaces as a dial error naming the status.
	ownConn := p3142RegisterPeer(t, restarted.ts, perNodeID, perNodeCred)
	defer ownConn.Close()

	gotFP := p3142SessionFP(t, restarted.srv, perNodeID)
	t.Logf("after restart, own credential -> session token_fp=%q (own %q, fleet %q)", gotFP, wantFP, fleetFP)
	if gotFP != wantFP {
		t.Fatalf("after a restart the admitted node's session carries token_fp=%q, want its own %q — the principal did not survive the process", gotFP, wantFP)
	}
	if gotFP == fleetFP {
		t.Fatalf("after a restart the per-node node carries the FLEET fingerprint %q: attribution collapsed to the fleet", fleetFP)
	}

	post, ok := p3153IdentityRecord(t, rig.dir, perNodeID)
	if !ok {
		t.Fatalf("the identity record vanished after the re-verification")
	}
	t.Logf("reloaded record after re-verification: token_fp=%q scope=%q verified=%v (its own %q, fleet %q)", post.TokenFP, post.TokenFPScope, post.TokenFPVerified, wantFP, fleetFP)
	if post.TokenFP != wantFP {
		t.Fatalf("the reloaded record reads token_fp=%q, want %q", post.TokenFP, wantFP)
	}
	if post.TokenFPScope != CredentialScopePerNode {
		t.Fatalf("the reloaded record reads scope=%q, want %q", post.TokenFPScope, CredentialScopePerNode)
	}
	// MEASURED, NOT ASSUMED: this process really did check a credential
	// (sha256 of the presented value against the persisted fp), so the flag is
	// live evidence here — unlike P31-53's reload cell, where it is merely the
	// value that travelled on disk.
	if !post.TokenFPVerified {
		t.Fatalf("the record reads verified=false after this process verified the presented credential against its fingerprint: %+v", post)
	}

	// (3) NO WIDENING. The gate now admits a persisted per-node credential; it
	// must not admit it as SOMEONE ELSE. A different id presenting this node's
	// credential is refused at registration, so the admission stays one
	// fingerprint wide and grants no relay id.
	cross, closedCross := p3153Dial(t, restarted.ts, otherID, perNodeCred)
	crossType, _ := cross["type"].(string)
	crossCode, _ := cross["code"].(string)
	t.Logf("cross-id: %s presenting %s's credential -> type=%q code=%q closed=%v", otherID, perNodeID, crossType, crossCode, closedCross)
	if crossType != "forward_refused" || crossCode != RefusalCredential {
		t.Fatalf("a relay id presenting another node's per-node credential was answered type=%q code=%q, want forward_refused/%s — the persisted-fingerprint admission widened admission to another id", crossType, crossCode, RefusalCredential)
	}

	// (4) THE LIVE REFUSAL IS UNCHANGED (P31-53 acceptance 2, no regression).
	// Now that the node's secret is back in memory the live mismatch branch
	// answers, and it must answer the same way it did at b92a880.
	ctrlLive, _ := p3153Dial(t, restarted.ts, perNodeID, "test-token")
	liveType, _ := ctrlLive["type"].(string)
	liveCode, _ := ctrlLive["code"].(string)
	t.Logf("live (secret in memory) per-node record + shared token -> type=%q code=%q", liveType, liveCode)
	if liveType != "forward_refused" || liveCode != RefusalCredential {
		t.Fatalf("the LIVE refusal regressed: type=%q code=%q, want forward_refused/%s", liveType, liveCode, RefusalCredential)
	}
}

// TestP3154_RotationGraceSurvivesRestart pins the second half of what a restart
// must remember: a node mid-rotation presents the PREVIOUS credential, and a
// restart between the push and the reconnect must not lock it out. The live path
// already accepts current-or-previous; the restart path must not be narrower.
//
// It also pins the direction of the grace: the admitted previous credential is
// restored in memory, but the RECORD keeps the newly minted fingerprint — a
// reconnect must not roll the record backwards to a credential the operator has
// already replaced.
func TestP3154_RotationGraceSurvivesRestart(t *testing.T) {
	rig := p3153NewRig(t)

	const (
		relayID = "p3154-rotated-node"
		oldCred = "p3154-credential-before-rotation"
		newCred = "p3154-credential-after-rotation"
	)
	p3142SeedCredential(rig.srv, relayID, oldCred)
	conn := p3142RegisterPeer(t, rig.ts, relayID, oldCred)
	defer conn.Close()

	// Rotate in process, exactly as the operator's rotate endpoint does: the
	// record now carries the new fingerprint and the old one as grace.
	rec, minted, err := rig.srv.rotateRelayCredential(relayID)
	if err != nil {
		t.Fatalf("rotateRelayCredential: %v", err)
	}
	if minted != newCred {
		// The minted value is generated, not the fixture: seed the fixture under
		// the minted fingerprint instead of asserting a specific string.
		t.Logf("rotate minted a generated credential (fp %q); using it in place of the %q fixture", rec.TokenFP, newCred)
	}
	wantFP := rec.TokenFP
	prevFP := rec.PreviousTokenFP
	if prevFP != tokenFingerprint(oldCred) {
		t.Fatalf("PRECONDITION: previous_token_fp=%q, want the pre-rotation credential's %q", prevFP, tokenFingerprint(oldCred))
	}

	restarted := p3154Restart(t, rig)
	if n := p3154CredentialCount(restarted.srv, relayID); n != 0 {
		t.Fatalf("the restarted process still holds %d credential(s) for %s — not a restart boundary", n, relayID)
	}

	// The node that missed the push presents the OLD credential. It is ADMITTED
	// (the grace fp is on the record) and its session carries the RECORD's
	// fingerprint — the same value the live path yields (bindRelayIdentity
	// returns rec.TokenFP on every accept), so a restart does not silently
	// re-label a grace reconnect with the pre-rotation fp.
	graceConn := p3142RegisterPeer(t, restarted.ts, relayID, oldCred)
	defer graceConn.Close()
	t.Logf("after restart, rotation-grace credential (fp %q) -> session token_fp=%q (record %q)", prevFP, p3142SessionFP(t, restarted.srv, relayID), wantFP)
	if got := p3142SessionFP(t, restarted.srv, relayID); got != wantFP {
		t.Fatalf("the grace credential's session fingerprint is %q, want the record's %q (the live path reports the record fp on accept; a divergence here would mean the restart path relabels a grace link)", got, wantFP)
	}
	post, ok := p3153IdentityRecord(t, rig.dir, relayID)
	if !ok {
		t.Fatalf("the record vanished after the grace re-verification")
	}
	t.Logf("record after grace re-verification: token_fp=%q previous=%q scope=%q verified=%v", post.TokenFP, post.PreviousTokenFP, post.TokenFPScope, post.TokenFPVerified)
	if post.TokenFP != wantFP {
		t.Fatalf("the grace reconnect ROLLED THE RECORD BACK: token_fp=%q, want the minted %q — a node that has not yet taken the new credential must not undo the rotation", post.TokenFP, wantFP)
	}
	if !post.TokenFPVerified {
		t.Fatalf("the grace reconnect left verified=false after this process checked the presented credential against previous_token_fp")
	}

	// And the fleet token is still refused on this id after the grace path ran.
	ctrl, _ := p3153Dial(t, restarted.ts, relayID, "test-token")
	if typ, _ := ctrl["type"].(string); typ != "forward_refused" {
		t.Fatalf("after the grace path the shared token was answered %q on a per-node record, want forward_refused", typ)
	}
	raw, err := json.Marshal(post)
	if err != nil {
		t.Fatalf("marshal record for the log: %v", err)
	}
	t.Logf("record as a restart would read it: %s", raw)
}
