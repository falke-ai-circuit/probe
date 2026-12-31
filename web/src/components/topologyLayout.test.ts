import { describe, it, expect } from 'vitest'
import {
  computeLayout,
  layoutForce,
  dataFromRaw,
  fitTopologyScale,
  clientDisplayName,
  type Layout,
  type TopologyData,
  type TopologyNode,
} from './topologyLayout'
// Captured verbatim from the live OVH operator container on 2026-11-30
// (GET /api/v1/topology, 6 nodes / 6 edges). A fixture, not a mock: it is the
// bytes the server actually returned, including the duplicate id and the nested
// child, both of which the layout has to survive.
import ovhPayload from './__fixtures__/topology_ovh_live.json'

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

function fitScale(layout: Layout, width = 900, height = 340): number {
  return fitTopologyScale(layout, width, height)
}

function assertNoOverlap(layout: Layout, min = 1.5 * 28) {
  for (let i = 0; i < layout.nodes.length; i++) {
    for (let j = i + 1; j < layout.nodes.length; j++) {
      const d = Math.hypot(layout.nodes[i].x - layout.nodes[j].x, layout.nodes[i].y - layout.nodes[j].y)
      expect(d, `${layout.nodes[i].id} overlaps ${layout.nodes[j].id}: ${d}px`).toBeGreaterThanOrEqual(min - 1e-6)
    }
  }
}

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

describe('D — the REAL OVH payload survives transform + force layout', () => {
  const data = dataFromRaw(ovhPayload as any)

  it('keeps the nested second-hop client that only exists in children', () => {
    const client = 'relay/fwd-server-7b2fadc8c3ca/eas1-via-radxa'
    const inPayload = (ovhPayload as any).nodes.some((n: any) => n.id === client)
    expect(inPayload).toBe(false)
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

  it('keeps every node in the live payload, including the relayed child', () => {
    const layout = computeLayout(data)
    const expectedIds = new Set([
      data.server.id,
      ...data.relays.map(n => n.id),
      ...data.agents.map(n => n.id),
    ])
    expect(layout.nodes).toHaveLength(expectedIds.size)
    expect(new Set(layout.nodes.map(n => n.id))).toEqual(expectedIds)
    expect(layout.nodes.find(n => n.id === 'relay/fwd-server-7b2fadc8c3ca/eas1-via-radxa')).toBeDefined()
  })

  it('produces no duplicate React keys, no NaN and no overlapping nodes', () => {
    const layout = computeLayout(data)
    const keys = layout.nodes.map(n => n.id)
    expect(new Set(keys).size).toBe(keys.length)
    for (const n of layout.nodes) {
      expect(Number.isFinite(n.x) && Number.isFinite(n.y)).toBe(true)
    }
    assertNoOverlap(layout)
  })

  it('is stable across a re-fetch of the same document', () => {
    const a = computeLayout(dataFromRaw(ovhPayload as any))
    const b = computeLayout(dataFromRaw(ovhPayload as any))
    expect(b.nodes.map(n => [n.id, n.x, n.y])).toEqual(a.nodes.map(n => [n.id, n.x, n.y]))
    expect(b.edges).toEqual(a.edges)
  })
})

describe('P41-05 — D3 force-directed invariants', () => {
  const liveNodes: TopologyNode[] = (() => {
    const data = dataFromRaw(ovhPayload as any)
    return [
      { ...data.server, type: 'server', connected: data.server.connected, active: data.server.active },
      ...data.relays,
      ...data.agents,
    ]
  })()

  it('layoutForce over the live payload keeps every node and the root at the centre', () => {
    const layout = computeLayout(dataFromRaw(ovhPayload as any))
    const direct = layoutForce(liveNodes, layout.edges)
    expect(direct).toHaveLength(liveNodes.length)
    expect(direct.map(n => n.id)).toEqual(liveNodes.map(n => n.id))
    const root = direct.find(n => n.id === 'server')!
    expect(root.x).toBe(0)
    expect(root.y).toBe(0)
    const child = direct.find(n => n.id === 'relay/fwd-server-7b2fadc8c3ca/eas1-via-radxa')
    expect(child).toBeDefined()
  })

  it('two runs over the same payload are byte-identical', () => {
    const a = layoutForce(liveNodes, computeLayout(dataFromRaw(ovhPayload as any)).edges)
    const b = layoutForce(liveNodes, computeLayout(dataFromRaw(ovhPayload as any)).edges)
    expect(JSON.stringify(b.map(n => [n.id, n.x, n.y]))).toBe(JSON.stringify(a.map(n => [n.id, n.x, n.y])))
  })

  it('the live 6-node fixture fits at scale >= 0.75 (P41-12 legibility floor)', () => {
    const layout = computeLayout(dataFromRaw(ovhPayload as any))
    expect(layout.nodes).toHaveLength(6)
    expect(fitTopologyScale(layout, 1128, 338)).toBeGreaterThanOrEqual(0.75)
    expect(fitTopologyScale(layout, 900, 340)).toBeGreaterThanOrEqual(0.75)
  })

  it('12 nodes fit at scale >= 0.75 with zero overlapping pairs', () => {
    const agents = Array.from({ length: 12 }, (_, i) => node(`a-${String(i).padStart(2, '0')}`))
    const layout = computeLayout({ server: server(), relays: [], agents })
    expect(layout.nodes).toHaveLength(13)
    expect(fitScale(layout)).toBeGreaterThanOrEqual(0.75)
    expect(layout.outerRadius).toBeLessThanOrEqual(118.7)
    assertNoOverlap(layout)
  })

  it('30 nodes fit at scale >= 0.6 with zero overlapping pairs', () => {
    const agents = Array.from({ length: 30 }, (_, i) => node(`a-${String(i).padStart(2, '0')}`))
    const layout = computeLayout({ server: server(), relays: [], agents })
    expect(layout.nodes).toHaveLength(31)
    expect(fitScale(layout)).toBeGreaterThanOrEqual(0.6)
    expect(layout.outerRadius).toBeLessThanOrEqual(167.3)
    assertNoOverlap(layout)
  })

  it('parents stay closer to the root than their children', () => {
    const layout = computeLayout(mixed)
    const at = new Map(layout.nodes.map(n => [n.id, n]))
    for (const e of layout.edges) {
      const parent = at.get(e.from)!
      const child = at.get(e.to)!
      expect(dist(child.x, child.y), `${e.to} must sit farther than ${e.from}`)
        .toBeGreaterThan(dist(parent.x, parent.y))
    }
  })

  it('every node has finite geometry and no node is dropped', () => {
    const layout = computeLayout(mixed)
    expect(layout.nodes).toHaveLength(1 + mixed.relays!.length + mixed.agents.length)
    for (const n of layout.nodes) {
      expect(Number.isFinite(n.x)).toBe(true)
      expect(Number.isFinite(n.y)).toBe(true)
      expect(Number.isFinite(n.labelDx)).toBe(true)
      expect(Number.isFinite(n.labelDy)).toBe(true)
    }
    assertNoOverlap(layout)
  })
})

describe('A — hops stay readable and edges resolve', () => {
  const byId = (data: TopologyData) => {
    const layout = computeLayout(data)
    const map = new Map(layout.nodes.map(n => [n.id, n]))
    return { layout, at: (id: string) => map.get(id)! }
  }

  it('puts the server at the centre at depth 0', () => {
    const { at } = byId(mixed)
    const s = at('srv')
    expect(s.depth).toBe(0)
    expect(dist(s.x, s.y)).toBe(0)
  })

  it('keeps hop depth on every node', () => {
    const { at } = byId(mixed)
    expect(at('relay-a').depth).toBe(1)
    expect(at('relay-b').depth).toBe(1)
    expect(at('direct-1').depth).toBe(1)
    expect(at('via-a-1').depth).toBe(2)
    expect(at('relay-tier2').depth).toBe(2)
    expect(at('via-tier2-1').depth).toBe(3)
  })

  it('draws one edge per non-server node, correct parent, dashed only via a host', () => {
    const { layout } = byId(mixed)
    expect(layout.edges).toHaveLength(mixed.relays!.length + mixed.agents.length)
    const edge = (to: string) => layout.edges.find(e => e.to === to)!
    expect(edge('relay-a').from).toBe('srv')
    expect(edge('via-a-1').from).toBe('relay-a')
    expect(edge('via-tier2-1').from).toBe('relay-tier2')
    expect(edge('direct-1').relayed).toBe(false)
    expect(edge('via-a-1').relayed).toBe(true)
    expect(edge('relay-tier2').relayed).toBe(false)
  })
})

describe('B — determinism and no randomness', () => {
  it('two consecutive layouts of identical data are coordinate-identical', () => {
    const a = computeLayout(mixed)
    const b = computeLayout(mixed)
    expect(b.nodes.map(n => [n.id, n.x, n.y, n.depth])).toEqual(a.nodes.map(n => [n.id, n.x, n.y, n.depth]))
  })

  it('does not depend on the order the payload arrays arrive in', () => {
    const reordered: TopologyData = {
      server: mixed.server,
      relays: [...mixed.relays!].reverse(),
      agents: [...mixed.agents].reverse(),
    }
    const a = computeLayout(mixed)
    const b = computeLayout(reordered)
    expect(b.nodes.map(n => [n.id, n.x, n.y])).toEqual(a.nodes.map(n => [n.id, n.x, n.y]))
  })

  it('contains no randomness', () => {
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
    }
    expect(Number.isFinite(layout.outerRadius)).toBe(true)
    return layout
  }

  it('server only — no relays, no agents', () => {
    const layout = assertFinite({ server: server(), relays: [], agents: [] })
    expect(layout.nodes).toHaveLength(1)
    expect(layout.outerRadius).toBe(0)
  })

  it('relay with zero children', () => {
    const layout = assertFinite({ server: server(), relays: [node('relay-a', { type: 'relay' })], agents: [] })
    expect(layout.nodes).toHaveLength(2)
  })

  it('50 agents stay finite and do not share a position', () => {
    const agents = Array.from({ length: 50 }, (_, i) => node(`a-${String(i).padStart(2, '0')}`))
    const layout = assertFinite({ server: server(), relays: [], agents })
    expect(layout.nodes).toHaveLength(51)
    const seen = new Set(layout.nodes.map(n => `${n.x.toFixed(3)},${n.y.toFixed(3)}`))
    expect(seen.size).toBe(layout.nodes.length)
    assertNoOverlap(layout)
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

  it('a missing relays array (partial payload) does not crash', () => {
    const partial = { server: server(), agents: [node('a')] } as unknown as TopologyData
    const layout = assertFinite(partial)
    expect(layout.nodes).toHaveLength(2)
  })
})

describe('P39-01 — a peer server-typed node survives transform + layout', () => {
  const raw = {
    nodes: [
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
    expect(dist(radxa.x, radxa.y)).toBeLessThan(dist(dietpi.x, dietpi.y))
  })
})

describe('P41-13 relayed client label', () => {
  it('keeps the canonical relay name when origin is the short registration id', () => {
    const label = clientDisplayName({
      id: 'relay/fwd-srv-073dd2f8/dietpi-arr',
      name: 'relay/radxa-e54c/dietpi-arr',
      origin: 'radxa',
    })
    expect(label).toBe('relay/radxa-e54c/dietpi-arr')
    expect(label).toContain('radxa-e54c')
  })
})
