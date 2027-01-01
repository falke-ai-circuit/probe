import { describe, it, expect, afterEach, vi } from 'vitest'
import { createElement, act } from 'react'
import { createRoot, type Root } from 'react-dom/client'
import { TransfersActivityProvider } from './activity'

let root: Root | null = null
let host: HTMLDivElement | null = null
let originalHidden: PropertyDescriptor | undefined

;(globalThis as unknown as { IS_REACT_ACT_ENVIRONMENT: boolean }).IS_REACT_ACT_ENVIRONMENT = true

function mockFetch(active = 1, failed = 0) {
  const fn = vi.fn(async (..._args: unknown[]) => new Response(JSON.stringify({
    ok: true,
    data: { active, interrupted: 0, failed, updated_at: '2027-01-01T00:00:00Z' },
  }), { status: 200, headers: { 'Content-Type': 'application/json' } }))
  vi.stubGlobal('fetch', fn)
  return fn
}

function setHidden(value: boolean) {
  Object.defineProperty(document, 'hidden', { configurable: true, get: () => value })
}

async function mount() {
  host = document.createElement('div')
  document.body.appendChild(host)
  root = createRoot(host)
  await act(async () => {
    root!.render(createElement(TransfersActivityProvider, null, createElement('span', null, 'child')))
    await Promise.resolve()
    await Promise.resolve()
  })
}

afterEach(() => {
  if (root) act(() => root!.unmount())
  if (host && host.parentNode) host.parentNode.removeChild(host)
  root = null
  host = null
  vi.useRealTimers()
  vi.unstubAllGlobals()
  if (originalHidden) Object.defineProperty(document, 'hidden', originalHidden)
})

describe('W3 — one activity poller: 2 s active / 10 s hidden', () => {
  it('polls the activity endpoint once per 2 s tick when visible', async () => {
    vi.useFakeTimers()
    originalHidden = Object.getOwnPropertyDescriptor(document, 'hidden')
    setHidden(false)
    const fetchMock = mockFetch(2, 0)
    await mount()
    expect(fetchMock).toHaveBeenCalledTimes(1)
    expect(String(fetchMock.mock.calls[0][0])).toContain('/api/v1/transfers/activity')

    await act(async () => { await vi.advanceTimersByTimeAsync(2000) })
    expect(fetchMock).toHaveBeenCalledTimes(2)
    await act(async () => { await vi.advanceTimersByTimeAsync(2000) })
    expect(fetchMock).toHaveBeenCalledTimes(3)
  })

  it('polls every 10 s while document.hidden', async () => {
    vi.useFakeTimers()
    originalHidden = Object.getOwnPropertyDescriptor(document, 'hidden')
    setHidden(true)
    const fetchMock = mockFetch(1, 0)
    await mount()
    expect(fetchMock).toHaveBeenCalledTimes(1)

    await act(async () => { await vi.advanceTimersByTimeAsync(2000) })
    expect(fetchMock).toHaveBeenCalledTimes(1)
    await act(async () => { await vi.advanceTimersByTimeAsync(8000) })
    expect(fetchMock).toHaveBeenCalledTimes(2)
  })
})
