// P41-02 (D1 C-1c): the relayed client detail page is operable in the UI.
//
// The id of a forwarded client is a path (`relay/<link>/<name>`). These cells
// mount the real App routes and the real AgentDetail/TerminalTab/FilesTab,
// stub only fetch, and assert the URL the UI asks for is the encoded
// `/agents/relay%2F.../exec` and `.../fs-list` path. They also prove both URL
// spellings reach the detail page (encoded and raw, the latter was `*` → `/`).
import { describe, it, expect, afterEach, beforeEach, vi } from 'vitest'
import { createElement, act } from 'react'
import { createRoot, type Root } from 'react-dom/client'
import { MemoryRouter } from 'react-router-dom'
import App from '../App'

const RELAYED_ID = 'relay/fwd-srv-073dd2f8/dietpi-arr'
const ENCODED = 'relay%2Ffwd-srv-073dd2f8%2Fdietpi-arr'

const agent = {
  agent_id: RELAYED_ID,
  name: 'dietpi-arr',
  version: 'v1.20.18',
  os: 'linux',
  arch: 'arm64',
  mode: 'outbound',
  connected_at: '',
  last_heartbeat: '',
  status: 'active',
  uptime_seconds: 10,
  error_count: 0,
  health_score: 1,
  capabilities: ['exec', 'filesystem'],
}

const calls: string[] = []

function ok(data: unknown) {
  return { ok: true, status: 200, json: async () => ({ ok: true, data }) }
}

function stubFetch() {
  vi.stubGlobal('fetch', vi.fn(async (url: unknown, init?: RequestInit) => {
    const u = String(url)
    calls.push(u)
    if (u.endsWith('/api/v1/servers')) return ok({ local_id: 'server', servers: [] })
    if (u.includes('/audit')) return ok([])
    if (u.includes('/exec')) return ok({ stdout: 'DietPi-NAS\n', exit_code: 0 })
    if (u.includes('/fs-list')) {
      return ok({ entries: [
        { name: 'etc', size: 0, is_dir: true },
        { name: 'motd', size: 12, is_dir: false },
      ] })
    }
    if (u.includes('/fs-read')) return ok({ content: 'hello from dietpi' })
    if (u.includes('/api/v1/agents/')) return ok(agent)
    return ok({})
  }))
}

;(globalThis as unknown as { IS_REACT_ACT_ENVIRONMENT: boolean }).IS_REACT_ACT_ENVIRONMENT = true

let root: Root | null = null
let host: HTMLDivElement | null = null

async function mount(path: string): Promise<HTMLDivElement> {
  host = document.createElement('div')
  document.body.appendChild(host)
  root = createRoot(host)
  await act(async () => {
    root!.render(createElement(MemoryRouter, { initialEntries: [path] }, createElement(App)))
  })
  await act(async () => { await new Promise(r => setTimeout(r, 0)) })
  return host
}

afterEach(() => {
  if (root) act(() => root!.unmount())
  if (host && host.parentNode) host.parentNode.removeChild(host)
  root = null
  host = null
  vi.unstubAllGlobals()
})

beforeEach(() => {
  calls.length = 0
  window.localStorage.clear()
  window.localStorage.setItem('probe_token', 'test-token')
  stubFetch()
})

function input(el: HTMLElement): HTMLInputElement {
  const i = el.querySelector('input[placeholder="Enter command…"]') as HTMLInputElement | null
  expect(i, 'terminal input is not rendered').not.toBeNull()
  return i!
}

function setValue(el: HTMLInputElement, value: string) {
  const setter = Object.getOwnPropertyDescriptor(window.HTMLInputElement.prototype, 'value')!.set!
  setter.call(el, value)
  el.dispatchEvent(new Event('input', { bubbles: true }))
}

async function clickTab(el: HTMLElement, name: string) {
  const tab = [...el.querySelectorAll('.agent-tab')].find(e => e.textContent?.includes(name)) as HTMLElement | undefined
  expect(tab, `tab ${name} missing`).not.toBeUndefined()
  await act(async () => { tab!.click(); await new Promise(r => setTimeout(r, 0)) })
}

describe('P41-02 D1 — relayed client is operable from the detail page', () => {
  it('encoded /agents/relay%2F... renders Terminal + Files and calls the encoded exec/fs routes', async () => {
    const el = await mount(`/agents/${ENCODED}`)
    expect(el.textContent).toContain('dietpi-arr')
    const term = input(el)

    await act(async () => { setValue(term, 'hostname') })
    await act(async () => {
      term.dispatchEvent(new KeyboardEvent('keydown', { key: 'Enter', bubbles: true }))
      await new Promise(r => setTimeout(r, 0))
    })
    expect(calls.some(u => u.includes(`/api/v1/agents/${ENCODED}/exec`)),
      'exec did not use the encoded composed id: ' + calls.join(' | ')).toBe(true)
    expect(el.textContent).toContain('DietPi-NAS')

    await clickTab(el, 'Files')
    expect(el.querySelector('.file-browser'), 'files pane is not rendered').not.toBeNull()
    expect(calls.some(u => u.includes(`/api/v1/agents/${ENCODED}/fs-list`)),
      'fs-list did not use the encoded composed id: ' + calls.join(' | ')).toBe(true)
  })

  it('un-encoded /agents/relay/<link>/<name> still renders the same detail page', async () => {
    const el = await mount(`/agents/${RELAYED_ID}`)
    expect(el.textContent).toContain('dietpi-arr')
    expect(input(el), 'un-encoded route lost the terminal').not.toBeNull()
    expect(calls.some(u => u.includes(`/api/v1/agents/${ENCODED}`)),
      'un-encoded route did not encode the id for the API: ' + calls.join(' | ')).toBe(true)
  })
})
