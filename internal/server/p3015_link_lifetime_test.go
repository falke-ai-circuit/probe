package server

// P30-15 F7e — LINK LIFETIME.
//
// P30-13's retirement repaired the declaration and broke the clients the link
// was carrying. These cells state each consequence as an invariant, and each is
// falsifiable independently:
//
//	B1  a rename must not strand the clients already forwarded on the link,
//	    and the operator's own affordance must not answer "already forwarded"
//	    for work that did not happen;
//	B2  a displaced predecessor's peerLost must not write the LIVE
//	    replacement's durable record (P22-02's surface, /api/v1/servers);
//	B3  a displaced session's sweep must not sever what the replacement owns
//	    (route, registry row, session, token expiry);
//	B4  the declaration guard compares the token, not the token's presence;
//	F6  ForwardAgent guards a cleared conn the way Send does, so a retirement
//	    concurrent with an arrival is a named refusal, not a nil-pointer panic.
//
// B2's cell is deterministic (FIX 5): the replacement registers inside the
// predecessor's peerLost via the tree's fault-injection seam. Without that the
// window is a schedule guess, and a reverted fix could not be caught on demand.

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/falke-ai-circuit/probe/internal/protocol"
	"github.com/gorilla/websocket"
)

// p3015Dialer is a dialing server with its own inventory + credential docs and
// a pinned forwarder id, so the link id a cell asserts is stable.
type p3015Dialer struct{ srv *Server }

func p3015NewDialer(t *testing.T, forwardID string) *p3015Dialer {
	t.Helper()
	dir := t.TempDir()
	t.Setenv("PROBE_SERVERS_DB", dir+"/servers.json")
	t.Setenv("PROBE_PEER_SECRET_STORE", dir+"/peer-secrets.json")
	t.Setenv("PROBE_SERVER_NAME", "dialer")
	srv, cleanup := newV1TestServer(t)
	t.Cleanup(cleanup)
	srv.addr = "localhost:7700"
	srv.SetVersion("v1.20.0-p3015")
	srv.SetForwarderID(forwardID)
	return &p3015Dialer{srv: srv}
}

// p3015Record reads a peer record as a COPY: peerLost mutates the struct in
// place under the store lock, so a pointer comparison cannot see the write.
func p3015Record(srv *Server, id string) (reason string, downSince bool, maxAgents int, present bool) {
	st := srv.inventory()
	st.load()
	st.mu.Lock()
	defer st.mu.Unlock()
	rec := st.doc.Peers[id]
	if rec == nil {
		return "<absent>", false, -1, false
	}
	ma := -1
	if rec.MaxAgents != nil {
		ma = *rec.MaxAgents
	}
	return rec.StateReason, rec.DownSince != nil, ma, true
}

// p3015Status reads an agent's registry status ("<absent>" when no row exists).
func p3015Status(srv *Server, id string) string {
	for _, rec := range srv.registry.ListAgents() {
		if rec.AgentID == id {
			return rec.Status
		}
	}
	return "<absent>"
}

// p3015CreatePeerWithToken is p3013CreatePeer with a chosen token: B4 rotates
// the credential, which the shared helper pins to test-token.
func p3015CreatePeerWithToken(t *testing.T, srv *Server, id, upstream, token string) {
	t.Helper()
	body, _ := json.Marshal(map[string]interface{}{
		"id": id, "upstream": upstream, "token": token,
		"enabled": true, "uplink": true, "max_agents": 8, "listen": "127.0.0.1:0",
	})
	p3013PeerRequest(t, srv, "POST", "/api/v1/peers", string(body), http.StatusCreated)
}

// TestP3015_RenameDoesNotStrandForwardedClients is B1.
//
// A client forwarded BEFORE the rename keeps its socket and its local "relayed"
// row while every frame it sends is dropped (the retired link has no conn) and
// the upstream row goes inactive. Applying the same policy again — the UI's own
// affordance — answers (false, nil) = "already forwarded": the P28-35 shape.
//
// Invariant: after a rename, every client the retired link carried is forwarded
// again on a link that declares the new name — and a repair that answers
// "already forwarded" must be telling the truth when it says so.
func TestP3015_RenameDoesNotStrandForwardedClients(t *testing.T) {
	up := p1702StartUpstream(t)
	srv := p3015NewDialer(t, "p3015-b1").srv

	p3013CreatePeer(t, srv, "peer-old", up.url, "127.0.0.1:0")
	p1702AwaitState(t, srv, "peer-old", peerStateConnected, 15*time.Second)
	p2505rAwaitForwardTarget(t, srv, up.srv.URL, "adoption wiring")

	const live = "b1-client"
	const child = "relay/p3015-b1/" + live
	p3013ForwardOneClient(t, srv, live)
	p2104Wait(t, "live client forwarded upstream", func() bool {
		return p2104RegistryHas(up.s, child) && p3015Status(up.s, child) == "active"
	})

	// The rename: same upstream URL, new id. The declaration is re-made; the
	// clients the old link carried must be re-declared with it.
	p3013PeerRequest(t, srv, "DELETE", "/api/v1/peers/peer-old", "", http.StatusNoContent)
	p3013CreatePeer(t, srv, "peer-new", up.url, "127.0.0.1:0")
	p1702AwaitState(t, srv, "peer-new", peerStateConnected, 15*time.Second)

	// 1. The upstream must carry the pre-rename client again, on the link that
	// declares the new name. Present-but-inactive is the stranded shape.
	deadline := time.Now().Add(10 * time.Second)
	status := ""
	for time.Now().Before(deadline) {
		status = p3015Status(up.s, child)
		if status == "active" {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	if status != "active" {
		t.Errorf("B1 BROKEN: upstream row for %q is %q after the rename (want active) — the client forwarded before the rename was not "+
			"re-declared on the new link, so a rename silently drops live clients while their local row still says relayed", child, status)
	}

	// 2. And the local link must be able to carry a frame: a ForwardedLink that
	// still names the retired forwarder refuses every send with MirrorStale.
	link, owned := srv.forwardLinkedAgent(live)
	if !owned || link == nil {
		t.Errorf("B1 BROKEN: the live client %q has no forwarded link after the rename — it was silently un-forwarded", live)
	} else if sendErr := link.Send([]byte(`{"id":"p3015","type":"ping"}`)); sendErr != nil {
		t.Errorf("B1 BROKEN: the client forwarded BEFORE the rename cannot send: %v — s.forwardLinks still holds the retired link, so "+
			"every frame it sends is dropped with FORWARD_MIRROR_HAS_NO_LIVE_UPSTREAM", sendErr)
	}

	// 3. The repair affordance must never claim success for nothing. applied=false
	// ("already forwarded") is truthful only if the forward is live.
	applied, terr := srv.ToggleRelayPolicy(live, PolicyRelay)
	if terr != nil {
		t.Errorf("B1: ToggleRelayPolicy(relay) on a live forwarded client returned err=%v", terr)
	}
	if !applied {
		if cur, ok := srv.forwardLinkedAgent(live); !ok || cur == nil {
			t.Errorf("B1 BROKEN (false success): ToggleRelayPolicy(relay) answered applied=false (\"already forwarded\") while the client "+
				"holds NO forwarded link — the operator is told the policy applied and nothing happened")
		} else if err := cur.Send([]byte(`{"id":"p3015-probe","type":"ping"}`)); err != nil {
			t.Errorf("B1 BROKEN (false success): ToggleRelayPolicy(relay) answered applied=false (\"already forwarded\") but the link "+
				"cannot send (%v) — the P28-35 success-answer shape", err)
		}
	}
}

// TestP3015_PeerLostDoesNotStompLiveReplacement is B2, driven deterministically.
//
// The predecessor's teardown is parked at peerLost's entry; a replacement
// registers under the same relay id inside that window and writes its own up
// record; the predecessor then proceeds. Its write must not land. /api/v1/servers
// is the operator surface P22-02 exists to keep honest, and P30-13's comment "a
// newer socket took this id; its record is the truth now" is true of the map and
// must be true of the record.
func TestP3015_PeerLostDoesNotStompLiveReplacement(t *testing.T) {
	const link = "relay-p3015-b2"
	srv, ts, cleanup := p2104Server(t)
	defer cleanup()

	older := p2105RelaySocket(t, ts, link, string(rune(0xB1)), "b2-a", 1)
	p2104Wait(t, "predecessor registration", func() bool {
		srv.relayMu.RLock()
		defer srv.relayMu.RUnlock()
		return srv.relays[link] != nil
	})
	srv.relayMu.RLock()
	olderSession := srv.relays[link]
	srv.relayMu.RUnlock()
	if olderSession == nil {
		t.Fatalf("PRECONDITION: predecessor session absent")
	}
	time.Sleep(150 * time.Millisecond) // registration-time writes settle

	entered := make(chan struct{})
	release := make(chan struct{})
	var once bool
	prevHook := setPeerLostEnterHook(func(session *relaySession) {
		if session == olderSession && !once {
			once = true
			close(entered)
			<-release
		}
	})
	defer setPeerLostEnterHook(prevHook)

	// The predecessor's socket dies: cleanupRelaySession reaches peerLost.
	older.Close()

	select {
	case <-entered:
	case <-time.After(10 * time.Second):
		t.Fatalf("the predecessor never reached peerLost — the window cannot be opened")
	}

	// INSIDE the window: the replacement registers under the same relay id and
	// writes its own up record — with max_agents, so "the predecessor wiped it"
	// is observable rather than being true of both records by construction.
	replacement := p3015RelaySocketMeta(t, ts, link, 0xB2, "b2-b", 1, 8)
	defer replacement.Close()

	var newerSession *relaySession
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		srv.relayMu.RLock()
		cur := srv.relays[link]
		srv.relayMu.RUnlock()
		if cur != nil && cur != olderSession {
			newerSession = cur
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	if newerSession == nil {
		close(release)
		t.Fatalf("no replacement session appeared in s.relays inside the window")
	}
	upReason := ""
	for i := 0; i < 500; i++ {
		upReason, _, _, _ = p3015Record(srv, link)
		if upReason == stateReasonSocketOpen {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	if upReason != stateReasonSocketOpen {
		close(release)
		t.Fatalf("PRECONDITION: the replacement's record never landed as %q (got %q) inside the window",
			stateReasonSocketOpen, upReason)
	}
	t.Logf("window open: replacement in s.relays, its record reads %q; predecessor parked at peerLost entry", upReason)

	close(release) // the predecessor's peerLost proceeds now

	select {
	case <-olderSession.done:
	case <-time.After(10 * time.Second):
		t.Fatalf("predecessor never finished teardown")
	}
	time.Sleep(200 * time.Millisecond)

	reason, downSince, maxAgents, present := p3015Record(srv, link)
	srv.relayMu.RLock()
	liveSession := srv.relays[link] == newerSession
	srv.relayMu.RUnlock()
	t.Logf("after the predecessor's teardown: record present=%v reason=%q down_since=%v max_agents=%d; live session in map=%v",
		present, reason, downSince, maxAgents, liveSession)

	if !liveSession {
		t.Fatalf("PRECONDITION: the live replacement left the map — this cell is about the record, not the map")
	}
	if !present {
		t.Fatalf("B2: the live replacement's record vanished after the predecessor's teardown")
	}
	if reason != stateReasonSocketOpen {
		t.Errorf("B2 BROKEN: a displaced predecessor wrote state_reason=%q over the LIVE replacement's record (want %q) — peerLost "+
			"indexes st.doc.Peers[session.relayID] and writes with no ownership test, while the map delete one line below it in "+
			"cleanupRelaySession IS guarded; /api/v1/servers then reports a live peer as down", reason, stateReasonSocketOpen)
	}
	if downSince {
		t.Errorf("B2 BROKEN: the displaced predecessor set down_since on the LIVE replacement's record")
	}
	if maxAgents == -1 {
		t.Errorf("B2 BROKEN: the displaced predecessor wiped max_agents on the LIVE replacement's record")
	}
}

// TestP3015_SweepDoesNotSeverLiveReplacement is B3.
//
// Two sessions present the same client-supplied relay_id and one agent name, so
// both mint relay/<link>/<name>. The older session's socket dies; its sweep must
// not drop the route, registry row, session or token expiry the NEWER session
// owns — resolveAgentTransport answering ROUTE_GONE on a live channel is the
// defect the guarded half (P28-14) already refuses for the map deletes.
func TestP3015_SweepDoesNotSeverLiveReplacement(t *testing.T) {
	const (
		link = "relay-p3015-b3"
		name = "b3-x"
		id   = "relay/" + link + "/" + name
	)
	srv, ts, cleanup := p2104Server(t)
	defer cleanup()

	older := p2105RelaySocket(t, ts, link, string(rune(0xC1)), name, 1)
	p2104Wait(t, "older session registration", func() bool {
		srv.mu.RLock()
		defer srv.mu.RUnlock()
		vc, ok := srv.conns[id].(*virtualConn)
		return ok && vc != nil
	})
	srv.relayMu.RLock()
	olderSession := srv.relays[link]
	srv.relayMu.RUnlock()

	newer := p2105RelaySocket(t, ts, link, string(rune(0xC2)), name, 1)
	defer newer.Close()
	p2104Wait(t, "newer session registration", func() bool {
		srv.mu.RLock()
		defer srv.mu.RUnlock()
		vc, ok := srv.conns[id].(*virtualConn)
		return ok && vc != nil && vc.session != olderSession
	})

	routeBefore, hasRoute := srv.relayRouteFor(id)
	statusBefore := p3015Status(srv, id)
	t.Logf("BEFORE sweep: route present=%v registry=%q", hasRoute, statusBefore)
	if !hasRoute {
		t.Fatalf("PRECONDITION: no relay route for %s before the sweep", id)
	}

	older.Close()
	select {
	case <-olderSession.done:
	case <-time.After(5 * time.Second):
		t.Fatalf("older session never finished teardown")
	}
	time.Sleep(200 * time.Millisecond)

	srv.mu.RLock()
	_, connOK := srv.conns[id]
	_, muOK := srv.connWriteMu[id]
	srv.mu.RUnlock()
	routeAfter, hasRouteAfter := srv.relayRouteFor(id)
	statusAfter := p3015Status(srv, id)
	t.Logf("AFTER sweep: conns=%v connWriteMu=%v route_present=%v same_object=%v registry=%q",
		connOK, muOK, hasRouteAfter, routeAfter == routeBefore, statusAfter)

	if !connOK || !muOK {
		t.Errorf("B3: the P28-14 guarded half regressed (conns=%v connWriteMu=%v)", connOK, muOK)
	}
	if !hasRouteAfter {
		t.Errorf("B3 BROKEN: the displaced session's sweep deleted the route the LIVE replacement owns for %s — dropRelayRoute runs "+
			"unconditionally for every swept channel, so resolveAgentTransport answers ROUTE_GONE on a live channel", id)
	}
	if statusBefore == "active" && statusAfter != "active" {
		t.Errorf("B3 BROKEN: the displaced session's sweep marked the LIVE replacement's agent inactive (%q -> %q) — "+
			"registry.Unregister / sessions.RemoveSession / ClearTokenExpiry run outside the identity guard that gates the map deletes",
			statusBefore, statusAfter)
	}
}

// TestP3015_RotatedTokenSameIDRedeclares is B4.
//
// A peer record deleted and recreated under the SAME id and upstream URL with a
// ROTATED token must reach the forwarder. The guard's token half was a presence
// test (`curTok != ""`), so "a token exists" was read as "the token is right" and
// the live link kept the retired credential — connect()'s re-dial after any drop
// then presented a dead token.
//
// The guard is driven directly, through the production applyPeerUplink, because
// the full POST path cannot reach it in this shape: a recreated record with a
// rotated token is refused at registration by the P21-07 credential binding
// ("already bound to <id>"), which is a SEPARATE and correct refusal — measured,
// not assumed. The rotating deployment is the one whose upstream hands out a new
// shared token while the peer record is rewritten; there the guard is the only
// thing between the operator and a dead credential on a live link.
func TestP3015_RotatedTokenSameIDRedeclares(t *testing.T) {
	up := p1702StartUpstream(t)
	srv := p3015NewDialer(t, "p3015-b4").srv
	const id = "peer-rot"

	p3013CreatePeer(t, srv, id, up.url, "127.0.0.1:0")
	p1702AwaitState(t, srv, id, peerStateConnected, 15*time.Second)
	p2505rAwaitForwardTarget(t, srv, up.srv.URL, "adoption wiring")

	_, tokBefore, nameBefore := srv.uplinkForwardState()
	if tokBefore != "test-token" {
		t.Fatalf("PRECONDITION: configured token=%q, want test-token", tokBefore)
	}
	old := srv.uplinkForward()
	if old == nil {
		t.Fatalf("PRECONDITION: no live forwarder for the adopted peer")
	}
	// The same id, the same upstream, a ROTATED credential: rewrite the runtime
	// record the way re-adoption rewrites it, then run the production guard.
	//
	// The store is resolved BEFORE pm.mu is taken. peerCredentials() acquires
	// pm.mu itself (peers.go:273), so fetching it inside this critical section
	// deadlocks the cell against itself and takes the whole package down with a
	// test-timeout panic — the fixture waits on its own lock, not on the server.
	// The record rewrite and its re-read stay one critical section; only the
	// credential resolution moves out.
	store, serr := srv.peerCredentials()
	if serr != nil {
		t.Fatalf("credential store: %v", serr)
	}
	sealed, _, serr := sealPeerToken(store, "rotated-token")
	if serr != nil {
		t.Fatalf("seal rotated token: %v", serr)
	}

	pm := srv.peerManagerFor()
	pm.mu.Lock()
	rt := pm.peers[id]
	if rt == nil {
		pm.mu.Unlock()
		t.Fatalf("PRECONDITION: no runtime peer record for %s", id)
	}
	rt.cfg.TokenSealed = sealed
	rt.stopped = false
	rt.cfg.Uplink = true
	pm.mu.Unlock()

	pm.applyPeerUplink(id)

	deadline := time.Now().Add(10 * time.Second)
	tokAfter, nameAfter, linkTok := "", "", ""
	for time.Now().Before(deadline) {
		_, tokAfter, nameAfter = srv.uplinkForwardState()
		if f := srv.uplinkForward(); f != nil {
			linkTok = f.token
		}
		if tokAfter == "rotated-token" && linkTok == "rotated-token" {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Logf("configured token before=%q after=%q; live link token=%q; declared name before=%q after=%q",
		tokBefore, tokAfter, linkTok, nameBefore, nameAfter)

	if tokAfter != "rotated-token" {
		t.Errorf("B4 BROKEN: the record was recreated under the same id (%q) with a ROTATED token and s.forwardToken is still %q — "+
			"a guard that tests curTok != \"\" (a token exists) instead of comparing the value never lets the new credential through",
			id, tokAfter)
	}
	if linkTok != "rotated-token" {
		t.Errorf("B4 BROKEN: the live link still dials with %q — connect()'s re-dial after any drop presents the retired credential",
			linkTok)
	}
	if cur := srv.uplinkForward(); cur != nil && cur == old {
		t.Errorf("B4 BROKEN: the forwarder object was never rebuilt — the rotated credential has no path to a live link")
	}
}

// pm2SealedFor is a precondition probe: it seals a candidate credential so a
// cell fails at the fixture (not at the assertion) when the store is unusable.
func pm2SealedFor(t *testing.T, srv *Server, id, token string) (string, string, string, error) {
	t.Helper()
	store, err := srv.peerCredentials()
	if err != nil {
		return "", "", "", err
	}
	sealed, fp, serr := sealPeerToken(store, token)
	return sealed, fp, id, serr
}

// TestP3015_ForwardAgentAfterRetireRefuses is FIX 6.
//
// ForwardAgent takes c := f.conn and uses it bare; Send guards the same field
// with RefusalMirrorStale. RetireForwarder widened the only path to a cleared
// pointer from "target change" to "any peer rename", so a retirement concurrent
// with an inbound arrival must be a named refusal, not a nil-pointer panic.
func TestP3015_ForwardAgentAfterRetireRefuses(t *testing.T) {
	srv := NewServer("", "test-token", t.TempDir()+"/registry.json")
	t.Cleanup(srv.registry.Stop)

	srv.SetUplinkForwardTarget("ws://127.0.0.1:1/ws", "test-token")
	f := srv.uplinkForward()
	if f == nil {
		t.Fatalf("PRECONDITION: no forwarder built from the configured target")
	}

	// The retirement path, taken as the rename takes it. Retirement closes the
	// old forwarder asynchronously, so the state this cell asserts is "retired"
	// — conn cleared AND closed set — and it is waited for, not assumed: while
	// closed is still false, connect() proceeds to a dial and a dial error would
	// be read as a missing refusal.
	srv.ReDeclareUpstream("ws://127.0.0.1:1/ws", "test-token", "peer-renamed")
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		f.mu.Lock()
		conn, closed := f.conn, f.closed
		f.mu.Unlock()
		if conn == nil && closed {
			break
		}
		time.Sleep(5 * time.Millisecond)
	}
	f.mu.Lock()
	conn, closed := f.conn, f.closed
	f.mu.Unlock()
	if conn != nil || !closed {
		t.Fatalf("PRECONDITION: the forwarder is not retired (conn=%v closed=%v) — the guard this cell writes cannot fire", conn != nil, closed)
	}

	panicked := false
	var got error
	func() {
		defer func() {
			if p := recover(); p != nil {
				panicked = true
				t.Logf("recovered: %v", p)
			}
		}()
		_, got = f.ForwardAgent(ForwardRegistration{
			AgentID: "p3015-arrival",
			Chain:   Chain{},
			Deliver: func([]byte) {},
		}, []byte(`{"type":"agent_info"}`))
	}()

	if panicked {
		t.Errorf("FIX6 BROKEN: ForwardAgent PANICKED on a retired forwarder's cleared conn — Send guards the same field with " +
			"RefusalMirrorStale, so a peer rename concurrent with an inbound arrival takes the server down")
		return
	}
	if got == nil {
		t.Fatalf("FIX6 BROKEN: ForwardAgent on a retired forwarder returned no error — a nil conn must refuse by name")
	}
	var ref *ForwardRefusalError
	if !asForwardRefusal(got, &ref) {
		t.Fatalf("FIX6: refusal is %T (%v), want *ForwardRefusalError", got, got)
	}
	if ref.Code != RefusalMirrorStale {
		t.Errorf("FIX6: refusal code %q, want %q (the code Send answers for this state)", ref.Code, RefusalMirrorStale)
	}
}

// p3015RelaySocketMeta registers a relay channel whose registration metadata
// carries max_agents, so a cell can observe whether a displaced session's
// teardown wiped the live record's field (the wave the record is read for).
func p3015RelaySocketMeta(t *testing.T, ts *httptest.Server, relayID string, magic byte, agentName string, chanID uint32, maxAgents int) *websocket.Conn {
	t.Helper()
	conn := p2104RelayRegistration(t, ts, magic, map[string]interface{}{
		"type":     "relay_register",
		"relay_id": relayID,
		"token":    "test-token",
		"metadata": map[string]interface{}{"max_agents": maxAgents},
	})
	open, _ := json.Marshal(map[string]interface{}{"type": "channel_open", "channel_id": chanID, "relay_id": relayID})
	conn.WriteMessage(websocket.BinaryMessage, p2104Frame(magic, 0, open))
	res, _ := json.Marshal(protocol.AgentInfo{Name: agentName, Version: "v-test", OS: "linux", Arch: "amd64"})
	env, _ := json.Marshal(protocol.Envelope{ID: "reg-1", Type: "agent_info", Result: res})
	conn.WriteMessage(websocket.BinaryMessage, p2104Frame(magic, chanID, env))
	return conn
}

// asForwardRefusal is errors.As by hand: an unwrapping walk, so the cell does
// not depend on the exact wrapping depth of the refusal.
func asForwardRefusal(err error, target **ForwardRefusalError) bool {
	for err != nil {
		if ref, ok := err.(*ForwardRefusalError); ok {
			*target = ref
			return true
		}
		u, ok := err.(interface{ Unwrap() error })
		if !ok {
			return false
		}
		err = u.Unwrap()
	}
	return false
}
