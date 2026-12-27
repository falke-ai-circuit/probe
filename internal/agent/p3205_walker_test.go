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
	"net"
	"net/http"
	"net/http/httptest"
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
