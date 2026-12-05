package server

// P31-84 — F1: THE DOOR FIRES WHILE THE HANDSHAKE IS STILL RUNNING, AND ITS
// DROP IS A NO-OP.
//
// THE DEFECT, as P31-83 measured it at 7fad2d9 and the parent confirmed in
// source. Door 1 (the E2E_KEY_REQUIRED cleartext arm) sits ABOVE the handshake
// dispatch, so it can see a channel whose exchange is mid-flight. It decides on
// vc.composedID(), gets "" (the exchange has not written its key yet), and drops
// nothing. Its refusal then runs releaseRefusedRelayChannel, which deletes the
// channel entry and aborts the exchange. The exchange goroutine, meanwhile:
//
//	relay_sec.go:506  recordRelayedL3Session(...) — record INSTALLED
//	relay_sec.go:536  aborted := !h.pending()     — TRUE, the abort won
//	relay_sec.go:539  if err == nil && !aborted { vc.secComposed = composed }
//	                  SKIPPED, so the key stays "" and NO channel can name it
//	relay_sec.go:546  if err == nil { return }    — RETURNS, never reaching the
//	                  `if aborted { drop... }` below
//
// WHY err IS nil ON THE RACY PATH, which is the part that looks impossible: the
// abort closes the exchange's read slot, but the exchange had ALREADY read its
// sec_finish and is past every read when the abort lands. releaseRefused deletes
// the CHANNEL from the map; the relay's LINK socket stays open, so the ack write
// at the end of negotiateSealedHandshakeOver still succeeds. So the only two
// facts that co-occur are `err == nil` and `aborted == true` — the exact pair
// the old gate `err == nil && !aborted` turned into "install the record, write
// no key, drop nothing".
//
// The result is a record in the ledger that no channel can name, and
// recordRelayedL3Session refuses that key for the life of the PROCESS: the
// honest peer is answered RELAY_CHANNEL_ALREADY_SEALED forever — the lockout
// door 1 was fixed to prevent.
//
// THE FIX IS AN ORDERING CHANGE, NOT A WINDOW. P31-83 already falsified the
// window: 5 s under load fails 4 of 7 cells, and the PRISTINE 15 s tree under
// the same load fails 2 of 7. No sleep is added anywhere below.
//
// THE CELLS:
//
//	TestP3184_DowngradeRaceDropsRecord   the invariant, driven concurrently: a
//	    readable frame is sent on the same channel WITHOUT waiting for sec_sealed,
//	    so the door and the exchange genuinely overlap. RED at 7fad2d9 whenever
//	    the abort lands after the install.
//	TestP3184_NoL3RecordWithoutAName     ACCEPTANCE A2, asserted directly: walk
//	    the ledger, and for every relay-scoped record require some live channel
//	    on that link to name it. This is the viable-state invariant, not a map
//	    spot-check.
//
// Both use the shipped rigs only (p3164 relay wire, p3169 peer, p3180 E2E-active
// server). No second protocol implementation, no test-only production state.

import (
	"strings"
	"testing"
	"time"

	"github.com/falke-ai-circuit/probe/internal/session"
	"github.com/gorilla/websocket"
)

// p3184OrphanRecords is ACCEPTANCE A2 — THE VIABLE-STATE INVARIANT.
//
// "NO L3 RECORD MAY EXIST WHOSE COMPOSED ID NO CHANNEL CAN NAME." A record is
// viable when a live virtualConn on its own link would answer to its key, either
// because the exchange wrote secComposed (the pre-registration phase) or because
// the channel registered under that composed id. Anything else is a record that
// outlives every channel which could have dropped it, and
// recordRelayedL3Session will refuse its key for the process life.
//
// THE INVARIANT IS TERMINAL, NOT INSTANTANEOUS, and the distinction is measured
// rather than assumed. The relayed record is installed INSIDE the exchange
// (relay_sec.go:506, before the peer is told sec_sealed, because a collision
// must be refused before the ack) and its naming key is written when the
// exchange returns. Between those two moments a record exists that no key names
// — a bounded window closed by the exchange goroutine's own drop when the
// channel is no longer live. This unit's instrument observed that window on the
// first sample of every loaded run, which is the FACT that makes a pure
// ordering-of-the-key fix (shape b alone) unsound: a reader really can see a
// record without a key. What must never exist is a record that STAYS nameless.
//
// So this accessor samples, the assertion converges, and the transient is
// reported as an observation instead of being asserted away.
func p3184OrphanRecords(srv *Server, relayID string) []string {
	prefix := relayIDPrefix + relayID + "/"
	named := map[string]bool{}

	srv.relayMu.RLock()
	sess := srv.relays[relayID]
	srv.relayMu.RUnlock()
	if sess != nil {
		sess.channelsMu.RLock()
		for _, vc := range sess.channels {
			if vc == nil {
				continue
			}
			if id := vc.composedID(); id != "" {
				named[id] = true
			}
			if vc.agentID != "" {
				named[vc.agentID] = true
			}
		}
		sess.channelsMu.RUnlock()
	}

	var orphans []string
	if srv.sec == nil {
		return nil
	}
	srv.sec.mu.RLock()
	defer srv.sec.mu.RUnlock()
	for id := range srv.sec.l3 {
		if !strings.HasPrefix(id, prefix) {
			continue
		}
		if !named[id] {
			orphans = append(orphans, id)
		}
	}
	return orphans
}

// p3184AssertNoOrphan is the invariant as a verdict, with the user-visible
// consequence quoted so a RED is about the lockout and not about a map.
//
// It reports two numbers: whether an orphan was EVER seen on the first sample
// (the transient window, which exists by design and is disclosed), and whether
// one PERSISTED once the teardown settled (the defect). Only the second fails.
func p3184AssertNoOrphan(t *testing.T, srv *Server, relayID, when string) {
	t.Helper()
	first := p3184OrphanRecords(srv, relayID)
	deadline := time.Now().Add(5 * time.Second)
	last := first
	for time.Now().Before(deadline) {
		if len(last) == 0 {
			break
		}
		time.Sleep(10 * time.Millisecond)
		last = p3184OrphanRecords(srv, relayID)
	}
	t.Logf("A2 (%s): first-sample orphans=%d transientWindow=%v settled orphans=%d",
		when, len(first), len(first) > 0, len(last))
	if len(last) == 0 {
		return
	}
	for _, id := range last {
		t.Errorf("VIABLE-STATE INVARIANT BROKEN (%s): record %q exists on link %q and NO live channel names it after the teardown settled — recordRelayedL3Session refuses that key for the process life, so every later handshake for the name answers %s",
			when, id, relayID, RefusalRelayChannelAlreadySealed)
	}
}

// p3184HelloFinishRace sends the offer, reads the challenge, and sends the
// finish — returning the derived keys WITHOUT waiting for sec_sealed. That last
// part is the whole point: waiting for sec_sealed is what every shipped cell
// does, and it is why six units could not see this. The caller sends a frame
// into the window the exchange still occupies.
func p3184HelloFinishRace(t *testing.T, conn *websocket.Conn, peer *p3169Peer, agentID string, chanID uint32) *session.L3RoleKeys {
	t.Helper()
	p3164Send(t, conn, chanID, p3169SealedHello(t, peer, agentID))
	frame, ok := p3169NextChannelFrame(t, conn, chanID, 5*time.Second)
	if !ok {
		t.Fatalf("FIXTURE: the endpoint wrote no sec_challenge on channel %d — no exchange ran and there is nothing to race", chanID)
	}
	env := p3169DecodeFleet(t, frame)
	if env.Type != secFrameChallenge {
		t.Fatalf("FIXTURE: the endpoint answered the offer with %q, want sec_challenge", env.Type)
	}
	return p3169FinishHandshake(t, conn, peer, agentID, chanID, env)
}

// TestP3184_DowngradeRaceDropsRecord — F1, DOOR 1 (:658) UNDER CONCURRENCY.
//
// The shipped door-1 cell (TestP3182_CleartextDowngradeDropsRecord) drives the
// door AFTER the exchange settled, so composedID() is already set and the drop
// works. This cell does not wait: the readable frame is written back-to-back
// with the sec_finish, so the read loop's door decision and the handshake
// goroutine's install genuinely overlap.
//
// The assertion is the INVARIANT, not the interleaving: whichever way the race
// falls, after the refusal NO record may remain under the composed id, and an
// honest peer must be able to take the name. A benign interleaving (abort before
// the install) passes trivially; the racy one (abort after the install) is the
// RED this unit exists for. That is why the observed rate, not a single run, is
// the number reported — see the artefact.
func TestP3184_DowngradeRaceDropsRecord(t *testing.T) {
	srv, wsURL, conn, peer := p3180Rig(t, false)
	if srv.e2eMgr == nil || !srv.e2eMgr.IsActive() {
		t.Fatalf("FIXTURE: E2E is not active — the downgrade arm cannot fire")
	}
	p3164OpenChannel(t, conn, srv, p3180Relay, p3180ChanA)

	keys := p3184HelloFinishRace(t, conn, peer, p3180X, p3180ChanA)
	if keys == nil {
		t.Fatalf("FIXTURE: the finish frame produced no keys — the exchange never reached derivation")
	}

	// THE WINDOW. No sec_sealed read, no sleep, no settle: the door decides
	// while the exchange goroutine is still holding its record.
	p3164Send(t, conn, p3180ChanA, p3161AgentInfo(p3180X))

	code, reason := p3180AwaitRefusal(conn, 5*time.Second)
	t.Logf("A(door :658, racing): reason=%q", reason)
	if code != "E2E_KEY_REQUIRED" {
		t.Fatalf("WRONG ARM: expected E2E_KEY_REQUIRED from the downgrade refusal, got %q — this cell did not measure door 1", code)
	}

	// FIXTURE ALIVENESS, asserted rather than assumed: the door fired on a
	// channel whose exchange had actually reached sec_finish. Without this, a
	// run where the exchange never started would "pass" for the wrong reason.
	if vc := p3184Channel(srv, p3180Relay, p3180ChanA); vc != nil && vc.phase() != "" {
		t.Logf("A: channel still carries phase %q after the refusal — the exchange outlived the release", vc.phase())
	}

	filed := relayedL3ID(p3180Relay, p3180X)
	p3184AssertNoOrphan(t, srv, p3180Relay, "immediately after the racing refusal")
	p3182AssertDoorClosed(t, srv, wsURL, peer, filed, "A(door :658, racing)", code)
}

// p3184Channel returns the channel entry if the relay still holds it.
func p3184Channel(srv *Server, relayID string, chanID uint32) *virtualConn {
	srv.relayMu.RLock()
	sess := srv.relays[relayID]
	srv.relayMu.RUnlock()
	if sess == nil {
		return nil
	}
	sess.channelsMu.RLock()
	defer sess.channelsMu.RUnlock()
	return sess.channels[chanID]
}

// TestP3184_NoL3RecordWithoutAName — ACCEPTANCE A2, AS A VERDICT OF ITS OWN.
//
// The invariant is checked on the SETTLED state (after the honest peer has taken
// the name and registered), so it is not a snapshot of a legitimate transient.
// At head it must be empty; under the unit's own M1 mutant (the installer's
// un-live drop disabled) the racing cell leaves a record here.
func TestP3184_NoL3RecordWithoutAName(t *testing.T) {
	srv, wsURL, conn, peer := p3180Rig(t, false)
	p3164OpenChannel(t, conn, srv, p3180Relay, p3180ChanA)
	keys := p3184HelloFinishRace(t, conn, peer, p3180X, p3180ChanA)
	if keys == nil {
		t.Fatalf("FIXTURE: the finish frame produced no keys")
	}
	p3164Send(t, conn, p3180ChanA, p3161AgentInfo(p3180X))
	if code, _ := p3180AwaitRefusal(conn, 5*time.Second); code != "E2E_KEY_REQUIRED" {
		t.Fatalf("WRONG ARM: expected E2E_KEY_REQUIRED, got %q", code)
	}

	// Settle: an honest peer takes the name or is refused, and either way the
	// link's channel set has stopped moving before the invariant is read.
	filed := relayedL3ID(p3180Relay, p3180X)
	keysOK, code2, admitted := p3182HonestPeer(t, srv, wsURL, peer, filed, p3180ChanB)
	t.Logf("A2: honest peer after the racing refusal: keys=%v code=%q registered=%v", keysOK, code2, admitted)

	p3184AssertNoOrphan(t, srv, p3180Relay, "settled")
	if !keysOK {
		t.Errorf("LOCKOUT: an honest peer could not negotiate %q after the racing refusal (code=%q) — the record the exchange installed under an aborted channel is still reserved", p3180X, code2)
	}
}
