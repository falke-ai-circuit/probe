package server

// P31-25B — cells. Each floor of the artefact's §5 has a cell AND a mutation;
// the mutation result is recorded in P31-25B_ONE_PRINCIPAL.md §5 (red = proof,
// green = coverage).
//
// The four floors, and which cell carries each:
//
//	1  same relay_id + different server_id + shared credential is ADMITTED only
//	   with an audit row naming both peers
//	   -> TestP3125B_CrossPrincipalDisplacementIsAudited
//	2  no peer row may read state=down with state_reason=socket_open
//	   -> TestP3125B_NoPeerRowReadsDownWithSocketOpen
//	3  a displaced socket receives a NAMED close, never silence
//	   -> TestP3125B_DisplacedSocketGetsNamedClose
//	4  the displaced peer's channels cannot be minted twice into one namespace
//	   -> TestP3125B_SupersededSessionCannotMintChannel
//
// plus the constraint that is worse to break than the defect:
//
//	   a legitimate same-principal reconnect (same relay_id, same server_id,
//	   same credential) still works
//	   -> TestP3125B_SamePrincipalReconnectStillWorks
//
// Floor 1 is the audit-row branch, NOT refusal, and the reason is measured
// rather than preferred: refusal makes TestP3108_TwoPeersOnOneLinkBothSurvive
// red, and that cell is P31-08's explicit pin that two peers may reuse one
// client-supplied link id. Verified in this unit (P31-25B_ONE_PRINCIPAL.md §4).
//
// Every cell drives the production /ws registration surface except
// TestP3125B_SupersededSessionCannotMintChannel, which builds the superseded
// state by writing s.relays directly — the exact state the arrival path
// produces — because racing the named close against a channel_open frame would
// make the cell a schedule guess instead of a proof.

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/falke-ai-circuit/probe/internal/protocol"
	"github.com/falke-ai-circuit/probe/internal/relay"
	"github.com/gorilla/websocket"
)

// p3125bRig is one server over a private store, with the audit log pointed at a
// real file so the floor-1 row can be read back the way an operator reads it.
type p3125bRig struct {
	srv     *Server
	ts      *httptest.Server
	auditFP string
}

func p3125bNewRig(t *testing.T) *p3125bRig {
	t.Helper()
	dir := t.TempDir()
	auditPath := filepath.Join(dir, "audit.jsonl")
	srv := NewServer("", "test-token", filepath.Join(dir, "registry.json"))
	srv.mux = http.NewServeMux()
	srv.registerRoutes()
	srv.audit = NewAuditLogger(auditPath)
	if err := srv.SetRelayIdentityPath(filepath.Join(dir, "relay_identities.json")); err != nil {
		t.Fatalf("SetRelayIdentityPath: %v", err)
	}
	ts := httptest.NewServer(srv.mux)
	rig := &p3125bRig{srv: srv, ts: ts, auditFP: auditPath}
	t.Cleanup(func() {
		// Peer-down writes land from the read-loop goroutine AFTER a socket
		// closes. "the map is empty, then the store lock is free" is proof every
		// pending write returned (the P30-18/P3108 teardown rule).
		ts.CloseClientConnections()
		deadline := time.Now().Add(3 * time.Second)
		for time.Now().Before(deadline) {
			srv.relayMu.RLock()
			n := len(srv.relays)
			srv.relayMu.RUnlock()
			if n == 0 {
				break
			}
			time.Sleep(10 * time.Millisecond)
		}
		ts.Close()
	})
	return rig
}

// p3125bRegister drives one real relay_register through the production /ws
// surface and returns the accepted registration. A refusal is fatal here: every
// cell below is about what happens AFTER admission, and the one cell that wants
// a refusal reads it explicitly.
func p3125bRegister(t *testing.T, rig *p3125bRig, link, serverID string) *p3017Registration {
	t.Helper()
	reg := p3017Dial(t, rig.ts, link, &relay.RelayMetadata{
		Version:    "1.20.5",
		HostID:     "p3125b-host",
		ServerID:   serverID,
		ListenAddr: "0.0.0.0:7701",
	})
	if !reg.accepted {
		t.Fatalf("registration of link %q as %q was refused: %v", link, serverID, reg.ctrl)
	}
	return &reg
}

// p3125bOpenChannelAndRegister opens a channel and registers an agent on it,
// which is what mints `relay/<link>/<name>`.
func p3125bOpenChannelAndRegister(t *testing.T, conn *websocket.Conn, link, name string, chanID uint32) {
	t.Helper()
	open, _ := json.Marshal(map[string]interface{}{
		"type": "channel_open", "channel_id": chanID, "relay_id": link,
	})
	if err := conn.WriteMessage(websocket.BinaryMessage, p2104Frame(0x42, 0, open)); err != nil {
		t.Fatalf("send channel_open %d: %v", chanID, err)
	}
	res, _ := json.Marshal(protocol.AgentInfo{Name: name, Version: "v-test", OS: "linux", Arch: "amd64"})
	env, _ := json.Marshal(protocol.Envelope{ID: "reg-1", Type: "agent_info", Result: res})
	if err := conn.WriteMessage(websocket.BinaryMessage, p2104Frame(0x42, chanID, env)); err != nil {
		t.Fatalf("send agent_info for %s: %v", name, err)
	}
}

// p3125bRows renders /api/v1/servers as (id, state, reason) triples — the
// operator's view, which is the view every floor is stated in.
func p3125bRows(t *testing.T, srv *Server) [][3]string {
	t.Helper()
	rec := httptest.NewRecorder()
	srv.mux.ServeHTTP(rec, httptest.NewRequest("GET", "/api/v1/servers", nil))
	if rec.Code != 200 {
		t.Fatalf("GET /api/v1/servers: %d %s", rec.Code, rec.Body.String())
	}
	var env struct {
		Data struct {
			Servers []struct {
				ID          string `json:"id"`
				Role        string `json:"role"`
				State       string `json:"state"`
				StateReason string `json:"state_reason"`
			} `json:"servers"`
		} `json:"data"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &env); err != nil {
		t.Fatalf("decode /api/v1/servers: %v", err)
	}
	out := make([][3]string, 0, len(env.Data.Servers))
	for _, e := range env.Data.Servers {
		if e.Role != rolePeer {
			continue
		}
		out = append(out, [3]string{e.ID, e.State, e.StateReason})
	}
	return out
}

// TestP3125B_CrossPrincipalDisplacementIsAudited is floor 1 (audit-row branch).
//
// Two principals present one relay id under the shared fleet credential. The
// arrival is admitted — that is P31-08's pinned shape — and the displacement is
// written to the audit stream naming BOTH ids, so an operator reading the log
// afterwards can say who took the id from whom. Before this unit the only trace
// was an in-memory field on a session that had already left the map.
func TestP3125B_CrossPrincipalDisplacementIsAudited(t *testing.T) {
	rig := p3125bNewRig(t)
	const (
		link      = "p3125b-audit-link"
		incumbent = "p3125b-principal-a"
		arriving  = "p3125b-principal-b"
	)
	a := p3125bRegister(t, rig, link, incumbent)
	defer a.conn.Close()
	b := p3125bRegister(t, rig, link, arriving)
	defer b.conn.Close()

	var entries []AuditEntry
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		entries = rig.srv.audit.Query(AuditFilter{Action: peerAuditPrincipalSplit})
		if len(entries) > 0 {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	if len(entries) == 0 {
		t.Fatalf("floor 1 BROKEN: a second principal took relay id %q and no %q audit row was written — the only trace of the displacement is an in-memory field on a session that has left the map",
			link, peerAuditPrincipalSplit)
	}
	e := entries[len(entries)-1]
	if e.AgentID != link {
		t.Errorf("audit row agent_id = %q, want the relay id %q", e.AgentID, link)
	}
	params, ok := e.Params.(map[string]interface{})
	if !ok {
		t.Fatalf("audit row params are %T, want a map: %+v", e.Params, e.Params)
	}
	gotInc, _ := params["incumbent_peer_id"].(string)
	gotArr, _ := params["arriving_peer_id"].(string)
	if gotInc != incumbent || gotArr != arriving {
		t.Fatalf("floor 1 BROKEN: the audit row does not name BOTH principals: incumbent=%q arriving=%q (want %q / %q) — a row naming one side leaves the operator guessing who displaced whom",
			gotInc, gotArr, incumbent, arriving)
	}
	if !strings.Contains(e.ErrorMsg, incumbent) || !strings.Contains(e.ErrorMsg, arriving) {
		t.Errorf("audit reason does not state both ids in prose: %q", e.ErrorMsg)
	}
	t.Logf("floor 1: %q admitted and audited — %s", link, e.ErrorMsg)

	// The admitted split must not have minted anything twice: A is superseded,
	// so the link names exactly one live session and B holds it.
	rig.srv.relayMu.RLock()
	cur := rig.srv.relays[link]
	rig.srv.relayMu.RUnlock()
	if cur == nil || relayDeclaredPrincipal(cur) != arriving {
		t.Fatalf("the link does not name the arriving principal after the displacement: %v", cur)
	}
}

// TestP3125B_NoPeerRowReadsDownWithSocketOpen is floor 2.
//
// The self-contradictory row is reproduced deterministically rather than by
// luck: the displaced session's teardown is parked at peerLost with the tree's
// fault-injection seam, which holds open exactly the window in which its record
// still says socket_open while the socket is no longer in the map. In that
// window /api/v1/servers used to render state=down with
// state_reason=socket_open — "down because its socket is open".
func TestP3125B_NoPeerRowReadsDownWithSocketOpen(t *testing.T) {
	rig := p3125bNewRig(t)
	const (
		link      = "p3125b-floor2-link"
		incumbent = "p3125b-floor2-a"
		arriving  = "p3125b-floor2-b"
	)
	a := p3125bRegister(t, rig, link, incumbent)
	defer a.conn.Close()

	rig.srv.relayMu.RLock()
	olderSession := rig.srv.relays[link]
	rig.srv.relayMu.RUnlock()
	if olderSession == nil {
		t.Fatal("PRECONDITION: the incumbent session is not in s.relays")
	}

	entered := make(chan struct{}, 1)
	release := make(chan struct{})
	prevHook := setPeerLostEnterHook(func(session *relaySession) {
		if session != olderSession {
			return
		}
		select {
		case entered <- struct{}{}:
		default:
		}
		<-release
	})
	defer setPeerLostEnterHook(prevHook)
	defer func() {
		select {
		case <-release:
		default:
			close(release)
		}
	}()

	b := p3125bRegister(t, rig, link, arriving)
	defer b.conn.Close()

	select {
	case <-entered:
	case <-time.After(10 * time.Second):
		t.Fatalf("the superseded session never reached peerLost — floor 3's named close did not take the socket down")
	}

	// THE WINDOW: the incumbent's record still carries socket_open (written at
	// its own registration) and the session is no longer the one the id names,
	// so it is not in the live map. Assert on the operator's own surface.
	rows := p3125bRows(t, rig.srv)
	if len(rows) == 0 {
		t.Fatal("PRECONDITION: no peer rows rendered inside the window")
	}
	sawIncumbentDown := false
	for _, r := range rows {
		if r[1] == "down" && r[2] == stateReasonSocketOpen {
			t.Fatalf("floor 2 BROKEN: peer row %q reads state=down with state_reason=%q — a peer reported down because its socket is open. rows=%v",
				r[0], stateReasonSocketOpen, rows)
		}
		if r[0] == incumbent && r[1] == "down" {
			sawIncumbentDown = true
		}
	}
	if !sawIncumbentDown {
		t.Logf("incumbent row not rendered down inside the window; rows=%v", rows)
	}
	t.Logf("floor 2, inside the teardown window: %v", rows)

	// Release the teardown: the record must settle on the reason the
	// displacement actually has, never on socket_open.
	close(release)
	deadline := time.Now().Add(10 * time.Second)
	var reason string
	for time.Now().Before(deadline) {
		reason, _, _, _ = p3015Record(rig.srv, incumbent)
		if reason == stateReasonDuplicateID {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	if reason != stateReasonDuplicateID {
		t.Fatalf("the superseded peer's record settled on state_reason=%q, want %q", reason, stateReasonDuplicateID)
	}
	for _, r := range p3125bRows(t, rig.srv) {
		if r[1] == "down" && r[2] == stateReasonSocketOpen {
			t.Fatalf("floor 2 BROKEN after teardown: row %q reads down+socket_open; rows=%v", r[0], p3125bRows(t, rig.srv))
		}
	}
}

// TestP3125B_DisplacedSocketGetsNamedClose is floor 3.
//
// A displaced socket used to receive nothing at all — no close frame, no
// refusal, no log line — which is why the duplicate-id defect went unnoticed
// while the peer kept serving its own channels. It must receive a close frame
// that NAMES the takeover.
func TestP3125B_DisplacedSocketGetsNamedClose(t *testing.T) {
	rig := p3125bNewRig(t)
	const (
		link      = "p3125b-floor3-link"
		incumbent = "p3125b-floor3-a"
		arriving  = "p3125b-floor3-b"
	)
	a := p3125bRegister(t, rig, link, incumbent)
	defer a.conn.Close()
	b := p3125bRegister(t, rig, link, arriving)
	defer b.conn.Close()

	a.conn.SetReadDeadline(time.Now().Add(10 * time.Second))
	// Read until the close frame arrives. Any frames the server queued before
	// the close are read past; silence is what the assertion is about.
	var closeErr *websocket.CloseError
	for i := 0; i < 8; i++ {
		_, _, err := a.conn.ReadMessage()
		if err == nil {
			continue
		}
		if ce, ok := err.(*websocket.CloseError); ok {
			closeErr = ce
		}
		break
	}
	if closeErr == nil {
		t.Fatalf("floor 3 BROKEN: the displaced socket received no NAMED close (err=%v) — the peer is left serving channels for an id it no longer holds, with nothing telling it so", closeErr)
	}
	if !strings.Contains(closeErr.Text, arriving) {
		t.Errorf("close reason does not name the principal that took the id: code=%d text=%q (want it to name %q)",
			closeErr.Code, closeErr.Text, arriving)
	}
	if closeErr.Code != websocket.ClosePolicyViolation {
		t.Errorf("close code = %d, want %d (policy violation: the id was taken, this socket is superseded)",
			closeErr.Code, websocket.ClosePolicyViolation)
	}
	t.Logf("floor 3: displaced socket told %d %q", closeErr.Code, closeErr.Text)

	// And the arriving socket is untouched by its predecessor's close.
	if err := b.conn.WriteMessage(websocket.BinaryMessage, p2104Frame(0x42, 0,
		[]byte(`{"type":"channel_open","channel_id":9,"relay_id":"`+link+`"}`))); err != nil {
		t.Fatalf("the arriving socket was closed by the predecessor's teardown: %v", err)
	}
}

// TestP3125B_SupersededSessionCannotMintChannel is floor 4.
//
// Two live sockets on one link composed the SAME `relay/<link>/<name>` id: the
// namespace was minted twice and the link's max_agents counted one of them. The
// gate is checked at the moment a channel would become live, so the fix does
// not depend on the named close having already severed the old socket.
func TestP3125B_SupersededSessionCannotMintChannel(t *testing.T) {
	rig := p3125bNewRig(t)
	const (
		link = "p3125b-floor4-link"
		name = "mint-twice"
	)

	// A real, ACCEPTED session whose socket stays open: the precondition is
	// built the way the arrival path builds it (the map no longer names it),
	// not by racing the close.
	conn := p3125bRegister(t, rig, link, "p3125b-floor4-a").conn
	defer conn.Close()

	rig.srv.relayMu.RLock()
	superseded := rig.srv.relays[link]
	rig.srv.relayMu.RUnlock()
	if superseded == nil {
		t.Fatal("PRECONDITION: no live session for the link")
	}
	// A newer registration takes the link, exactly as admitRelaySession does.
	newer := &relaySession{relayID: link, channels: make(map[uint32]*virtualConn), done: make(chan struct{})}
	rig.srv.relayMu.Lock()
	rig.srv.relays[link] = newer
	rig.srv.relayMu.Unlock()

	p3125bOpenChannelAndRegister(t, conn, link, name, 3)

	// The channel must never become live on the superseded session.
	minted := ""
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		superseded.channelsMu.RLock()
		for _, vc := range superseded.channels {
			if vc.agentID != "" {
				minted = vc.agentID
			}
		}
		superseded.channelsMu.RUnlock()
		if minted != "" {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	if minted != "" {
		t.Fatalf("floor 4 BROKEN: a superseded session minted %q into the namespace its relay id no longer names", minted)
	}

	// And it was answered by name, not ignored.
	ctrl := p2104ReadControl(t, conn)
	if code, _ := ctrl["code"].(string); code != RefusalRelaySuperseded {
		t.Fatalf("refusal code = %v, want %s (answer %v)", ctrl["code"], RefusalRelaySuperseded, ctrl)
	}
	if n := len(rig.srv.registry.ListAgents()); n != 0 {
		t.Errorf("a refused superseded channel left %d registry row(s) behind", n)
	}
	t.Logf("floor 4: superseded channel refused with %s, nothing minted", RefusalRelaySuperseded)
}

// TestP3125B_SamePrincipalReconnectStillWorks is the constraint that is worse to
// break than the defect: the ordinary reconnect after a network drop — same
// relay_id, same server_id, same credential — must be admitted and must go on
// serving.
func TestP3125B_SamePrincipalReconnectStillWorks(t *testing.T) {
	rig := p3125bNewRig(t)
	const (
		link = "p3125b-reconnect-link"
		peer = "p3125b-reconnect-peer"
	)

	first := p3125bRegister(t, rig, link, peer)
	defer first.conn.Close()

	// The same principal comes back on the same id: this is the path the fleet
	// depends on, and it must supersede its own predecessor without a refusal.
	second := p3125bRegister(t, rig, link, peer)
	defer second.conn.Close()

	rig.srv.relayMu.RLock()
	cur := rig.srv.relays[link]
	n := len(rig.srv.relays)
	rig.srv.relayMu.RUnlock()
	if cur == nil || relayDeclaredPrincipal(cur) != peer {
		t.Fatalf("the reconnect did not take the link: %v", cur)
	}
	if n != 1 {
		t.Errorf("%d live sessions for one relay id after a reconnect, want 1", n)
	}

	// ONE record — the peer id did not split on reconnect: peerRegistered keys
	// on the declared principal, so both sockets land on the same record.
	if reason, _, _, present := p3015Record(rig.srv, peer); !present {
		t.Fatalf("the reconnected peer has no durable record (reason=%q) — one principal, one record", reason)
	}

	// And the reconnected socket actually serves: a channel is admitted and the
	// agent is minted under the link's namespace.
	p3125bOpenChannelAndRegister(t, second.conn, link, "after-reconnect", 5)
	want := "relay/" + link + "/after-reconnect"
	p2104Wait(t, "agent registered after a same-principal reconnect", func() bool {
		rig.srv.mu.RLock()
		_, ok := rig.srv.conns[want]
		rig.srv.mu.RUnlock()
		return ok
	})

	// The predecessor's row must not read socket_open while down (floor 2 holds
	// on the ordinary path too).
	for _, r := range p3125bRows(t, rig.srv) {
		if r[1] == "down" && r[2] == stateReasonSocketOpen {
			t.Fatalf("a same-principal reconnect left a down+socket_open row: rows=%v", p3125bRows(t, rig.srv))
		}
	}
	t.Logf("same-principal reconnect: link still held, %q admitted, one live session", want)
}
