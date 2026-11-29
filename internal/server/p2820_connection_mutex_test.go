package server

// P28-20 — the socket carries its own write lock.
//
// The cell is the discrimination gate for the connection-scoped mutex (P28-18
// spec §6). It drives THREE arrivals of ONE agent id down the direct lane
// against a single in-process Server, with every ordering precondition pinned by
// an explicit gate instead of a sleep:
//
//	A arrives, arms M1, parks in forwardArrival
//	B arrives, ADOPTS M1 (assert created=false — the map entry is unchanged), parks
//	A is refused; the legitimate two-condition delete empties conns[id] AND connWriteMu[id]
//	C arrives, mints M2, registers (map now names M2)
//	B is released, registers, publishes M1 (map now names M1)
//
// Both B and C are live at the end. That is the designed state (update promotion
// replaces a live agent's conn while the old one keeps serving; P28-16 F-2), and
// it is the state the id-resolved mutex could not survive: on the pre-fix tree
// C's pong path resolves M1 while C's deliver closure holds M2 — two writers,
// one socket, two mutexes.
//
// The assertion is identity, observed through the writeMuProbe seam (nil in
// production) because pointer identity is not visible from outside the package:
// for each live socket, the mutex the pong path takes and the mutex that
// arrival's captured deliver closure takes must be THE SAME instance.
//
// Measured both ways (evidence in P28-20_CONNECTION_MUTEX.md):
//   - 54c1b25 (pre-fix, seams only): FAIL on connC — pong locks M1 (published by
//     B), closure holds M2. connB passes, which is why the cell names the socket:
//     a failure on B would mean it is measuring something else.
//   - this head: PASS — both sockets, both writers, pointer-equal.

import (
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/falke-ai-circuit/probe/internal/protocol"
)

// p2820Arrival is one gated arrival: the stub signals it started, then blocks
// until the cell releases it with the outcome the real policy would return
// (nil == registered locally).
type p2820Arrival struct {
	arrived chan struct{}
	release chan error
	deliver func([]byte)
}

// p2820Write is one probe report: the connection about to be written and the
// mutex instance that write will take.
type p2820Write struct {
	conn Conn
	mu   *sync.Mutex
}

func TestP2820_SocketCarriesItsOwnWriteLock(t *testing.T) {
	srv, ts, cleanup := p2104Server(t)
	defer cleanup()
	// Sealed dials: an unsealed hello never reaches the arrival path under an
	// active posture, and this cell is about the arrival path.
	srv.SetE2E("test-token", true)

	const id = "p2820-chain"

	spawned := make(chan *p2820Arrival, 8)
	forwardArrivalFn = func(agentID string, chain Chain, deliver func([]byte), first []byte) (*ForwardedLink, error) {
		g := &p2820Arrival{arrived: make(chan struct{}), release: make(chan error, 1), deliver: deliver}
		spawned <- g
		close(g.arrived)
		err := <-g.release
		return nil, err
	}
	defer func() { forwardArrivalFn = nil }()

	events := make(chan p2820Write, 16)
	writeMuProbe = func(c Conn, mu *sync.Mutex) { events <- p2820Write{conn: c, mu: mu} }
	defer func() { writeMuProbe = nil }()

	// next blocks until the next arrival has parked, and returns its gate. The
	// ordering signal is this channel, not a sleep.
	next := func(which string) *p2820Arrival {
		t.Helper()
		select {
		case g := <-spawned:
			<-g.arrived
			return g
		case <-time.After(5 * time.Second):
			t.Fatalf("%s never reached the arrival path", which)
			return nil
		}
	}
	// oneWrite is the single probe report produced by one agent-ward write.
	oneWrite := func(what string) p2820Write {
		t.Helper()
		select {
		case w := <-events:
			return w
		case <-time.After(5 * time.Second):
			t.Fatalf("%s produced no agent-ward write", what)
			return p2820Write{}
		}
	}
	entry := func() (Conn, *sync.Mutex) {
		srv.mu.RLock()
		defer srv.mu.RUnlock()
		return srv.conns[id], srv.connWriteMu[id]
	}

	// ---- arrival 1: A arms M1 -------------------------------------------------
	a := p2809Open(t, ts, id)
	defer a.conn.Close()
	gA := next("connA")
	_, m1 := entry()
	if m1 == nil {
		t.Fatalf("connA parked with no armed write mutex — arm-before-park is broken")
	}

	// ---- arrival 2: B adopts M1 ----------------------------------------------
	b := p2809Open(t, ts, id)
	defer b.conn.Close()
	gB := next("connB")
	if _, m2 := entry(); m2 != m1 {
		t.Fatalf("connB did not adopt connA's armed instance (%p want %p) — the precondition this cell measures is not the one it assumes", m2, m1)
	}

	// ---- A is refused while B is still parked --------------------------------
	gA.release <- &ForwardRefusalError{Code: "P2820_GATE_REFUSED", AgentID: id, Reason: "p2820 gate: A refused while B is parked"}
	p2104Wait(t, "connA's refusal deleted both entries (the legitimate two-condition delete)", func() bool {
		c, m := entry()
		return c == nil && m == nil
	})

	// ---- arrival 3: C mints M2 and registers ---------------------------------
	c := p2809Open(t, ts, id)
	defer c.conn.Close()
	gC := next("connC")
	gC.release <- nil
	var connAfterC Conn
	p2104Wait(t, "connC registered", func() bool {
		connAfterC, _ = entry()
		return connAfterC != nil
	})
	_, mintedForC := entry()
	if mintedForC == nil || mintedForC == m1 {
		t.Fatalf("connC did not mint a fresh instance after the delete (%p, connA's was %p)", mintedForC, m1)
	}

	// ---- B registers, publishing its captured instance -----------------------
	gB.release <- nil
	var connForB Conn
	p2104Wait(t, "connB registered over connC's conns entry", func() bool {
		live, _ := entry()
		connForB = live
		return live != nil && live != connAfterC
	})
	if _, named := entry(); named != m1 {
		t.Fatalf("the map no longer names connB's captured instance (%p want %p) — this cell assumes the pre-fix publish shape", named, m1)
	}

	// ---- per live socket: pong path vs captured closure ----------------------
	// skip on `conns[id]` is deliberate: connB holds the map entry and connC
	// does not, yet BOTH are live and both write. The map is not the subject.
	check := func(name string, agent *p2809Agent, g *p2820Arrival, want *sync.Mutex, wantName string) {
		t.Helper()
		pingID := "p2820-ping-" + name
		if err := agent.send(protocol.Envelope{ID: pingID, Type: protocol.TypePing}); err != nil {
			t.Fatalf("%s: send sealed ping: %v", name, err)
		}
		pong := oneWrite(name + " pong path")
		if pong.mu == nil {
			t.Fatalf("%s: the pong path reported no write mutex — an unlocked writer on a live socket", name)
		}
		if pong.mu != want {
			t.Fatalf("INVARIANT BROKEN on %s: its pong path locks %p, not %s (%p) — the pong path resolved a mutex by agent id instead of taking the socket's own",
				name, pong.mu, wantName, want)
		}
		p2809WaitPongs(t, agent, pingID, 1, 5*time.Second)

		g.deliver([]byte("p2820-closure-" + name))
		closure := oneWrite(name + " deliver closure")
		if closure.conn != pong.conn {
			t.Fatalf("%s: the pong path wrote connection %p while its closure wrote %p — two different sockets", name, pong.conn, closure.conn)
		}
		if closure.mu != pong.mu {
			t.Fatalf("INVARIANT BROKEN on %s: the pong path locks %p and that arrival's deliver closure locks %p — one socket, two write mutexes, the gorilla flushFrame panic this unit removes",
				name, pong.mu, closure.mu)
		}
	}

	// connB first: on the pre-fix tree it is the socket that PASSES. A failure
	// here would mean the cell is measuring the wrong thing.
	check("connB", b, gB, m1, "the instance it adopted (M1)")
	// connC: on the pre-fix tree this is the failing socket — its pong path
	// locks M1 (published by B at registration) while its own closure holds M2.
	check("connC", c, gC, mintedForC, "the instance it minted (M2)")

	// The fix stated as a fact: the map still names connB's M1 while a live
	// connC answers to M2, and no writer reads the map — so the disagreement is
	// inert. On the pre-fix tree this disagreement was the defect.
	if _, named := entry(); named != m1 {
		t.Fatalf("expected the relay ownership token to still name M1, got %p", named)
	}
	if connForB == connAfterC {
		t.Fatalf("connB and connC collapsed to one connection entry — the two-live-socket state was not reached")
	}
}

// TestP2820_OneWrapperConstructionSite pins the structural half of the fix
// (spec §5): two wrappers around one socket would be two locks for one socket —
// the class returning by construction. The guard is source-level because a
// second construction site is a compile-time fact, not a runtime one.
func TestP2820_OneWrapperConstructionSite(t *testing.T) {
	entries, err := os.ReadDir(".")
	if err != nil {
		t.Fatalf("read package directory: %v", err)
	}
	sites := 0
	for _, e := range entries {
		name := e.Name()
		if e.IsDir() || !strings.HasSuffix(name, ".go") || strings.HasSuffix(name, "_test.go") {
			continue
		}
		body, rerr := os.ReadFile(name)
		if rerr != nil {
			t.Fatalf("read %s: %v", name, rerr)
		}
		sites += strings.Count(string(body), "directConn{")
	}
	if sites != 1 {
		t.Fatalf("directConn is constructed %d times in non-test source, want exactly 1 (newDirectConn) — a second construction site wraps one socket twice and re-opens the two-mutex class", sites)
	}
}
