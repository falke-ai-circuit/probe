package agent

// P32-05 — the candidate walker's gate cells.
//
//	1. the walk advances on a TRANSPORT failure only, and a candidate that
//	   accepts TCP and never completes the upgrade is such a failure, bounded
//	   by the per-candidate dial timeout;
//	2. a POLICY refusal (HTTP 401 at the handshake, or a refusal frame on a
//	   socket that upgraded) does NOT advance the walk to the next candidate;
//	3. per-candidate health: a dead first server is not re-dialled on every
//	   reconnect (two reconnects, first candidate dialled once).
//
// The rigs are plain httptest/tcp servers and the loop is driven through
// runOutbound, like the P2803 refusal rig (p2803_backoff_test.go).

import (
	"log"
	"net"
	"net/http"
	"net/http/httptest"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/gorilla/websocket"
)

// p3205WSServer serves a websocket endpoint and counts upgrades. onConn gets
// each accepted connection; returning closes it.
func p3205WSServer(t *testing.T, onConn func(conn *websocket.Conn)) (wsURL string, dials *atomic.Int64) {
	t.Helper()
	var n atomic.Int64
	up := websocket.Upgrader{CheckOrigin: func(*http.Request) bool { return true }}
	mux := http.NewServeMux()
	mux.HandleFunc("/ws", func(w http.ResponseWriter, r *http.Request) {
		n.Add(1)
		conn, err := up.Upgrade(w, r, nil)
		if err != nil {
			return
		}
		onConn(conn)
	})
	ts := httptest.NewServer(mux)
	t.Cleanup(ts.Close)
	return "ws" + strings.TrimPrefix(ts.URL, "http") + "/ws", &n
}

// p3205HoldOpen is an onConn that keeps the session alive until the peer goes.
func p3205HoldOpen(conn *websocket.Conn) {
	go func() {
		defer conn.Close()
		for {
			if _, _, err := conn.ReadMessage(); err != nil {
				return
			}
		}
	}()
}

// p3205DropAfterHello upgrades, reads the agent's hello, and closes — a live
// session that drops, forcing the reconnect path.
func p3205DropAfterHello(conn *websocket.Conn) {
	go func() {
		defer conn.Close()
		_ = conn.SetReadDeadline(time.Now().Add(2 * time.Second))
		for {
			if _, _, err := conn.ReadMessage(); err != nil {
				return
			}
			// one hello is enough: drop the live session.
			return
		}
	}()
}

// p3205StallListener accepts TCP and never writes a byte: the upgrade attempt
// hangs until the client's own per-candidate timeout fires.
func p3205StallListener(t *testing.T) (wsURL string, accepts *atomic.Int64) {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen stall: %v", err)
	}
	var n atomic.Int64
	var mu sync.Mutex
	var held []net.Conn
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			n.Add(1)
			mu.Lock()
			held = append(held, c)
			mu.Unlock()
		}
	}()
	t.Cleanup(func() {
		ln.Close()
		mu.Lock()
		for _, c := range held {
			c.Close()
		}
		mu.Unlock()
	})
	return "ws://" + ln.Addr().String() + "/ws", &n
}

// p3205DeadListener accepts TCP and closes at once: a transport failure that is
// NOT an HTTP answer (no ErrBadHandshake), so the walk may advance.
func p3205DeadListener(t *testing.T) (wsURL string, accepts *atomic.Int64) {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen dead: %v", err)
	}
	var n atomic.Int64
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			n.Add(1)
			c.Close()
		}
	}()
	t.Cleanup(func() { ln.Close() })
	return "ws://" + ln.Addr().String() + "/ws", &n
}

// p3205RefusingServer answers the upgrade request with an HTTP status (no 101):
// gorilla reports ErrBadHandshake — a policy refusal, not a transport failure.
func p3205RefusingServer(t *testing.T, status int) (wsURL string, dials *atomic.Int64) {
	t.Helper()
	var n atomic.Int64
	mux := http.NewServeMux()
	mux.HandleFunc("/ws", func(w http.ResponseWriter, r *http.Request) {
		n.Add(1)
		http.Error(w, "refused", status)
	})
	ts := httptest.NewServer(mux)
	t.Cleanup(ts.Close)
	return "ws" + strings.TrimPrefix(ts.URL, "http") + "/ws", &n
}

// p3205FrameRefusalServer upgrades, reads the hello, writes one refusal frame
// and closes — the post-upgrade policy refusal shape (P2803 rig).
func p3205FrameRefusalServer(t *testing.T, frame string) (wsURL string, dials *atomic.Int64) {
	t.Helper()
	var n atomic.Int64
	up := websocket.Upgrader{CheckOrigin: func(*http.Request) bool { return true }}
	mux := http.NewServeMux()
	mux.HandleFunc("/ws", func(w http.ResponseWriter, r *http.Request) {
		n.Add(1)
		conn, err := up.Upgrade(w, r, nil)
		if err != nil {
			return
		}
		defer conn.Close()
		_ = conn.SetReadDeadline(time.Now().Add(2 * time.Second))
		if _, _, err := conn.ReadMessage(); err != nil {
			return
		}
		_ = conn.WriteMessage(websocket.TextMessage, []byte(frame))
		// give the client a moment to read the frame before the close
		time.Sleep(50 * time.Millisecond)
	})
	ts := httptest.NewServer(mux)
	t.Cleanup(ts.Close)
	return "ws" + strings.TrimPrefix(ts.URL, "http") + "/ws", &n
}

// p3205Agent builds a two-candidate (or one-candidate) agent with short
// backoff and a short per-candidate dial bound.
func p3205Agent(urls []string, dialTimeout time.Duration) *Agent {
	targets := make([]ServerTarget, 0, len(urls))
	for _, u := range urls {
		targets = append(targets, ServerTarget{URL: u})
	}
	a := New(Config{
		Mode:        "outbound",
		URL:         urls[0],
		Targets:     targets,
		Token:       "p3205-token",
		Name:        "p3205-agent",
		Permissions: "full",
		BackoffMin:  10 * time.Millisecond,
		BackoffMax:  20 * time.Millisecond,
	})
	a.candidateDialTimeout = dialTimeout
	return a
}

// p3205Run drives runOutbound in the background and returns a stop func.
func p3205Run(a *Agent) (done chan error, stop func()) {
	done = make(chan error, 1)
	go func() { done <- a.runOutbound() }()
	stop = func() {
		a.Stop()
		select {
		case <-done:
		case <-time.After(5 * time.Second):
		}
	}
	return done, stop
}

// Cell 1 — a candidate that accepts TCP and never upgrades cannot stall the
// walk: the per-candidate timeout bounds it and the walk advances to candidate 1.
func TestP3205_AcceptNeverUpgradeIsBoundedFailure(t *testing.T) {
	stallURL, accepts := p3205StallListener(t)
	goodURL, goodDials := p3205WSServer(t, p3205HoldOpen)

	const bound = 400 * time.Millisecond
	a := p3205Agent([]string{stallURL, goodURL}, bound)
	start := time.Now()
	_, stop := p3205Run(a)
	defer stop()

	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) && goodDials.Load() == 0 {
		time.Sleep(10 * time.Millisecond)
	}
	elapsed := time.Since(start)
	if goodDials.Load() == 0 {
		t.Fatalf("walk stalled on a TCP-accept-never-upgrade candidate: candidate 1 never dialled in %v (stall accepts=%d)",
			elapsed, accepts.Load())
	}
	if accepts.Load() < 1 {
		t.Fatalf("stall listener was never dialled (accepts=%d) — the cell is not measuring candidate 0", accepts.Load())
	}
	if elapsed > bound+2*time.Second {
		t.Fatalf("walk took %v to leave a stall bounded at %v — the per-candidate timeout did not bite", elapsed, bound)
	}
	t.Logf("stall bounded: candidate 1 dialled after %v (bound %v, stall accepts=%d)", elapsed, bound, accepts.Load())
}

// Cell 2 — a policy refusal does NOT advance the walk: candidate 1 is never
// dialled while candidate 0 refuses.
func TestP3205_PolicyRefusalStopsWalk(t *testing.T) {
	cases := []struct {
		name  string
		build func(t *testing.T) (wsURL string, dials *atomic.Int64)
	}{
		{
			name:  "http 401 handshake refusal",
			build: func(t *testing.T) (string, *atomic.Int64) { return p3205RefusingServer(t, http.StatusUnauthorized) },
		},
		{
			name: "post-upgrade refusal frame",
			build: func(t *testing.T) (string, *atomic.Int64) {
				return p3205FrameRefusalServer(t, `{"type":"error","error":{"code":"E2E_KEY_REQUIRED","message":"server requires end-to-end encryption"}}`)
			},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			refuseURL, refuseDials := tc.build(t)
			goodURL, goodDials := p3205WSServer(t, p3205HoldOpen)
			a := p3205Agent([]string{refuseURL, goodURL}, 400*time.Millisecond)
			_, stop := p3205Run(a)
			time.Sleep(1200 * time.Millisecond)
			stop()

			if refuseDials.Load() < 1 {
				t.Fatalf("candidate 0 never dialled — the cell is not measuring the refusal path")
			}
			if got := goodDials.Load(); got != 0 {
				t.Fatalf("policy refusal on candidate 0 advanced the walk: candidate 1 dialled %d times, want 0", got)
			}
			for _, line := range a.CandidateStates() {
				if strings.Contains(line, "/ws down ") && strings.Contains(line, "attempts=0") {
					t.Fatalf("unexpected candidate state: %q", line)
				}
			}
			t.Logf("refusal held the walk: cand0 dials=%d, cand1 dials=%d, states=%v", refuseDials.Load(), goodDials.Load(), a.CandidateStates())
		})
	}
}

// Cell 3 — per-candidate health: with candidate 0 dead and candidate 1 dropping
// its sessions, two reconnects dial candidate 0 exactly once.
func TestP3205_DeadFirstServerNotRedialledOnReconnect(t *testing.T) {
	deadURL, deadDials := p3205DeadListener(t)
	goodURL, goodDials := p3205WSServer(t, p3205DropAfterHello)

	a := p3205Agent([]string{deadURL, goodURL}, 400*time.Millisecond)
	a.candCooldown = 30 * time.Second // the default; a dead candidate stays down across both reconnects
	_, stop := p3205Run(a)

	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) && goodDials.Load() < 3 {
		time.Sleep(10 * time.Millisecond)
	}
	stop()

	if goodDials.Load() < 3 {
		t.Fatalf("candidate 1 was dialled %d times, want >= 3 (initial connect + two reconnects) — the drop path is not reconnecting",
			goodDials.Load())
	}
	if got := deadDials.Load(); got != 1 {
		t.Fatalf("dead first candidate dialled %d times across two reconnects, want 1 (health state not suppressing it): states=%v",
			got, a.CandidateStates())
	}
	t.Logf("dead candidate suppressed: cand0 dials=%d, cand1 dials=%d, states=%v", deadDials.Load(), goodDials.Load(), a.CandidateStates())
}

// p3205SeqDeadListener accepts TCP, records its own index in seq, and closes:
// a transport failure that records the dial ORDER independently of the agent.
func p3205SeqDeadListener(t *testing.T, idx int, seq *[]int, mu *sync.Mutex) string {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen seq-dead: %v", err)
	}
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			mu.Lock()
			*seq = append(*seq, idx)
			mu.Unlock()
			c.Close()
		}
	}()
	t.Cleanup(func() { ln.Close() })
	return "ws://" + ln.Addr().String() + "/ws"
}

// p3205LogCapture is a goroutine-safe log.Writer for counting [failover] lines.
type p3205LogCapture struct {
	mu  sync.Mutex
	buf strings.Builder
}

func (c *p3205LogCapture) Write(p []byte) (int, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.buf.Write(p)
}

func (c *p3205LogCapture) String() string {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.buf.String()
}

// Cell F1 (P32-05R) — all-down wrap: when every candidate is down the walk
// rotates, and EVERY index change is a logged hop that the hop counter counts.
// One [failover] line per index change; FailoverHops() == index changes.
func TestP3205_AllDownWrapLogsEveryHop(t *testing.T) {
	var mu sync.Mutex
	var seq []int
	url0 := p3205SeqDeadListener(t, 0, &seq, &mu)
	url1 := p3205SeqDeadListener(t, 1, &seq, &mu)

	a := p3205Agent([]string{url0, url1}, 400*time.Millisecond)
	a.candCooldown = 30 * time.Second // both stay down for the whole cell
	cap := &p3205LogCapture{}
	prev := log.Writer()
	log.SetOutput(cap)
	defer log.SetOutput(prev)

	_, stop := p3205Run(a)
	deadline := time.Now().Add(4 * time.Second)
	for time.Now().Before(deadline) {
		mu.Lock()
		n := len(seq)
		mu.Unlock()
		if n >= 7 {
			break
		}
		time.Sleep(5 * time.Millisecond)
	}
	stop()

	mu.Lock()
	s := append([]int(nil), seq...)
	mu.Unlock()
	changes := 0
	var transitions [][2]int
	for k := 1; k < len(s); k++ {
		if s[k] != s[k-1] {
			changes++
			transitions = append(transitions, [2]int{s[k-1], s[k]})
		}
	}
	lines := strings.Count(cap.String(), "[failover] hop=")
	hops := a.FailoverHops()
	if changes < 3 {
		t.Fatalf("only %d index changes in %d dials (%v) — the all-down wrap did not rotate, the cell cannot prove the hop contract", changes, len(s), s)
	}
	// Every hop is one line, and one line per index change: the loop may be
	// stopped between a hop and the dial that follows it, so hops are either the
	// transitions the dial order shows or that plus the one in-flight hop.
	if lines != hops {
		t.Fatalf("[failover] lines=%d but FailoverHops()=%d — a hop was counted without a line (or the reverse)", lines, hops)
	}
	if hops != changes && hops != changes+1 {
		t.Fatalf("FailoverHops()=%d with %d index changes in the dial order (%v) — an index change bypassed the hop path", hops, changes, s)
	}
	// No silent hop: the first `changes` lines must name exactly the transitions
	// the dial order shows, in order.
	linePairs := p3205HopLinePairs(cap.String())
	if len(linePairs) < changes {
		t.Fatalf("hop lines name %d transitions, dial order shows %d: %v", len(linePairs), changes, s)
	}
	for k, want := range transitions {
		if linePairs[k] != want {
			t.Fatalf("hop line %d = %v, dial order transition = %v (dials=%v) — a hop line is missing or out of order", k+1, linePairs[k], want, s)
		}
	}
	t.Logf("all-down wrap: dials=%v changes=%d hops=%d [failover] lines=%d", s, changes, hops, lines)
}

// Cell F2 (P32-05R) — the single-target dial bound is the pre-existing 10s
// (protocol.Dial's HandshakeTimeout), NOT the walk's 5s candidate bound. The
// walk's bound applies only when a candidate list is in force.
func TestP3205_SingleTargetDialBoundUnchanged(t *testing.T) {
	cases := []struct {
		name string
		urls []string
		seam time.Duration
		want time.Duration
	}{
		{"single target, no seam", []string{"ws://127.0.0.1:1/ws"}, 0, 10 * time.Second},
		{"single target, seam set", []string{"ws://127.0.0.1:1/ws"}, 120 * time.Millisecond, 10 * time.Second},
		{"list, no seam", []string{"ws://127.0.0.1:1/ws", "ws://127.0.0.1:2/ws"}, 0, candidateDialTimeoutDefault},
		{"list, seam set", []string{"ws://127.0.0.1:1/ws", "ws://127.0.0.1:2/ws"}, 400 * time.Millisecond, 400 * time.Millisecond},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			a := p3205Agent(tc.urls, tc.seam)
			if got := a.dialBound(); got != tc.want {
				t.Fatalf("dialBound() = %v, want %v", got, tc.want)
			}
		})
	}
	if candidateDialTimeoutDefault != 5*time.Second {
		t.Fatalf("candidateDialTimeoutDefault = %v, want 5s (the walk bound)", candidateDialTimeoutDefault)
	}
	if singleTargetDialTimeout != 10*time.Second {
		t.Fatalf("singleTargetDialTimeout = %v, want 10s (pre-P32-05 protocol.Dial bound)", singleTargetDialTimeout)
	}
}

// p3205HopLinePairs extracts the (from_index,to_index) pairs from the
// [failover] hop= lines in a captured log, in order.
func p3205HopLinePairs(logText string) [][2]int {
	re := regexp.MustCompile(`\[failover\] hop=\d+ agent=\S* from_index=(\d+) to_index=(\d+)`)
	var out [][2]int
	for _, m := range re.FindAllStringSubmatch(logText, -1) {
		from, _ := strconv.Atoi(m[1])
		to, _ := strconv.Atoi(m[2])
		out = append(out, [2]int{from, to})
	}
	return out
}
