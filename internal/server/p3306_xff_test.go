package server

// P33-06 — ALLOWED-CIDR MUST SEE THE REAL SOURCE (§5.1/§5.2 of the P33-02 TLS
// design, D-5/D-6): clientIP returns the host part of r.RemoteAddr ALWAYS and
// reads X-Forwarded-For only when the peer is inside --trusted-proxy-cidr.
//
//	TestP33_05_XFFIgnored        (A5a) untrusted peer carrying the header: the
//	                             header is dropped, the peer address is what is
//	                             evaluated, and one log line names the drop.
//	TestP33_05_TrustedProxy      (A5d) --trusted-proxy-cidr 10.10.10.1 restores
//	                             header trust for that peer only, with no
//	                             "ignoring" line.
//	TestP33_05_AllowlistTailnetOnly (A5e) --allowed-cidr 100.64.0.0/10 admits
//	                             100.64.0.7 and refuses 10.10.10.1 and
//	                             172.17.0.1.

import (
	"bytes"
	"log"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
)

// p3306LogCapture swaps the standard logger for a mutex-guarded buffer and
// returns a reader plus the restore func.
func p3306LogCapture(t *testing.T) (func() string, func()) {
	t.Helper()
	var mu sync.Mutex
	var buf bytes.Buffer
	prev := log.Writer()
	log.SetOutput(&p3306LockedWriter{mu: &mu, buf: &buf})
	read := func() string {
		mu.Lock()
		defer mu.Unlock()
		return buf.String()
	}
	restore := func() { log.SetOutput(prev) }
	t.Cleanup(restore)
	return read, restore
}

type p3306LockedWriter struct {
	mu  *sync.Mutex
	buf *bytes.Buffer
}

func (w *p3306LockedWriter) Write(p []byte) (int, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.buf.Write(p)
}

// p3306Guard serves /api/v1/health through ipFilterMiddleware and reports
// whether the handler ran plus the status code.
func p3306Guard(t *testing.T, srv *Server, path, remoteAddr, xff string) (called bool, code int) {
	t.Helper()
	mw := srv.ipFilterMiddleware(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		called = true
		w.WriteHeader(200)
	}))
	req := httptest.NewRequest("GET", path, nil)
	req.RemoteAddr = remoteAddr
	if xff != "" {
		req.Header.Set("X-Forwarded-For", xff)
	}
	rec := httptest.NewRecorder()
	mw.ServeHTTP(rec, req)
	return called, rec.Code
}

// TestP33_05_XFFIgnored — A5a: with --trusted-proxy-cidr empty the header is
// never read.
func TestP33_05_XFFIgnored(t *testing.T) {
	t.Run("untrusted_header_dropped_peer_evaluated", func(t *testing.T) {
		srv := NewServer("127.0.0.1:0", "tok", "")
		srv.SetAllowedCIDR("100.64.0.0/10")
		// no SetTrustedProxyCIDR call: the default is "trust nobody"

		read, _ := p3306LogCapture(t)
		called, code := p3306Guard(t, srv, "/api/v1/health", "127.0.0.1:12345", "8.8.8.8")

		if !called || code != 200 {
			t.Fatalf("127.0.0.1 + X-Forwarded-For: 8.8.8.8 → called=%v code=%d, want called=true code=200 (the header must be ignored and the peer 127.0.0.1 is localhost/allowed)", called, code)
		}
		logs := read()
		if !strings.Contains(logs, "ignoring X-Forwarded-For") {
			t.Fatalf("log does not carry the ignoring line:\n%s", logs)
		}
		if !strings.Contains(logs, `ignoring X-Forwarded-For "8.8.8.8" from untrusted peer 127.0.0.1`) {
			t.Fatalf("log line does not name the dropped value and the peer:\n%s", logs)
		}
		if n := strings.Count(logs, "ignoring X-Forwarded-For"); n != 1 {
			t.Fatalf("ignoring line logged %d times, want exactly 1:\n%s", n, logs)
		}
	})

	t.Run("outside_allowlist_header_cannot_admit", func(t *testing.T) {
		srv := NewServer("127.0.0.1:0", "tok", "")
		// 10.10.10.0/24 is IN the list: the old code admitted 8.8.8.8 by
		// claiming the header 10.10.10.5. It must now be refused on the peer.
		srv.SetAllowedCIDR("100.64.0.0/10,10.10.10.0/24")

		read, _ := p3306LogCapture(t)
		called, code := p3306Guard(t, srv, "/api/v1/health", "8.8.8.8:12345", "10.10.10.5")

		if called {
			t.Fatal("handler was called for peer 8.8.8.8 (outside the allowlist) because of the X-Forwarded-For header")
		}
		if code != http.StatusForbidden {
			t.Fatalf("code = %d, want 403", code)
		}
		if !strings.Contains(read(), `ignoring X-Forwarded-For "10.10.10.5" from untrusted peer 8.8.8.8`) {
			t.Fatalf("log does not name the drop:\n%s", read())
		}
	})
}

// TestP33_05_TrustedProxy — A5d: --trusted-proxy-cidr 10.10.10.1 restores header
// trust for that peer only, and logs no ignoring line.
func TestP33_05_TrustedProxy(t *testing.T) {
	srv := NewServer("127.0.0.1:0", "tok", "")
	srv.SetAllowedCIDR("100.64.0.0/10")
	srv.SetTrustedProxyCIDR("10.10.10.1")

	// The trusted proxy's header is honoured: 100.64.0.7 is admitted.
	{
		read, _ := p3306LogCapture(t)
		called, code := p3306Guard(t, srv, "/api/v1/health", "10.10.10.1:5555", "100.64.0.7")
		if !called || code != 200 {
			t.Fatalf("trusted peer 10.10.10.1 + XFF 100.64.0.7 → called=%v code=%d, want called=true code=200", called, code)
		}
		if logs := read(); strings.Contains(logs, "ignoring X-Forwarded-For") {
			t.Fatalf("trusted peer must not log the ignoring line:\n%s", logs)
		}
	}

	// A peer OUTSIDE the trusted range with the same header: ignored → 403.
	{
		read, _ := p3306LogCapture(t)
		called, code := p3306Guard(t, srv, "/api/v1/health", "10.10.10.2:5555", "100.64.0.7")
		if called {
			t.Fatal("handler was called for untrusted peer 10.10.10.2 because of X-Forwarded-For")
		}
		if code != http.StatusForbidden {
			t.Fatalf("code = %d, want 403", code)
		}
		if !strings.Contains(read(), `ignoring X-Forwarded-For "100.64.0.7" from untrusted peer 10.10.10.2`) {
			t.Fatalf("log does not name the drop for the untrusted peer:\n%s", read())
		}
	}
}

// TestP33_05_AllowlistTailnetOnly — A5e: with --allowed-cidr 100.64.0.0/10 only
// the tailnet entry (plus localhost, appended by the code) admits.
func TestP33_05_AllowlistTailnetOnly(t *testing.T) {
	srv := NewServer("127.0.0.1:0", "tok", "")
	srv.SetAllowedCIDR("100.64.0.0/10")
	p3306LogCapture(t)

	if called, code := p3306Guard(t, srv, "/api/v1/health", "100.64.0.7:40000", ""); !called || code != 200 {
		t.Fatalf("100.64.0.7 → called=%v code=%d, want called=true code=200", called, code)
	}
	if called, code := p3306Guard(t, srv, "/api/v1/health", "10.10.10.1:40000", ""); called || code != http.StatusForbidden {
		t.Fatalf("10.10.10.1 → called=%v code=%d, want called=false code=403", called, code)
	}
	if called, code := p3306Guard(t, srv, "/api/v1/health", "172.17.0.1:40000", ""); called || code != http.StatusForbidden {
		t.Fatalf("172.17.0.1 → called=%v code=%d, want called=false code=403", called, code)
	}
}
