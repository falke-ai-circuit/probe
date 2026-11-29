package server

// P28-20 — admission hardening tests.
//
// Coverage is split the way the defect is split:
//   - the limiter itself (bucket, burst, refill, ban, map bound, disabled),
//   - the cheap refusal path (429 BEFORE upgrade, no registration, no
//     goroutine per refused dial),
//   - the visibility half (counters rise while the refusal log stays throttled),
//   - no collateral (an e2e client at normal reconnect rates is never limited),
//   - the listener half (a banned source is closed in Accept, before net/http).

import (
	"bytes"
	"encoding/json"
	"fmt"
	"log"
	"net"
	"net/http"
	"net/http/httptest"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/falke-ai-circuit/probe/internal/crypto"
	"github.com/falke-ai-circuit/probe/internal/protocol"
	"github.com/gorilla/websocket"
)

// p2820Limiter builds a limiter with a controllable clock.
func p2820Limiter(cfg AdmissionConfig) (*admissionLimiter, *time.Time) {
	now := time.Date(2026, 11, 29, 12, 0, 0, 0, time.UTC)
	l := NewAdmissionLimiter(cfg)
	l.now = func() time.Time { return now }
	return l, &now
}

// TestP2820_BucketBurstBan pins the policy: burst admitted, next denied, refill
// admitted, repeated violation bans for exactly BanFor, ban expiry restores.
func TestP2820_BucketBurstBan(t *testing.T) {
	l, now := p2820Limiter(AdmissionConfig{RatePerSec: 2, Burst: 3, BanAfter: 2, BanFor: 10 * time.Second})
	addr := "10.0.0.9:5555"

	for i := 0; i < 3; i++ {
		if !l.allow(addr) {
			t.Fatalf("dial %d inside burst must be admitted", i)
		}
	}
	if l.allow("10.0.0.9:5556") {
		t.Fatal("dial past burst must be denied (fresh port, same source)")
	}
	if got := l.limited.Load(); got != 1 {
		t.Fatalf("admission_limited_total = %d after the first denial, want 1", got)
	}
	// 0.5s at 2/s = one token.
	*now = now.Add(500 * time.Millisecond)
	if !l.allow(addr) {
		t.Fatal("refilled token must be admitted")
	}
	// Bucket empty again; two denials reach BanAfter=2 → ban.
	if l.allow(addr) {
		t.Fatal("bucket must be empty again")
	}
	if l.allow(addr) {
		t.Fatal("second denial inside the window must also be refused")
	}
	if !l.banned(addr) {
		t.Fatal("source must be banned after BanAfter denials")
	}
	if got := l.limited.Load(); got != 4 {
		t.Fatalf("admission_limited_total = %d, want 4 (burst denial + two window denials + the ban check)", got)
	}
	// Ban is enforced even with a full bucket after refill.
	*now = now.Add(5 * time.Second)
	if l.allow(addr) {
		t.Fatal("banned source must stay refused before BanFor expires")
	}
	*now = now.Add(6 * time.Second)
	if !l.allow(addr) {
		t.Fatal("source must be admitted once the ban expires")
	}
}

// TestP2820_LegitRateNeverLimited is the policy-side proof for requirement 4:
// a client dialling well inside the rate never depletes a token, even over a
// long run, because every admission refills and clears violations.
func TestP2820_LegitRateNeverLimited(t *testing.T) {
	l, now := p2820Limiter(DefaultAdmissionConfig())
	addr := "192.0.2.10:40000"
	// 2 dials/s for 5 simulated minutes = 600 dials, far above the burst.
	for i := 0; i < 600; i++ {
		if !l.allow(addr) {
			t.Fatalf("legit dial %d at 2/s was limited (default rate %.1f/s)", i, l.cfg.RatePerSec)
		}
		*now = now.Add(500 * time.Millisecond)
	}
	if n := l.limited.Load(); n != 0 {
		t.Fatalf("admission_limited_total = %d for a client under the rate, want 0", n)
	}
}

// TestP2820_MapBounded — a spoofed-source flood must not grow the map instead
// of the counters.
func TestP2820_MapBounded(t *testing.T) {
	l, _ := p2820Limiter(AdmissionConfig{RatePerSec: 1, Burst: 1, BanAfter: 1, BanFor: time.Second})
	for i := 0; i < admissionMaxSources*2; i++ {
		l.allow(fmt.Sprintf("198.51.%d.%d:1000", (i/256)%256, i%256))
	}
	l.mu.Lock()
	n := len(l.entries)
	l.mu.Unlock()
	if n > admissionMaxSources {
		t.Fatalf("source map grew to %d, cap is %d", n, admissionMaxSources)
	}
}

// TestP2820_DisabledAllowsEverything — the red switch must be total, or the
// falsifying measurement proves nothing.
func TestP2820_DisabledAllowsEverything(t *testing.T) {
	l, _ := p2820Limiter(AdmissionConfig{Disabled: true, RatePerSec: 1, Burst: 1})
	for i := 0; i < 500; i++ {
		if !l.allow("203.0.113.5:9") {
			t.Fatalf("disabled limiter denied dial %d", i)
		}
	}
	if l.enabled() {
		t.Fatal("disabled config reported enabled")
	}
	if l.limited.Load() != 0 {
		t.Fatal("disabled limiter counted a refusal")
	}
}

// p2820PlaintextHello is the refused shape of the incident: a plaintext TEXT
// agent hello against an e2e-active server.
func p2820PlaintextHello(t *testing.T, name string) []byte {
	t.Helper()
	env := p2312AgentInfoEnvelope(t, name)
	data, err := json.Marshal(env)
	if err != nil {
		t.Fatal(err)
	}
	return data
}

// TestP2820_HandlerRefusesBeforeUpgrade — the acceptance-A mechanism at
// handler level: past the burst, a dial is answered 429 with no WebSocket
// upgrade. The measure that matters is that no agent registers and no
// per-dial goroutine accumulates.
func TestP2820_HandlerRefusesBeforeUpgrade(t *testing.T) {
	srv := NewServer("", "test-token", t.TempDir()+"/registry.json")
	t.Cleanup(func() { srv.registry.Stop() })
	srv.mux = http.NewServeMux()
	srv.mux.HandleFunc("/ws", srv.handleWebSocket)
	srv.mux.HandleFunc("GET /api/v1/metrics", srv.handleV1Metrics)
	srv.SetE2E("test-token", true)
	// Production policy, but a ban long enough that the refusal stays in the
	// token-bucket half — this test measures the pre-upgrade refusal, not the
	// listener (which has its own test).
	srv.SetAdmission(AdmissionConfig{RatePerSec: 1, Burst: 5, BanAfter: 1000000, BanFor: time.Hour})

	ts := httptest.NewServer(srv.mux)
	defer ts.Close()
	wsURL := strings.Replace(ts.URL, "http", "ws", 1) + "/ws"
	hello := p2820PlaintextHello(t, "p2820-flood")

	// Reset the P28-01 log throttle so this test observes only its own lines.
	plaintextHelloRefusals = newRefusalLogThrottle(refusalLogWindow, refusalLogMaxLinesPerWindow)
	var logBuf bytes.Buffer
	prevW, prevFlags := log.Writer(), log.Flags()
	log.SetOutput(&logBuf)
	log.SetFlags(0)
	t.Cleanup(func() { log.SetOutput(prevW); log.SetFlags(prevFlags) })

	baseGoroutines := runtime.NumGoroutine()
	const dials = 120
	refused429 := 0
	upgraded := 0
	for i := 0; i < dials; i++ {
		conn, resp, err := websocket.DefaultDialer.Dial(wsURL, http.Header{
			"Authorization": []string{"Bearer test-token"},
		})
		if err != nil {
			if resp != nil && resp.StatusCode == http.StatusTooManyRequests {
				refused429++
				continue
			}
			t.Fatalf("dial %d: unexpected error %v (status %v)", i, err, resp)
		}
		upgraded++
		conn.WriteMessage(websocket.TextMessage, hello)
		conn.SetReadDeadline(time.Now().Add(2 * time.Second))
		_, data, rerr := conn.ReadMessage()
		conn.Close()
		if rerr != nil {
			t.Fatalf("dial %d refused after upgrade: %v", i, rerr)
		}
		var refusal protocol.Envelope
		if err := json.Unmarshal(data, &refusal); err != nil {
			t.Fatalf("dial %d refusal not JSON: %v", i, err)
		}
		if refusal.Error == nil || refusal.Error.Code != "E2E_KEY_REQUIRED" {
			t.Fatalf("dial %d code = %+v, want E2E_KEY_REQUIRED", i, refusal.Error)
		}
	}

	if upgraded == 0 {
		t.Fatal("no dial reached the posture refusal — the limiter never let the burst through")
	}
	if refused429 == 0 {
		t.Fatal("no dial was refused with 429 — the limiter did not engage")
	}
	if _, err := srv.registry.GetHealth("p2820-flood"); err == nil {
		t.Fatal("plaintext agent registered — posture changed")
	}

	// No goroutine per refused dial: allow in-flight HTTP handlers to finish,
	// then compare. A per-dial goroutine leak would show dials-sized growth.
	time.Sleep(200 * time.Millisecond)
	after := runtime.NumGoroutine()
	if after-baseGoroutines > 20 {
		t.Fatalf("goroutines grew %d -> %d across %d refused dials: a refused dial is spawning work", baseGoroutines, after, dials)
	}

	snap := srv.admissionSnapshot()
	rejections := snap["rejections_total"].(int64)
	limited := snap["admission_limited_total"].(int64)
	if rejections != int64(upgraded) {
		t.Fatalf("rejections_total = %d, want %d (every upgraded plaintext hello was refused)", rejections, upgraded)
	}
	if limited != int64(refused429) {
		t.Fatalf("admission_limited_total = %d, want %d", limited, refused429)
	}
	t.Logf("dials=%d upgraded=%d refused429=%d rejections_total=%d admission_limited_total=%d goroutines=%d->%d",
		dials, upgraded, refused429, rejections, limited, baseGoroutines, after)
}

// TestP2820_VisibilityWhileLogThrottled — acceptance B at unit level: the log
// may show a handful of lines, the counters must show the whole flood.
func TestP2820_VisibilityWhileLogThrottled(t *testing.T) {
	srv := NewServer("", "test-token", t.TempDir()+"/registry.json")
	t.Cleanup(func() { srv.registry.Stop() })
	srv.mux = http.NewServeMux()
	srv.mux.HandleFunc("/ws", srv.handleWebSocket)
	srv.SetE2E("test-token", true)
	srv.SetAdmission(AdmissionConfig{RatePerSec: 5000, Burst: 100000, BanAfter: 1000000, BanFor: time.Hour})

	ts := httptest.NewServer(srv.mux)
	defer ts.Close()
	wsURL := strings.Replace(ts.URL, "http", "ws", 1) + "/ws"
	hello := p2820PlaintextHello(t, "p2820-visibility")

	plaintextHelloRefusals = newRefusalLogThrottle(refusalLogWindow, refusalLogMaxLinesPerWindow)
	var logBuf p2801LogCapture
	prevW := log.Writer()
	log.SetOutput(&logBuf)
	t.Cleanup(func() { log.SetOutput(prevW) })

	const dials = 300
	for i := 0; i < dials; i++ {
		conn, _, err := websocket.DefaultDialer.Dial(wsURL, http.Header{
			"Authorization": []string{"Bearer test-token"},
		})
		if err != nil {
			t.Fatalf("dial %d: %v", i, err)
		}
		conn.WriteMessage(websocket.TextMessage, hello)
		conn.SetReadDeadline(time.Now().Add(2 * time.Second))
		if _, _, err := conn.ReadMessage(); err != nil {
			t.Fatalf("dial %d read: %v", i, err)
		}
		conn.Close()
	}

	snap := srv.admissionSnapshot()
	rejections := snap["rejections_total"].(int64)
	throttled := snap["rejections_throttled_total"].(int64)
	logLines := logBuf.totalLines()

	if rejections != int64(dials) {
		t.Fatalf("rejections_total = %d, want %d (count must not be throttled)", rejections, dials)
	}
	if throttled == 0 {
		t.Fatalf("rejections_throttled_total = 0 — the log was not throttled, so this test cannot prove the counters survive a quiet log")
	}
	if throttled+int64(logLines) < rejections {
		t.Fatalf("throttled(%d)+logged(%d) = %d < rejections(%d): refusals are unaccounted for", throttled, logLines, throttled+int64(logLines), rejections)
	}
	if int64(logLines) >= rejections/2 {
		t.Fatalf("log lines %d are not throttled against %d refusals — the premise of D2 is not reproduced", logLines, rejections)
	}
	t.Logf("refusals=%d log_lines=%d throttled=%d (visible ratio %.1f%%)",
		rejections, logLines, throttled, 100*float64(logLines)/float64(rejections))
}

// TestP2820_LegitE2EClientNeverLimited — acceptance C at unit level: the
// existing e2e fixture connects, registers and keeps its session under the
// shipped default policy, including a burst of reconnects at a normal cadence.
func TestP2820_LegitE2EClientNeverLimited(t *testing.T) {
	srv := NewServer("", "test-token", t.TempDir()+"/registry.json")
	t.Cleanup(func() { srv.registry.Stop() })
	srv.mux = http.NewServeMux()
	srv.mux.HandleFunc("/ws", srv.handleWebSocket)
	srv.SetE2E("test-token", true)
	srv.SetAdmission(DefaultAdmissionConfig())

	ts := httptest.NewServer(srv.mux)
	defer ts.Close()
	wsURL := strings.Replace(ts.URL, "http", "ws", 1) + "/ws"

	mgr := crypto.NewManager("test-token", true)
	plain, err := json.Marshal(p2312AgentInfoEnvelope(t, "p2820-legit"))
	if err != nil {
		t.Fatal(err)
	}

	// A normal reconnect cadence: 5 dials, 200ms apart. Under a 5/s burst-30
	// policy this is 1/5 of the sustained rate.
	for i := 0; i < 5; i++ {
		conn, resp, err := websocket.DefaultDialer.Dial(wsURL, http.Header{
			"Authorization": []string{"Bearer test-token"},
		})
		if err != nil {
			t.Fatalf("legit dial %d refused (status %v): %v", i, resp, err)
		}
		cipher, err := mgr.Encrypt(plain)
		if err != nil {
			t.Fatal(err)
		}
		if err := conn.WriteMessage(websocket.BinaryMessage, cipher); err != nil {
			t.Fatalf("legit hello %d: %v", i, err)
		}
		// Registration is observable through the registry, not the log: the
		// sealed hello binds this agent id on the server.
		deadline := time.Now().Add(2 * time.Second)
		registered := false
		for time.Now().Before(deadline) {
			if _, err := srv.registry.GetHealth("p2820-legit"); err == nil {
				registered = true
				break
			}
			time.Sleep(20 * time.Millisecond)
		}
		if !registered {
			t.Fatalf("legit dial %d: sealed hello did not register the agent", i)
		}
		conn.Close()
		time.Sleep(200 * time.Millisecond)
	}

	if n := srv.admission.limited.Load(); n != 0 {
		t.Fatalf("a legitimate e2e client was limited %d time(s) under the default policy", n)
	}
}

// TestP2820_BannedSourceClosedAtAccept — the listener half: once banned, a
// dial is closed in Accept() and net/http never runs a handler for it. Proven
// by a hand-rolled HTTP GET on the wrapped listener: the connection is closed
// with no response, and admission_limited_total rises.
func TestP2820_BannedSourceClosedAtAccept(t *testing.T) {
	l, _ := p2820Limiter(AdmissionConfig{RatePerSec: 0.0001, Burst: 1, BanAfter: 1, BanFor: time.Hour})
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	handled := make(chan struct{}, 16)
	hs := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		handled <- struct{}{}
		w.WriteHeader(http.StatusOK)
	})}
	go hs.Serve(&admissionListener{Listener: ln, lim: l})
	defer hs.Close()

	addr := ln.Addr().String()
	// Spend the single token.
	if !l.allow(addr) {
		t.Fatal("first dial must be admitted")
	}
	// Arm the ban with one denial, then the next Accept must drop the socket.
	if l.allow(addr) {
		t.Fatal("second dial must be denied")
	}
	if !l.banned(addr) {
		t.Fatal("source is not banned")
	}

	conn, err := net.DialTimeout("tcp", addr, time.Second)
	if err != nil {
		t.Fatal(err)
	}
	conn.SetDeadline(time.Now().Add(2 * time.Second))
	_, _ = conn.Write([]byte("GET / HTTP/1.1\r\nHost: x\r\n\r\n"))
	buf := make([]byte, 64)
	_, rerr := conn.Read(buf)
	conn.Close()
	if rerr == nil {
		t.Fatal("banned source received a response — the listener did not close it at Accept")
	}
	select {
	case <-handled:
		t.Fatal("handler ran for a banned source: the refusal was not at Accept")
	case <-time.After(100 * time.Millisecond):
	}
}

// TestP2820_OpenConnGauge — the gauge counts transport connections and returns
// to zero when they close.
func TestP2820_OpenConnGauge(t *testing.T) {
	l, _ := p2820Limiter(DefaultAdmissionConfig())
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	wrapped := &admissionListener{Listener: ln, lim: l}
	c1, err := net.DialTimeout("tcp", ln.Addr().String(), time.Second)
	if err != nil {
		t.Fatal(err)
	}
	accepted, err := wrapped.Accept()
	if err != nil {
		t.Fatal(err)
	}
	if got := l.open.Load(); got != 1 {
		t.Fatalf("open_connections = %d after one accepted conn, want 1", got)
	}
	accepted.Close()
	if got := l.open.Load(); got != 0 {
		t.Fatalf("open_connections = %d after close, want 0", got)
	}
	c1.Close()
	wrapped.Close()
}

// TestP2820_MetricsEndpoint — the counters are readable over HTTP without the
// log, which is the whole point of D2.
func TestP2820_MetricsEndpoint(t *testing.T) {
	srv := NewServer("", "test-token", t.TempDir()+"/registry.json")
	t.Cleanup(func() { srv.registry.Stop() })
	srv.mux = http.NewServeMux()
	srv.mux.HandleFunc("GET /api/v1/metrics", srv.handleV1Metrics)
	srv.mux.HandleFunc("GET /api/v1/health", srv.handleV1Health)
	srv.refusals.noteRefusal(false)
	srv.refusals.noteRefusal(true)

	for _, path := range []string{"/api/v1/metrics", "/api/v1/health"} {
		rec := httptest.NewRecorder()
		srv.mux.ServeHTTP(rec, httptest.NewRequest("GET", path, nil))
		if rec.Code != http.StatusOK {
			t.Fatalf("%s status = %d", path, rec.Code)
		}
		var body map[string]interface{}
		if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
			t.Fatalf("%s not JSON: %v", path, err)
		}
		// writeJSON wraps every v1 response as {"ok":true,"data":{...}}.
		data, ok := body["data"].(map[string]interface{})
		if !ok {
			t.Fatalf("%s response has no data envelope: %s", path, rec.Body.String())
		}
		block := data
		if path == "/api/v1/health" {
			block, ok = data["admission"].(map[string]interface{})
			if !ok {
				t.Fatalf("%s has no admission block: %s", path, rec.Body.String())
			}
		}
		for _, key := range []string{"rejections_total", "rejections_throttled_total", "admission_limited_total", "open_connections"} {
			if _, ok := block[key]; !ok {
				t.Fatalf("%s missing %q", path, key)
			}
		}
		if got := block["rejections_total"].(float64); got != 2 {
			t.Fatalf("%s rejections_total = %v, want 2", path, got)
		}
		if got := block["rejections_throttled_total"].(float64); got != 1 {
			t.Fatalf("%s rejections_throttled_total = %v, want 1", path, got)
		}
	}
}

// TestP2820_SweepDropsExpiredBans keeps the sweeper honest: an expired ban must
// be collectable, or a long-lived server leaks one entry per hostile source.
func TestP2820_SweepDropsExpiredBans(t *testing.T) {
	l, now := p2820Limiter(AdmissionConfig{RatePerSec: 1, Burst: 1, BanAfter: 1, BanFor: time.Second})
	l.allow("192.0.2.1:1")
	l.allow("192.0.2.1:1") // denial → ban
	*now = now.Add(2 * time.Second)
	l.mu.Lock()
	l.sweepLocked(*now)
	n := len(l.entries)
	l.mu.Unlock()
	if n != 0 {
		t.Fatalf("sweeper left %d entries for an expired ban, want 0", n)
	}
}

// p2820Noop keeps sync/log/net imports honest if a helper is trimmed.
var _ = sync.Mutex{}
