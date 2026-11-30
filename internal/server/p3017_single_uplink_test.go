package server

// P30-17 — ONE server-to-server uplink per host.
//
// The acceptance is black-box on purpose: every cell below drives the production
// /ws registration surface and reads the production /api/v1/servers payload.
// Nothing here names the gate's internals, which is what makes the same file
// usable as the A4 falsification probe at base 44e42e8 (where it must fail) and
// as the GREEN proof on the fix.
//
// A1 a second uplink from one host leaves exactly ONE connected relay row —
//    counted in the live payload, not inferred from the absence of an error.
// A2 the refusal carries a stated reason on the wire: the second dialling
//    server receives a typed code and a sentence naming the registration that
//    won.
// A3 distinct hosts are unaffected: two genuinely different host identities
//    both stay connected. This is the negative control.
// A4 is the stash/restore run recorded in the artefact, using exactly these
//    cells.

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/falke-ai-circuit/probe/internal/relay"
	"github.com/gorilla/websocket"
)

// p3017DuplicateCode is the wire code the upstream must answer a second uplink
// from one host with. Spelled as a literal on purpose: see the A2 assertion.
const p3017DuplicateCode = "FORWARD_DUPLICATE_HOST_UPLINK"

// p3017Registration is one hand-driven registration's answer.
type p3017Registration struct {
	conn     *websocket.Conn
	ctrl     map[string]interface{}
	refused  bool
	accepted bool
}

// p3017Dial sends one relay_register built from the PRODUCER's metadata type —
// so the json tags are under test, not a struct this file wrote — and reads the
// single answer frame: peer_hello (accepted) or forward_refused (refused).
func p3017Dial(t *testing.T, ts *httptest.Server, relayID string, meta *relay.RelayMetadata) p3017Registration {
	t.Helper()
	wsURL := "ws" + strings.TrimPrefix(ts.URL, "http") + "/ws"
	conn, _, err := websocket.DefaultDialer.Dial(wsURL, http.Header{
		"Authorization": []string{"Bearer test-token"},
	})
	if err != nil {
		t.Fatalf("dial %s: %v", wsURL, err)
	}
	reg := relay.ControlMessage{
		Type:     "relay_register",
		RelayID:  relayID,
		Token:    "test-token",
		Metadata: meta,
	}
	payload, err := json.Marshal(reg)
	if err != nil {
		t.Fatalf("marshal registration: %v", err)
	}
	if err := conn.WriteMessage(websocket.BinaryMessage, makeRelayFrame(0x42, 0, payload)); err != nil {
		t.Fatalf("send registration for %s: %v", relayID, err)
	}
	conn.SetReadDeadline(time.Now().Add(3 * time.Second))
	_, data, err := conn.ReadMessage()
	if err != nil {
		t.Fatalf("no answer to registration for %s: %v", relayID, err)
	}
	conn.SetReadDeadline(time.Time{})
	_, chanID, body, perr := parseRelayFrame(data)
	if perr != nil || chanID != 0 {
		t.Fatalf("%s: registration answer is not a control frame", relayID)
	}
	var ctrl map[string]interface{}
	if err := json.Unmarshal(body, &ctrl); err != nil {
		t.Fatalf("%s: registration answer is not JSON: %s", relayID, body)
	}
	out := p3017Registration{conn: conn, ctrl: ctrl}
	switch ctrl["type"] {
	case "peer_hello":
		out.accepted = true
	case "forward_refused":
		out.refused = true
	default:
		t.Fatalf("%s: registration answer type = %v, want peer_hello or forward_refused", relayID, ctrl["type"])
	}
	return out
}

// p3017ConnectedPeers reads the live payload and returns the peers the operator
// sees as connected, keyed by id. "Connected" is the payload's own word:
// state=up. A refused registration must be absent from this map entirely.
func p3017ConnectedPeers(t *testing.T, srv *Server) map[string]map[string]interface{} {
	t.Helper()
	req := httptest.NewRequest("GET", "/api/v1/servers", nil)
	rec := httptest.NewRecorder()
	srv.mux.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /api/v1/servers: status %d body %s", rec.Code, rec.Body.String())
	}
	var env struct {
		OK   bool `json:"ok"`
		Data struct {
			Servers []map[string]interface{} `json:"servers"`
		} `json:"data"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &env); err != nil {
		t.Fatalf("decode /api/v1/servers: %v", err)
	}
	out := map[string]map[string]interface{}{}
	for _, e := range env.Data.Servers {
		if role, _ := e["role"].(string); role != rolePeer {
			continue
		}
		if state, _ := e["state"].(string); state != "up" {
			continue
		}
		id, _ := e["id"].(string)
		out[id] = e
	}
	return out
}

// TestP3017_SecondUplinkFromOneHostIsRefused is A1 + A2.
//
// The measured shape is reproduced exactly: one host, two registrations, two
// declared listeners. The first wins and stays; the second is refused with a
// code and a sentence that names the winner — so the duplicate's own log says
// which registration survived instead of leaving an operator to guess.
func TestP3017_SecondUplinkFromOneHostIsRefused(t *testing.T) {
	srv, cleanup := newV1TestServer(t)
	defer cleanup()
	ts := httptest.NewServer(srv.mux)
	t.Cleanup(func() {
		ts.CloseClientConnections()
		ts.Close()
	})

	const (
		hostID = "radxa-host-p3017"
		first  = "radxa-relay"
		second = "radxa-relay-443"
	)

	a := p3017Dial(t, ts, first, &relay.RelayMetadata{
		Version:    "1.20.4",
		HostID:     hostID,
		ServerID:   first,
		ListenAddr: "0.0.0.0:7800",
	})
	defer a.conn.Close()
	if !a.accepted {
		t.Fatalf("first uplink from %s was refused: %v — the first registration on a host must be admitted", hostID, a.ctrl)
	}

	b := p3017Dial(t, ts, second, &relay.RelayMetadata{
		Version:    "1.20.4",
		HostID:     hostID,
		ServerID:   second,
		ListenAddr: "0.0.0.0:7801",
	})
	// The refused socket is closed by the server; nothing is read from it again.
	t.Cleanup(func() { b.conn.Close() })

	// A2: a typed code and a stated reason on the wire, not a bare disconnect.
	if !b.refused {
		t.Fatalf("second uplink from host %s was ADMITTED (%v) — one host held two uplinks", hostID, b.ctrl)
	}
	// The wire code is the contract, spelled here rather than referenced so this
	// file compiles against the BASE tree too: A4's RED is then a behavioural
	// failure ("two uplinks were admitted"), never a build failure that proves
	// nothing about behaviour.
	if code, _ := b.ctrl["code"].(string); code != p3017DuplicateCode {
		t.Fatalf("refusal code = %v, want %s (answer %v)", b.ctrl["code"], p3017DuplicateCode, b.ctrl)
	}
	reason, _ := b.ctrl["reason"].(string)
	for _, want := range []string{hostID, first, "0.0.0.0:7800"} {
		if !strings.Contains(reason, want) {
			t.Fatalf("refusal reason does not name %q, so the second dialling server cannot tell WHICH registration won: %q", want, reason)
		}
	}
	t.Logf("refused second uplink: %v", reason)

	// A1: exactly ONE connected relay row, counted in the payload.
	peers := p3017ConnectedPeers(t, srv)
	if len(peers) != 1 {
		t.Fatalf("payload lists %d connected peer(s) %v, want exactly 1 after a second uplink was attempted", len(peers), p3017PeerIDs(peers))
	}
	if _, ok := peers[first]; !ok {
		t.Fatalf("the surviving row is not the first registration: %v", p3017PeerIDs(peers))
	}
	if _, ok := peers[second]; ok {
		t.Fatalf("the refused registration %q is still listed as a connected peer: %v", second, p3017PeerIDs(peers))
	}
}

// TestP3017_DistinctHostsBothStay is A3, the negative control: two genuinely
// different host identities are two uplinks and both must stay connected. A
// naive "keep one relay" fails here, which is why it is the cell that guards
// the gate from over-reach.
func TestP3017_DistinctHostsBothStay(t *testing.T) {
	srv, cleanup := newV1TestServer(t)
	defer cleanup()
	ts := httptest.NewServer(srv.mux)
	t.Cleanup(func() {
		ts.CloseClientConnections()
		ts.Close()
	})

	const (
		hostA = "host-one-p3017"
		hostB = "host-two-p3017"
	)
	a := p3017Dial(t, ts, "p3017-relay-a", &relay.RelayMetadata{
		Version: "1.20.4", HostID: hostA, ServerID: "p3017-relay-a", ListenAddr: "0.0.0.0:7800",
	})
	defer a.conn.Close()
	b := p3017Dial(t, ts, "p3017-relay-b", &relay.RelayMetadata{
		Version: "1.20.4", HostID: hostB, ServerID: "p3017-relay-b", ListenAddr: "0.0.0.0:7801",
	})
	defer b.conn.Close()

	if !a.accepted || !b.accepted {
		t.Fatalf("distinct hosts were not both admitted: a=%v b=%v", a.ctrl, b.ctrl)
	}
	peers := p3017ConnectedPeers(t, srv)
	if len(peers) != 2 {
		t.Fatalf("payload lists %d connected peer(s) %v, want 2 — distinct host identities must both stay", len(peers), p3017PeerIDs(peers))
	}
	for _, id := range []string{"p3017-relay-a", "p3017-relay-b"} {
		if _, ok := peers[id]; !ok {
			t.Fatalf("peer %q missing from the live payload: %v", id, p3017PeerIDs(peers))
		}
	}
}

// TestP3017_HostOwnLinkIsNotASecondUplink pins the exemption that keeps the
// deployment shape this tree depends on: a dialling server's peer link and the
// same server's outbound forwarder link run on ONE host, and only the peer link
// declares a listener (P30-01/P30-10 — a forwarder link owns no port). Refusing
// that pair would take the uplink down every time a client is forwarded.
//
// Both orders are exercised: a listener-less link arriving second, and first.
func TestP3017_HostOwnLinkIsNotASecondUplink(t *testing.T) {
	srv, cleanup := newV1TestServer(t)
	defer cleanup()
	ts := httptest.NewServer(srv.mux)
	t.Cleanup(func() {
		ts.CloseClientConnections()
		ts.Close()
	})

	const (
		hostID = "shared-box-p3017"
		peerID = "p3017-peer"
		linkID = "fwd-server-p3017"
		listen = "0.0.0.0:7701"
	)
	peer := p3017Dial(t, ts, peerID, &relay.RelayMetadata{
		Version: "1.20.4", HostID: hostID, ServerID: peerID, ListenAddr: listen,
	})
	defer peer.conn.Close()
	if !peer.accepted {
		t.Fatalf("peer uplink refused: %v", peer.ctrl)
	}

	// The host's own forwarder link: same host, no listener of its own, and it
	// declares the listener it BELONGS to rather than one it serves.
	link := p3017Dial(t, ts, linkID, &relay.RelayMetadata{
		Version: "1.20.4", HostID: hostID, ServerID: peerID,
	})
	defer link.conn.Close()
	if !link.accepted {
		t.Fatalf("the host's own listener-less link was refused as a duplicate uplink (%v) — that is the P30-01 fold, not a second uplink", link.ctrl)
	}

	// And the reverse order: a listener-less link first, the listener second.
	srv2, cleanup2 := newV1TestServer(t)
	defer cleanup2()
	ts2 := httptest.NewServer(srv2.mux)
	t.Cleanup(func() {
		ts2.CloseClientConnections()
		ts2.Close()
	})
	first := p3017Dial(t, ts2, "p3017-late-link", &relay.RelayMetadata{
		Version: "1.20.4", HostID: hostID, ServerID: "p3017-late-peer",
	})
	defer first.conn.Close()
	if !first.accepted {
		t.Fatalf("listener-less link refused when it arrived first: %v", first.ctrl)
	}
	second := p3017Dial(t, ts2, "p3017-late-peer", &relay.RelayMetadata{
		Version: "1.20.4", HostID: hostID, ServerID: "p3017-late-peer", ListenAddr: listen,
	})
	defer second.conn.Close()
	if !second.accepted {
		t.Fatalf("the host's listener was refused because a listener-less link on the same host arrived first (%v) — the gate must count uplinks, not registrations", second.ctrl)
	}
}

// TestP3017_RedialOfOneIDIsNotASecondUplink pins the reconnect path: a relay
// that drops and redials under its OWN id is the same uplink re-formed, which
// is the ordinary P22-02/displacement case. If the gate counted the incumbent
// as a collision with itself, every reconnect on a host would be refused.
func TestP3017_RedialOfOneIDIsNotASecondUplink(t *testing.T) {
	srv, cleanup := newV1TestServer(t)
	defer cleanup()
	ts := httptest.NewServer(srv.mux)
	t.Cleanup(func() {
		ts.CloseClientConnections()
		ts.Close()
	})

	const (
		hostID  = "redial-host-p3017"
		relayID = "p3017-redial"
	)
	first := p3017Dial(t, ts, relayID, &relay.RelayMetadata{
		Version: "1.20.4", HostID: hostID, ServerID: relayID, ListenAddr: "0.0.0.0:7800",
	})
	if !first.accepted {
		t.Fatalf("first registration refused: %v", first.ctrl)
	}
	// Same id, a fresh socket: the incumbent is displaced, not duplicated.
	second := p3017Dial(t, ts, relayID, &relay.RelayMetadata{
		Version: "1.20.4", HostID: hostID, ServerID: relayID, ListenAddr: "0.0.0.0:7800",
	})
	defer second.conn.Close()
	if !second.accepted {
		t.Fatalf("a redial under the same relay id was refused (%v) — a reconnect is not a second uplink", second.ctrl)
	}
	// The displaced socket is closed by the take-down; close it from this side
	// too so the test leaves nothing open.
	first.conn.Close()

	peers := p3017ConnectedPeers(t, srv)
	if len(peers) != 1 || peers[relayID] == nil {
		t.Fatalf("payload lists %v, want exactly the redialled %q", p3017PeerIDs(peers), relayID)
	}
}

// p3017PeerIDs lists the connected peer ids, for failure messages.
func p3017PeerIDs(peers map[string]map[string]interface{}) []string {
	out := make([]string, 0, len(peers))
	for id := range peers {
		out = append(out, id)
	}
	return out
}
