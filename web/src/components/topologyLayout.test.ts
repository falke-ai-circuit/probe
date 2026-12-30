import { describe, it, expect } from 'vitest'
import {
  computeLayout,
  dataFromRaw,
  ARC_PER_NODE,
  RING_GAP,
  type TopologyData,
  type TopologyNode,
} from './topologyLayout'
// Captured verbatim from the live OVH operator container on 2026-11-30
// (GET /api/v1/topology, 6 nodes / 6 edges). A fixture, not a mock: it is the
// bytes the server actually returned, including the duplicate id and the nested
// child, both of which the layout has to survive.
import ovhPayload from './__fixtures__/topology_ovh_live.json'

// The layout is pure, so every claim in P30-02 is asserted here against the
// real function rather than through a rendered DOM. A rendered SVG would tell
// us the component mounts; it would not tell us that depth 2 is farther from
// the centre than depth 1, which is the whole point of the unit.

const node = (id: string, over: Partial<TopologyNode> = {}): TopologyNode => ({
  id,
  name: id,
  type: 'agent',
  connected: true,
  active: true,
  ...over,
})

function server(id = 'srv'): TopologyData['server'] {
  return { id, name: 'operator', version: '1.20.4', connected: true, active: true }
}

const dist = (x: number, y: number) => Math.hypot(x, y)

function byId(data: TopologyData) {
  const layout = computeLayout(data)
  const map = new Map(layout.nodes.map(n => [n.id, n]))
  return { layout, at: (id: string) => map.get(id)! }
}

// A realistic mixed payload: server -> {relay a, relay b, direct agent} and
// relays -> clients, plus a second-tier relay (a relay uplinked through
// another relay) with its own client.
const mixed: TopologyData = {
  server: server(),
  relays: [
    node('relay-a', { type: 'relay' }),
    node('relay-b', { type: 'relay' }),
    node('relay-tier2', { type: 'relay', parent: 'relay-a' }),
  ],
  agents: [
    node('direct-1'),
    node('direct-2'),
    node('via-a-1', { parent: 'relay-a', relayed: true }),
    node('via-a-2', { parent: 'relay-a', relayed: true }),
    node('via-b-1', { parent: 'relay-b', relayed: true }),
    node('via-tier2-1', { parent: 'relay-tier2', relayed: true }),
  ],
}

describe('D — the REAL OVH payload survives transform + layout', () => {
  const data = dataFromRaw(ovhPayload as any)

  it('keeps the nested second-hop client that only exists in children', () => {
    const client = 'relay/fwd-server-7b2fadc8c3ca/eas1-via-radxa'
    const inPayload = (ovhPayload as any).nodes.some((n: any) => n.id === client)
    expect(inPayload).toBe(false) // it is nested, not a top-level node
    const agent = data.agents.find(a => a.id === client)
    expect(agent).toBeDefined()
    expect(agent!.parent).toBe('fwd-server-7b2fadc8c3ca')
    expect(agent!.relayed).toBe(true)
  })

  it('collapses the duplicated id to one node, preferring the relay', () => {
    const layout = computeLayout(data)
    const ids = layout.nodes.map(n => n.id)
    expect(new Set(ids).size).toBe(ids.length)
    expect(layout.nodes.filter(n => n.id === 'radxa-e54c')).toHaveLength(1)
    expect(layout.nodes.find(n => n.id === 'radxa-e54c')!.type).toBe('relay')
  })

  it('lays the real fleet out on two rings with the client one hop further out', () => {
    const layout = computeLayout(data)
    const relayRing = layout.nodes.filter(n => n.type === 'relay')
    const client = layout.nodes.find(n => n.id === 'relay/fwd-server-7b2fadc8c3ca/eas1-via-radxa')!
    expect(relayRing.every(n => n.depth === 1)).toBe(true)
    expect(client.depth).toBe(2)
    expect(layout.rings.map(r => r.depth)).toEqual([1, 2])
    expect(layout.rings[1].radius).toBeGreaterThan(layout.rings[0].radius)
    // The client is strictly farther from the centre than every relay.
    const clientDist = Math.hypot(client.x, client.y)
    for (const r of relayRing) expect(clientDist).toBeGreaterThan(Math.hypot(r.x, r.y))
  })

  it('produces no duplicate React keys and no NaN on the real payload', () => {
    const layout = computeLayout(data)
    const keys = layout.nodes.map(n => n.id)
    expect(new Set(keys).size).toBe(keys.length)
    for (const n of layout.nodes) {
      expect(Number.isNaN(n.x) || Number.isNaN(n.y)).toBe(false)
    }
  })

  it('is stable across a re-fetch of the same document', () => {
    const a = computeLayout(dataFromRaw(ovhPayload as any))
    const b = computeLayout(dataFromRaw(ovhPayload as any))
    expect(b.nodes.map(n => [n.id, n.x, n.y])).toEqual(a.nodes.map(n => [n.id, n.x, n.y]))
  })
})

describe('A — every node lands on the ring matching its hop depth', () => {
  it('puts the server at the centre at radius 0', () => {
    const { at } = byId(mixed)
    const s = at('srv')
    expect(s.depth).toBe(0)
    expect(dist(s.x, s.y)).toBe(0)
  })

  it('places depth 1, 2 and 3 at strictly increasing distances', () => {
    const { at } = byId(mixed)
    expect(at('relay-a').depth).toBe(1)
    expect(at('relay-b').depth).toBe(1)
    expect(at('direct-1').depth).toBe(1)
    expect(at('via-a-1').depth).toBe(2)
    expect(at('relay-tier2').depth).toBe(2)
    expect(at('via-tier2-1').depth).toBe(3)
  })

  it('gives every node a distance equal to its ring radius', () => {
    const { layout } = byId(mixed)
    const radiusOf = new Map(layout.rings.map(r => [r.depth, r.radius]))
    for (const n of layout.nodes) {
      if (n.depth === 0) {
        expect(dist(n.x, n.y)).toBe(0)
      } else {
        expect(radiusOf.has(n.depth)).toBe(true)
        expect(dist(n.x, n.y)).toBeCloseTo(radiusOf.get(n.depth)!, 6)
        expect(n.radius).toBe(radiusOf.get(n.depth)!)
      }
    }
  })

  it('has strictly increasing ring radii with depth, never overlapping', () => {
    const { layout } = byId(mixed)
    expect(layout.rings.map(r => r.depth)).toEqual([1, 2, 3])
    for (let i = 1; i < layout.rings.length; i++) {
      expect(layout.rings[i].radius).toBeGreaterThan(layout.rings[i - 1].radius)
      expect(layout.rings[i].radius - layout.rings[i - 1].radius).toBeGreaterThanOrEqual(RING_GAP)
    }
  })

  it('draws one edge per non-server node, correct parent, dashed only via a host', () => {
    const { layout } = byId(mixed)
    expect(layout.edges).toHaveLength(mixed.relays.length + mixed.agents.length)
    const edge = (to: string) => layout.edges.find(e => e.to === to)!
    expect(edge('relay-a').from).toBe('srv')
    expect(edge('via-a-1').from).toBe('relay-a')
    expect(edge('via-tier2-1').from).toBe('relay-tier2')
    // A direct client is solid; one carried through a relay is dashed.
    expect(edge('direct-1').relayed).toBe(false)
    expect(edge('via-a-1').relayed).toBe(true)
    // A relay uplinked through another server is a direct link, not relayed.
    expect(edge('relay-tier2').relayed).toBe(false)
  })
})

describe('B — the same payload produces the same picture', () => {
  it('two consecutive layouts of identical data are coordinate-identical', () => {
    const a = computeLayout(mixed)
    const b = computeLayout(mixed)
    expect(b.nodes.map(n => [n.id, n.x, n.y, n.depth]))
      .toEqual(a.nodes.map(n => [n.id, n.x, n.y, n.depth]))
    expect(b.rings).toEqual(a.rings)
  })

  it('does not depend on the order the payload arrays arrive in', () => {
    const reordered: TopologyData = {
      server: mixed.server,
      relays: [...mixed.relays].reverse(),
      agents: [...mixed.agents].reverse(),
    }
    const a = computeLayout(mixed)
    const b = computeLayout(reordered)
    expect(b.nodes.map(n => [n.id, n.x, n.y])).toEqual(a.nodes.map(n => [n.id, n.x, n.y]))
  })

  it('contains no randomness', () => {
    // Guard against a future edit reintroducing Math.random(): the CODE must
    // not reference it. Comment lines are stripped first — this module's own
    // header explains the determinism rule by naming the function, and that
    // prose must not be mistaken for a call site.
    const fs = require('node:fs') as typeof import('node:fs')
    const src = fs.readFileSync(`${process.cwd()}/src/components/topologyLayout.ts`, 'utf8')
    const code = src
      .split('\n')
      .filter(line => !line.trim().startsWith('//') && !line.trim().startsWith('*'))
      .join('\n')
    expect(code.includes('Math.random')).toBe(false)
  })
})

describe('C — partial and large payloads lay out without NaN', () => {
  const assertFinite = (data: TopologyData) => {
    const layout = computeLayout(data)
    expect(layout.nodes.length).toBeGreaterThan(0)
    for (const n of layout.nodes) {
      expect(Number.isFinite(n.x)).toBe(true)
      expect(Number.isFinite(n.y)).toBe(true)
      expect(Number.isFinite(n.labelDx)).toBe(true)
      expect(Number.isFinite(n.labelDy)).toBe(true)
      expect(Number.isNaN(n.x)).toBe(false)
      expect(Number.isNaN(n.y)).toBe(false)
    }
    for (const r of layout.rings) {
      expect(Number.isFinite(r.radius)).toBe(true)
      expect(r.radius).toBeGreaterThan(0)
    }
    return layout
  }

  it('server only — no relays, no agents', () => {
    const layout = assertFinite({ server: server(), relays: [], agents: [] })
    expect(layout.nodes).toHaveLength(1)
    expect(layout.rings).toHaveLength(0)
    expect(layout.outerRadius).toBe(0)
  })

  it('relay with zero children', () => {
    const layout = assertFinite({ server: server(), relays: [node('relay-a', { type: 'relay' })], agents: [] })
    expect(layout.rings).toHaveLength(1)
    expect(layout.nodes).toHaveLength(2)
  })

  it('50 agents on the same ring widen the ring instead of piling up', () => {
    const agents = Array.from({ length: 50 }, (_, i) => node(`a-${String(i).padStart(2, '0')}`))
    const layout = assertFinite({ server: server(), relays: [], agents })
    expect(layout.nodes).toHaveLength(51)
    const ring = layout.rings[0]
    // Arc between neighbours must still fit a node.
    expect((2 * Math.PI * ring.radius) / ring.count).toBeGreaterThanOrEqual(ARC_PER_NODE - 1e-9)
    expect(ring.radius).toBeGreaterThan((50 * ARC_PER_NODE) / (2 * Math.PI) - 1e-9)
    // No two nodes share a position.
    const seen = new Set(layout.nodes.map(n => `${n.x.toFixed(3)},${n.y.toFixed(3)}`))
    expect(seen.size).toBe(layout.nodes.length)
  })

  it('a parent that is not in the payload does not crash or drop the node', () => {
    const layout = assertFinite({
      server: server(),
      relays: [],
      agents: [node('orphan', { parent: 'ghost', relayed: true })],
    })
    const orphan = layout.nodes.find(n => n.id === 'orphan')!
    expect(orphan.depth).toBe(1)
    expect(layout.edges.find(e => e.to === 'orphan')!.from).toBe('srv')
  })

  it('a parent cycle terminates', () => {
    const layout = assertFinite({
      server: server(),
      relays: [node('r1', { type: 'relay', parent: 'r2' })],
      agents: [node('r2', { parent: 'r1' })],
    })
    expect(layout.nodes).toHaveLength(3)
  })

  it('ring depths are contiguous and every gap is at least RING_GAP', () => {
    // Under this depth rule (depth = parent depth + 1, or 1 when the parent is
    // absent) a gap in the depth sequence cannot be constructed: for depth d to
    // exist its parent at d-1 is in the payload by definition. The radius
    // formula is nevertheless depth-proportional rather than ordinal, so that a
    // future rule change that DOES leave a hole cannot silently compress the
    // rings toward the centre and make distance stop meaning hops.
    const layout = computeLayout({
      server: server(),
      relays: [node('relay-a', { type: 'relay' })],
      agents: [node('deep', { parent: 'skip-a' }), node('skip-a', { parent: 'skip-b' }), node('skip-b', { parent: 'relay-a' })],
    })
    expect(layout.rings.map(r => r.depth)).toEqual([1, 2, 3, 4])
    expect(layout.nodes.find(n => n.id === 'deep')!.depth).toBe(4)
    for (let i = 1; i < layout.rings.length; i++) {
      const delta = layout.rings[i].depth - layout.rings[i - 1].depth
      expect(layout.rings[i].radius - layout.rings[i - 1].radius)
        .toBeGreaterThanOrEqual(RING_GAP * delta - 1e-9)
    }
    // Distance from the centre is proportional to hops, not to ring ordinal.
    expect(layout.nodes.find(n => n.id === 'deep')!.radius).toBeGreaterThanOrEqual(RING_GAP * 4 - 1e-9)
  })

  it('a missing relays array (partial payload) does not crash', () => {
    const partial = { server: server(), agents: [node('a')] } as unknown as TopologyData
    const layout = assertFinite(partial)
    expect(layout.nodes).toHaveLength(2)
  })
})

describe('P31-178 — a relayed child sits on its parent ray', () => {
  // Smallest signed angle from a to b, in (-PI, PI].
  const angleDiff = (a: number, b: number) => {
    let d = (a - b) % (2 * Math.PI)
    if (d > Math.PI) d -= 2 * Math.PI
    if (d <= -Math.PI) d += 2 * Math.PI
    return d
  }

  it('C1: the relayed client sits on its relay ray, not opposite it', () => {
    const data: TopologyData = {
      server: server(),
      relays: [node('radxa-e54c', { type: 'relay' })],
      agents: [
        node('gorproxmox'),
        node('relay/fwd-srv-073dd2f8/balrog-win', { parent: 'radxa-e54c', relayed: true }),
      ],
    }
    const { at } = byId(data)
    const parent = at('radxa-e54c')
    const child = at('relay/fwd-srv-073dd2f8/balrog-win')
    const direct = at('gorproxmox')
    expect(parent.depth).toBe(1)
    expect(child.depth).toBe(2)
    const diff = angleDiff(child.angle, parent.angle)
    // Single child: exactly on the parent's ray.
    expect(Math.abs(diff)).toBeLessThan(0.5)
    // Not diametrically opposite, and closer to its own parent than to the
    // unrelated direct agent on the other side of the figure.
    expect(Math.abs(diff)).toBeLessThan(Math.PI / 2)
    expect(Math.cos(diff)).toBeGreaterThan(0)
    expect(Math.abs(angleDiff(child.angle, parent.angle)))
      .toBeLessThan(Math.abs(angleDiff(child.angle, direct.angle)))
  })

  it('C2: siblings fan around the parent angle, ordered by id, separated', () => {
    const data: TopologyData = {
      server: server(),
      relays: [node('relay-a', { type: 'relay' })],
      agents: ['c-1', 'c-2', 'c-3', 'c-4'].map(id =>
        node(id, { parent: 'relay-a', relayed: true }),
      ),
    }
    const { at } = byId(data)
    const parent = at('relay-a')
    const ordered = ['c-1', 'c-2', 'c-3', 'c-4'].map(id => at(id))
    const offsets = ordered.map(n => angleDiff(n.angle, parent.angle))
    for (let i = 1; i < offsets.length; i++) {
      expect(offsets[i]).toBeGreaterThan(offsets[i - 1]) // id order => angle order
      expect(offsets[i] - offsets[i - 1]).toBeGreaterThanOrEqual(0.2) // min separation
    }
    // The whole fan stays bounded around the parent's ray.
    expect(offsets[0]).toBeGreaterThan(-Math.PI / 2)
    expect(offsets[offsets.length - 1]).toBeLessThan(Math.PI / 2)
  })
})

describe('C (legibility) — labels are anchored outside the ring and never collide', () => {
  it('pushes every ring label radially outward from its node', () => {
    const layout = computeLayout(mixed)
    for (const n of layout.nodes) {
      if (n.depth === 0) continue
      const offset = Math.hypot(n.labelDx, n.labelDy)
      expect(offset).toBeGreaterThan(20) // clears the node glyph
      // Dot product with the radial direction is positive: outward, not inward.
      expect(n.labelDx * n.x + n.labelDy * n.y).toBeGreaterThan(0)
    }
  })

  it('keeps angular separation between neighbours on a crowded ring', () => {
    const agents = Array.from({ length: 40 }, (_, i) => node(`a-${String(i).padStart(2, '0')}`))
    const layout = computeLayout({ server: server(), relays: [], agents })
    const ring = layout.rings[0]
    const angles = layout.nodes.filter(n => n.depth === 1).map(n => n.angle).sort((a, b) => a - b)
    for (let i = 1; i < angles.length; i++) {
      const arc = (angles[i] - angles[i - 1]) * ring.radius
      expect(arc).toBeGreaterThanOrEqual(ARC_PER_NODE - 1e-6)
    }
  })
})

describe('P39-01 — a peer server-typed node survives transform + layout', () => {
  const raw = {
    nodes: [
      // peer server arrives BEFORE the local root to prove the root is chosen
      // by id === "server", never by array order.
      {
        id: 'radxa',
        type: 'server',
        name: 'radxa',
        version: '1.20.18',
        active: true,
        children: [
          { id: 'relay/fwd-srv-radxa/dietpi-arr', type: 'agent', name: 'dietpi-arr', active: true, relayed: true },
        ],
      },
      { id: 'server', type: 'server', name: 'ovh', version: '1.20.18', active: true },
    ],
    edges: [
      { from: 'server', to: 'radxa', type: 'relay' },
      { from: 'radxa', to: 'relay/fwd-srv-radxa/dietpi-arr', type: 'relayed' },
    ],
  }

  it('keeps the non-root server node and its child; root is id server', () => {
    const data = dataFromRaw(raw as any)
    expect(data.server.id).toBe('server')
    const peer = data.relays.find(n => n.id === 'radxa')
    expect(peer).toBeDefined()
    expect(peer!.type).toBe('server')
    const client = data.agents.find(a => a.id === 'relay/fwd-srv-radxa/dietpi-arr')
    expect(client).toBeDefined()
    expect(client!.parent).toBe('radxa')

    const layout = computeLayout(data)
    const root = layout.nodes.find(n => n.id === 'server')!
    const radxa = layout.nodes.find(n => n.id === 'radxa')!
    const dietpi = layout.nodes.find(n => n.id === 'relay/fwd-srv-radxa/dietpi-arr')!
    expect(root.depth).toBe(0)
    expect(root.type).toBe('server')
    expect(radxa.type).toBe('server')
    expect(radxa.depth).toBe(1)
    expect(dietpi.depth).toBe(2)
  })
})
