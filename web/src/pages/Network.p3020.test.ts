// @vitest-environment happy-dom
//
// P30-20 — the Network tab renders this server's OWN uplink.
//
// The measured defect (Radxa, 2026-11-30): the payload named a live upstream and
// the tab drew a server with nothing above it. The backend half of that is the
// Go suite (p3020_uplink_edge_test.go); this file is the RENDER contract, and it
// deliberately walks the production path rather than a hand-built fixture:
//
//	raw /topology payload → transformTopology() → TopologyGraph → DOM
//
// The transform is where an edge gets silently discarded (it builds parentMap
// from every edge but only nodes present in `nodes` are ever drawn), so a test
// that fed TopologyData directly would pass while the tab stayed empty.
//
// A2 (degraded-but-named) is proven at the DOM too: an edge whose state is down
// must still be drawn — dashed and without a live node — because the alternative
// the operator lived with was no arrow at all.

import { describe, expect, it } from 'vitest'
import { createElement } from 'react'
import type { FC } from 'react'
import { createRoot } from 'react-dom/client'
import { act } from 'react'
import { MemoryRouter } from 'react-router-dom'
import { TopologyGraph } from '../components/TopologyGraph'
import type { TopologyData } from '../components/TopologyGraph'
import { transformTopology } from '../pages/Network'

const p3020Graph: FC<{ data?: TopologyData | null }> = TopologyGraph

async function p3020Render(data: TopologyData): Promise<HTMLElement> {
  const host = document.createElement('div')
  document.body.appendChild(host)
  const root = createRoot(host)
  await act(async () => {
    root.render(createElement(MemoryRouter, null, createElement(p3020Graph, { data })))
  })
  return host
}

// p3020Payload is the wire shape Radxa produced MINUS the fix: a server node, a
// direct client, a relayed client, and (the thing under test) one uplink edge
// naming the ws URL this server dials.
function p3020Payload(state: 'up' | 'down', withUplink = true) {
  const edges: { from: string; to: string; type?: string; upstream?: string; state?: string; state_reason?: string; peer?: { id: string; name: string; version?: string } }[] = [
    { from: 'server', to: 'client-1', type: 'direct' },
  ]
  const nodes = [
    { id: 'server', type: 'server', name: 'radxa-e54c', version: '1.20.4', active: true },
    { id: 'client-1', type: 'agent', name: 'client-1', active: true },
  ]
  if (withUplink) {
    edges.push({
      from: 'server',
      to: 'ovh-eu-1',
      type: 'uplink',
      upstream: 'ws://139.99.209.235:7701/ws',
      state,
      state_reason: state === 'down' ? 'peer link dropped and is retrying' : '',
      peer: { id: 'ovh-eu-1', name: 'ovh-eu-1', version: '1.20.4' },
    })
  }
  return { nodes, edges }
}

// p3020NodeLabels lists every text the graph paints, so a missing node is
// distinguished from a node drawn without a label.
function p3020Texts(host: HTMLElement): string[] {
  return Array.from(host.querySelectorAll('text')).map(t => (t.textContent || '').trim())
}

// p3020Lines returns every drawn segment with its stroke and dash array.
function p3020Lines(host: HTMLElement): { x1: string; y1: string; x2: string; y2: string; dash: string; kind: string; state: string; title: string }[] {
  return Array.from(host.querySelectorAll('line')).map(l => ({
    x1: l.getAttribute('x1') || '',
    y1: l.getAttribute('y1') || '',
    x2: l.getAttribute('x2') || '',
    y2: l.getAttribute('y2') || '',
    dash: l.getAttribute('stroke-dasharray') || '',
    kind: l.getAttribute('data-edge-type') || '',
    state: l.getAttribute('data-edge-state') || '',
    // The hover title is rendered content, not decoration: it is where the
    // degraded edge states its address and its reason.
    title: (l.querySelector('title')?.textContent || '').trim(),
  }))
}

describe('P30-20 network view renders the server’s own uplink', () => {
  it('A4: the upstream node and its edge are drawn for a live uplink', async () => {
    const topo = transformTopology(p3020Payload('up'))
    expect(topo, 'transformTopology returned null for a well-formed payload').not.toBeNull()
    expect(
      topo!.uplinks?.length,
      `transform dropped the uplink edge: uplinks=${JSON.stringify(topo!.uplinks)}`,
    ).toBe(1)

    const host = await p3020Render(topo!)
    const texts = p3020Texts(host)

    // The upstream is on the canvas, labelled by its own declared name.
    expect(texts, `upstream node missing; painted labels = ${JSON.stringify(texts)}`).toContain('ovh-eu-1')

    // Its edge is a drawn segment, and it is the only one whose endpoints are
    // the server and the upstream — a segment count is not enough.
    const lines = p3020Lines(host)
    expect(lines.length, `graph drew ${lines.length} segments, want 2 (client + uplink)`).toBe(2)

    // The uplink is identified by what it IS on the wire, not by segment order.
    const uplink = lines.filter(l => l.kind === 'uplink')
    expect(uplink.length, `uplink segments = ${uplink.length}, want 1 (lines=${JSON.stringify(lines)})`).toBe(1)
    expect(uplink[0].state, 'live uplink segment is not marked up').toBe('up')

    // Geometry, not decoration: the upstream sits ABOVE the server row on screen
    // (this server dials outward), so the segment runs upward — y2 < y1. The
    // endpoints are inset to the node silhouettes, so both differ; the SIGN is
    // the assertion.
    const y1 = Number(uplink[0].y1)
    const y2 = Number(uplink[0].y2)
    expect(y2 < y1, `uplink segment runs ${y1} -> ${y2}; the upstream must be drawn above the server`).toBe(true)
    expect(uplink[0].title, 'uplink segment does not carry its address').toContain('139.99.209.235')
  })

  it('A2: a DOWN uplink is still drawn, dashed and named — not dropped', async () => {
    const topo = transformTopology(p3020Payload('down'))
    expect(topo!.uplinks?.length, 'a degraded uplink was dropped by the transform').toBe(1)

    const host = await p3020Render(topo!)
    const texts = p3020Texts(host)

    // Named even while down: the operator still reads where this server goes.
    expect(texts, `degraded upstream node missing; labels = ${JSON.stringify(texts)}`).toContain('ovh-eu-1')

    // Two segments — the client edge and the degraded uplink. Absence is the
    // defect, so the count is the assertion.
    const lines = p3020Lines(host)
    expect(lines.length, `degraded uplink was not drawn (${lines.length} segments)`).toBe(2)

    // The degraded edge is the uplink segment, marked down and dashed so it
    // never reads as a live link.
    const uplink = lines.filter(l => l.kind === 'uplink')
    expect(uplink.length, `degraded uplink was not drawn (lines=${JSON.stringify(lines)})`).toBe(1)
    expect(uplink[0].state, 'degraded uplink is not marked down').toBe('down')
    expect(uplink[0].dash, 'a down link drew solid — it must not look live').not.toBe('none')

    // The reason travels with the edge to the operator (the segment's title),
    // rather than the payload being the only place it exists.
    expect(uplink[0].title, `degraded reason is not rendered; title=${JSON.stringify(uplink[0].title)}`).toContain('retrying')
    expect(uplink[0].title, 'degraded title lost the address').toContain('139.99.209.235')
  })

  it('A3: a server with no uplink renders exactly the old graph — no invented upstream row', async () => {
    const topo = transformTopology(p3020Payload('up', false))
    expect(topo!.uplinks?.length, 'transform invented an uplink for a payload that has none').toBe(0)

    const host = await p3020Render(topo!)
    const texts = p3020Texts(host)
    expect(texts, 'an upstream node appeared with no uplink in the payload').not.toContain('139.99.209.235')

    const lines = p3020Lines(host)
    expect(lines.length, `no-uplink graph drew ${lines.length} segments, want 1 (the client edge only)`).toBe(1)

    // The server keeps its geometry when nothing is above it. In the ring
    // layout (P30-02) the server IS the centre, so the invariant is that its
    // glyph sits at the origin — and, the P30-20 claim, that a real uplink does
    // not displace it: the peer is drawn on the vertical axis beyond the rings,
    // the centre does not move. Checked against the no-uplink graph here and
    // re-checked against the with-uplink payload so "conditional on a real
    // link" is measured rather than asserted.
    // P33-19: the server glyph is a hexagon (<polygon>), not a rect. Its centre
    // is the mean of the six points.
    const serverCentre = (h: HTMLElement) => {
      const poly = Array.from(h.querySelectorAll('polygon')).find(p => !p.getAttribute('transform'))
      expect(poly, 'server hexagon missing').toBeDefined()
      const pts = (poly!.getAttribute('points') || '').trim().split(/\s+/).filter(Boolean)
      const xs = pts.map(p => Number(p.split(',')[0]))
      const ys = pts.map(p => Number(p.split(',')[1]))
      return {
        x: xs.reduce((a, b) => a + b, 0) / xs.length,
        y: ys.reduce((a, b) => a + b, 0) / ys.length,
      }
    }
    const withoutUplink = serverCentre(host)
    expect(withoutUplink.x, `server left the centre: x=${withoutUplink.x}`).toBe(0)
    expect(withoutUplink.y, `server left the centre: y=${withoutUplink.y}`).toBe(0)

    const withUplink = serverCentre(await p3020Render(transformTopology(p3020Payload('up'))!))
    expect(withUplink, 'a live uplink moved the server node').toEqual(withoutUplink)
  })
})
