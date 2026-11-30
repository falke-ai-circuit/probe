// @vitest-environment happy-dom
//
// P30-19 — server nodes render RECTANGULAR, and the glyph distinction between a
// server and a relay survives it.
//
// Why this file asserts on the DOM and not on a snapshot: the defect is that
// the server glyph was a <polygon> of six points. A className or snapshot
// assertion passes with the hexagon still drawn (the snapshot gets updated, the
// operator still sees a hexagon). The shape itself is the contract, so the
// assertions below read the element that the browser paints: a <rect> for the
// server node and NO six-point <polygon> anywhere in the graph. A2/A5 live in
// the Go suite (internal/server/p3019_nest_under_peer_test.go) — the payload is
// the server's contract, the DOM is this component's.

import { describe, expect, it } from 'vitest'
import { createElement } from 'react'
import type { FC } from 'react'
import { createRoot } from 'react-dom/client'
import { act } from 'react'
import { MemoryRouter } from 'react-router-dom'
import { TopologyGraph } from './TopologyGraph'
import type { TopologyData, TopologyNode } from './TopologyGraph'

// p3019Graph types the component as what it is — a function component taking
// one OPTIONAL prop. createElement's overloads do not model an all-optional
// props object, so without this the props literal is checked against
// `Attributes` and rejected; a cast at the call site would hide the mismatch
// instead of stating the signature.
const p3019Graph: FC<{ data?: TopologyData | null }> = TopologyGraph

// p3019Render mounts the component with caller-owned data (the Dashboard path:
// `data` passed in means no polling) and returns the container.
async function p3019Render(data: TopologyData): Promise<HTMLElement> {
  const host = document.createElement('div')
  document.body.appendChild(host)
  const root = createRoot(host)
  await act(async () => {
    root.render(createElement(MemoryRouter, null, createElement(p3019Graph, { data })))
  })
  return host
}

// p3019NodeShapes finds the <g> that paints the node labelled `label` and
// returns its direct shape children. Selection is by the node's own label text
// plus the presence of a shape — no className, no test id, nothing that could
// pass while the wrong element is drawn.
function p3019NodeShapes(host: HTMLElement, label: string): { group: SVGGElement; shapes: Element[] } | null {
  const groups = Array.from(host.querySelectorAll('g')) as SVGGElement[]
  for (const group of groups) {
    const shapes = Array.from(group.children).filter(c =>
      ['rect', 'polygon', 'circle', 'path', 'ellipse'].includes(c.tagName.toLowerCase()),
    )
    if (shapes.length === 0) continue
    const texts = Array.from(group.querySelectorAll('text')).map(t => (t.textContent || '').trim())
    if (texts.includes(label)) return { group, shapes }
  }
  return null
}

// p3019Topology is the fixture: one server, one relay with one child, one
// direct agent. One machine, one peer node — the shape the operator reads.
function p3019Topology(serverName: string): TopologyData {
  return {
    server: { id: 'server', name: serverName, version: '1.20.4', connected: true, active: true },
    relays: [
      { id: 'radxa-e54c', name: 'radxa-e54c', version: '1.20.4', type: 'relay', connected: true, active: true },
    ],
    agents: [
      { id: 'relay/fwd-server-7b2fadc8c3ca/eas1', name: 'eas1', type: 'agent', connected: true, active: true, parent: 'radxa-e54c', relayed: true },
    ],
  }
}

describe('P30-19 server glyph', () => {
  it('A1: the server node is drawn as a <rect>, and no six-point <polygon> exists anywhere', async () => {
    const host = await p3019Render(p3019Topology('ovh-eu-1'))

    const server = p3019NodeShapes(host, 'ovh-eu-1')
    expect(server, 'the server node is not on the canvas at all').not.toBeNull()

    const kinds = server!.shapes.map(s => s.tagName.toLowerCase())
    expect(kinds, `server node shapes = ${JSON.stringify(kinds)}; want a rect and no polygon`).toContain('rect')
    expect(kinds).not.toContain('polygon')

    // The defect, stated as a count: the hexagon was the graph's only polygon.
    const polys = Array.from(host.querySelectorAll('polygon'))
    expect(polys.length, `graph still draws ${polys.length} polygon(s)`).toBe(0)
    for (const p of polys) {
      const pts = (p.getAttribute('points') || '').trim().split(/\s+/).filter(Boolean)
      expect(pts.length, 'a six-point polygon is the hexagon the unit removes').not.toBe(6)
    }

    // Rectangular, not accidentally square: the relay below is the square one.
    const rect = server!.shapes.find(s => s.tagName.toLowerCase() === 'rect')!
    const w = Number(rect.getAttribute('width'))
    const h = Number(rect.getAttribute('height'))
    expect(w > 0 && h > 0, `server rect has no area (${w}x${h})`).toBe(true)
    expect(w, `server rect is ${w}x${h} — a square is the relay glyph`).not.toBe(h)
  })

  it('A1b: the relay glyph is untouched — still a rounded <rect> — and stays distinguishable from the server', async () => {
    const host = await p3019Render(p3019Topology('ovh-eu-1'))

    const relay = p3019NodeShapes(host, 'radxa-e54c')
    expect(relay, 'the relay node is not on the canvas').not.toBeNull()
    const relayRect = relay!.shapes.find(s => s.tagName.toLowerCase() === 'rect')
    expect(relayRect, 'the relay glyph is not a rect (it must not be restyled)').toBeDefined()
    expect(relayRect!.getAttribute('rx'), 'the relay square lost its rounded corners').toBe('4')

    const server = p3019NodeShapes(host, 'ovh-eu-1')!
    const serverRect = server.shapes.find(s => s.tagName.toLowerCase() === 'rect')!
    const geometry = (r: Element) => ({
      w: Number(r.getAttribute('width')),
      h: Number(r.getAttribute('height')),
      rx: Number(r.getAttribute('rx') || 0),
    })
    const sv = geometry(serverRect)
    const rl = geometry(relayRect!)

    // Server: sharp corners, wider than tall. Relay: rounded square. Two
    // different silhouettes, so the operator never has to read the label to
    // tell a server from a relay.
    expect(sv.rx, 'server corners must be sharp so the silhouette differs from the rounded relay square').toBe(0)
    expect(sv.w !== rl.w || sv.h !== rl.h || sv.rx !== rl.rx, 'server and relay render identically').toBe(true)
    expect(sv.w > sv.h, `server rect ${sv.w}x${sv.h} is not wider than tall`).toBe(true)
  })

  it('A5: two genuinely different hosts still render as two nodes', async () => {
    const relays: TopologyNode[] = [
      { id: 'radxa-e54c', name: 'radxa-e54c', version: '1.20.4', type: 'relay', connected: true, active: true },
      { id: 'radxa-other', name: 'radxa-other', version: '1.20.4', type: 'relay', connected: true, active: true },
    ]
    const data: TopologyData = {
      server: { id: 'server', name: 'ovh-eu-1', connected: true, active: true },
      relays,
      agents: [],
    }
    const host = await p3019Render(data)

    const a = p3019NodeShapes(host, 'radxa-e54c')
    const b = p3019NodeShapes(host, 'radxa-other')
    expect(a, 'host one lost its node').not.toBeNull()
    expect(b, 'host two was merged away — two different hosts must stay two nodes').not.toBeNull()
    expect(a!.group).not.toBe(b!.group)
  })
})
