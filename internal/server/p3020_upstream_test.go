package server

// P30-20 fake upstream: a real WebSocket server on 127.0.0.1 that speaks the
// relay registration handshake (relay_register → peer_hello) and can be KILLED
// so the dialling server's link genuinely drops.
//
// Why not httptest.Server: httptest.Close() closes only connections it is
// tracking in its own ConnState map, and a hijacked (WebSocket) connection is
// left open. Measured on this unit: after Close()+CloseClientConnections() the
// peer's relay still answered UplinkConnected()==true for 3s, so an A2 cell
// built on it would assert a degradation that never happened. This helper owns
// the sockets it upgrades and closes them by hand.

import (
	"encoding/binary"
	"encoding/json"
	"net"
	"net/http"
	"sync"
	"testing"
	"time"

	"github.com/gorilla/websocket"
)

// p3020Upstream is a fake upstream server this test can take down for real.
type p3020Upstream struct {
	URL     string
	ln      net.Listener
	srv     *http.Server
	mu      sync.Mutex
	conns   []*websocket.Conn
	peers   int
	peerID  string
	upgrade *websocket.Upgrader
}

// p3020StartUpstream stands the fake upstream up on an ephemeral loopback port.
// peerID is the identity it announces in peer_hello.
func p3020StartUpstream(t *testing.T, peerID string) *p3020Upstream {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("fake upstream listen: %v", err)
	}
	u := &p3020Upstream{
		ln:      ln,
		peerID:  peerID,
		upgrade: &websocket.Upgrader{ReadBufferSize: 65536, WriteBufferSize: 65536, CheckOrigin: func(*http.Request) bool { return true }},
	}
	mux := http.NewServeMux()
	mux.HandleFunc("/ws", u.handleWS)
	u.srv = &http.Server{Handler: mux}
	go func() { _ = u.srv.Serve(ln) }()
	u.URL = "ws://" + ln.Addr().String() + "/ws"
	t.Cleanup(u.kill)
	return u
}

// handleWS completes the registration handshake the way a PROBE server does:
// exactly one peer_hello in answer to relay_register, then a read loop.
func (u *p3020Upstream) handleWS(w http.ResponseWriter, r *http.Request) {
	conn, err := u.upgrade.Upgrade(w, r, nil)
	if err != nil {
		return
	}
	u.mu.Lock()
	u.conns = append(u.conns, conn)
	u.mu.Unlock()

	// Read the registration frame, then answer it.
	_, data, err := conn.ReadMessage()
	if err != nil {
		return
	}
	_, _, payload, perr := parseRelayFrame(data)
	if perr != nil {
		return
	}
	var reg struct {
		Type    string `json:"type"`
		RelayID string `json:"relay_id"`
	}
	if json.Unmarshal(payload, &reg) != nil || reg.Type != "relay_register" {
		return
	}
	hello, _ := json.Marshal(map[string]interface{}{
		"type": "peer_hello",
		// The upstream's identity as its own topology publishes it: an id, a
		// label, a version. ListenAddr is deliberately empty — an upstream
		// that serves no downstream port declares none.
		"peer": map[string]interface{}{
			"id":          u.peerID,
			"name":        "fake-upstream",
			"version":     "v9.9.9-p3020",
			"listen_addr": "",
		},
	})
	frame := make([]byte, 5+len(hello))
	frame[0] = data[0]
	binary.BigEndian.PutUint32(frame[1:5], 0)
	copy(frame[5:], hello)
	if err := conn.WriteMessage(websocket.BinaryMessage, frame); err != nil {
		return
	}
	u.mu.Lock()
	u.peers++
	u.mu.Unlock()

	for {
		if _, _, err := conn.ReadMessage(); err != nil {
			return
		}
	}
}

// kill closes every connection this upstream owns and stops listening. After it
// returns the dialling server's link is genuinely gone (unlike httptest.Close
// on a hijacked socket).
func (u *p3020Upstream) kill() {
	u.mu.Lock()
	conns := u.conns
	u.conns = nil
	u.mu.Unlock()
	for _, c := range conns {
		_ = c.Close()
	}
	_ = u.srv.Close()
	_ = u.ln.Close()
}

// PeerHellos reports how many registrations this upstream accepted.
func (u *p3020Upstream) PeerHellos() int {
	u.mu.Lock()
	defer u.mu.Unlock()
	return u.peers
}

// p3020WaitFor polls cond for up to d.
func p3020WaitFor(d time.Duration, cond func() bool) bool {
	deadline := time.Now().Add(d)
	for time.Now().Before(deadline) {
		if cond() {
			return true
		}
		time.Sleep(20 * time.Millisecond)
	}
	return cond()
}
