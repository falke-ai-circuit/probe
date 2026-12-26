// @vitest-environment happy-dom
//
// P36-01 — CLIENTS render as CIRCLES.
//
// The operator's ask is about the glyph the dashboard paints for a client.
// These cells read the DOM the component emits (createRoot + act) and assert
// the painted element: a <circle> for every client, distinct from the server
// rect and the relay square, and never a <rect>/<polygon> for a client. The
// core dot is what makes the client circle distinguishable on the hop rings;
// its fill is the node's own theme colour, so no new colour enters the graph.
import { describe, it, expect, afterEach } from 'vitest'
import { createElement, act, type FC } from 'react'
import { createRoot, type Root } from 'react-dom/client'
import { MemoryRouter } from 'react-router-dom'
import { TopologyGraph, type TopologyData } from './TopologyGraph'
import { dataFromRaw } from './topologyLayout'

const Graph = TopologyGraph as unknown as FC<{ data?: TopologyData | null }>

;(globalThis as unknown as { IS_REACT_ACT_ENVIRONMENT: boolean }).IS_REACT_ACT_ENVIRONMENT = true

let root: Root | null = null
let host: HTMLDivElement | null = null

function render(payload: TopologyData): HTMLElement {
  host = document.createElement('div')
  document.body.appendChild(host)
  root = createRoot(host)
  act(() => {
    root!.render(createElement(MemoryRouter, null, createElement(Graph, { data: payload })))
  })
  return host
}

afterEach(() => {
  if (root) act(() => root!.unmount())
  if (host && host.parentNode) host.parentNode.removeChild(host)
  root = null
  host = null
})

// clientGroup finds the node <g> painting `label` — the group that owns a
// shape AND the label text, so a hop-ring caption or an edge cannot match.
function clientGroup(container: HTMLElement, label: string): SVGGElement | null {
  const groups = Array.from(container.querySelectorAll('g')) as SVGGElement[]
  for (const g of groups) {
    const shapes = Array.from(g.children).filter(c =>
      ['rect', 'polygon', 'circle', 'path', 'ellipse'].includes(c.tagName.toLowerCase()),
    )
    if (shapes.length === 0) continue
    const texts = Array.from(g.querySelectorAll('text')).map(t => (t.textContent || '').trim())
    if (texts.includes(label)) return g
  }
  return null
}

function clientFixture(): TopologyData {
  return {
    server: { id: 'srv', name: 'operator', version: '1.20.4', connected: true, active: true },
    relays: [
      { id: 'relay-a', name: 'relay-a', type: 'relay', connected: true, active: true },
    ],
    agents: [
      { id: 'direct-1', name: 'direct-1', type: 'agent', connected: true, active: true },
      { id: 'relay/fwd-server-x/eas1', name: 'eas1', type: 'agent', connected: true, active: true, parent: 'relay-a', relayed: true },
    ],
  }
}

describe('P36-01 clients are circles', () => {
  it('C1: a relayed client paints as a circle with a filled core — no rect, no polygon', () => {
    const container = render(clientFixture())
    const g = clientGroup(container, 'eas1')
    expect(g, 'the relayed client eas1 is not on the canvas').not.toBeNull()
    const shapes = Array.from(g!.children).filter(c =>
      ['rect', 'polygon', 'circle', 'path', 'ellipse'].includes(c.tagName.toLowerCase()),
    )
    const kinds = shapes.map(s => s.tagName.toLowerCase())
    expect(kinds, `client glyph = ${JSON.stringify(kinds)}; want circles only`).not.toContain('rect')
    expect(kinds).not.toContain('polygon')
    const circles = shapes.filter(s => s.tagName.toLowerCase() === 'circle')
    expect(circles.length, `client drew ${circles.length} circle(s); want outer ring + core`).toBe(2)
    const outer = circles.find(c => c.getAttribute('stroke-width') === '2')!
    expect(outer, 'client outer circle missing its stroke').toBeDefined()
    expect(Number(outer.getAttribute('r'))).toBeGreaterThan(0)
    // The core reuses the node's own theme colour — no new colour token.
    const core = circles.find(c => c !== outer)!
    expect(core.getAttribute('fill')).toBe(outer.getAttribute('stroke'))
  })

  it('C2: a direct client paints the same circular glyph', () => {
    const container = render(clientFixture())
    const g = clientGroup(container, 'direct-1')
    expect(g, 'the direct client direct-1 is not on the canvas').not.toBeNull()
    const circles = Array.from(g!.children).filter(c => c.tagName.toLowerCase() === 'circle')
    expect(circles.length, `direct client drew ${circles.length} circle(s); want 2`).toBe(2)
    expect(Array.from(g!.children).some(c => c.tagName.toLowerCase() === 'rect')).toBe(false)
  })

  it('C3: a client nested in the raw payload (relay children) renders as the circle glyph', () => {
    const raw = {
      nodes: [
        { id: 'server', type: 'server', name: 'operator', active: true },
        {
          id: 'fwd-server-x', type: 'relay', name: 'fwd-server-x', active: true,
          children: [
            { id: 'relay/fwd-server-x/eas1', type: 'agent', name: 'eas1', relayed: true, active: true, via: 'fwd-server-x' },
          ],
        },
      ],
      edges: [
        { from: 'server', to: 'fwd-server-x', type: 'relay' },
        { from: 'fwd-server-x', to: 'relay/fwd-server-x/eas1', type: 'relayed' },
      ],
    }
    const container = render(dataFromRaw(raw))
    const g = clientGroup(container, 'eas1')
    expect(g, 'the nested client is missing from the dashboard graph').not.toBeNull()
    const circles = Array.from(g!.children).filter(c => c.tagName.toLowerCase() === 'circle')
    expect(circles.length, `nested client drew ${circles.length} circle(s); want 2`).toBe(2)
    expect(Array.from(g!.children).some(c => c.tagName.toLowerCase() === 'rect')).toBe(false)
  })

  it('C4: an inactive client stays circular, keeps INACTIVE readable and its status styling', () => {
    const payload: TopologyData = {
      server: { id: 'srv', name: 'operator', connected: true, active: true },
      relays: [],
      agents: [
        { id: 'client-dead', name: 'client-dead', type: 'agent', connected: false, active: false },
      ],
    }
    const container = render(payload)
    const g = clientGroup(container, 'client-dead')
    expect(g, 'the inactive client is not on the canvas').not.toBeNull()
    const circles = Array.from(g!.children).filter(c => c.tagName.toLowerCase() === 'circle')
    expect(circles.length).toBe(2)
    const outer = circles.find(c => c.getAttribute('stroke-width') === '2')!
    expect(outer.getAttribute('stroke-dasharray')).toBe('4,3')
    const texts = Array.from(g!.querySelectorAll('text')).map(t => (t.textContent || '').trim())
    expect(texts).toContain('client-dead')
    expect(texts).toContain('INACTIVE')
    const core = circles.find(c => c !== outer)!
    expect(core.getAttribute('fill')).toBe(outer.getAttribute('stroke'))
  })
})
