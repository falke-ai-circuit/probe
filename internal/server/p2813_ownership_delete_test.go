package server

// P28-13 — `created` is not ownership: a refused arrival must not delete a
// connWriteMu entry a LATER arrival has registered under.
//
// The arrival path arms connWriteLock BEFORE forwardArrival (P28-09 ordering),
// and forwardArrival can park for as long as the uplink handshake takes. A
// second arrival of the same agent id — a duplicate name, a policy toggle, a
// flapping uplink — can register under that id during the window and keeps the
// SAME mutex entry (connWriteLock returns the existing one). The refusal branch
// of the first arrival then deleted the entry on `muCreated`, a fact about
// creation, while ownership at delete time belonged to the second, live
// connection. Result: a live connection in s.conns with no connWriteMu entry,
// so its pong path (writeAgentFrameLocked, nil branch) and writeToAgentLocked
// (nil branch) write the socket bare, next to the arrival's deliver closure —
// two writers on one gorilla socket, the flushFrame panic P28-09/P28-10 exist
// to remove.
//
// The cell asserts the invariant, not the symptom: after the first arrival is
// refused, the SECOND connection still owns s.conns, still owns the same mutex
// instance it armed, and resolveAgentTransport still resolves a lockable
// transport. It is concurrent by construction, so it fails on d7d0741 where the
// sequential p2811 cell passes.

import (
	"net"
	"sync"
	"testing"
	"time"

	"github.com/falke-ai-circuit/probe/internal/protocol"
)

func TestP2813_RefusedArrivalKeepsLaterArrivalsMutex(t *testing.T) {
	srv, ts, cleanup := p2104Server(t)
	defer cleanup()
	srv.SetE2E("test-token", true)

	// An uplink that completes the TCP accept and then never answers the
	// websocket handshake: arrival A parks inside ForwardAgent for as long as
	// this test needs.
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("uplink listener: %v", err)
	}
	var heldMu sync.Mutex
	var held []net.Conn
	done := make(chan struct{})
	go func() {
		for {
			c, aerr := ln.Accept()
			if aerr != nil {
				return
			}
			heldMu.Lock()
			held = append(held, c)
			heldMu.Unlock()
		}
	}()
	defer close(done)

	srv.SetUplinkForwardTarget("ws://"+ln.Addr().String()+"/ws", "test-token")

	const id = "p2813-race-a"
	srv.SetForwardPolicy(id, PolicyRelayAll)

	a, err := p2809Dial(ts.URL, id)
	if err != nil {
		t.Fatalf("sealed dial A: %v", err)
	}
	defer a.conn.Close()

	// A has armed the entry; it is now parked in ForwardAgent on the silent
	// uplink.
	p2104Wait(t, "A armed the write mutex", func() bool {
		srv.mu.RLock()
		defer srv.mu.RUnlock()
		return srv.connWriteMu[id] != nil
	})

	// The policy flips while A is parked: B is admitted locally, registers,
	// and keeps the entry connWriteLock handed to A.
	srv.SetForwardPolicy(id, PolicyLocal)
	b := p2809Open(t, ts, id)
	defer b.conn.Close()

	p2104Wait(t, "B registered locally", func() bool {
		srv.mu.RLock()
		defer srv.mu.RUnlock()
		c, ok := srv.conns[id]
		return ok && c != nil
	})

	srv.mu.RLock()
	liveConn := srv.conns[id]
	liveMu := srv.connWriteMu[id]
	srv.mu.RUnlock()
	if liveMu == nil {
		t.Fatalf("B registered with no write mutex — the arrival path did not arm it")
	}

	// Break A's uplink: the parked handshake fails and A's refusal branch runs
	// against the entry B now owns.
	ln.Close()
	heldMu.Lock()
	for _, c := range held {
		c.Close()
	}
	heldMu.Unlock()

	// A has finished its refusal branch once its socket closes; the refusal
	// frame is written before conn.Close().
	a.conn.SetReadDeadline(time.Now().Add(10 * time.Second))
	for {
		if _, _, rerr := a.conn.ReadMessage(); rerr != nil {
			break
		}
	}

	// The invariant, checked across a window so a transient strip cannot be
	// missed by sampling once.
	deadline := time.Now().Add(2 * time.Second)
	for {
		srv.mu.RLock()
		inConns := srv.conns[id] == liveConn
		mu, muOk := srv.connWriteMu[id]
		srv.mu.RUnlock()

		if !inConns {
			t.Fatalf("B left s.conns after A's refusal (the branch must not touch a later arrival's registration)")
		}
		if !muOk || mu == nil {
			t.Fatalf("INVARIANT BROKEN: live conn, no mutex — A's refused arrival deleted a connWriteMu entry that B registered under; B's pong and command writers would both write the socket unlocked")
		}
		if mu != liveMu {
			t.Fatalf("INVARIANT BROKEN: B's write mutex was replaced by A's refusal (%p want %p) — two callers, two mutexes, one socket", mu, liveMu)
		}
		if time.Now().After(deadline) {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}

	tr, terr := srv.resolveAgentTransport(id)
	if terr != nil {
		t.Fatalf("resolveAgentTransport after a refused concurrent arrival: %v", terr)
	}
	// P28-20: no externally resolved lock any more; the live socket carries the
	// instance B armed, and that is what the pong path takes.
	if tr.WriteMu != nil || tr.NeedsWriteLock {
		t.Fatalf("resolver handed an externally resolved write lock (mu=%p needsLock=%v) after a refused concurrent arrival", tr.WriteMu, tr.NeedsWriteLock)
	}
	dc, isDirect := tr.Conn.(*directConn)
	if !isDirect || dc.mu == nil {
		t.Fatalf("live transport %T does not carry a write mutex — B's pong and command writers would write the socket unlocked", tr.Conn)
	}
	if dc.mu != liveMu {
		t.Fatalf("INVARIANT BROKEN: B's socket carries %p, not the instance it armed (%p) — two callers, two mutexes, one socket", dc.mu, liveMu)
	}

	// And the live socket still answers through that mutex.
	pingID := "p2813-live-ping"
	if err := b.send(protocol.Envelope{ID: pingID, Type: protocol.TypePing}); err != nil {
		t.Fatalf("send sealed ping on B: %v", err)
	}
	p2809WaitPongs(t, b, pingID, 1, 3*time.Second)
}
