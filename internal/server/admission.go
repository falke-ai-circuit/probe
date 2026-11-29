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
//
//     P28-25 (P28-24 B1): for an AUTHENTICATED dial the bucket is keyed on the
//     presented CREDENTIAL, not on the peer address. Address keying bans a
//     shared-NAT fleet's whole egress — measured: 60 agents behind one address
//     at the shipped 1s backoff crossed the 50-denial threshold in round 2 and
//     every socket was closed at Accept for a minute.
//
//     P28-27 (P28-26 B1 + B2a): the credential is a SUBDIVISION of an address,
//     never a replacement for it. Keying on the credential alone was measured
//     inert at the shipped posture — every agent dials one shared token
//     (agent.go:565) with rotation off (--token-ttl 0), so N agents produced
//     ONE bucket and the fleet still banned itself — and it made a ban
//     credential-GLOBAL: looping the token from one address denied every other
//     holder of it from every address. The key is now the PAIR
//     (credential, address). A credential can therefore only ever subdivide the
//     egress it was presented from; it can never place two addresses in one
//     bucket, and no credential holder can deny a peer at a different address.
//     Per-agent identity would need a per-agent credential the deployment does
//     not issue (enrollment issues certificates, not bearer tokens) — that is
//     an enrollment feature leg, not a keying change.
//
//     What actually admits a 60-agent single-credential fleet is therefore the
//     BUDGET below, sized to the deployment, not the key. The address key is
//     kept for dials that present no accepted credential — that is the flood
//     shape (the incident was a plaintext loop with no token), and it is the
//     only shape the listener can recognise before HTTP headers are read.
//  2. The ban is enforced in two places, cheapest first:
//       - admissionListener.Accept() closes a banned source's socket before
//         net/http ever sees it — no handler goroutine, no TLS handshake, no
//         upgrade buffers. This is the path a flood spends its dials in.
//       - handleWebSocket() refuses with 429 before the WebSocket upgrade and
//         before the hello is parsed, for transports that do not use the
//         wrapped listener (httptest harnesses, TLS servers on a foreign
//         listener). Same limiter, same counters.
//
//     P28-27 (B2b): an identity ban is MIRRORED onto the address it was earned
//     from, because Accept() can see an address and nothing else. Without the
//     mirror an authenticated flood created no address entry, so every refused
//     dial was accepted and paid for in the handler — measured 41,861 refusals
//     with dropped_at_accept=0 at 167µs each (49.87% of a core). The mirror is
//     one-way: identity -> address, never address -> identity, which is what
//     keeps a flood at one address from denying a peer's credential elsewhere.
//  3. Counters are monotonic and independent of the log throttle:
//     rejections_total (posture refusals), rejections_throttled_total (of
//     those, how many produced no log line), admission_limited_total (dials
//     refused by this limiter), open_connections (gauge). Exposed at
//     GET /api/v1/metrics and inside /api/v1/health, so a flood is readable
//     while the log is quiet — the defect D2 of the incident.
//
// Memory bound: the key space is capped at admissionMaxSources. On overflow a
// rate-limited sweeper drops entries that have been idle longer than
// admissionEntryTTL, and every other insertion evicts ONE entry that is not
// under a live ban — a ban is never evicted before it expires, and when every
// entry is banned the new insertion is refused instead of the ban being
// discarded (P28-24 F4). No goroutine, no timer, no per-dial allocation beyond
// one map entry per distinct source.

import (
	"crypto/sha256"
	"fmt"
	"log"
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
	// admissionSweepInterval bounds how often the full-map sweep may run. The
	// sweep is O(admissionMaxSources) under the limiter's global mutex: measured
	// 81.5-89.4µs per new-source decision once the map is full (P28-24 F4),
	// i.e. a per-dial cost that appears exactly under the spoofed-source flood
	// the bound exists for, and it serialises every other source's admission.
	// At most one full sweep per interval (~4/s ≈ 0.4ms/s of a core); every
	// other insertion evicts one non-banned entry, so the per-dial cost at the
	// cap is one map iteration in the common case instead of a 4096-entry scan.
	admissionSweepInterval = 250 * time.Millisecond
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
	// admissionRefusalSleep is the pace applied per dropped dial once the
	// per-second allowance is spent. P28-24 F3: 160 is the UN-SLEPT allowance,
	// not the achieved bound even on the paced path — the counter resets each
	// second and the first 160 dials cost no sleep, so the worker's steady-state
	// drain is ~160 + (remaining time / 6ms) and was measured at 305-358 dials/s
	// (three runs). P28-25 (F2) moved that sleep out of the accept goroutine, so
	// the ACHIEVED drop rate is now the offered rate — the accept loop sheds
	// without sleeping — and the measured cost of a refused dial is 58µs
	// (23.75% of a core at 4,087 dropped/s) against 143µs with admission OFF
	// (143.67%). The budget still bounds the sleeping worker; it no longer bounds
	// what the listener accepts, which is the trade F2 asked for.
	admissionRefusalSleep = 6 * time.Millisecond
)

// AdmissionConfig is the per-source admission policy. Zero values resolve to
// DefaultAdmissionConfig's values in NewAdmissionLimiter.
type AdmissionConfig struct {
	RatePerSec float64       // sustained dials/second admitted per source
	Burst      int           // dials a source may make back to back
	BanAfter   int           // denials inside BanWindow that trigger a ban
	BanFor     time.Duration // ban length once triggered
	BanWindow  time.Duration // window over which denials accumulate toward a ban
	Disabled   bool          // opt-out, for the falsifying (red) measurement only
}

// DefaultAdmissionConfig is the shipped policy: 8 dials/s sustained, a 64-dial
// burst, ban 60s after 50 denials inside a 60s window.
//
// P28-27 (P28-26 B1): the BURST is sized to the DEPLOYMENT; the rate is not.
// The fleet is 60 agents behind one egress (parent-measured), and a fleet
// restart is one dial per agent at once — a 60-dial STORM. The previous burst
// of 30 admitted half of that storm and refused the other half, and the refusals
// crossed the 50-denial threshold, so the egress the whole fleet shares was
// banned: the fleet locked itself out on every restart. 64 is the storm plus
// four dials of slack.
//
// The sustained rate stays LOW on purpose, because a healthy fleet does not
// sustain dials at all: agents connect once and hold the connection, so a
// fleet's steady-state dial rate is near zero and 8/s is generous for churn
// (agents flapping one at a time). A 60-dial/s SUSTAINED rate is not a working
// fleet — it is a zero-backoff crash-loop, which is the shape this limiter
// exists to ban, and it must still be banned:
//   - burst >= 60, or the fleet's cold storm is refused and bans itself;
//   - rate low enough that a tight loop still reaches 50 denials — the pinned
//     cell TestP2825_UnauthenticatedLoopStillBanned drives 120 consecutive
//     dials, which takes ~120ms over HTTP, so a high rate refills the bucket
//     mid-loop and the ban stops arming (measured at rate 64: 49 denials, ban
//     never armed, cell red — the cell is a constraint on this number, not
//     something to weaken).
//
// 64 burst / 8 per second satisfies both. A zero-backoff loop admits 64 then
// arms the ban inside a second. A legitimate agent that reconnects after a
// crash cannot reach 50 denials — every successful admission refills the
// bucket and clears the violation count. P28-25/P28-24 F5: the window is real
// — a denial older than BanWindow no longer counts toward the next ban, so a
// NAT peer that misses a token twice an hour cannot accumulate one.
func DefaultAdmissionConfig() AdmissionConfig {
	return AdmissionConfig{
		RatePerSec: 8,
		Burst:      64,
		BanAfter:   50,
		BanFor:     60 * time.Second,
		BanWindow:  60 * time.Second,
	}
}

// keyKind separates the two key spaces. Without it a credential hash that
// happened to look like an IPv4-mapped address would share a bucket with that
// address; with it the two can never collide.
type keyKind uint8

const (
	keyHost     keyKind = iota // peer address (unauthenticated dials)
	keyIdentity                // (credential hash, peer address) — P28-27
)

// sourceKey is a comparable map key with no allocation on the hot path. The
// incident flood is ~4,400 dials/s and the accept loop runs on every one of
// them: net.SplitHostPort+IP.String() there costs an allocation pair per dial,
// which is exactly the kind of per-rejected-dial cost this unit exists to
// remove. IPv4 is stored in its v4-in-v6 form so one source cannot appear as
// two keys.
//
// P28-27 (B2a): addr is populated for BOTH kinds. An identity key is
// (credential hash, address) — the credential can only subdivide the egress it
// was presented from, never merge two addresses into one bucket. That is what
// stops one holder of a shared token from denying a peer at another address.
// id is zero for keyHost, so two keys of different kinds never compare equal
// even at the same address.
type sourceKey struct {
	kind keyKind
	addr [16]byte
	id   [8]byte
}

// addrKey is the address half of a key, as a keyHost: the listener's key space.
// The mirror writes bans here because Accept() can see an address and nothing
// else (B2b).
func (k sourceKey) addrKey() sourceKey {
	return sourceKey{kind: keyHost, addr: k.addr}
}

// String renders a key for the log. An address key prints as its IP; an
// identity key prints as "hash@ip", because a ban that could not be mirrored is
// an incident line and the operator needs to know which source it was for.
func (k sourceKey) String() string {
	ip := net.IP(k.addr[:])
	if v4 := ip.To4(); v4 != nil {
		ip = v4
	}
	if k.kind == keyIdentity {
		return fmt.Sprintf("%x@%s", k.id[:4], ip)
	}
	return ip.String()
}

// identityKeyFromCredential derives a bucket key from a credential the server
// has already accepted, scoped to the address that presented it.
//
// P28-27 (P28-26 B2a): the key is (credential hash, address), never the
// credential alone. Credential-alone keying made a ban credential-GLOBAL —
// measured: loop the shared token from 127.0.0.2, then dial the same token from
// 127.0.0.5 and get 429 while a no-token dial from that same fresh address
// reached the auth block with 401. One holder could deny every other holder of
// the token from anywhere. Pairing with the address bounds the blast radius to
// the egress that earned the ban, which is the same radius the address key had.
// Only the hash is retained: the map must never hold a live token.
func identityKeyFromCredential(cred string, addr sourceKey) sourceKey {
	sum := sha256.Sum256([]byte(cred))
	k := addr.addrKey() // address carried; kind and id overwritten below
	k.kind = keyIdentity
	copy(k.id[:], sum[:8])
	return k
}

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
		k.addr[10], k.addr[11] = 0xff, 0xff
		copy(k.addr[12:], v4)
		return k
	}
	// P28-25 (P28-24 F4): aggregate IPv6 by /64. One host owns a /64, so keying
	// on the full address made the limiter decorative for an IPv6 client —
	// measured 5,000/5,000 distinct addresses in one /64 admitted, 0 limited.
	// The first 8 bytes are the routed prefix; the interface id is the host.
	copy(k.addr[:], t.IP)
	for i := 8; i < 16; i++ {
		k.addr[i] = 0
	}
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
		k.addr[10], k.addr[11] = 0xff, 0xff
		copy(k.addr[12:], v4)
		return k
	}
	copy(k.addr[:], ip)
	for i := 8; i < 16; i++ {
		k.addr[i] = 0
	}
	return k
}

// admissionEntry is one source's bucket. Guarded by admissionLimiter.mu.
type admissionEntry struct {
	tokens      float64
	last        time.Time
	violations  int
	winStart    time.Time // start of the window the violations count in (F5)
	bannedUntil time.Time
}

// admissionLimiter is the per-source admission boundary plus its counters.
type admissionLimiter struct {
	cfg AdmissionConfig
	now func() time.Time

	mu      sync.Mutex
	entries map[sourceKey]*admissionEntry
	lastSweep time.Time // guards admissionSweepInterval (F4)

	limited atomic.Int64 // dials refused by this limiter (monotonic)
	open    atomic.Int64 // transport connections currently open (gauge)

	// P28-29 (P28-28 F-4): the identity->address mirror needs a map slot of its
	// own. It now takes one (evicting a NON-banned entry if the map is at the
	// cap, the same trade a new source already makes), and only when every
	// entry is under a live ban — i.e. when no slot can be made without
	// discarding ban state — does it skip. A skip is counted and logged once,
	// because a silent skip is precisely the defect F-4 named: Accept() blind
	// for the flood that filled the map, with nothing in the counters saying so.
	mirrorSkipped atomic.Int64
	mirrorLogged  sync.Once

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
		// P28-25 (P28-24 F4): at the cap the sweep may evict one non-banned
		// entry; when every entry is banned it refuses, and a live ban is
		// never traded for room. An attacker that floods new sources can
		// therefore grow the counters, not erase its own ban.
		if len(l.entries) >= admissionMaxSources && !l.sweepLocked(now) {
			l.mu.Unlock()
			l.limited.Add(1)
			return false
		}
		e = &admissionEntry{tokens: float64(l.cfg.Burst), last: now}
		l.entries[host] = e
	}
	if !e.bannedUntil.IsZero() && now.Before(e.bannedUntil) {
		l.mu.Unlock()
		l.limited.Add(1)
		return false
	}
	// P28-27 (B2b): the address ban is enforced on the identity path too, so a
	// server whose transport does not use the wrapped listener (httptest, a TLS
	// listener abroad) behaves the same as the shipped one. This is the
	// accepted residual of address enforcement — a banned egress loses its
	// peers' buckets for BanFor — and it is one-way: this reads the address
	// ban, it never converts an identity violation into one.
	if host.kind == keyIdentity {
		if ae := l.entries[host.addrKey()]; ae != nil && !ae.bannedUntil.IsZero() && now.Before(ae.bannedUntil) {
			l.mu.Unlock()
			l.limited.Add(1)
			return false
		}
	}
	// P28-25 (P28-24 F5): "denials INSIDE ONE WINDOW" — a window is the
	// BanWindow following its first denial, so denials older than that no
	// longer count. Without this line the counter was cumulative until a dial
	// succeeded, which bans a NAT peer that misses a token twice an hour.
	if e.violations > 0 && now.Sub(e.winStart) > l.cfg.BanWindow {
		e.violations = 0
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
		e.winStart = time.Time{}
		l.mu.Unlock()
		return true
	}
	if e.violations == 0 {
		e.winStart = now
	}
	e.violations++
	if e.violations >= l.cfg.BanAfter {
		e.bannedUntil = now.Add(l.cfg.BanFor)
		e.violations = 0
		e.winStart = time.Time{}
		// P28-27 (P28-26 B2b): an identity ban must be visible to Accept(),
		// which can see an address and nothing else. Mirror the ban onto the
		// address it was earned from, in this same critical section, so the
		// listener drops the flooding source's next dial before net/http pays
		// for a handler. Measured cost of NOT doing this: 41,861 refusals at
		// 167µs each with dropped_at_accept=0 (49.87% of a core), because an
		// identity-keyed ban created no address entry at all.
		//
		// The mirror is one-way — identity -> address, never address ->
		// identity — which is what preserves B2a: a flood at address A bans A
		// and (A, cred), and cannot reach a peer holding the same cred at B. It
		// also means a banned egress loses its peers' buckets for BanFor, the
		// known and accepted residual of address enforcement (P28-26 item 3).
		if host.kind == keyIdentity {
			ak := host.addrKey()
			if ae := l.entries[ak]; ae != nil {
				if ae.bannedUntil.IsZero() || now.After(ae.bannedUntil) {
					ae.bannedUntil = e.bannedUntil
				}
			} else if l.mirrorRoomLocked(now) {
				l.entries[ak] = &admissionEntry{
					tokens:      float64(l.cfg.Burst),
					last:        now,
					bannedUntil: e.bannedUntil,
				}
			} else {
				// No slot can be made without discarding a live ban. The ban on
				// the identity still stands (allowKey refuses it); only Accept()
				// stays blind, and the counter says so rather than the silence
				// P28-28 F-4 found.
				l.mirrorSkipped.Add(1)
				l.mirrorLogged.Do(func() {
					log.Printf("[admission] identity ban could not be mirrored onto %s: "+
						"all %d entries are under a live ban, so Accept() stays blind for this "+
						"source until a slot frees (further skips counted, not logged)",
						ak.String(), admissionMaxSources)
				})
			}
		}
	}
	l.mu.Unlock()
	l.limited.Add(1)
	return false
}

// sweepLocked makes room at the map cap and reports whether it did. Called
// with mu held. The full 4096-entry scan runs at most once per
// admissionSweepInterval; between sweeps the room comes from evicting ONE
// entry that is not under a live ban, which is one map iteration instead of
// 81.5-89.4µs under the global mutex on every new source. A live ban is never
// evicted: when all entries are banned this returns false and the caller
// refuses the new insertion — the map therefore never exceeds
// admissionMaxSources without discarding ban state, so a spoofed-source flood
// grows the COUNTERS, not the heap, and cannot launder its own ban.
func (l *admissionLimiter) sweepLocked(now time.Time) bool {
	if l.lastSweep.IsZero() || now.Sub(l.lastSweep) >= admissionSweepInterval {
		l.lastSweep = now
		for host, e := range l.entries {
			if !e.bannedUntil.IsZero() && now.Before(e.bannedUntil) {
				continue // live ban: not evictable
			}
			expiredBan := !e.bannedUntil.IsZero() && !now.Before(e.bannedUntil)
			idle := now.Sub(e.last) > admissionEntryTTL
			if expiredBan || idle {
				delete(l.entries, host)
			}
		}
	}
	if len(l.entries) < admissionMaxSources {
		return true
	}
	// TWIN SCAN — an identical loop lives in mirrorRoomLocked (below), which is
	// the identity->address mirror making room for its own address entry. The
	// two copies exist because this one is a full sweep and the mirror is a room
	// decision on the ban path, but the EVICTABILITY PREDICATE (which entries may
	// be discarded: skip an entry under a live ban, evict the first one that is
	// not) must never differ between them. A change to that predicate — a new
	// protected class, an extra skip condition — belongs in BOTH loops, or the
	// mirror will start discarding state this one refuses to discard.
	//
	// WHAT IS NOT SHARED: the sweep's TTL/expiry phase above (admissionEntryTTL)
	// is the full scan's business, not part of the shared rule, and must NOT be
	// added to the mirror. The mirror runs on the ban path and needs a slot now;
	// an idle gate there refuses the slot and the ban never mirrors — measured as
	// TestP2827_IdentityBanMirrorsAtMapCap failing with "the identity ban did not
	// arm: the cell cannot test the mirror" (P28-32 item 4b, re-run P28-33 §3).
	for host, e := range l.entries {
		if !e.bannedUntil.IsZero() && now.Before(e.bannedUntil) {
			continue
		}
		delete(l.entries, host)
		return true
	}
	return false
}

// mirrorRoomLocked reports whether the identity->address mirror can create its
// address entry. Called with mu held, from the ban path only.
//
// P28-29 (P28-28 F-4): the mirror used to be guarded by
// `len(l.entries) < admissionMaxSources`, so at the cap an identity ban armed
// with NO address entry and Accept() stayed blind for exactly the flood that
// filled the map. It now makes the same trade a new source already makes: at
// the cap it evicts ONE entry that is not under a live ban. That never discards
// ban state — the just-banned identity entry is itself under a live ban and is
// skipped by the scan — so a source cannot launder its own ban through the
// mirror, and the only refusal left is the all-banned map, which the caller
// counts and logs once.
func (l *admissionLimiter) mirrorRoomLocked(now time.Time) bool {
	if len(l.entries) < admissionMaxSources {
		return true
	}
	// TWIN SCAN — sweepLocked (above) evicts with this exact loop. The two exist
	// because the sweep also does the interval-gated full scan of expired/idle
	// entries while this is a room decision on the ban path, but the EVICTABILITY
	// RULE (skip an entry under a live ban; evict the first one that is not) must
	// never differ between them: this copy is the one that guards
	// "a source cannot launder its own ban through the mirror", so a rule change
	// made only in sweepLocked would silently break that guarantee here. Change
	// both, or change neither.
	for host, e := range l.entries {
		if !e.bannedUntil.IsZero() && now.Before(e.bannedUntil) {
			continue // live ban: not evictable
		}
		delete(l.entries, host)
		return true
	}
	return false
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
		time.Sleep(admissionRefusalSleep)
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

// admissionPacer takes the cost of closing refused dials off the accept loop.
// P28-24 F2: pacing with a sleep inside Accept() made ONE banning source the
// queue for every other source — a legitimate client's connect-to-first-byte
// went from p50 0ms to 410ms at 1,200 offered/s and 1,502ms unthrottled,
// because the single accept goroutine slept once per over-budget dial and every
// other source's dial waited behind those sleeps. The accept loop now hands the
// refused socket to a bounded worker queue and continues accepting, so the
// budget still bounds the CPU spent on refused dials while the listener keeps
// serving other sources. When the queue is full the socket is closed inline
// WITHOUT a sleep: shedding costs the kernel an accept-queue entry, while
// blocking costs every other source the pacing interval.
type admissionPacer struct {
	ch  chan net.Conn
	lim *admissionLimiter
}

func newAdmissionPacer(lim *admissionLimiter) *admissionPacer {
	p := &admissionPacer{ch: make(chan net.Conn, 256), lim: lim}
	go p.run()
	return p
}

// offer hands a refused socket to the worker, or reports that the queue is
// saturated so the caller closes it inline.
func (p *admissionPacer) offer(c net.Conn) bool {
	select {
	case p.ch <- c:
		return true
	default:
		return false
	}
}

func (p *admissionPacer) run() {
	for c := range p.ch {
		_ = c.Close()
		p.lim.boundRefusalWork()
	}
}

// admissionListener wraps the TCP listener and drops a banned source's socket
// before net/http accepts it: no per-connection goroutine, no TLS handshake,
// no upgrade buffers. Accept() loops instead of returning the refused conn,
// which is what keeps goroutine count flat under a flood.
type admissionListener struct {
	net.Listener
	lim   *admissionLimiter
	pacer *admissionPacer
}

func (l *admissionListener) Accept() (net.Conn, error) {
	for {
		c, err := l.Listener.Accept()
		if err != nil {
			return nil, err
		}
		if l.lim != nil && l.lim.bannedAddr(c.RemoteAddr()) {
			l.dropRefused(c)
			continue
		}
		if l.lim != nil {
			l.lim.open.Add(1)
			return &admissionConn{Conn: c, lim: l.lim}, nil
		}
		return c, nil
	}
}

// dropRefused closes a banned source's socket without making the accept loop
// wait for the pacing budget. With no pacer (listener-only harnesses) the
// budget is applied inline, which is the pre-P28-25 behaviour.
func (l *admissionListener) dropRefused(c net.Conn) {
	if l.pacer != nil {
		if l.pacer.offer(c) {
			return
		}
		_ = c.Close()
		return
	}
	_ = c.Close()
	l.lim.boundRefusalWork()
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
