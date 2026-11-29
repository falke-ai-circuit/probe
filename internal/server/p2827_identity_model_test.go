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
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/gorilla/websocket"
)

// p2827Fleet dials n times, each dial presenting the SAME token — the shipped
// posture — and reports how many dials were admitted (upgraded) and how many
// were refused with 429. A dial that upgrades is admitted even though the
// plaintext hello is then refused by the E2E posture: admission is the question
// here, not the hello.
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
// cannot be read as more than it is.
//
// Option (c) admits the deployment's STORM; it does not admit a sustained
// 60-dial/s redial from one address, because that is byte-for-byte the
// incident shape (a fleet whose connections never establish, redialling at the
// 1s backoff floor — or the plaintext loop, which is indistinguishable at the
// listener). That traffic is still refused and still bans its egress, and that
// is correct: a fleet dialling 60 times a second is not connecting to anything.
// What is fixed is that a fleet which DOES connect is not punished for sharing
// an egress.
//
// This cell exists so the next reader does not mistake the burst for a promise
// that any redial rate is fine.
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
	// Storm (admitted by the burst), then the same fleet at the 1s backoff floor
	// with no connections established: the sustained redial shape. Two further
	// rounds, because each round's admissions refill the bucket and reset the
	// violation counter — the ban is reached across rounds, as it is in the
	// field, not on the first refusal.
	a1, r1 := p2827Fleet(t, wsURL, token, fleet)
	time.Sleep(time.Second)
	a2, r2 := p2827Fleet(t, wsURL, token, fleet)
	time.Sleep(time.Second)
	a3, r3 := p2827Fleet(t, wsURL, token, fleet)

	t.Logf("storm=%d/%d | +1s=%d/%d | +2s=%d/%d banned_sources=%d",
		a1, r1, a2, r2, a3, r3, srv.admission.bannedSources())

	if a1 != fleet || r1 != 0 {
		t.Fatalf("the storm itself must be admitted: got %d admitted / %d refused", a1, r1)
	}
	if r2 == 0 || r3 == 0 {
		t.Fatalf("a sustained 60-dial/s redial was admitted (rounds 2-3 refusals: %d, %d): "+
			"the limiter has stopped bounding the incident shape", r2, r3)
	}
	if n := srv.admission.bannedSources(); n == 0 {
		t.Fatal("a sustained 60-dial/s redial did not ban its source: the ban has stopped arming")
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
func TestP2827_IdentityBanIsVisibleToAccept(t *testing.T) {
	cfg := AdmissionConfig{RatePerSec: 1, Burst: 2, BanAfter: 3, BanFor: time.Minute}
	l, _ := p2820Limiter(cfg)

	looper := &net.TCPAddr{IP: net.ParseIP("127.0.0.2"), Port: 40000}
	other := &net.TCPAddr{IP: net.ParseIP("127.0.0.5"), Port: 40000}
	looperK := identityKeyFromCredential("shared-fleet-token", sourceKeyFromAddr(looper))

	if l.bannedAddr(looper) {
		t.Fatal("the address is banned before any dial: the premise is wrong")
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
	// The mirror must not spread: a different address is not banned.
	if l.bannedAddr(other) {
		t.Fatal("the identity ban banned an address that never dialled: the mirror over-reaches")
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
