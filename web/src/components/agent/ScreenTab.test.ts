// @vitest-environment happy-dom
// P41-03 — ScreenTab must speak the P41 error vocabulary: a missing capture
// capability (CAPABILITY_MISSING) or an unsupported primitive
// (PRIMITIVE_UNSUPPORTED) is shown as the typed code and stops the poll; a
// NO_FRAME while a stream warms up keeps polling. A client that does not
// advertise "capture" shows the reason line and has the controls disabled.
import { describe, it, expect, vi, beforeEach, afterEach } from 'vitest'
import { createElement, act, type FC } from 'react'
import { createRoot, type Root } from 'react-dom/client'
import { ScreenTab } from './ScreenTab'
import { api, ApiError } from '../../api/client'

;(globalThis as unknown as { IS_REACT_ACT_ENVIRONMENT: boolean }).IS_REACT_ACT_ENVIRONMENT = true

let root: Root | null = null
let host: HTMLDivElement | null = null

function render(agentId = 'agent-1', capabilities?: string[]): void {
  host = document.createElement('div')
  document.body.appendChild(host)
  root = createRoot(host)
  const Tab = ScreenTab as unknown as FC<{ agentId: string; capabilities?: string[] }>
  act(() => {
    root!.render(createElement(Tab, { agentId, capabilities }))
  })
}

function button(label: string): HTMLButtonElement {
  const btn = [...host!.querySelectorAll('button')].find(b => (b.textContent || '').trim() === label)
  if (!btn) {
    throw new Error(`button "${label}" is absent; buttons: ${[...host!.querySelectorAll('button')].map(b => (b.textContent || '').trim()).join(', ')}`)
  }
  return btn as HTMLButtonElement
}

function click(label: string): void {
  const el = button(label)
  act(() => {
    el.dispatchEvent(new MouseEvent('click', { bubbles: true }))
  })
}

async function flush(): Promise<void> {
  await act(async () => {
    await Promise.resolve()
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
  vi.restoreAllMocks()
})

beforeEach(() => {
  vi.useFakeTimers()
})

describe('P41-03 — ScreenTab typed capture refusals', () => {
  it('shows PRIMITIVE_UNSUPPORTED and stops polling', async () => {
    vi.spyOn(api, 'streamStart').mockResolvedValue({ stream_id: 'stream-A' })
    vi.spyOn(api, 'streamStop').mockResolvedValue({})
    const poll = vi.spyOn(api, 'streamFrame').mockRejectedValue(
      new ApiError('PRIMITIVE_UNSUPPORTED', 'capture: context has no display to capture', 501),
    )

    render()
    click('Stream')
    click('Start')
    await flush()

    expect(host!.textContent).toContain('PRIMITIVE_UNSUPPORTED')
    const before = poll.mock.calls.length
    await act(async () => { await vi.advanceTimersByTimeAsync(1000) })
    expect(poll.mock.calls.length).toBe(before)
  })

  it('shows CAPABILITY_MISSING from stream-start and does not poll', async () => {
    vi.spyOn(api, 'streamStart').mockRejectedValue(
      new ApiError('CAPABILITY_MISSING', 'agent lacks required capability "capture" for command "stream_begin"', 409),
    )
    const poll = vi.spyOn(api, 'streamFrame')

    render()
    click('Stream')
    click('Start')
    await flush()

    expect(host!.textContent).toContain('CAPABILITY_MISSING')
    expect(poll).not.toHaveBeenCalled()
  })

  it('keeps polling on NO_FRAME', async () => {
    vi.spyOn(api, 'streamStart').mockResolvedValue({ stream_id: 'stream-A' })
    vi.spyOn(api, 'streamStop').mockResolvedValue({})
    const poll = vi.spyOn(api, 'streamFrame').mockRejectedValue(
      new ApiError('NO_FRAME', 'no frame yet', 404),
    )

    render()
    click('Stream')
    click('Start')
    await flush()
    const before = poll.mock.calls.length
    await act(async () => { await vi.advanceTimersByTimeAsync(800) })

    expect(poll.mock.calls.length).toBeGreaterThan(before)
    expect(host!.querySelector('.error-msg')).toBeNull()
  })

  it('disables capture controls when the client does not advertise capture', () => {
    render('agent-1', ['exec', 'filesystem'])
    expect(host!.textContent).toContain('capability "capture" is not advertised')
    expect(button('Capture').disabled).toBe(true)
    expect(button('Stream').disabled).toBe(true)
  })
})
