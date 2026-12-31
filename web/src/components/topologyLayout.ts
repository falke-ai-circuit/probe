// Concentric ring layout for the topology graph.
//
// Depth 0 is this server, at the centre of the picture. Depth 1 is every node
// whose parent is the server (direct agents, relays and uplinked peers). Depth 2
// is the next level of servers and the clients those carry, and so on, so the
// distance from the centre reads directly as the number of hops.
//
// A ring's radius is driven by how many nodes share its depth: each node needs
// ARC_PER_NODE pixels of circumference, and consecutive rings are at least
// RING_GAP apart. A crowded ring therefore WIDENS instead of piling nodes on top
// of each other, and no two rings can ever overlap.
//
// This module is pure: it takes the payload and returns geometry. It is
// deterministic — nodes are sorted by id, depth 1 is uniform around the ring,
// and every deeper node fans around its parent's placed angle — so a component
// that re-renders on every poll produces the same picture. There is no
// Math.random() anywhere in it, by design: a graph that reshuffles under the
// operator's cursor is unreadable.
//
// Coordinates are centred on (0,0); the renderer translates them into the
// canvas so pan and zoom stay the component's concern.

export interface TopologyNode {
  id: string
  name: string
  version?: string
  type: 'server' | 'agent' | 'relay'
  // P33-19: this agent node declared it runs on a probe-server host
  // (agent_info server_role). The graph paints it with the server glyph.
  server_role?: boolean
  connected: boolean
  active: boolean
  parent?: string // parent node id (for edge drawing and depth)
  relayed?: boolean // true if connection goes through a relay
  forwarded?: boolean // P36-08: peer claims this client's traffic is forwarded to us
  // P36-08: the other server/connection this client was announced through
  // (a relay/peer node id, never 'server' itself). Absent on direct clients.
  origin?: string
  originName?: string
}

// This server's OWN outbound link (P30-20). It arrives on /topology as an edge
// of type `uplink`, not as a node: the peer is not a hop away, it is upstream.
export interface TopologyUplink {
  from: string
  to: string
  upstream?: string // the ws(s):// URL this server dials
  state?: string // 'up' | 'down'
  state_reason?: string
  connected_at?: string
  peer?: { id?: string; name?: string; version?: string; listen_addr?: string }
}

export interface TopologyData {
  server: { id: string; name: string; version?: string; connected: boolean; active: boolean }
  agents: TopologyNode[]
  relays: TopologyNode[]
  // P30-20: an uplink that is named but down still has to be drawn. Absent or
  // empty means this server dials nothing.
  uplinks?: TopologyUplink[]
  // P36-08: clients announced over ANOTHER server's connection (relay peers,
  // fwd-server-* links, mirrored forwards), deduped by client id and each
  // carrying its origin. Derived from `agents` so both views agree.
  crossServer?: TopologyNode[]
}

export interface PositionedNode extends TopologyNode {
  x: number
  y: number
  depth: number
  angle: number
  radius: number
  // Label offset from the node centre, applied relative to the node so the
  // label stays attached while the operator drags the node.
  labelDx: number
  labelDy: number
  labelAnchor: 'start' | 'middle' | 'end'
  // Set on an uplink node only (P30-20). Drawn under the label when the link is
  // down, so the operator reads WHY without hovering: a degraded edge that only
  // explains itself in a tooltip is the same silent graph P30-20 removed.
  stateReason?: string
}

export interface LayoutEdge {
  from: string
  to: string
  relayed: boolean
  // P30-20: this server's own outbound link. `degraded` is a named-but-down
  // link, which must still draw — dashed and grey — rather than disappear.
  uplink?: boolean
  degraded?: boolean
  reason?: string
  address?: string
}

export interface LayoutRing {
  depth: number
  radius: number
  count: number
  // Angle at which the ring's "N hops" caption sits: half a node slot between
  // two nodes, so the caption can never land on top of a node.
  labelAngle: number
}

export interface Layout {
  nodes: PositionedNode[]
  edges: LayoutEdge[]
  rings: LayoutRing[]
  outerRadius: number
}

// P41-12: the default view is a legibility decision, not just a fit. The
// original fit used the max radius as if the cluster were a circle, so the
// live six-node payload (one depth-2 child sticks 174 layout px from the root)
// came out at 0.575 and rendered 11 px labels as 8 px. Fit the real per-axis
// extents instead, and keep a floor so small graphs cannot collapse to a tiny
// corner of the panel. Larger graphs keep their lower 0.6 floor.
export const FIT_MARGIN = 24
export const RING_LABEL_ROOM = 76
const SMALL_GRAPH_NODE_LIMIT = 12
const SMALL_GRAPH_FIT_FLOOR = 0.75
const LARGE_GRAPH_FIT_FLOOR = 0.6
const MAX_FIT_SCALE = 1.4

export function fitTopologyScale(layout: Layout, width: number, height: number): number {
  if (!layout.nodes.length || !layout.outerRadius) return 1
  let maxAbsX = 0
  let maxAbsY = 0
  for (const n of layout.nodes) {
    maxAbsX = Math.max(maxAbsX, Math.abs(n.x))
    maxAbsY = Math.max(maxAbsY, Math.abs(n.y))
  }
  const extentW = 2 * (maxAbsX + RING_LABEL_ROOM)
  const extentH = 2 * (maxAbsY + RING_LABEL_ROOM)
  const raw = Math.min((width - 2 * FIT_MARGIN) / extentW, (height - 2 * FIT_MARGIN) / extentH)
  const floor = layout.nodes.length <= SMALL_GRAPH_NODE_LIMIT ? SMALL_GRAPH_FIT_FLOOR : LARGE_GRAPH_FIT_FLOOR
  return Math.max(floor, Math.min(MAX_FIT_SCALE, raw))
}

// Circumference budget per node. A relay box is 48px wide and an agent circle
// 44px, plus breathing room for the radial label — 64px of arc keeps siblings
// visually separate without inflating the ring.
export const ARC_PER_NODE = 64
// Minimum radial distance between consecutive rings. Larger than the tallest
// node (56px server hexagon) plus its two label lines, so rings never overlap.
export const RING_GAP = 132
const LABEL_GAP = 8
const NODE_HALF = 28
const MAX_DEPTH = 8
const FORCE_ITERATIONS = 300
const FORCE_SEED = 0x9e3779b9
// 1.5 × the largest node radius (28) is 42; 44 keeps every pair clear with a
// little room, including the 44px server hexagon.
const MIN_NODE_DISTANCE = 44

function seededRandom(seed: number): () => number {
  let s = seed >>> 0
  return () => {
    s = (Math.imul(s, 1664525) + 1013904223) >>> 0
    return s / 4294967296
  }
}

// Force-directed layout: deterministic fixed seed, Math.sqrt-scaled repulsion,
// ~300 iterations — O(n²) is acceptable at the fleet sizes this graph serves.
// The root server is pinned at (0,0); every other node is attracted along its
// edge and collides at MIN_NODE_DISTANCE so the default fit never piles nodes
// on top of each other.
export function layoutForce(
  nodes: Array<TopologyNode & { depth?: number; stateReason?: string }>,
  edges: Array<{ from: string; to: string }>,
  serverId = 'server',
): PositionedNode[] {
  if (nodes.length === 0) return []
  const ordered = nodes.map((n, i) => ({ n, i }))
  const rootIdx = Math.max(0, ordered.findIndex(o => o.n.id === serverId || o.n.type === 'server'))
  const n = ordered.length
  const rand = seededRandom(FORCE_SEED)
  const k = Math.sqrt((MIN_NODE_DISTANCE * MIN_NODE_DISTANCE * n * 1.8) / Math.max(1, n))
  const initialRadius = Math.max(MIN_NODE_DISTANCE * 1.4, Math.sqrt(n) * MIN_NODE_DISTANCE * 0.55)

  const pos = ordered.map((o, i) => {
    if (i === rootIdx) return { x: 0, y: 0 }
    const t = (i - (i > rootIdx ? 1 : 0)) / Math.max(1, n - 1)
    const angle = i * 2.399963229728653 + (rand() - 0.5) * 0.5
    const r = initialRadius * (0.35 + 0.65 * Math.sqrt(t))
    return { x: Math.cos(angle) * r, y: Math.sin(angle) * r }
  })

  // Edge list in index space (ignore dangling endpoints; the graph still lays
  // every node out, including a payload whose parent is absent).
  const indexById = new Map<string, number>()
  ordered.forEach((o, i) => indexById.set(o.n.id, i))
  const links: Array<[number, number]> = []
  for (const e of edges) {
    const a = indexById.get(e.from)
    const b = indexById.get(e.to)
    if (a !== undefined && b !== undefined && a !== b) links.push([a, b])
  }

  for (let iter = 0; iter < FORCE_ITERATIONS; iter++) {
    const disp = pos.map(() => ({ x: 0, y: 0 }))
    for (let i = 0; i < n; i++) {
      for (let j = i + 1; j < n; j++) {
        let dx = pos[i].x - pos[j].x
        let dy = pos[i].y - pos[j].y
        let dist = Math.sqrt(dx * dx + dy * dy)
        if (dist < 0.01) {
          const a = (i * 1.7 + j * 0.9) % (2 * Math.PI)
          dx = Math.cos(a) * 0.01
          dy = Math.sin(a) * 0.01
          dist = 0.01
        }
        const force = (k * k) / Math.sqrt(dist * dist + 1e-6)
        const ux = dx / dist
        const uy = dy / dist
        disp[i].x += ux * force
        disp[i].y += uy * force
        disp[j].x -= ux * force
        disp[j].y -= uy * force
      }
    }
    for (const [a, b] of links) {
      let dx = pos[a].x - pos[b].x
      let dy = pos[a].y - pos[b].y
      let dist = Math.sqrt(dx * dx + dy * dy) || 0.01
      const force = (dist * dist) / Math.max(1, k)
      const ux = dx / dist
      const uy = dy / dist
      disp[a].x -= ux * force
      disp[a].y -= uy * force
      disp[b].x += ux * force
      disp[b].y += uy * force
    }
    // Gentle centre gravity keeps disconnected nodes compact without pulling
    // the pinned root off the origin.
    for (let i = 0; i < n; i++) {
      if (i === rootIdx) continue
      disp[i].x -= pos[i].x * 0.015
      disp[i].y -= pos[i].y * 0.015
    }
    const temp = 28 * (1 - iter / FORCE_ITERATIONS) + 1
    for (let i = 0; i < n; i++) {
      if (i === rootIdx) continue
      const len = Math.sqrt(disp[i].x * disp[i].x + disp[i].y * disp[i].y) || 1
      const step = Math.min(len, temp)
      pos[i].x += (disp[i].x / len) * step
      pos[i].y += (disp[i].y / len) * step
    }
  }

  // Hard collision pass: the force field converges, this guarantees the
  // no-overlap invariant rather than hoping the tuning holds for every shape.
  for (let pass = 0; pass < 40; pass++) {
    let moved = false
    for (let i = 0; i < n; i++) {
      for (let j = i + 1; j < n; j++) {
        let dx = pos[i].x - pos[j].x
        let dy = pos[i].y - pos[j].y
        let dist = Math.sqrt(dx * dx + dy * dy)
        if (dist >= MIN_NODE_DISTANCE) continue
        moved = true
        if (dist < 0.01) {
          const a = (i * 1.7 + j * 0.9) % (2 * Math.PI)
          dx = Math.cos(a) * 0.01
          dy = Math.sin(a) * 0.01
          dist = 0.01
        }
        const push = (MIN_NODE_DISTANCE - dist) / 2
        const ux = dx / dist
        const uy = dy / dist
        if (i !== rootIdx) {
          pos[i].x += ux * push
          pos[i].y += uy * push
        }
        if (j !== rootIdx) {
          pos[j].x -= ux * push
          pos[j].y -= uy * push
        }
      }
    }
    if (!moved) break
  }

  // Preserve the caller's input order (the root is index 0 by construction in
  // computeLayout); attach the positional fields the renderer expects.
  return ordered.map((o, i) => {
    const x = pos[i].x
    const y = pos[i].y
    const radius = Math.hypot(x, y)
    const angle = radius > 1e-9 ? Math.atan2(y, x) : 0
    const cos = Math.cos(angle)
    const sin = Math.sin(angle)
    const isRoot = i === rootIdx
    const labelAnchor: PositionedNode['labelAnchor'] = isRoot
      ? 'middle'
      : cos > 0.3 ? 'start' : cos < -0.3 ? 'end' : 'middle'
    const depth = o.n.depth !== undefined ? o.n.depth : (isRoot ? 0 : 1)
    return {
      ...o.n,
      depth,
      x,
      y,
      angle,
      radius,
      labelDx: isRoot ? 0 : cos * (NODE_HALF + LABEL_GAP),
      labelDy: isRoot ? 48 : sin * (NODE_HALF + LABEL_GAP) + (labelAnchor === 'middle' ? (sin < 0 ? -6 : 16) : 4),
      labelAnchor,
    }
  })
}


export function computeLayout(data: TopologyData): Layout {
  const nodes: PositionedNode[] = []
  const edges: LayoutEdge[] = []
  const serverId = data.server?.id || 'server'

  // Depth 0 — this server, dead centre.
  nodes.push({
    id: serverId,
    name: data.server?.name || serverId,
    version: data.server?.version,
    type: 'server',
    connected: data.server?.connected !== false,
    active: data.server?.active !== false,
    x: 0,
    y: 0,
    depth: 0,
    angle: 0,
    radius: 0,
    labelDx: 0,
    labelDy: 48,
    labelAnchor: 'middle',
  })

  // Sorted by id BEFORE depth resolution: for a malformed payload whose parents
  // form a cycle, which node gets the shallow depth must not depend on the order
  // the API happened to serialise the arrays in.
  //
  // De-duplicated by id: the live OVH payload carries one machine as BOTH a
  // relay and a stale agent row (radxa-e54c, measured 2026-11-30 — P30-01 owns
  // the backend cause), and two nodes sharing an id produce two SVG children
  // with one React key. The entry that is actually connected wins; on a tie the
  // relay does, because that is the live registration rather than the roster.
  const seen = new Map<string, TopologyNode>()
  for (const n of [...(data.relays || []), ...(data.agents || [])]) {
    if (!n || !n.id || n.id === serverId) continue
    const candidate: TopologyNode = { ...n, type: n.type === 'relay' ? 'relay' : n.type === 'server' ? 'server' : 'agent' }
    const existing = seen.get(n.id)
    if (!existing) {
      seen.set(n.id, candidate)
      continue
    }
    const isPeerKind = (t: string) => t === 'relay' || t === 'server'
    const better =
      existing.connected !== candidate.connected
        ? candidate.connected
        : !isPeerKind(existing.type) && isPeerKind(candidate.type)
    if (better) seen.set(n.id, candidate)
  }
  const others: TopologyNode[] = [...seen.values()].sort((a, b) => a.id.localeCompare(b.id))

  const byId = new Map<string, TopologyNode>()
  for (const n of others) byId.set(n.id, n)

  // depth = parent depth + 1. A node whose parent is absent from the payload, or
  // whose parent chain is cyclic, is treated as directly connected (depth 1)
  // rather than being dropped or placed at an invented distance.
  const depthCache = new Map<string, number>()
  const depthOf = (n: TopologyNode, seen: Set<string>): number => {
    const cached = depthCache.get(n.id)
    if (cached !== undefined) return cached
    const parent = n.parent ? byId.get(n.parent) : undefined
    if (!parent || parent.id === n.id || seen.has(n.id) || seen.size >= MAX_DEPTH) {
      depthCache.set(n.id, 1)
      return 1
    }
    seen.add(n.id)
    const d = Math.min(MAX_DEPTH, depthOf(parent, seen) + 1)
    depthCache.set(n.id, d)
    return d
  }

  const byDepth = new Map<number, TopologyNode[]>()
  for (const n of others) {
    const d = Math.max(1, depthOf(n, new Set<string>()))
    const bucket = byDepth.get(d)
    if (bucket) bucket.push(n)
    else byDepth.set(d, [n])
  }

  // Radii: strictly increasing with depth, and wide enough for the ring's own
  // node count. A crowded ring therefore widens rather than piling up.
  //
  // The radius is derived from the DEPTH, not from the ring's ordinal position:
  // if a depth is empty (a relay->relay chain skips a level) the remaining rings
  // keep their full distance from the centre, so measured distance from the
  // server still equals hop count. No gap ring is drawn for the empty depth.
  const rings: LayoutRing[] = []
  let prevRadius = 0
  let prevDepth = 0
  for (const depth of [...byDepth.keys()].sort((a, b) => a - b)) {
    const count = byDepth.get(depth)!.length
    const needed = (count * ARC_PER_NODE) / (2 * Math.PI)
    const radius = Math.max(prevRadius + RING_GAP * (depth - prevDepth), needed)
    rings.push({ depth, radius, count, labelAngle: -Math.PI / 2 + (depth - 1) * 0.4 + Math.PI / count })
    prevRadius = radius
    prevDepth = depth
  }

  // Angles: depth 1 keeps the uniform ring layout (sorted by id). Every deeper
  // node sits on its PARENT's ray — its angle is the parent's placed angle
  // fanned by its sibling index — so a relayed client is drawn just outside its
  // relay rather than on an unrelated ring offset opposite it. Siblings are
  // ordered by id and spread symmetrically; the fan is bounded so a large
  // sibling set never wraps the whole ring.
  const SIBLING_STEP = 0.35
  const MAX_SIBLING_FAN = 1.0
  const placedAngles = new Map<string, number>()
  placedAngles.set(serverId, 0)

  for (const ring of rings) {
    const list = byDepth.get(ring.depth)!.slice().sort((a, b) => a.id.localeCompare(b.id))
    const start = -Math.PI / 2 + (ring.depth - 1) * 0.4

    // Resolve every angle on this ring first, so a shallow ring's parents are
    // always placed before their children are looked up.
    const angles = new Map<string, number>()
    if (ring.depth === 1) {
      list.forEach((n, i) => {
        angles.set(n.id, start + (i * 2 * Math.PI) / list.length)
      })
    } else {
      const groups = new Map<string, TopologyNode[]>()
      for (const n of list) {
        const parentId = n.parent && byId.has(n.parent) ? n.parent : serverId
        const g = groups.get(parentId)
        if (g) g.push(n)
        else groups.set(parentId, [n])
      }
      for (const [parentId, siblings] of groups) {
        const ordered = siblings.slice().sort((a, b) => a.id.localeCompare(b.id))
        const parentAngle = placedAngles.get(parentId)
        if (parentAngle === undefined) {
          // Parent not placed yet (e.g. a MAX_DEPTH-clamped chain): deterministic
          // uniform fallback so the angle never depends on arrival order.
          ordered.forEach(s => {
            const i = list.indexOf(s)
            angles.set(s.id, start + (i * 2 * Math.PI) / list.length)
          })
          continue
        }
        const k = ordered.length
        const delta = k > 1 ? Math.min(SIBLING_STEP, MAX_SIBLING_FAN / (k - 1)) : 0
        ordered.forEach((s, j) => {
          angles.set(s.id, parentAngle + (j - (k - 1) / 2) * delta)
        })
      }
    }

    list.forEach((n, i) => {
      const angle = angles.get(n.id)!
      placedAngles.set(n.id, angle)
      const cos = Math.cos(angle)
      const sin = Math.sin(angle)
      const labelAnchor = cos > 0.3 ? 'start' : cos < -0.3 ? 'end' : 'middle'
      nodes.push({
        ...n,
        x: cos * ring.radius,
        y: sin * ring.radius,
        depth: ring.depth,
        angle,
        radius: ring.radius,
        labelDx: cos * (NODE_HALF + LABEL_GAP),
        // Near-vertical labels get an extra nudge away from the node: above it
        // when the node is on the top half, below when it is on the bottom.
        labelDy: sin * (NODE_HALF + LABEL_GAP) + (labelAnchor === 'middle' ? (sin < 0 ? -6 : 16) : 4),
        labelAnchor,
      })

      const parentId = n.parent && byId.has(n.parent) ? n.parent : serverId
      const parentType = parentId === serverId ? 'server' : byId.get(parentId)?.type || 'server'
      edges.push({
        from: parentId,
        to: n.id,
        // Dashed means "carried through another host": an agent hanging off a
        // relay (or another agent). Server->relay and relay->relay are direct
        // links and stay solid.
        relayed: n.type === 'agent' && parentType !== 'server',
      })
    })
  }

  // This server's OWN uplinks (P30-20). They are not hops: a peer sits across
  // the wire from the server, so it is drawn on the vertical axis ABOVE the
  // centre rather than on a hop ring, and it never moves a ring — distance from
  // the centre still reads as hop count. A named-but-down link draws anyway
  // (degraded), because an edge that vanishes is the defect P30-20 removed.
  const uplinks = data.uplinks || []
  const outerRadius = rings.length ? rings[rings.length - 1].radius : 0
  uplinks.forEach((u, i) => {
    if (!u || !u.to) return
    // Already drawn as a node: one React key, one glyph. The live payload can
    // name a peer that also appears in `nodes`.
    if (nodes.some(n => n.id === u.to)) return
    const up = u.state !== 'down'
    const spread = uplinks.length > 1 ? (i - (uplinks.length - 1) / 2) * 0.5 : 0
    const angle = -Math.PI / 2 + spread
    const radius = outerRadius + RING_GAP
    nodes.push({
      id: u.to,
      name: u.peer?.name || u.peer?.id || u.upstream || u.to,
      version: u.peer?.version,
      type: 'relay',
      connected: up,
      active: up,
      x: Math.cos(angle) * radius,
      y: Math.sin(angle) * radius,
      // Not -1: nothing else in this module treats a negative depth as a hop,
      // and -1 says "upstream of the centre, on no ring" without inventing a
      // depth that a future `depth === 0` check would read as the server.
      depth: -1,
      angle,
      radius,
      labelDx: 0,
      // Above the glyph, outside the outermost ring: the upstream is not a hop.
      labelDy: -(NODE_HALF + LABEL_GAP),
      labelAnchor: 'middle',
      stateReason: up ? undefined : (u.state_reason || 'uplink down'),
    })
    edges.push({
      from: serverId,
      to: u.to,
      relayed: false,
      uplink: true,
      degraded: !up,
      reason: u.state_reason,
      address: u.upstream,
    })
  })

  const positioned = layoutForce(nodes, edges, serverId)
  const forceOuterRadius = positioned.reduce((max, n) => Math.max(max, Math.hypot(n.x, n.y)), 0)
  return { nodes: positioned, edges, rings: [], outerRadius: forceOuterRadius }
}

// --- Payload transform ---

// dataFromRaw converts the server's /topology document into the shape this
// module lays out. It exists as a pure function (rather than inline in the
// component's fetch closure) so the REAL payload can be run through the REAL
// transform in a test: the nesting rule below is where a graph silently loses
// a whole hop.
export function dataFromRaw(raw: { nodes?: any[]; edges?: any[] } | null | undefined): TopologyData {
  const nodes = (raw?.nodes || []).filter((n: any) => n && n.id)
  // P39-01: the root is the node with id "server"; a peer server-typed node
  // must not steal the centre by arriving earlier in the array.
  const serverNode = nodes.find((n: any) => String(n.id) === 'server')

  // The API emits parent→child edges. First edge wins: a duplicated id in the
  // live payload has two edges to the server and picking the last one would
  // make the parent depend on serialisation order.
  const parentMap: Record<string, string> = {}
  for (const e of raw?.edges || []) {
    if (e && e.to && !parentMap[e.to]) parentMap[e.to] = e.from
  }

  const transform = (n: any): TopologyNode => ({
    id: n.id,
    name: n.name || n.id,
    version: n.version,
    type: n.type === 'relay' ? 'relay' : n.type === 'server' ? 'server' : 'agent',
    // P33-19: the server-role claim rides through from /api/v1/topology.
    server_role: n.server_role === true,
    connected: n.active !== false,
    active: n.active !== false,
    // `via` names the origin relay of a forwarded client and is more specific
    // than the edge map; fall back to the edge so a plain agent still knows who
    // carries it.
    parent: n.via || parentMap[n.id],
    relayed: n.relayed || String(n.id).startsWith('relay/'),
    // P36-08: the peer's own claim — true when it forwards this client's
    // traffic to us, false/absent when it keeps the client local. Read for
    // display only; the graph's dashed-edge rule is still `relayed`.
    forwarded: n.forwarded === true,
  })

  // Relay-served clients arrive NESTED in the relay node's `children`
  // (P23-09 / P30-01), not as top-level agent rows. Without this flatten the
  // self-fetching Dashboard draws no depth-2 node at all — measured on the live
  // OVH payload 2026-11-30: 6 top-level nodes, and the ONLY second-hop client
  // sits inside a relay's `children`. Network.tsx flattens too; this is the same
  // rule applied to the component's own fetch.
  const agents: TopologyNode[] = []
  const relayedIds = new Set<string>()
  const topLevelRelayIds = new Set(
    nodes.filter((n: any) => n.type === 'relay' || (n.type === 'server' && String(n.id) !== 'server')).map((n: any) => String(n.id)),
  )
  const walk = (n: any, via?: string) => {
    if (n.type === 'agent') {
      agents.push(transform({ ...n, via: n.via || via }))
      // Only mark an id as "already emitted as an agent" when it is NOT also a
      // live relay. The OVH payload carries radxa-e54c as both a relay and a
      // stale agent row; marking it here would drop the relay and keep the
      // stale row, which is exactly the duplicate this transform must not
      // create.
      if (!topLevelRelayIds.has(String(n.id))) relayedIds.add(n.id)
    }
    for (const c of n.children || []) {
      if (!c || !c.id) continue
      walk(c, c.via || n.id)
    }
  }
  for (const n of nodes) walk(n)

  const relays: TopologyNode[] = nodes
    .filter((n: any) => (n.type === 'relay' || n.type === 'server') && String(n.id) !== 'server' && !relayedIds.has(n.id))
    .map(transform)

  // P36-08: a client announced over another server's connection is one whose
  // parent is not this server. Dedupe by id first — the same client can be
  // announced by two peers, or announced AND connected live — keeping the
  // active copy, so it renders once whichever path reached us first.
  const nameById: Record<string, string> = {}
  for (const n of nodes) nameById[String(n.id)] = n.name || String(n.id)
  const uniqueById = new Map<string, TopologyNode>()
  for (const a of agents) {
    const prev = uniqueById.get(a.id)
    if (!prev || (!prev.active && a.active)) uniqueById.set(a.id, a)
  }
  const serverId = serverNode ? String(serverNode.id) : 'server'
  const uniqueAgents = [...uniqueById.values()]
    .sort((x, y) => x.id.localeCompare(y.id))
    .map(a => (a.parent && a.parent !== serverId
      ? { ...a, origin: a.parent, originName: nameById[a.parent] || a.parent }
      : a))
  const crossServer = uniqueAgents.filter(a => !!a.origin)

  return {
    server: serverNode
      ? {
          id: serverNode.id,
          name: serverNode.name || serverNode.id,
          version: serverNode.version,
          connected: serverNode.active !== false,
          active: serverNode.active !== false,
        }
      : { id: 'server', name: 'server', connected: true, active: true },
    agents: uniqueAgents,
    relays,
    // P30-20: this server's own uplinks, straight off the payload's edges (they
    // are edges, not nodes — the peer is upstream, not a hop away).
    uplinks: ((raw?.edges || []) as any[]).filter((e: any) => e && e.type === 'uplink'),
    // P36-08: cross-server announced clients, first-class (not only nested
    // under the peer node) so a dashboard can list them with their origin.
    crossServer,
  }
}

// P36-16 — display label for a client announced by another server/connection.
// The relay advertises Name = clientID(relayID, name) — "relay/<relayID>/<name>"
// (internal/relay/relay.go clientID), so on the wire the name IS the composed
// id. The cross-server panel and the graph show the client's own short name by
// stripping the "<origin>/" prefix — but ONLY when the composed id's origin
// segment matches the row's origin field: an id announced under a different
// origin keeps its full form (no silent truncation). The node's id is never
// changed, so the panel link still targets the real client id.
export function clientDisplayName(node: { id?: string; name?: string; origin?: string }): string {
  const name = String(node.name || node.id || '')
  const origin = node.origin
  if (!origin) return name
  for (const p of [`relay/${origin}/`, `${origin}/`]) {
    if (name.startsWith(p) && name.length > p.length) return name.slice(p.length)
  }
  return name
}
