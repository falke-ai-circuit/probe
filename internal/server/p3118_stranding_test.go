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
// not bounce a container, and makes no claim about the fleet token (P31-110F
// stays the cell for that; item 3 of this unit's acceptance re-runs it).

import (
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
