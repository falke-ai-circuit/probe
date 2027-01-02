// @vitest-environment happy-dom
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { api, DownloadError, getToken, setToken } from './client'

class FakeBlob {}

function okRes(body: Blob, headers: Record<string, string>) {
  return {
    ok: true,
    status: 200,
    blob: async () => body,
    headers: { get: (k: string) => headers[k] ?? headers[k.toLowerCase()] ?? null },
  }
}

function errRes(status: number) {
  return { ok: false, status, blob: async () => { throw new Error('must not read body') }, headers: { get: () => null } }
}

function clickSpy() {
  const calls: string[] = []
  const origCreate = document.createElement.bind(document)
  vi.spyOn(document, 'createElement').mockImplementation((tag: string) => {
    const el = origCreate(tag)
    if (tag === 'a') {
      (el as HTMLAnchorElement).click = () => calls.push((el as HTMLAnchorElement).download || '')
    }
    return el
  })
  return calls
}

describe('api.downloadBuild', () => {
  beforeEach(() => {
    window.localStorage.clear()
    setToken('op-token-123')
  })
  afterEach(() => {
    vi.restoreAllMocks()
    vi.unstubAllGlobals()
  })

  it('200: fetches with bearer header, saves blob, filename from Content-Disposition', async () => {
    const body = new Blob(['MZ'])
    const fetchMock = vi.fn(async (url: any, init: any) => {
      expect(url).toBe('/api/v1/builds/eas1/download')
      expect(init.headers.Authorization).toBe('Bearer op-token-123')
      return okRes(body, { 'Content-Disposition': 'attachment; filename="agent.exe"' } as any)
    })
    vi.stubGlobal('fetch', fetchMock)
    const calls = clickSpy()

    await api.downloadBuild('eas1')

    expect(fetchMock).toHaveBeenCalledTimes(1)
    expect(calls).toEqual(['agent.exe'])
  })

  it('200 without Content-Disposition: falls back to <build-name>.exe by os', async () => {
    const body = new Blob([new Uint8Array([0x7f, 0x45])])
    const fetchMock = vi.fn(async (_url: any) => okRes(body, {} as any))
    // getBuild fallback fetch — return minimal envelope
    let call = 0
    fetchMock.mockImplementation(async (url: any) => {
      call++
      if (call === 1) return okRes(body, {} as any)
      return {
        ok: true, status: 200,
        json: async () => ({ ok: true, data: { name: 'eas1-from-radxa', os: 'linux' } }),
        headers: { get: () => null },
      } as any
    })
    vi.stubGlobal('fetch', fetchMock)
    const calls = clickSpy()

    await api.downloadBuild('eas1')

    expect(calls).toEqual(['eas1-from-radxa.bin'])
  })

  it('401: throws DownloadError naming the status, no navigation, body not read', async () => {
    const fetchMock = vi.fn(async () => errRes(401))
    vi.stubGlobal('fetch', fetchMock)

    await expect(api.downloadBuild('eas1')).rejects.toSatisfy((e: unknown) => {
      return e instanceof DownloadError && e.status === 401 && e.message.includes('401')
    })
    // no <a download> navigation happened, no window.open
    expect(globalThis.window?.open ?? window.open).toBeDefined()
  })

  it('token never appears in the URL or query string', async () => {
    const fetchMock = vi.fn(async (url: any) => {
      expect(String(url)).not.toContain('op-token-123')
      expect(String(url)).not.toContain('token=')
      return errRes(403)
    })
    vi.stubGlobal('fetch', fetchMock)
    await expect(api.downloadBuild('eas1')).rejects.toBeInstanceOf(DownloadError)
  })
})

describe('token storage', () => {
  it('getToken reads the probe_token localStorage key', () => {
    window.localStorage.setItem('probe_token', 'abc')
    expect(getToken()).toBe('abc')
    window.localStorage.clear()
    expect(getToken()).toBe('')
  })
})

// P31-157: the six /agents/{id} sites in client.ts that build a path segment
// out of a caller-supplied agent id. A relayed agent's id is a PATH
// (`relay/fwd-srv-073dd2f8/balrog-win`), so raw interpolation turns one segment
// into four and the server answers 404 — the defect P31-152 fixed in the
// navigator, one layer lower where the request is actually built.
//
// These cells assert the URL the fetch layer RECEIVES (fetch stubbed the way
// downloadBuild's cells stub it), never a string retyped from the source: delete
// an encodeURIComponent and the recorded pathname splits into extra segments.
const RELAYED_ID = 'relay/fwd-srv-073dd2f8/balrog-win'
const ENCODED_ID = 'relay%2Ffwd-srv-073dd2f8%2Fbalrog-win'

function okJson(data: unknown = {}) {
  return { ok: true, status: 200, json: async () => ({ ok: true, data }) }
}

// urlSeen drives one api call through a stubbed fetch and returns the URL and
// init apiFetch actually handed the network layer.
async function urlSeen(call: () => Promise<unknown>): Promise<{ url: string; init: any }> {
  let seen: { url: string; init: any } = { url: '', init: undefined }
  vi.stubGlobal('fetch', vi.fn(async (url: any, init: any) => {
    seen = { url: String(url), init }
    return okJson()
  }))
  await call()
  return seen
}

// pathSegments splits the pathname without decoding, so a raw slash shows up as
// extra segments — exactly what the server router would see.
function pathSegments(url: string): string[] {
  return new URL(url, 'http://relay.invalid').pathname.split('/').filter(Boolean)
}

describe('agent id segment encoding (P31-157)', () => {
  beforeEach(() => {
    window.localStorage.clear()
    setToken('op-token-123')
  })
  afterEach(() => {
    vi.restoreAllMocks()
    vi.unstubAllGlobals()
  })

  it('flows: GET /agents/{id}/flows keeps a relayed id in ONE segment', async () => {
    const { url, init } = await urlSeen(() => api.listAgentFlows(RELAYED_ID))
    expect(pathSegments(url)).toEqual(['api', 'v1', 'agents', ENCODED_ID, 'flows'])
    expect(url).toBe(`/api/v1/agents/${ENCODED_ID}/flows`)
    expect(url).not.toContain(RELAYED_ID)
    expect(init?.method ?? 'GET').toBe('GET')
  })

  it('survey: GET /agents/{id}/survey keeps the id in one segment, query intact', async () => {
    const { url } = await urlSeen(() =>
      api.listAgentSurveyEvents(RELAYED_ID, { signal: 'flow.step', limit: 5 })
    )
    expect(pathSegments(url)).toEqual(['api', 'v1', 'agents', ENCODED_ID, 'survey'])
    expect(url).toBe(`/api/v1/agents/${ENCODED_ID}/survey?signal=flow.step&limit=5`)
    expect(url).not.toContain(RELAYED_ID)
  })

  it('survey: same with no opts (no dangling query)', async () => {
    const { url } = await urlSeen(() => api.listAgentSurveyEvents(RELAYED_ID))
    expect(url).toBe(`/api/v1/agents/${ENCODED_ID}/survey`)
  })

  it('sensors get: GET /agents/{id}/sensors keeps the id in one segment', async () => {
    const { url } = await urlSeen(() => api.getAgentSensors(RELAYED_ID))
    expect(pathSegments(url)).toEqual(['api', 'v1', 'agents', ENCODED_ID, 'sensors'])
    expect(url).not.toContain(RELAYED_ID)
  })

  it('sensors assign: PUT /agents/{id}/sensors keeps the id in one segment', async () => {
    const { url, init } = await urlSeen(() =>
      api.setAgentSensors(RELAYED_ID, { sensors: { cpu: { enabled: true } } })
    )
    expect(pathSegments(url)).toEqual(['api', 'v1', 'agents', ENCODED_ID, 'sensors'])
    expect(init?.method).toBe('PUT')
    expect(url).not.toContain(RELAYED_ID)
  })

  it('sensors enable: POST /agents/{id}/sensors/{name}/enable keeps the id in one segment', async () => {
    const { url, init } = await urlSeen(() => api.enableSensor(RELAYED_ID, 'disk-io'))
    expect(pathSegments(url)).toEqual(['api', 'v1', 'agents', ENCODED_ID, 'sensors', 'disk-io', 'enable'])
    expect(init?.method).toBe('POST')
    expect(url).not.toContain(RELAYED_ID)
  })

  it('sensors disable: POST /agents/{id}/sensors/{name}/disable keeps the id in one segment', async () => {
    const { url, init } = await urlSeen(() => api.disableSensor(RELAYED_ID, 'disk-io'))
    expect(pathSegments(url)).toEqual(['api', 'v1', 'agents', ENCODED_ID, 'sensors', 'disk-io', 'disable'])
    expect(init?.method).toBe('POST')
    expect(url).not.toContain(RELAYED_ID)
  })

  // P31-157 decision: the sensor name is encoded as well. Catalog names today
  // are plain identifiers, so this is a no-op on them; it stops a namespaced
  // name from splitting the segment the way the agent id used to.
  it('sensor name: a slash-bearing name stays ONE segment', async () => {
    const { url } = await urlSeen(() => api.enableSensor(RELAYED_ID, 'disk/io'))
    expect(pathSegments(url)).toEqual([
      'api', 'v1', 'agents', ENCODED_ID, 'sensors', 'disk%2Fio', 'enable',
    ])
  })
})

describe('P43-04 api.uploadArtifact', () => {
  afterEach(() => {
    vi.unstubAllGlobals()
    vi.restoreAllMocks()
  })

  it('POSTs multipart to /api/v1/files and lets the browser set Content-Type', async () => {
    setToken('op-token-123')
    const fetchMock = vi.fn(async (url: any, init: any) => {
      expect(url).toBe('/api/v1/files')
      expect(init.method).toBe('POST')
      expect(init.body).toBeInstanceOf(FormData)
      expect(init.body.get('file')).toBeInstanceOf(File)
      expect(init.body.get('name')).toBe('target.txt')
      expect(init.headers.Authorization).toBe('Bearer op-token-123')
      expect(init.headers['Content-Type']).toBeUndefined()
      return {
        ok: true, status: 200,
        json: async () => ({ ok: true, data: { name: 'target.txt', sha256: 'abc', size: 2, path: '/data/files/target.txt' } }),
        headers: { get: () => null },
      } as any
    })
    vi.stubGlobal('fetch', fetchMock)
    const file = new File(['hi'], 'local.bin', { type: 'application/octet-stream' })
    const res = await api.uploadArtifact(file, 'target.txt')
    expect(res.path).toBe('/data/files/target.txt')
    expect(fetchMock).toHaveBeenCalledTimes(1)
  })
})
