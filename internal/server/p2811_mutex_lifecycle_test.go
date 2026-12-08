package server

// P28-11 (B1) — a refused arrival must not strip a LIVE connection's mutex.
//
// The arrival path arms connWriteLock BEFORE forwardArrival so the deliver
// closure cannot race the pong path (P28-09, ordering still correct).
// connWriteLock returns an EXISTING mutex when one is already registered for
// the agent id: a reconnect, a duplicate name, or a lingering half-open
// socket. The refusal branch then deleted that entry unconditionally, so a
// second dial sharing the name of a live local connection — under a forwarding
// policy whose uplink cannot be dialled — left the FIRST, still-live socket in
// s.conns with no connWriteMu entry. Its pong path falls to the unlocked branch
// (server_ws.go, `mu == nil` → bare WriteMessage) and writeToAgentLocked does
// the same on the next command: two goroutines writing one socket with no
// serialisation, which is the gorilla flushFrame panic this unit family exists
// to remove, reachable from ordinary reconnect behaviour.
//
// The cell asserts the invariant, not the symptom: after the refused arrival,
// the live connection is still in s.conns, still owns the SAME mutex instance,
// and resolveAgentTransport still resolves it as a lockable direct transport.

import (
	"encoding/json"
	"testing"
	"time"

	"github.com/falke-ai-circuit/probe/internal/protocol"
)

func TestP2811_RefusedArrivalKeepsLiveConnMutex(t *testing.T) {
	srv, ts, cleanup := p2104Server(t)
	defer cleanup()

	// Sealed dials on both sides of the refusal: an unsealed hello would be
	// refused earlier, at the plaintext-hello gate, and never reach the
	// arrival/forward path this cell is about.
	srv.SetE2E("test-token", true)
	// Port 1 on loopback is refused by the kernel immediately, so the second
	// arrival fails inside ForwardAgent — the refusal branch under test —
	// rather than later on the wire.
	srv.SetUplinkForwardTarget("ws://127.0.0.1:1", "test-token")

	live := p2809Open(t, ts, "dup-a")
	defer live.conn.Close()

	p2104Wait(t, "first dial registered locally", func() bool {
		srv.mu.RLock()
		defer srv.mu.RUnlock()
		_, ok := srv.conns["dup-a"]
		return ok && srv.connWriteMu["dup-a"] != nil
	})

	srv.mu.RLock()
	liveConn := srv.conns["dup-a"]
	beforeMu := srv.connWriteMu["dup-a"]
	srv.mu.RUnlock()
	if beforeMu == nil {
		t.Fatalf("first dial registered with no write mutex — the arrival path did not arm it")
	}

	// The live connection's policy becomes forwarding; the arrival of a
	// second client under the same name now takes the refusal branch.
	srv.SetForwardPolicy("dup-a", PolicyRelayAll)

	dup, err := p2809Dial(ts.URL, "dup-a")
	if err != nil {
		t.Fatalf("second sealed dial of dup-a: %v", err)
	}
	defer dup.conn.Close()

	dup.conn.SetReadDeadline(time.Now().Add(10 * time.Second))
	_, msg, rerr := dup.conn.ReadMessage()
	if rerr != nil {
		t.Fatalf("second dial got no refusal frame: %v (was it admitted instead of refused?)", rerr)
	}
	// P31-122: this rig runs with the posture ACTIVE, so the refusal arrives
	// SEALED — that is the fix under test, not a wire change to work around.
	// The client half is the same decrypt the production read loop performs;
	// asserting plaintext here would re-assert the defect.
	plain, derr := dup.mgr.Decrypt(msg)
	if derr != nil {
		t.Fatalf("second dial's refusal did not open under the fleet key: %v (raw %q)", derr, msg)
	}
	var env protocol.Envelope
	if uerr := json.Unmarshal(plain, &env); uerr != nil || env.Type != "error" || env.Error == nil {
		t.Fatalf("second dial was not refused at arrival: %q (%v)", plain, uerr)
	}
	t.Logf("second dial refused at arrival: code=%s reason=%s", env.Error.Code, env.Error.Message)
	// The refusal frame is written before conn.Close(), so the branch has
	// finished its map mutation by the time the client sees it.

	srv.mu.RLock()
	stillLive, inConns := srv.conns["dup-a"]
	afterMu, muOk := srv.connWriteMu["dup-a"]
	srv.mu.RUnlock()

	if !inConns || stillLive != liveConn {
		t.Fatalf("the live connection left s.conns after a refused duplicate arrival (present=%v)", inConns)
	}
	if !muOk || afterMu == nil {
		t.Fatalf("INVARIANT BROKEN: a live direct connection remains in s.conns with no connWriteMu entry — its pong and command writers would both write the socket unlocked")
	}
	if afterMu != beforeMu {
		t.Fatalf("the live connection's write mutex was REPLACED by the refused arrival — two callers would hold different mutexes for one socket")
	}

	tr, terr := srv.resolveAgentTransport("dup-a")
	if terr != nil {
		t.Fatalf("resolveAgentTransport after a refused duplicate arrival: %v", terr)
	}
	// P28-20: the resolver no longer hands out an id-resolved lock — the lock
	// travels with the socket. Assert that boundary first, then that the
	// socket's own instance is the one the arrival armed: a refusal that
	// replaced it would leave this socket's writers on a second mutex.
	if tr.WriteMu != nil || tr.NeedsWriteLock {
		t.Fatalf("resolver handed an externally resolved write lock (mu=%p needsLock=%v) — a caller taking it locks by agent id, not by the socket it writes", tr.WriteMu, tr.NeedsWriteLock)
	}
	dc, isDirect := tr.Conn.(*directConn)
	if !isDirect {
		t.Fatalf("live direct transport is %T, want *directConn — a bare socket cannot carry the lock this cell asserts", tr.Conn)
	}
	if dc.mu == nil {
		t.Fatalf("INVARIANT BROKEN: the live direct socket carries no write mutex — its pong path and command writers would write it unlocked")
	}
	if dc.mu != beforeMu {
		t.Fatalf("INVARIANT BROKEN: the live socket's write mutex (%p) is not the instance the arrival armed (%p) — two instances for one socket", dc.mu, beforeMu)
	}

	// And the live socket still answers: the mutex it owns is the one the
	// pong path takes, so a ping sent now must not deadlock or panic.
	pingID := "p2811-live-ping"
	if err := live.send(protocol.Envelope{ID: pingID, Type: protocol.TypePing}); err != nil {
		t.Fatalf("send sealed ping on the live socket: %v", err)
	}
	p2809WaitPongs(t, live, pingID, 1, 3*time.Second)
}
