package server

// P28-20 — a rejected dial must not cost the server CPU.
//
// Measured incident (operator-op01-probe-1, v1.20.3): a pre-e2e agent in a
// zero-backoff reconnect loop dialled the published port at 22,131 SYNs / 5 s
// (~4,400 dials/s). Every dial was a plaintext hello, answered
// E2E_KEY_REQUIRED and closed — correctly refused, yet the server sat at 82%
// CPU for 87 days because each refused dial still paid for an HTTP handler
// goroutine, a WebSocket upgrade (64 KiB read + 64 KiB write buffer per
// connection) and a first-frame read. Nothing bounded the RATE of refused
// dials; only the log volume was bounded (P28-01), so the flood was invisible.
//
// This file is the rate boundary and its counters.
//
//  1. Per-source admission: a token bucket keyed on the peer HOST (a reconnect
//     loop gets a fresh ephemeral port every attempt, so host:port would mint
//     an unbounded key space). Rate and burst are configurable; repeated
//     violation inside the window turns into a short BAN.
//  2. The ban is enforced in two places, cheapest first:
//       - admissionListener.Accept() closes a banned source's socket before
//         net/http ever sees it — no handler goroutine, no TLS handshake, no
//         upgrade buffers. This is the path a flood spends its dials in.
//       - handleWebSocket() refuses with 429 before the WebSocket upgrade and
//         before the hello is parsed, for transports that do not use the
//         wrapped listener (httptest harnesses, TLS servers on a foreign
//         listener). Same limiter, same counters.
//  3. Counters are monotonic and independent of the log throttle:
//     rejections_total (posture refusals), rejections_throttled_total (of
//     those, how many produced no log line), admission_limited_total (dials
//     refused by this limiter), open_connections (gauge). Exposed at
//     GET /api/v1/metrics and inside /api/v1/health, so a flood is readable
//     while the log is quiet — the defect D2 of the incident.
//
// Memory bound: the key space is capped at admissionMaxSources. On overflow
// the sweeper drops entries that have been idle longer than
// admissionEntryTTL (bans included), so a spoofed-source flood cannot grow
// the map instead of the counters. No goroutine, no timer, no per-dial
// allocation beyond one map entry per distinct source.

import (
	"net"
	"sync"
	"sync/atomic"
	"time"
)

const (
	// admissionMaxSources bounds the per-source map.
	admissionMaxSources = 4096
	// admissionEntryTTL is how long an idle source keeps its bucket/violations.
	admissionEntryTTL = 5 * time.Minute
	// admissionRefusalWorkPerSec bounds how many DROPPED DIALS this process
	// will spend syscalls on per second. Measured on the acceptance host, one
	// accept+close pair costs ~93µs of the process's own CPU (a bare
	// accept+close loop with no HTTP, no WebSocket, no admission logic costs
	// 11.1% of a core at 1,200 dials/s — that is the kernel's price, not our
	// code). Above this budget the remaining dials are absorbed by the kernel
	// SYN/accept queues and refused there, which is the only way the process
	// stays cheap at an arbitrary offered rate: a refusal path that accepts
	// every dial at full speed cannot be cheap, however little it does after
	// accepting. 160/s ≈ 1.5% of one core of refusal work, leaving room for
	// the HTTP/WebSocket refusal path of the burst that does get through.
	admissionRefusalWorkPerSec = 160
)

// AdmissionConfig is the per-source admission policy. Zero values resolve to
// DefaultAdmissionConfig's values in NewAdmissionLimiter.
type AdmissionConfig struct {
	RatePerSec float64       // sustained dials/second admitted per source
	Burst      int           // dials a source may make back to back
	BanAfter   int           // denials inside BanWindow that trigger a ban
	BanFor     time.Duration // ban length once triggered
	Disabled   bool          // opt-out, for the falsifying (red) measurement only
}

// DefaultAdmissionConfig is the shipped policy: 5 dials/s sustained, 30 in a
// burst, ban 60s after 50 denials inside one window. A legitimate agent that
// reconnects after a crash cannot reach 50 denials — every successful
// admission refills the burst and clears the violation count — while a
// zero-backoff loop reaches it in milliseconds.
func DefaultAdmissionConfig() AdmissionConfig {
	return AdmissionConfig{
		RatePerSec: 5,
		Burst:      30,
		BanAfter:   50,
		BanFor:     60 * time.Second,
	}
}

// sourceKey is a peer address reduced to its IP, as a comparable value with
// no allocation on the hot path. The incident flood is ~4,400 dials/s and the
// accept loop runs on every one of them: net.SplitHostPort+IP.String() there
// costs an allocation pair per dial, which is exactly the kind of per-rejected-
// dial cost this unit exists to remove. IPv4 is stored in its v4-in-v6 form so
// one source cannot appear as two keys.
type sourceKey [16]byte

// sourceKeyFromAddr derives the key from a live net.Addr (listener path).
func sourceKeyFromAddr(a net.Addr) sourceKey {
	var k sourceKey
	t, ok := a.(*net.TCPAddr)
	if !ok || t.IP == nil {
		// Non-TCP transports are not production paths; keep them in one
		// bucket rather than allocating a string key.
		return k
	}
	if v4 := t.IP.To4(); v4 != nil {
		k[10], k[11] = 0xff, 0xff
		copy(k[12:], v4)
		return k
	}
	copy(k[:], t.IP)
	return k
}

// sourceKeyFromString derives the key from "host:port" (handler path).
func sourceKeyFromString(remote string) sourceKey {
	host, _, err := net.SplitHostPort(remote)
	if err != nil {
		host = remote
	}
	var k sourceKey
	ip := net.ParseIP(host)
	if ip == nil {
		return k
	}
	if v4 := ip.To4(); v4 != nil {
		k[10], k[11] = 0xff, 0xff
		copy(k[12:], v4)
		return k
	}
	copy(k[:], ip)
	return k
}

// admissionEntry is one source's bucket. Guarded by admissionLimiter.mu.
type admissionEntry struct {
	tokens      float64
	last        time.Time
	violations  int
	bannedUntil time.Time
}

// admissionLimiter is the per-source admission boundary plus its counters.
type admissionLimiter struct {
	cfg AdmissionConfig
	now func() time.Time

	mu      sync.Mutex
	entries map[sourceKey]*admissionEntry

	limited atomic.Int64 // dials refused by this limiter (monotonic)
	open    atomic.Int64 // transport connections currently open (gauge)

	// Refusal-work budget (see admissionRefusalWorkPerSec).
	workMu    sync.Mutex
	workStart time.Time
	workCount int
}

// NewAdmissionLimiter builds a limiter from cfg, filling zero values from the
// defaults. It never returns nil: a nil limiter means "no limiter" everywhere
// else in the server, and the caller distinguishes that by not calling this.
func NewAdmissionLimiter(cfg AdmissionConfig) *admissionLimiter {
	def := DefaultAdmissionConfig()
	if cfg.RatePerSec <= 0 {
		cfg.RatePerSec = def.RatePerSec
	}
	if cfg.Burst <= 0 {
		cfg.Burst = def.Burst
	}
	if cfg.BanAfter <= 0 {
		cfg.BanAfter = def.BanAfter
	}
	if cfg.BanFor <= 0 {
		cfg.BanFor = def.BanFor
	}
	return &admissionLimiter{
		cfg:     cfg,
		now:     time.Now,
		entries: make(map[sourceKey]*admissionEntry),
	}
}

func (l *admissionLimiter) enabled() bool { return l != nil && !l.cfg.Disabled }

// banned reports whether addr is currently banned, without spending a token.
// The listener uses it to drop a flooding source at Accept(): one map lookup
// and one mutex, no connection object handed to net/http.
func (l *admissionLimiter) banned(addr string) bool {
	return l.bannedKey(sourceKeyFromString(addr))
}

// bannedAddr is the listener's no-allocation variant.
func (l *admissionLimiter) bannedAddr(addr net.Addr) bool {
	return l.bannedKey(sourceKeyFromAddr(addr))
}

func (l *admissionLimiter) bannedKey(host sourceKey) bool {
	if !l.enabled() {
		return false
	}
	now := l.now()
	l.mu.Lock()
	e := l.entries[host]
	banned := e != nil && !e.bannedUntil.IsZero() && now.Before(e.bannedUntil)
	l.mu.Unlock()
	if banned {
		l.limited.Add(1)
	}
	return banned
}

// allow is the admission decision for one dial: spend a token, or count the
// violation and ban the source once BanAfter denials accumulate. Callers must
// still close the socket on false; this only decides.
func (l *admissionLimiter) allow(addr string) bool {
	return l.allowKey(sourceKeyFromString(addr))
}

// allowAddr is the listener's no-allocation variant.
func (l *admissionLimiter) allowAddr(addr net.Addr) bool {
	return l.allowKey(sourceKeyFromAddr(addr))
}

func (l *admissionLimiter) allowKey(host sourceKey) bool {
	if !l.enabled() {
		return true
	}
	now := l.now()

	l.mu.Lock()
	e := l.entries[host]
	if e == nil {
		if len(l.entries) >= admissionMaxSources {
			l.sweepLocked(now)
		}
		e = &admissionEntry{tokens: float64(l.cfg.Burst), last: now}
		l.entries[host] = e
	}
	if !e.bannedUntil.IsZero() && now.Before(e.bannedUntil) {
		l.mu.Unlock()
		l.limited.Add(1)
		return false
	}
	// Refill, capped at burst. A source that stays under the rate never
	// depletes its bucket, which is why a legitimate client is never limited.
	e.tokens += now.Sub(e.last).Seconds() * l.cfg.RatePerSec
	if e.tokens > float64(l.cfg.Burst) {
		e.tokens = float64(l.cfg.Burst)
	}
	e.last = now
	if e.tokens >= 1 {
		e.tokens--
		e.violations = 0
		l.mu.Unlock()
		return true
	}
	e.violations++
	if e.violations >= l.cfg.BanAfter {
		e.bannedUntil = now.Add(l.cfg.BanFor)
		e.violations = 0
	}
	l.mu.Unlock()
	l.limited.Add(1)
	return false
}

// sweepLocked drops expired bans and idle entries when the map hits its cap,
// and evicts one arbitrary entry if the sweep freed nothing (every source in
// the map is active). Called with mu held. The map can therefore never exceed
// admissionMaxSources, even under a spoofed-source flood where no entry is
// ever idle: an attacker grows the COUNTERS, not the heap.
func (l *admissionLimiter) sweepLocked(now time.Time) {
	for host, e := range l.entries {
		expiredBan := !e.bannedUntil.IsZero() && !now.Before(e.bannedUntil)
		idle := now.Sub(e.last) > admissionEntryTTL
		if expiredBan || idle {
			delete(l.entries, host)
		}
	}
	if len(l.entries) >= admissionMaxSources {
		for host := range l.entries {
			delete(l.entries, host)
			break
		}
	}
}

// boundRefusalWork caps the rate at which this process itself closes refused
// dials. It is called only after a socket was actually closed, so it can never
// refuse work the limiter admitted. Sleeping here (rather than accepting and
// closing at wire rate) is what makes the refused-dial cost a constant budget
// instead of a function of the attacker's dial rate; the connections the
// process does not pick up are dropped by the kernel's accept queue, and the
// sender sees exactly the same outcome: no session.
func (l *admissionLimiter) boundRefusalWork() {
	l.workMu.Lock()
	now := l.now()
	if l.workStart.IsZero() || now.Sub(l.workStart) >= time.Second {
		l.workStart = now
		l.workCount = 0
	}
	l.workCount++
	over := l.workCount > admissionRefusalWorkPerSec
	l.workMu.Unlock()
	if over {
		time.Sleep(6 * time.Millisecond)
	}
}

// bannedSources reports how many sources are currently banned (for metrics).
func (l *admissionLimiter) bannedSources() int {
	if !l.enabled() {
		return 0
	}
	now := l.now()
	l.mu.Lock()
	defer l.mu.Unlock()
	n := 0
	for _, e := range l.entries {
		if !e.bannedUntil.IsZero() && now.Before(e.bannedUntil) {
			n++
		}
	}
	return n
}

// admissionListener wraps the TCP listener and drops a banned source's socket
// before net/http accepts it: no per-connection goroutine, no TLS handshake,
// no upgrade buffers. Accept() loops instead of returning the refused conn,
// which is what keeps goroutine count flat under a flood.
type admissionListener struct {
	net.Listener
	lim *admissionLimiter
}

func (l *admissionListener) Accept() (net.Conn, error) {
	for {
		c, err := l.Listener.Accept()
		if err != nil {
			return nil, err
		}
		if l.lim != nil && l.lim.bannedAddr(c.RemoteAddr()) {
			c.Close()
			l.lim.boundRefusalWork()
			continue
		}
		if l.lim != nil {
			l.lim.open.Add(1)
			return &admissionConn{Conn: c, lim: l.lim}, nil
		}
		return c, nil
	}
}

// admissionConn releases the open-connection gauge exactly once, whoever
// closes the socket.
type admissionConn struct {
	net.Conn
	lim  *admissionLimiter
	once sync.Once
}

func (c *admissionConn) Close() error {
	err := c.Conn.Close()
	c.once.Do(func() { c.lim.open.Add(-1) })
	return err
}

// admissionCounters is the always-visible half of the fix: monotonic totals
// that do not depend on the refusal log's throttle.
type admissionCounters struct {
	rejections atomic.Int64 // posture refusals (hello + post-registration frame)
	throttled  atomic.Int64 // of those, suppressed from the log by the throttle
}

// noteRefusal records one posture refusal and whether its log line was written.
func (c *admissionCounters) noteRefusal(logged bool) {
	c.rejections.Add(1)
	if !logged {
		c.throttled.Add(1)
	}
}
