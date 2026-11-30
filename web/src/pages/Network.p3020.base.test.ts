// @vitest-environment happy-dom
//
// P30-20 — the Network TAB itself, driven through its own data path.
//
// The A4 cell in Network.p3020.test.ts walks transformTopology → TopologyGraph,
// which is where the edge is dropped TODAY. It cannot run on the base tree at
// all: at 55bdd34 the transform is not exported and TopologyData has no uplink
// field, so that file fails to import rather than failing an assertion — a
// compile-level red, which is weaker evidence than a rendered page that draws
// the wrong graph.
//
// This file is the behavioural red/green: it mounts the real /network page with
// the API mocked to return the exact payload the Radxa server produced (with an
// uplink edge naming ws://139.99.209.235:7701/ws) and asserts on the DOM the
// browser paints. Run identically at base and on the fix:
//
//	base 55bdd34 → no uplink segment, upstream label absent   (RED)
//	fix          → one uplink segment, upstream label present (GREEN)

import { describe, expect, it, vi, beforeEach } from 'vitest'
import { createElement } from 'react'
import { createRoot } from 'react-dom/client'
import { act } from 'react'
import { MemoryRouter } from 'react-router-dom'

const p3020Topology = {
  nodes: [
    { id: 'server', type: 'server', name: 'radxa-e54c', version: '1.20.4', active: true },
    { id: 'client-1', type: 'agent', name: 'client-1', active: true },
  ],
  edges: [
    { from: 'server', to: 'client-1', type: 'direct' },
    {
      from: 'server',
      to: 'ovh-eu-1',
      type: 'uplink',
      upstream: 'ws://139.99.209.235:7701/ws',
      state: 'up',
      peer: { id: 'ovh-eu-1', name: 'ovh-eu-1', version: '1.20.4' },
    },
  ],
}

vi.mock('../api/client', () => ({
  ApiError: class extends Error {},
  api: {
    getTopology: async () => p3020Topology,
    listPeers: async () => ({ peers: [] }),
    forwardPolicy: async () => ({}),
  },
}))

import Network from './Network'

describe('P30-20 Network page', () => {
  beforeEach(() => {
    document.body.innerHTML = ''
  })

  it('draws the uplink the payload names', async () => {
    const host = document.createElement('div')
    document.body.appendChild(host)
    const root = createRoot(host)
    await act(async () => {
      root.render(createElement(MemoryRouter, null, createElement(Network)))
    })
    // The page fetches in an effect; give the mocked promise a turn.
    await act(async () => { await Promise.resolve() })

    const texts = Array.from(host.querySelectorAll('text')).map(t => (t.textContent || '').trim())
    const uplinkLines = Array.from(host.querySelectorAll('line')).filter(
      l => l.getAttribute('data-edge-type') === 'uplink',
    )

    expect(texts, `painted labels = ${JSON.stringify(texts)}`).toContain('ovh-eu-1')
    expect(
      uplinkLines.length,
      `uplink segments = ${uplinkLines.length}; the payload named ws://139.99.209.235:7701/ws and the tab drew ${uplinkLines.length} upstream arrow(s)`,
    ).toBe(1)
  })
})
