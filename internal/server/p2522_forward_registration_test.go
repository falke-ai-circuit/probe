package server

// P25-22 — a forwarded agent must never depend on frame ORDER to register.
//
// The measured defect: the forwarder opened a channel with no identity, and the
// receiving server only learned the agent from a first data frame whose Result
// was non-nil. Any channel whose first payload was not that envelope (a ping, a
// pong) stayed agentID=="" forever and logged "expected agent info, got
// type=..." on every frame.
//
// The fix under test: identity is stated ON THE WIRE (channel_open carries
// "agent_info", the field ControlMessage has always had), the receiver consumes
// it, and the first-frame convention survives untouched for producers that send
// it that way.
//
// Test map:
//
//	TestP2522_ForwarderOpenCarriesAgentInfo    send side: the field is on the wire
//	TestP2522_ChannelOpenIdentityRegisters     receive side: open identity registers
//	TestP2522_FirstFrameOnlyStillRegisters     non-regression: old convention works
//	TestP2522_DuplicateAgentInfoIdempotent     identity in both places is a no-op
//	TestP2522_ForwardedAgentRegistersUpstream  two servers: the agent lands at A
//	TestP2522_ReregisteredChannelRecovers      D-4: re-open with a cached first frame

import (
	"bytes"
	"encoding/json"
	"log"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/falke-ai-circuit/probe/internal/protocol"
	"github.com/gorilla/websocket"
)

// p2522CaptureLog redirects the package log for the duration of one test and
// returns the buffer plus a reader that is safe against the server's goroutines.
func p2522CaptureLog(t *testing.T) (*bytes.Buffer, func() string) {
	t.Helper()
	var mu sync.Mutex
	buf := &bytes.Buffer{}
	prev := log.Writer()
	log.SetOutput(p2522LockedWriter{mu: &mu, w: buf})
	t.Cleanup(func() { log.SetOutput(prev) })
	return buf, func() string {
		mu.Lock()
		defer mu.Unlock()
		return buf.String()
	}
}

// p2522LockedWriter serializes the server's concurrent log writes into one
// buffer (the same guard p2520's test does without).
type p2522LockedWriter struct {
	mu *sync.Mutex
	w  *bytes.Buffer
}

func (l p2522LockedWriter) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.w.Write(p)
}

// p2522OpenWithIdentity sends channel_open carrying the agent's AgentInfo — the
// frame this unit puts on the wire.
func p2522OpenWithIdentity(t *testing.T, conn *websocket.Conn, relayID string, chanID uint32, name string) {
	t.Helper()
	info, _ := json.Marshal(protocol.AgentInfo{
		Name: name, Version: "1.0.0", OS: "linux", Arch: "amd64", Mode: "outbound",
	})
	open, _ := json.Marshal(map[string]interface{}{
		"type": "channel_open", "channel_id": chanID, "relay_id": relayID,
		"agent_info": json.RawMessage(info),
	})
	p2702rSend(t, conn, 0, open)
}

// p2522AgentInfoFrame builds the plaintext agent_info envelope a producer sends
// as its first data frame (the old convention).
func p2522AgentInfoFrame(t *testing.T, name string) []byte {
	t.Helper()
	info, _ := json.Marshal(protocol.AgentInfo{Name: name, Version: "1.0.0", OS: "linux", Arch: "amd64"})
	env, _ := json.Marshal(protocol.Envelope{ID: "reg-1", Type: "agent_info", Result: info})
	return env
}

// p2522PingFrame is the frame that used to strand a channel: a heartbeat that
// is not an AgentInfo envelope.
func p2522PingFrame(t *testing.T, id string) []byte {
	t.Helper()
	env, _ := json.Marshal(protocol.Envelope{ID: id, Type: protocol.TypePing})
	return env
}

// p2522AwaitChannelFrame reads until one data frame arrives on wantChan.
func p2522AwaitChannelFrame(t *testing.T, conn *websocket.Conn, wantChan uint32) map[string]interface{} {
	t.Helper()
	deadline := time.Now().Add(3 * time.Second)
	_ = conn.SetReadDeadline(deadline)
	defer conn.SetReadDeadline(time.Time{})
	for {
		_, data, err := conn.ReadMessage()
		if err != nil {
			t.Fatalf("no frame on channel %d before the deadline: %v", wantChan, err)
		}
		_, chanID, payload, perr := parseRelayFrame(data)
		if perr != nil || chanID != wantChan {
			continue
		}
		var body map[string]interface{}
		if json.Unmarshal(payload, &body) != nil {
			continue
		}
		return body
	}
}

// TestP2522_ForwarderOpenCarriesAgentInfo — the SEND side. A fake upstream
// records the channel_open the forwarder writes; the agent's own AgentInfo
// envelope must be in it, byte-for-byte the envelope that follows as the first
// data frame. Without this field the upstream can only guess from ordering.
func TestP2522_ForwarderOpenCarriesAgentInfo(t *testing.T) {
	type captured struct {
		open  map[string]json.RawMessage
		first []byte
		ch    uint32
	}
	got := make(chan captured, 1)

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		up := &websocket.Upgrader{CheckOrigin: func(*http.Request) bool { return true }}
		conn, err := up.Upgrade(w, r, nil)
		if err != nil {
			return
		}
		defer conn.Close()
		// Answer the registration with peer_hello — exactly one answer.
		hello, _ := json.Marshal(map[string]interface{}{"type": "peer_hello"})
		frame := make([]byte, 5+len(hello))
		frame[0] = 0x01
		copy(frame[5:], hello)
		var nextChan uint32
		for {
			_, data, err := conn.ReadMessage()
			if err != nil {
				return
			}
			_, chanID, payload, perr := parseRelayFrame(data)
			if perr != nil {
				continue
			}
			if chanID == 0 {
				var body map[string]json.RawMessage
				if json.Unmarshal(payload, &body) != nil {
					continue
				}
				var typ string
				json.Unmarshal(body["type"], &typ)
				switch typ {
				case "relay_register":
					conn.WriteMessage(websocket.BinaryMessage, frame)
				case "channel_open":
					var id uint32
					json.Unmarshal(body["channel_id"], &id)
					nextChan = id
					got <- captured{open: body, ch: id}
				}
				continue
			}
			if chanID == nextChan {
				c := <-got
				c.first = append([]byte(nil), payload...)
				select {
				case got <- c:
				default:
				}
			}
		}
	}))
	defer srv.Close()

	f := NewUplinkForwarder(srv.URL, "test-token", "p2522-hop")
	first := p2522AgentInfoFrame(t, "p2522-forwarded")
	link, err := f.ForwardAgent(ForwardRegistration{AgentID: "p2522-forwarded", Chain: Chain{}}, first)
	if err != nil {
		t.Fatalf("ForwardAgent: %v", err)
	}
	defer link.Close()

	select {
	case c := <-got:
		raw, ok := c.open["agent_info"]
		if !ok || len(raw) == 0 {
			t.Fatalf("channel_open carries no agent_info — identity is still order-dependent: %v", c.open)
		}
		// The field carries the agent's ENVELOPE (the frame the forwarder
		// already holds), so the AgentInfo is its Result.
		var env protocol.Envelope
		if err := json.Unmarshal(raw, &env); err != nil {
			t.Fatalf("agent_info is not the agent's envelope: %v (%s)", err, raw)
		}
		if env.Type != "agent_info" || env.Result == nil {
			t.Fatalf("agent_info is not an agent_info envelope: %+v", env)
		}
		var info protocol.AgentInfo
		if err := json.Unmarshal(env.Result, &info); err != nil {
			t.Fatalf("envelope Result is not an AgentInfo: %v (%s)", err, env.Result)
		}
		if info.Name != "p2522-forwarded" {
			t.Fatalf("agent_info names %q, want p2522-forwarded", info.Name)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("the upstream never saw a channel_open")
	}
}

// TestP2522_ChannelOpenIdentityRegisters — the RECEIVE side. A channel_open
// that carries agent_info registers the agent immediately; the frames after it
// are ordinary traffic, including a ping that is not an AgentInfo envelope. The
// zombie line must not appear at all.
func TestP2522_ChannelOpenIdentityRegisters(t *testing.T) {
	srv, wsURL := p2520StartE2EOffWSServer(t)
	_, logs := p2522CaptureLog(t)

	conn := p2702rDialRelay(t, wsURL)
	p2702rRegisterRelay(t, srv, conn, "p2522-relay")
	p2522OpenWithIdentity(t, conn, "p2522-relay", 21, "p2522-identified")

	agentID := "relay/p2522-relay/p2522-identified"
	deadline := time.Now().Add(3 * time.Second)
	for !registered(srv, agentID) {
		if time.Now().After(deadline) {
			t.Fatalf("channel_open identity never registered the agent; log tail: %s", p2522Tail(logs(), 1200))
		}
		time.Sleep(20 * time.Millisecond)
	}

	// A heartbeat is not an AgentInfo envelope — it used to be the frame that
	// stranded the channel. It must be processed, and answered with a pong.
	p2702rSend(t, conn, 21, p2522PingFrame(t, "p2522-ping-1"))
	body := p2522AwaitChannelFrame(t, conn, 21)
	if body["type"] != protocol.TypePong {
		t.Fatalf("ping on an identified channel was not answered with a pong: %v", body)
	}

	if strings.Contains(logs(), "expected agent info, got type=") {
		t.Fatalf("the zombie line still fires on an identified channel: %s", p2522Tail(logs(), 1200))
	}
	// The row is ACTIVE, not merely present.
	for _, rec := range srv.registry.ListAgents() {
		if rec.AgentID == agentID && rec.Status != "active" {
			t.Fatalf("agent row exists but status=%q, want active", rec.Status)
		}
	}
}

// TestP2522_FirstFrameOnlyStillRegisters — the NON-REGRESSION cell. A producer
// that sends channel_open with NO agent_info and then the envelope as its first
// data frame — the old convention, which third-party relays speak — must still
// register. This is the shape that must not be broken by making identity
// explicit.
func TestP2522_FirstFrameOnlyStillRegisters(t *testing.T) {
	srv, wsURL := p2520StartE2EOffWSServer(t)
	_, logs := p2522CaptureLog(t)

	conn := p2702rDialRelay(t, wsURL)
	p2702rRegisterRelay(t, srv, conn, "p2522-legacy-relay")
	// p2702rOpenChannel sends channel_open with no identity at all.
	p2702rOpenChannel(t, srv, conn, "p2522-legacy-relay", 22)
	p2702rSend(t, conn, 22, p2522AgentInfoFrame(t, "p2522-legacy"))

	agentID := "relay/p2522-legacy-relay/p2522-legacy"
	deadline := time.Now().Add(3 * time.Second)
	for !registered(srv, agentID) {
		if time.Now().After(deadline) {
			t.Fatalf("first-frame-only producer stopped registering; log tail: %s", p2522Tail(logs(), 1200))
		}
		time.Sleep(20 * time.Millisecond)
	}

	// Ordinary traffic still flows on the channel after the fallback registers.
	p2702rSend(t, conn, 22, p2522PingFrame(t, "p2522-ping-2"))
	body := p2522AwaitChannelFrame(t, conn, 22)
	if body["type"] != protocol.TypePong {
		t.Fatalf("ping after first-frame registration was not answered: %v", body)
	}
}

// TestP2522_DuplicateAgentInfoIdempotent — identity in BOTH places. The
// channel_open registers; the identical envelope arriving as the first data
// frame must be a no-op, not a second registration under an unprefixed id and
// not an error.
func TestP2522_DuplicateAgentInfoIdempotent(t *testing.T) {
	srv, wsURL := p2520StartE2EOffWSServer(t)
	_, logs := p2522CaptureLog(t)

	conn := p2702rDialRelay(t, wsURL)
	p2702rRegisterRelay(t, srv, conn, "p2522-dup-relay")
	p2522OpenWithIdentity(t, conn, "p2522-dup-relay", 23, "p2522-dup")

	agentID := "relay/p2522-dup-relay/p2522-dup"
	deadline := time.Now().Add(3 * time.Second)
	for !registered(srv, agentID) {
		if time.Now().After(deadline) {
			t.Fatalf("channel_open identity never registered; %s", p2522Tail(logs(), 1200))
		}
		time.Sleep(20 * time.Millisecond)
	}

	// The same envelope the open carried, now as the first data frame.
	p2702rSend(t, conn, 23, p2522AgentInfoFrame(t, "p2522-dup"))

	// Prove idempotence positively: a ping must still be answered on the same
	// channel (the channel stayed live through the duplicate), and no second
	// row was minted under the agent's bare name.
	p2702rSend(t, conn, 23, p2522PingFrame(t, "p2522-ping-3"))
	if body := p2522AwaitChannelFrame(t, conn, 23); body["type"] != protocol.TypePong {
		t.Fatalf("channel stopped answering after a duplicated agent_info: %v", body)
	}
	for _, rec := range srv.registry.ListAgents() {
		if rec.AgentID == "p2522-dup" {
			t.Fatalf("duplicate agent_info minted an unprefixed second row: %q", rec.AgentID)
		}
	}
	if strings.Contains(logs(), "expected agent info, got type=") {
		t.Fatalf("duplicate identity produced the zombie line: %s", p2522Tail(logs(), 1200))
	}
}

// TestP2522_ForwardedAgentRegistersUpstream — D-1 in-package. Two real servers
// on loopback: B forwards to A under relay_all. The agent must appear at A as an
// ACTIVE registry row, and A must never log the zombie line for it.
func TestP2522_ForwardedAgentRegistersUpstream(t *testing.T) {
	up, upTS, upCleanup := p2104Server(t)
	defer upCleanup()
	down, downTS, downCleanup := p2104Server(t)
	defer downCleanup()
	_, logs := p2522CaptureLog(t)

	down.SetUplinkForwardTarget(upTS.URL, "test-token")
	down.SetForwarderID("relay-p2522")
	if code, _ := p2206PostPolicy(t, downTS, "p2522-fwd", PolicyRelayAll); code != http.StatusOK {
		t.Fatalf("relay_all setter refused: HTTP %d", code)
	}

	conn := p2104DialAgent(t, downTS, "p2522-fwd")
	defer conn.Close()

	upstreamID := "relay/relay-p2522/p2522-fwd"
	p2104Wait(t, "forwarded agent active upstream", func() bool { return p2206UpstreamHas(up, upstreamID) })
	if strings.Contains(logs(), "expected agent info, got type=") {
		t.Fatalf("the zombie line fired while a forwarded agent registered: %s", p2522Tail(logs(), 1500))
	}
}

// TestP2522_ReregisteredChannelRecovers — D-4. A channel re-opened with the
// cached first frame (the relay's reregisterChannels path) reaches a registered
// state without a live agent: the open carries no identity, the replayed
// envelope supplies it. The recoverable half of the zombie.
func TestP2522_ReregisteredChannelRecovers(t *testing.T) {
	srv, wsURL := p2520StartE2EOffWSServer(t)
	_, logs := p2522CaptureLog(t)

	conn := p2702rDialRelay(t, wsURL)
	p2702rRegisterRelay(t, srv, conn, "p2522-re-relay")

	// The shape reregisterChannels emits: a bare channel_open, then the cached
	// first frame.
	p2702rOpenChannel(t, srv, conn, "p2522-re-relay", 24)
	p2702rSend(t, conn, 24, p2522AgentInfoFrame(t, "p2522-recovered"))

	agentID := "relay/p2522-re-relay/p2522-recovered"
	deadline := time.Now().Add(3 * time.Second)
	for !registered(srv, agentID) {
		if time.Now().After(deadline) {
			t.Fatalf("re-registered channel never recovered a registration; %s", p2522Tail(logs(), 1200))
		}
		time.Sleep(20 * time.Millisecond)
	}
}

// p2522Tail returns the last n bytes of a log for a failure message.
func p2522Tail(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return "..." + s[len(s)-n:]
}
