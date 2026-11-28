package server

// P27-04R — regression battery for the two BLOCKING defects P27-04 measured.
//
//	TestP2704RNoDeadlockOnFailedDial   F1: a failed/dropped dial must not wedge
//	                                   the peer surface (self-deadlock was
//	                                   peers.go spawnLoop: pm.mu held →
//	                                   pm.dialDiscipline → pm.mu again).
//	                                   BOUNDED on purpose: a reintroduced
//	                                   deadlock is a red test in seconds, never
//	                                   a stuck suite.
//	TestP2704RAlwaysOnRedials          §3.3 C-4 half: the always-on loop makes
//	                                   at least two attempts across a dead port.
//
// The HTTP probes below never call ServeHTTP on the test goroutine: a wedged
// handler would hang the suite instead of failing it. Each request runs in its
// own goroutine and the test selects on its completion against a budget.

import (
	"bytes"
	"fmt"
	"log"
	"net"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

// p2704rClosedPort returns a 127.0.0.1 port that nothing is listening on.
func p2704rClosedPort(t *testing.T) string {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("reserve port: %v", err)
	}
	addr := ln.Addr().(*net.TCPAddr)
	port := addr.Port
	if err := ln.Close(); err != nil {
		t.Fatalf("release port: %v", err)
	}
	return fmt.Sprintf("ws://127.0.0.1:%d/ws", port)
}

// p2704rGetBounded issues one in-process request with a hard budget. It returns
// (code, ok); ok=false means the handler never answered inside the budget —
// which is exactly the deadlock's signature.
func p2704rGetBounded(srv *Server, path string, budget time.Duration) (int, bool) {
	done := make(chan int, 1)
	go func() {
		req := httptest.NewRequest("GET", path, nil)
		rec := httptest.NewRecorder()
		srv.mux.ServeHTTP(rec, req)
		done <- rec.Code
	}()
	select {
	case c := <-done:
		return c, true
	case <-time.After(budget):
		return 0, false
	}
}

// p2704rPeerServer brings up a v1 test server with a temp inventory + peer
// secret store, the substrate the P27-02 battery uses.
func p2704rPeerServer(t *testing.T) (*Server, func()) {
	t.Helper()
	dir := t.TempDir()
	t.Setenv("PROBE_SERVERS_DB", filepath.Join(dir, "servers.json"))
	t.Setenv("PROBE_PEER_SECRET_STORE", filepath.Join(dir, "peer-secrets.json"))
	return newV1TestServer(t)
}

// syncBuffer is a log sink safe to read while the relay keeps writing.
type syncBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *syncBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *syncBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

func TestP2704RNoDeadlockOnFailedDial(t *testing.T) {
	upstream := p2704rClosedPort(t)
	srv, cleanup := p2704rPeerServer(t)
	defer cleanup()

	body := fmt.Sprintf(`{"id":"dead-1","upstream":%q,"token":"test-token","enabled":true,"uplink_type":"always-on"}`, upstream)
	if rec := p2702Do(srv, "POST", "/api/v1/peers", body); rec.Code != http.StatusCreated {
		t.Fatalf("create always-on: %d %s", rec.Code, rec.Body.String())
	}

	// Let the first dial fail and the loop reach its post-run bookkeeping —
	// the exact region that used to re-lock pm.mu. 2 s is >3× a refused
	// connect on loopback; the assertion below does not depend on the value.
	time.Sleep(2 * time.Second)

	// Pre-fix: all three hang forever (the reviewer measured 000/000/000).
	// Post-fix: all three answer promptly. Budget 5 s per request.
	for _, path := range []string{"/api/v1/servers", "/api/v1/health", "/api/v1/peers"} {
		code, ok := p2704rGetBounded(srv, path, 5*time.Second)
		if !ok {
			t.Fatalf("GET %s never answered within 5s after a failed dial — "+
				"peerManager.mu is deadlocked (F1 regression). A helper that locks "+
				"pm.mu was called while pm.mu was held (peers.go spawnLoop drop path).", path)
		}
		if code != http.StatusOK {
			t.Fatalf("GET %s = %d after a failed dial, want 200", path, code)
		}
	}
}

func TestP2704RAlwaysOnRedials(t *testing.T) {
	upstream := p2704rClosedPort(t)
	srv, cleanup := p2704rPeerServer(t)
	defer cleanup()

	var logs syncBuffer
	prev := log.Writer()
	log.SetOutput(&logs)
	defer log.SetOutput(prev)

	body := fmt.Sprintf(`{"id":"redial-1","upstream":%q,"token":"test-token","enabled":true,"uplink_type":"always-on"}`, upstream)
	if rec := p2702Do(srv, "POST", "/api/v1/peers", body); rec.Code != http.StatusCreated {
		t.Fatalf("create always-on: %d %s", rec.Code, rec.Body.String())
	}

	// First attempt is immediate; the §4 backoff is 1 s before the second, so
	// ~4 s of wall clock covers two attempts with margin on a loaded box.
	deadline := time.Now().Add(12 * time.Second)
	for time.Now().Before(deadline) {
		if strings.Count(logs.String(), "skipped:") >= 2 {
			break
		}
		time.Sleep(100 * time.Millisecond)
	}
	attempts := strings.Count(logs.String(), "skipped:")
	if attempts < 2 {
		t.Fatalf("always-on peer made %d dial attempt(s) in 12s against a dead port, want ≥2 "+
			"(§3.3 redial). Log tail:\n%s", attempts, p2704rTail(logs.String(), 1200))
	}
	// §3.3 also demands the surface stay answerable while it retries.
	if code, ok := p2704rGetBounded(srv, "/api/v1/peers", 5*time.Second); !ok || code != http.StatusOK {
		t.Fatalf("GET /api/v1/peers during redial = %d (answered=%v), want 200", code, ok)
	}
}

// p2704rTail returns the last n bytes of s (log dumps in a failure message
// would otherwise bury the assertion).
func p2704rTail(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return "…" + s[len(s)-n:]
}
