package server

// P31-87 — THE OWNERSHIP TOKEN AT THE ABORT DROP (relay_sec.go, the one
// `dropL3SessionOwnedBy` call at the end of runRelayedHandshake).
//
// THE FINDING THIS CELL ANSWERS. P31-86's M-C replaced that token with the
// token-less dropL3Session and left 37 of 37 cells GREEN. The only existing
// token cell, TestP3180_OwnershipTokenStopsOverDrop, reaches the drop at
// channel_close (:1644), not this one. So the token guarding the drop that
// carries the whole F1 property was load-bearing by argument and proven by
// nothing.
//
// WHY THIS ARRANGEMENT, AND NOT A RACE. Reaching the drop with a LIVE record
// installed under the same composed id is impossible by construction: a second
// install under an existing record is refused outright
// (recordRelayedL3Session -> RELAY_CHANNEL_ALREADY_SEALED), so the replacement
// cannot exist while the aborted channel's own record is still there. The one
// deterministic order is therefore:
//
//	1. A offers and stops at sec_challenge. Its exchange is live, has installed
//	   nothing, and is blocked in readEnvelope on the handshake's done channel.
//	2. B — the live replacement — negotiates the SAME name. It installs the
//	   record under relay/<link>/<name>. Nothing competes with it, because A
//	   installed nothing.
//	3. A's channel is closed. channel_close deletes the entry and calls
//	   vc.abort(), which closes A's done channel. A's exchange cannot proceed
//	   before that close — it is blocked on exactly that channel — so
//	   `aborted := !h.pending()` is TRUE deterministically, not racily, and A's
//	   goroutine arrives at the un-gated drop holding B's record's composed id.
//
// At that instant the record under `composed` belongs to a different
// *virtualConn. dropL3SessionOwnedBy refuses (the record's negotiating
// transport is B, not A) and B's keys survive; the token-less dropL3Session
// deletes them and this cell goes RED.
//
// THE FIXTURE IS ALIVE IN THE SENSE THAT MATTERS: A's exchange really started
// (it read a sec_challenge the endpoint minted), and B really holds the record
// (recB is read from the ledger, not assumed). What this cell does NOT prove by
// itself is that A's goroutine reached the drop — if it stopped one line
// earlier, the GREEN would look identical. That proof is the mutant: with the
// token removed this cell is RED and no other cell moves. A cell that could not
// reach the drop would leave the mutant green, which is exactly the state
// P31-86 measured before this unit.

import (
	"testing"
	"time"
)

func TestP3187_AbortDropLeavesReplacementRecord(t *testing.T) {
	srv, _, conn, peer := p3180Rig(t, false)
	filed := relayedL3ID(p3180Relay, p3180X)

	// 1. A offers, reads the challenge, and never sends sec_finish: its
	// exchange is live and blocked, holding no record.
	p3164OpenChannel(t, conn, srv, p3180Relay, p3180ChanA)
	p3164Send(t, conn, p3180ChanA, p3169SealedHello(t, peer, p3180X))
	frame, ok := p3169NextChannelFrame(t, conn, p3180ChanA, 5*time.Second)
	if !ok {
		t.Fatalf("FIXTURE: the endpoint wrote no sec_challenge on channel %d — no exchange is in flight and there is no abort to drive", p3180ChanA)
	}
	if env := p3169DecodeFleet(t, frame); env.Type != secFrameChallenge {
		t.Fatalf("FIXTURE: the endpoint answered the offer with %q, want sec_challenge", env.Type)
	}
	if rec := srv.l3Session(filed); rec != nil {
		t.Fatalf("FIXTURE: channel A's unfinished exchange already installed a record under %q — the replacement could not be installed and this cell would measure nothing", filed)
	}

	// 2. The live replacement takes the same composed id.
	p3164OpenChannel(t, conn, srv, p3180Relay, p3180ChanB)
	if keys := p3172Negotiate(t, conn, peer, p3180X, p3180ChanB); keys == nil {
		t.Fatalf("FIXTURE: the replacement channel did not negotiate")
	}
	recB := srv.l3Session(filed)
	if recB == nil {
		t.Fatalf("FIXTURE: the replacement installed no record under %q", filed)
	}
	t.Logf("arranged: replacement holds the record %q; A is still handshaking on channel %d", filed, p3180ChanA)

	// 3. A's channel closes: channel_close deletes the entry, then aborts the
	// exchange, which is the only reach into the drop under test.
	p3172SendClose(t, conn, p3180Relay, p3180ChanA)

	// Bounded settle for A's goroutine. It cannot run before the abort closes
	// its done channel, and the abort happened synchronously above; this window
	// is for the goroutine to be scheduled, not for a race to fall. A nil read
	// inside the window is the failure, reported at once.
	deadline := time.Now().Add(5 * time.Second)
	var got *sealedL3Session
	for {
		got = srv.l3Session(filed)
		if got == nil {
			t.Errorf("OVER-DROP at the abort drop: the aborted channel's un-gated drop took the replacement channel's live record %q — its exchange never installed anything, so it owned nothing here (the ownership token did not stop it)", filed)
			return
		}
		if time.Now().After(deadline) {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	if got != recB {
		t.Errorf("the record under %q is no longer the replacement's: got %p want %p", filed, got, recB)
	}
	t.Logf("B: after the aborted channel's drop ran, replacementRecordSurvived=true")
}
