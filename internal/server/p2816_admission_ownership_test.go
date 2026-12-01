package server

// P28-16 cell — a relay admission must not treat `s.conns[id] == nil` as proof
// that it owns the connWriteMu entry.
//
// The window is real and does not depend on the client's name: a direct arrival
// arms connWriteMu BEFORE forwardArrival (server_ws.go:321) and only registers
// afterwards, so while it is parked the conns entry is nil and the mutex entry
// is populated and owned by that arrival's deliver closure. At 8175dde the relay
// admission computed `relayOwned := prev == nil` (relay_ws.go:490-496) and
// installed `&session.writeMu` in exactly that window; the parked arrival then
// registered and the publish-if-nil rule kept the foreign mutex, leaving the
// live direct socket with one mutex for its uplink deliver closure and another
// for its pong/command path — the two-writer, one-socket shape this unit family
// exists to remove.
//
// P31-32: this cell used to CREATE the window by dialling a direct agent whose
// configured name was a namespaced id, so that a relay admission would mint the
// same id. An advertised name containing "relay/" or any '/' is now refused at
// arrival (relayShapeRefusal), so that particular route to the window is closed.
// The window itself is not: it is opened by a direct arrival being parked while
// a relayed agent of the SAME id is admitted. The cell therefore seeds the
// parked state directly — armed mutex, nil conns entry, which is precisely what
// server_ws.go:321 leaves behind — and drives the real relay admission against
// it. The install rule under test (relay_ws.go:615) is unchanged and is still
// the only thing standing between a parked arrival and a foreign mutex.

import (
	"sync"
	"testing"
)

func TestP2816_RelayAdmissionDoesNotClobberParkedDirectMutex(t *testing.T) {
	srv, ts, cleanup := p2104Server(t)
	defer cleanup()

	const link = "relay-p2816"
	const name = "a"
	id := "relay/" + link + "/" + name

	// The PARKED state server_ws.go:321 leaves: the arrival's mutex is armed and
	// owned, the conns entry does not exist yet.
	armed := &sync.Mutex{}
	srv.mu.Lock()
	srv.connWriteMu[id] = armed
	if srv.conns[id] != nil {
		srv.mu.Unlock()
		t.Fatalf("PRECONDITION: conns[%s] is populated — this is not the parked window", id)
	}
	srv.mu.Unlock()

	relay := p2105RelaySocket(t, ts, link, string(rune(0x55)), name, 1)
	defer relay.Close()
	p2104Wait(t, "relay admission of the parked direct id", func() bool {
		srv.mu.RLock()
		defer srv.mu.RUnlock()
		vc, ok := srv.conns[id].(*virtualConn)
		return ok && vc != nil
	})

	// The parked arrival's handshake completes and it registers over the relay's
	// conns entry (newer admission wins). Its own publish keeps the mutex it was
	// armed with; the relay lane must not have replaced it in the window.
	srv.mu.Lock()
	srv.conns[id] = p2814StubConn{}
	srv.mu.Unlock()

	srv.mu.RLock()
	live := srv.conns[id]
	mu := srv.connWriteMu[id]
	srv.mu.RUnlock()

	if live == nil {
		t.Fatalf("PRECONDITION: no conns entry after the direct arrival registered")
	}
	if mu != armed {
		t.Errorf("INVARIANT BROKEN (relay admission over a parked direct arrival, relay_ws.go:615 [review :490-496] + server_ws.go:376/:403 [review :367/:390]): live direct conn %v is in s.conns while connWriteMu is %p, not the %p its deliver closure was armed with — the admission replaced a populated entry the relay lane did not own, and the direct registration did not restore the instance its writers captured; the socket has two mutexes for its two writers", live, mu, armed)
	}
}
