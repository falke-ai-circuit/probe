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
import { describe, it, expect, afterEach, vi } from 'vitest'
import { createElement, act, type FC } from 'react'
import { createRoot, type Root } from 'react-dom/client'
import { MemoryRouter, useLocation } from 'react-router-dom'
import { api, ApiError } from '../api/client'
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

function render(payload: TopologyData = data): void {
  host = document.createElement('div')
  document.body.appendChild(host)
  root = createRoot(host)
  act(() => {
    root!.render(
      createElement(
        MemoryRouter,
        { initialEntries: ['/topology'] },
        createElement(LocationSpy, null),
        createElement(Graph, { data: payload }),
      ),
    )
  })
}

const peerServerData: TopologyData = {
  server: { id: 'srv', name: 'operator', version: '1.20.18', connected: true, active: true },
  relays: [
    { id: 'radxa', name: 'radxa', type: 'server', connected: true, active: true },
    { id: 'relay-a', name: 'relay-a', type: 'relay', connected: true, active: true },
  ],
  agents: [
    { id: 'agent-1', name: 'agent-1', type: 'agent', connected: true, active: true },
  ],
}

function glyph(id: string): Element | null {
  return document.querySelector(`g[data-node-id="${id}"]`)
}

function menuButton(label: string): HTMLButtonElement | undefined {
  return Array.from(document.querySelectorAll('[role="menu"] button')).find(
    b => (b.textContent || '').trim() === label,
  ) as HTMLButtonElement | undefined
}

function menuLabels(): string[] {
  return Array.from(document.querySelectorAll('[role="menu"] button')).map(
    b => (b.textContent || '').trim(),
  )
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
  vi.restoreAllMocks()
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

describe('P41-06 — the dashboard node menu is themed and per-type', () => {
  it('opens a role=menu surface with only the actions each node type allows', () => {
    render(peerServerData)

    click(glyph('srv'))
    expect(document.querySelector('[role="menu"]')).toBeTruthy()
    expect(menuLabels()).toContain('Reconfigure All Agents…')
    expect(menuLabels().join(' ')).not.toMatch(/Remove|Decommission|Open Agent Detail|Open Server Window/)

    click(glyph('radxa'))
    expect(menuLabels()).toContain('Open Server Window')
    expect(menuLabels()).toContain('Remove Server')
    expect(menuLabels()).not.toContain('Decommission Agent')
    expect(menuLabels()).not.toContain('Open Agent Detail')

    click(glyph('relay-a'))
    expect(menuLabels()).toEqual(['Remove Relay'])

    click(glyph('agent-1'))
    expect(menuLabels()).toContain('Open Agent Detail')
    expect(menuLabels()).toContain('Remove Agent')
    expect(menuLabels()).toContain('Decommission Agent')
    expect(menuLabels()).not.toContain('Remove Server')
  })

  it('removes an agent through DELETE /api/v1/agents/{id} and reports the endpoint', async () => {
    const del = vi.spyOn(api, 'deleteAgent').mockResolvedValue({ removed: 'agent-1' })
    render(peerServerData)
    click(glyph('agent-1'))
    click(menuButton('Remove Agent'))
    await act(async () => { await Promise.resolve() })
    expect(del).toHaveBeenCalledWith('agent-1')
    expect(document.querySelector('[role="status"]')?.textContent).toContain('DELETE /api/v1/agents/agent-1')
  })

  it('surfaces a 409 AGENT_CONNECTED refusal instead of a dead click', async () => {
    vi.spyOn(api, 'deleteAgent').mockRejectedValue(
      new ApiError('AGENT_CONNECTED', 'agent agent-1 is connected; disconnect it before deleting', 409),
    )
    render(peerServerData)
    click(glyph('agent-1'))
    click(menuButton('Remove Agent'))
    await act(async () => { await Promise.resolve() })
    const text = document.querySelector('[role="status"]')?.textContent || ''
    expect(text).toContain('AGENT_CONNECTED')
    expect(text).toContain('disconnect it first')
  })

  it('decommission asks with a typed confirm, revokes, then deletes', async () => {
    const revoke = vi.spyOn(api, 'revokeAgent').mockResolvedValue({ revoked: 'agent-1' })
    const del = vi.spyOn(api, 'deleteAgent').mockResolvedValue({ removed: 'agent-1' })
    render(peerServerData)
    click(glyph('agent-1'))
    click(menuButton('Decommission Agent'))

    const confirm = menuButton('Confirm Decommission')
    expect(confirm).toBeTruthy()
    expect(confirm!.disabled).toBe(true)

    const input = document.querySelector('input[aria-label="Decommission confirmation"]') as HTMLInputElement
    const setter = Object.getOwnPropertyDescriptor(HTMLInputElement.prototype, 'value')!.set!
    act(() => {
      setter.call(input, 'agent-1')
      input.dispatchEvent(new Event('input', { bubbles: true }))
    })
    expect(menuButton('Confirm Decommission')!.disabled).toBe(false)
    click(menuButton('Confirm Decommission'))
    await act(async () => { await Promise.resolve(); await Promise.resolve() })
    expect(revoke).toHaveBeenCalledWith('agent-1')
    expect(del).toHaveBeenCalledWith('agent-1')
    expect(document.querySelector('[role="status"]')?.textContent).toContain('/revoke')
    expect(document.querySelector('[role="status"]')?.textContent).toContain('DELETE /api/v1/agents/agent-1')
  })

  it('removes a peer server/relay through DELETE /api/v1/servers/{id}', async () => {
    const del = vi.spyOn(api, 'deleteServer').mockResolvedValue({ removed: 'radxa' })
    render(peerServerData)
    click(glyph('radxa'))
    click(menuButton('Remove Server'))
    await act(async () => { await Promise.resolve() })
    expect(del).toHaveBeenCalledWith('radxa')
    expect(document.querySelector('[role="status"]')?.textContent).toContain('DELETE /api/v1/servers/radxa')
  })
})
