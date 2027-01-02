import { describe, it, expect, afterEach, vi } from 'vitest'
import { createElement, act } from 'react'
import { createRoot, type Root } from 'react-dom/client'
import { MemoryRouter } from 'react-router-dom'

vi.mock('../api/client', () => ({
  api: {
    listTransfers: vi.fn(),
    interruptTransfer: vi.fn(),
    resumeTransfer: vi.fn(),
    cancelTransfer: vi.fn(),
    verifyTransfer: vi.fn(),
    deleteTransfer: vi.fn(),
  },
}))

import { api } from '../api/client'
import Transfers from './Transfers'

const rows = [
  { id: 't-active', agent_id: 'agent-active-1', direction: 'upload', remote_path: '/r/a', total_size: 100, offset: 0, acked_offset: 40, chunk_size: 10, state: 'active', status: 'transferring', sha256: 'a'.repeat(64), created_at: '2027-01-01T00:00:00Z', updated_at: '2027-01-01T00:00:01Z' },
  { id: 't-interrupted', agent_id: 'agent-int-1', direction: 'upload', remote_path: '/r/i', total_size: 200, offset: 0, acked_offset: 20, chunk_size: 10, state: 'interrupted', status: 'paused', reason: 'operator', sha256: 'b'.repeat(64), created_at: '2027-01-01T00:00:00Z', updated_at: '2027-01-01T00:00:01Z' },
  { id: 't-failed', agent_id: 'agent-fail-1', direction: 'download', remote_path: '/r/f', total_size: 300, offset: 0, acked_offset: 30, chunk_size: 10, state: 'failed', status: 'failed', error_code: 'AGENT_GONE', sha256: 'c'.repeat(64), created_at: '2027-01-01T00:00:00Z', updated_at: '2027-01-01T00:00:01Z' },
  { id: 't-failed-part-diverged', agent_id: 'agent-fail-2', direction: 'download', remote_path: '/r/diverge', total_size: 350, offset: 0, acked_offset: 35, chunk_size: 10, state: 'failed', status: 'failed', error_code: 'PART_DIVERGED', sha256: 'f'.repeat(64), created_at: '2027-01-01T00:00:00Z', updated_at: '2027-01-01T00:00:01Z' },
  { id: 't-done', agent_id: 'agent-done-1', direction: 'download', remote_path: '/r/d', total_size: 400, offset: 0, acked_offset: 400, chunk_size: 10, state: 'done', status: 'completed', sha256: 'd'.repeat(64), sha256_done: 'd'.repeat(64), created_at: '2027-01-01T00:00:00Z', updated_at: '2027-01-01T00:00:01Z' },
  { id: 't-cancelled', agent_id: 'agent-cancel-1', direction: 'upload', remote_path: '/r/c', total_size: 500, offset: 0, acked_offset: 0, chunk_size: 10, state: 'cancelled', status: 'cancelled', sha256: 'e'.repeat(64), created_at: '2027-01-01T00:00:00Z', updated_at: '2027-01-01T00:00:01Z' },
]

let root: Root | null = null
let host: HTMLDivElement | null = null

;(globalThis as unknown as { IS_REACT_ACT_ENVIRONMENT: boolean }).IS_REACT_ACT_ENVIRONMENT = true

afterEach(() => {
  if (root) act(() => root!.unmount())
  if (host && host.parentNode) host.parentNode.removeChild(host)
  root = null
  host = null
  vi.clearAllMocks()
})

async function renderPage() {
  host = document.createElement('div')
  document.body.appendChild(host)
  root = createRoot(host)
  await act(async () => {
    root!.render(createElement(MemoryRouter, null, createElement(Transfers)))
    await Promise.resolve()
    await Promise.resolve()
  })
  return host
}

function actionsOf(el: HTMLElement, state: string): string[] {
  const row = el.querySelector(`tr[data-state="${state}"]`)
  if (!row) return []
  return Array.from(row.querySelectorAll('button[data-action]')).map(b => b.getAttribute('data-action') || '')
}

describe('W2 — Transfers list columns and per-state actions', () => {
  it('shows canonical State, progress acked/total, bytes, sha, updated and no native select', async () => {
    vi.mocked(api.listTransfers).mockResolvedValue(rows as never)
    const el = await renderPage()
    const headers = Array.from(el.querySelectorAll('thead th')).map(th => th.textContent)
    expect(headers).toEqual(['Direction', 'Agent', 'Remote Path', 'State', 'Progress', 'Bytes', 'Source SHA256', 'Updated', 'Actions'])
    expect(el.querySelectorAll('select').length).toBe(0)
    expect(el.querySelector('button[aria-label="Filter transfers by state"]')).not.toBeNull()
    const activeRow = el.querySelector('tr[data-state="active"]')!
    expect(activeRow.textContent).toContain('40 / 100')
    expect(activeRow.textContent).toContain('active')
  })

  it('per-state action sets: active, interrupted, failed, done, cancelled', async () => {
    vi.mocked(api.listTransfers).mockResolvedValue(rows as never)
    const el = await renderPage()
    expect(actionsOf(el, 'active')).toEqual(['interrupt', 'cancel'])
    expect(actionsOf(el, 'interrupted')).toEqual(['resume', 'cancel'])
    expect(actionsOf(el, 'failed')).toEqual(['resume', 'dismiss'])
    expect(actionsOf(el, 'done')).toEqual(['verify', 'dismiss'])
    expect(actionsOf(el, 'cancelled')).toEqual(['dismiss'])
  })

  it('non-retryable failed (PART_DIVERGED) renders Dismiss only', async () => {
    vi.mocked(api.listTransfers).mockResolvedValue(rows as never)
    const el = await renderPage()
    const row = Array.from(el.querySelectorAll('tr[data-state="failed"]')).find(r => r.textContent?.includes('/r/diverge'))
    expect(row).toBeTruthy()
    const actions = Array.from(row!.querySelectorAll('button[data-action]')).map(b => b.getAttribute('data-action'))
    expect(actions).toEqual(['dismiss'])
  })

  it('P43-04 routed copy paths each render one row with direction and remote path', async () => {
    const routed = [
      { id: 't-route-upload', agent_id: 'a1', direction: 'upload', remote_path: '/work/picked.txt', total_size: 5, offset: 0, acked_offset: 5, chunk_size: 10, state: 'active', status: 'transferring', sha256: '1'.repeat(64), created_at: '2027-01-01T00:00:00Z', updated_at: '2027-01-01T00:00:01Z' },
      { id: 't-route-download', agent_id: 'a1', direction: 'download', remote_path: '/work/remote.txt', total_size: 12, offset: 0, acked_offset: 12, chunk_size: 10, state: 'done', status: 'completed', sha256: '2'.repeat(64), sha256_done: '2'.repeat(64), created_at: '2027-01-01T00:00:00Z', updated_at: '2027-01-01T00:00:01Z' },
      { id: 't-route-raw', agent_id: 'a1', direction: 'upload', remote_path: '/remote/raw.bin', total_size: 6, offset: 0, acked_offset: 6, chunk_size: 10, state: 'active', status: 'transferring', sha256: '3'.repeat(64), created_at: '2027-01-01T00:00:00Z', updated_at: '2027-01-01T00:00:01Z' },
    ]
    vi.mocked(api.listTransfers).mockResolvedValue(routed as never)
    const el = await renderPage()
    const trs = Array.from(el.querySelectorAll('tbody tr'))
    expect(trs.length).toBe(3)
    for (const r of routed) {
      const row = trs.find(x => x.textContent?.includes(r.remote_path))
      expect(row, r.remote_path).toBeTruthy()
      expect(row!.textContent).toContain(r.direction)
    }
  })
})
