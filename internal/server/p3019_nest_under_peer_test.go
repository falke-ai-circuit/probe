package server

// P30-19 — the clients nest under the PEER node.
//
// The measured defect (OVH v1.20.4): one machine reaches this server twice —
// as a peer registration (`radxa-e54c`) and as a forwarding link
// (`fwd-server-7b2fadc8c3ca`). The operator-facing peer node showed
// children=0 while the container-id link carried the clients.
//
// The resolver half of that is P30-01's (topology_identity.go + the merge in
// api_v1_phase4.go) and it is NOT rewritten here. These cells pin the CONTRACT
// at the payload boundary, so a future change to the merge cannot silently put
// the children back on the forwarder id:
//
//	A2  one machine, two registrations → the node whose id is the PEER id holds
//	    the children, and the forwarder id is an alias (or absent as its own
//	    node). The container-id node must not hold them.
//	A3  clients stay exec-able from the upstream view — proven over the HTTP
//	    surface with the agent's own output, not from the topology payload.
//	A5  negative control: two genuinely different hosts stay two nodes. A fix
//	    that merges them fails this cell.
//
// Falsification (A4) is the mutation recorded in the artefact: the A2 cell goes
// RED when the merge is disabled (relayNodeFor returns -1 for every session),
// which is what makes it a test of the merge instead of a restatement of it.

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/gorilla/websocket"
)

// p3019RelaySocket opens a relay socket to srv, declares the registration
// metadata a FORWARDER LINK emits, opens one channel and registers an agent on
// it.
//
// The metadata type is ForwardMetadata — the struct internal/server's
// UplinkForwarder actually marshals (forward_uplink.go) — not a map literal and
// not relay.RelayMetadata. That matters twice over: a map bypasses the json
// tags, and relay.RelayMetadata has no owner_listen field at all, so a
// hand-built "link" would not be the shape a link really puts on the wire.
// P30-19's A3 cell needs the link to carry the SAME host id as the peer
// registration; that is the condition the fold rests on. p2105RelaySocket sends
// no metadata at all (a link that claims nothing), which is a different and
// deliberately-unmerged case (TestP3001_UnprovenPairStaysTwoNodes).
func p3019RelaySocket(t *testing.T, ts *httptest.Server, relayID, magic, agentName string, chanID uint32, meta *ForwardMetadata) *websocket.Conn {
	t.Helper()
	payload, err := json.Marshal(map[string]interface{}{
		"type":     "relay_register",
		"relay_id": relayID,
		"token":    "test-token",
		"metadata": meta,
	})
	if err != nil {
		t.Fatalf("marshal relay_register: %v", err)
	}
	wsURL := "ws" + strings.TrimPrefix(ts.URL, "http") + "/ws"
	conn, _, err := websocket.DefaultDialer.Dial(wsURL, http.Header{
		"Authorization": []string{"Bearer test-token"},
	})
	if err != nil {
		t.Fatalf("dial relay %s: %v", wsURL, err)
	}
	if err := conn.WriteMessage(websocket.BinaryMessage, p2104Frame([]byte(magic)[0], 0, payload)); err != nil {
		t.Fatalf("send relay_register: %v", err)
	}
	// peer_hello answers registration; read it so the session is established
	// before the channel frame arrives.
	conn.SetReadDeadline(time.Now().Add(2 * time.Second))
	data := []byte(nil)
	if _, d, rerr := conn.ReadMessage(); rerr != nil {
		t.Fatalf("no answer to relay_register: %v", rerr)
	} else {
		data = d
	}
	conn.SetReadDeadline(time.Time{})
	_, gotChan, body, perr := parseRelayFrame(data)
	var ctrl struct {
		Type string `json:"type"`
	}
	json.Unmarshal(body, &ctrl)
	if perr != nil || gotChan != 0 || ctrl.Type != "peer_hello" {
		t.Fatalf("registration answer: type=%q chan=%d err=%v, want peer_hello on channel 0", ctrl.Type, gotChan, perr)
	}

	open, _ := json.Marshal(map[string]interface{}{"type": "channel_open", "channel_id": chanID, "relay_id": relayID})
	conn.WriteMessage(websocket.BinaryMessage, p2104Frame([]byte(magic)[0], 0, open))
	res, _ := json.Marshal(map[string]interface{}{"name": agentName, "version": "v-test", "os": "linux", "arch": "amd64"})
	env, _ := json.Marshal(map[string]interface{}{"id": "reg-1", "type": "agent_info", "result": json.RawMessage(res)})
	conn.WriteMessage(websocket.BinaryMessage, p2104Frame([]byte(magic)[0], chanID, env))
	return conn
}

// p3019PeerAndForwarder installs the exact pair the defect is about: one
// machine presenting as a peer registration and as a forwarding link, with the
// link carrying a client. Each metadata value is what that producer actually
// emits at registration:
//
//   - the peer registration declares its downstream listener and its host id
//     (internal/relay adoptUpstream: ListenAddr + HostID + ServerID);
//   - the forwarder link declares NO listener of its own — it is an outbound
//     link, not a port (internal/server forward_uplink ForwardMetadata:
//     HostID + ServerID + OwnerListen, never ListenAddr).
func p3019PeerAndForwarder(t *testing.T, srv *Server, peerID, fwdID, childID, hostID string) {
	t.Helper()
	p3001AddSession(srv, peerID, &relayMetadata{
		ListenAddr: "0.0.0.0:7701",
		Version:    "1.20.4",
		HostID:     hostID,
		ServerID:   peerID,
	})
	fwd := p3001AddSession(srv, fwdID, &relayMetadata{
		Version:     "1.20.4",
		HostID:      hostID,
		OwnerListen: "0.0.0.0:7701",
	})
	p3001AddChannel(fwd, 7, childID)
}

// TestP3019_ClientsNestUnderThePeerNode is A2. One machine, two ids: the peer
// node owns the clients, the forwarder id is an alias, and no node keyed by the
// container id holds them.
func TestP3019_ClientsNestUnderThePeerNode(t *testing.T) {
	srv, cleanup := newV1TestServer(t)
	defer cleanup()

	const (
		peerID  = "radxa-e54c"
		fwdID   = "fwd-server-7b2fadc8c3ca"
		childID = "relay/fwd-server-7b2fadc8c3ca/eas1-via-radxa"
		hostID  = "radxa-host-01"
	)
	p3019PeerAndForwarder(t, srv, peerID, fwdID, childID, hostID)

	nodes, edges := p3001Topology(t, srv)

	peer := p3001NodeByID(nodes, peerID)
	if peer == nil {
		t.Fatalf("A2 FAILED: the peer node %q is missing; nodes=%v", peerID, p3001IDs(nodes))
	}

	// The container-id node must not exist as its own node. If it does, it is
	// the defect verbatim (a second box for one machine).
	if leaked := p3001NodeByID(nodes, fwdID); leaked != nil {
		t.Fatalf("A2 FAILED: %q is still a node holding children=%v; a proven one-machine pair is one node",
			fwdID, p3001ChildIDs(leaked))
	}

	// The children are on the PEER id.
	kids := p3001ChildIDs(peer)
	if len(kids) != 1 || kids[0] != childID {
		t.Fatalf("A2 FAILED: %q children=%v, want [%s] — the clients must hang off the peer id, not the container id",
			peerID, kids, childID)
	}

	// And the forwarder id is recorded as an alias of the peer node, so the
	// operator (and any edge) can still address the id the peer forwarded under.
	aliases, _ := peer["aliases"].([]interface{})
	found := false
	for _, a := range aliases {
		if a == fwdID {
			found = true
		}
	}
	if !found {
		t.Fatalf("A2 FAILED: %q aliases=%v does not name %s — the link id must survive as an alias of the peer node",
			peerID, aliases, fwdID)
	}

	// No node anywhere holds the child under the container id: the shape the
	// operator complained about must not exist in any node's children list.
	for _, n := range nodes {
		id, _ := n["id"].(string)
		for _, c := range p3001ChildIDs(n) {
			if c == childID && id != peerID {
				t.Fatalf("A2 FAILED: child %q hangs off %q, want %q", c, id, peerID)
			}
		}
	}

	// The child's `via` names a node that exists (acceptance C of P30-01), so
	// the graph can draw the edge.
	assertEdgesResolve(t, nodes, edges)
	t.Logf("A2: peer %q children=%v aliases=%v forwarder-node-absent=%v",
		peerID, kids, aliases, p3001NodeByID(nodes, fwdID) == nil)
}

// TestP3019_ClientStaysExecutableFromUpstream is A3. The claim "clients remain
// exec-able" is not readable off the topology payload — this drives the real
// HTTP surface with the id the peer node's children carry and requires the
// agent's own output back.
//
// The child id is addressed the way the web client addresses it
// (api/client.ts execCmd: `/agents/${encodeURIComponent(id)}/exec`), because a
// relayed id contains slashes: the unescaped form is a different URL and the
// server answers it as a path it does not serve.
func TestP3019_ClientStaysExecutableFromUpstream(t *testing.T) {
	srv, ts, cleanup := p2104Server(t)
	defer cleanup()

	const (
		peerID  = "radxa-e54c"
		fwdID   = "fwd-server-7b2fadc8c3ca"
		agentID = "eas1"
		hostID  = "radxa-host-01"
	)
	childID := "relay/" + fwdID + "/" + agentID

	// The client arrives on the forwarder link, over a real relay socket, so
	// the channel that carries it is the production path. The link declares the
	// metadata its producer emits (HostID + OwnerListen, no ListenAddr of its
	// own) — without a claim it would correctly refuse to fold, which is a
	// different cell's subject (TestP3001_UnprovenPairStaysTwoNodes).
	relayConn := p3019RelaySocket(t, ts, fwdID, "T", agentID, 7, &ForwardMetadata{
		HostID:      hostID,
		OwnerListen: "0.0.0.0:7701",
	})
	p2105RelayResponder(t, relayConn, "T", 7, agentID, nil)
	p2105WaitRoute(srv, childID, true)

	// The peer registration for the same machine, so the topology folds the
	// link into the peer node and the child is published under the peer id.
	p3001AddSession(srv, peerID, &relayMetadata{
		ListenAddr:  "0.0.0.0:7701",
		Version:     "1.20.4",
		HostID:      hostID,
		OwnerListen: "0.0.0.0:7701",
	})

	nodes, _ := p3001Topology(t, srv)
	peer := p3001NodeByID(nodes, peerID)
	if peer == nil {
		t.Fatalf("A3 precondition: peer node %q missing; nodes=%v", peerID, p3001IDs(nodes))
	}
	kids := p3001ChildIDs(peer)
	if len(kids) != 1 || kids[0] != childID {
		t.Fatalf("A3 precondition: %q children=%v, want [%s]", peerID, kids, childID)
	}

	// The surface under test: the upstream's exec endpoint, on the id the
	// graph just published as a child of the peer node.
	path := "/api/v1/agents/" + url.PathEscape(kids[0]) + "/exec"
	status, body := p2105Post(t, ts, path, `{"command":"hostname","timeout":10}`)
	if status != 200 {
		t.Fatalf("A3 FAILED: exec on the published child id %q: status %d body %s — a node the graph draws must be commandable",
			kids[0], status, body)
	}
	var got struct {
		Data struct {
			Stdout string `json:"stdout"`
		} `json:"data"`
	}
	if err := json.Unmarshal([]byte(body), &got); err != nil {
		t.Fatalf("A3: exec body is not JSON: %s", body)
	}
	if got.Data.Stdout != agentID+"-echo:hostname" {
		t.Fatalf("A3 FAILED: exec on %q returned %q, want the agent's own output %q",
			kids[0], got.Data.Stdout, agentID+"-echo:hostname")
	}
	t.Logf("A3: exec %s → %q (HTTP 200)", path, got.Data.Stdout)
}

// TestP3019_TwoDifferentHostsStayTwoNodes is A5, the negative control. Two
// peers that genuinely are different boxes must render as two nodes: a merge
// that folds on a name, a prefix, or a shared credential fails here.
func TestP3019_TwoDifferentHostsStayTwoNodes(t *testing.T) {
	srv, cleanup := newV1TestServer(t)
	defer cleanup()

	const (
		peerA  = "radxa-e54c"
		peerB  = "radxa-9f21"
		childA = "relay/" + peerA + "/sensor-a"
		childB = "relay/" + peerB + "/sensor-b"
	)
	// Same shared fleet token_fp (p3001AddSession stamps it) and the same
	// forwarder-style naming shape for both — only the machine id differs,
	// which is the one signal that says they are two boxes.
	a := p3001AddSession(srv, peerA, &relayMetadata{ListenAddr: "0.0.0.0:7701", Version: "1.20.4", HostID: "radxa-host-a"})
	p3001AddChannel(a, 3, childA)
	b := p3001AddSession(srv, peerB, &relayMetadata{ListenAddr: "0.0.0.0:7701", Version: "1.20.4", HostID: "radxa-host-b"})
	p3001AddChannel(b, 4, childB)

	nodes, edges := p3001Topology(t, srv)

	na := p3001NodeByID(nodes, peerA)
	nb := p3001NodeByID(nodes, peerB)
	if na == nil || nb == nil {
		t.Fatalf("A5 FAILED: two different hosts collapsed to one node; nodes=%v", p3001IDs(nodes))
	}
	if ka := p3001ChildIDs(na); len(ka) != 1 || ka[0] != childA {
		t.Errorf("A5 FAILED: %q children=%v, want [%s] — host A's client moved", peerA, ka, childA)
	}
	if kb := p3001ChildIDs(nb); len(kb) != 1 || kb[0] != childB {
		t.Errorf("A5 FAILED: %q children=%v, want [%s] — host B's client moved", peerB, kb, childB)
	}
	assertEdgesResolve(t, nodes, edges)
	t.Logf("A5: two hosts stay two nodes: %v / %v", p3001ChildIDs(na), p3001ChildIDs(nb))
}
