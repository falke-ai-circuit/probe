package server

import (
	"crypto/tls"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/gorilla/websocket"
)

// TestP33_06_PlaintextUpgradeLine — P33-02 A6a: the server logs
// `[ws] plaintext upgrade from <ip>` once for every non-TLS /ws upgrade and
// nothing for a TLS (wss) upgrade. The IP is the resolved client IP from
// clientIP (P33-06: X-Forwarded-For only from a trusted proxy peer).
func TestP33_06_PlaintextUpgradeLine(t *testing.T) {
	auth := http.Header{"Authorization": []string{"Bearer test-token"}}

	waitFor := func(read func() string, substr string, want int) (string, bool) {
		deadline := time.Now().Add(3 * time.Second)
		for time.Now().Before(deadline) {
			if got := strings.Count(read(), substr); got >= want {
				return read(), true
			}
			time.Sleep(10 * time.Millisecond)
		}
		return read(), false
	}

	t.Run("plaintext upgrade logs once with the resolved IP", func(t *testing.T) {
		srv, cleanup := newV1TestServer(t)
		defer cleanup()
		read, restore := p3306LogCapture(t)
		defer restore()

		ts := httptest.NewServer(srv.mux)
		wsURL := "ws" + strings.TrimPrefix(ts.URL, "http") + "/ws"
		conn, _, err := websocket.DefaultDialer.Dial(wsURL, auth)
		if err != nil {
			ts.Close()
			t.Fatalf("plaintext dial %s: %v", wsURL, err)
		}
		want := "[ws] plaintext upgrade from 127.0.0.1\n"
		if _, ok := waitFor(read, want, 1); !ok {
			_ = conn.Close()
			ts.Close()
			t.Fatalf("no %q line after a plaintext upgrade; log=%q", strings.TrimSpace(want), read())
		}
		// Give the handler a beat so a duplicate log (if any) would show.
		time.Sleep(50 * time.Millisecond)
		if n := strings.Count(read(), "[ws] plaintext upgrade from"); n != 1 {
			_ = conn.Close()
			ts.Close()
			t.Fatalf("plaintext upgrade logged %d times, want exactly 1; log=%q", n, read())
		}
		_ = conn.Close()
		ts.Close()
	})

	t.Run("TLS upgrade logs nothing", func(t *testing.T) {
		srv, cleanup := newV1TestServer(t)
		defer cleanup()
		read, restore := p3306LogCapture(t)
		defer restore()

		ts := httptest.NewTLSServer(srv.mux)
		wssURL := "wss" + strings.TrimPrefix(ts.URL, "https") + "/ws"
		d := websocket.Dialer{TLSClientConfig: &tls.Config{InsecureSkipVerify: true}} // test-only cert
		conn, _, err := d.Dial(wssURL, auth)
		if err != nil {
			ts.Close()
			t.Fatalf("wss dial %s: %v", wssURL, err)
		}
		time.Sleep(150 * time.Millisecond)
		_ = conn.Close()
		ts.Close()
		if logText := read(); strings.Contains(logText, "[ws] plaintext upgrade from") {
			t.Fatalf("TLS upgrade emitted a plaintext upgrade line; log=%q", logText)
		}
	})

	t.Run("trusted proxy X-Forwarded-For is the logged IP", func(t *testing.T) {
		srv, cleanup := newV1TestServer(t)
		defer cleanup()
		srv.SetTrustedProxyCIDR("127.0.0.1/32")
		read, restore := p3306LogCapture(t)
		defer restore()

		ts := httptest.NewServer(srv.mux)
		wsURL := "ws" + strings.TrimPrefix(ts.URL, "http") + "/ws"
		h := http.Header{
			"Authorization":   []string{"Bearer test-token"},
			"X-Forwarded-For": []string{"100.64.0.7"},
		}
		conn, _, err := websocket.DefaultDialer.Dial(wsURL, h)
		if err != nil {
			ts.Close()
			t.Fatalf("plaintext dial %s: %v", wsURL, err)
		}
		want := "[ws] plaintext upgrade from 100.64.0.7\n"
		if _, ok := waitFor(read, want, 1); !ok {
			_ = conn.Close()
			ts.Close()
			t.Fatalf("no %q line from a trusted proxy peer; log=%q", strings.TrimSpace(want), read())
		}
		_ = conn.Close()
		ts.Close()
	})
}
