// P34-03: the shell-level host badge must render a real host name, addr,
// version and the LOCAL role chip from live API data (P25-15). The bundle
// previously carried no literal "LOCAL" because the chip uppercased the
// inventory role at runtime; this cell pins the rendered text on the
// component, not the presence of a string in source.
// A client render (createRoot + act) is required: the data arrives in an
// effect, so a static markup pass only emits the UNRESOLVED placeholders.
import { describe, it, expect, afterEach, vi } from 'vitest'
import { createElement, act } from 'react'
import { createRoot, type Root } from 'react-dom/client'

vi.mock('../api/client', async () => {
  const actual = await vi.importActual<typeof import('../api/client')>('../api/client')
  return {
    ...actual,
    api: {
      ...actual.api,
      getHealth: vi.fn(async () => ({
        status: 'ok',
        server_version: 'v1.20.18',
        total_agents: 2,
        active_agents: 1,
        stale_agents: 1,
        uptime_seconds: 61,
        identity: {
          name: 'ovh-probe',
          listen_addr: '139.99.209.235',
          version: 'v1.20.18',
          role: 'local',
        },
      })),
      listServers: vi.fn(async () => ({
        local_id: 'local-1',
        servers: [
          {
            id: 'local-1',
            name: 'ovh-probe',
            role: 'local',
            listen_addr: '139.99.209.235',
            version: 'v1.20.18',
            uptime_seconds: 61,
            state: 'up',
            counts: { direct_agents: 1, relayed_agents: 1 },
          },
        ],
      })),
    },
  }
})

import HostBadge from './HostBadge'

;(globalThis as unknown as { IS_REACT_ACT_ENVIRONMENT: boolean }).IS_REACT_ACT_ENVIRONMENT = true

let root: Root | null = null
let host: HTMLDivElement | null = null

async function mount(variant: 'login' | 'shell'): Promise<HTMLDivElement> {
  host = document.createElement('div')
  document.body.appendChild(host)
  root = createRoot(host)
  await act(async () => {
    root!.render(createElement(HostBadge, { variant }))
  })
  await act(async () => {
    await Promise.resolve()
  })
  return host
}

// Field renders <span data-testid><span class="dim">label</span><span>value</span></span>;
// the badge text is the LAST child span (the chip itself has no inner span).
function text(el: HTMLDivElement, testid: string): string {
  const n = el.querySelector(`[data-testid="${testid}"]`)
  if (!n) return ''
  const spans = n.querySelectorAll('span')
  if (spans.length > 0) return (spans[spans.length - 1].textContent || '').trim()
  return (n.textContent || '').trim()
}

afterEach(() => {
  if (root) {
    act(() => root!.unmount())
    root = null
  }
  host?.remove()
  host = null
})

describe('P34-03 HostBadge renders live host identity', () => {
  it('login variant: host, addr, version and LOCAL from /health identity', async () => {
    const el = await mount('login')
    expect(text(el, 'hb-name')).toBe('ovh-probe')
    expect(text(el, 'hb-addr')).toBe('139.99.209.235')
    expect(text(el, 'hb-version')).toBe('v1.20.18')
    expect(text(el, 'hb-role-chip')).toBe('LOCAL')
  })

  it('shell variant: host, addr, version and LOCAL from servers[local_id]', async () => {
    const el = await mount('shell')
    expect(text(el, 'hb-name')).toBe('ovh-probe')
    expect(text(el, 'hb-addr')).toBe('139.99.209.235')
    expect(text(el, 'hb-version')).toBe('v1.20.18')
    expect(text(el, 'hb-role-chip')).toBe('LOCAL')
  })
})
