package server

// P31-35 — the anonymous-name branch, closed on the DIRECT transport.
//
// The defect measured at e177bc5 (parent's scratch probe, not this unit's
// reading): P31-33 refused an empty advertised name only on the relay path
// (relay_ws.go:519). server_ws.go's arrival path had no such branch — it fell
// back to a0-<server hostname> and asked denyDecision("", agentID). The deny
// list holds BARE names, so that minted id can never match it. With
// p3120Deny("some-other-agent") in force, `p2104DialAgent(t, ts, "")`
// registered as a0-6f686fd8394e: a revoked agent that omits `name` still got
// in on the direct transport.
//
// Why the P31-33 cells did not catch it: TestP3133_NamelessAgentIsRefused opens
// a channel through p3120RelayRegistration — a relay harness. Nothing in
// p3133_refusal_leak_test.go drives server_ws.go's arrival path with an empty
// name, so a fix on a two-transport seam was proven on one transport.
//
// These three cells are that missing half. (1) is RED at e177bc5 and GREEN
// after; (2) and (3) are the negatives that would catch an over-blocking fix,
// and (3) additionally pins P31-32's named-revoked-direct contract.

import (
	"strings"
	"testing"
	"time"
)

// TestP3135_NamelessDirectAgentIsRefused is the acceptance cell. RED at
// e177bc5: the nameless direct client registers under the server-minted
// a0-<hostname>, an id no bare-name deny list can hold.
func TestP3135_NamelessDirectAgentIsRefused(t *testing.T) {
	srv, ts, cleanup := p2104Server(t)
	defer cleanup()

	// A deny list that exists and holds OTHER names: the cell only proves
	// anything when a revocation is genuinely in force.
	p3120Deny(t, srv, "some-other-agent")
	if !srv.revocationsInForce() {
		t.Fatal("PRECONDITION: revocationsInForce() is false with a deny-list entry seeded")
	}

	conn := p2104DialAgent(t, ts, "")
	defer conn.Close()

	env, ok := p3132ReadEnvelope(t, conn)
	if !ok {
		t.Fatalf("nameless direct client was closed without a named refusal — a revoked agent that " +
			"declares NO name is admitted under a0-<hostname>, an id the deny list cannot hold")
	}
	if env.Error.Code != RefusalAgentNameShape {
		t.Fatalf("nameless direct refusal code = %q, want %q", env.Error.Code, RefusalAgentNameShape)
	}
	if !strings.Contains(strings.ToLower(env.Error.Message), "name") {
		t.Fatalf("refusal message %q does not tell the client to set a name — the client cannot learn what to fix",
			env.Error.Message)
	}

	time.Sleep(100 * time.Millisecond) // let the arrival goroutine finish
	for _, rec := range srv.registry.ListAgents() {
		if strings.HasPrefix(rec.AgentID, "a0-") {
			t.Fatalf("nameless direct client registered as %q with a deny list in force — the minted "+
				"id is exactly the spelling the deny list cannot hold", rec.AgentID)
		}
	}
}

// TestP3135_NamelessDirectAgentAdmittedWhenNoDenyList is the NEGATIVE CONTROL
// and the answer to "what happens to an existing nameless direct client after
// upgrade": with no revocation in force there is nothing for a minted id to
// evade, so the backward-compatible a0-<hostname> admission stands. Green at
// e177bc5 and after; this is the cell that catches an over-blocking fix.
func TestP3135_NamelessDirectAgentAdmittedWhenNoDenyList(t *testing.T) {
	srv, ts, cleanup := p2104Server(t)
	defer cleanup()

	// Read the deny list itself, not the unit's helper: the precondition must
	// hold at e177bc5 too, or the control proves nothing there.
	if held := srv.revokedAgents.List(); len(held) != 0 {
		t.Fatalf("PRECONDITION: a deny list is in force on a fresh server (%v) — the control proves nothing", held)
	}
	if srv.revocationsInForce() {
		t.Fatal("PRECONDITION: revocationsInForce() is true on a fresh server")
	}

	conn := p2104DialAgent(t, ts, "")
	defer conn.Close()

	var minted string
	p2104Wait(t, "the nameless direct client to register under the server-minted id", func() bool {
		for _, rec := range srv.registry.ListAgents() {
			if strings.HasPrefix(rec.AgentID, "a0-") {
				minted = rec.AgentID
				return true
			}
		}
		return false
	})
	if !p3120AgentActive(srv, minted) {
		t.Fatalf("nameless direct client admitted as %q but not active — the minted-id fallback regressed",
			minted)
	}

	// And the socket is still usable: an admitted client was not answered with
	// a refusal frame it would have to interpret.
	conn.SetReadDeadline(time.Now().Add(150 * time.Millisecond))
	_, _, err := conn.ReadMessage()
	conn.SetReadDeadline(time.Time{})
	if err == nil {
		t.Fatalf("admitted nameless client %q was sent a frame on admission — the refusal path "+
			"leaked onto the backward-compatible admission", minted)
	}
}

// TestP3135_RevokedNamedDirectAgentStillRefused keeps P31-32's contract from
// regressing while the empty-name branch is added in front of it: a direct
// client that DOES advertise a revoked bare name is still refused, and still
// refused the way that cell pins — a silent close, not a payload. The empty-name
// branch above must not have replaced or answered for this path.
func TestP3135_RevokedNamedDirectAgentStillRefused(t *testing.T) {
	srv, ts, cleanup := p2104Server(t)
	defer cleanup()

	const bare = "p3135-revoked-named"
	p3120Deny(t, srv, bare)

	conn := p2104DialAgent(t, ts, bare)
	defer conn.Close()

	// Tolerate a named revocation refusal if one ever arrives (a payload), but
	// require the socket to be dead and the id unregistered. e177bc5 closes
	// silently and that stays the contract.
	conn.SetReadDeadline(time.Now().Add(2 * time.Second))
	_, _, _ = conn.ReadMessage() // any frame, or the close itself
	conn.SetReadDeadline(time.Time{})
	time.Sleep(100 * time.Millisecond)

	if p2104RegistryHas(srv, bare) {
		t.Fatalf("revoked named direct agent %q registered — P31-32's direct deny check regressed",
			bare)
	}
	if p3120AgentActive(srv, bare) {
		t.Fatalf("revoked named direct agent %q is active — P31-32's direct deny check regressed", bare)
	}

	// The socket must be closed, not merely quiet.
	conn.SetReadDeadline(time.Now().Add(2 * time.Second))
	_, _, err := conn.ReadMessage()
	conn.SetReadDeadline(time.Time{})
	if err == nil {
		t.Fatalf("revoked named direct agent %q holds an open socket — the refusal did not close it", bare)
	}
}
