package server

// P41-04 — a forwarded client reads relay/<relay server name>/<agent>, not
// relay/<forwarder link hash>/<agent>. The id stays composed so routes,
// policies, deletion prefix scans and identity resolution keep addressing the
// same row; only the operator-facing Name changes.

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestP41_04_RelayedChildNameFromPeer(t *testing.T) {
	srv, cleanup := newV1TestServer(t)
	defer cleanup()

	const (
		peerID  = "radxa-e54c"
		fwdID   = "fwd-srv-073dd2f8"
		childID = "relay/fwd-srv-073dd2f8/dietpi-arr"
		hostID  = "radxa-host-41"
		wantNam = "relay/radxa-e54c/dietpi-arr"
	)

	// The relay server registers under its operator-facing id; the forwarder
	// link from the same machine carries the forwarded client.
	p3001AddSession(srv, peerID, &relayMetadata{ListenAddr: ":7701", Version: "1.20.18", HostID: hostID, ServerRole: true})
	fwd := p3001AddSession(srv, fwdID, &relayMetadata{Version: "1.20.18", HostID: hostID})
	p3001AddChannel(fwd, 7, childID)

	nodes, edges := p3001Topology(t, srv)

	peer := p3001NodeByID(nodes, peerID)
	if peer == nil {
		t.Fatalf("canonical relay node %q missing; nodes=%v", peerID, p3001IDs(nodes))
	}
	if leaked := p3001NodeByID(nodes, fwdID); leaked != nil {
		t.Fatalf("forwarder link %q must stay an alias, not a separate node", fwdID)
	}

	raw, _ := peer["children"].([]interface{})
	var child map[string]interface{}
	for _, c := range raw {
		cm, _ := c.(map[string]interface{})
		if cm["id"] == childID {
			child = cm
			break
		}
	}
	if child == nil {
		t.Fatalf("child %q missing from canonical node %q; children=%v", childID, peerID, p3001ChildIDs(peer))
	}
	if got := child["id"]; got != childID {
		t.Errorf("child id = %v, want unchanged %q", got, childID)
	}
	if got := child["name"]; got != wantNam {
		t.Errorf("child name = %v, want %q (relay server name, not link hash)", got, wantNam)
	} else {
		t.Logf("%s -> %s", childID, got)
	}
	if got := child["via"]; got != peerID {
		t.Errorf("child via = %v, want canonical parent %q", got, peerID)
	}

	// The edge must name the canonical node, and never the alias id.
	var sawEdge bool
	for _, e := range edges {
		if e["from"] == fwdID {
			t.Errorf("edge still names the forwarder alias %q: %v", fwdID, e)
		}
		if e["from"] == peerID && e["to"] == childID {
			sawEdge = true
		}
	}
	if !sawEdge {
		t.Errorf("missing relayed edge %q -> %q; edges=%v", peerID, childID, edges)
	}
	assertEdgesResolve(t, nodes, edges)

	// The registry row and its identity are keyed on the composed id still.
	srv.registry.Register(childID, "dietpi-arr", "1.20.18", "linux", "arm64", "outbound", nil, false)
	rec, err := srv.registry.GetHealth(childID)
	if err != nil {
		t.Fatalf("identity resolution on composed id %q failed: %v", childID, err)
	}
	if rec.AgentID != childID {
		t.Errorf("registry AgentID = %q, want unchanged %q", rec.AgentID, childID)
	}

	// The list and detail API surfaces carry the same display name for the UI.
	listRec := httptest.NewRecorder()
	srv.mux.ServeHTTP(listRec, httptest.NewRequest(http.MethodGet, "/api/v1/agents", nil))
	if listRec.Code != http.StatusOK {
		t.Fatalf("GET agents: status=%d body=%s", listRec.Code, listRec.Body.String())
	}
	var listResp struct {
		Data []map[string]interface{} `json:"data"`
	}
	if err := json.Unmarshal(listRec.Body.Bytes(), &listResp); err != nil {
		t.Fatalf("decode agents list: %v", err)
	}
	var gotListName interface{}
	for _, row := range listResp.Data {
		if row["agent_id"] == childID {
			gotListName = row["name"]
		}
	}
	if gotListName != wantNam {
		t.Errorf("agents list name = %v, want %q", gotListName, wantNam)
	}

	detailRec := httptest.NewRecorder()
	srv.mux.ServeHTTP(detailRec, httptest.NewRequest(http.MethodGet, "/api/v1/agents/relay%2Ffwd-srv-073dd2f8%2Fdietpi-arr", nil))
	if detailRec.Code != http.StatusOK {
		t.Fatalf("GET agent detail: status=%d body=%s", detailRec.Code, detailRec.Body.String())
	}
	var detailResp struct {
		Data map[string]interface{} `json:"data"`
	}
	if err := json.Unmarshal(detailRec.Body.Bytes(), &detailResp); err != nil {
		t.Fatalf("decode agent detail: %v", err)
	}
	if detailResp.Data["name"] != wantNam {
		t.Errorf("agent detail name = %v, want %q", detailResp.Data["name"], wantNam)
	}
	if detailResp.Data["agent_id"] != childID {
		t.Errorf("agent detail id = %v, want unchanged %q", detailResp.Data["agent_id"], childID)
	}
}
