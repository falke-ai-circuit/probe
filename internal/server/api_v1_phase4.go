package server

import (
	"encoding/json"
	"net/http"
	"sort"
	"strings"
	"time"

	"github.com/falke-ai-circuit/probe/internal/protocol"
)

// handleV1AgentMode sends a mode_control command to an agent via WebSocket.
// POST /api/v1/agents/{id}/mode
// Body: {"action":"start","mode":"relay","config":{"listen":":7701","upstream":"ws://...","token":"..."}}
func (s *Server) handleV1AgentMode(w http.ResponseWriter, r *http.Request) {
	agentID := r.PathValue("id")
	if agentID == "" {
		http.Error(w, "agent id required", http.StatusBadRequest)
		return
	}

	var req struct {
		Action string          `json:"action"` // "start" or "stop"
		Mode   string          `json:"mode"`   // "serve", "connect", "relay"
		Config json.RawMessage `json:"config"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		http.Error(w, "invalid JSON", http.StatusBadRequest)
		return
	}

	if req.Action == "" || req.Mode == "" {
		http.Error(w, "action and mode are required", http.StatusBadRequest)
		return
	}

	// Build the mode_control protocol message params
	params := mustMarshalRawV1(struct {
		Action string          `json:"action"`
		Mode   string          `json:"mode"`
		Config json.RawMessage `json:"config"`
	}{req.Action, req.Mode, req.Config})

	// Forward to agent and wait for response
	resp, err := s.forwardToAgentWithTimeout(agentID, protocol.TypeModeControl, params, 15*time.Second, "")
	if err != nil {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusBadGateway)
		json.NewEncoder(w).Encode(map[string]interface{}{
			"ok":    false,
			"error": err.Error(),
		})
		return
	}

	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(map[string]interface{}{
		"ok":     true,
		"data":   resp,
		"agent":  agentID,
		"action": req.Action,
		"mode":   req.Mode,
	})
}

// handleV1GetAgentMode returns the current mode status for an agent.
// GET /api/v1/agents/{id}/mode
func (s *Server) handleV1GetAgentMode(w http.ResponseWriter, r *http.Request) {
	agentID := r.PathValue("id")
	if agentID == "" {
		http.Error(w, "agent id required", http.StatusBadRequest)
		return
	}

	// P21-01: this handler used to answer a bare 404 "agent not connected" for
	// an agent the list called active — the same disagreement exec had, one
	// surface over. The predicate names the real state instead.
	if dispatchable, _, reason := s.AgentDispatchability(agentID); !dispatchable {
		http.Error(w, reason, http.StatusNotFound)
		return
	}

	// Return cached mode status from session context (if available)
	// The agent sends mode_status on connect and on mode change
	modeStatus := s.sessions.GetMemory(agentID, "mode_status")

	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(map[string]interface{}{
		"ok":          true,
		"agent":       agentID,
		"connected":   true,
		"mode_status": modeStatus,
	})
}

// handleV1Topology returns the full relay topology tree.
// GET /api/v1/topology
func (s *Server) handleV1Topology(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.v1CheckAuth(w, r, "list"); !ok {
		return
	}
	// Build topology from relay sessions + agent registry
	s.relayMu.RLock()
	relays := make([]*relaySession, 0, len(s.relays))
	for _, rs := range s.relays {
		relays = append(relays, rs)
	}
	s.relayMu.RUnlock()

	// Deterministic order (P30-01), and the order carries a decision: the
	// first registration of a machine becomes its canonical node, so the
	// registration that OWNS A LISTENER must sort first — the stable
	// operator-facing id keeps the node and a link with no listener of its
	// own becomes its alias. Without this the container id could win the
	// node the operator reads.
	//
	// P30-09: this used to rank by the "fwd-" prefix. That is a name, and
	// --relay-id is free-form operator input, so a real listener named
	// fwd-something sorted behind its own alias and lost the node. The
	// ranking is behavioural now: listener first, then the id convention as
	// a fallback for peers that declared no listener, then lexical for a
	// stable total order.
	sort.Slice(relays, func(i, j int) bool {
		li, lj := sessionListens(relays[i]), sessionListens(relays[j])
		if li != lj {
			return li
		}
		fi, fj := isForwarderStyleID(relays[i].relayID), isForwarderStyleID(relays[j].relayID)
		if fi != fj {
			return !fi
		}
		return relays[i].relayID < relays[j].relayID
	})

	// Get all agents from registry
	agents := s.registry.ListAgents()

	// Build nodes and edges
	var nodes []TopologyNode
	var edges []TopologyEdge

	// Server node — always active if server is running
	nodes = append(nodes, TopologyNode{
		ID:      "server",
		Type:    "server",
		Name:    s.addr,
		Active:  true,
		Version: s.version,
	})

	// Relay nodes + their agents.
	//
	// P30-01: this loop used to emit one node per relay session map entry,
	// which is how one machine produced two nodes — the peer registration
	// (`radxa-e54c`) and the forwarder link (`fwd-server-…`) are two
	// sessions. Each session now goes through relayNodeFor, which either
	// folds it into an existing node as an alias (only on a proof, see
	// topology_identity.go) or gives it its own node.
	for _, rs := range relays {
		relayNode, children, mergeInto, confidence := s.relayNodeFor(rs, nodes)

		if mergeInto >= 0 {
			// Proven same machine: the alias is recorded on the canonical
			// node and this session contributes its children there. No
			// second node, no second server→relay edge.
			canonicalID := nodes[mergeInto].ID
			nodes[mergeInto].Aliases = sortUnique(append(nodes[mergeInto].Aliases, relayNode.ID))
			nodes[mergeInto].Aliases = sortUnique(append(nodes[mergeInto].Aliases, relayNode.Aliases...))
			// The proof is authoritative and REPLACES an earlier default:
			// the canonical node was created as IdentityUnknown before this
			// session proved the two ids are one box, so an "only if empty"
			// guard would keep publishing "unknown" forever.
			nodes[mergeInto].IdentityConfidence = confidence
			// Children built above name this session's own id in `via`. Once
			// the session is an alias, every child must name the canonical
			// node instead — otherwise `via` points at an id that is not a
			// node, which is exactly the dangling reference acceptance C
			// forbids (and what Network.tsx would render as a missing parent).
			for i := range children {
				if children[i].Via == relayNode.ID {
					children[i].Via = canonicalID
				}
			}
			// Children are deduped ACROSS sessions, not just within one: the
			// canonical node may already carry a child that this session
			// reports again (a channel it holds plus an advertisement, or two
			// sessions of the same box). Appending blindly emits the same
			// child twice, and the edge loop below emits one edge per entry —
			// measured live as 7 children / 8 edges for 3 distinct agents.
			nodes[mergeInto].Children = appendUniqueChildren(nodes[mergeInto].Children, children)
			continue
		}

		relayNode.Children = appendUniqueChildren(nil, children)
		nodes = append(nodes, relayNode)
		edges = append(edges, TopologyEdge{
			From: "server",
			To:   relayNode.ID,
			Type: "relay",
		})
	}

	// Add edges for relayed agents. This runs after every node exists so an
	// edge can name the canonical parent of a merged node rather than the
	// alias id (acceptance C: no edge names a node that is not in `nodes`).
	aliasParent := aliasParents(nodes)
	for i := range nodes {
		for _, child := range nodes[i].Children {
			parent := nodes[i].ID
			if child.Via != "" {
				if canon, ok := aliasParent[child.Via]; ok {
					parent = canon
				}
			}
			edges = append(edges, TopologyEdge{
				From: parent,
				To:   child.ID,
				Type: "relayed",
			})
		}
	}

	// P30-20: this server's own uplink, read IN PROCESS from the objects that
	// dial it (a configured peer's relay, the forward policy's link). The
	// measured defect: the edge existed only when an operator had typed a
	// second address into --relay-status, so a server with a live link but no
	// flag drew no upstream at all. The reading below needs no flag: a server
	// that dials something already holds the truth.
	//
	// A server that dials NOTHING gets no edge — absence stays absence.
	for _, u := range s.selfUplinks() {
		// P31-153: this is where the LOCAL relay node's aliases are assembled,
		// and until this unit they were assembled nowhere — the node was built
		// bare, so nothing on this graph answered to the id the same hop's
		// forward link registers under (`fwd-…`). The reading carries that id
		// (uplink_self.go: forwarderUplinkReading + the merge in selfUplinks),
		// and publishing it here is the local twin of the merge at :168: one
		// hop, two ids, the node owns one and aliases the other.
		at := -1
		for i := range nodes {
			if nodes[i].ID == u.To {
				at = i
				break
			}
		}
		if at < 0 {
			nodes = append(nodes, TopologyNode{
				ID:      u.To,
				Type:    "relay",
				Name:    u.Name,
				Active:  u.State == "up",
				Version: u.Version,
			})
			at = len(nodes) - 1
		}
		for _, a := range u.Aliases {
			if a == "" || a == nodes[at].ID {
				continue
			}
			nodes[at].Aliases = sortUnique(append(nodes[at].Aliases, a))
		}
		edges = append(edges, TopologyEdge{
			From:        "server",
			To:          u.To,
			Type:        "uplink",
			Upstream:    u.Upstream,
			State:       u.State,
			StateReason: u.StateReason,
			ConnectedAt: u.ConnectedAt,
			Peer:        u.Peer,
			SecState:    u.SecState,
		})
	}

	// P21-03, retained: the loopback relay-status read an operator points at
	// with --relay-status / PROBE_RELAY_STATUS. It answers a DIFFERENT question
	// from the reading above — it reports a relay process this server does not
	// own (a sidecar relay it forwards through) — so it is additive, not a
	// replacement. The read is bounded (uplinkStatusTimeout); the previous
	// snapshot is retained on failure so a dead link is degraded and named.
	//
	// Skipped when the in-process reading already covered this address: one
	// link published twice is the duplication this family of units removes.
	if edgeAddr, st, err := s.uplinkSnapshot(); edgeAddr != "" && !s.uplinkEdgePublished(edges, edgeAddr) {
		to := "relay:" + edgeAddr
		state := "down"
		reason := ""
		connectedAt := ""
		var peer *peerIdentity
		if st != nil {
			if st.RelayID != "" {
				to = st.RelayID
			}
			connectedAt = st.Upstream.ConnectedAt
			if st.Upstream.Peer != nil {
				p := *st.Upstream.Peer
				peer = &p
			}
			if st.Upstream.State == "up" {
				state = "up"
			} else {
				reason = st.Upstream.LastError
			}
		}
		if err != nil {
			state = "down"
			reason = err.Error()
		} else if state == "down" && reason == "" {
			reason = "relay reports upstream state=down with no error text"
		}

		// A relay that also registered upstream to this server already has a
		// node; a second node with the same id would render as two boxes and
		// split the graph's edges. The edge is still emitted either way.
		known := make(map[string]bool, len(nodes))
		for _, n := range nodes {
			known[n.ID] = true
		}
		if !known[to] {
			uplinkNode := TopologyNode{
				ID:      to,
				Type:    "relay",
				Name:    to,
				Active:  state == "up",
				Version: "",
			}
			if peer != nil {
				uplinkNode.Version = peer.Version
				if peer.Name != "" {
					uplinkNode.Name = peer.Name
				}
			}
			nodes = append(nodes, uplinkNode)
		}
		edges = append(edges, TopologyEdge{
			From:        "server",
			To:          to,
			Type:        "uplink",
			Upstream:    legacyUplinkURL(edgeAddr, st),
			State:       state,
			StateReason: reason,
			ConnectedAt: connectedAt,
			Peer:        peer,
		})
	}

	// Direct agents (not behind a relay)
	s.mu.RLock()
	connMap := make(map[string]bool, len(s.conns))
	for id := range s.conns {
		connMap[id] = true
	}
	s.mu.RUnlock()

	// P30-16: a dialling server now runs a host agent under the SAME id the
	// upstream lists it by, so the peer node above already carries this id. A
	// second node with that id renders as two boxes for one host and splits the
	// graph's edges (the same defect P30-01 removed for sessions). The peer node
	// IS the host, and it is now commandable: the operator clicks it, the id is
	// an agent id, and the agent detail page resolves it. So the direct-agent
	// node is dropped when the id is already on the graph, and every other
	// direct agent is emitted exactly as before.
	//
	// P31-153: "on the graph" is the TREE, not the top-level array. A child
	// of a relay node is a node the operator reads (Network.tsx flattens
	// children, and acceptance C counts them), so a map built from top-level
	// ids alone reports such an agent absent and the mirror loop below
	// re-emits it as a second node with a second relayed parent. The comment
	// on that loop states the rule — "a direct registration, or a child of a
	// relay node" — and this loop is what makes the statement true.
	knownNode := make(map[string]bool, len(nodes))
	for _, n := range nodes {
		knownNode[n.ID] = true
		for _, c := range n.Children {
			if c.ID != "" {
				knownNode[c.ID] = true
			}
		}
	}

	for _, agentInfo := range agents {
		// Skip relayed agents (they start with "relay/")
		if strings.HasPrefix(agentInfo.AgentID, "relay/") {
			continue
		}
		// P30-16: already on the graph as a peer/relay node (a dialling
		// server's host agent). Its own node carries the id.
		if knownNode[agentInfo.AgentID] {
			continue
		}
		node := TopologyNode{
			ID:      agentInfo.AgentID,
			Type:    "agent",
			Name:    agentInfo.Name,
			Version: agentInfo.Version,
			Active:  connMap[agentInfo.AgentID],
		}
		// P33-19: the agent declared it runs a probe server on its host.
		node.ServerRole = agentInfo.ServerRole
		// Include forward policy if set (Step 11)
		policy := s.GetForwardPolicy(agentInfo.AgentID)
		if policy != "" && policy != "relay" {
			node.ForwardPolicy = policy
		}
		nodes = append(nodes, node)
		// P31-153: keep the "already on the graph" map current — the mirror
		// loop below asks it, and a map snapshotted before this append says a
		// directly-registered agent is absent, which is how one agent that is
		// also forwarded upstream got a second node.
		knownNode[agentInfo.AgentID] = true
		edges = append(edges, TopologyEdge{
			From: "server",
			To:   agentInfo.AgentID,
			Type: "direct",
		})
	}

	// P21-04: the read-only mirror. A forwarded agent stays visible to this
	// server's UI as relayed=true with the link that carries it, and the edge
	// is named relayed rather than direct. It has no connection and no write
	// path: it renders state, it does not accept commands.
	//
	// P31-153: two rules, both already stated elsewhere in this handler —
	// one host, one node (P30-01 / P30-16).
	//
	//   - An agent that is ALREADY on the graph (a direct registration, or a
	//     child of a relay node) is visible with its true parent. The mirror
	//     record is this server's bookkeeping of the link that carries it
	//     upstream, not a second agent: measured on Radxa as nodes
	//     [server, srv-5d0d34e2, balrog-win, balrog-win] for ONE agent that
	//     connects here and is forwarded through one local relay hop.
	//   - When the agent is NOT otherwise on the graph the mirror node is its
	//     only representation, so its `from` must be a node id. The link id
	//     folds through the alias map (the hop's node carries it — see the
	//     uplink loop above), and if the link has never declared an id the edge
	//     names this server, which is where the link is held: a mirror must not
	//     invent a parent that is not in `nodes`.
	aliasParent = aliasParents(nodes)
	for _, m := range s.MirroredAgents() {
		if knownNode[m.AgentID] {
			continue
		}
		from := m.Via
		if canon, ok := aliasParent[m.Via]; ok {
			from = canon
		}
		if !knownNode[from] {
			from = "server"
		}
		nodes = append(nodes, TopologyNode{
			ID:      m.AgentID,
			Type:    "agent",
			Name:    m.AgentID,
			Relayed: true,
			Via:     m.Via,
			Active:  m.UpstreamLive,
		})
		knownNode[m.AgentID] = true
		edges = append(edges, TopologyEdge{
			From: from,
			To:   m.AgentID,
			Type: "relayed",
		})
	}

	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(map[string]interface{}{
		"ok": true,
		"data": map[string]interface{}{
			"nodes": nodes,
			"edges": edges,
		},
	})
}

// aliasParents indexes every node id a node answers to as an ALIAS onto the
// node's canonical id, so an edge that names the alias can be drawn from the
// node the operator reads (acceptance C: no edge names an id that is not in
// `nodes`).
//
// It is called twice in handleV1Topology because the graph grows in stages: the
// relay-child edges are emitted before this server's own uplink nodes exist, and
// the mirror edges after (P31-153) — a map built once would miss the aliases the
// uplink loop publishes.
func aliasParents(nodes []TopologyNode) map[string]string {
	out := make(map[string]string, len(nodes))
	for _, n := range nodes {
		for _, a := range n.Aliases {
			if a != "" && a != n.ID {
				out[a] = n.ID
			}
		}
	}
	return out
}

// mustMarshalRawV1 marshals a value to json.RawMessage (for API v1 handlers).
func mustMarshalRawV1(v interface{}) json.RawMessage {
	data, _ := json.Marshal(v)
	return data
}

// handleV1ForwardPolicy sets or gets the forward policy for an agent (Step 11).
// POST /api/v1/agents/{id}/forward-policy
// Body: {"action":"relay|local"}
// GET /api/v1/agents/{id}/forward-policy
func (s *Server) handleV1ForwardPolicy(w http.ResponseWriter, r *http.Request) {
	agentID := r.PathValue("id")
	if agentID == "" {
		http.Error(w, "agent id required", http.StatusBadRequest)
		return
	}

	if r.Method == http.MethodGet {
		policy := s.GetForwardPolicy(agentID)
		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(map[string]interface{}{
			"ok":     true,
			"agent":  agentID,
			"policy": policy,
		})
		return
	}

	if r.Method == http.MethodPost {
		var req struct {
			Action string `json:"action"` // "relay", "relay_all" or "local"
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			http.Error(w, "invalid JSON", http.StatusBadRequest)
			return
		}
		// P22-06: all three actions run the same path — setter validation,
		// persistence and the live uplink application (forward_toggle.go).
		// A policy that only persisted could never take effect mid-run: the
		// toggle closes/opens the exact upstream channel the agent owns.
		s.handleV1ForwardPolicySet(w, agentID, req.Action)
		return
	}

	http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
}

// handleV1ListForwardPolicies returns all forward policies (Step 11).
// GET /api/v1/forward-policies
func (s *Server) handleV1ListForwardPolicies(w http.ResponseWriter, r *http.Request) {
	policies := s.GetForwardPolicies()
	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(map[string]interface{}{
		"ok":       true,
		"policies": policies,
		"count":    len(policies),
	})
}

// handleV1ReconfigureAll broadcasts a reconfigure command to ALL connected agents.
// POST /api/v1/reconfigure
// Body: {"server_url":"ws://new-server:80/ws","token":"optional-new-token"}
// This enables mass migration when the server IP changes — all agents reconnect
// to the new address, and their local config files are updated.
func (s *Server) handleV1ReconfigureAll(w http.ResponseWriter, r *http.Request) {
	var req struct {
		ServerURL string `json:"server_url"`
		Token     string `json:"token,omitempty"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		http.Error(w, "invalid JSON", http.StatusBadRequest)
		return
	}
	if req.ServerURL == "" {
		http.Error(w, "server_url is required", http.StatusBadRequest)
		return
	}

	params := mustMarshalRawV1(struct {
		ServerURL string `json:"server_url"`
		Token     string `json:"token,omitempty"`
	}{req.ServerURL, req.Token})

	// Get all connected agents
	agents := s.registry.ListAgents()
	results := make([]map[string]interface{}, 0, len(agents))

	for _, agentInfo := range agents {
		// Skip relayed agents and inactive ones
		if strings.HasPrefix(agentInfo.AgentID, "relay/") || agentInfo.Status != "active" {
			continue
		}

		// Send reconfigure with short timeout (fire and forget — agent will disconnect)
		_, err := s.forwardToAgentWithTimeout(agentInfo.AgentID, protocol.TypeReconfigure, params, 5*time.Second, "")

		result := map[string]interface{}{
			"agent":  agentInfo.AgentID,
			"status": "sent",
		}
		if err != nil {
			result["status"] = "error"
			result["error"] = err.Error()
		}
		results = append(results, result)
	}

	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(map[string]interface{}{
		"ok":      true,
		"data":    results,
		"count":   len(results),
		"new_url": req.ServerURL,
	})
}

// handleV1ReconfigureAgent reconfigures a single agent.
// POST /api/v1/agents/{id}/reconfigure
// Body: {"server_url":"ws://new-server:80/ws","token":"optional-new-token"}
func (s *Server) handleV1ReconfigureAgent(w http.ResponseWriter, r *http.Request) {
	agentID := r.PathValue("id")
	if agentID == "" {
		http.Error(w, "agent id required", http.StatusBadRequest)
		return
	}

	var req struct {
		ServerURL string `json:"server_url"`
		Token     string `json:"token,omitempty"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		http.Error(w, "invalid JSON", http.StatusBadRequest)
		return
	}
	if req.ServerURL == "" {
		http.Error(w, "server_url is required", http.StatusBadRequest)
		return
	}

	params := mustMarshalRawV1(struct {
		ServerURL string `json:"server_url"`
		Token     string `json:"token,omitempty"`
	}{req.ServerURL, req.Token})

	resp, err := s.forwardToAgentWithTimeout(agentID, protocol.TypeReconfigure, params, 10*time.Second, "")
	if err != nil {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusBadGateway)
		json.NewEncoder(w).Encode(map[string]interface{}{
			"ok":    false,
			"error": err.Error(),
		})
		return
	}

	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(map[string]interface{}{
		"ok":    true,
		"data":  resp,
		"agent": agentID,
	})
}
