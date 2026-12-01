package server

// P28-14 — the relay lane must not overwrite or delete a write-mutex entry it
// does not own.
//
// relayed agent ids are namespaced `relay/<relay_id>/<name>` (relay_ws.go:429),
// so a relay admission collides with a live DIRECT connection only when the
// direct agent's configured name is exactly that namespaced string — a name the
// product already treats as reserved (api_v1_phase4.go:283 skips ids with the
// `relay/` prefix). The collision is still real and needs no hostile input in
// the second shape: `relay_id` is client-supplied and the server explicitly
// anticipates a duplicate (relay_ws.go:284-295 marks the displaced session
// stateReasonDuplicateID), so two relay sessions presenting one id and one
// agent name mint the SAME id.
//
// At c6d52be the relay lane replaces `s.connWriteMu[id]` with
// `&session.writeMu` at admission (relay_ws.go:477) and deletes it —
// unconditionally — at channel teardown (:565) and at link-death sweep (:612).
// A live direct socket answering to that id therefore loses the mutex its pong
// path (writeAgentFrameLocked) and command writers (writeToAgentLocked) look
// up: replaced, it serialises on a foreign mutex; deleted, it writes bare.
// resolveAgentTransport refuses the agent outright once the entry is gone
// (relay_routes.go:263-280), so the operator sees "not connected" for a socket
// that is very much connected.
//
// These cells assert the invariant (who owns the map entry), not the symptom.

import (
	"encoding/json"
	"sync"
	"testing"
	"time"

	"github.com/gorilla/websocket"
)

const (
	p2814Link = "relay-p2814"
	p2814Name = "agent-r"
	p2814ID   = "relay/" + p2814Link + "/" + p2814Name
	p2814Mag  = 0x52
)

// p2814StubConn is a live DIRECT connection with no socket behind it. It exists
// only to occupy the server-side identity the cells below are about (the conns
// entry plus the connWriteMu entry that entry owns); every assertion in this
// file reads map state, never the socket.
//
// P31-32: before this unit the cells obtained that state by dialling a direct
// agent whose configured name WAS the namespaced id. P31-32 refuses an
// advertised name containing "relay/" or any '/' (relayShapeRefusal) — the
// client-facing route to a namespaced direct identity is gone by design. The
// SERVER-side state it produced is still reachable without any client input:
// two relay sessions presenting one client-supplied relay_id mint the identical
// id (TestP2814_DuplicateRelayIDKeepsNewerSession, unchanged), and the
// forwarding lane composes relay/<link id>/<name> on its own. So the invariant
// these cells pin is still live; only the way the precondition is built changed.
type p2814StubConn struct{}

func (p2814StubConn) WriteJSON(interface{}) error     { return nil }
func (p2814StubConn) WriteMessage(int, []byte) error  { return nil }
func (p2814StubConn) Close() error                    { return nil }

// p2814SeedLiveDirect installs the server-side state a live direct connection
// answering to id leaves behind: a conns entry and the connWriteMu instance
// that entry owns. Returns the mutex, which is the identity the cells assert on.
func p2814SeedLiveDirect(srv *Server, id string) *sync.Mutex {
	ownMu := &sync.Mutex{}
	srv.mu.Lock()
	srv.conns[id] = p2814StubConn{}
	srv.connWriteMu[id] = ownMu
	srv.mu.Unlock()
	return ownMu
}

// TestP2814_RelayAdmissionKeepsLiveDirectMutex covers the overwrite at
// relay_ws.go:477 and the channel-teardown delete at :565.
//
// A live direct connection answering to `relay/relay-p2814/agent-r` exists. A
// relay on link `relay-p2814` then admits an agent named `agent-r`, which mints
// the identical id. Admission must not replace the direct socket's mutex, and
// closing that channel must not delete it.
func TestP2814_RelayAdmissionKeepsLiveDirectMutex(t *testing.T) {
	srv, ts, cleanup := p2104Server(t)
	defer cleanup()

	ownMu := p2814SeedLiveDirect(srv, p2814ID)

	relay := p2105RelaySocket(t, ts, p2814Link, string(rune(p2814Mag)), p2814Name, 1)
	defer relay.Close()
	p2104Wait(t, "relayed admission of the same id", func() bool {
		srv.mu.RLock()
		defer srv.mu.RUnlock()
		vc, ok := srv.conns[p2814ID].(*virtualConn)
		return ok && vc != nil
	})

	srv.mu.RLock()
	gotMu := srv.connWriteMu[p2814ID]
	srv.mu.RUnlock()
	if gotMu != ownMu {
		t.Errorf("INVARIANT BROKEN (admission, relay_ws.go:477): relay admission REPLACED the live direct connection's connWriteMu entry for %s — the direct socket is still open and its pong and command writers now serialise on the relay session's mutex instead of the one its own writers use", p2814ID)
	}

	closeFrame, _ := json.Marshal(map[string]interface{}{
		"type": "channel_close", "channel_id": 1, "relay_id": p2814Link,
	})
	if err := relay.WriteMessage(websocket.BinaryMessage, p2104Frame(p2814Mag, 0, closeFrame)); err != nil {
		t.Fatalf("send channel_close: %v", err)
	}
	p2104Wait(t, "relayed channel teardown", func() bool {
		srv.mu.RLock()
		defer srv.mu.RUnlock()
		vc, ok := srv.conns[p2814ID].(*virtualConn)
		return !ok || vc == nil
	})
	// The direct socket is still open: give the teardown goroutine its own
	// window so a late delete is caught rather than raced past.
	time.Sleep(150 * time.Millisecond)

	srv.mu.RLock()
	afterMu, afterOk := srv.connWriteMu[p2814ID]
	srv.mu.RUnlock()
	if !afterOk || afterMu != ownMu {
		t.Errorf("INVARIANT BROKEN (channel teardown, relay_ws.go:565): the relay channel teardown DELETED the live direct connection's connWriteMu entry for %s — that socket's pong path and writeToAgentLocked would write bare, and resolveAgentTransport refuses the agent as not connected", p2814ID)
	}
}

// TestP2814_RelaySweepKeepsLiveDirectMutex covers the link-death sweep delete
// at relay_ws.go:612: the relay socket dies without a channel_close, so
// cleanupRelaySession sweeps its channels.
func TestP2814_RelaySweepKeepsLiveDirectMutex(t *testing.T) {
	srv, ts, cleanup := p2104Server(t)
	defer cleanup()

	ownMu := p2814SeedLiveDirect(srv, p2814ID)

	relay := p2105RelaySocket(t, ts, p2814Link, string(rune(p2814Mag)), p2814Name, 1)
	p2104Wait(t, "relayed admission of the same id", func() bool {
		srv.mu.RLock()
		defer srv.mu.RUnlock()
		vc, ok := srv.conns[p2814ID].(*virtualConn)
		return ok && vc != nil
	})

	// No channel_close: the socket dies and the sweep runs. session.stop()
	// closes done only after cleanupRelaySession returns, so waiting on it is
	// the sweep-finished signal rather than a sleep.
	srv.relayMu.RLock()
	swept := srv.relays[p2814Link]
	srv.relayMu.RUnlock()
	if swept == nil {
		t.Fatalf("PRECONDITION: relay session %s is not in s.relays", p2814Link)
	}
	relay.Close()
	select {
	case <-swept.done:
	case <-time.After(5 * time.Second):
		t.Fatalf("relay session %s never finished its teardown", p2814Link)
	}
	time.Sleep(150 * time.Millisecond)

	srv.mu.RLock()
	afterMu, afterOk := srv.connWriteMu[p2814ID]
	srv.mu.RUnlock()
	if !afterOk || afterMu != ownMu {
		t.Errorf("INVARIANT BROKEN (link-death sweep, relay_ws.go:612): the relay sweep DELETED the live direct connection's connWriteMu entry for %s — that socket's pong path and writeToAgentLocked would write bare, and resolveAgentTransport refuses the agent as not connected", p2814ID)
	}
}

// TestP2814_DuplicateRelayIDKeepsNewerSession covers the same deletes with no
// namespaced-name squatting: two relay sessions present the same client-supplied
// relay_id (which the server documents as an expected condition) carrying the
// same agent name, so both mint `relay/relay-dup/a`. The older session's
// teardown must not delete the newer session's entries.
func TestP2814_DuplicateRelayIDKeepsNewerSession(t *testing.T) {
	const link = "relay-dup"
	const name = "a"
	id := "relay/" + link + "/" + name

	srv, ts, cleanup := p2104Server(t)
	defer cleanup()

	older := p2105RelaySocket(t, ts, link, string(rune(0x53)), name, 1)
	p2104Wait(t, "older session registration", func() bool {
		srv.mu.RLock()
		defer srv.mu.RUnlock()
		vc, ok := srv.conns[id].(*virtualConn)
		return ok && vc != nil
	})
	srv.mu.RLock()
	olderVC := srv.conns[id]
	srv.mu.RUnlock()
	// Capture the OLDER session object here: the newer registration replaces
	// s.relays[link], so reading it later would wait on the wrong session.
	srv.relayMu.RLock()
	olderSession := srv.relays[link]
	srv.relayMu.RUnlock()
	if olderSession == nil {
		t.Fatalf("PRECONDITION: older relay session is not in s.relays")
	}

	newer := p2105RelaySocket(t, ts, link, string(rune(0x54)), name, 1)
	defer newer.Close()
	p2104Wait(t, "newer session registration", func() bool {
		srv.mu.RLock()
		defer srv.mu.RUnlock()
		vc, ok := srv.conns[id].(*virtualConn)
		return ok && vc != nil && Conn(vc) != olderVC
	})

	// The older session dies and sweeps the id the newer session now owns.
	older.Close()
	select {
	case <-olderSession.done:
	case <-time.After(5 * time.Second):
		t.Fatalf("older relay session never finished its teardown")
	}
	time.Sleep(250 * time.Millisecond)

	srv.mu.RLock()
	cur := srv.conns[id]
	mu := srv.connWriteMu[id]
	srv.mu.RUnlock()
	if cur == nil {
		t.Errorf("INVARIANT BROKEN (sweep of a displaced session): the older relay session's sweep removed the NEWER session's live conns entry for %s", id)
	}
	if mu == nil {
		t.Errorf("INVARIANT BROKEN (sweep of a displaced session): the older relay session's sweep removed the NEWER session's connWriteMu entry for %s", id)
	}
}
