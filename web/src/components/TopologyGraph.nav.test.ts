// P31-152: a relayed agent's id is a PATH, not a token — the live chain reports
// `relay/fwd-srv-073dd2f8/balrog-win`. Interpolating that into `/agents/${id}`
// without encodeURIComponent hands the router three segments, `/agents/:id`
// never matches, and the click lands on a blank page. Dashboard.tsx,
// Agents.tsx and api/client.ts already encode; the topology edit dialog was the
// one navigator that did not.
//
// This cell drives the real click path (node glyph -> edit dialog -> "Open Agent
// Detail") and asserts the route the component PUSHES, not that a handler
// exists: delete the encodeURIComponent at the navigate() call site and the
// recorded pathname carries raw slashes, which reds this cell.
import { describe, it, expect, afterEach } from 'vitest'
import { createElement, act, type FC } from 'react'
import { createRoot, type Root } from 'react-dom/client'
import { MemoryRouter, useLocation } from 'react-router-dom'
import { TopologyGraph, type TopologyData } from './TopologyGraph'

const RELAYED_ID = 'relay/fwd-srv-073dd2f8/balrog-win'
const ENCODED_ROUTE = '/agents/relay%2Ffwd-srv-073dd2f8%2Fbalrog-win'

const data: TopologyData = {
  server: { id: 'srv', name: 'operator', version: '1.20.11', connected: true, active: true },
  relays: [
    { id: 'relay-a', name: 'relay-a', type: 'relay', connected: true, active: true },
  ],
  agents: [
    { id: RELAYED_ID, name: 'balrog-win', type: 'agent', connected: true, active: true, parent: 'relay-a', relayed: true },
  ],
}

// Same cast as TopologyGraph.render.test.ts: the prop type comes from a
// defaulted destructure, so the explicit FC shape is what createElement wants.
const Graph = TopologyGraph as unknown as FC<{ data?: TopologyData | null }>

;(globalThis as unknown as { IS_REACT_ACT_ENVIRONMENT: boolean }).IS_REACT_ACT_ENVIRONMENT = true

const paths: string[] = []

function LocationSpy() {
  paths.push(useLocation().pathname)
  return null
}

let root: Root | null = null
let host: HTMLDivElement | null = null

function render(): void {
  host = document.createElement('div')
  document.body.appendChild(host)
  root = createRoot(host)
  act(() => {
    root!.render(
      createElement(
        MemoryRouter,
        { initialEntries: ['/topology'] },
        createElement(LocationSpy, null),
        createElement(Graph, { data }),
      ),
    )
  })
}

function click(el: Element | null | undefined): void {
  if (!el) throw new Error('nothing to click — the element the flow needs is absent')
  act(() => {
    el.dispatchEvent(new MouseEvent('click', { bubbles: true }))
  })
}

afterEach(() => {
  if (root) act(() => root!.unmount())
  if (host && host.parentNode) host.parentNode.removeChild(host)
  root = null
  host = null
  paths.length = 0
})

describe('P31-152 — the topology edit dialog routes a relayed id as ONE segment', () => {
  it('encodes the slash-bearing agent id into the /agents/ route', () => {
    render()
    // The agent glyph is the only <circle stroke-width="2"> in a payload with one
    // agent; hop rings are drawn dashed and never carry the node stroke width.
    const glyph = Array.from(document.querySelectorAll('circle')).find(
      c => c.getAttribute('stroke-width') === '2',
    )
    click(glyph)

    const openDetail = Array.from(document.querySelectorAll('button')).find(b =>
      (b.textContent || '').includes('Open Agent Detail'),
    )
    // Without the dialog there is no navigator to test: fail loudly rather than
    // assert against a pathname that never changed.
    expect(openDetail, 'edit dialog did not open for the agent node').toBeTruthy()
    click(openDetail)

    expect(paths[paths.length - 1]).toBe(ENCODED_ROUTE)
    // The defect in one line: an unencoded id survives as raw slashes, i.e. the
    // route the router receives has more segments than /agents/:id can absorb.
    expect(paths[paths.length - 1]).not.toContain('relay/fwd-srv')
  })
})
