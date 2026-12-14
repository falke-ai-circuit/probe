package server

// P30-20 — the server's OWN uplink, read in process.
//
// The measured defect (Radxa, 2026-11-30): GET /api/v1/topology returned nodes
// [server, agent, agent] and no uplink edge at all, so the Network tab drew a
// server with no upstream. Nothing was wrong with the relay — the link was up —
// but the only code that ever populated the edge read a loopback address that
// an operator had to type (--relay-status / PROBE_RELAY_STATUS). Radxa sets
// neither, s.uplinkAddr stayed empty, and the edge was ABSENT, not "down".
//
// The fix is not a better default for the flag. A server that dials an upstream
// already holds the truth in process: the peer backend runs a relay per
// configured peer (peers.go), and the forward policy dials its own link
// (forward_uplink.go). Both are objects this process owns, both know the ws
// URL they dial and whether the socket is live, so both can answer the network
// view without a second address being configured by hand.
//
// What this file does NOT do: it never invents a link. No peer, no forward
// target, no edge — absence stays absence (A3). A configured peer whose socket
// is down still names its address and the failure that took it down (A2), and
// on the forwarder path the last known peer and connect time survive the loss,
// because that link object is retained across the drop while a peer's relay is
// rebuilt on every retry (§4) — which is why the peer path also remembers the
// last peer_hello on the runtime (peerRuntime.lastPeer).

import (
	"sort"
	"strings"
)

// uplinkReading is one uplink THIS server dials, as the object that dials it
// reports it. It is the in-process answer to "what is my upstream", so the
// topology endpoint never has to be told a second address by an operator.
//
// A zero reading is not a reading: Upstream == "" means the dialler has no
// target at all, and that case never leaves the collector (absence stays
// absence — A3 of the unit that added this file).
type uplinkReading struct {
	Upstream    string        // the ws(s) URL this server dials
	State       string        // "up" | "down"
	StateReason string        // why it is down; empty when up
	ConnectedAt string        // RFC3339Nano, retained across a drop
	Peer        *peerIdentity // last peer_hello, retained across a drop
	Version     string        // the upstream's version, when it declared one
	To          string        // graph node id the edge points at
	Name        string        // graph node label
	// SecState is what this link ACTUALLY negotiated, in the closed
	// "sealed"/"plaintext" vocabulary every peer surface uses (P31-40). Read
	// from the forwarder's own post-dial record, never inferred from the
	// posture: a `require` server whose dial failed stays plaintext here, and a
	// link that never dialled negotiated nothing — which the codebase reports
	// as plaintext, never as sealed-by-default (secStateOf's rule).
	SecState string
	// Aliases are the OTHER ids this hop is addressable by on the graph this
	// reading is about to feed (P31-153). One hop has two ids: the id its peer
	// publishes for itself in peer_hello (To, the node the edge points at) and
	// the id THIS server's link registers under upstream (`fwd-…`, the id a
	// mirror edge's `from` names). Locally both ids describe one link, so the
	// node assembled from this reading must carry the second as an alias — the
	// same shape the merge at api_v1_phase4.go:168 produces when both ids
	// arrive as relay SESSIONS. Without it nothing on the local graph answers
	// to the forwarder id, and every edge naming it dangles.
	Aliases []string
}

// selfUplinks returns every uplink THIS server dials, read from the objects
// that dial them. Ordered by upstream URL so two reads of the same server
// publish the same document.
//
// One entry per upstream ADDRESS: the forward link and the peer backend that
// carries it are the same uplink seen twice (the adoption path sets the forward
// target from the peer record), and two edges for one link is the duplication
// this family of units exists to remove. When both readings exist the LIVE one
// wins — a peer runtime mid-reconnect reports down while its forwarded socket
// is still carrying traffic.
func (s *Server) selfUplinks() []uplinkReading {
	readings := make([]uplinkReading, 0, 4)
	if pm := s.existingPeerManager(); pm != nil {
		readings = append(readings, pm.peerUplinkReadings()...)
	}
	if r, ok := s.forwarderUplinkReading(); ok {
		readings = append(readings, r)
	}

	merged := make([]uplinkReading, 0, len(readings))
	index := make(map[string]int, len(readings))
	for _, r := range readings {
		key := strings.ToLower(strings.TrimSpace(r.Upstream))
		if key == "" {
			continue
		}
		if at, ok := index[key]; ok {
			// P31-153: the reading that LOSES still names something — its own
			// graph id, and whatever link id it carries — and one address seen
			// twice is one hop under two ids. Discarding it whole is how the
			// forwarder id vanished from the local node: the surviving reading
			// was the peer's, whose `fwd-…` counterpart lived only in the
			// dropped one's mirror records. The ids are carried over first, so
			// they survive the live-wins swap below.
			aliases := sortUnique(append(merged[at].Aliases, r.Aliases...))
			if id := graphNodeID(r.To); id != "" && id != merged[at].To {
				aliases = sortUnique(append(aliases, id))
			}
			if merged[at].State != "up" && r.State == "up" {
				merged[at] = r
			}
			merged[at].Aliases = aliases
			continue
		}
		index[key] = len(merged)
		merged = append(merged, r)
	}
	sort.Slice(merged, func(i, j int) bool { return merged[i].Upstream < merged[j].Upstream })
	return merged
}

// graphNodeID reports an id a peer actually registered under, or "" when the
// value is only an address stand-in. uplinkNodeIdentity falls back to
// "uplink:<url>" (and the legacy loopback read to "relay:<addr>") when no
// peer_hello has ever arrived; those are labels for an unclaimed hop, not ids
// any peer answers to. Publishing one as an alias would let an edge resolve to
// a name no session ever held (P31-153).
func graphNodeID(id string) string {
	id = strings.TrimSpace(id)
	if id == "" || strings.HasPrefix(id, "uplink:") || strings.HasPrefix(id, "relay:") {
		return ""
	}
	return id
}

// forwarderUplinkReading renders the forward policy's own link. ok=false means
// this server has no forward target at all — not "configured but quiet".
func (s *Server) forwarderUplinkReading() (uplinkReading, bool) {
	s.forwardMu.RLock()
	f, target := s.forwarder, s.forwardURL
	s.forwardMu.RUnlock()
	if f == nil && strings.TrimSpace(target) == "" {
		return uplinkReading{}, false
	}

	r := uplinkReading{State: "down", StateReason: "forward link is configured but has not dialled its upstream yet"}
	if f == nil {
		r.Upstream = normalizeUpstreamURL(target)
		r.To, r.Name = uplinkNodeIdentity(r)
		return r, true
	}

	up, connectedAt, peer, lastErr, url := f.selfUplinkReading()
	secState, _, _ := f.upstreamSecReading()
	r.Upstream = url
	r.ConnectedAt = connectedAt
	r.Peer = peer
	r.SecState = secState
	if peer != nil {
		r.Version = peer.Version
	}
	if up {
		r.State = "up"
		r.StateReason = ""
	} else if lastErr != "" {
		r.StateReason = lastErr
	}
	r.To, r.Name = uplinkNodeIdentity(r)
	// P31-153: the link's OWN registration id is the hop's second name. The
	// peer_hello above names the hop as its peer calls it; this names it as the
	// upstream knows this server's link. Both are ids on the SAME link, so the
	// node built from this reading carries this one as an alias. A link that
	// never dialled keeps no link id claim here: the forwarder object exists
	// but nothing was registered — absence stays absence.
	if id := f.linkIdentity(); id != "" && id != r.To {
		r.Aliases = sortUnique(append(r.Aliases, id))
	}
	return r, true
}

// uplinkNodeIdentity resolves the graph identity of an uplink reading: the node
// id the edge points at and the label the operator reads.
//
// The id prefers the upstream's own declared id from peer_hello, because that
// is what the upstream calls itself and what its own topology publishes; the
// name prefers the name that hello announced, so the node reads as a host. When
// no peer_hello has ever arrived neither claim exists and the ADDRESS is the
// only honest identity: it becomes the label, and the id takes an "uplink:"
// prefix that cannot collide with a relay or agent id.
//
// The address is never lost either way — the EDGE carries it in `upstream`,
// which is the field that answers "where does this server actually go".
func uplinkNodeIdentity(r uplinkReading) (id, name string) {
	if r.Peer != nil {
		if p := strings.TrimSpace(r.Peer.ID); p != "" {
			if n := strings.TrimSpace(r.Peer.Name); n != "" {
				return p, n
			}
			return p, p
		}
	}
	return "uplink:" + r.Upstream, r.Upstream
}

// uplinkEdgePublished reports whether an uplink edge already names this
// upstream address. It is the guard that keeps ONE link from being published
// twice: the in-process reading and the retained --relay-status read can both
// describe the same upstream (a server that forwards through a sidecar relay it
// has also been pointed at), and an operator seeing two identical upstream
// arrows learns nothing and distrusts the graph.
//
// Matching is on the dialled address, not on the node id, because the two
// sources name the same link differently: the in-process edge prefers the
// upstream's declared peer id, the flag path always uses "relay:<addr>".
func (s *Server) uplinkEdgePublished(edges []TopologyEdge, addr string) bool {
	want := canonicalUplinkAddr(addr)
	if want == "" {
		return false
	}
	for _, e := range edges {
		if e.Type != "uplink" {
			continue
		}
		if canonicalUplinkAddr(e.Upstream) == want {
			return true
		}
	}
	return false
}

// canonicalUplinkAddr reduces an upstream spelling to host:port so two
// spellings of one endpoint compare equal (ws://h:7701/ws, http://h:7701/,
// h:7701). An unparseable value falls back to its trimmed lowercase form: it
// still compares equal to itself, which is all the caller needs.
func canonicalUplinkAddr(raw string) string {
	v := strings.ToLower(strings.TrimSpace(raw))
	if v == "" {
		return ""
	}
	v = strings.TrimSuffix(v, "/")
	v = strings.TrimSuffix(v, "/ws")
	v = strings.TrimPrefix(v, "ws://")
	v = strings.TrimPrefix(v, "wss://")
	v = strings.TrimPrefix(v, "http://")
	v = strings.TrimPrefix(v, "https://")
	return strings.TrimSuffix(strings.TrimSpace(v), "/")
}

// legacyUplinkURL is the address to publish for an edge that came from the
// --relay-status read (P21-03). The relay's own status document names the URL
// it dials; when it could not be read (a down link with only a cached
// snapshot), the loopback address the operator pointed us at is the only
// address we have — stated as such rather than left empty, because the field
// exists so the operator can see what the server goes to.
func legacyUplinkURL(edgeAddr string, st *uplinkRelayStatus) string {
	if st != nil && strings.TrimSpace(st.Upstream.URL) != "" {
		return strings.TrimSpace(st.Upstream.URL)
	}
	return edgeAddr
}
