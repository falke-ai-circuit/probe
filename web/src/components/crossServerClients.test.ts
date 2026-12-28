// @vitest-environment happy-dom
//
// P36-08 — CLIENTS ANNOUNCED OVER ANOTHER SERVER'S CONNECTION ARE VISIBLE ON
// EVERY DASHBOARD.
//
// A client announced by a peer (relay children in the /topology payload) used
// to exist only nested inside the peer node. These cells read the DOM the
// dashboard actually emits and assert: (a) the client is listed with the origin
// server/connection it arrived through AND its live status, (b) the same client
// announced twice renders once, (c) the peer node stays on the graph and direct
// clients are unchanged.
import { describe, it, expect, afterEach, vi } from 'vitest'
import { createElement, act, type FC } from 'react'
import { createRoot, type Root } from 'react-dom/client'
import { MemoryRouter } from 'react-router-dom'
import { dataFromRaw, clientDisplayName } from './topologyLayout'

const topology = {
  nodes: [
    { id: 'server', type: 'server', name: 'operator', active: true },
    {
      id: 'radxa-e54c', type: 'relay', name: 'radxa-e54c', active: true,
      advertises: true, advertised_children: 2,
      children: [
        // announced by the peer: no direct channel of this server's own.
        // P36-16: the relay advertises Name = clientID(relayID, name)
        // (internal/relay/relay.go clientID), so on the wire the name IS the
        // composed id — the panel/graph must show the short name while the
        // link target stays this id.
        { id: 'relay/radxa-e54c/edge-1', type: 'agent', name: 'relay/radxa-e54c/edge-1', version: '1.20.14', active: true, via: 'radxa-e54c', forwarded: false, relayed: false },
        // a second peer announces the SAME client id (overlapping paths)
      ],
    },
    {
      id: 'fwd-server-b', type: 'relay', name: 'fwd-server-b', active: true,
      advertises: true, advertised_children: 1,
      children: [
        { id: 'relay/radxa-e54c/edge-1', type: 'agent', name: 'relay/radxa-e54c/edge-1', version: '1.20.14', active: true, via: 'fwd-server-b' },
      ],
    },
    { id: 'direct-1', type: 'agent', name: 'direct-1', active: true },
  ],
  edges: [
    { from: 'server', to: 'radxa-e54c', type: 'relay' },
    { from: 'server', to: 'fwd-server-b', type: 'relay' },
    { from: 'server', to: 'direct-1', type: 'direct' },
  ],
}

vi.mock('../api/client', () => ({
  api: {
    getHealth: () => Promise.resolve({ status: 'ok', total_agents: 3, active_agents: 3, stale_agents: 0, uptime_seconds: 10 }),
    listAgents: () => Promise.resolve([]),
    listTasks: () => Promise.resolve([]),
    getTopology: () => Promise.resolve(topology),
  },
}))

import Dashboard from '../pages/Dashboard'

;(globalThis as unknown as { IS_REACT_ACT_ENVIRONMENT: boolean }).IS_REACT_ACT_ENVIRONMENT = true

let root: Root | null = null
let host: HTMLDivElement | null = null

afterEach(() => {
  if (root) act(() => root!.unmount())
  if (host && host.parentNode) host.parentNode.removeChild(host)
  root = null
  host = null
})

async function renderDashboard(): Promise<HTMLElement> {
  host = document.createElement('div')
  document.body.appendChild(host)
  root = createRoot(host)
  await act(async () => {
    root!.render(createElement(MemoryRouter, null, createElement(Dashboard as FC, null)))
  })
  await act(async () => { await Promise.resolve() })
  return host
}

describe('P36-08 cross-server announced clients', () => {
  it('D1: an announced client appears on the dashboard with its origin and live status', async () => {
    const c = await renderDashboard()
    const panel = c.querySelector('#cross-server-clients')
    expect(panel, 'no cross-server clients panel on the dashboard').not.toBeNull()
    const rows = Array.from(panel!.querySelectorAll('tbody tr'))
    expect(rows.length, 'expected exactly one row for the announced client').toBe(1)
    const cells = Array.from(rows[0].querySelectorAll('td')).map(td => (td.textContent || '').trim())
    expect(cells[0]).toBe('edge-1')
    expect(cells[1], `origin cell = ${cells[1]}`).toBe('radxa-e54c')
    expect(cells[2].toLowerCase()).toContain('active')
    expect(cells[3]).toBe('announced')
  })

  it('D2: the same client announced by two peers renders once (deduped)', async () => {
    const c = await renderDashboard()
    const rows = Array.from(c.querySelectorAll('#cross-server-clients tbody tr'))
    expect(rows.length).toBe(1)
    // and the graph itself carries one node for it, never two
    const labels = Array.from(c.querySelectorAll('svg text')).map(t => (t.textContent || '').trim())
    expect(labels.filter(t => t === 'edge-1').length).toBe(1)
  })

  it('D3: the peer node stays on the graph and direct clients are unchanged', async () => {
    const c = await renderDashboard()
    const labels = Array.from(c.querySelectorAll('svg text')).map(t => (t.textContent || '').trim())
    expect(labels, 'the peer relay node is hidden').toContain('radxa-e54c')
    expect(labels, 'a direct client disappeared').toContain('direct-1')
    // the graph labels the announced client with the connection it arrived by
    expect(labels).toContain('via radxa-e54c')
    // a direct client carries no origin label
    const direct = dataFromRaw(topology).agents.find(a => a.id === 'direct-1')!
    expect(direct.origin).toBeUndefined()
  })

  it('D4: dataFromRaw marks the origin and dedupes by client id', () => {
    const d = dataFromRaw(topology)
    expect(d.crossServer, 'crossServer list missing').toBeDefined()
    expect(d.crossServer!.length).toBe(1)
    expect(d.crossServer![0].id).toBe('relay/radxa-e54c/edge-1')
    expect(d.crossServer![0].origin).toBe('radxa-e54c')
    expect(d.crossServer![0].originName).toBe('radxa-e54c')
    expect(d.crossServer![0].active).toBe(true)
    // relays (peers) are untouched by the client transform
    expect(d.relays.map(r => r.id).sort()).toEqual(['fwd-server-b', 'radxa-e54c'])
  })

  // P36-16 — the panel/graph show the SHORT name for an announced client while
  // the link target keeps the real client id; the prefix is only stripped when
  // the id's own origin segment matches the row's origin field.
  it('D5: composed id -> short display name; link target unchanged; mismatch not truncated', async () => {
    const c = await renderDashboard()
    const panel = c.querySelector('#cross-server-clients')!
    const row = panel.querySelector('tbody tr')!
    const link = row.querySelector('a')!
    expect((link.textContent || '').trim()).toBe('edge-1')
    // the id link still targets the real client id
    expect(link.getAttribute('href')).toBe('/agents/' + encodeURIComponent('relay/radxa-e54c/edge-1'))
    // the origin label is intact
    const cells = Array.from(row.querySelectorAll('td')).map(td => (td.textContent || '').trim())
    expect(cells[1]).toBe('radxa-e54c')
    // the graph label is short and still says which link it came by
    const labels = Array.from(c.querySelectorAll('svg text')).map(t => (t.textContent || '').trim())
    expect(labels).toContain('edge-1')
    expect(labels).toContain('via radxa-e54c')
    expect(labels).not.toContain('relay/radxa-e54c/edge-1')

    // helper contract: strip only when the origin segment matches the row origin
    expect(clientDisplayName({ id: 'relay/radxa-e54c/edge-1', name: 'relay/radxa-e54c/edge-1', origin: 'radxa-e54c' })).toBe('edge-1')
    expect(clientDisplayName({ id: 'radxa-e54c/edge-1', name: 'radxa-e54c/edge-1', origin: 'radxa-e54c' })).toBe('edge-1')
    expect(clientDisplayName({ id: 'relay/radxa-e54c/edge-1', name: 'relay/radxa-e54c/edge-1', origin: 'fwd-server-b' })).toBe('relay/radxa-e54c/edge-1')
    // no origin (direct client): untouched
    expect(clientDisplayName({ id: 'direct-1', name: 'direct-1' })).toBe('direct-1')
  })
})
