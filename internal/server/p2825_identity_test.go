// P28-25 — the B1 regression: a shared-NAT fleet must not ban its own egress.
//
// P28-24 measured the defect live: 60 agents behind one address, dialling at
// the shipped 1s backoff, drained the single per-address bucket in round 1,
// crossed the 50-denial threshold in round 2, and had every socket closed for
// 60s from round 3 on. The bucket was keyed on the peer ADDRESS, so an address
// shared by a legitimate fleet was indistinguishable from one looping client.
//
// This cell is the defect without a socket choreography: N distinct VALID
// credentials, one source address, four rounds of N dials. The assertion is the
// operator-visible outcome — every dial is admitted, no source is banned — and
// the mechanism is checked on the map (one bucket per credential, no address
// bucket).
package server

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/gorilla/websocket"
)

// p2825Fleet dials n times, each dial presenting its own token, from this
// process's single source address, and reports how many dials were refused with
// 429. A dial that upgrades is admitted even though the plaintext hello is then
// refused by the E2E posture — admission is the question here, not the hello.
func p2825Fleet(t *testing.T, wsURL string, tokens []string) (admitted, refused429 int) {
	t.Helper()
	hello := p2820PlaintextHello(t, "p2825-fleet")
	for _, tok := range tokens {
		conn, resp, err := websocket.DefaultDialer.Dial(wsURL, http.Header{
			"Authorization": []string{"Bearer " + tok},
		})
		if err != nil {
			if resp != nil && resp.StatusCode == http.StatusTooManyRequests {
				refused429++
				continue
			}
			t.Fatalf("dial: unexpected error %v (status %v)", err, resp)
		}
		admitted++
		_ = conn.WriteMessage(websocket.TextMessage, hello)
		conn.SetReadDeadline(time.Now().Add(2 * time.Second))
		_, _, _ = conn.ReadMessage()
		conn.Close()
	}
	return admitted, refused429
}

// TestP2825_NATFleetKeepsItsBuckets is the B1 acceptance cell. At the reviewed
// head (1835d4e) the per-address bucket admits the first 30 dials, refuses the
// next 30, and the second round crosses the 50-denial threshold into a 60s ban
// — the fleet locks itself out. Keyed on identity, the same fleet is 60 buckets
// and 120 admissions.
func TestP2825_NATFleetKeepsItsBuckets(t *testing.T) {
	const fleet = 60
	srv := NewServer("", "test-token", t.TempDir()+"/registry.json")
	t.Cleanup(func() { srv.registry.Stop() })
	srv.mux = http.NewServeMux()
	srv.mux.HandleFunc("/ws", srv.handleWebSocket)
	srv.SetE2E("test-token", true)
	// The SHIPPED policy: 5/s, burst 30, ban after 50 denials for 60s. Tuning
	// the burst above the fleet size would hide the defect this cell exists for.
	srv.SetAdmission(DefaultAdmissionConfig())

	tokens := make([]string, fleet)
	for i := range tokens {
		tokens[i] = fmt.Sprintf("fleet-token-%02d", i)
	}
	srv.SetExtraTokens(tokens)

	ts := httptest.NewServer(srv.mux)
	defer ts.Close()
	wsURL := strings.Replace(ts.URL, "http", "ws", 1) + "/ws"

	totalAdmitted, totalRefused := 0, 0
	for round := 0; round < 4; round++ {
		a, r := p2825Fleet(t, wsURL, tokens)
		totalAdmitted += a
		totalRefused += r
		t.Logf("round=%d admitted=%d refused429=%d banned_sources=%d", round+1, a, r, srv.admission.bannedSources())
	}

	if totalRefused != 0 {
		t.Fatalf("%d of %d fleet dials were refused with 429 at the shipped policy: "+
			"a fleet behind one address is being throttled by its own egress", totalRefused, fleet*4)
	}
	if totalAdmitted != fleet*4 {
		t.Fatalf("admitted %d dials, want %d", totalAdmitted, fleet*4)
	}
	if n := srv.admission.bannedSources(); n != 0 {
		t.Fatalf("banned_sources = %d after a legitimate fleet dialled: the egress is banned", n)
	}
	// Deliberately behavioural only: this cell has to compile and RUN at the
	// reviewed head (1835d4e) to prove the defect, so it may not name the
	// identity key space that does not exist there. The bucket layout is
	// asserted in the unit cells around allowKey instead.
}

// TestP2825_UnauthenticatedLoopStillBanned is the falsifying half of the same
// change: a source that presents NO credential keeps the address key, so the
// flood shape still refuses and still bans. Identity keying must not have
// turned into "nothing is ever banned".
func TestP2825_UnauthenticatedLoopStillBanned(t *testing.T) {
	srv := NewServer("", "test-token", t.TempDir()+"/registry.json")
	t.Cleanup(func() { srv.registry.Stop() })
	srv.mux = http.NewServeMux()
	srv.mux.HandleFunc("/ws", srv.handleWebSocket)
	srv.SetE2E("test-token", true)
	srv.SetAdmission(DefaultAdmissionConfig())

	ts := httptest.NewServer(srv.mux)
	defer ts.Close()
	wsURL := strings.Replace(ts.URL, "http", "ws", 1) + "/ws"

	noToken := make([]string, 0)
	for round := 0; round < 2; round++ {
		for i := 0; i < 60; i++ {
			noToken = append(noToken, "")
		}
	}
	refused := 0
	for _, tok := range noToken {
		h := http.Header{}
		if tok != "" {
			h.Set("Authorization", "Bearer "+tok)
		}
		conn, resp, err := websocket.DefaultDialer.Dial(wsURL, h)
		if err != nil {
			if resp != nil && resp.StatusCode == http.StatusUnauthorized {
				continue // burst admitted to the auth check: the flood shape
			}
			if resp != nil && resp.StatusCode == http.StatusTooManyRequests {
				refused++
				continue
			}
			t.Fatalf("unauthenticated dial: unexpected error %v (status %v)", err, resp)
		}
		conn.Close()
	}
	if refused == 0 {
		t.Fatal("no unauthenticated dial was refused: the address key stopped enforcing")
	}
	if n := srv.admission.bannedSources(); n == 0 {
		t.Fatal("an unauthenticated loop did not ban its source: identity keying disabled the ban")
	}
}
