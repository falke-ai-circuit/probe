package server

// P30-13 F7d — the declaration must survive re-adoption, and the relay must
// produce one.
//
// Two defects, both measured through live paths rather than setters:
//
//	B1  applyPeerUplink's only no-op guard was keyed on the forward TARGET, and
//	    SetForwardServerID sat after it. Renaming an adopted peer (delete +
//	    create under a new id) left the live link declaring the OLD name, and
//	    mergeProof's P30-11 absent-name branch then kept that link as its own
//	    node forever — the two-node duplication P30-01 removed, returning
//	    through the refusal path P30-11 added.
//	B2  internal/relay.RelayMetadata had no ServerID at all (zero hits for
//	    `ServerID` in internal/relay/ before this unit), while the decode side
//	    in internal/server carried one since P30-01. Every real relay session
//	    therefore declared server_id="" and the explicit-merge branch was
//	    reachable only from a forwarder link or a hand-built struct.
//
// Both cells drive the production path: B1 through POST/DELETE /api/v1/peers
// plus a real forwarded client, B2 through a real relay.New/Run against a real
// /ws endpoint, asserting what the UPSTREAM recorded.

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/falke-ai-circuit/probe/internal/relay"
)

// p3013PeerRequest issues one peer CRUD request through the production mux.
func p3013PeerRequest(t *testing.T, srv *Server, method, path, body string, want int) {
	t.Helper()
	var rdr *strings.Reader
	if body != "" {
		rdr = strings.NewReader(body)
	} else {
		rdr = strings.NewReader("")
	}
	req := httptest.NewRequest(method, path, rdr)
	req.Header.Set("Authorization", "Bearer test-token")
	rec := httptest.NewRecorder()
	srv.mux.ServeHTTP(rec, req)
	if rec.Code != want {
		t.Fatalf("%s %s: status %d, want %d (body %s)", method, path, rec.Code, want, rec.Body.String())
	}
}

// p3013CreatePeer POSTs an uplink peer record (the deployment's own write path).
// listen is the peer's own downstream port: an uplink peer that serves clients
// declares one, and the declaration is what sorts its node ahead of the link in
// the upstream's topology build (listener first). Without it both sessions are
// listener-less and the lexical order decides, which is a different question
// from the one this unit answers.
func p3013CreatePeer(t *testing.T, srv *Server, id, upstream, listen string) {
	t.Helper()
	body := fmt.Sprintf(`{"id":%q,"upstream":%q,"token":"test-token","enabled":true,"uplink":true,"max_agents":8,"listen":%q}`,
		id, upstream, listen)
	p3013PeerRequest(t, srv, "POST", "/api/v1/peers", body, http.StatusCreated)
}

// p3013UpstreamServerID reads the server_id the UPSTREAM recorded for a relay
// session. Absent session returns present=false — a distinct answer from "the
// session is there and declared nothing", which returns present=true, "".
func p3013UpstreamServerID(srv *Server, relayID string) (declared string, present bool) {
	srv.relayMu.RLock()
	defer srv.relayMu.RUnlock()
	rs := srv.relays[relayID]
	if rs == nil {
		return "", false
	}
	if rs.metadata == nil {
		return "", true
	}
	return rs.metadata.ServerID, true
}

// p3013UpstreamIDs lists the relay session ids the upstream holds, for failure
// messages: "the link is absent" and "the link is present but declared
// nothing" are different defects and must not read the same.
func p3013UpstreamIDs(srv *Server) []string {
	srv.relayMu.RLock()
	defer srv.relayMu.RUnlock()
	out := make([]string, 0, len(srv.relays))
	for id := range srv.relays {
		out = append(out, id)
	}
	return out
}

// p3013ForwardOneClient puts one real client on the dialing server and applies
// the relay policy through the production mux, so the uplink link is built by
// forwardArrival/uplinkForward — not by a setter.
func p3013ForwardOneClient(t *testing.T, srv *Server, agent string) {
	t.Helper()
	ts := httptest.NewServer(srv.mux)
	t.Cleanup(func() {
		ts.CloseClientConnections()
		ts.Close()
	})
	conn := p2104DialAgent(t, ts, agent)
	t.Cleanup(func() { conn.Close() })
	p2104Wait(t, "agent "+agent+" registration", func() bool { return p2104RegistryHas(srv, agent) })
	p3013PeerRequest(t, srv, "POST", "/api/v1/agents/"+agent+"/forward-policy",
		`{"action":"relay"}`, http.StatusOK)
}

// TestP3013_RenameUnderLiveUplinkRedeclares is B1: a peer record renamed under a
// LIVE uplink must leave the upstream recording the NEW id.
//
// The target URL never changes across the rename — that is the whole shape. The
// old guard returned on target equality, so the link kept the old name and
// merged into nothing.
//
// RED at 1a46503 (measured through this exact path): STEP4 upstream records
// server_id="peer-old-name" on link "p3013-ds" while the only peer node the
// upstream lists is peer-new-name, and topology renders the link as its own
// node (nodes=[server p3013-ds peer-new-name]) forever.
func TestP3013_RenameUnderLiveUplinkRedeclares(t *testing.T) {
	up := p1702StartUpstream(t)

	dir := t.TempDir()
	t.Setenv("PROBE_SERVERS_DB", dir+"/servers.json")
	t.Setenv("PROBE_PEER_SECRET_STORE", dir+"/peer-secrets.json")
	t.Setenv("PROBE_SERVER_NAME", "dialer")
	srv, cleanup := newV1TestServer(t)
	defer cleanup()
	srv.addr = "localhost:7700"
	srv.SetVersion("v1.20.0-p1702")
	// In-process both servers derive the same chain id from the hostname; an
	// explicit forwarder id is also what a two-servers-one-host operator sets.
	srv.SetForwarderID("p3013-ds")

	const (
		oldID = "peer-old-name"
		newID = "peer-new-name"
		link  = "p3013-ds"
	)
	p3013CreatePeer(t, srv, oldID, up.url, "127.0.0.1:0")
	p1702AwaitState(t, srv, oldID, peerStateConnected, 15*time.Second)
	p2505rAwaitForwardTarget(t, srv, up.srv.URL, "adoption wiring")

	// STEP 1: the live link registers and declares the adopted record's id.
	p3013ForwardOneClient(t, srv, "agent-via-uplink")
	p2104Wait(t, "upstream registration of the forwarder link", func() bool {
		_, ok := p3013UpstreamServerID(up.s, link)
		return ok
	})
	before, _ := p3013UpstreamServerID(up.s, link)
	if before != oldID {
		t.Fatalf("precondition: link declared server_id=%q, want the adopted record %q — "+
			"without this the rename assertion proves nothing", before, oldID)
	}

	// STEP 2/3: rename the record under the live uplink. The upstream URL is
	// unchanged, which is why a target-keyed guard cannot see it.
	p3013PeerRequest(t, srv, "DELETE", "/api/v1/peers/"+oldID, "", http.StatusNoContent)
	p3013CreatePeer(t, srv, newID, up.url, "127.0.0.1:0")
	p1702AwaitState(t, srv, newID, peerStateConnected, 15*time.Second)

	// STEP 4: the upstream must record the NEW name. The declaration travels at
	// registration, so the cell drives one further forward — the live path that
	// builds the next link — and never calls the setter.
	p3013ForwardOneClient(t, srv, "agent-after-rename")
	last := ""
	lastPresent := false
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		last, lastPresent = p3013UpstreamServerID(up.s, link)
		if last == newID {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	if last != newID {
		t.Fatalf("F7d-B1 FAILED: upstream records server_id=%q (present=%v) for link %q, want %q — "+
			"upstream sessions at failure: %v. The declaration did not survive re-adoption, so "+
			"mergeProof's absent-name branch keeps this link as its own node forever",
			last, lastPresent, link, newID, p3013UpstreamIDs(up.s))
	}

	// And the fold actually happens: the link is an alias of the renamed record,
	// not a second node. This is the two-node duplication stated as a graph.
	nodes, edges := p3001Topology(t, up.s)
	if leaked := p3001NodeByID(nodes, link); leaked != nil {
		t.Fatalf("F7d-B1 FAILED: link %q kept its own node (children=%v) after declaring %q; nodes=%v",
			link, p3001ChildIDs(leaked), newID, p3001IDs(nodes))
	}
	keep := p3001NodeByID(nodes, newID)
	if keep == nil {
		t.Fatalf("peer node %q missing; nodes=%v", newID, p3001IDs(nodes))
	}
	if aliases, _ := keep["aliases"].([]interface{}); len(aliases) != 1 || aliases[0] != link {
		t.Errorf("aliases of %q = %v, want [%s] — the renamed record must own the link",
			newID, aliases, link)
	}
	assertEdgesResolve(t, nodes, edges)
}

// TestP3013_RealRelayDeclaresServerID is B2: a REAL relay registration must put
// a server_id on the wire, read off the upstream's session afterwards.
//
// Built with relay.New/Run — the producer's own code path — so the assertion is
// about the wire and the type that writes it, not about a struct this test
// marshalled itself (p3011DialRegister builds from the producer's type too, but
// it sets the field by hand, which is exactly the gap: nothing asserted that a
// running relay emits one).
//
// RED at 1a46503: server_id is absent from the registration because
// relay.RelayMetadata has no such field.
func TestP3013_RealRelayDeclaresServerID(t *testing.T) {
	srv := NewServer("", "test-token", t.TempDir()+"/registry.json")
	srv.mux = http.NewServeMux()
	// The full route set: this cell reads /api/v1/topology as well as /ws, and
	// both must come from the production registration.
	srv.registerRoutes()
	ts := httptest.NewServer(srv.mux)
	t.Cleanup(func() {
		ts.CloseClientConnections()
		ts.Close()
		srv.registry.Stop()
	})

	const relayID = "p3013-real-relay"
	addr := p2108FreeAddr(t)
	r := relay.New(relay.Config{
		UpstreamURL:        "ws" + strings.TrimPrefix(ts.URL, "http") + "/ws",
		ListenAddr:         addr,
		Token:              "test-token",
		RelayID:            relayID,
		AllowAnyDownstream: true,
	})
	go func() { _ = r.Run() }()
	t.Cleanup(r.Stop)

	p2104Wait(t, "real relay registration", func() bool {
		_, ok := p3013UpstreamServerID(srv, relayID)
		return ok
	})
	got, _ := p3013UpstreamServerID(srv, relayID)
	if got != relayID {
		t.Fatalf("F7d-B2 FAILED: upstream recorded server_id=%q for the real relay %q, want %q — "+
			"a producer that never declares one leaves the explicit-merge branch unreachable for "+
			"every real relay session", got, relayID, relayID)
	}
	// The name the relay declares is the id the upstream lists it by, so the
	// explicit branch resolves against a real node rather than a stranger.
	nodes, _ := p3001Topology(t, srv)
	if p3001NodeByID(nodes, relayID) == nil {
		t.Fatalf("relay node %q missing from topology; nodes=%v", relayID, p3001IDs(nodes))
	}
}
