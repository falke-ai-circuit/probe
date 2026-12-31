// Render-level evidence for P30-02 clause D: the ring layout must not have
// cost the component any of its existing behaviour. The layout tests prove the
// geometry; these prove the SVG the component actually emits — node glyph per
// type, the connected/inactive distinction, and relayed-vs-direct edge styling.
//
// A CLIENT render (createRoot + act) is required, not renderToStaticMarkup: the
// component adopts its payload in an effect, so an SSR pass only ever emits
// "Loading topology…" — measured, that is the whole markup it returns. The
// environment is happy-dom (vitest.config.ts).
import { describe, it, expect, afterEach } from 'vitest'
import { createElement, act, type FC } from 'react'
import { createRoot, type Root } from 'react-dom/client'
import { MemoryRouter } from 'react-router-dom'
import { TopologyGraph, type TopologyData } from './TopologyGraph'

// The component's prop type comes from a defaulted destructure; cast to the
// explicit FC shape for createElement. The runtime contract is identical.
const Graph = TopologyGraph as unknown as FC<{ data?: TopologyData | null; zoom?: number }>

const data: TopologyData = {
  server: { id: 'srv', name: 'operator', version: '1.20.4', connected: true, active: true },
  relays: [
    { id: 'relay-a', name: 'relay-a', type: 'relay', connected: true, active: true },
    { id: 'relay-dead', name: 'relay-dead', type: 'relay', connected: false, active: false },
  ],
  agents: [
    { id: 'direct-1', name: 'direct-1', type: 'agent', connected: true, active: true },
    { id: 'client-1', name: 'client-1', type: 'agent', connected: true, active: true, parent: 'relay-a', relayed: true },
  ],
}

let root: Root | null = null
let host: HTMLDivElement | null = null

// react-dom's act() requires this flag; happy-dom does not set it, and without
// it every render prints "not configured to support act(...)" — noise that
// masks a real warning if one appears later.
;(globalThis as unknown as { IS_REACT_ACT_ENVIRONMENT: boolean }).IS_REACT_ACT_ENVIRONMENT = true

function render(payload: TopologyData = data): string {
  host = document.createElement('div')
  document.body.appendChild(host)
  root = createRoot(host)
  act(() => {
    root!.render(createElement(MemoryRouter, null, createElement(Graph, { data: payload })))
  })
  return host.innerHTML
}

afterEach(() => {
  if (root) act(() => root!.unmount())
  if (host && host.parentNode) host.parentNode.removeChild(host)
  root = null
  host = null
})

const count = (html: string, re: RegExp) => (html.match(re) || []).length

describe('D — the component still renders what it rendered before', () => {
  it('renders the payload at all (not the loading state)', () => {
    const html = render()
    expect(html).not.toContain('Loading topology')
    expect(html).toContain('<svg')
  })

  it('draws one glyph per node type: a server hexagon, rounded relay squares, agent circles', () => {
    const html = render()
    // P33-19 restored the operator's convention: every probe server is a
    // six-point <polygon> (the server node here), relays stay rounded rects,
    // clients stay circles.
    expect(count(html, /<polygon/g)).toBe(1)
    expect(count(html, /<rect[^>]*rx="4"/g)).toBe(2) // two relays
    // No sharp-cornered rect remains for the server — the relay rects all
    // carry rx=4.
    expect(count(html, /<rect(?![^>]*rx=)[^>]*stroke-width="2"/g)).toBe(0)
    expect(count(html, /<circle[^>]*stroke-width="2"/g)).toBe(2) // two agents
    // P41-05: force-directed layout has no radial hop rings.
    expect(count(html, /<circle[^>]*stroke-dasharray="2,6"/g)).toBe(0)
  })

  it('keeps the connected / inactive distinction', () => {
    const html = render()
    expect(html).toContain('INACTIVE')
    // happy-dom serialises inline style with a space after the colon; match the
    // rendered form, not the source form.
    expect(html).toMatch(/opacity:\s*0\.4/)
    expect(html).toContain('stroke-dasharray="4,3"')
    // The live relay is the contrasting case: full opacity, no inactive label.
    expect(html).toMatch(/opacity:\s*1/)
  })

  it('keeps relayed edges dashed and direct edges solid', () => {
    const html = render()
    // 6,4 is the relayed style: the client carried by relay-a must use it.
    expect(html).toContain('stroke-dasharray="6,4"')
    // server->relay-a, server->relay-dead and server->direct-1 are solid or
    // inactive-styled; at least one line must be explicitly non-dashed.
    expect(count(html, /<line[^>]*stroke-dasharray="none"/g)).toBeGreaterThanOrEqual(1)
  })

  it('renders the force-directed graph with every node and no radial hop rings', () => {
    const html = render()
    expect(html).not.toContain('1 hop')
    expect(html).not.toContain('2 hops')
    // four non-root nodes: two relays + two agents
    expect(count(html, /<circle[^>]*stroke-width="2"/g)).toBe(2)
    expect(count(html, /<rect[^>]*rx="4"/g)).toBe(2)
    expect(count(html, /<polygon/g)).toBe(1)
  })

  it('keeps the pan/zoom transform and the zoom controls', () => {
    const html = render()
    expect(html).toMatch(/translate\(/)
    expect(html).toMatch(/scale\(/)
    expect(html).toContain('Reset')
    expect(html).toContain('100%')
  })

  it('persists user zoom under probe_topology_zoom and honors the zoom prop', () => {
    localStorage.setItem('probe_topology_zoom', '1.5')
    const html = render()
    expect(html).toContain('150%')
    localStorage.removeItem('probe_topology_zoom')

    const host = document.createElement('div')
    document.body.appendChild(host)
    const r = createRoot(host)
    act(() => {
      r.render(createElement(MemoryRouter, null, createElement(Graph, { data, zoom: 1.25 })))
    })
    expect(host.innerHTML).toContain('125%')
    act(() => r.unmount())
    host.remove()
  })

  it('renders a lone server without crashing and without NaN', () => {
    const html = render({ server: data.server, relays: [], agents: [] })
    expect(count(html, /<polygon/g)).toBe(1)
    expect(count(html, /<rect(?![^>]*rx=)[^>]*stroke-width="2"/g)).toBe(0)
    expect(html).not.toContain('NaN')
  })
})
