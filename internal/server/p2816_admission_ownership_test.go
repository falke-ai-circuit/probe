package server

// P28-16 cell — a relay admission must not treat `s.conns[id] == nil` as proof
// that it owns the connWriteMu entry.
//
// A direct arrival arms its mutex BEFORE forwardArrival (server_ws.go:321) and
// only registers afterwards (server_ws.go:389-403), so while it is parked the
// conns entry is nil while the mutex entry is populated and owned by that
// arrival's deliver closure. At 8175dde the relay admission computed
// `relayOwned := prev == nil` (relay_ws.go:490-496) and installed
// `&session.writeMu` in exactly that window; the parked arrival then registered
// and the publish-if-nil rule kept the foreign mutex, leaving the live direct
// socket with one mutex for its uplink deliver closure and another for its
// pong/command path — the two-writer, one-socket shape this unit family exists
// to remove.
//
// The collision shape being answered is the namespaced id: relayed agents
// register as `relay/<relay_id>/<name>` (relay_ws.go:429) and `relay_id` is
// client-supplied, so a direct agent configured with that exact name and a relay
// admission mint the same id. The `relay/` prefix is a topology-display filter
// (api_v1_phase4.go:282-283), not an enforced reservation — nothing rejects a
// direct agent that uses it.
//
// The window is made deterministic with a delaying front for the upstream
// websocket handshake, so the cell is not a timing race.

import (
	"net/http"
	"net/http/httptest"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func TestP2816_RelayAdmissionDoesNotClobberParkedDirectMutex(t *testing.T) {
	_, upTS, upCleanup := p2104Server(t)
	defer upCleanup()
	down, downTS, downCleanup := p2104Server(t)
	defer downCleanup()

	const link = "relay-p2816"
	const name = "a"
	id := "relay/" + link + "/" + name

	var delayMs atomic.Int64
	delayMs.Store(900)
	front := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		time.Sleep(time.Duration(delayMs.Load()) * time.Millisecond)
		upTS.Config.Handler.ServeHTTP(w, r)
	}))
	defer front.Close()

	down.SetForwarderID("relay-p2816-fwd")
	down.SetForwardPolicy(id, PolicyRelayAll)
	down.SetUplinkForwardTarget(front.URL, "test-token")

	direct := p2104DialAgent(t, downTS, id)
	defer direct.Close()

	// The direct arrival has armed its mutex and is parked in ForwardAgent.
	var armed *sync.Mutex
	p2104Wait(t, "direct arrival armed its write mutex", func() bool {
		down.mu.RLock()
		defer down.mu.RUnlock()
		m := down.connWriteMu[id]
		if m != nil {
			armed = m
		}
		return m != nil && down.conns[id] == nil
	})

	// The policy is captured before ForwardAgent; flipping it now lets the relay
	// admission of the SAME id complete locally while the direct arrival stays
	// parked on its already-running handshake.
	down.SetForwardPolicy(id, PolicyLocal)

	relay := p2105RelaySocket(t, downTS, link, string(rune(0x55)), name, 1)
	defer relay.Close()
	p2104Wait(t, "relay admission of the parked direct id", func() bool {
		down.mu.RLock()
		defer down.mu.RUnlock()
		vc, ok := down.conns[id].(*virtualConn)
		return ok && vc != nil
	})

	// The parked arrival's handshake completes and it registers over the relay's
	// conns entry (newer admission wins).
	p2104Wait(t, "parked direct arrival registers", func() bool {
		down.mu.RLock()
		defer down.mu.RUnlock()
		c := down.conns[id]
		if c == nil {
			return false
		}
		_, isVirtual := c.(*virtualConn)
		return !isVirtual
	})

	down.mu.RLock()
	live := down.conns[id]
	mu := down.connWriteMu[id]
	down.mu.RUnlock()

	if live == nil {
		t.Fatalf("PRECONDITION: no conns entry after the direct arrival registered")
	}
	if mu != armed {
		t.Errorf("INVARIANT BROKEN (relay admission over a parked direct arrival, relay_ws.go:494-500 [review :490-496] + server_ws.go:376/:403 [review :367/:390]): live direct conn %v is in s.conns while connWriteMu is %p, not the %p its deliver closure was armed with — the admission replaced a populated entry the relay lane did not own, and the direct registration did not restore the instance its writers captured; the socket has two mutexes for its two writers", live, mu, armed)
	}
}
