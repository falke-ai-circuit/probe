package server

// P30-01 — topology identity: one node per upstream server.
//
// The measured defect (OVH, v1.20.4, 2026-11-29): a machine that reaches this
// server as a PEER (relay id `radxa-e54c`) and ALSO forwards clients under
// relay_all (forwarder id `fwd-server-7b2fadc8c3ca`) appeared as TWO relay
// nodes. The children hung off the container-id one, so the operator-facing
// node showed children=0 and looked like a server that advertises nothing.
//
// This file holds the part of the fix that must not be got wrong: the identity
// proof. A merge is a claim that two ids are one machine, and a wrong merge is
// worse than the duplication it replaces — it hides a real second host behind
// an alias. So proof is required, and it is required to be EXPLICIT:
//
//	explicit  the registration carries ServerID naming an id this topology
//	          already lists. The peer said "I am that node"; nothing is
//	          inferred from timing, address, or naming.
//	host-id   both registrations carry the same non-empty HostID (the machine
//	          id the process declared for itself) AND at least one of them is
//	          a forwarder-style link (no listener of its own), so the two
//	          claims agree on the box without hiding a port. Two relays that
//	          each own their listener stay two nodes even on one box — see
//	          hostIDMayProve.
//	unknown   no claim at all. Both nodes stay, each labelled unknown, so the
//	          operator can see "these might be one machine, we cannot prove it"
//	          instead of being shown a merge that was a guess.
//
// token_fp is deliberately NOT a merge signal. Measured on OVH today: every
// relay id presents token_fp 7b30e8dd with scope "shared" — the fingerprint
// names the fleet credential, not the node (relay_identity.go:194 says so).
// Merging on it would have collapsed radxa-relay, radxa-relay-443, radxa-e54c
// and fwd-server-7b2fadc8c3ca into ONE node: four distinct listeners, two
// distinct ports, hidden behind one box. A per-node scope fingerprint IS a
// node identity, so that case merges — see claimFromSession.

import (
	"encoding/json"
	"fmt"
	"log"
	"net"
	"os"
	"sort"
	"strconv"
	"strings"

	"github.com/falke-ai-circuit/probe/internal/relay"
)

// Identity confidence values, published on every relay node so the operator can
// tell a proven single node from two boxes that merely share a name.
const (
	IdentityExplicit = "explicit"
	IdentityHostID   = "host-id"
	IdentityUnknown  = "unknown"
)

// maxAdvertisedChildren bounds what one peer may claim. An advertisement is
// peer-supplied input rendered into an operator's browser, so it is capped the
// same way a link is: a peer claiming 100k children is either broken or
// hostile, and either way the endpoint must not try to render it.
const maxAdvertisedChildren = 2000

// capAdvertisement bounds a peer's claim to maxAdvertisedChildren before it is
// recorded, and names the excess in the log.
//
// Truncation, not refusal: a refused claim would leave the peer with advSeen
// false, which topology renders exactly like a relay too old to advertise — the
// indistinguishability F2 exists to remove. So the peer's claim of "I advertise"
// survives (advertises stays true) and the count published is what the server
// actually renders. The excess is never silent: it is logged, named, numbered.
func capAdvertisement(relayID string, children []AdvertisedChild) []AdvertisedChild {
	if len(children) <= maxAdvertisedChildren {
		return children
	}
	log.Printf("[server] relay %s: advertised_children capped: %d entries exceeds limit %d — rendering the first %d",
		relayID, len(children), maxAdvertisedChildren, maxAdvertisedChildren)
	return children[:maxAdvertisedChildren]
}

// AdvertisedChild is the wire type from internal/relay, aliased here so this
// package names it without a second definition. One struct, one JSON shape:
// a duplicate would be the drift the file header warns about, and the relay
// package is where the registration metadata that carries it is defined.
type AdvertisedChild = relay.AdvertisedChild

// TopologyNode is one node of GET /api/v1/topology. Package-level (P30-01) so
// the identity resolver and the handler share one type instead of two shapes
// that can drift.
//
// Every field that existed before this unit keeps its name and meaning:
// Network.tsx transformTopology reads id/name/version/type/active/via/relayed
// and flattens children; AgentDetail reads the same. The P30-01 additions
// (aliases, identity_confidence, advertises, advertised_children, forwarded)
// are additive.
type TopologyNode struct {
	ID   string `json:"id"`
	Type string `json:"type"` // "server", "relay", "agent"
	// P33-19: an agent node that declared it runs on a probe-server host
	// (`probe serve`). The graph paints it with the server glyph while its
	// type stays "agent" — the edge/child contract is unchanged.
	ServerRole    bool           `json:"server_role,omitempty"`
	Name          string         `json:"name"`
	Version       string         `json:"version,omitempty"`
	Modes         string         `json:"modes,omitempty"`
	Relayed       bool           `json:"relayed,omitempty"`
	Via           string         `json:"via,omitempty"` // P21-04: relay id for a mirrored agent
	Active        bool           `json:"active"`
	ForwardPolicy string         `json:"forward_policy,omitempty"` // Step 11: "relay" or "local"
	Children      []TopologyNode `json:"children,omitempty"`

	// P30-01. Aliases are the other ids this same machine registered under
	// (a forwarder's link id beside the peer's relay id). They are ids, not
	// nodes: an operator (and the edge list) addresses the canonical one.
	Aliases []string `json:"aliases,omitempty"`
	// IdentityConfidence says how the canonical id was chosen: explicit,
	// host-id, or unknown. Absent on the server node and on agents.
	IdentityConfidence string `json:"identity_confidence,omitempty"`
	// HostID is the machine id this node declared for itself. Published so
	// the operator can re-derive the host-id merge without the server's
	// help; empty means the peer declared no machine id at all.
	HostID string `json:"host_id,omitempty"`
	// Advertises reports whether this peer SUPPORTS advertising: true when it
	// sent an advertisement at all. nil = no claim (an older peer). Read it
	// with AdvertisedChildren: true+0 is "advertises nothing", absent is "too
	// old to advertise" — which is the distinction the brief asks for, and it
	// only exists because the count is a pointer that survives zero.
	Advertises *bool `json:"advertises,omitempty"`
	// AdvertisedChildren is the size of the advertised set as the peer
	// reported it. A pointer, not an int: omitempty on an int would silently
	// drop the zero and make "claims none" indistinguishable from "old peer".
	AdvertisedChildren *int `json:"advertised_children,omitempty"`
	// Forwarded is meaningful on a CHILD only: true when that agent's
	// traffic is relayed to this server, false when it is local-only on the
	// peer. nil elsewhere, so it never claims a meaning it does not have.
	Forwarded *bool `json:"forwarded,omitempty"`

	// P31-22: what the peer CLAIMED this channel carries, on the existing
	// diagnostics surface (GET /api/v1/topology). Read by an operator, never by
	// a decision — the node's ID above is still vc.agentID, built by this
	// server, and a claim that names something else does not move it.
	//
	// Omitted when the peer made no claim, so a pre-P31-22 relay renders
	// exactly as before. `claimed_agent_id` may differ from `id`; that
	// difference IS the information, and it is displayed rather than acted on.
	ClaimedAgentID  string `json:"claimed_agent_id,omitempty"`
	ClaimedMinterID string `json:"claimed_minter_id,omitempty"`
	ClaimedRouteV   int    `json:"claimed_route_v,omitempty"`

	// P31-23: what the configured posture made of that claim. Emitted ONLY
	// when a posture other than `off` actually compared it, so the default
	// deployment's node is byte-identical to P31-22's. A verified node with no
	// mismatch key is a claim that agreed; `claimed_route_mismatch` carries the
	// named code (AGENT_ROUTE_ID_MISMATCH) when it did not — and under `warn`
	// the node is still a child, which is the whole point of the posture.
	ClaimedRouteVerified bool   `json:"claimed_route_verified,omitempty"`
	ClaimedRouteMismatch string `json:"claimed_route_mismatch,omitempty"`

	// ListenAddr is the listener this relay's own registration declared,
	// carried on the node so the identity decision can be made
	// behaviourally for a node built in an earlier pass of the same
	// request (P30-09). It is NOT published: json:"-" keeps the endpoint's
	// shape unchanged — the operator already reads the port in `modes`,
	// and a second copy on the wire would be two truths to keep in sync.
	ListenAddr string `json:"-"`
}

// TopologyEdge is one edge of GET /api/v1/topology.
type TopologyEdge struct {
	From string `json:"from"`
	To   string `json:"to"`
	Type string `json:"type"` // "direct", "relay", "relayed", "uplink"
	// P21-03: the uplink edge is stateful. A down uplink stays present
	// with a named reason and the last known peer — a failure that
	// renders as "nothing here" is the defect this fixes.
	State       string        `json:"state,omitempty"`
	StateReason string        `json:"state_reason,omitempty"`
	ConnectedAt string        `json:"connected_at,omitempty"`
	Peer        *peerIdentity `json:"peer,omitempty"`
	// P30-20: the ws(s):// URL this server dials for an uplink edge. The
	// measured defect was that the network view named no upstream at all, and
	// a node label alone does not answer "where does this server go" — the
	// address does. Emitted only on `type:"uplink"` edges; absent everywhere
	// else, so no other edge changes shape.
	Upstream string `json:"upstream,omitempty"`
	// P31-40: what the link behind this edge ACTUALLY negotiated —
	// "sealed" or "plaintext". Emitted only on `type:"uplink"` edges, and only
	// when the reading has a value, so no other edge changes shape and an
	// unnegotiated edge stays silent rather than claiming a posture.
	SecState string `json:"sec_state,omitempty"`
}

// identityClaim is what one registration asserts about the machine it runs on.
type identityClaim struct {
	// SelfID is the id this registration presents — the relay id the session
	// is keyed by. It names the registration; it does not decide whether an
	// equal HostID may prove a merge. That is decided by the listener the
	// registration declared (ListenAddr) — see hostIDMayProve. (P30-09: an
	// earlier revision said the id's shape decided this, which is how a real
	// listener named fwd-* was folded away.)
	SelfID string
	// ServerID is the peer's own declaration of which server it is. When it
	// names an id already in the topology, the two registrations are one
	// node by definition: the peer said so.
	ServerID string
	// HostID is the machine id the process declared. Equal non-empty values
	// from two registrations are two processes on one box — which is NOT by
	// itself a merge: two relays on one box are two listeners, and folding
	// them hides one. See hostIDMayProve.
	HostID string
	// TokenFP plus its scope is the credential identity. Only a per-node
	// fingerprint names one node; a shared one names the fleet and is
	// therefore not evidence of anything (see the file header).
	TokenFP      string
	TokenFPScope string
	// ListenAddr is the address this registration declared it serves
	// downstream, as sent in the registration metadata. It is the
	// BEHAVIOURAL signal hostIDMayProve uses (P30-09): a registration that
	// carries one owns a port, and equal HostID may not hide it. Empty is
	// honest absence — a forwarder link has no listener to declare, and a
	// relay too old to send the field has none to compare — which is why
	// the naming fallback still exists for that case alone.
	ListenAddr string
	// OwnerListen is the listener this registration says it BELONGS TO,
	// not one it serves (P30-10). A forwarder link has no port of its own
	// and cannot name a listener through ListenAddr without claiming one;
	// this field carries the same fact without making that claim. It is
	// consulted only to break an ambiguity between same-host candidates —
	// see mergeProof — never to prove a merge on its own.
	OwnerListen string
}

// hostIDMayProve decides whether two registrations that agree on HostID may be
// folded into one node. An equal HostID alone is not enough: two relays on one
// box are two independent listeners on different ports, and rendering them as
// one node with an alias hides a listener from the operator (measured shape:
// radxa-relay on :7701 and radxa-relay-443 on :443, same hostname).
//
// HostID is therefore only evidence in these two cases:
//
//   - one side owns NO LISTENER. That is the doctrine stated behaviourally:
//     an outbound link that owns no independent listener, so folding it into
//     the peer registration that already names the machine hides no port.
//     This is the fold P30-01 exists to make. The test is ownsListener —
//     the ListenAddr the registration carried — NOT the shape of the id.
//     (P30-09: the id spelling used to carry this and it was reachable-wrong.
//     cmd/probe/relay.go --relay-id is free-form operator input that becomes
//     the node id, so a listener operator-named "fwd-something" was folded
//     away and lost its port. A name is not behaviour.)
//   - neither side carries a distinct server identity at all, so no listener
//     exists to hide. A registration's server identity is the ServerID it
//     declares, else the id it registers under. Both sides declaring their
//     own id therefore never reach here, and the clause is the explicit
//     statement of the safe remainder rather than a path the tree takes.
//
// Two registrations that each declare their own server identity and disagree
// must never merge on HostID — that is precisely the case where the claim is
// least valid, and the previous fall-through fired exactly there.
func hostIDMayProve(claim identityClaim, node TopologyNode) bool {
	// Behaviour first: a present listener on either side means that side is
	// a real server with a port of its own, and no HostID equality may hide
	// it. This is checked BEFORE any id shape, so a name can never override
	// a listener.
	selfListens := claim.Listens()
	nodeListens := ownsListener(node)
	if selfListens || nodeListens {
		// Both own a listener: two ports, two nodes. One owns one: the
		// other is an outbound link FROM this box, which is the fold.
		return selfListens != nodeListens
	}
	// Neither side reports a listener. Where the wiring gives no behavioural
	// signal at all (a peer too old to send listen_addr, or the in-process
	// seams that build sessions without one), the naming convention is the
	// only evidence left and survives as a FALLBACK — never as an override:
	// it is unreachable whenever either side carried a listener, above.
	if isForwarderStyleID(claim.SelfID) || isForwarderStyleID(node.ID) {
		return true
	}
	selfServer := claim.ServerID
	if selfServer == "" {
		selfServer = claim.SelfID
	}
	// The existing node's declared identity is the id it registered under:
	// that is the server id the topology lists it by.
	nodeServer := node.ID
	return selfServer == "" && nodeServer == ""
}

// ownsListener reports whether a topology node's registration carried a
// listen address, i.e. whether this peer serves its own downstream port. The
// signal is read off the node itself (relayNodeFor stamps it from the
// registration metadata), so the predicate works for a node built in an
// earlier pass of the same request — mergeProof compares against nodes that
// were already appended.
func ownsListener(node TopologyNode) bool {
	return strings.TrimSpace(node.ListenAddr) != ""
}

// Listens reports whether the registration behind this claim declared a
// listener of its own. This is the behavioural half of hostIDMayProve; it is a
// method so the predicate has one definition rather than a second, divergent
// copy of the field comparison.
func (c identityClaim) Listens() bool {
	return strings.TrimSpace(c.ListenAddr) != ""
}

// mergeProof decides whether claim identifies the same machine as an existing
// node. It returns the canonical id to merge into, the confidence to publish,
// and whether a merge is proven at all. A false return is a first-class answer:
// the caller keeps both nodes.
func mergeProof(claim identityClaim, existing []TopologyNode) (canonical, confidence string, proven bool) {
	if claim.ServerID != "" {
		for _, n := range existing {
			// P39-01: a relay that claims server_role is published as
			// type "server" but is still a peer registration a later
			// forwarder link must fold into.
			if n.Type != "relay" && n.Type != "server" {
				continue
			}
			if n.ID == claim.ServerID || containsString(n.Aliases, claim.ServerID) {
				return n.ID, IdentityExplicit, true
			}
		}
		// P30-11: the claim NAMED its server and this topology does not list
		// that name. For such a registration the name IS its attribution, and
		// the named server is absent, so there is nothing to attribute it to.
		// Falling through to HostID here is exactly the defect this unit
		// removes: on a box with two listener servers the host-id guess
		// credits the :443 server's forwarded client to the :7701 server —
		// wrong, and invisible. Keeping its own node is the honest answer.
		// P41-13: a server registration naming ITSELF is not an orphan
		// attribution — its node is being built by this very call, and the
		// upstream does not list it yet. Keep the own node silently; only a
		// forwarder naming a MISSING server is the repeat-warning defect.
		if claim.ServerID == claim.SelfID {
			return "", "", false
		}
		log.Printf("[server] topology: %s declares server_id %q and no relay node carries that name — keeping its own node instead of merging on host_id %q",
			claim.SelfID, claim.ServerID, claim.HostID)
		return "", "", false
	}
	if claim.HostID == "" {
		return "", "", false
	}
	// P30-11 guard: collect EVERY node the host-id claim could fold into
	// before answering. The previous body returned the FIRST match, which is
	// a guess dressed as a proof whenever more than one same-host relay node
	// exists (measured: two listeners on one box, both same-host, both
	// acceptable to hostIDMayProve, first one takes every link). One
	// candidate is a proof; two are an ambiguity, and an ambiguity is
	// refused — two nodes is correct-and-ugly, a wrong fold is
	// incorrect-and-invisible.
	candidate := ""
	matches := 0
	rejected := ""
	var candidates []TopologyNode
	for _, n := range existing {
		if (n.Type != "relay" && n.Type != "server") || n.HostID != claim.HostID {
			continue
		}
		// Equal HostID is necessary, not sufficient: see hostIDMayProve.
		// A pair that fails here is not a candidate at all.
		if !hostIDMayProve(claim, n) {
			continue
		}
		if matches == 0 {
			candidate = n.ID
		} else if rejected == "" {
			rejected = n.ID
		}
		matches++
		candidates = append(candidates, n)
	}
	if matches == 0 {
		return "", "", false
	}
	if matches > 1 {
		// P30-10: more than one same-host node could own this registration.
		// Before refusing, use the attribution the registration itself
		// carries: a link that declares the listener it runs beside is
		// narrowed to the candidate serving that port. HostID proves the
		// BOX; only a declared port can say WHICH listener, and the port is
		// the part an upstream can check against addresses it already
		// lists. A declaration that does not resolve to exactly one
		// candidate is still an ambiguity — refused, both nodes stay.
		if narrowed, ok := narrowByOwnerListen(claim.OwnerListen, candidates); ok {
			log.Printf("[server] topology: %s declares host_id %q and %d candidates (%s, %s); owner_listen %q names %s — folding into the listener it declared",
				claim.SelfID, claim.HostID, matches, candidate, rejected, claim.OwnerListen, narrowed)
			return narrowed, IdentityHostID, true
		}
		log.Printf("[server] topology: %s declares host_id %q and %d relay nodes on that host could own it (%s, %s, ...) with no listener on the claim — refusing the merge, both nodes stay",
			claim.SelfID, claim.HostID, matches, candidate, rejected)
		return "", "", false
	}
	return candidate, IdentityHostID, true
}

// narrowByOwnerListen picks the single candidate whose declared listener is the
// port ownerListen names. ok=false means the declaration did not resolve —
// either the registration declared no owner, or the declared port matches no
// candidate, or it matches more than one. None of those is evidence, so the
// caller refuses the merge rather than choosing one.
//
// Comparison is by PORT, not by string: one listener reaches the upstream as
// "0.0.0.0:7701" and the same listener can be declared as "10.0.0.5:7701",
// "localhost:7701" or a dialable hostname. The port is the part that
// identifies the listener on one box, and the box is already proven by
// HostID — comparing whole strings would refuse the fold on a spelling.
func narrowByOwnerListen(ownerListen string, candidates []TopologyNode) (string, bool) {
	wantPort, ok := listenerPort(ownerListen)
	if !ok {
		return "", false
	}
	found := ""
	n := 0
	for _, c := range candidates {
		port, ok := listenerPort(c.ListenAddr)
		if !ok || port != wantPort {
			continue
		}
		found = c.ID
		n++
	}
	if n != 1 {
		return "", false
	}
	return found, true
}

// listenerPort extracts the port from a listen address in any of the spellings
// this tree produces: "0.0.0.0:7701", "127.0.0.1:7701", "host:7701",
// "ws://host:7701/ws", "[::]:7701". ok=false means there is no port to compare
// — a bare host, an empty string, a malformed value — and a listener with no
// port cannot be the one a declaration named.
//
// Deliberately NOT servers.go:portOf. That helper's scheme stripping is
// defective (its inner TrimPrefix is applied to the result of the outer one, so
// it strips raw against itself and only ever succeeds for a "ws://" prefix —
// portOf("0.0.0.0:7701") returns (0,false)). Repairing it in place would change
// dialableAddrParts' D3 translation: a plain "localhost:7700" bind would start
// returning "localhost:7700" as the dialable address instead of the hostname
// form, which is a wire-visible change to /api/v1/servers and not this unit's
// to make. So this unit carries its own extractor and the portOf defect is
// reported as carried.
func listenerPort(raw string) (int, bool) {
	v := strings.TrimSpace(raw)
	for _, scheme := range []string{"ws://", "wss://", "http://", "https://"} {
		v = strings.TrimPrefix(v, scheme)
	}
	v = strings.TrimSuffix(v, "/ws")
	v = strings.TrimSuffix(v, "/")
	_, portStr, err := net.SplitHostPort(v)
	if err != nil {
		return 0, false
	}
	n, err := strconv.Atoi(portStr)
	if err != nil || n <= 0 {
		return 0, false
	}
	return n, true
}

// containsString reports whether list holds want. Small and local: the lists
// here are single digits, and importing slices for it would be noise.
func containsString(list []string, want string) bool {
	for _, v := range list {
		if v == want {
			return true
		}
	}
	return false
}

// sortUnique returns list sorted with duplicates removed. Alias order must be
// stable across polls or the UI re-renders on every refresh.
func sortUnique(list []string) []string {
	if len(list) == 0 {
		return nil
	}
	seen := make(map[string]bool, len(list))
	out := make([]string, 0, len(list))
	for _, v := range list {
		if v == "" || seen[v] {
			continue
		}
		seen[v] = true
		out = append(out, v)
	}
	sort.Strings(out)
	return out
}

// advertisedChildrenFrame builds the control frame a server sends its upstream
// so the upstream can show this server's own clients under this server's node.
// It travels on control channel 0 of the existing registration socket: no
// second connection, no polling.
func advertisedChildrenFrame(serverID, hostID string, children []AdvertisedChild) ([]byte, error) {
	if children == nil {
		children = []AdvertisedChild{}
	}
	return json.Marshal(struct {
		Type       string            `json:"type"`
		ServerID   string            `json:"server_id,omitempty"`
		HostID     string            `json:"host_id,omitempty"`
		Children   []AdvertisedChild `json:"children"`
		Advertises bool              `json:"advertises"`
	}{
		Type:       "advertised_children",
		ServerID:   serverID,
		HostID:     hostID,
		Children:   children,
		Advertises: true,
	})
}

// ownHostID is the machine id this server declares for itself. Sourced from
// the hostname: it is a claim about the box, not a secret, and an empty value
// would be a claim that cannot be compared (so it is never sent empty by a
// server that has a hostname).
func (s *Server) ownHostID() string {
	if s.hostID != "" {
		return s.hostID
	}
	h, _ := os.Hostname()
	return h
}

// ownListenAddr is the downstream listener THIS server serves, as a forwarder
// link declares it (P30-10). It is the address peers are told (advertised when
// set, else the bind translated to something dialable), because that is the
// address the upstream will have seen this server announce — the only spelling
// of its own port it can match. Empty means this server cannot name its
// listener (no bind configured, or a bind with no port): no claim, and the
// upstream then refuses an ambiguous host-id merge instead of guessing.
func (s *Server) ownListenAddr() string {
	s.uplinkMu.RLock()
	advertised, bind := s.advertisedAddr, s.addr
	s.uplinkMu.RUnlock()
	return dialableAddr(advertised, bind)
}

// ownAdvertisedChildren is what this server reports about its own directly
// connected agents:
//   - a DIRECT connection is this server's own client: forwarded=false, it
//     reaches nothing above us;
//   - a mirrored record is an agent this server forwarded upstream:
//     forwarded=true.
//
// Agents behind a downstream relay are NOT advertised: they belong to that
// relay's node, and listing them here would move another server's clients onto
// this one — the same duplication in the opposite direction.
func (s *Server) ownAdvertisedChildren() []AdvertisedChild {
	out := make([]AdvertisedChild, 0, 8)
	seen := make(map[string]bool)

	s.mu.RLock()
	for id := range s.conns {
		if strings.HasPrefix(id, "relay/") || seen[id] {
			continue
		}
		seen[id] = true
		child := AdvertisedChild{ID: id, Name: id}
		if rec, err := s.registry.GetHealth(id); err == nil {
			child.Version = rec.Version
			if rec.Name != "" {
				child.Name = rec.Name
			}
			child.Mode = rec.Mode
		}
		child.Forwarded = false
		out = append(out, child)
	}
	s.mu.RUnlock()

	for _, m := range s.MirroredAgents() {
		if seen[m.AgentID] {
			continue
		}
		seen[m.AgentID] = true
		out = append(out, AdvertisedChild{ID: m.AgentID, Name: m.AgentID, Forwarded: true})
	}

	sort.Slice(out, func(i, j int) bool { return out[i].ID < out[j].ID })
	return out
}

// claimForSession is what one relay session asserts about its own machine.
func claimForSession(rs *relaySession) identityClaim {
	c := identityClaim{TokenFP: rs.tokenFP, SelfID: rs.relayID}
	if rs.metadata != nil {
		c.ServerID = rs.metadata.ServerID
		c.HostID = rs.metadata.HostID
		// P30-09: the declared listener travels with the claim because it
		// is what decides whether an equal HostID may hide this peer.
		c.ListenAddr = rs.metadata.ListenAddr
		// P30-10: and the listener this registration belongs to, when it
		// declares one. Separate field on purpose — see identityClaim.
		c.OwnerListen = rs.metadata.OwnerListen
	}
	return c
}

// sessionListens reports whether a live session declared a downstream
// listener of its own. Same evidence as ownsListener, read from the session
// before its node is built: the canonical-id preference and the merge
// direction both need it in that form.
func sessionListens(rs *relaySession) bool {
	return rs.metadata != nil && strings.TrimSpace(rs.metadata.ListenAddr) != ""
}

// sessionAdvertisement is one session's advertised children, read under the
// session's own lock. seen=false means the peer never claimed — the older
// server case — which must not be confused with "claimed nothing".
func (rs *relaySession) sessionAdvertisement() (children []AdvertisedChild, seen bool) {
	rs.advMu.RLock()
	defer rs.advMu.RUnlock()
	if !rs.advSeen {
		return nil, false
	}
	out := make([]AdvertisedChild, len(rs.advertised))
	copy(out, rs.advertised)
	return out, true
}

// setAdvertisement records what a peer told us about its own clients.
func (rs *relaySession) setAdvertisement(children []AdvertisedChild, hostID string) {
	rs.advMu.Lock()
	rs.advertised = children
	rs.advSeen = true
	if hostID != "" {
		rs.advHostID = hostID
	}
	rs.advMu.Unlock()
}

// relayNodeFor turns ONE relay session into either a new node or a merge into
// an existing one.
//
// mergeInto is an index into `existing` (>= 0 means "this session is the same
// machine as that node, fold it in"). It is only set on a proof — see
// mergeProof — so the duplication this unit removes can only be removed when
// the server can say WHY the two ids are one box.
//
// children carries both kinds of child in one list, which is the point of the
// unit: agents this server learned from a live relay channel (forwarded=true,
// commandable from here) and agents the peer ADVERTISED as directly connected
// to itself (forwarded per the peer's own claim — a local-only client is
// visible and honestly labelled, not invisible).
//
// viaID is the id a child's `via` should use. It is the caller's job to
// rewrite it to the canonical id when this session turns out to be an alias:
// the resolution here happens before the merge decision, so the children are
// built naming the session's own id and the caller corrects them. Returning
// it explicitly is what keeps that obligation visible instead of implied.
func (s *Server) relayNodeFor(rs *relaySession, existing []TopologyNode) (TopologyNode, []TopologyNode, int, string) {
	node := TopologyNode{
		ID:     rs.relayID,
		Type:   "relay",
		Name:   rs.relayID,
		Active: true, // relay is connected if session exists
	}
	if rs.metadata != nil {
		// P41-13: the peer's canonical display name (e.g. its TLS-host DNS
		// name) is the operator-facing node name; the id stays the
		// registration key that children/routes/policies use.
		if n := strings.TrimSpace(rs.metadata.ServerName); n != "" {
			node.Name = n
		}
		node.Modes = fmt.Sprintf("listen=%s", rs.metadata.ListenAddr)
		// P30-09: the declared listener also travels on the node, because
		// mergeProof compares a later session against nodes built earlier
		// in the same request. Not published on the wire — the endpoint's
		// shape is unchanged; `modes` already names the port to the
		// operator.
		node.ListenAddr = rs.metadata.ListenAddr
		// P30-01 C: the peer's own version, from its registration. Empty is
		// the honest answer for a peer too old to send one, and the operator
		// reads that beside `advertises` to tell "too old" from "empty".
		node.Version = rs.metadata.Version
		// The machine id this registration claims, published so the operator
		// can re-derive the host-id merge. Assigning it here is load-bearing:
		// mergeProof compares it against OTHER nodes, so a node that never
		// carries its own claim can never be found by the next registration.
		node.HostID = rs.metadata.HostID
		// P39-01: a relay that serves its own listener registers as a probe
		// server; upstream publishes its node as type "server". Absence on
		// older relays keeps the existing `relay` type.
		if rs.metadata.ServerRole {
			node.Type = "server"
		}
	}

	// Children from live relay channels: these ARE forwarded here by
	// definition — the channel exists because the traffic reached this
	// server.
	var children []TopologyNode
	seen := make(map[string]bool)
	rs.channelsMu.RLock()
	for _, vc := range rs.channels {
		if vc.agentID == "" {
			continue
		}
		agentNode := TopologyNode{
			ID:      vc.agentID,
			Type:    "agent",
			Name:    vc.agentID,
			Relayed: true,
			// P23-09: provenance from the node's own fields. The channel's
			// session IS the relay that carries it, so this is read from the
			// transport, not parsed out of the id and not filled from the
			// server's own name.
			Via:    rs.relayID,
			Active: true, // relayed agent is active if it has a channel
		}
		forwarded := true
		agentNode.Forwarded = &forwarded
		// P31-22: publish the claim beside the id this server admitted. The
		// node's ID stays vc.agentID — the server-built value — so a hostile
		// claim renders as a disagreement an operator can see and changes
		// nothing about the node's identity.
		//
		// routeClaimLocked, not routeClaimOf: this loop already holds
		// channelsMu.RLock (line 658), and a nested RLock deadlocks once a
		// writer is queued (route_claim.go states the reasoning).
		if claim := routeClaimLocked(vc); claim != nil {
			agentNode.ClaimedAgentID = claim.AgentID
			agentNode.ClaimedMinterID = claim.MinterID
			agentNode.ClaimedRouteV = claim.V
			// P31-23: publish the comparison only when one ran. Reading these
			// fields decides nothing (they are written by applyRouteVerify,
			// before admission, from values this server built) — they exist so
			// an operator can see, under `warn`, which children a later
			// `enforce` release would refuse.
			if claim.Verified {
				agentNode.ClaimedRouteVerified = true
				agentNode.ClaimedRouteMismatch = claim.Mismatch
			}
		}
		if agentRecord, err := s.registry.GetHealth(vc.agentID); err == nil {
			agentNode.Version = agentRecord.Version
			agentNode.ServerRole = agentRecord.ServerRole
		}
		children = append(children, agentNode)
		seen[vc.agentID] = true
	}
	rs.channelsMu.RUnlock()

	// Children the peer advertised. A child already covered by a live
	// channel is the same agent: the channel is the stronger evidence
	// (traffic actually arrived) so the channel copy wins and the duplicate
	// is dropped. Everything else is a client the peer sees and this server
	// does not — the case that used to be invisible.
	advChildren, advSeen := rs.sessionAdvertisement()
	if advSeen {
		// The peer supports advertising and made a claim — including the
		// claim of ZERO children, which is a real answer ("advertises
		// nothing") and must render differently from an old peer that never
		// sent the field at all. Both pointers are set here precisely so the
		// zero survives the JSON.
		claimed := true
		node.Advertises = &claimed
		count := len(advChildren)
		node.AdvertisedChildren = &count
		for _, ac := range advChildren {
			if ac.ID == "" || seen[ac.ID] {
				continue
			}
			forwarded := ac.Forwarded
			child := TopologyNode{
				ID:        ac.ID,
				Type:      "agent",
				Name:      firstNonEmpty(ac.Name, ac.ID),
				Version:   ac.Version,
				Relayed:   forwarded,
				Via:       rs.relayID,
				Active:    true, // the peer reports it connected to itself
				Forwarded: &forwarded,
			}
			children = append(children, child)
			seen[ac.ID] = true
		}
	}

	// Identity: fold into an existing node only on a proof, AND only in the
	// direction that produces the operator-facing id. A forwarder link that
	// explicitly claims a server this node already lists merges into it; a
	// peer registration never merges into a forwarder link, because that
	// would move the children onto the container-id name the brief exists to
	// get rid of. Preference is thus: the id a NODE already owns stays
	// canonical (first registration wins, and sessions are sorted), and only
	// an explicit claim can override it.
	if claim := claimForSession(rs); claim.ServerID != "" || claim.HostID != "" {
		if canonical, confidence, proven := mergeProof(claim, existing); proven {
			// Only merge when the canonical id is a node this session is
			// not, and keep the canonical direction behavioural: the node
			// that owns a listener must stay the node.
			for i := range existing {
				if existing[i].ID != canonical || canonical == rs.relayID {
					continue
				}
				if !ownsListener(existing[i]) {
					// The existing node owns no port. If THIS session
					// declares one, the listener is the thing that must
					// survive, so this session keeps its own node and the
					// caller folds the other way. Reversing here would put
					// the operator-facing id under a link with no port.
					if sessionListens(rs) {
						break
					}
					// Neither side declared a port: the wiring gave no
					// behavioural signal, so the naming convention decides,
					// and only in its own direction (a fwd-shaped canonical
					// id yields to a peer id).
					if isForwarderStyleID(canonical) && !isForwarderStyleID(rs.relayID) {
						break
					}
				}
				// P41-04: display name follows the canonical parent, not the
				// forwarder link id. The id stays composed (routes, policies,
				// deletion and identity resolution are keyed on it); only the
				// operator-facing name swaps the meaningless hash for the
				// relay server's name.
				parentName := firstNonEmpty(existing[i].Name, existing[i].ID)
				for j := range children {
					if name := relayChildDisplayName(children[j].ID, rs.relayID, parentName); name != "" {
						children[j].Name = name
					}
				}
				return node, children, i, confidence
			}
		}
	}

	// No proof: this session keeps its own node, and says so. Labelling the
	// unproven case is the acceptance-A alternative the brief names — never
	// merge on a guess.
	node.IdentityConfidence = IdentityUnknown
	return node, children, -1, IdentityUnknown
}

// isForwarderStyleID reports whether an id is a forwarder link id rather than a
// peer/relay registration id. A forwarder names itself "fwd-<chain id>"
// (forward_policy.go forwardLinkIDLocked), so the prefix is the declared
// convention, not a substring guess at a hostname.
//
// P30-09: this is NOT the merge test. It survives as the fallback for input
// that carries no behavioural signal at all — see hostIDMayProve. It must
// never be consulted while a listener is present on either side: --relay-id is
// operator input, so "fwd-" is a name an operator can put on a real listener.
func isForwarderStyleID(id string) bool {
	return strings.HasPrefix(id, "fwd-")
}

// relayChildDisplayName rewrites a relayed child's display name onto its
// canonical parent: relay/<link>/<agent> becomes relay/<parent>/<agent>.
// The child ID is untouched; this is the operator-facing alias only.
func relayChildDisplayName(childID, linkID, parentName string) string {
	if childID == "" || parentName == "" {
		return ""
	}
	prefixes := make([]string, 0, 2)
	if linkID != "" {
		prefixes = append(prefixes, "relay/"+linkID+"/")
	}
	prefixes = append(prefixes, "relay/"+parentName+"/")
	for _, prefix := range prefixes {
		if !strings.HasPrefix(childID, prefix) {
			continue
		}
		bare := strings.TrimPrefix(childID, prefix)
		if bare != "" {
			return "relay/" + parentName + "/" + bare
		}
	}
	return ""
}

// relayedDisplayNames returns the operator-facing display name for every
// currently relayed child, following the same canonical-parent merge the
// topology uses. The registry id is untouched; this is for response `name`.
func (s *Server) relayedDisplayNames() map[string]string {
	s.relayMu.RLock()
	relays := make([]*relaySession, 0, len(s.relays))
	for _, rs := range s.relays {
		relays = append(relays, rs)
	}
	s.relayMu.RUnlock()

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

	names := make(map[string]string)
	var nodes []TopologyNode
	for _, rs := range relays {
		relayNode, children, mergeInto, _ := s.relayNodeFor(rs, nodes)
		parentName := firstNonEmpty(relayNode.Name, relayNode.ID)
		if mergeInto >= 0 {
			parentName = firstNonEmpty(nodes[mergeInto].Name, nodes[mergeInto].ID)
		}
		for _, c := range children {
			if c.ID == "" {
				continue
			}
			name := relayChildDisplayName(c.ID, rs.relayID, parentName)
			if name == "" {
				name = c.Name
			}
			if name != "" && name != c.ID {
				names[c.ID] = name
			}
		}
		if mergeInto < 0 {
			relayNode.Children = appendUniqueChildren(nil, children)
			nodes = append(nodes, relayNode)
		}
	}
	return names
}

// appendUniqueChildren appends children whose ids are not already present in
// dst, preserving first-seen order.
//
// The dedupe has to span SESSIONS. relayNodeFor already dedupes within one
// session (a live channel beats an advertisement for the same agent), but once
// two sessions fold into one canonical node their child lists are concatenated
// and the same agent can arrive twice — the canonical node's own channel plus
// the alias session's advertisement of it. Duplicates are not cosmetic: the
// edge loop emits one edge per child entry, so a duplicate child means a
// duplicate edge in the operator's graph (measured live: 3 agents rendered as
// 7 children / 8 edges). First occurrence wins, which keeps the
// channel-copy-before-advertisement ordering that relayNodeFor established.
func appendUniqueChildren(dst, add []TopologyNode) []TopologyNode {
	if len(add) == 0 {
		return dst
	}
	seen := make(map[string]bool, len(dst)+len(add))
	for _, c := range dst {
		if c.ID != "" {
			seen[c.ID] = true
		}
	}
	for _, c := range add {
		if c.ID != "" && seen[c.ID] {
			continue
		}
		if c.ID != "" {
			seen[c.ID] = true
		}
		dst = append(dst, c)
	}
	return dst
}

// firstNonEmpty returns the first non-empty string. Used for display names the
// peer may or may not have sent.
func firstNonEmpty(vals ...string) string {
	for _, v := range vals {
		if v != "" {
			return v
		}
	}
	return ""
}
