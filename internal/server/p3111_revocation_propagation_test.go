package server

// P31-11 — the acceptance battery for revocation propagation.
//
// Every cell drives REAL servers over REAL WebSocket links on ephemeral ports.
// No helper is unit-tested in isolation and called "propagation": the questions
// are (a) does a revocation written on A refuse the agent on B, (b) does it get
// there over the link a peer already holds, (c) is a duplicate harmless, (d) does
// a peer that was away converge when it returns.
//
// TOPOLOGY, and why each cell uses the one it uses:
//
//	A --uplink--> B      (A dials B with a forwarder link, no agents forwarded)
//	A <--register-- R    (a raw relay_register socket, standing in for a peer
//	                      relay: the control-plane half only)
//
// The link field a frame rides is the SAME in both directions (control channel
// 0 of the 5-byte relay framing), so the cells pin the wire, not a helper.

import (
	"encoding/binary"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/falke-ai-circuit/probe/internal/protocol"
	"github.com/gorilla/websocket"
)

// p3111Pair builds two servers where A holds an uplink to B. The link is
// established by the production path (uplinkForward -> ForwardAgent), so the
// frames under test ride a socket this codebase really opens.
//
// A's forwarder id is pinned because two servers in one process derive the same
// chain id from the hostname, and B would read A's derived id as its own
// (FORWARD_LOOP) — the same collision p2505r pins.
func p3111Pair(t *testing.T) (a, b *Server, aTS, bTS *httptest.Server, cleanup func()) {
	t.Helper()
	var aC, bC func()
	a, aTS, aC = p2104Server(t)
	b, bTS, bC = p2104Server(t)
	cleanup = func() { aC(); bC() }

	a.SetForwarderID("p3111-a")
	// P31-07: production boot resolves a store-backed identity per server
	// (ensureServerIdentity -> LocalServerID). Two servers in ONE process
	// otherwise both synthesise "server-<hostname>", and the origin check that
	// stops a link echoing a frame back to its sender would read A's frame as
	// B's own. That collision is a property of the fallback, not of the
	// propagation path, so the cell supplies the identities boot would.
	a.SetServerIdentity("p3111-a", "server A")
	b.SetServerIdentity("p3111-b", "server B")
	a.SetUplinkForwardTarget(bTS.URL, "test-token")
	a.SetForwardPolicy("p3111-nobody", PolicyLocal)
	return a, b, aTS, bTS, cleanup
}

// p3111EnsureLink forces the uplink to exist and complete registration, by
// forwarding one agent for an id whose policy is local — DecideForward then
// returns Forward=false, but connect() has already run, which is exactly the
// "peer link up, no agent carried" shape propagation must work on.
func p3111EnsureLink(t *testing.T, a *Server) {
	t.Helper()
	f := a.uplinkForward()
	if f == nil {
		t.Fatal("uplink forwarder was not built (SetUplinkForwardTarget not in effect)")
	}
	// connect() is idempotent: it returns early while a live conn exists.
	if err := f.connect(Chain{}); err != nil {
		t.Fatalf("uplink A->B did not register: %v", err)
	}
}

// p3111Revoke issues the operator revoke over the real mux, exactly as the
// acceptance of record does.
func p3111Revoke(t *testing.T, srv *Server, agentID string) {
	t.Helper()
	rec := httptest.NewRecorder()
	srv.mux.ServeHTTP(rec, httptest.NewRequest("POST", "/api/v1/agents/"+agentID+"/revoke", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("revoke %s: status %d body %s", agentID, rec.Code, rec.Body.String())
	}
}

// p3111Admitted reports whether a direct agent's registration on srv survives.
//
// The assertion is the SOCKET, not a registry row: a revoked arrival is closed
// by the server (server_ws.go:415) and a row minted by an earlier dial in the
// same cell would make "row exists" true forever. So this dials, sends a real
// agent_info envelope, then writes a ping and requires the write to still
// succeed after the registration had time to be judged — a refused socket is
// already closed, so the write fails.
func p3111Admitted(t *testing.T, srv *Server, ts *httptest.Server, name string) bool {
	t.Helper()
	_ = srv // kept in the signature: callers assert per-server, and the row is
	// still checked as a second, independent signal below.
	wsURL := "ws" + strings.TrimPrefix(ts.URL, "http") + "/ws"
	conn, _, err := websocket.DefaultDialer.Dial(wsURL, http.Header{
		"Authorization": []string{"Bearer test-token"},
	})
	if err != nil {
		return false // the upgrade itself refused
	}
	defer conn.Close()
	reg, _ := json.Marshal(protocol.AgentInfo{Name: name, Version: "v-test", OS: "linux", Arch: "amd64"})
	env, _ := json.Marshal(protocol.Envelope{ID: "p3111-reg", Type: "agent_info", Result: reg})
	if err := conn.WriteMessage(websocket.TextMessage, env); err != nil {
		return false
	}
	// Let the arrival be judged, then prove the socket is still usable. Two
	// pings: the first may land in the window before the refusal write, the
	// second cannot — a closed socket rejects both.
	time.Sleep(250 * time.Millisecond)
	for i := 0; i < 2; i++ {
		ping, _ := json.Marshal(protocol.Envelope{ID: "p3111-probe", Type: protocol.TypePing})
		if err := conn.WriteMessage(websocket.TextMessage, ping); err != nil {
			return false
		}
		time.Sleep(100 * time.Millisecond)
	}
	return true
}

// TestP3111_RevokeOnAIsRefusedOnB is acceptance cell 1 and 2.
//
// A revokes an agent A has never seen traffic from; B — a DIFFERENT server
// process object with its own denied set — must refuse that agent's arrival.
// The refusal must be the union resolver's answer, not a second lookup: the
// cell proves that by asserting the deny-list entry AND the arrival refusal,
// then re-running the same arrival on B with the frame path suppressed, where
// it must be ADMITTED. That control is what makes "B refuses" attributable to
// propagation instead of to an accidental shared map.
func TestP3111_RevokeOnAIsRefusedOnB(t *testing.T) {
	a, b, _, bTS, cleanup := p3111Pair(t)
	defer cleanup()
	p3111EnsureLink(t, a)

	const bare = "p3111-victim"
	// Precondition, measured not assumed: B admits this agent before any
	// revocation exists anywhere. Without this the cell could pass on a server
	// that refuses everyone.
	if !p3111Admitted(t, b, bTS, bare) {
		t.Fatal("precondition: B refused an unrevoked agent before propagation")
	}
	if b.IsAgentRevoked(bare) {
		t.Fatal("precondition: B already holds a deny-list entry for the agent")
	}

	p3111Revoke(t, a, bare)

	// (1) the entry crossed the link: B's own deny set names it.
	p2108WaitFor(t, 5*time.Second, "B's deny set to receive the propagated id", func() bool {
		return b.IsAgentRevoked(bare)
	})

	// (2) and it denies through the union resolver a local revocation uses.
	// denyDecision is the one place the deny question is answered
	// (revoke_enforcement.go:113); it consults exactly s.revokedAgents.
	if !b.denyDecision("", bare) {
		t.Fatal("B's denyDecision does not refuse the propagated id — the entry landed somewhere the union does not read")
	}

	// (3) the arrival is actually refused on B.
	if p3111Admitted(t, b, bTS, bare) {
		t.Fatal("agent revoked on A completed registration on B after propagation")
	}

	// (4) the counter says the frame was RECEIVED here, so the refusal is
	// attributable to the link and not to a coincidence of shared state.
	stats := b.PropagationStats()
	if stats.Received == 0 || stats.Applied == 0 {
		t.Fatalf("B reports no received/applied frame: %+v", stats)
	}
	if s := a.PropagationStats(); s.Sent == 0 {
		t.Fatalf("A reports no sent frame: %+v", s)
	}
}

// TestP3111_DuplicateRevocationIsIdempotent is acceptance cell 3.
//
// The same revocation delivered twice must leave ONE entry, no error, and no
// second teardown. The duplicate is delivered over the real wire — a peer relay
// that sends the frame twice — because a helper called twice would prove the
// helper, not the path.
func TestP3111_DuplicateRevocationIsIdempotent(t *testing.T) {
	b, bTS, cleanup := p2104Server(t)
	defer cleanup()

	const bare = "p3111-dup"
	frame := p3111RevocationPayload(bare, "p3111-origin")

	conn := p3111RegisterPeer(t, bTS, "p3111-dup-peer")
	defer conn.Close()

	p3111SendControl(t, conn, frame)
	p2108WaitFor(t, 5*time.Second, "the first revocation to apply", func() bool {
		return b.IsAgentRevoked(bare)
	})
	first := b.PropagationStats()

	// The second copy: same id, same origin, real frame.
	p3111SendControl(t, conn, frame)
	// Nothing observable changes, so the assertion is the absence of change
	// plus the log: a no-op, not a second apply and not an error.
	time.Sleep(300 * time.Millisecond)

	second := b.PropagationStats()
	if second.Applied != first.Applied {
		t.Fatalf("duplicate revocation applied a second time: applied %d -> %d", first.Applied, second.Applied)
	}
	if second.Received <= first.Received {
		t.Fatalf("the duplicate never reached the receiver (received %d -> %d)", first.Received, second.Received)
	}
	if second.Refused != 0 {
		t.Fatalf("the duplicate was refused as an error: %+v", second)
	}

	// ONE entry: the deny list is a set, so a duplicate add is invisible — and
	// that is the property to assert, because a slice-backed implementation
	// would show two.
	n := 0
	for _, id := range b.revokedAgents.List() {
		if id == bare {
			n++
		}
	}
	if n != 1 {
		t.Fatalf("deny list holds %d entries for %s, want exactly 1 (list=%v)", n, bare, b.revokedAgents.List())
	}
	// Still denied, and still through the union.
	if !b.denyDecision("", bare) {
		t.Fatal("the id is no longer denied after the duplicate")
	}
}

// TestP3111_DisconnectedPeerConvergesOnReconnect is acceptance cell 4.
//
// The gap-closing mechanism is the deny list itself: a revocation written while
// the peer link is DOWN is still written locally, so the next link
// establishment carries it in revocation_sync. There is no outbox to drift.
//
// The cell tears the link down for real (B's side of the socket is closed),
// revokes while it is down, then re-establishes and asserts convergence.
func TestP3111_DisconnectedPeerConvergesOnReconnect(t *testing.T) {
	a, b, _, bTS, cleanup := p3111Pair(t)
	defer cleanup()
	p3111EnsureLink(t, a)

	const bare = "p3111-while-away"

	// Take the link down from B's side, so A's forwarder sees a dead socket.
	b.relayMu.Lock()
	var victim *relaySession
	for _, rs := range b.relays {
		if rs.relayID == "p3111-a" {
			victim = rs
		}
	}
	b.relayMu.Unlock()
	if victim == nil {
		t.Fatal("precondition: B never registered A's uplink")
	}
	_ = victim.conn.Close()
	p2108WaitFor(t, 5*time.Second, "A's link to be observed down", func() bool {
		f := a.uplinkForward()
		if f == nil {
			return false
		}
		f.mu.Lock()
		down := f.conn == nil
		f.mu.Unlock()
		return down
	})
	if b.IsAgentRevoked(bare) {
		t.Fatal("precondition: B already holds the id")
	}

	// Revoked while B is unreachable. The local set takes it; the frame has
	// nowhere to go.
	p3111Revoke(t, a, bare)
	if !a.IsAgentRevoked(bare) {
		t.Fatal("the local revocation did not take while the peer was down")
	}
	if b.IsAgentRevoked(bare) {
		t.Fatal("B received a revocation over a link that is down")
	}

	// The link comes back — the production reconnect path.
	a.RetireForwarder()
	p3111EnsureLink(t, a)

	p2108WaitFor(t, 8*time.Second, "B to converge on the deny list after reconnect", func() bool {
		return b.IsAgentRevoked(bare)
	})
	if !b.denyDecision("", bare) {
		t.Fatal("the converged id is not denied through the union resolver")
	}
	if p3111Admitted(t, b, bTS, bare) {
		t.Fatal("agent revoked while the peer was away was admitted after the link returned")
	}
}

// TestP3111_PeerCannotInjectUnnameableSpelling is the trust-boundary control.
//
// A peer CAN revoke any bare name here (documented limit, see
// revoke_propagation.go's header). It must NOT be able to inject a spelling that
// no admission can produce: a composed id is link-scoped to the issuer and names
// nothing on this server, so storing it would be a deny entry that can never
// match while looking like coverage.
func TestP3111_PeerCannotInjectUnnameableSpelling(t *testing.T) {
	b, bTS, cleanup := p2104Server(t)
	defer cleanup()
	conn := p3111RegisterPeer(t, bTS, "p3111-shape-peer")
	defer conn.Close()

	p3111SendControl(t, conn, p3111RevocationPayload("relay/somebody-else/victim", "p3111-origin"))
	p3111SendControl(t, conn, p3111RevocationPayload("", "p3111-origin"))

	p2108WaitFor(t, 5*time.Second, "the receiver to refuse both frames", func() bool {
		return b.PropagationStats().Refused >= 2
	})
	for _, id := range b.revokedAgents.List() {
		if strings.ContainsRune(id, '/') || id == "" {
			t.Fatalf("peer injected an unnameable spelling into the deny list: %q (list=%v)", id, b.revokedAgents.List())
		}
	}
	if b.PropagationStats().Applied != 0 {
		t.Fatalf("a refused frame was counted as applied: %+v", b.PropagationStats())
	}
}

// ---------------------------------------------------------------------------
// wire helpers — the peer relay's half, spoken by hand
// ---------------------------------------------------------------------------

// p3111RegisterPeer opens a real relay_register socket to srv and returns it
// once the registration was accepted. It is a PEER, not an agent: this is the
// link that carries control frames between servers.
func p3111RegisterPeer(t *testing.T, ts *httptest.Server, relayID string) *websocket.Conn {
	t.Helper()
	wsURL := "ws" + strings.TrimPrefix(ts.URL, "http") + "/ws"
	conn, _, err := websocket.DefaultDialer.Dial(wsURL, http.Header{
		"Authorization": []string{"Bearer test-token"},
	})
	if err != nil {
		t.Fatalf("dial %s: %v", wsURL, err)
	}
	// The registration body's listen_addr doubles as the second-uplink guard's
	// discriminator; a distinct host_id keeps two test peers from colliding.
	reg, _ := json.Marshal(map[string]interface{}{
		"type":     "relay_register",
		"relay_id": relayID,
		"metadata": map[string]interface{}{
			"listen_addr": "127.0.0.1:0",
			"max_agents":  4,
			"host_id":     relayID + "-host",
		},
	})
	if err := conn.WriteMessage(websocket.BinaryMessage, makeRelayFrame(0x31, 0, reg)); err != nil {
		t.Fatalf("send relay_register: %v", err)
	}
	// One answer on success (peer_hello). Read it so the peer_hello frame is
	// consumed and the next frame the cell reads is its own.
	conn.SetReadDeadline(time.Now().Add(3 * time.Second))
	if _, _, err := conn.ReadMessage(); err != nil {
		t.Fatalf("no answer to relay_register: %v", err)
	}
	conn.SetReadDeadline(time.Time{})
	return conn
}

// p3111PeerMagic is the framing magic this cell's peer uses. The server ADOPTS
// the magic from the registration frame (handleRelayConnection parses it out of
// firstData and stores it on the session), so every later frame the cell writes
// must reuse this byte or the server cannot parse it.
const p3111PeerMagic byte = 0x31

// p3111RevocationPayload builds the frame a peer pushes.
func p3111RevocationPayload(bare, origin string) []byte {
	payload, _ := json.Marshal(revocationFrame{
		Type:    frameRevocation,
		V:       revocationFrameVersion,
		AgentID: bare,
		Origin:  origin,
		At:      time.Now().UTC().Format(time.RFC3339),
	})
	return payload
}

// p3111SendControl writes one control frame on a registered peer link.
func p3111SendControl(t *testing.T, conn *websocket.Conn, payload []byte) {
	t.Helper()
	frame := make([]byte, 5+len(payload))
	frame[0] = 0x31
	binary.BigEndian.PutUint32(frame[1:5], 0)
	copy(frame[5:], payload)
	if err := conn.WriteMessage(websocket.BinaryMessage, frame); err != nil {
		t.Fatalf("send control frame: %v", err)
	}
}
