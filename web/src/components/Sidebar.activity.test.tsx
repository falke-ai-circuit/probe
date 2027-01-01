import { describe, it, expect, afterEach, vi } from 'vitest'
import { createElement, act } from 'react'
import { createRoot, type Root } from 'react-dom/client'
import { MemoryRouter } from 'react-router-dom'

const mock = vi.hoisted(() => ({
  activity: { state: 'idle' as 'idle' | 'active' | 'error', active: 0, interrupted: 0, failed: 0 },
}))
vi.mock('../transfers/activity', () => ({
  useTransfersActivity: () => mock.activity,
}))

import Sidebar from './Sidebar'

let root: Root | null = null
let host: HTMLDivElement | null = null

;(globalThis as unknown as { IS_REACT_ACT_ENVIRONMENT: boolean }).IS_REACT_ACT_ENVIRONMENT = true

function renderSidebar(state: 'idle' | 'active' | 'error') {
  mock.activity = {
    state,
    active: state === 'active' ? 2 : 0,
    interrupted: 0,
    failed: state === 'error' ? 1 : 0,
  }
  host = document.createElement('div')
  document.body.appendChild(host)
  root = createRoot(host)
  act(() => {
    root!.render(createElement(MemoryRouter, null, createElement(Sidebar)))
  })
  return host
}

afterEach(() => {
  if (root) act(() => root!.unmount())
  if (host && host.parentNode) host.parentNode.removeChild(host)
  root = null
  host = null
})

describe('W1 — transfers activity dot in the sidebar', () => {
  it('idle: dot absent', () => {
    const el = renderSidebar('idle')
    expect(el.querySelectorAll('.nav-activity-dot').length).toBe(0)
  })

  it('active: is-active, first child of the /transfers NavLink', () => {
    const el = renderSidebar('active')
    const dot = el.querySelector('.nav-activity-dot')
    expect(dot).not.toBeNull()
    expect(dot!.classList.contains('is-active')).toBe(true)
    expect(dot!.classList.contains('is-error')).toBe(false)
    const link = el.querySelector('a[href="/transfers"]')
    expect(link).not.toBeNull()
    expect(link!.firstElementChild).toBe(dot)
    expect(dot!.getAttribute('aria-label')).toBe('transfers active')
  })

  it('error: is-error (class names only)', () => {
    const el = renderSidebar('error')
    const dot = el.querySelector('.nav-activity-dot')
    expect(dot).not.toBeNull()
    expect(dot!.classList.contains('is-error')).toBe(true)
    expect(dot!.classList.contains('is-active')).toBe(false)
  })
})
