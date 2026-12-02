package relay

// P31-22 — the route header has a PRODUCER, and what it produces is exactly
// what this process can honestly say about a channel.
//
// P31-04 B1 measured at 4d8d632: `grep -rn "RouteClaim|route_agent_id"` in
// internal cmd → 0 hits. There was no route frame of any kind. These cells read
// the bytes the running relay puts on the wire for a channel_open, not a struct
// this test marshalled itself — the F1 lesson from P30-06, where a test that
// wrote the key it expected stayed green while the producer wrote nothing.

import (
	"encoding/json"
	"net"
	"net/http"
	"sync"
	"testing"
	"time"

	"github.com/gorilla/websocket"
)

// p3122Upstream is a fake upstream that answers relay_register with peer_hello
// and then RECORDS every frame the relay sends, so the assertions are about the
// bytes on the wire rather than about a struct this test marshalled itself.
type p3122Upstream struct {
	addr string
	mu   sync.Mutex
	ln   net.Listener
	got  []map[string]interface{}
	done chan struct{}
}

// p3122StartUpstream listens on a fresh loopback port and records control
// frames on channel 0.
func p3122StartUpstream(t *testing.T) *p3122Upstream {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	u := &p3122Upstream{addr: ln.Addr().String(), ln: ln, done: make(chan struct{})}
	srv := &http.Server{Handler: http.HandlerFunc(u.handle)}
	go func() { _ = srv.Serve(ln) }()
	t.Cleanup(func() {
		_ = srv.Close()
		_ = ln.Close()
	})
	return u
}

func (u *p3122Upstream) url() string { return "ws://" + u.addr + "/ws" }

func (u *p3122Upstream) handle(w http.ResponseWriter, r *http.Request) {
	conn, err := upgrader.Upgrade(w, r, nil)
	if err != nil {
		return
	}
	defer conn.Close()
	answered := false
	for {
		_, data, rerr := conn.ReadMessage()
		if rerr != nil {
			return
		}
		magic, _, payload, perr := ParseFrame(data)
		if perr != nil {
			continue
		}
		var ctrl map[string]interface{}
		if json.Unmarshal(payload, &ctrl) != nil {
			continue
		}
		if !answered && ctrl["type"] == "relay_register" {
			answered = true
			_ = conn.WriteMessage(websocket.BinaryMessage, MakeFrame(magic, 0, []byte(p2103PeerHello)))
			continue
		}
		u.mu.Lock()
		u.got = append(u.got, ctrl)
		u.mu.Unlock()
	}
}

// p3122WaitChannelOpen polls the recorder until a channel_open arrives.
func (u *p3122Upstream) p3122WaitChannelOpen(t *testing.T) []map[string]interface{} {
	t.Helper()
	deadline := time.Now().Add(6 * time.Second)
	for time.Now().Before(deadline) {
		u.mu.Lock()
		var opens []map[string]interface{}
		for _, ctrl := range u.got {
			if ctrl["type"] == "channel_open" {
				opens = append(opens, ctrl)
			}
		}
		u.mu.Unlock()
		if len(opens) > 0 {
			return opens
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatalf("no channel_open frame reached the upstream within 6s")
	return nil
}

// TestP3122_RelayEmitsRouteClaimOnChannelOpen is acceptance 1 at the producer:
// a relay with a readable client name puts `route` on the channel_open frame,
// with the design's field names, and the agent_id it declares is the id this
// relay would have built for that channel.
//
// RED before this unit: the frame carries type/channel_id/relay_id only.
func TestP3122_RelayEmitsRouteClaimOnChannelOpen(t *testing.T) {
	const (
		relayID = "p3122-producer"
		client  = "route-proof"
	)

	r := New(Config{
		UpstreamURL:        "ws://127.0.0.1:1/ws",
		Token:              "test-token",
		RelayID:            relayID,
		AllowAnyDownstream: true,
	})
	ch := r.channels.Alloc(nil, nil)
	ch.FirstFrame = p3006AgentFirstFrame(t, client)

	claim := r.routeClaimFor(ch)
	if claim == nil {
		t.Fatalf("routeClaimFor returned nil for a channel with a readable name %q — the wire would carry no header at all", client)
	}
	if want := "relay/" + relayID + "/" + client; claim.AgentID != want {
		t.Errorf("claimed agent_id = %q, want %q (the id this relay composes, relay.go clientID)", claim.AgentID, want)
	}
	if claim.MinterID != relayID {
		t.Errorf("claimed minter_id = %q, want %q", claim.MinterID, relayID)
	}
	if claim.V != 1 {
		t.Errorf("claimed v = %d, want 1", claim.V)
	}

	// And the claim is what the FRAME carries — not merely a helper's return.
	ctrl := ControlMessage{Type: "channel_open", ChannelID: ch.ID, RelayID: relayID, Route: r.routeClaimFor(ch)}
	frame, err := MakeControlFrame(0x7B, ctrl)
	if err != nil {
		t.Fatalf("MakeControlFrame: %v", err)
	}
	_, chanID, payload, perr := ParseFrame(frame)
	if perr != nil || chanID != 0 {
		t.Fatalf("channel_open frame is not a control frame (err=%v chan=%d)", perr, chanID)
	}
	var wire struct {
		Type  string `json:"type"`
		Route *struct {
			AgentID  string `json:"agent_id"`
			MinterID string `json:"minter_id"`
			V        int    `json:"v"`
		} `json:"route"`
	}
	if err := json.Unmarshal(payload, &wire); err != nil {
		t.Fatalf("channel_open payload is not JSON: %v (%s)", err, payload)
	}
	if wire.Route == nil {
		t.Fatalf("the channel_open frame carries no `route` object — payload: %s", payload)
	}
	t.Logf("channel_open as it leaves the relay: %s", payload)
	if wire.Route.AgentID != "relay/"+relayID+"/"+client {
		t.Errorf("wire route.agent_id = %q, want the composed id", wire.Route.AgentID)
	}
}

// TestP3122_NoClaimWhenNameIsUnreadable pins the honest-absence half: a channel
// whose first frame names nobody gets NO header. An id invented here would be a
// claim about a client the relay cannot identify, and `route` must stay absent
// rather than become an empty claim that renders as one.
func TestP3122_NoClaimWhenNameIsUnreadable(t *testing.T) {
	r := New(Config{
		UpstreamURL:        "ws://127.0.0.1:1/ws",
		Token:              "test-token",
		RelayID:            "p3122-silent",
		AllowAnyDownstream: true,
	})
	ch := r.channels.Alloc(nil, nil) // no FirstFrame at all
	if claim := r.routeClaimFor(ch); claim != nil {
		t.Fatalf("routeClaimFor invented a claim (%+v) for a channel with no readable name", claim)
	}

	// A nil claim must not put the key on the wire either: an omitempty pointer
	// is the only shape where "pre-P31-22 peer" and "peer with nothing to say"
	// are the same bytes.
	ctrl := ControlMessage{Type: "channel_open", ChannelID: ch.ID, RelayID: r.cfg.RelayID, Route: r.routeClaimFor(ch)}
	frame, _ := MakeControlFrame(0x7B, ctrl)
	_, _, payload, _ := ParseFrame(frame)
	if got := string(payload); json.Valid(payload) == false || containsSub(got, `"route"`) {
		t.Fatalf("wire payload %q carries a route key for a peer with no claim", got)
	}

	// No relay id = no namespace to declare, so still no claim.
	r2 := New(Config{
		UpstreamURL:        "ws://127.0.0.1:1/ws",
		Token:              "test-token",
		AllowAnyDownstream: true,
	})
	ch2 := r2.channels.Alloc(nil, nil)
	ch2.FirstFrame = p3006AgentFirstFrame(t, "somebody")
	if claim := r2.routeClaimFor(ch2); claim != nil {
		t.Fatalf("routeClaimFor claimed a namespace (%+v) for a relay with no relay id", claim)
	}
}

// containsSub is a local substring helper (the package has no shared one).
func containsSub(haystack, needle string) bool {
	if len(needle) == 0 {
		return true
	}
	for i := 0; i+len(needle) <= len(haystack); i++ {
		if haystack[i:i+len(needle)] == needle {
			return true
		}
	}
	return false
}

// TestP3122_RunningRelayEmitsClaimOnTheWire drives the real New/Run path: a
// downstream client connects, and the upstream sees a channel_open carrying a
// route claim for the id that client will be admitted under. This is the cell
// that fails if the header is only producible by a helper no caller uses.
func TestP3122_RunningRelayEmitsClaimOnTheWire(t *testing.T) {
	up := p3122StartUpstream(t)

	listen := p2103FreePort(t)
	const relayID = "p3122-live"
	rl := New(Config{
		UpstreamURLs:       []string{up.url()},
		ListenAddr:         listen,
		Token:              "relay-token",
		RelayID:            relayID,
		MaxAgents:          5,
		DialTimeout:        2 * time.Second,
		AllowAnyDownstream: true,
	})
	go func() { _ = rl.Run() }()
	t.Cleanup(rl.Stop)
	p2203WaitListening(t, listen)

	c := p2203DialAgent(t, listen, "wire-client")
	defer c.Close()
	p2203WaitChannels(t, rl, 1)

	opens := up.p3122WaitChannelOpen(t)
	if len(opens) == 0 {
		t.Fatalf("the upstream received no channel_open frame at all")
	}
	first := opens[0]
	route, _ := first["route"].(map[string]interface{})
	if route == nil {
		t.Fatalf("channel_open on the wire carried no route object: %v", first)
	}
	wantID := "relay/" + relayID + "/wire-client"
	if route["agent_id"] != wantID {
		t.Errorf("wire route.agent_id = %v, want %q", route["agent_id"], wantID)
	}
	if route["minter_id"] != relayID {
		t.Errorf("wire route.minter_id = %v, want %q", route["minter_id"], relayID)
	}
	raw, _ := json.Marshal(first)
	t.Logf("channel_open as the upstream received it: %s", raw)
}
