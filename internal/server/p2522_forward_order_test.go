package server

// P25-22 LOCAL leg — the ORDER question, proved on two in-process servers.
//
// The production line this unit exists to explain is
//
//	[server] relay fwd-server-ef74848b2617 channel 1: expected agent info, got type=ping
//
// emitted by the receiving server when the FIRST payload on a forwarded channel
// is not an agent_info envelope. Two ways create a forward link, and each is
// asked the same question here:
//
//	T-1 arrival-time forward   forward policy set BEFORE the client connects
//	T-2 policy-toggle          connected under `local`, a live ping stream in
//	                           flight, THEN the forward policy opens
//
// Both are driven over real WebSockets against real servers, and the evidence is
// the BYTES THE UPSTREAM RECEIVED (a recording net.Listener under the upstream's
// httptest server), not a log absence:
//
//	W-1  the first data payload on the forwarded channel unmarshals to an
//	     agent_info envelope — the order the unit asks about, pinned directly
//	W-2  the channel_open that opens the channel STATES that identity in its
//	     agent_info field — the property that makes W-1 non-load-bearing, i.e.
//	     that registration no longer depends on frame order at all
//
// W-1 is what the brief asks for. W-2 is the assertion with a red side at the
// pinned base (e2bc9fc): there the forwarder opened a bare channel and the
// upstream learned the agent only from the first data frame, so any producer
// whose first payload was a ping (a heartbeat, a re-open with no cached hello)
// left the channel unregistered forever and logged the line above on every
// frame. See P25-22_FORWARD_ORDER.md for the measured runs.
//
// Everything is loopback; no host-level or live-chain claim is made here.

import (
	"bytes"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"log"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/falke-ai-circuit/probe/internal/protocol"
	"github.com/gorilla/websocket"
)

// p2522ordConn records every byte the server side READS from one connection.
// Reads are what the peer sent, so the buffer is the upstream's inbound wire.
type p2522ordConn struct {
	net.Conn
	mu  sync.Mutex
	buf bytes.Buffer
}

func (c *p2522ordConn) Read(p []byte) (int, error) {
	n, err := c.Conn.Read(p)
	if n > 0 {
		c.mu.Lock()
		c.buf.Write(p[:n])
		c.mu.Unlock()
	}
	return n, err
}

func (c *p2522ordConn) snapshot() []byte {
	c.mu.Lock()
	defer c.mu.Unlock()
	return append([]byte(nil), c.buf.Bytes()...)
}

// p2522ordListener wraps a listener so every accepted connection is recorded.
type p2522ordListener struct {
	net.Listener
	mu    sync.Mutex
	conns []*p2522ordConn
}

func (l *p2522ordListener) Accept() (net.Conn, error) {
	c, err := l.Listener.Accept()
	if err != nil {
		return nil, err
	}
	rc := &p2522ordConn{Conn: c}
	l.mu.Lock()
	l.conns = append(l.conns, rc)
	l.mu.Unlock()
	return rc, nil
}

// bytesReceived is every byte the upstream has read from its peers so far.
func (l *p2522ordListener) bytesReceived() []byte {
	l.mu.Lock()
	conns := append([]*p2522ordConn(nil), l.conns...)
	l.mu.Unlock()
	var out []byte
	for _, c := range conns {
		out = append(out, c.snapshot()...)
	}
	return out
}

// p2522ordUpstream starts a real server whose accepted connections are recorded.
func p2522ordUpstream(t *testing.T) (*Server, *httptest.Server, *p2522ordListener, func()) {
	t.Helper()
	srv, cleanup := newV1TestServer(t)
	ts := httptest.NewUnstartedServer(srv.mux)
	rec := &p2522ordListener{Listener: ts.Listener}
	ts.Listener = rec
	ts.Start()
	return srv, ts, rec, func() {
		ts.Close()
		cleanup()
	}
}

// p2522ordCaptureLog redirects the package log for one test, exactly as
// p2520_posture_mismatch_test.go does, but through a mutex-guarded writer: the
// servers log from several goroutines while the test reads.
func p2522ordCaptureLog(t *testing.T) func() string {
	t.Helper()
	var mu sync.Mutex
	buf := &bytes.Buffer{}
	prev := log.Writer()
	log.SetOutput(p2522ordWriter{mu: &mu, w: buf})
	t.Cleanup(func() { log.SetOutput(prev) })
	return func() string {
		mu.Lock()
		defer mu.Unlock()
		return buf.String()
	}
}

type p2522ordWriter struct {
	mu *sync.Mutex
	w  *bytes.Buffer
}

func (l p2522ordWriter) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.w.Write(p)
}

// p2522ordWSFrame is one complete WebSocket data message recovered from a raw
// byte stream read off a socket.
type p2522ordWSFrame struct {
	opcode  byte
	payload []byte
}

// p2522ordHeaderHeads are the first tokens an HTTP/1.x message head can begin
// with. A recorded peer connection opens with that peer's upgrade REQUEST — the
// first bytes an upstream ever reads on a WebSocket connection — and
// bytesReceived concatenates every accepted connection, so a head can appear
// again mid-stream. Neither is a WebSocket frame and both must be stepped over.
var p2522ordHeaderHeads = [][]byte{
	[]byte("GET "), []byte("POST "), []byte("PUT "), []byte("HEAD "),
	[]byte("DELETE "), []byte("OPTIONS "), []byte("HTTP/1.0 "), []byte("HTTP/1.1 "),
}

// p2522ordSkipHead reports the offset just past the "\r\n\r\n" that terminates
// the HTTP head starting at i. skip says raw[i:] began such a head; incomplete
// says a head started but its terminator has not been read yet (the peer is
// still writing), which the caller must treat as a truncated tail.
func p2522ordSkipHead(raw []byte, i int) (next int, skip, incomplete bool) {
	rest := raw[i:]
	head := false
	for _, h := range p2522ordHeaderHeads {
		if bytes.HasPrefix(rest, h) {
			head = true
			break
		}
		if len(rest) < len(h) && bytes.HasPrefix(h, rest) {
			return i, false, true
		}
	}
	if !head {
		return i, false, false
	}
	end := bytes.Index(rest, []byte("\r\n\r\n"))
	if end < 0 {
		return i, false, true
	}
	return i + end + 4, true, false
}

// p2522ordWalkWS parses a raw server-inbound byte stream into complete WebSocket
// messages. Client-to-server frames are masked, so the mask is applied. A
// truncated tail (the peer is still writing) is returned as rest>0 rather than
// treated as corruption. Any HTTP upgrade head on the stream — the handshake the
// recorder captures before the frames — is skipped, never parsed as a frame.
func p2522ordWalkWS(raw []byte) (frames []p2522ordWSFrame, rest int) {
	i := 0
	var frag []byte
	var fragOp byte
	for {
		if i+2 > len(raw) {
			return frames, len(raw) - i
		}
		if next, skip, incomplete := p2522ordSkipHead(raw, i); incomplete {
			return frames, len(raw) - i
		} else if skip {
			i = next
			continue
		}
		b0, b1 := raw[i], raw[i+1]
		fin := b0&0x80 != 0
		opcode := b0 & 0x0f
		masked := b1&0x80 != 0
		length := int(b1 & 0x7f)
		j := i + 2
		switch length {
		case 126:
			if j+2 > len(raw) {
				return frames, len(raw) - i
			}
			length = int(binary.BigEndian.Uint16(raw[j : j+2]))
			j += 2
		case 127:
			if j+8 > len(raw) {
				return frames, len(raw) - i
			}
			length = int(binary.BigEndian.Uint64(raw[j : j+8]))
			j += 8
		}
		var mask [4]byte
		if masked {
			if j+4 > len(raw) {
				return frames, len(raw) - i
			}
			copy(mask[:], raw[j:j+4])
			j += 4
		}
		if j+length > len(raw) {
			return frames, len(raw) - i
		}
		payload := append([]byte(nil), raw[j:j+length]...)
		if masked {
			for k := range payload {
				payload[k] ^= mask[k%4]
			}
		}
		i = j + length

		switch opcode {
		case 0x0: // continuation
			if fragOp == 0 {
				fragOp = 0x2
			}
			frag = append(frag, payload...)
			if fin {
				frames = append(frames, p2522ordWSFrame{opcode: fragOp, payload: frag})
				frag, fragOp = nil, 0
			}
		case 0x1, 0x2: // text, binary
			if !fin {
				fragOp = opcode
				frag = payload
				continue
			}
			frames = append(frames, p2522ordWSFrame{opcode: opcode, payload: payload})
		default: // ping/pong/close carry no relay payload
		}
	}
}

// p2522ordChannelWire extracts, from the bytes the upstream received, the
// channel_open control that opened the first forwarded channel and every data
// payload that followed on it — in the order the upstream read them.
func p2522ordChannelWire(t *testing.T, raw []byte) (chanID uint32, open map[string]json.RawMessage, payloads [][]byte) {
	t.Helper()
	var found bool
	for _, d := range p2522ordDataFrames(raw) {
		if d.ch == 0 {
			var ctrl map[string]json.RawMessage
			if json.Unmarshal(d.body, &ctrl) != nil {
				continue
			}
			var typ string
			_ = json.Unmarshal(ctrl["type"], &typ)
			if typ != "channel_open" {
				continue
			}
			var id float64
			_ = json.Unmarshal(ctrl["channel_id"], &id)
			if !found && uint32(id) != 0 {
				found = true
				chanID = uint32(id)
				open = ctrl
			}
			continue
		}
		if found && d.ch == chanID {
			payloads = append(payloads, d.body)
		}
	}
	if !found {
		t.Fatalf("the upstream never received a channel_open: %q", string(raw))
	}
	return chanID, open, payloads
}

// p2522ordEnvelopeType returns the protocol envelope type of a data payload.
func p2522ordEnvelopeType(t *testing.T, payload []byte) string {
	t.Helper()
	var env protocol.Envelope
	if err := json.Unmarshal(payload, &env); err != nil {
		t.Fatalf("payload on the forwarded channel is not a protocol envelope: %v (%q)", err, string(payload))
	}
	return env.Type
}

// p2522ordDataFrame is one relay data frame the upstream read: the channel it
// names (0 = control) and its JSON body.
type p2522ordDataFrame struct {
	ch   uint32
	body []byte
}

// p2522ordDataFrames walks raw ONCE and yields the relay data frames in wire
// order. The extractor, the non-vacuity probe and the failure summary all read
// the stream through this, so the three cannot disagree about what arrived.
func p2522ordDataFrames(raw []byte) []p2522ordDataFrame {
	frames, _ := p2522ordWalkWS(raw)
	var out []p2522ordDataFrame
	for _, f := range frames {
		if f.opcode != 0x1 && f.opcode != 0x2 {
			continue
		}
		_, ch, body, err := parseRelayFrame(f.payload)
		if err != nil {
			continue
		}
		out = append(out, p2522ordDataFrame{ch: ch, body: body})
	}
	return out
}

// p2522ordOpenChannel returns the channel id the first channel_open created.
func p2522ordOpenChannel(frames []p2522ordDataFrame) (uint32, bool) {
	for _, d := range frames {
		if d.ch != 0 {
			continue
		}
		var ctrl struct {
			Type      string `json:"type"`
			ChannelID uint32 `json:"channel_id"`
		}
		if json.Unmarshal(d.body, &ctrl) == nil && ctrl.Type == "channel_open" && ctrl.ChannelID != 0 {
			return ctrl.ChannelID, true
		}
	}
	return 0, false
}

// p2522ordWireHasForwardedPing reports whether raw already shows at least one
// data payload after the channel_open from the channel that open created — the
// non-vacuity signal for the competing-heartbeat test, read without asserting.
func p2522ordWireHasForwardedPing(raw []byte) bool {
	frames := p2522ordDataFrames(raw)
	chanID, found := p2522ordOpenChannel(frames)
	if !found {
		return false
	}
	for _, d := range frames {
		if d.ch != chanID {
			continue
		}
		var env protocol.Envelope
		if json.Unmarshal(d.body, &env) == nil && env.Type == protocol.TypePing {
			return true
		}
	}
	return false
}

// p2522ordAwaitForwardedPing waits, bounded, for a heartbeat to reach the
// forwarded channel and returns the wire snapshot it was seen in. The forward
// path is asynchronous, so a snapshot taken before the relay pushes the queued
// frames is incomplete, not evidence of absence; on deadline it returns whatever
// the wire holds and lets the caller's assertion name the truth.
func p2522ordAwaitForwardedPing(t *testing.T, wire *p2522ordListener, within time.Duration) []byte {
	t.Helper()
	deadline := time.Now().Add(within)
	for {
		raw := wire.bytesReceived()
		if p2522ordWireHasForwardedPing(raw) || !time.Now().Before(deadline) {
			return raw
		}
		time.Sleep(5 * time.Millisecond)
	}
}

// p2522ordWireSummary renders every channel on the wire with the envelope types
// seen on it, in order. The non-vacuity guard is per-channel, so a failure has
// to show whether the traffic it wanted went to a DIFFERENT channel — a second
// open after a re-forward, say — rather than never arriving at all.
func p2522ordWireSummary(raw []byte) string {
	type chInfo struct {
		ctrl  bool
		types []string
	}
	var order []uint32
	seen := map[uint32]*chInfo{}
	get := func(ch uint32) *chInfo {
		if seen[ch] == nil {
			seen[ch] = &chInfo{}
			order = append(order, ch)
		}
		return seen[ch]
	}
	for _, d := range p2522ordDataFrames(raw) {
		if d.ch == 0 {
			var ctrl struct {
				Type      string `json:"type"`
				ChannelID uint32 `json:"channel_id"`
			}
			if json.Unmarshal(d.body, &ctrl) == nil && ctrl.Type == "channel_open" {
				get(ctrl.ChannelID).ctrl = true
			}
			continue
		}
		var env protocol.Envelope
		typ := "<unparseable>"
		if json.Unmarshal(d.body, &env) == nil {
			typ = env.Type
		}
		c := get(d.ch)
		c.types = append(c.types, typ)
	}
	var b strings.Builder
	for i, ch := range order {
		if i > 0 {
			b.WriteString("; ")
		}
		c := seen[ch]
		fmt.Fprintf(&b, "ch%d(open=%v)=%v", ch, c.ctrl, c.types)
	}
	return b.String()
}

// p2522ordAssertWireOrder is W-1 + W-2 plus the zombie-log absence: the two
// assertions the unit exists to make, applied to whatever the upstream read.
func p2522ordAssertWireOrder(t *testing.T, raw []byte, wantAgent string, logs func() string) {
	t.Helper()
	chanID, open, payloads := p2522ordChannelWire(t, raw)

	if len(payloads) == 0 {
		t.Fatalf("channel %d: the upstream received the open but no data payload", chanID)
	}

	// W-1 — the order the unit asks about, read off the wire.
	firstType := p2522ordEnvelopeType(t, payloads[0])
	if firstType != "agent_info" {
		t.Fatalf("channel %d: first data payload upstream received was type=%q, want agent_info (order violated; payloads=%v)",
			chanID, firstType, p2522ordPayloadTypes(t, payloads))
	}
	var firstEnv protocol.Envelope
	_ = json.Unmarshal(payloads[0], &firstEnv)
	var info protocol.AgentInfo
	if firstEnv.Result == nil || json.Unmarshal(firstEnv.Result, &info) != nil || info.Name != wantAgent {
		t.Fatalf("channel %d: first payload is agent_info but its Result is not %q's AgentInfo: %q",
			chanID, wantAgent, string(payloads[0]))
	}

	// W-2 — identity is STATED on the open, not inferred from that order.
	if len(open["agent_info"]) == 0 {
		t.Fatalf("channel %d: channel_open carried no agent_info field, so the upstream can only learn the agent from frame order: %s",
			chanID, p2522ordMarshal(open))
	}
	// The field carries the agent's ENVELOPE — the forwarder marshals the very
	// first frame it holds (relay/mux.go: "the agent's AgentInfo envelope"), and
	// the receiving server's agentInfoFromControl decodes it the same way. A
	// producer that put a bare AgentInfo there is accepted too, exactly as the
	// receiver accepts it; what is NOT accepted is an empty name.
	var openInfo protocol.AgentInfo
	{
		var env protocol.Envelope
		if err := json.Unmarshal(open["agent_info"], &env); err == nil && env.Result != nil {
			if err := json.Unmarshal(env.Result, &openInfo); err != nil {
				t.Fatalf("channel %d: channel_open agent_info envelope Result unreadable: %v (%s)",
					chanID, err, string(open["agent_info"]))
			}
		} else if err := json.Unmarshal(open["agent_info"], &openInfo); err != nil {
			t.Fatalf("channel %d: channel_open agent_info unreadable: %v (%s)", chanID, err, string(open["agent_info"]))
		}
	}
	if openInfo.Name != wantAgent {
		t.Fatalf("channel %d: channel_open agent_info names %q, want %q (%s)",
			chanID, openInfo.Name, wantAgent, p2522ordMarshal(open))
	}

	// The zombie line is the symptom, not the proof — asserted last, quoted.
	if strings.Contains(logs(), "expected agent info, got type=") {
		t.Fatalf("the zombie line fired while the forwarded channel was live: %s", logs())
	}
}

// p2522ordPayloadTypes lists the envelope types in wire order for a failure
// message.
func p2522ordPayloadTypes(t *testing.T, payloads [][]byte) []string {
	t.Helper()
	out := make([]string, 0, len(payloads))
	for _, p := range payloads {
		var env protocol.Envelope
		if json.Unmarshal(p, &env) != nil {
			out = append(out, "<unparseable>")
			continue
		}
		out = append(out, env.Type)
	}
	return out
}

// p2522ordMarshal renders a control frame for a failure message.
func p2522ordMarshal(m map[string]json.RawMessage) string {
	b, err := json.Marshal(m)
	if err != nil {
		return fmt.Sprintf("%v", m)
	}
	return string(b)
}

// p2522ordPingEnvelope builds the heartbeat frame the agent sends.
func p2522ordPingEnvelope(id string) []byte {
	env, _ := json.Marshal(protocol.Envelope{ID: id, Type: protocol.TypePing})
	return env
}

// p2522ordAwaitPong reads until the pong answering id arrives.
func p2522ordAwaitPong(t *testing.T, conn *websocket.Conn, id string) {
	t.Helper()
	_ = conn.SetReadDeadline(time.Now().Add(3 * time.Second))
	defer conn.SetReadDeadline(time.Time{})
	for {
		_, data, err := conn.ReadMessage()
		if err != nil {
			t.Fatalf("no pong for %s before the deadline: %v", id, err)
		}
		var env protocol.Envelope
		if json.Unmarshal(data, &env) != nil {
			continue
		}
		if env.Type == protocol.TypePong && env.ID == id {
			return
		}
	}
}

// TestP2522_OrderArrivalForward — T-1. The forward policy is set BEFORE the
// client connects, so the link is created at arrival with the client's own
// AgentInfo as the first frame. The upstream must read agent_info first on that
// channel, and the open must carry the identity.
func TestP2522_OrderArrivalForward(t *testing.T) {
	up, upTS, wire, upCleanup := p2522ordUpstream(t)
	defer upCleanup()
	down, downTS, downCleanup := p2104Server(t)
	defer downCleanup()
	logs := p2522ordCaptureLog(t)

	down.SetUplinkForwardTarget(upTS.URL, "test-token")
	down.SetForwarderID("relay-order")
	down.SetForwardPolicy("agent-order", PolicyRelay)

	conn := p2104DialAgent(t, downTS, "agent-order")
	defer conn.Close()

	wantUpstream := "relay/relay-order/agent-order"
	p2104Wait(t, "upstream registration "+wantUpstream, func() bool {
		return p2104RegistryHas(up, wantUpstream)
	})

	p2522ordAssertWireOrder(t, wire.bytesReceived(), "agent-order", logs)
}

// TestP2522_OrderToggleReregister — T-2, the path where a live heartbeat
// competes with a freshly-created channel. The client connects under `local`,
// proves its ping path works, then keeps pinging WHILE the forward policy opens.
// The upstream must still read agent_info first on the new channel; the pings
// must appear on it afterwards (else the race never happened and the test would
// prove nothing), and no "expected agent info" line may be emitted.
func TestP2522_OrderToggleReregister(t *testing.T) {
	const name = "agent-order-t"

	up, upTS, wire, upCleanup := p2522ordUpstream(t)
	defer upCleanup()
	down, downTS, downCleanup := p2104Server(t)
	defer downCleanup()
	logs := p2522ordCaptureLog(t)

	down.SetUplinkForwardTarget(upTS.URL, "test-token")
	down.SetForwarderID("relay-order-t")
	down.SetForwardPolicy(name, PolicyLocal)

	conn := p2104DialAgent(t, downTS, name)
	defer conn.Close()

	p2104Wait(t, "local registration", func() bool { return p2104RegistryHas(down, name) })

	// The ping path is live before the toggle: one ping answered, round trip.
	p2522ordPing(t, conn, "pre-toggle-ping")
	p2522ordAwaitPong(t, conn, "pre-toggle-ping")

	// A ping stream in flight ACROSS the toggle — the race this test exists for.
	stop := make(chan struct{})
	var pings sync.WaitGroup
	pings.Add(1)
	go func() {
		defer pings.Done()
		for i := 0; ; i++ {
			select {
			case <-stop:
				return
			default:
			}
			if err := conn.WriteMessage(websocket.TextMessage, p2522ordPingEnvelope(fmt.Sprintf("race-ping-%d", i))); err != nil {
				return
			}
			time.Sleep(4 * time.Millisecond)
		}
	}()
	time.Sleep(40 * time.Millisecond) // pings are on the wire before the toggle lands

	code, body := p2206PostPolicy(t, downTS, name, PolicyRelayAll)
	if code != http.StatusOK {
		close(stop)
		pings.Wait()
		t.Fatalf("forward-policy setter refused: HTTP %d (%v)", code, body)
	}

	wantUpstream := "relay/relay-order-t/" + name
	p2104Wait(t, "upstream registration "+wantUpstream, func() bool {
		return p2104RegistryHas(up, wantUpstream)
	})
	// The forward path is ASYNCHRONOUS and the upstream link appears before the
	// first mirrored frame. Stopping the writer the instant registration is
	// visible can therefore close the ping stream inside that gap, leaving the
	// channel holding only the identity and making this test prove nothing —
	// the measured flake ([agent_info] on one run, [agent_info ping ...] on the
	// next). Keep heartbeats flowing until one is SEEN on the forwarded channel
	// (bounded), then stop the writer and take the final snapshot.
	raw := p2522ordAwaitForwardedPing(t, wire, 3*time.Second)
	close(stop)
	pings.Wait()
	raw = wire.bytesReceived()
	p2522ordAssertWireOrder(t, raw, name, logs)

	// Non-vacuity: the heartbeat really did reach the forwarded channel, and it
	// arrived AFTER the identity — which is the whole claim.
	chanID, _, payloads := p2522ordChannelWire(t, raw)
	var pingsOnChannel int
	for _, p := range payloads[1:] {
		if p2522ordEnvelopeType(t, p) == protocol.TypePing {
			pingsOnChannel++
		}
	}
	if pingsOnChannel == 0 {
		t.Fatalf("channel %d: no ping reached the forwarded channel after the identity, so this run did not exercise the competing-heartbeat path (payloads=%v; wire: %s)",
			chanID, p2522ordPayloadTypes(t, payloads), p2522ordWireSummary(raw))
	}
	t.Logf("channel %d wire order: %v (%d pings followed the identity)", chanID, p2522ordPayloadTypes(t, payloads), pingsOnChannel)
}

// p2522ordPing sends one heartbeat envelope on a direct agent connection.
func p2522ordPing(t *testing.T, conn *websocket.Conn, id string) {
	t.Helper()
	if err := conn.WriteMessage(websocket.TextMessage, p2522ordPingEnvelope(id)); err != nil {
		t.Fatalf("send ping %s: %v", id, err)
	}
}
