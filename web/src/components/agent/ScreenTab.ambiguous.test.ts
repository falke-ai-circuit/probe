// @vitest-environment happy-dom
// P31-169 — the embedded screen tab must answer a 409 AMBIGUOUS_STREAM without
// spawning a full capture. Before the fix the tick() catch block answered every
// failed stream-frame poll — including the 409 the server returns while more
// than one stream is live — by calling api.capture(), i.e. one capture per tick
// for as long as the ambiguity lasted.
//
// The cell drives the real component through the Start button and asserts the
// API calls it makes: the bare poll is answered ONCE (then the tab pins to its
// own stream id via streamFrameForStream), and api.capture is never called.
import { describe, it, expect, vi, beforeEach, afterEach } from 'vitest'
import { createElement, act, type FC } from 'react'
import { createRoot, type Root } from 'react-dom/client'
import { ScreenTab } from './ScreenTab'
import { api, ApiError } from '../../api/client'

;(globalThis as unknown as { IS_REACT_ACT_ENVIRONMENT: boolean }).IS_REACT_ACT_ENVIRONMENT = true

let root: Root | null = null
let host: HTMLDivElement | null = null

function render(agentId = 'agent-1'): void {
  host = document.createElement('div')
  document.body.appendChild(host)
  root = createRoot(host)
  const Tab = ScreenTab as unknown as FC<{ agentId: string }>
  act(() => {
    root!.render(createElement(Tab, { agentId }))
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

describe('P31-169 — ScreenTab answers 409 AMBIGUOUS_STREAM without spawning a capture', () => {
  it('pins to this tab stream once and never calls api.capture on the 409', async () => {
    vi.spyOn(api, 'streamStart').mockResolvedValue({ stream_id: 'stream-A' })
    vi.spyOn(api, 'streamStop').mockResolvedValue({})
    const bare = vi.spyOn(api, 'streamFrame').mockRejectedValue(
      new ApiError('AMBIGUOUS_STREAM', 'more than one stream is live for this agent; poll the stream by id', 409),
    )
    const scoped = vi.spyOn(api, 'streamFrameForStream').mockResolvedValue({
      frame: 'AAAA', width: 640, height: 480, seq_num: 1,
    })
    const capture = vi.spyOn(api, 'capture').mockResolvedValue({ frame: 'BBBB' })

    render()
    click('Stream')
    click('Start')
    await act(async () => {
      await Promise.resolve()
      await Promise.resolve()
      await Promise.resolve()
    })

    // Four more ticks at the default 5 fps (200 ms).
    await act(async () => {
      await vi.advanceTimersByTimeAsync(200 * 4)
    })

    expect(capture).not.toHaveBeenCalled()
    expect(bare).toHaveBeenCalledTimes(1)
    expect(scoped).toHaveBeenCalled()
    expect(scoped.mock.calls[0]).toEqual(['agent-1', 'stream-A'])
  })
})
