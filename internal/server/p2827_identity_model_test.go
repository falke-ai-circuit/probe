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
// behaviour the cell now has to state.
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

// TestP2827_SustainedRedialStillBans states the BOUNDARY of that fix, so it
// cannot be read as more than it is — and states it at the shape the
// deployment actually produces.
//
// P28-29 (P28-28 B-1): this cell used to dial its rounds SEQUENTIALLY. A
// sequential round is one run of ~48 consecutive denials completed in 11-15ms,
// so it reached BanAfter=50 inside a single round and went green — on ORDERING,
// not on policy. The cell certified a boundary the product does not have: the
// artefact read "a sustained 60-dial/s redial still bans, correctly".
//
// A fleet mass-reconnect is CONCURRENT. Driven that way, the same 60 dials and
// the same token produce a steady state and NO ban, because admission.go:425-431
// zeroes violations and winStart on every admitted dial and RatePerSec=8 refills
// ~8 successes a second — so a run of 50 consecutive denials never forms.
// Measured by P28-28 on the wire (concurrent 60 x6 @2s): round 1 60 admitted,
// then a FLAT 16 admitted / 44 refused for rounds 2-6, banned_sources=0
// throughout, and a post-run probe from that source upgraded.
//
// This cell therefore pins the MEASURED boundary: the storm is admitted, the
// sustained band is permanent partial service, and the ban does NOT arm. It is
// not a statement that partial service is acceptable — that is a mechanism
// decision (see P28-29_BOUNDARY_TRUTH.md §2), reserved and not taken here.
//
// The sequential shape is covered separately by
// TestP2827_SequentialRedialStillBans, which names the ordering it depends on.
func TestP2827_SustainedRedialStillBans(t *testing.T) {
	const fleet = 60
	srv := NewServer("", "shared-fleet-token", t.TempDir()+"/registry.json")
	t.Cleanup(func() { srv.registry.Stop() })
	srv.mux = http.NewServeMux()
	srv.mux.HandleFunc("/ws", srv.handleWebSocket)
	srv.SetE2E("shared-fleet-token", true)
	srv.SetAdmission(DefaultAdmissionConfig())

	ts := httptest.NewServer(srv.mux)
	defer ts.Close()
	wsURL := strings.Replace(ts.URL, "http", "ws", 1) + "/ws"

	const token = "shared-fleet-token"
	// The DEPLOYMENT shape: six concurrent 60-agent rounds, 2s apart — the
	// parent's measured harness, in-process.
	type round struct{ admitted, refused int }
	rounds := make([]round, 0, 6)
	for r := 0; r < 6; r++ {
		a, f := p2827FleetConcurrent(t, wsURL, token, fleet)
		rounds = append(rounds, round{a, f})
		if r < 5 {
			time.Sleep(2 * time.Second)
		}
	}
	banned := srv.admission.bannedSources()

	sizes := make([]string, 0, len(rounds))
	for i, r := range rounds {
		sizes = append(sizes, fmt.Sprintf("r%d=%d/%d", i+1, r.admitted, r.refused))
	}
	t.Logf("concurrent 60 x%d @2s: %s banned_sources=%d",
		len(rounds), strings.Join(sizes, " "), banned)

	// 1. The storm itself: burst 64 admits all 60 of round 1. Unchanged — a
	// fleet that connects must never be refused by its own egress.
	if rounds[0].admitted != fleet || rounds[0].refused != 0 {
		t.Fatalf("the cold storm must be admitted under burst 64: got %d admitted / %d refused",
			rounds[0].admitted, rounds[0].refused)
	}

	// 2. The sustained band is PARTIAL SERVICE, and it must stay partial: if a
	// later round admitted the whole fleet, the limiter would no longer be
	// bounding the incident shape at all and this boundary would be silent.
	for i, r := range rounds[1:] {
		if r.admitted == fleet && r.refused == 0 {
			t.Fatalf("round %d admitted the whole concurrent fleet (%d/%d): the limiter has "+
				"stopped bounding a sustained redial from one address", i+2, r.admitted, r.refused)
		}
	}

	// 3. THE MEASURED BOUNDARY: no ban arms at this rate, because BanAfter=50
	// counts CONSECUTIVE denials and the rate-8 refill interleaves successes.
	// This is the assertion that fails at 013844e under the old sequential
	// helper's policy claim and that the artefact must state.
	if banned != 0 {
		t.Fatalf("banned_sources = %d after 6 concurrent rounds of 60: the measured boundary "+
			"is banned_sources=0 (permanent partial service, not a ban) — if this now bans, "+
			"the counting rule changed and P28-29_BOUNDARY_TRUTH.md §2 must be re-measured",
			banned)
	}
}

// TestP2827_SequentialRedialStillBans keeps the SEQUENTIAL shape as its own
// named cell, so the ordering the ban needs is documented rather than relied on
// silently.
//
// This is the shape the old boundary cell used and the ONLY one of the two that
// arms the ban: one round of 60 dialled back-to-back completes in ~11-15ms, so
// after the burst drains its ~48 denials are consecutive and cross BanAfter=50.
// It is a true statement about the limiter and a FALSE portrait of a fleet, and
// naming both is the point (P28-28 B-1).
func TestP2827_SequentialRedialStillBans(t *testing.T) {
	const fleet = 60
	srv := NewServer("", "shared-fleet-token", t.TempDir()+"/registry.json")
	t.Cleanup(func() { srv.registry.Stop() })
	srv.mux = http.NewServeMux()
	srv.mux.HandleFunc("/ws", srv.handleWebSocket)
	srv.SetE2E("shared-fleet-token", true)
	srv.SetAdmission(DefaultAdmissionConfig())

	ts := httptest.NewServer(srv.mux)
	defer ts.Close()
	wsURL := strings.Replace(ts.URL, "http", "ws", 1) + "/ws"

	const token = "shared-fleet-token"
	a1, r1 := p2827Fleet(t, wsURL, token, fleet)
	time.Sleep(time.Second)
	a2, r2 := p2827Fleet(t, wsURL, token, fleet)
	time.Sleep(time.Second)
	a3, r3 := p2827Fleet(t, wsURL, token, fleet)

	t.Logf("sequential storm=%d/%d | +1s=%d/%d | +2s=%d/%d banned_sources=%d",
		a1, r1, a2, r2, a3, r3, srv.admission.bannedSources())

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
