// P30-03 clause B, at the component: an agent that LOOKS idle (so the row
// offers Delete) but still holds a live route must be refused in words, and the
// row must stay. This is the reachable path — the unit's whole point is that the
// API is the authority, not the status column.
//
// Falsifying run: on base d49774c there is no delete control at all, so the
// query for the button returns null and this test cannot even reach the click.
// The second falsifier is a UI that reports 409 as success or as a bare
// "Error: 409" — asserted against the exact sentence below.
//
// A client render (createRoot + act) is required: the component loads its roster
// in an effect, so a static markup pass only emits the loading state.
import { describe, it, expect, afterEach, beforeEach, vi } from 'vitest'
import { createElement, act, type FC } from 'react'
import { createRoot, type Root } from 'react-dom/client'
import { MemoryRouter } from 'react-router-dom'

const staleButLive = {
  agent_id: 'agent-idle-looking',
  name: 'agent-idle-looking',
  version: 'v1.20.4',
  os: 'linux',
  arch: 'amd64',
  mode: 'outbound',
  connected_at: '',
  last_heartbeat: '',
  status: 'stale',
  uptime_seconds: 0,
  error_count: 0,
  health_score: 0.5,
}

// The server refuses: a live route exists despite the row reading stale.
const connectedRefusal = Object.assign(new Error('agent agent-idle-looking is connected; disconnect it before deleting'), {
  code: 'AGENT_CONNECTED',
})

vi.mock('../api/client', async () => {
  const actual = await vi.importActual<typeof import('../api/client')>('../api/client')
  return {
    ...actual,
    api: {
      ...actual.api,
      listAgents: vi.fn(async () => [staleButLive]),
      deleteAgent: vi.fn(async () => {
        throw connectedRefusal
      }),
    },
  }
})

import Agents from './Agents'

const Page = Agents as unknown as FC

;(globalThis as unknown as { IS_REACT_ACT_ENVIRONMENT: boolean }).IS_REACT_ACT_ENVIRONMENT = true

let root: Root | null = null
let host: HTMLDivElement | null = null

async function mount(): Promise<HTMLDivElement> {
  host = document.createElement('div')
  document.body.appendChild(host)
  root = createRoot(host)
  await act(async () => {
    root!.render(createElement(MemoryRouter, null, createElement(Page)))
  })
  // The roster arrives from an async effect; one more flush settles it.
  await act(async () => { await Promise.resolve() })
  return host
}

afterEach(() => {
  if (root) act(() => root!.unmount())
  if (host && host.parentNode) host.parentNode.removeChild(host)
  root = null
  host = null
})

beforeEach(() => {
  window.localStorage.clear()
})

const button = (el: HTMLElement, testid: string) => el.querySelector(`[data-testid="${testid}"]`) as HTMLButtonElement | null

describe('B — a stale-looking agent that the server refuses', () => {
  it('offers Delete on the row, then reports the connected reason and keeps the row', async () => {
    const el = await mount()

    const del = button(el, 'delete-agent-idle-looking')
    expect(del, 'no delete control on a non-active row').not.toBeNull()

    await act(async () => {
      del!.click()
    })

    // Confirmation step: the id is named before anything is destroyed.
    expect(el.textContent).toContain('Delete agent?')
    expect(el.textContent).toContain('agent-idle-looking')

    const confirm = button(el, 'confirm-delete')
    expect(confirm, 'confirmation modal did not render a confirm control').not.toBeNull()

    await act(async () => {
      confirm!.click()
      await Promise.resolve()
    })

    const banner = el.querySelector('[data-testid="delete-banner"]') as HTMLElement | null
    expect(banner, 'no banner after a refused delete').not.toBeNull()
    // The exact sentence the operator reads: a refusal with the remedy, never
    // a generic error and never success.
    expect(banner!.textContent).toBe(
      'Agent agent-idle-looking is connected, disconnect it first — not deleted.'
    )

    // No optimistic removal: the row is still rendered.
    expect(el.textContent).toContain('agent-idle-looking')
    expect(button(el, 'delete-agent-idle-looking')).not.toBeNull()
  })
})
