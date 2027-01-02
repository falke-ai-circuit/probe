import { describe, it, expect, afterEach, vi } from 'vitest'
import { createElement, act } from 'react'
import { createRoot, type Root } from 'react-dom/client'

vi.mock('../../api/client', () => ({
  api: {
    fsList: vi.fn(),
    execCmd: vi.fn(),
    fsRead: vi.fn(),
    uploadArtifact: vi.fn(),
    createTransfer: vi.fn(),
  },
  errorText: (e: unknown) => (e instanceof Error ? e.message : String(e)),
}))

import { api } from '../../api/client'
import { FilesTab } from './FilesTab'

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

async function flush() {
  await act(async () => {
    await Promise.resolve()
    await Promise.resolve()
    await Promise.resolve()
  })
}

async function renderFiles() {
  vi.mocked(api.execCmd).mockResolvedValue({ stdout: '/work\n' })
  vi.mocked(api.fsList).mockResolvedValue([{ name: 'remote.txt', size: 12, is_dir: false }])
  host = document.createElement('div')
  document.body.appendChild(host)
  root = createRoot(host)
  await act(async () => {
    root!.render(createElement(FilesTab, { agentId: 'agent-1', agentOS: 'linux' }))
    await Promise.resolve()
    await Promise.resolve()
  })
  await flush()
  return host
}

async function pickFile(el: HTMLElement, file: File) {
  const input = el.querySelector('input[type="file"]') as HTMLInputElement
  expect(input).toBeTruthy()
  Object.defineProperty(input, 'files', { configurable: true, value: [file] })
  await act(async () => {
    input.dispatchEvent(new Event('change', { bubbles: true }))
    await Promise.resolve()
    await Promise.resolve()
  })
  await flush()
}

describe('P43-04 — Files tab copy affordances go through transfers', () => {
  it('upload picker stages the picked file via POST /files then createTransfer upload', async () => {
    vi.mocked(api.uploadArtifact).mockResolvedValue({ name: 'picked.txt', sha256: 'h', size: 5, path: '/data/files/picked.txt' })
    vi.mocked(api.createTransfer).mockResolvedValue({ id: 'xfer-upload-1' })
    const el = await renderFiles()
    expect(el.querySelector('button[data-action="upload-picker"]')).not.toBeNull()
    const file = new File(['hello'], 'picked.txt', { type: 'text/plain' })
    await pickFile(el, file)
    expect(api.uploadArtifact).toHaveBeenCalledTimes(1)
    expect(vi.mocked(api.uploadArtifact).mock.calls[0][0]).toBe(file)
    expect(api.createTransfer).toHaveBeenCalledWith('agent-1', 'upload', '/work/picked.txt', '/data/files/picked.txt')
  })

  it('per-file download button calls createTransfer download with the remote path', async () => {
    vi.mocked(api.createTransfer).mockResolvedValue({ id: 'xfer-download-1' })
    const el = await renderFiles()
    const btn = el.querySelector('button[title="Download from agent"]') as HTMLButtonElement
    expect(btn).toBeTruthy()
    await act(async () => {
      btn.dispatchEvent(new MouseEvent('click', { bubbles: true }))
      await Promise.resolve()
    })
    await flush()
    expect(api.createTransfer).toHaveBeenCalledWith('agent-1', 'download', '/work/remote.txt')
  })

  it('per-file replacement button stages under the target name then calls createTransfer upload', async () => {
    vi.mocked(api.uploadArtifact).mockResolvedValue({ name: 'remote.txt', sha256: 'h', size: 5, path: '/data/files/remote.txt' })
    vi.mocked(api.createTransfer).mockResolvedValue({ id: 'xfer-replace-1' })
    const el = await renderFiles()
    const btn = el.querySelector('button[title="Upload replacement to agent"]') as HTMLButtonElement
    expect(btn).toBeTruthy()
    await act(async () => {
      btn.dispatchEvent(new MouseEvent('click', { bubbles: true }))
      await Promise.resolve()
    })
    const file = new File(['new'], 'different-local-name.bin', { type: 'application/octet-stream' })
    await pickFile(el, file)
    expect(api.uploadArtifact).toHaveBeenCalledWith(file, 'remote.txt')
    expect(api.createTransfer).toHaveBeenCalledWith('agent-1', 'upload', '/work/remote.txt', '/data/files/remote.txt')
  })
})
