package server

// P41-13 — the relayed display alias carries the relay server's full canonical
// name (server_name from its TLS-host DNS SAN), not the short registration id.
// The composed child id is unchanged, and a server registration naming itself
// no longer logs the orphan-server_id warning on every topology poll.

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestP41_13_RelayServerNameAlias(t *testing.T) {
	srv, cleanup := newV1TestServer(t)
	defer cleanup()
	sink := p3133CaptureLog(t)

	const (
		relayID  = "radxa"
		fwdID    = "fwd-srv-073dd2f8"
		childID  = "relay/fwd-srv-073dd2f8/dietpi-arr"
		hostID   = "72541154d3c4"
		wantName = "relay/radxa-e54c/dietpi-arr"
	)

	p3001AddSession(srv, relayID, &relayMetadata{
		ListenAddr: ":7701", Version: "1.20.18", HostID: hostID,
		ServerID: "radxa", ServerName: "radxa-e54c", ServerRole: true,
	})
	fwd := p3001AddSession(srv, fwdID, &relayMetadata{
		Version: "1.20.18", HostID: hostID, ServerID: "radxa",
	})
	p3001AddChannel(fwd, 7, childID)

	nodes, edges := p3001Topology(t, srv)
	peer := p3001NodeByID(nodes, relayID)
	if peer == nil {
		t.Fatalf("relay node %q missing; nodes=%v", relayID, p3001IDs(nodes))
	}
	if got := peer["id"]; got != relayID {
		t.Errorf("relay node id = %v, want unchanged %q", got, relayID)
	}
	if got := peer["name"]; got != "radxa-e54c" {
		t.Errorf("relay node name = %v, want canonical %q", got, "radxa-e54c")
	}

	var child map[string]interface{}
	for _, c := range peer["children"].([]interface{}) {
		cm, _ := c.(map[string]interface{})
		if cm["id"] == childID {
			child = cm
			break
		}
	}
	if child == nil {
		t.Fatalf("child %q missing; children=%v", childID, p3001ChildIDs(peer))
	}
	if got := child["id"]; got != childID {
		t.Errorf("child id = %v, want unchanged %q", got, childID)
	}
	if got := child["name"]; got != wantName {
		t.Errorf("child name = %v, want canonical alias %q", got, wantName)
	}
	if got := child["via"]; got != relayID {
		t.Errorf("child via = %v, want %q", got, relayID)
	}
	assertEdgesResolve(t, nodes, edges)

	if got := sink.String(); strings.Contains(got, "declares server_id") {
		t.Errorf("self registration must not log orphan-server_id warning; log=%s", got)
	}

	// The agents list carries the same display alias, keyed by the unchanged id.
	srv.registry.Register(childID, "dietpi-arr", "1.20.18", "linux", "arm64", "outbound", nil, false)
	rec := httptest.NewRecorder()
	srv.mux.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/v1/agents", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("GET agents: status=%d body=%s", rec.Code, rec.Body.String())
	}
	var list struct {
		Data []map[string]interface{} `json:"data"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &list); err != nil {
		t.Fatalf("decode agents list: %v", err)
	}
	found := false
	for _, row := range list.Data {
		if row["agent_id"] == childID {
			found = true
			if row["name"] != wantName {
				t.Errorf("agents list name = %v, want %q", row["name"], wantName)
			}
		}
	}
	if !found {
		t.Errorf("agents list missing %q", childID)
	}
}

func TestP41_13_SelfClaimSilentOrphanWarns(t *testing.T) {
	sink := p3133CaptureLog(t)
	existing := []TopologyNode{{ID: "server", Type: "server"}}

	if _, _, proven := mergeProof(identityClaim{
		SelfID: "radxa", ServerID: "radxa", HostID: "72541154d3c4",
	}, existing); proven {
		t.Fatal("self claim against an empty topology must not prove a merge")
	}
	if strings.Contains(sink.String(), "declares server_id") {
		t.Errorf("self claim logged orphan warning: %s", sink.String())
	}

	if _, _, proven := mergeProof(identityClaim{
		SelfID: "fwd-srv-073dd2f8", ServerID: "radxa", HostID: "72541154d3c4",
	}, existing); proven {
		t.Fatal("orphan server_id must not prove a merge")
	}
	if !strings.Contains(sink.String(), "declares server_id") {
		t.Error("orphan server_id warning was suppressed; real attribution failures must stay loud")
	}
}

func TestP41_13_CanonicalHostnameFromTLSHosts(t *testing.T) {
	s := &Server{tlsHosts: []string{"100.71.4.28", "radxa-e54c", "192.168.137.11"}}
	if got := s.canonicalHostname(); got != "radxa-e54c" {
		t.Fatalf("canonicalHostname() = %q, want radxa-e54c", got)
	}
	s = &Server{tlsHosts: []string{"100.71.4.28", "192.168.137.11"}}
	if got := s.canonicalHostname(); got != "" {
		t.Fatalf("canonicalHostname() = %q, want empty for IP-only hosts", got)
	}
}
