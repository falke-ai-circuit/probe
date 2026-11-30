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
// deterministic — nodes are sorted by id and each ring's start angle is derived
// from its depth — so a component that re-renders on every poll produces the
// same picture. There is no Math.random() anywhere in it, by design: a graph
// that reshuffles under the operator's cursor is unreadable.
//
// Coordinates are centred on (0,0); the renderer translates them into the
// canvas so pan and zoom stay the component's concern.

export interface TopologyNode {
  id: string
  name: string
  version?: string
  type: 'server' | 'agent' | 'relay'
  connected: boolean
  active: boolean
  parent?: string // parent node id (for edge drawing and depth)
  relayed?: boolean // true if connection goes through a relay
}

export interface TopologyData {
  server: { id: string; name: string; version?: string; connected: boolean; active: boolean }
  agents: TopologyNode[]
  relays: TopologyNode[]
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
}

export interface LayoutEdge {
  from: string
  to: string
  relayed: boolean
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
  const others: TopologyNode[] = [
    ...(data.relays || []).map(n => ({ ...n, type: 'relay' as const })),
    ...(data.agents || []).map(n => ({ ...n, type: 'agent' as const })),
  ]
    .filter(n => n && n.id && n.id !== serverId)
    .sort((a, b) => a.id.localeCompare(b.id))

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

  for (const ring of rings) {
    const list = byDepth.get(ring.depth)!.slice().sort((a, b) => a.id.localeCompare(b.id))
    const start = -Math.PI / 2 + (ring.depth - 1) * 0.4
    list.forEach((n, i) => {
      const angle = start + (i * 2 * Math.PI) / list.length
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

  return { nodes, edges, rings, outerRadius: rings.length ? rings[rings.length - 1].radius : 0 }
}
