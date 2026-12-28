package server

// P36-11 — the receiver side of the re-advertise: a relay that registers with
// zero clients and LATER sends an advertised_children frame (what
// internal/relay.sendAdvertisement now emits when a client attaches) must have
// that client show up in /api/v1/topology under the peer's node, with the peer
// as its origin (`via`) and live status (`active`).
//
// The receiving handler already existed (relay_ws.go:1755); these cells prove
// the path from a registration-time empty claim to a populated child on the
// same socket, and that the child carries the origin + active fields the
// dashboard's cross-server list reads.

import (
	"encoding/binary"
	"encoding/json"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/gorilla/websocket"

	"github.com/falke-ai-circuit/probe/internal/relay"
)

// p3611SendControl writes one relay control frame (channel 0) on an already
// registered relay socket, using the producer's own ControlMessage type so the
// frame is what the relay really emits.
func p3611SendControl(t *testing.T, conn *websocket.Conn, ctrl relay.ControlMessage) {
	t.Helper()
	payload, err := json.Marshal(ctrl)
	if err != nil {
		t.Fatalf("marshal control frame: %v", err)
	}
	frame := make([]byte, 5+len(payload))
	frame[0] = 0x42
	binary.BigEndian.PutUint32(frame[1:5], 0)
	copy(frame[5:], payload)
	if err := conn.WriteMessage(websocket.BinaryMessage, frame); err != nil {
		t.Fatalf("send control frame %s: %v", ctrl.Type, err)
	}
}

// TestP3611_ReadvertiseFrameLandsInTopology: registration claims zero clients,
// a later advertised_children frame names one — the topology child appears with
// via = peer id and active = true.
func TestP3611_ReadvertiseFrameLandsInTopology(t *testing.T) {
	srv, cleanup := newV1TestServer(t)
	defer cleanup()

	ts := httptest.NewServer(srv.mux)
	defer ts.Close()

	const (
		peerID   = "radxa-e54c"
		hostID   = "radxa-host-01"
		clientID = "relay/radxa-e54c/late-client"
	)

	// Registration with an EMPTY advertisement: the defect shape (a relay with
	// no client at connect time).
	conn := p3001RegisterRelay(t, srv, ts, peerID, hostID, []AdvertisedChild{}, true)
	defer conn.Close()

	nodes, _ := p3001Topology(t, srv)
	peer := p3001NodeByID(nodes, peerID)
	if peer == nil {
		t.Fatalf("peer node %s missing after registration; nodes=%v", peerID, p3001IDs(nodes))
	}
	if kids := p3001ChildIDs(peer); len(kids) != 0 {
		t.Fatalf("peer children right after registration = %v, want none (the registration claim was empty)", kids)
	}

	// The re-advertise frame the relay now sends when the client attaches.
	p3611SendControl(t, conn, relay.ControlMessage{
		Type:       "advertised_children",
		ServerID:   peerID,
		HostID:     hostID,
		Children:   []AdvertisedChild{{ID: clientID, Name: clientID}},
		Advertises: true,
	})

	deadline := time.Now().Add(3 * time.Second)
	var child map[string]interface{}
	for time.Now().Before(deadline) {
		nodes, _ = p3001Topology(t, srv)
		peer = p3001NodeByID(nodes, peerID)
		if peer != nil {
			kids, _ := peer["children"].([]interface{})
			for _, c := range kids {
				cm, _ := c.(map[string]interface{})
				if cm != nil && cm["id"] == clientID {
					child = cm
				}
			}
		}
		if child != nil {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	if child == nil {
		t.Fatalf("the re-advertised client %s never reached topology; peer children=%v", clientID, p3001ChildIDs(peer))
	}
	if child["via"] != peerID {
		t.Errorf("child via = %v, want %q (origin server/connection)", child["via"], peerID)
	}
	if child["active"] != true {
		t.Errorf("child active = %v, want true (live status)", child["active"])
	}
	if child["type"] != "agent" {
		t.Errorf("child type = %v, want agent", child["type"])
	}
}

// TestP3611_EmptyRe-advertiseClearsChildren: when the client disconnects the
// relay re-advertises an empty set; the peer must stop listing the child (the
// server replaces its stored advertisement with the frame's list).
func TestP3611_EmptyReAdvertiseClearsChildren(t *testing.T) {
	srv, cleanup := newV1TestServer(t)
	defer cleanup()

	ts := httptest.NewServer(srv.mux)
	defer ts.Close()

	const (
		peerID   = "radxa-e54c"
		clientID = "relay/radxa-e54c/late-client"
	)

	conn := p3001RegisterRelay(t, srv, ts, peerID, "radxa-host-01", []AdvertisedChild{
		{ID: clientID, Name: clientID},
	}, true)
	defer conn.Close()

	nodes, _ := p3001Topology(t, srv)
	peer := p3001NodeByID(nodes, peerID)
	if got := p3001ChildIDs(peer); len(got) != 1 {
		t.Fatalf("peer children after registration = %v, want the one advertised client", got)
	}

	// Client gone: the relay re-advertises the new (empty) set. Children is
	// omitempty on the producer's struct, so an empty claim sends no key — the
	// receiver must read that as zero, not as "no claim".
	p3611SendControl(t, conn, relay.ControlMessage{
		Type:       "advertised_children",
		ServerID:   peerID,
		HostID:     "radxa-host-01",
		Advertises: true,
	})

	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		nodes, _ = p3001Topology(t, srv)
		peer = p3001NodeByID(nodes, peerID)
		if peer != nil && len(p3001ChildIDs(peer)) == 0 {
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatalf("peer children after an empty re-advertise = %v, want none", p3001ChildIDs(peer))
}
