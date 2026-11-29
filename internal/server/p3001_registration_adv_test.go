package server

// P30-01 B at the PRODUCER boundary: a relay stamps its own directly
// connected clients into the registration metadata
// (internal/relay/adoptUpstream → RelayMetadata.Advertised). This cell drives
// the server's real registration path with that wire shape and asserts the
// claims survive into topology.
//
// The unit's TestP3001_LocalOnlyClientIsVisible injects the set through
// setAdvertisement and so proves the RESOLVER. These cells prove the LINK: if
// the server drops metadata.advertised_children on the floor, a client the
// peer keeps local is invisible upstream and half of acceptance B is unmet.

import (
	"encoding/binary"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/gorilla/websocket"
)

// p3001RegisterRelay opens a real /ws socket, sends a relay_register whose
// metadata carries the given advertisement, and returns once registration has
// been accepted. Returns the server so the caller can read topology.
func p3001RegisterRelay(t *testing.T, srv *Server, ts *httptest.Server, relayID, hostID string, adv []AdvertisedChild, sendAdv bool) *websocket.Conn {
	t.Helper()
	meta := map[string]interface{}{"version": "1.20.4"}
	if hostID != "" {
		meta["host_id"] = hostID
	}
	if adv != nil {
		meta["advertised_children"] = adv
	}
	reg := map[string]interface{}{
		"type":     "relay_register",
		"relay_id": relayID,
		"token":    "test-token",
		"metadata": meta,
	}
	payload, err := json.Marshal(reg)
	if err != nil {
		t.Fatalf("marshal registration: %v", err)
	}
	wsURL := "ws" + strings.TrimPrefix(ts.URL, "http") + "/ws"
	conn, _, err := websocket.DefaultDialer.Dial(wsURL, http.Header{
		"Authorization": []string{"Bearer test-token"},
	})
	if err != nil {
		t.Fatalf("dial %s: %v", wsURL, err)
	}
	frame := make([]byte, 5+len(payload))
	frame[0] = 0x42
	binary.BigEndian.PutUint32(frame[1:5], 0)
	copy(frame[5:], payload)
	if err := conn.WriteMessage(websocket.BinaryMessage, frame); err != nil {
		t.Fatalf("send registration: %v", err)
	}
	// peer_hello answers registration; wait for it so the session exists.
	conn.SetReadDeadline(time.Now().Add(2 * time.Second))
	if _, _, err := conn.ReadMessage(); err != nil {
		t.Fatalf("no peer_hello after registration: %v", err)
	}
	return conn
}

// TestP3001_RegistrationAdvertisementReachesTopology is the live-path cell for
// acceptance B: a client the peer keeps LOCAL (forwarded:false) must appear
// under the peer's node, from nothing but the registration frame.
func TestP3001_RegistrationAdvertisementReachesTopology(t *testing.T) {
	srv, cleanup := newV1TestServer(t)
	defer cleanup()

	ts := httptest.NewServer(srv.mux)
	defer ts.Close()

	const (
		peerID  = "radxa-e54c"
		localID = "local-only-sensor"
		relayID = "relayed-sensor"
	)
	conn := p3001RegisterRelay(t, srv, ts, peerID, "radxa-host-01", []AdvertisedChild{
		{ID: localID, Name: localID, Version: "1.19.9", Forwarded: false},
		{ID: relayID, Name: relayID, Version: "1.19.9", Forwarded: true},
	}, true)
	defer conn.Close()

	nodes, _ := p3001Topology(t, srv)
	peer := p3001NodeByID(nodes, peerID)
	if peer == nil {
		t.Fatalf("peer node missing after registration; nodes=%v", p3001IDs(nodes))
	}
	var local, relayed map[string]interface{}
	for _, c := range peer["children"].([]interface{}) {
		cm, _ := c.(map[string]interface{})
		switch cm["id"] {
		case localID:
			local = cm
		case relayID:
			relayed = cm
		}
	}
	if local == nil {
		t.Fatalf("acceptance B FAILED: local-only client %q invisible; %q children=%v",
			localID, peerID, p3001ChildIDs(peer))
	}
	if fwd, ok := local["forwarded"].(bool); !ok || fwd {
		t.Errorf("acceptance B FAILED: %q forwarded=%v, want false", localID, local["forwarded"])
	}
	if relayed == nil {
		t.Errorf("advertised relayed client %q missing; children=%v", relayID, p3001ChildIDs(peer))
	} else if fwd, ok := relayed["forwarded"].(bool); !ok || !fwd {
		t.Errorf("advertised relayed client %q forwarded=%v, want true", relayID, relayed["forwarded"])
	}
	if adv, ok := peer["advertises"].(bool); !ok || !adv {
		t.Errorf("peer advertises=%v, want true", peer["advertises"])
	}
	t.Logf("registration-only advertisement: %q children=%v advertises=%v",
		peerID, p3001ChildIDs(peer), peer["advertises"])
}

// TestP3001_OldRelayRegistrationAdvertisesNothing: a pre-P30-01 relay sends no
// advertised_children field at all. It must still register, still render as a
// node with children=[], and must NOT claim `advertises` — that absence is how
// an operator tells "too old to advertise" from "advertises nothing".
func TestP3001_OldRelayRegistrationAdvertisesNothing(t *testing.T) {
	srv, cleanup := newV1TestServer(t)
	defer cleanup()

	ts := httptest.NewServer(srv.mux)
	defer ts.Close()

	conn := p3001RegisterRelay(t, srv, ts, "old-relay", "", nil, false)
	defer conn.Close()

	nodes, _ := p3001Topology(t, srv)
	n := p3001NodeByID(nodes, "old-relay")
	if n == nil {
		t.Fatalf("old relay must still be a node; nodes=%v", p3001IDs(nodes))
	}
	if _, present := n["advertises"]; present {
		t.Errorf("advertises must be ABSENT for a relay that never claimed (got %v)", n["advertises"])
	}
	if kids := p3001ChildIDs(n); len(kids) != 0 {
		t.Errorf("children=%v, want none", kids)
	}
	if v, _ := n["version"].(string); v != "1.20.4" {
		t.Errorf("version=%q, want the peer's own version so 'too old' is readable", v)
	}
}
