// P28-27 — the identity model, and the two blocking findings of P28-26.
//
// THE DECISION (see /opt/data/tmp/probe123/P28-27_IDENTITY_MODEL.md §1): the
// address is the ENFORCEMENT key, the credential is only a SUBDIVISION of it,
// and the shipped budget is sized to the deployment.
//
// Why not per-agent identity: the shipped posture has none to key on. Every
// agent dials one shared token (internal/agent/agent.go:565) and rotation is
// off (`--token-ttl 0` in recreate-probe-rot.sh:29), so any key derived from
// the credential collapses the fleet into one bucket. Issuing per-agent bearer
// tokens is an enrollment feature (enrollment issues certificates), not a keying
// change. What admits a 60-agent fleet is therefore the BUDGET in
// DefaultAdmissionConfig, and what refuses a loop cheaply is the ADDRESS ban.
//
// These cells are the acceptance the review asked for: they drive the fleet the
// deployment actually creates — ONE shared token, default config, no
// SetExtraTokens — and they fail at 2a05b6a.
package server

import (
	"fmt"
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

// p2827Fleet dials n times SEQUENTIALLY, each dial presenting the SAME token —
// the shipped posture — and reports how many dials were admitted (upgraded) and
// how many were refused with 429. A dial that upgrades is admitted even though
// the plaintext hello is then refused by the E2E posture: admission is the
// question here, not the hello.
//
// P28-29: this is the WRONG shape for a fleet mass-reconnect, and it is kept
// only for the sequential cell that names it. A sequential round is one run of
// consecutive denials that completes in ~11-15ms, which manufactures the run of
// 50 that BanAfter needs. p2827FleetConcurrent is the deployment shape.
func p2827Fleet(t *testing.T, wsURL, token string, n int) (admitted, refused429 int) {
	t.Helper()
	hello := p2820PlaintextHello(t, "p2827-fleet")
	for i := 0; i < n; i++ {
		conn, resp, err := websocket.DefaultDialer.Dial(wsURL, http.Header{
			"Authorization": []string{"Bearer " + token},
		})
		if err != nil {
			if resp != nil && resp.StatusCode == http.StatusTooManyRequests {
				refused429++
				continue
			}
			t.Fatalf("dial %d: unexpected error %v (status %v)", i, err, resp)
		}
		admitted++
		_ = conn.WriteMessage(websocket.TextMessage, hello)
		conn.SetReadDeadline(time.Now().Add(2 * time.Second))
		_, _, _ = conn.ReadMessage()
		conn.Close()
	}
	return admitted, refused429
}

// p2827FleetConcurrent is the DEPLOYMENT shape: n agents dialing AT ONCE, as a
// fleet mass-reconnect or a crash-looping fleet does. Each goroutine presents
// the same token and reports its own outcome; the dials are started together and
// joined before the counts are read, so one call is one simultaneous round.
//
// P28-29 (P28-28 B-1): the boundary cell used the sequential helper and therefore
// passed on ORDERING, not policy. A concurrent round interleaves admissions with
// denials (RatePerSec 8 refills ~8 successes a second across the round), so no
// run of 50 consecutive denials forms and the ban does not arm. That is the
// behaviour the cells now state — see TestP2827_SustainedRedialIsThrottledNotBanned
// for the mechanism-independent property and
// TestP2827_CurrentSplitIsEightServedPerSecondChangeDetector for today's split.
func p2827FleetConcurrent(t *testing.T, wsURL, token string, n int) (admitted, refused429 int) {
	t.Helper()
	hello := p2820PlaintextHello(t, "p2827-fleet-concurrent")

	var mu sync.Mutex
	var wg sync.WaitGroup
	for i := 0; i < n; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			conn, resp, err := websocket.DefaultDialer.Dial(wsURL, http.Header{
				"Authorization": []string{"Bearer " + token},
			})
			mu.Lock()
			switch {
			case err != nil && resp != nil && resp.StatusCode == http.StatusTooManyRequests:
				refused429++
				mu.Unlock()
				return
			case err != nil:
				// A concurrent round legitimately races the limiter; a transport
				// error that is NOT a 429 means the dial never got an admission
				// decision, so count it as refused rather than aborting the cell
				// from a goroutine (t.Fatalf there would leave the round half-run).
				refused429++
				mu.Unlock()
				return
			}
			admitted++
			mu.Unlock()
			_ = conn.WriteMessage(websocket.TextMessage, hello)
			conn.SetReadDeadline(time.Now().Add(2 * time.Second))
			_, _, _ = conn.ReadMessage()
			conn.Close()
		}(i)
	}
	wg.Wait()
	return admitted, refused429
}

// TestP2827_ShippedFleetOneTokenOneAddress is the B1 acceptance cell.
//
// The fleet is the deployment's: 60 agents (parent-measured), ONE shared token
// (agent.go:565), ONE egress address (NAT), and DefaultAdmissionConfig
// UNMODIFIED — no SetExtraTokens, no manufactured token space, no tuned burst.
//
// The shape is the fleet's real one: a fleet restart, or a server restart, puts
// all 60 agents into one 60-dial STORM from one address. That storm is what the
// burst is sized for. A healthy fleet then holds its connections and sustains
// no dials at all, so this is the whole traffic shape of a working deployment.
//
// At 2a05b6a this fails: burst 30 admits 30 and refuses 30, the refusals cross
// the 50-denial threshold, and the egress the whole fleet shares is banned —
// measured on the wire as 101:31/429:29 -> 101:5/429:55 -> 429:60 with
// banned_sources=1 (p2826/parent_verify_shared_token.txt).
func TestP2827_ShippedFleetOneTokenOneAddress(t *testing.T) {
	const fleet = 60
	srv := NewServer("", "shared-fleet-token", t.TempDir()+"/registry.json")
	t.Cleanup(func() { srv.registry.Stop() })
	srv.mux = http.NewServeMux()
	srv.mux.HandleFunc("/ws", srv.handleWebSocket)
	srv.SetE2E("shared-fleet-token", true)
	// The SHIPPED policy, unmodified. Sizing this above the fleet would hide
	// the defect; it is the product decision, not a test convenience.
	srv.SetAdmission(DefaultAdmissionConfig())

	ts := httptest.NewServer(srv.mux)
	defer ts.Close()
	wsURL := strings.Replace(ts.URL, "http", "ws", 1) + "/ws"

	const token = "shared-fleet-token" // ONE credential for all 60, as shipped

	admitted, refused := p2827Fleet(t, wsURL, token, fleet)
	t.Logf("storm admitted=%d refused429=%d banned_sources=%d", admitted, refused, srv.admission.bannedSources())

	if refused != 0 {
		t.Fatalf("%d of %d fleet dials were refused with 429 under the shipped policy: "+
			"one shared token from one address is one bucket, and the fleet is banning itself",
			refused, fleet)
	}
	if admitted != fleet {
		t.Fatalf("admitted %d dials, want %d", admitted, fleet)
	}
	if n := srv.admission.bannedSources(); n != 0 {
		t.Fatalf("banned_sources = %d after the shipped fleet dialled: the egress is banned", n)
	}
}

// p2827Round is one round's outcome in the sustained band cells below.
type p2827Round struct{ admitted, refused int }

// roundGap is the wall-clock gap between the concurrent rounds of the sustained
// boundary cells, and the ONE source of the "@Ns" those cells print — the label
// is derived from this constant rather than typed, so it cannot lie about the
// gap that was actually slept.
//
// The constant is LOAD-BEARING, measured with the cell otherwise unchanged
// (P28-30 band sweep, reproduced in P28-31):
//
//	1.00s FAIL   1.25s FAIL   1.50s PASS   1.75s PASS   2.00s PASS
//
// so the threshold is ~1.5s and 2s is a MARGIN, not an arbitrary constant:
//
//   - Below ~1.5s a round refills too few tokens, leaves a run of ~48-52
//     consecutive denials, and BanAfter=50 arms — the cells redden with
//     "the measured split has CHANGED", which is legible but means they no
//     longer run the shape they claim to run.
//   - 2s is the shape the parent measured ON THE WIRE (P28-28: concurrent
//     60 x6 @2s => 60/0 then a flat 16/44), so it is reproduced, not invented;
//     it also sits half a second clear of the ~1.5s boundary, which is the
//     margin that keeps the cells green on a slower or instrumented host.
//
// Shortening this for suite time is therefore a behaviour change, not a tweak.
const roundGap = 2 * time.Second

// p2827SustainedConcurrentRounds drives the deployment-shape sustained band —
// six concurrent 60-dial rounds roundGap apart — and logs the per-round counts
// with banned_sources read from the same limiter. Both sustained cells below
// call it, so the measurement, its round count and its label exist once.
func p2827SustainedConcurrentRounds(t *testing.T, wsURL, token string, l *admissionLimiter) []p2827Round {
	t.Helper()
	const fleet = 60
	rounds := make([]p2827Round, 0, 6)
	for r := 0; r < 6; r++ {
		a, f := p2827FleetConcurrent(t, wsURL, token, fleet)
		rounds = append(rounds, p2827Round{a, f})
		if r < 5 {
			time.Sleep(roundGap)
		}
	}
	sizes := make([]string, 0, len(rounds))
	for i, r := range rounds {
		sizes = append(sizes, fmt.Sprintf("r%d=%d/%d", i+1, r.admitted, r.refused))
	}
	// The gap in the label is derived from the constant that was slept.
	t.Logf("concurrent %d x%d @%s: %s banned_sources=%d",
		fleet, len(rounds), roundGap, strings.Join(sizes, " "), l.bannedSources())
	return rounds
}

// p2827SustainedHL is the shared harness for the two sustained cells: the
// shipped deployment posture (ONE shared token, ONE egress, DefaultAdmissionConfig
// unmodified — no SetExtraTokens, no tuned burst) behind an httptest server.
func p2827SustainedHL(t *testing.T) (wsURL string, l *admissionLimiter) {
	t.Helper()
	srv := NewServer("", "shared-fleet-token", t.TempDir()+"/registry.json")
	t.Cleanup(func() { srv.registry.Stop() })
	srv.mux = http.NewServeMux()
	srv.mux.HandleFunc("/ws", srv.handleWebSocket)
	srv.SetE2E("shared-fleet-token", true)
	srv.SetAdmission(DefaultAdmissionConfig())

	ts := httptest.NewServer(srv.mux)
	t.Cleanup(ts.Close)
	return strings.Replace(ts.URL, "http", "ws", 1) + "/ws", srv.admission
}

// TestP2827_SustainedRedialIsThrottledNotBanned asserts the MECHANISM-INDEPENDENT
// property of the boundary: a sustained concurrent redial from one address is
// PARTIAL SERVICE — never a ban of the fleet's own egress, never full admission.
//
// P28-31 (P28-30 item 2): this cell used to be
// TestP2827_SustainedRedialIsThrottledNotBanned and asserted three things at once,
// including banned_sources == 0 — which pinned TODAY'S split as the expected
// result, so a correct product improvement (the reserved mechanism decision
// going the other way) would present as an anonymous regression. The two halves
// are now separate cells:
//
//   - this one keeps only what stays true whichever way that decision goes: the
//     storm is admitted, and every later round is partial (refused > 0 AND
//     admitted < fleet);
//   - TestP2827_CurrentSplitIsEightServedPerSecondChangeDetector keeps the exact
//     measured split and is NAMED as a change-detector, so a red there reads as
//     "the measurement changed", never as "the product regressed".
//
// The gap between rounds is roundGap, and it is load-bearing — see the constant.
func TestP2827_SustainedRedialIsThrottledNotBanned(t *testing.T) {
	const fleet = 60
	wsURL, l := p2827SustainedHL(t)
	rounds := p2827SustainedConcurrentRounds(t, wsURL, "shared-fleet-token", l)

	// 1. The storm itself: burst 64 admits all 60 of round 1. Unchanged — a
	// fleet that connects must never be refused by its own egress.
	if rounds[0].admitted != fleet || rounds[0].refused != 0 {
		t.Fatalf("the cold storm must be admitted under burst 64: got %d admitted / %d refused",
			rounds[0].admitted, rounds[0].refused)
	}

	// 2. THE PROPERTY, in both directions. A round that admitted all 60 would
	// mean the limiter had stopped bounding the shape; a round that refused all
	// 60 would mean it had stopped serving a connecting fleet. Both hold for
	// either mechanism, so this assertion outlives the reserved decision.
	for i, r := range rounds[1:] {
		if r.refused == 0 {
			t.Fatalf("round %d of a sustained concurrent redial refused nothing (%d/%d): "+
				"the limiter has stopped bounding a redial from one address",
				i+2, r.admitted, r.refused)
		}
		if r.admitted >= fleet {
			t.Fatalf("round %d admitted the whole concurrent fleet (%d/%d): the limiter is "+
				"not bounding the sustained shape at all", i+2, r.admitted, r.refused)
		}
	}
}

// TestP2827_CurrentSplitIsEightServedPerSecondChangeDetector pins TODAY'S exact
// measured split: no ban arms, and each later round admits ~16 of 60 (RatePerSec
// 8 refills across the round, burst 64).
//
// P28-31 (P28-30 item 2): this is a CHANGE-DETECTOR, not a product requirement,
// and its name says so. banned_sources == 0 holds only because BanAfter counts
// CONSECUTIVE denials while admission.go zeroes violations on every admitted
// dial — so the rate-8 refill interleaves successes and a run of 50 never forms.
// Whether that counting rule SHOULD change is the reserved architect/owner
// decision (P28-29_BOUNDARY_TRUTH.md §2), not taken here. When it does change,
// this cell reddens and its message says the measurement moved; the property
// cell above is the one that must stay green.
func TestP2827_CurrentSplitIsEightServedPerSecondChangeDetector(t *testing.T) {
	const fleet = 60
	wsURL, l := p2827SustainedHL(t)
	rounds := p2827SustainedConcurrentRounds(t, wsURL, "shared-fleet-token", l)
	banned := l.bannedSources()

	if banned != 0 {
		t.Fatalf("banned_sources = %d after 6 concurrent rounds of 60: the measured split has "+
			"CHANGED (it was 0 — permanent partial service, not a ban). If this is the reserved "+
			"counting-rule decision landing, re-measure P28-29_BOUNDARY_TRUTH.md §2 and update "+
			"this change-detector; if it is not, the counting rule moved by accident", banned)
	}
	// The measured shape: r2=20/40 then a FLAT 16/44 for r3-r6. The tolerance
	// implemented below is 12-24 admitted, stated as what the code does rather
	// than as a "+-4" around 16-20 (P28-32 item 2b): at roundGap 1.5s the flat
	// value is 12/48 on three identical runs, so a 16-20 band would redden a gap
	// whose behaviour is still permanent partial service — encoding a
	// measurement as a requirement, the defect the property cell was split out
	// to avoid. 12 is a floor and 24 a ceiling because the two split changes
	// this cell exists to catch sit far outside them: a ban drops a round to 0,
	// an unbounded limiter raises it to 60.
	for i, r := range rounds[1:] {
		if r.admitted < 12 || r.admitted > 24 {
			t.Fatalf("round %d admitted %d of %d (refused %d): the measured split has CHANGED — "+
				"rounds 2-6 were 20/40 then a flat 16/44 at RatePerSec 8 / burst 64. This cell "+
				"detects that change; it does not require the old number",
				i+2, r.admitted, fleet, r.refused)
		}
	}
}

// seqGap is the gap between the sequential cell's rounds, and the source of the
// "+Ns" labels it prints. It is the one number that makes this cell's claim
// TRUE: at seqGap a round refills ~8 tokens and leaves a run of ~52 consecutive
// denials, which crosses BanAfter=50. A longer gap refills more per round and the
// run shortens; the concurrent cells use roundGap because a CONCURRENT round
// interleaves its admissions and never forms the run at any gap.
const seqGap = time.Second

// p2827LimiterClock is a limiter clock the test advances explicitly instead of
// letting wall time advance it. It exists because the sequential cell's claim is
// about ORDER — a round of denials that are consecutive — and wall-clock refill
// during a round is what breaks that order on a slow or instrumented host.
//
// P28-31 (P28-30, new finding): this cell was -race FRAGILE. The parent measured
// 1 PASS then 4 FAIL at n=5 under -race (P28-31 re-measured 2 PASS / 3 FAIL at
// n=5 at 6b3b7d5, 0 DATA RACE reports in either run — no product defect). The
// mechanism is the refill, not a race: the race detector slows the dial loop
// enough that a round's wall time crosses a refill interval, the limiter grants a
// token MID-ROUND, that admission zeroes violations, and the consecutive-denial
// run is split — measured as 9/51 with banned_sources=0 instead of 8/52 with
// banned_sources=2. The cell's verdict therefore depended on host speed.
//
// Fix: hold the limiter clock still for the duration of each round and advance it
// by exactly seqGap between rounds. Then a round's refill is a function of the
// test's own arithmetic, not of how long the dials took, so the cell pins the
// ordering at any speed — uninstrumented, -race, or a loaded CI box. Nothing in
// the product changes: this is the limiter's own injected clock (`l.now`), the
// same seam p2820Limiter uses.
//
// atomic.Int64 rather than a plain time.Time because the server goroutines read
// the clock concurrently with the test advancing it; a plain field would be a
// genuine data race in the test, which is exactly what this unit must not add.
// A third clock style in this package (the existing seam is p2820Limiter's
// closure over a *time.Time, also used directly by the two mirror cells) is
// therefore a CHOICE about concurrent readers — this one is read by server
// goroutines while the test advances it — not an accident of not noticing the
// seam that was already there.
//
// SCOPE (P28-32 item 1b/4) — this clock pins ORDER and nothing else. The cell
// still passes with the refill line in allowKey deleted, and still passes when
// the product ignores this seam and reads time.Now(); so refill, RatePerSec,
// Burst and the honouring of l.now are NOT pinned by it, only the consecutiveness
// of a round's denials. Measured by mutation, quoted in P28-33_ATTRIBUTION.md §4.
type p2827LimiterClock struct{ nanos atomic.Int64 }

func newP2827LimiterClock(start time.Time) *p2827LimiterClock {
	c := &p2827LimiterClock{}
	c.nanos.Store(start.UnixNano())
	return c
}

// Now is the limiter's clock seam.
func (c *p2827LimiterClock) Now() time.Time { return time.Unix(0, c.nanos.Load()) }

// Advance moves the clock forward by d, as one whole step between rounds.
func (c *p2827LimiterClock) Advance(d time.Duration) { c.nanos.Add(int64(d)) }

// TestP2827_SequentialRedialStillBans keeps the SEQUENTIAL shape as its own
// named cell, so the ordering the ban needs is documented rather than relied on
// silently.
//
// This is the shape the old boundary cell used and the ONLY one of the two that
// arms the ban: one round of 60 dialled back-to-back drains the burst, and the
// ~52 denials that follow are CONSECUTIVE, so they cross BanAfter=50. It is a
// true statement about the limiter and a FALSE portrait of a fleet, and naming
// both is the point (P28-28 B-1).
//
// Time is driven by p2827LimiterClock, not by wall time, for the -race reason
// documented on that type: without it this cell's verdict tracked host speed.
func TestP2827_SequentialRedialStillBans(t *testing.T) {
	const fleet = 60
	srv := NewServer("", "shared-fleet-token", t.TempDir()+"/registry.json")
	t.Cleanup(func() { srv.registry.Stop() })
	srv.mux = http.NewServeMux()
	srv.mux.HandleFunc("/ws", srv.handleWebSocket)
	srv.SetE2E("shared-fleet-token", true)
	srv.SetAdmission(DefaultAdmissionConfig())

	// Deterministic limiter time: frozen inside a round, advanced one seqGap
	// between rounds.
	clock := newP2827LimiterClock(time.Date(2026, 11, 29, 12, 0, 0, 0, time.UTC))
	srv.admission.now = clock.Now

	ts := httptest.NewServer(srv.mux)
	defer ts.Close()
	wsURL := strings.Replace(ts.URL, "http", "ws", 1) + "/ws"

	const token = "shared-fleet-token"
	a1, r1 := p2827Fleet(t, wsURL, token, fleet)
	clock.Advance(seqGap)
	a2, r2 := p2827Fleet(t, wsURL, token, fleet)
	clock.Advance(seqGap)
	a3, r3 := p2827Fleet(t, wsURL, token, fleet)

	// The labels are derived from seqGap, so they cannot misreport the gaps.
	t.Logf("sequential (limiter clock frozen in-round) storm=%d/%d | +%s=%d/%d | +%s=%d/%d banned_sources=%d",
		a1, r1, seqGap, a2, r2, 2*seqGap, a3, r3, srv.admission.bannedSources())

	if a1 != fleet || r1 != 0 {
		t.Fatalf("the storm itself must be admitted: got %d admitted / %d refused", a1, r1)
	}
	if r2 == 0 || r3 == 0 {
		t.Fatalf("a sequential sustained redial was admitted (rounds 2-3 refusals: %d, %d): "+
			"the limiter has stopped bounding this shape", r2, r3)
	}
	if n := srv.admission.bannedSources(); n == 0 {
		t.Fatal("the SEQUENTIAL shape stopped banning its source: this cell exists to show " +
			"that the consecutive-denial run is what arms BanAfter, and it no longer does")
	}
}

// TestP2827_IdentityBanStaysInsideTheEgress is the B2a acceptance cell: an
// identity-keyed ban must not be credential-global.
//
// One holder of a token must not be able to deny every other holder from
// anywhere. The review measured the defect on the wire: loop the shared
// credential from 127.0.0.2, then dial the same credential from 127.0.0.5 and
// get 429, while a no-token dial from that same fresh address reached the auth
// block with 401 — so the 429 was the credential bucket, not the address one.
//
// The key is now the PAIR (credential, address), so the ban armed at 127.0.0.2
// exists for (127.0.0.2, cred) and for 127.0.0.2, and for nothing else.
func TestP2827_IdentityBanStaysInsideTheEgress(t *testing.T) {
	cfg := AdmissionConfig{RatePerSec: 1, Burst: 2, BanAfter: 3, BanFor: time.Minute}
	l, now := p2820Limiter(cfg) // controllable clock, same helper as P28-20

	token := "shared-fleet-token"
	looper := sourceKeyFromString("127.0.0.2:40000")
	peer := sourceKeyFromString("127.0.0.5:40000")
	looperK := identityKeyFromCredential(token, looper)
	peerK := identityKeyFromCredential(token, peer)

	// Drain the looper's burst, then three denials arm the ban.
	for i := 0; i < 2; i++ {
		if !l.allowKey(looperK) {
			t.Fatalf("dial %d inside burst must be admitted", i)
		}
	}
	for i := 0; i < 3; i++ {
		if l.allowKey(looperK) {
			t.Fatalf("denial %d past the burst must be refused", i)
		}
	}
	if !l.bannedKey(looperK) {
		t.Fatal("the looping holder was not banned: the cell cannot prove the blast radius")
	}

	// The SAME credential at a DIFFERENT address must still be admitted.
	if l.bannedKey(peerK) {
		t.Fatal("a ban earned at 127.0.0.2 follows the credential to 127.0.0.5: " +
			"one holder denies every other holder, which is P28-26 B2a")
	}
	if !l.allowKey(peerK) {
		t.Fatal("the peer holding the same token at a fresh address was refused: " +
			"the ban is credential-global, not address-scoped")
	}
	// And the peer's own address is untouched.
	if l.bannedKey(peer) {
		t.Fatal("the peer's address was banned by another address's flood")
	}
	_ = now
}

// TestP2827_IdentityBanIsVisibleToAccept is the B2b acceptance cell: a ban on an
// identity must be droppable BEFORE the handler, or the cheap path is lost.
//
// Accept() sees a net.Addr and nothing else, so an identity-keyed ban used to
// create no address entry at all: every refused dial was accepted, handed to
// net/http and refused with a 429 — measured 41,861 refusals with
// dropped_at_accept=0 at 167µs each (49.87% of a core). The ban is now mirrored
// onto the address it was earned from, so bannedAddr() reports it.
//
// P28-29 (P28-28 F-2): the over-reach half of this cell used to assert that
// bannedAddr(127.0.0.5) was false — but 127.0.0.5 never dialled, so it had NO
// entry at all, and bannedKey returns false for a missing entry regardless of
// what the mirror does. The assertion could not fail: mutation M3b (correct
// mirror kept, ban ALSO spread to every existing entry) left every P2827 cell
// green. The peer address below therefore DIALS FIRST, so it has a real entry
// and a real bucket, and only then must stay unbanned when the other address's
// ban arms. That is the failure mode the sentence names.
func TestP2827_IdentityBanIsVisibleToAccept(t *testing.T) {
	cfg := AdmissionConfig{RatePerSec: 1, Burst: 2, BanAfter: 3, BanFor: time.Minute}
	l, _ := p2820Limiter(cfg)

	looper := &net.TCPAddr{IP: net.ParseIP("127.0.0.2"), Port: 40000}
	// The peer has an ENTRY — it is a live, admitted peer of the same fleet, not
	// an address that never appeared. Without this the assertion below is a
	// tautology (P28-28 F-2).
	other := &net.TCPAddr{IP: net.ParseIP("127.0.0.5"), Port: 40000}
	looperK := identityKeyFromCredential("shared-fleet-token", sourceKeyFromAddr(looper))
	otherK := identityKeyFromCredential("shared-fleet-token", sourceKeyFromAddr(other))
	otherAddrK := sourceKeyFromAddr(other)

	if l.bannedAddr(looper) {
		t.Fatal("the address is banned before any dial: the premise is wrong")
	}
	// Give the peer REAL entries of both kinds: an unauthenticated dial creates
	// its address entry, an authenticated dial creates its identity entry. Both
	// are entries an over-reaching mirror could ban; neither may be banned.
	if !l.allowKey(otherAddrK) {
		t.Fatal("the peer's address-keyed dial must be admitted: the premise of the " +
			"over-reach assertion is that this address HAS an entry and is NOT banned")
	}
	if !l.allowKey(otherK) {
		t.Fatal("the peer's identity dial must be admitted: the premise is that its " +
			"identity bucket exists and is not banned")
	}
	l.mu.Lock()
	_, peerHasAddrEntry := l.entries[otherAddrK]
	_, peerHasIdentEntry := l.entries[otherK]
	l.mu.Unlock()
	if !peerHasAddrEntry || !peerHasIdentEntry {
		t.Fatalf("the peer has no entry (address=%v identity=%v), so an over-reaching "+
			"mirror could ban it invisibly and the assertion below would not notice "+
			"(P28-28 F-2)", peerHasAddrEntry, peerHasIdentEntry)
	}
	if l.bannedAddr(other) || l.bannedKey(otherK) {
		t.Fatal("the peer is banned after admitted dials and no denials")
	}

	l.allowKey(looperK)
	l.allowKey(looperK) // burst spent
	for i := 0; i < 3; i++ {
		l.allowKey(looperK) // denials -> ban
	}

	if !l.bannedAddr(looper) {
		t.Fatal("an identity ban is invisible to Accept(): every refused dial of an " +
			"authenticated flood is paid for in the handler (P28-26 B2b, dropped_at_accept=0)")
	}
	// The mirror must not spread: the peer address has an entry (asserted above)
	// and a live bucket, and it must still be unbanned. Mutation M3b — which
	// keeps the correct mirror and ALSO bans every existing entry — fails HERE.
	if l.bannedAddr(other) {
		t.Fatal("the identity ban spread to a peer address that has an entry and dialled " +
			"nothing since: the mirror over-reaches (an over-reaching mirror passes every " +
			"other assertion in this file)")
	}
	if l.bannedKey(otherK) {
		t.Fatal("the peer's identity bucket was banned by another address's ban")
	}
	if !l.allowKey(otherK) {
		t.Fatal("the peer at a fresh address cannot dial after another address's ban: " +
			"the ban is not address-scoped")
	}
}

// TestP2827_IdentityBanMirrorsAtMapCap is the F-4 cell (P28-28).
//
// The identity->address mirror used to be guarded by
// `len(l.entries) < admissionMaxSources`, so once the map was full an identity
// ban armed with NO address entry and Accept() stayed blind — for exactly the
// spoofed/filled-source flood that had filled the map. The mirror now makes room
// (evicting one entry that is NOT under a live ban, the same trade a new source
// already makes) so its address entry exists and Accept() sees the ban.
func TestP2827_IdentityBanMirrorsAtMapCap(t *testing.T) {
	cfg := AdmissionConfig{RatePerSec: 1, Burst: 1, BanAfter: 1, BanFor: time.Minute}
	srv := NewServer("", "shared-fleet-token", t.TempDir()+"/registry.json")
	t.Cleanup(func() { srv.registry.Stop() })
	srv.SetAdmission(cfg)
	l := srv.admission
	now := time.Date(2026, 11, 29, 12, 0, 0, 0, time.UTC)
	l.now = func() time.Time { return now }

	// Fill the map to the cap with entries that are alive and NOT banned: one
	// dial each (burst 1), so no second dial denies.
	for i := 0; i < admissionMaxSources; i++ {
		addr := &net.TCPAddr{IP: net.ParseIP(fmt.Sprintf("198.51.%d.%d", (i/256)%256, i%256)), Port: 1000}
		if !l.allowKey(sourceKeyFromAddr(addr)) {
			t.Fatalf("filling dial %d was refused; the cap must not refuse a new source while "+
				"unbanned entries exist", i)
		}
	}
	l.mu.Lock()
	filled := len(l.entries)
	l.mu.Unlock()
	if filled != admissionMaxSources {
		t.Fatalf("map holds %d entries, want the cap %d: the premise of the cell is not met",
			filled, admissionMaxSources)
	}

	// An authenticated source whose ADDRESS has no entry now arms a ban. Its
	// address entry must exist afterwards, or Accept() cannot see the ban.
	looper := &net.TCPAddr{IP: net.ParseIP("127.0.0.2"), Port: 40000}
	looperK := identityKeyFromCredential("shared-fleet-token", sourceKeyFromAddr(looper))
	l.allowKey(looperK) // burst
	l.allowKey(looperK) // denial -> ban (BanAfter 1)

	if !l.bannedKey(looperK) {
		t.Fatal("the identity ban did not arm: the cell cannot test the mirror")
	}
	if !l.bannedAddr(looper) {
		t.Fatal("at the 4096-entry map cap an identity ban created no address entry, so " +
			"Accept() is blind for the flood that filled the map (P28-28 F-4): the mirror " +
			"must make room for its own address entry rather than be silently skipped")
	}
	if n := l.mirrorSkipped.Load(); n != 0 {
		t.Fatalf("mirror_skipped = %d, want 0: room was available (an unbanned entry was "+
			"evictable), so the mirror must not have skipped", n)
	}
	l.mu.Lock()
	atCap := len(l.entries)
	l.mu.Unlock()
	if atCap > admissionMaxSources {
		t.Fatalf("map grew to %d, cap is %d: the mirror must never exceed the bound",
			atCap, admissionMaxSources)
	}
}

// TestP2827_MirrorSkipIsCountedWhenAllBanned is the honest other half of F-4:
// when every entry is under a LIVE ban there is no slot to make without
// discarding ban state, so the mirror skips — and the skip must be counted and
// exposed, not silent.
//
// The order matters and is the realistic one: the source's identity entry is
// created while the map still has room, the map then fills with sources that all
// ban themselves, and only afterwards does this source's own ban arm. At that
// moment its ADDRESS entry does not exist and no slot can be made.
func TestP2827_MirrorSkipIsCountedWhenAllBanned(t *testing.T) {
	cfg := AdmissionConfig{RatePerSec: 1, Burst: 1, BanAfter: 1, BanFor: time.Minute}
	srv := NewServer("", "shared-fleet-token", t.TempDir()+"/registry.json")
	t.Cleanup(func() { srv.registry.Stop() })
	srv.SetAdmission(cfg)
	l := srv.admission
	now := time.Date(2026, 11, 29, 12, 0, 0, 0, time.UTC)
	l.now = func() time.Time { return now }

	// 1. The source's identity entry exists while the map has room (one admitted
	//    dial). Its ADDRESS entry is deliberately never created.
	looper := &net.TCPAddr{IP: net.ParseIP("127.0.0.9"), Port: 40000}
	looperK := identityKeyFromCredential("shared-fleet-token", sourceKeyFromAddr(looper))
	if !l.allowKey(looperK) {
		t.Fatal("the first dial must be admitted while the map has room")
	}

	// 2. Fill the remaining slots with sources that all ban themselves
	//    (burst 1, BanAfter 1: the second dial denies and arms a live ban).
	for i := 0; i < admissionMaxSources-1; i++ {
		addr := &net.TCPAddr{IP: net.ParseIP(fmt.Sprintf("203.0.%d.%d", (i/256)%256, i%256)), Port: 1000}
		k := sourceKeyFromAddr(addr)
		l.allowKey(k) // burst
		l.allowKey(k) // denial -> ban
	}

	// 3. This source's own ban arms with every entry live-banned.
	l.allowKey(looperK) // denial -> ban (BanAfter 1)

	if !l.bannedKey(looperK) {
		t.Fatal("the identity ban did not arm: the cell never reached the mirror path")
	}
	if n := l.mirrorSkipped.Load(); n == 0 {
		t.Fatal("the mirror was skipped with every entry live-banned and the skip was NOT " +
			"counted: that is the silent blindness F-4 named")
	}
	// Accept() is genuinely blind in this case — that is the accepted residual,
	// stated rather than hidden. The identity ban still refuses the dial.
	if l.bannedAddr(looper) {
		t.Fatal("this cell's premise is that no address entry could be created; if one " +
			"exists the skip path was not exercised")
	}
	// And the skip is visible to an operator without reading the log.
	snap := srv.AdmissionSnapshot()
	got, ok := snap["admission_mirror_skipped_total"].(int64)
	if !ok {
		t.Fatal("admission_mirror_skipped_total missing from the operator counters")
	}
	if got != l.mirrorSkipped.Load() {
		t.Fatalf("counter says %d skipped, limiter counted %d", got, l.mirrorSkipped.Load())
	}
}

// TestP2827_UnauthenticatedFloodStillBansAtAccept keeps the incident shape: the
// address key must still arm, and the ban must still be visible to Accept. The
// identity model must not have turned "identity-keyed" into "nothing is banned".
func TestP2827_UnauthenticatedFloodStillBansAtAccept(t *testing.T) {
	cfg := AdmissionConfig{RatePerSec: 1, Burst: 2, BanAfter: 3, BanFor: time.Minute}
	l, _ := p2820Limiter(cfg)
	addr := &net.TCPAddr{IP: net.ParseIP("192.0.2.7"), Port: 5000}
	k := sourceKeyFromAddr(addr)

	l.allowKey(k)
	l.allowKey(k)
	for i := 0; i < 3; i++ {
		l.allowKey(k)
	}
	if !l.bannedKey(k) || !l.bannedAddr(addr) {
		t.Fatal("a tokenless loop did not ban its address: the incident shape is unenforced")
	}
}
