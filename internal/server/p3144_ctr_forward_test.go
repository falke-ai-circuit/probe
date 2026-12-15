package server

// P31-44 — change-triggered forwarding: the loop rule, measured on topologies.
//
// The rule under test is one line of product code: handleRevocationFrame
// re-originates a received frame to every link EXCEPT the one it arrived on, and
// only when an apply actually transitioned a name from absent to present.
//
// WHY A CYCLE IS THE CELL THAT MATTERS. A chain never exercises the exclude-the-
// arrival-link half: in A-B-C there is no edge back, so a forward that failed to
// exclude its arrival link still converges. The cycle A-B-C-A is where a forward
// with no exclusion rule returns a frame down the wire it came from, and where a
// forward with no apply gate never stops. Both defects are invisible on a chain.
//
// Every cell drives REAL servers over REAL WebSocket links on ephemeral ports,
// using the production registration path (uplinkForward -> connect), the
// production control channel (channel 0 of the 5-byte relay framing) and the
// production operator revoke route. No helper is unit-called and named
// propagation.

import (
	"net/http/httptest"
	"testing"
	"time"
)

// p3144Node is one server in a test topology.
type p3144Node struct {
	id      string
	srv     *Server
	ts      *httptest.Server
	cleanup func()
}

// p3144Rig starts n independent servers, each with its own declared identity,
// its own forwarder id and its own deny set. Identities are pinned because two
// servers in one process otherwise synthesise the same "server-<hostname>" and
// the echo check would read one server's frame as another's own.
func p3144Rig(t *testing.T, ids ...string) []*p3144Node {
	t.Helper()
	nodes := make([]*p3144Node, 0, len(ids))
	for _, id := range ids {
		srv, ts, cleanup := p2104Server(t)
		srv.SetServerIdentity(id, "server "+id)
		srv.SetForwarderID(id)
		nodes = append(nodes, &p3144Node{id: id, srv: srv, ts: ts, cleanup: cleanup})
	}
	t.Cleanup(func() {
		for _, n := range nodes {
			n.cleanup()
		}
	})
	return nodes
}

// p3144Link makes from dial to (the production forwarder path), waits for the
// registration to be accepted by to, and returns.
//
// The deny lists are empty at this point in every cell, so no revocation_sync
// crosses these links: whatever the cells observe afterwards is the
// change-triggered path, not the link-establishment sync.
// p3144SessionSettled reports whether the registration handler has finished
// its startup writes (peer_hello + deny-list sync) for this session.
// P31-170: waiting on s.relays alone let the cell revoke while the link's own
// convergence sync was still being written, so the peer legitimately saw both
// frames and the cycle read one receive more than the sum of its wires.
func p3144SessionSettled(s *relaySession) bool {
	if s == nil {
		return false
	}
	if s.startupDone == nil {
		return true
	}
	select {
	case <-s.startupDone:
		return true
	default:
		return false
	}
}

func p3144Link(t *testing.T, from, to *p3144Node) {
	t.Helper()
	from.srv.SetUplinkForwardTarget(to.ts.URL, "test-token")
	f := from.srv.uplinkForward()
	if f == nil {
		t.Fatalf("%s: uplink forwarder was not built", from.id)
	}
	if err := f.connect(Chain{}); err != nil {
		t.Fatalf("%s -> %s: uplink did not register: %v", from.id, to.id, err)
	}
	p2108WaitFor(t, 5*time.Second, to.id+" to hold the registration from "+from.id+" (startup writes done)", func() bool {
		to.srv.relayMu.RLock()
		rs := to.srv.relays[from.id]
		to.srv.relayMu.RUnlock()
		return p3144SessionSettled(rs)
	})
}

// p3144Stats reads every counter of every node as one comparable value.
type p3144Stats struct {
	sent, received, applied, refused, forwarded int
}

func (s p3144Stats) total() int {
	return s.sent + s.received + s.applied + s.refused + s.forwarded
}

func p3144Read(nodes []*p3144Node) (map[string]RevocationPropagationStats, int) {
	out := make(map[string]RevocationPropagationStats, len(nodes))
	total := 0
	for _, n := range nodes {
		st := n.srv.PropagationStats()
		out[n.id] = st
		total += p3144Stats{st.Sent, st.Received, st.Applied, st.Refused, st.Forwarded}.total()
	}
	return out, total
}

// p3144Quiesced measures quiescence in two stages, because a single window taken
// straight after a deny-set wait is not a measurement of quiescence — it can
// sample the last in-flight copy and call a settled topology unsettled (measured:
// totals `[7 9 9 9 9 9 9 9]`, the 7 being the frame still on the wire).
//
//	SETTLE   poll the summed counter total every 50 ms until three consecutive
//	         reads are equal, or 8 s passes. A topology that never settles fails
//	         HERE, with the samples that show it climbing — that is the storm.
//	QUIET    then require the total to be identical across 8 reads at 250 ms
//	         (a 2 s quiet window). A total that moves in this window fails too:
//	         settling once is not the same as staying stopped.
//
// The criterion the acceptance quotes is the QUIET stage; the SETTLE stage is
// what makes the QUIET stage meaningful.
func p3144Quiesced(t *testing.T, nodes []*p3144Node) (map[string]RevocationPropagationStats, []int) {
	t.Helper()
	deadline := time.Now().Add(8 * time.Second)
	var settle []int
	same := 0
	for time.Now().Before(deadline) {
		_, tot := p3144Read(nodes)
		settle = append(settle, tot)
		if len(settle) >= 2 && tot == settle[len(settle)-2] {
			same++
			if same >= 2 { // three consecutive equal reads
				break
			}
		} else {
			same = 0
		}
		time.Sleep(50 * time.Millisecond)
	}
	if same < 2 {
		snaps, _ := p3144Read(nodes)
		t.Fatalf("topology never settled within 8s — counters still climbing (samples %v, last=%+v)", settle, snaps)
	}

	_, first := p3144Read(nodes)
	quiet := []int{first}
	for i := 0; i < 7; i++ {
		time.Sleep(250 * time.Millisecond)
		_, tot := p3144Read(nodes)
		quiet = append(quiet, tot)
	}
	for i, v := range quiet {
		if v != quiet[0] {
			snaps, _ := p3144Read(nodes)
			t.Fatalf("topology did not stay stopped: total moved to %d at quiet sample %d (settle %v, quiet %v, last=%+v)",
				v, i, settle, quiet, snaps)
		}
	}
	snaps, _ := p3144Read(nodes)
	return snaps, quiet
}

// p3144Revoke issues the operator revoke over the real mux.
func p3144Revoke(t *testing.T, n *p3144Node, name string) {
	t.Helper()
	p3111Revoke(t, n.srv, name)
}

// p3144DenyCount counts deny-list entries for one name on one node.
func p3144DenyCount(n *p3144Node, name string) int {
	count := 0
	for _, id := range n.srv.revokedAgents.List() {
		if id == name {
			count++
		}
	}
	return count
}

// TestP3144_ChainForwardsToTheFarNode is acceptance cell 1: CHAIN, 3 nodes
// A-B-C. A revocation originated on A is applied on C.
//
// Necessary but NOT sufficient — a chain has no back edge, so it cannot exercise
// the loop rule. It is here to prove the hop through B is real and to pin the
// counters that the cycle cell then has to keep bounded.
func TestP3144_ChainForwardsToTheFarNode(t *testing.T) {
	nodes := p3144Rig(t, "p3144-a", "p3144-b", "p3144-c")
	a, b, c := nodes[0], nodes[1], nodes[2]
	p3144Link(t, a, b)
	p3144Link(t, b, c)

	// Links up with empty deny lists: nothing has been propagated by sync.
	if pre, _ := p3144Read(nodes); pre["p3144-b"].Received != 0 || pre["p3144-c"].Received != 0 {
		t.Fatalf("precondition: a deny-list sync crossed a link before the revocation: %+v", pre)
	}

	const bare = "p3144-chain-victim"
	p3144Revoke(t, a, bare)

	p2108WaitFor(t, 8*time.Second, "C to receive the revocation that originated on A", func() bool {
		return c.srv.IsAgentRevoked(bare)
	})
	// And it got there by the union resolver every denial uses, not a second set.
	if !c.srv.denyDecision("", bare) {
		t.Fatal("C's denyDecision does not refuse the propagated id")
	}

	snaps, samples := p3144Quiesced(t, nodes)
	ta, tb, tc := snaps["p3144-a"], snaps["p3144-b"], snaps["p3144-c"]
	t.Logf("CHAIN counters A=%+v B=%+v C=%+v (quiescent samples %v)", ta, tb, tc, samples)

	// A originates: the operator write is local, so Applied is 0 and Sent is 1.
	if ta.Sent != 1 || ta.Applied != 0 || ta.Forwarded != 0 {
		t.Fatalf("origin A: want sent=1 applied=0 forwarded=0 (a local write is not an apply), got %+v", ta)
	}
	// B is the hop: it applied once and re-originated once.
	if tb.Applied != 1 || tb.Forwarded != 1 {
		t.Fatalf("middle B: want applied=1 forwarded=1 (one transition, one hop), got %+v", tb)
	}
	// C is the far end: it applied once and had no other link to forward on.
	if tc.Applied != 1 || tc.Forwarded != 0 {
		t.Fatalf("far C: want applied=1 forwarded=0 (no link but the arrival link), got %+v", tc)
	}
	for _, n := range nodes {
		if got := p3144DenyCount(n, bare); got != 1 {
			t.Fatalf("%s deny list holds %d entries for %s, want exactly 1", n.id, got, bare)
		}
	}
}

// TestP3144_CycleQuiescesWithOneApplyPerNode is acceptance cell 2 — the cell that
// matters. CYCLE, 3 nodes A-B-C-A.
//
// What it holds to:
//   - exactly ONE applied increment per RECEIVING node per name (B and C). A is
//     the origin: its one transition is the operator write, so its Applied is 0
//     and its Sent is 1 — stated, not glossed.
//   - the process reaches QUIESCENCE on the criterion p3144Quiesced states (8
//     samples x 250 ms, identical totals).
//   - total Forwarded is bounded by |names| x |edges| = 1 x 3 = 3.
//
// A cycle that never quiesced would fail here even if every deny set were
// eventually correct, which is the point of measuring the counters rather than
// the convergence alone.
func TestP3144_CycleQuiescesWithOneApplyPerNode(t *testing.T) {
	nodes := p3144Rig(t, "p3144-ca", "p3144-cb", "p3144-cc")
	a, b, c := nodes[0], nodes[1], nodes[2]
	p3144Link(t, a, b)
	p3144Link(t, b, c)
	p3144Link(t, c, a)

	// The topology is a real cycle: each node holds one downstream session and
	// one uplink, and each downstream session names a different peer.
	for _, n := range nodes {
		n.srv.relayMu.RLock()
		held := len(n.srv.relays)
		n.srv.relayMu.RUnlock()
		if held != 1 {
			t.Fatalf("precondition: %s holds %d downstream sessions, want 1 (the cycle is not closed)", n.id, held)
		}
		if n.srv.uplinkForward() == nil {
			t.Fatalf("precondition: %s has no uplink (the cycle is not closed)", n.id)
		}
	}

	const bare = "p3144-cycle-victim"
	p3144Revoke(t, a, bare)

	p2108WaitFor(t, 8*time.Second, "every node in the cycle to hold the revocation", func() bool {
		return a.srv.IsAgentRevoked(bare) && b.srv.IsAgentRevoked(bare) && c.srv.IsAgentRevoked(bare)
	})

	snaps, samples := p3144Quiesced(t, nodes)
	ta, tb, tc := snaps["p3144-ca"], snaps["p3144-cb"], snaps["p3144-cc"]
	t.Logf("CYCLE counters A=%+v B=%+v C=%+v (quiescent samples %v)", ta, tb, tc, samples)

	// ONE applied increment per receiving node per name. Never two: a second
	// copy arriving around the cycle must find the id in force and stop.
	if tb.Applied != 1 {
		t.Fatalf("B applied %d times for one name in a cycle, want exactly 1 (%+v)", tb.Applied, tb)
	}
	if tc.Applied != 1 {
		t.Fatalf("C applied %d times for one name in a cycle, want exactly 1 (%+v)", tc.Applied, tc)
	}
	// A is the origin, and this is the honest reading of its counters: the
	// entry is in force because the OPERATOR wrote it, and the frame that comes
	// back around is A's own echo, dropped before apply. Applied=0 here does not
	// mean "never propagated" — Sent=1 says it left.
	if ta.Applied != 0 || ta.Sent != 1 {
		t.Fatalf("origin A: want applied=0 (local write) sent=1, got %+v", ta)
	}

	// The bound, measured, and stated in the terms that are TRUE of this path.
	//
	// Forwarded counts RE-ORIGINATIONS of received frames: B 1 + C 1 + A 0 = 2.
	// The WIRE volume includes the origin's own fan-out (A writes to both its
	// links), so the frames actually written are 4: A->B, A->C, B->C, C->B.
	// Both directions of an edge in a 3-cycle carry a copy, which is why the
	// literal |names| x |edges| = 3 is EXCEEDED by the wire count while the
	// structural bound — |names| x sum(deg) = |names| x 2|E| = 6 — holds.
	//
	// The safety property is not the tightness of that constant; it is that the
	// process QUIESCES (asserted above) because each node transitions once. The
	// receives are pinned exactly below so the wire volume cannot drift silently.
	const bound = 3
	totalForwarded := ta.Forwarded + tb.Forwarded + tc.Forwarded
	if totalForwarded > bound {
		t.Fatalf("total re-originations %d exceeds |names| x |edges| = %d (%+v %+v %+v)",
			totalForwarded, bound, ta, tb, tc)
	}
	if totalForwarded == 0 {
		t.Fatal("nothing was re-originated at all: the cycle converged without the forwarding path (counters cannot tell this from a direct write)")
	}

	// Wire volume this cell will NOT pin as an exact per-node split, and the
	// reason is measured, not assumed: WHICH neighbour reaches a node first is a
	// race. A frame that lands at C from the origin still gets forwarded by C to
	// its other link, and if B reached C first then C's forward goes to A — so A
	// receives a copy it no-ops. Observed both shapes:
	//
	//   A{Received:0} B{Received:2} C{Received:2}   (origin's copy landed last)
	//   A{Received:1} B{Received:1} C{Received:2}   (origin's copy landed first)
	//
	// Pinning either one asserts an ordering the engine does not promise. What the
	// engine DOES promise is pinned instead: one apply per receiving node, zero
	// applies at the origin (its returned copy must no-op), and bounded volume.
	//
	// Bound: every write is one edge traversal, and a node forwards at most once,
	// so total writes <= origin fan-out (2) + one forward per receiving node (2)
	// = 4, i.e. |names| x 2|E| = 6 is loose and 4 is what this cell measured.
	totalReceived := ta.Received + tb.Received + tc.Received
	if totalReceived > 4 {
		t.Fatalf("total receives %d exceeds origin fan-out (2) + one forward per receiving node (2) = 4: the loop rule is not bounding the wire (%+v %+v %+v)",
			totalReceived, ta, tb, tc)
	}
	// The origin's returned copy must NOT apply: this is the counter-visible
	// proof that a frame arriving back where it started no-ops.
	if ta.Received > 1 {
		t.Fatalf("origin A received %d copies, want at most 1 (one return per other node): %+v", ta.Received, ta)
	}
	// And every second copy no-oped: one apply each, no refusals.
	if ta.Refused+tb.Refused+tc.Refused != 0 {
		t.Fatalf("a duplicate on the cycle was refused as an error instead of no-oping: A=%+v B=%+v C=%+v", ta, tb, tc)
	}

	for _, n := range nodes {
		if got := p3144DenyCount(n, bare); got != 1 {
			t.Fatalf("%s deny list holds %d entries for %s, want exactly 1", n.id, got, bare)
		}
	}
}

// TestP3144_CountersDistinguishConvergedFromNeverReceived is acceptance cell 3.
//
// A zero Applied count is ambiguous on its own. This cell shows the three
// readings side by side, so the counters are proved able to tell them apart:
//
//	A / origin        Received 0, Applied 0  — the entry is here because the
//	                                          operator wrote it (Sent 1)
//	D / isolated      Received 0, Applied 0  — the name is NOT here at all
//	B / duplicate     Received 2, Applied 1  — received, no-oped on the 2nd copy
//
// The pair that matters is A vs D: identical Received/Applied, opposite
// conclusions, and the deny set plus Sent is what separates them. A count that
// could not tell those apart proves nothing.
func TestP3144_CountersDistinguishConvergedFromNeverReceived(t *testing.T) {
	nodes := p3144Rig(t, "p3144-da", "p3144-db", "p3144-dx")
	a, b, isolated := nodes[0], nodes[1], nodes[2]
	p3144Link(t, a, b)

	const bare = "p3144-dup-victim"
	p3144Revoke(t, a, bare)

	p2108WaitFor(t, 8*time.Second, "B to apply the revocation", func() bool {
		return b.srv.IsAgentRevoked(bare)
	})

	// A peer relay that pushes the SAME frame a second time over the wire: the
	// duplicate must arrive and no-op.
	conn := p3111RegisterPeer(t, b.ts, "p3144-second-peer")
	defer conn.Close()
	// The id is already in force at B, so this copy is the "received and
	// no-oped" case.
	p3111SendControl(t, conn, p3111RevocationPayload(bare, "p3144-elsewhere"))
	p2108WaitFor(t, 5*time.Second, "the duplicate to be received", func() bool {
		return b.srv.PropagationStats().Received >= 2
	})

	snaps, _ := p3144Read(nodes)
	sa, sb, sx := snaps["p3144-da"], snaps["p3144-db"], snaps["p3144-dx"]
	t.Logf("COUNTER READING origin A=%+v duplicate-receiver B=%+v isolated D=%+v", sa, sb, sx)

	// Origin: has the entry, never received a frame.
	if sa.Received != 0 || sa.Applied != 0 || sa.Sent != 1 {
		t.Fatalf("origin A: want received=0 applied=0 sent=1, got %+v", sa)
	}
	if !a.srv.IsAgentRevoked(bare) {
		t.Fatal("origin A does not hold the entry the operator wrote")
	}
	// Isolated node: identical counters, opposite state — this is the case a
	// bare Applied count cannot distinguish.
	if sx.Received != 0 || sx.Applied != 0 || sx.Sent != 0 {
		t.Fatalf("isolated D: want every counter 0, got %+v", sx)
	}
	if isolated.srv.IsAgentRevoked(bare) {
		t.Fatal("isolated D holds an entry it could not have received — the deny set, not the counter, is what proves propagation")
	}
	// Duplicate receiver: received twice, applied once.
	if sb.Applied != 1 {
		t.Fatalf("B applied %d times, want exactly 1 (the second copy must no-op): %+v", sb.Applied, sb)
	}
	if sb.Received < 2 {
		t.Fatalf("B's second copy was never received: %+v (a no-op cannot be shown as a duplicate if the frame never arrived)", sb)
	}
	if sb.Refused != 0 {
		t.Fatalf("a duplicate was counted as a refusal: %+v", sb)
	}
}
