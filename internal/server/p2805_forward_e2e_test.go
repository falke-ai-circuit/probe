package server

// P28-09 — sealed-frame acceptance for a forwarded channel (product test).
//
// Shape under test, on loopback with real servers and real WebSockets:
//
//	sealed agent --ws--> forwarding hop --relay framing--> upstream server
//	                      (policy relay_all)                  (E2E active)
//
// and, for site (c), one hop further out:
//
//	relay socket --framed channel--> forwarder --relay framing--> upstream
//
// The invariant: a forwarded channel carries exactly the bytes the agent
// produced. The registration frame is the one frame that must never be
// re-authored, because an E2E-active upstream decrypts before it parses: a
// plaintext hello fails the AEAD tag check, is dropped, and `vc.agentID`
// never sets — the agent looks idle instead of unregistered.
//
// The pong assertions here are deliberately discriminating (P28-08 A2): the
// forwarding server answers a ping LOCALLY as well, sealed, with the same
// envelope id, so "one pong arrived" is satisfied by a socket that is never
// forwarded. Each pong assertion therefore counts the duplicated answer and
// the first cell re-measures the count with the uplink torn down, where the
// same assertion must drop to one.

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/falke-ai-circuit/probe/internal/crypto"
	"github.com/falke-ai-circuit/probe/internal/protocol"
	"github.com/gorilla/websocket"
)

// p2809Agent is a sealed agent stand-in: it encrypts everything it sends and
// decrypts everything it receives, exactly as agent.go's writeMessage path
// does under an active posture. Its read loop counts pongs per envelope id, so
// a cell can assert CARRIAGE rather than liveness.
type p2809Agent struct {
	t     *testing.T
	conn  *websocket.Conn
	mgr   *crypto.Manager
	tag   string
	wmu   sync.Mutex   // gorilla forbids concurrent writers on one socket
	pongs sync.Map     // envelope id -> *atomic.Int64
	execs atomic.Int64 // exec requests the hop delivered to this agent
	plain atomic.Int64 // frames that arrived UNSEALED (posture defect)
}

// p2809Dial seals an agent_info hello and sends it. No testing.T fatal calls:
// the three-dial cell runs this from goroutines, where Fatalf is illegal.
func p2809Dial(tsURL, name string) (*p2809Agent, error) {
	wsURL := "ws" + strings.TrimPrefix(tsURL, "http") + "/ws"
	conn, _, err := websocket.DefaultDialer.Dial(wsURL, http.Header{
		"Authorization": []string{"Bearer test-token"},
	})
	if err != nil {
		return nil, fmt.Errorf("dial %s: %w", wsURL, err)
	}
	mgr := crypto.NewManager("test-token", true)
	a := &p2809Agent{conn: conn, mgr: mgr, tag: name}
	res, err := json.Marshal(protocol.AgentInfo{Name: name, Version: "v-test", OS: "linux", Arch: "amd64"})
	if err != nil {
		return nil, err
	}
	if err := a.send(protocol.Envelope{ID: "p2809-reg-" + name, Type: "agent_info", Result: res}); err != nil {
		return nil, err
	}
	return a, nil
}

// p2809Open dials one sealed agent and starts its read loop.
func p2809Open(t *testing.T, ts *httptest.Server, name string) *p2809Agent {
	t.Helper()
	a, err := p2809Dial(ts.URL, name)
	if err != nil {
		t.Fatalf("sealed dial %s: %v", name, err)
	}
	a.t = t
	go a.readLoop()
	return a
}

// send seals one envelope and writes it as a BinaryMessage — the same wire
// shape the agent produces under an active posture.
func (a *p2809Agent) send(env protocol.Envelope) error {
	body, err := json.Marshal(env)
	if err != nil {
		return err
	}
	sealed, err := a.mgr.Encrypt(body)
	if err != nil {
		return err
	}
	a.wmu.Lock()
	defer a.wmu.Unlock()
	return a.conn.WriteMessage(websocket.BinaryMessage, sealed)
}

// readLoop answers the envelopes a forwarded channel delivers (pong, exec)
// and counts pongs per id. An unsealed frame is counted, never silently
// tolerated: it is the posture defect this unit closes.
func (a *p2809Agent) readLoop() {
	for {
		_, data, err := a.conn.ReadMessage()
		if err != nil {
			return
		}
		plain, derr := a.mgr.Decrypt(data)
		if derr != nil {
			a.plain.Add(1)
			continue
		}
		var env protocol.Envelope
		if json.Unmarshal(plain, &env) != nil {
			continue
		}
		switch env.Type {
		case protocol.TypePong:
			v, _ := a.pongs.LoadOrStore(env.ID, new(atomic.Int64))
			v.(*atomic.Int64).Add(1)
		case protocol.TypePing:
			_ = a.send(protocol.NewPong(env.ID))
		case protocol.TypeExec:
			a.execs.Add(1)
			var p protocol.ExecParams
			_ = json.Unmarshal(env.Params, &p)
			res, _ := json.Marshal(protocol.ExecResult{Stdout: a.tag + "-sealed:" + p.Command, ExitCode: 0})
			_ = a.send(protocol.Envelope{ID: env.ID, Type: protocol.TypeExecResult, Result: res})
		}
	}
}

// p2809Pongs is how many pongs carrying id this agent has received.
func p2809Pongs(a *p2809Agent, id string) int64 {
	if v, ok := a.pongs.Load(id); ok {
		return v.(*atomic.Int64).Load()
	}
	return 0
}

// p2809WaitPongs waits until at least want pongs with id have arrived.
func p2809WaitPongs(t *testing.T, a *p2809Agent, id string, want int64, window time.Duration) {
	t.Helper()
	deadline := time.Now().Add(window)
	for time.Now().Before(deadline) {
		if p2809Pongs(a, id) >= want {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("pong id %q: got %d, want %d within %v (the local echo alone counts 1; a carried channel answers twice)",
		id, p2809Pongs(a, id), want, window)
}

// p2809SettlePongs lets the socket go quiet, then asserts the EXACT count. The
// upper bound is what makes the assertion able to fail: a socket that is not
// forwarded settles at one pong, not two.
func p2809SettlePongs(t *testing.T, a *p2809Agent, id string, want int64, settle time.Duration) {
	t.Helper()
	time.Sleep(settle)
	if got := p2809Pongs(a, id); got != want {
		t.Fatalf("pong id %q: got %d after settling, want exactly %d", id, got, want)
	}
}

// p2809Rows counts live upstream registry rows for a given id, so a duplicate
// channel is a count and not an impression.
func p2809Rows(srv *Server, id string) int {
	n := 0
	for _, rec := range srv.registry.ListAgents() {
		if rec.AgentID == id && rec.Status == "active" {
			n++
		}
	}
	return n
}

// p2809RowsWithPrefix counts live rows whose id starts with prefix.
func p2809RowsWithPrefix(srv *Server, prefix string) int {
	n := 0
	for _, rec := range srv.registry.ListAgents() {
		if strings.HasPrefix(rec.AgentID, prefix) && rec.Status == "active" {
			n++
		}
	}
	return n
}

// p2809Exec drives the operator API the way the acceptance of record does.
// No testing.T: called from goroutines in the concurrency cell.
func p2809Exec(tsURL, agentID, command string) (int, string, error) {
	body := fmt.Sprintf(`{"command":%q}`, command)
	req, err := http.NewRequest("POST", tsURL+"/api/v1/agents/"+agentID+"/exec", strings.NewReader(body))
	if err != nil {
		return 0, "", err
	}
	req.Header.Set("Authorization", "Bearer test-token")
	req.Header.Set("Content-Type", "application/json")
	resp, err := (&http.Client{Timeout: 10 * time.Second}).Do(req)
	if err != nil {
		return 0, "", err
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, string(b), nil
}

// p2809ForwardPair builds the two-server topology both principal cells use.
func p2809ForwardPair(t *testing.T, name string) (up, down *Server, upTS, downTS *httptest.Server, cleanup func()) {
	t.Helper()
	var upC, downC func()
	up, upTS, upC = p2104Server(t)
	down, downTS, downC = p2104Server(t)
	cleanup = func() { downC(); upC() }

	up.SetE2E("test-token", true)
	down.SetE2E("test-token", true)
	down.SetUplinkForwardTarget(upTS.URL, "test-token")
	down.SetForwarderID("relay-ds")
	down.SetForwardPolicy(name, PolicyRelayAll)
	return up, down, upTS, downTS, cleanup
}

// TestP2805_ForwardedSealedAgentRegistersUpstream is acceptance cell 1: one
// sealed dial, policy relay_all, the agent's own registration frame reaches an
// E2E-active upstream. The pong assertion is the A2 redesign — it needs the
// uplink, and the teardown control proves it does.
func TestP2805_ForwardedSealedAgentRegistersUpstream(t *testing.T) {
	up, down, _, downTS, cleanup := p2809ForwardPair(t, "sealed-a")
	defer cleanup()

	ag := p2809Open(t, downTS, "sealed-a")
	defer ag.conn.Close()

	p2104Wait(t, "forwarded sealed agent live upstream", func() bool {
		return p2206UpstreamHas(up, "relay/relay-ds/sealed-a")
	})
	// Dual registration is unchanged by this unit: the hop still serves the
	// client locally (R5) while the upstream holds the relay row.
	if !p2104RegistryHas(down, "sealed-a") {
		t.Fatalf("forwarded agent has no local row on the forwarding hop")
	}

	// A2: while the hop carries, the agent sees TWO pongs for one ping — the
	// forwarding hop's local echo and the upstream server's answer arriving
	// through dispatch → deliver. One pong is what an unforwarded socket
	// produces, so the count is the assertion, not the presence.
	pingID := "p2809-hop-ping-1"
	if err := ag.send(protocol.Envelope{ID: pingID, Type: protocol.TypePing}); err != nil {
		t.Fatalf("send sealed ping: %v", err)
	}
	p2809WaitPongs(t, ag, pingID, 2, 3*time.Second)
	p2809SettlePongs(t, ag, pingID, 2, 400*time.Millisecond)

	// The control that makes the assertion discriminating: tear the uplink
	// down on the SAME live socket. If the second pong above had come from
	// anything but the uplink, this would still show two.
	if code, body := p2206PostPolicy(t, downTS, "sealed-a", PolicyLocal); code != http.StatusOK {
		t.Fatalf("tear uplink down: HTTP %d %v", code, body)
	}
	ctlID := "p2809-hop-ping-2"
	if err := ag.send(protocol.Envelope{ID: ctlID, Type: protocol.TypePing}); err != nil {
		t.Fatalf("send control ping: %v", err)
	}
	p2809WaitPongs(t, ag, ctlID, 1, 2*time.Second)
	p2809SettlePongs(t, ag, ctlID, 1, 400*time.Millisecond)
	t.Logf("A2 control measurement: pongs for one ping while carried = %d, after uplink teardown = %d",
		p2809Pongs(ag, pingID), p2809Pongs(ag, ctlID))

	if got := ag.plain.Load(); got != 0 {
		t.Fatalf("agent received %d unsealed frames on a sealed channel", got)
	}
}

// TestP2805_ToggledSealedAgentRegistersUpstream is acceptance cell 2: the
// agent registered locally first, then the operator turns forwarding on. The
// rebuilt registration frame must carry the hop's posture.
func TestP2805_ToggledSealedAgentRegistersUpstream(t *testing.T) {
	up, down, _, downTS, cleanup := p2809ForwardPair(t, "sealed-b")
	defer cleanup()

	// This cell is about the toggle, so the arrival must land LOCALLY first.
	down.SetForwardPolicy("sealed-b", PolicyLocal)

	ag := p2809Open(t, downTS, "sealed-b")
	defer ag.conn.Close()
	p2104Wait(t, "local registration", func() bool { return p2104RegistryHas(down, "sealed-b") })

	p2104Wait(t, "upstream row absent before toggle", func() bool {
		return p2809Rows(up, "relay/relay-ds/sealed-b") == 0
	})

	code, body := p2206PostPolicy(t, downTS, "sealed-b", PolicyRelayAll)
	if code != http.StatusOK {
		t.Fatalf("toggle refused: HTTP %d %v", code, body)
	}
	p2104Wait(t, "toggled sealed agent live upstream", func() bool {
		return p2206UpstreamHas(up, "relay/relay-ds/sealed-b")
	})
}

// TestP2805_ThreeSealedDialsThreeUpstreamRows is acceptance cell 3: three
// concurrent sealed dials must yield exactly three live rows and three answered
// pings — no head-of-line break, no duplicate channel.
func TestP2805_ThreeSealedDialsThreeUpstreamRows(t *testing.T) {
	up, down, _, downTS, cleanup := p2809ForwardPair(t, "sealed-c")
	defer cleanup()

	const n = 3
	// Policy is keyed by agent name: tag all three dials before they arrive,
	// or they take the untagged default and never reach the uplink.
	for i := 0; i < n; i++ {
		down.SetForwardPolicy(fmt.Sprintf("sealed-c%d", i), PolicyRelayAll)
	}
	agents := make([]*p2809Agent, n)
	errs := make([]error, n)
	var wg sync.WaitGroup
	for i := 0; i < n; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			agents[i], errs[i] = p2809Dial(downTS.URL, fmt.Sprintf("sealed-c%d", i))
		}(i)
	}
	wg.Wait()
	for i, err := range errs {
		if err != nil {
			t.Fatalf("concurrent sealed dial %d: %v", i, err)
		}
		defer agents[i].conn.Close()
		agents[i].t = t
		go agents[i].readLoop()
	}

	p2104Wait(t, "three upstream rows", func() bool {
		return p2809RowsWithPrefix(up, "relay/relay-ds/sealed-c") == n
	})

	for i := 0; i < n; i++ {
		id := fmt.Sprintf("p2809-triple-ping-%d", i)
		if err := agents[i].send(protocol.Envelope{ID: id, Type: protocol.TypePing}); err != nil {
			t.Fatalf("send ping on dial %d: %v", i, err)
		}
		p2809WaitPongs(t, agents[i], id, 2, 3*time.Second)
	}

	// Exactly n: a duplicate channel would raise this count, and an inactive
	// row would lower it.
	if got := p2809RowsWithPrefix(up, "relay/relay-ds/sealed-c"); got != n {
		t.Fatalf("upstream live rows for sealed-c: got %d, want exactly %d", got, n)
	}
}

// TestP2805_ExecReplyCrossesHopConcurrentlyWithPings is the A1 concurrency
// cell: the arrival deliver closure writes the agent socket while the local
// ping echo writes the same socket. Both must serialise, and an exec issued at
// the UPSTREAM server must return the agent's own stdout through the hop.
func TestP2805_ExecReplyCrossesHopConcurrentlyWithPings(t *testing.T) {
	up, _, upTS, downTS, cleanup := p2809ForwardPair(t, "sealed-x")
	defer cleanup()

	ag := p2809Open(t, downTS, "sealed-x")
	defer ag.conn.Close()
	p2104Wait(t, "sealed-x live upstream", func() bool {
		return p2206UpstreamHas(up, "relay/relay-ds/sealed-x")
	})

	const n = 20
	var wg sync.WaitGroup
	var pingErrs, execErrs int32
	for i := 0; i < n; i++ {
		wg.Add(2)
		go func(i int) {
			defer wg.Done()
			if err := ag.send(protocol.Envelope{ID: fmt.Sprintf("p2809-race-ping-%d", i), Type: protocol.TypePing}); err != nil {
				atomic.AddInt32(&pingErrs, 1)
			}
		}(i)
		go func(i int) {
			defer wg.Done()
			cmd := fmt.Sprintf("race-%d", i)
			status, body, err := p2809Exec(upTS.URL, "sealed-x", cmd)
			if err != nil || status != http.StatusOK || !strings.Contains(body, "sealed-x-sealed:"+cmd) {
				atomic.AddInt32(&execErrs, 1)
				t.Logf("exec %s: status=%d err=%v body=%s", cmd, status, err, body)
			}
		}(i)
	}
	wg.Wait()

	if pingErrs != 0 {
		t.Fatalf("%d of %d concurrent sealed pings failed to write", pingErrs, n)
	}
	if execErrs != 0 {
		t.Fatalf("%d of %d execs through the hop did not return the agent's stdout", execErrs, n)
	}
	if got := ag.execs.Load(); got != int64(n) {
		t.Fatalf("hop delivered %d exec requests to the agent, want %d", got, n)
	}
	for i := 0; i < n; i++ {
		p2809WaitPongs(t, ag, fmt.Sprintf("p2809-race-ping-%d", i), 2, 3*time.Second)
	}
	if got := ag.plain.Load(); got != 0 {
		t.Fatalf("agent received %d unsealed frames under an active posture", got)
	}
}

// TestP2805_FirstFrameDecryptFailureIsRefused is the phase-4 (A6) cell: a
// channel whose FIRST frame cannot be decrypted under an active posture is
// answered with the typed E2E_KEY_REQUIRED refusal on its own channel id,
// instead of being dropped in silence and read as an idle link.
func TestP2805_FirstFrameDecryptFailureIsRefused(t *testing.T) {
	srv, ts, cleanup := p2104Server(t)
	defer cleanup()
	srv.SetE2E("test-token", true)

	const magic = "K"
	const chanID = 5
	relayConn := p2104RelayRegistration(t, ts, magic[0], map[string]interface{}{
		"type": "relay_register", "relay_id": "relay-key", "token": "test-token",
	})
	defer relayConn.Close()

	open, _ := json.Marshal(map[string]interface{}{"type": "channel_open", "channel_id": chanID, "relay_id": "relay-key"})
	if err := relayConn.WriteMessage(websocket.BinaryMessage, p2104Frame(magic[0], 0, open)); err != nil {
		t.Fatalf("channel_open: %v", err)
	}
	// A plaintext agent_info under an active posture: the exact shape a
	// mismatched key or a downgraded peer produces.
	if err := relayConn.WriteMessage(websocket.BinaryMessage,
		p2104Frame(magic[0], chanID, []byte(`{"id":"plain","type":"agent_info"}`))); err != nil {
		t.Fatalf("write plaintext first frame: %v", err)
	}

	ctrl := p2104ReadControl(t, relayConn)
	if got, _ := ctrl["code"].(string); got != "E2E_KEY_REQUIRED" {
		t.Fatalf("refusal code: got %v, want E2E_KEY_REQUIRED (frame %v)", ctrl["code"], ctrl)
	}
	if got, _ := ctrl["channel_id"].(float64); uint32(got) != chanID {
		t.Fatalf("refusal targeted channel %v, want %d", ctrl["channel_id"], chanID)
	}
	if !p2104RegistryHas(srv, "relay/relay-key/plain") {
		return // the point: nothing was registered
	}
	t.Fatalf("a channel whose first frame failed to decrypt was registered anyway")
}

// TestP2805_RelayHopForwardedAgentRegistersUpstream is acceptance cell 4 — site
// (c). A relayed channel arrives at a forwarder under relay_all; the frame that
// leaves for the next hop must be the agent's SEALED payload, not the plaintext
// the forwarder decrypted for its own parsing.
func TestP2805_RelayHopForwardedAgentRegistersUpstream(t *testing.T) {
	up, fwd, _, fwdTS, cleanup := p2809ForwardPair(t, "sealed-r")
	defer cleanup()
	fwd.SetForwarderID("relay-mid")

	const magic = "R"
	const chanID = 11

	// The relay client stand-in: registers, opens one channel, sends the
	// agent's sealed hello as that channel's first frame.
	relayConn := p2104RelayRegistration(t, fwdTS, magic[0], map[string]interface{}{
		"type": "relay_register", "relay_id": "relay-r", "token": "test-token",
	})
	defer relayConn.Close()
	open, _ := json.Marshal(map[string]interface{}{"type": "channel_open", "channel_id": chanID, "relay_id": "relay-r"})
	if err := relayConn.WriteMessage(websocket.BinaryMessage, p2104Frame(magic[0], 0, open)); err != nil {
		t.Fatalf("channel_open: %v", err)
	}
	relayMgr := crypto.NewManager("test-token", true)
	regRes, _ := json.Marshal(protocol.AgentInfo{Name: "sealed-r", Version: "v-test", OS: "linux", Arch: "amd64"})
	regEnv, _ := json.Marshal(protocol.Envelope{ID: "p2809-relay-reg", Type: "agent_info", Result: regRes})
	sealedReg, err := relayMgr.Encrypt(regEnv)
	if err != nil {
		t.Fatalf("seal relayed hello: %v", err)
	}
	if err := relayConn.WriteMessage(websocket.BinaryMessage, p2104Frame(magic[0], chanID, sealedReg)); err != nil {
		t.Fatalf("write relayed hello: %v", err)
	}

	// Count pongs seen by the relay client (the agent's stand-in) and answer
	// nothing: on a re-forwarded channel the frames leave through the sink.
	var pongCount int32
	go func() {
		for {
			_, data, rerr := relayConn.ReadMessage()
			if rerr != nil {
				return
			}
			_, ch, payload, perr := parseRelayFrame(data)
			if perr != nil || ch != chanID {
				continue
			}
			plain, derr := relayMgr.Decrypt(payload)
			if derr != nil {
				continue
			}
			var env protocol.Envelope
			if json.Unmarshal(plain, &env) != nil {
				continue
			}
			if env.Type == protocol.TypePong && env.ID == "p2809-relay-ping" {
				atomic.AddInt32(&pongCount, 1)
			}
		}
	}()

	// THE assertion for site (c): the second hop's upstream registers the
	// agent. Pre-(c), the forwarder handed plaintext to forwardArrival and this
	// upstream dropped the hello, exactly as OVH dropped radxa's.
	p2104Wait(t, "two-hop relayed agent live at upstream", func() bool {
		return p2206UpstreamHas(up, "relay/relay-mid/sealed-r")
	})

	// And the channel still carries: one sealed ping, answered upstream.
	pingEnv, _ := json.Marshal(protocol.Envelope{ID: "p2809-relay-ping", Type: protocol.TypePing})
	sealedPing, err := relayMgr.Encrypt(pingEnv)
	if err != nil {
		t.Fatalf("seal relayed ping: %v", err)
	}
	if err := relayConn.WriteMessage(websocket.BinaryMessage, p2104Frame(magic[0], chanID, sealedPing)); err != nil {
		t.Fatalf("write relayed ping: %v", err)
	}
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) && atomic.LoadInt32(&pongCount) == 0 {
		time.Sleep(10 * time.Millisecond)
	}
	if got := atomic.LoadInt32(&pongCount); got == 0 {
		t.Fatalf("no pong returned through the two-hop chain")
	}
}
