package server

// P28-01 — the refusal path logs unbounded and burns the host.
//
// Measured on operator-op01-probe-1 (probe:v1.20.1): 420,856
// "refusing plaintext agent hello" lines = 71 MB in 4m17s (~1,600 lines/s),
// 7.8 GB of log in 20 minutes from a client in a reconnect loop. The refusal
// itself was correct; the unthrottled log.Printf per attempt was the defect.
//
// This file bounds the LOG volume only. Every refusal still happens: the typed
// code is still written, the payload is still sent, the socket is still closed
// (server_ws.go). Nothing here can weaken or bypass the e2e posture, and the
// e2e manager's decision logic is never consulted.
//
// Bound, stated exactly: one throttle instance per refusal class emits at most
// maxLinesPerWindow first-occurrence lines plus at most one summary line per
// window, regardless of how many refusals arrive. With window=30s and
// maxLines=8 that is <= 9 lines / 30s = 0.3 lines/s against a measured 1,600
// lines/s — constant, not proportional to attempts.
//
// Key-space bound (why a hostile client cannot grow memory instead of disk):
//   - the key is class + the peer HOST, never host:port. A reconnect loop —
//     exactly the shape of the incident — gets a fresh ephemeral port per
//     attempt, so a port-keyed map would grow without bound for one client.
//   - entries live only for one window and are dropped wholesale at rollover,
//     so the map holds at most the distinct peers seen in the last 30s.
//   - maxLines caps how many keys can ever be announced per window, and the
//     announcement path stops adding keys once that cap is reached, so the
//     map has a hard ceiling of maxLines entries.
// No goroutine, timer, or per-attempt allocation exists on the refusal path.

import (
	"log"
	"net"
	"sync"
	"time"
)

const (
	// refusalLogWindow is both the key lifetime and the summary period.
	refusalLogWindow = 30 * time.Second
	// refusalLogMaxLinesPerWindow is the hard cap on first-occurrence lines a
	// single refusal class may emit per window. One peer in a reconnect loop
	// costs one line per window after the first.
	refusalLogMaxLinesPerWindow = 8
)

// refusalClass names one refusal family: its throttle key prefix, the
// first-occurrence line format (last verb is the remote addr), and the
// periodic summary format (%d = suppressed count, last verb = last remote).
type refusalClass struct {
	key     string
	first   string
	summary string
}

type refusalLogThrottle struct {
	mu          sync.Mutex
	window      time.Duration
	maxLines    int
	now         func() time.Time
	logf        func(format string, args ...interface{})
	windowStart time.Time
	seen        map[string]struct{} // class-deduped peer hosts announced this window
	lines       int                 // first-occurrence lines emitted this window
	suppressed  int64               // refusals since the last summary line
	lastAddr    string              // last suppressed peer, for the summary
}

func newRefusalLogThrottle(window time.Duration, maxLines int) *refusalLogThrottle {
	return &refusalLogThrottle{
		window:   window,
		maxLines: maxLines,
		now:      time.Now,
		logf:     log.Printf,
		seen:     make(map[string]struct{}),
	}
}

// refusalHost reduces a peer address to its host so that per-connection
// ephemeral ports do not mint a new throttle key on every attempt.
func refusalHost(remoteAddr string) string {
	if host, _, err := net.SplitHostPort(remoteAddr); err == nil {
		return host
	}
	return remoteAddr
}

// refused records one refusal of class c from addr and logs it if the bound
// allows. prefix carries any class-specific fields that precede the remote
// addr in the first-occurrence format (e.g. the agent id).
//
// Callers must still perform the refusal itself; this only decides whether a
// line is written.
func (t *refusalLogThrottle) refused(c refusalClass, addr string, prefix ...interface{}) {
	if t == nil {
		return
	}
	now := t.now()

	t.mu.Lock()
	if t.windowStart.IsZero() {
		t.windowStart = now
	}
	var summaryCount int64
	var summaryLast string
	if now.Sub(t.windowStart) >= t.window {
		// Roll the window: one summary line accounts for everything
		// suppressed since the previous one, then the dedupe state resets so
		// a still-broken peer is re-announced once per window.
		summaryCount, summaryLast = t.suppressed, t.lastAddr
		t.windowStart = now
		t.seen = make(map[string]struct{}, t.maxLines)
		t.lines = 0
		t.suppressed = 0
	}

	key := c.key + "|" + refusalHost(addr)
	_, announced := t.seen[key]
	if announced || t.lines >= t.maxLines {
		t.suppressed++
		t.lastAddr = addr
		t.mu.Unlock()
		if summaryCount > 0 {
			t.logf(c.summary, summaryCount, summaryLast)
		}
		return
	}
	t.seen[key] = struct{}{}
	t.lines++
	t.mu.Unlock()

	if summaryCount > 0 {
		t.logf(c.summary, summaryCount, summaryLast)
	}
	args := make([]interface{}, 0, len(prefix)+1)
	args = append(args, prefix...)
	args = append(args, addr)
	t.logf(c.first, args...)
}

// plaintextHelloRefusals bounds server_ws.go's pre-registration refusal
// (posture on, plaintext TEXT hello): the flood site of P28-01.
var plaintextHelloRefusals = newRefusalLogThrottle(refusalLogWindow, refusalLogMaxLinesPerWindow)

// plaintextFrameRefusals bounds the post-registration plaintext-frame refusal
// in handleMessages: same exposure, an agent that registers then sends
// plaintext in a loop.
var plaintextFrameRefusals = newRefusalLogThrottle(refusalLogWindow, refusalLogMaxLinesPerWindow)

// duplicateUplinkRefusals bounds the P30-17 registration refusal. A duplicate
// container whose supervisor restarts it dials once per crash; unbounded, that
// is the same disk-filling shape as P28-01's reconnect loop.
var duplicateUplinkRefusals = newRefusalLogThrottle(refusalLogWindow, refusalLogMaxLinesPerWindow)

// l3Refusals bounds the P31-56 L3 frame refusal: an agent whose keys are wrong
// (or an injector) can send forged frames in a loop, and each one is a drop.
// Same exposure as the two plaintext classes above; the LINK-fatal seq case is
// deliberately outside this throttle because it fires once, on a link that
// closes.
var l3Refusals = newRefusalLogThrottle(refusalLogWindow, refusalLogMaxLinesPerWindow)

var (
	// helloRefusalClass is the hello refusal's log shape. The wording of the
	// first line is preserved from the pre-P28-01 line (it is what made the
	// incident diagnosable) with the remote addr appended.
	helloRefusalClass = refusalClass{
		key:     "plaintext-hello",
		first:   "[server] e2e: refusing plaintext agent hello (posture on) — E2E_KEY_REQUIRED remote=%s",
		summary: "[server] e2e: refused %d plaintext hello(s) since last report (throttled log only; every one was refused and closed, last remote=%s)",
	}
	// frameRefusalClass is the post-registration plaintext-frame refusal.
	frameRefusalClass = refusalClass{
		key:     "plaintext-frame",
		first:   "[server] e2e: plaintext frame from %s on an e2e-active server — refusing (E2E_KEY_REQUIRED) remote=%s",
		summary: "[server] e2e: refused %d plaintext frame(s) since last report from %s (throttled log only; every one was refused)",
	}
	// duplicateUplinkClass is the P30-17 refusal of a second uplink from one
	// host. The first field is the host_id, the last is the refused relay id.
	// Throttled for the same reason as the two above: a duplicate container in
	// a restart loop dials on every crash, and each attempt is one line.
	duplicateUplinkClass = refusalClass{
		key:     "duplicate-host-uplink",
		first:   "[server] one uplink per host: host_id %s already holds an uplink — refusing this registration (relay=%s)",
		summary: "[server] one uplink per host: refused %d duplicate registration(s) since last report (every one was refused and closed, last relay=%s)",
	}
	// P31-56 l3RefusalClass is the L3 payload-frame refusal. The FRAME is
	// dropped and the link survives (a single forged frame is not evidence the
	// peer is desynced), so this is a bounded log line and nothing else. The
	// LINK-fatal case (seq reuse or gap) is NOT throttled: it happens once per
	// link, because the link closes, and an operator needs that line in full.
	l3RefusalClass = refusalClass{
		key:     "l3-frame-refused",
		first:   "[l3] payload frame from %s did not authenticate under its session keys — dropped, no fallback to the shared token, remote=%s",
		summary: "[l3] refused %d payload frame(s) since last report from %s (throttled log only; every one was dropped without a fallback attempt)",
	}
)
