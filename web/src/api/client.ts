import type {
  APIResponse, AgentRecord, HealthInfo, BuildConfig, Profile, Task,
  Operator, EnrollmentToken, AuditEntry, RevokedAgent, FileTransfer,
  SecurityStatus, LoginAttemptsStatus, SettingsStatus, FlowRecord, FlowRun, FlowTemplate, SurveyEvent,
  SensorInfo, SensorAssignment, SensorState, PeerConfigView, ServersResponse,
} from './types'

const BASE = '/api/v1'

// getToken retrieves the auth token from localStorage. Returns empty string
// if not set (user not logged in).
export function getToken(): string {
  return localStorage.getItem('probe_token') || ''
}

// setToken stores the auth token in localStorage.
export function setToken(token: string) {
  localStorage.setItem('probe_token', token)
}

// clearToken removes the auth token from localStorage (logout).
export function clearToken() {
  localStorage.removeItem('probe_token')
}

// ApiError carries the server's typed envelope so callers can branch on the
// PEER_*/TUNNEL_* code, not just the human message (P18-01: peers surface).
export class ApiError extends Error {
  code: string
  status: number
  constructor(code: string, message: string, status = 0) {
    super(message)
    this.code = code
    this.status = status
  }
}

// P41-02: one error rendering for every operator surface — keep the typed
// code, not just the human message, so a refusal can be acted on.
export function errorText(e: unknown): string {
  if (e instanceof ApiError) return `${e.code}: ${e.message}`
  return e instanceof Error ? e.message : String(e)
}

// DownloadError carries the HTTP status of a failed artefact download so the
// UI can surface a typed message (e.g. "Download failed: 401") instead of
// silently opening a blank tab.
export class DownloadError extends Error {
  status: number
  constructor(status: number) {
    super(`Download failed: HTTP ${status}`)
    this.status = status
  }
}

async function apiFetch<T>(path: string, options?: RequestInit): Promise<T> {
  const token = getToken()
  // FormData bodies carry their own multipart boundary: the browser must set
  // Content-Type itself, so only JSON requests get the fixed header (P43-04).
  const isFormData = typeof FormData !== 'undefined' && options?.body instanceof FormData
  const res = await fetch(`${BASE}${path}`, {
    ...options,
    headers: {
      ...(isFormData ? {} : { 'Content-Type': 'application/json' }),
      ...(token ? { Authorization: `Bearer ${token}` } : {}),
      ...options?.headers,
    },
  })
  // Handle 401: clear token and redirect to login.
  if (res.status === 401) {
    clearToken()
    window.location.reload()
    throw new Error('Unauthorized')
  }
  const body: APIResponse<T> = await res.json()
  if (!body.ok) {
    const code = body.error?.code || `HTTP_${res.status}`
    throw new ApiError(code, body.error?.message || `HTTP ${res.status}`, res.status)
  }
  return body.data as T
}

// login authenticates with username/password and stores the token.
export async function login(username: string, password: string): Promise<Operator> {
  const res = await fetch(`${BASE}/login`, {
    method: 'POST',
    headers: { 'Content-Type': 'application/json' },
    body: JSON.stringify({ username, password }),
  })
  const body: APIResponse<{ token: string; operator: Operator }> = await res.json()
  if (!body.ok) {
    throw new Error(body.error?.message || 'Login failed')
  }
  setToken(body.data!.token)
  return body.data!.operator
}

export const api = {
  // Health
  getHealth: () => apiFetch<HealthInfo>('/health'),

  // Agents
  listAgents: () => apiFetch<AgentRecord[]>('/agents'),
  getAgent: (id: string) => apiFetch<AgentRecord>(`/agents/${encodeURIComponent(id)}`),
  deleteAgent: (id: string) =>
    apiFetch<{ removed: string }>(`/agents/${encodeURIComponent(id)}`, { method: 'DELETE' }),
  revokeAgent: (id: string) =>
    apiFetch<{ revoked: string }>(`/agents/${encodeURIComponent(id)}/revoke`, { method: 'POST', body: '{}' }),
  deleteServer: (id: string) =>
    apiFetch<{ removed: string; policies_removed?: number }>(`/servers/${encodeURIComponent(id)}`, { method: 'DELETE' }),
  getAgentHealth: (id: string) => apiFetch<AgentRecord>(`/agents/${encodeURIComponent(id)}/health`),
  getAgentAudit: (id: string, limit = 200) =>
    apiFetch<AuditEntry[]>(`/agents/${encodeURIComponent(id)}/audit?limit=${limit}`),

  // Agent commands (all POST)
  execCmd: (id: string, cmd: string) =>
    apiFetch<unknown>(`/agents/${encodeURIComponent(id)}/exec`, {
      method: 'POST',
      body: JSON.stringify({ command: cmd }),
    }),
  fsList: (id: string, dir: string) =>
    apiFetch<unknown>(`/agents/${encodeURIComponent(id)}/fs-list`, {
      method: 'POST',
      body: JSON.stringify({ path: dir }),
    }),
  fsRead: (id: string, path: string) =>
    apiFetch<unknown>(`/agents/${encodeURIComponent(id)}/fs-read`, {
      method: 'POST',
      body: JSON.stringify({ path }),
    }),
  fsWrite: (id: string, path: string, content: string) =>
    apiFetch<unknown>(`/agents/${encodeURIComponent(id)}/fs-write`, {
      method: 'POST',
      body: JSON.stringify({ path, content, encoding: 'base64', data: btoa(content) }),
    }),
  fsStat: (id: string, path: string) =>
    apiFetch<unknown>(`/agents/${encodeURIComponent(id)}/fs-stat`, {
      method: 'POST',
      body: JSON.stringify({ path }),
    }),
  fsHash: (id: string, path: string) =>
    apiFetch<unknown>(`/agents/${encodeURIComponent(id)}/fs-hash`, {
      method: 'POST',
      body: JSON.stringify({ path }),
    }),
  procList: (id: string) =>
    apiFetch<unknown>(`/agents/${encodeURIComponent(id)}/proc-list`, { method: 'POST', body: '{}' }),
  procKill: (id: string, pid: number) =>
    apiFetch<unknown>(`/agents/${encodeURIComponent(id)}/proc-kill`, {
      method: 'POST',
      body: JSON.stringify({ pid }),
    }),
  procStart: (id: string, exe: string, args?: string) =>
    apiFetch<unknown>(`/agents/${encodeURIComponent(id)}/proc-start`, {
      method: 'POST',
      body: JSON.stringify({ executable: exe, args: args || '' }),
    }),
  capture: (id: string) =>
    apiFetch<unknown>(`/agents/${encodeURIComponent(id)}/capture`, { method: 'POST', body: '{}' }),

  // Screen streaming
  streamStart: (id: string, display: number, fps: number, quality: number) =>
    apiFetch<unknown>(`/agents/${encodeURIComponent(id)}/stream-start`, {
      method: 'POST',
      body: JSON.stringify({ display, fps, quality }),
    }),
  streamStop: (id: string, streamId: string) =>
    apiFetch<unknown>(`/agents/${encodeURIComponent(id)}/stream-stop`, {
      method: 'POST',
      body: JSON.stringify({ stream_id: streamId }),
    }),
  streamFrame: (id: string) =>
    apiFetch<unknown>(`/agents/${encodeURIComponent(id)}/stream-frame`),
  // P31-169: the stream-scoped read the UI pins to after a 409 AMBIGUOUS_STREAM
  // (the bare route refuses to guess when more than one stream is live).
  streamFrameForStream: (id: string, streamId: string) =>
    apiFetch<unknown>(
      `/agents/${encodeURIComponent(id)}/stream-frame/${encodeURIComponent(streamId)}`,
    ),

  // Input (mouse/keyboard)
  pointerClick: (id: string, x: number, y: number, button: string) =>
    apiFetch<unknown>(`/api/v1/agents/${encodeURIComponent(id)}/pointer-click`, {
      method: 'POST',
      body: JSON.stringify({ x, y, button }),
    }),
  keyPress: (id: string, key: string) =>
    apiFetch<unknown>(`/api/v1/agents/${encodeURIComponent(id)}/key-press`, {
      method: 'POST',
      body: JSON.stringify({ key }),
    }),
  keyCombo: (id: string, keys: string[]) =>
    apiFetch<unknown>(`/api/v1/agents/${encodeURIComponent(id)}/key-combo`, {
      method: 'POST',
      body: JSON.stringify({ keys }),
    }),
  textInput: (id: string, text: string) =>
    apiFetch<unknown>(`/api/v1/agents/${encodeURIComponent(id)}/text-input`, {
      method: 'POST',
      body: JSON.stringify({ text }),
    }),

  tunnelOpen: (id: string, targetHost: string, targetPort: number, listenPort?: number) =>
    apiFetch<unknown>(`/agents/${encodeURIComponent(id)}/tunnel`, {
      method: 'POST',
      body: JSON.stringify({ target_host: targetHost, target_port: targetPort, listen_port: listenPort || 0 }),
    }),
  tunnelList: (id: string) =>
    apiFetch<unknown>(`/agents/${encodeURIComponent(id)}/tunnels`, {
      method: 'GET',
    }),
  tunnelClose: (id: string, tunnelId: string) =>
    apiFetch<unknown>(`/agents/${encodeURIComponent(id)}/tunnel-close`, {
      method: 'POST',
      body: JSON.stringify({ tunnel_id: tunnelId }),
    }),
  mitmStart: (id: string, listenAddr: string, targetAddr: string, logPath?: string, reuseAddr?: boolean) =>
    apiFetch<unknown>(`/agents/${encodeURIComponent(id)}/mitm-start`, {
      method: 'POST',
      body: JSON.stringify({ listen_addr: listenAddr, target_addr: targetAddr, log_path: logPath || '', reuse_addr: reuseAddr || false }),
    }),
  mitmStop: (id: string, mitmId: string) =>
    apiFetch<unknown>(`/agents/${encodeURIComponent(id)}/mitm-stop`, { method: 'POST', body: JSON.stringify({ mitm_id: mitmId }) }),
  mitmTraffic: (id: string, mitmId: string) =>
    apiFetch<unknown>(`/agents/${encodeURIComponent(id)}/mitm-traffic`, { method: 'POST', body: JSON.stringify({ mitm_id: mitmId }) }),
  sniffStart: (id: string, targetHost: string, targetPort: number, duration?: number) =>
    apiFetch<unknown>(`/agents/${encodeURIComponent(id)}/sniff`, {
      method: 'POST',
      body: JSON.stringify({ target_host: targetHost, target_port: targetPort, duration: duration || 0 }),
    }),
  sniffStop: (id: string, sniffId: string) =>
    apiFetch<unknown>(`/agents/${encodeURIComponent(id)}/sniff-stop`, { method: 'POST', body: JSON.stringify({ sniff_id: sniffId }) }),
  debugAttach: (id: string, pid: number) =>
    apiFetch<unknown>(`/agents/${encodeURIComponent(id)}/debug-attach`, {
      method: 'POST',
      body: JSON.stringify({ pid }),
    }),
  debugAttachByName: (id: string, processName: string) =>
    apiFetch<unknown>(`/agents/${encodeURIComponent(id)}/debug-attach`, {
      method: 'POST',
      body: JSON.stringify({ pid: 0, process_name: processName }),
    }),
  debugDetach: (id: string, debugId: string) =>
    apiFetch<unknown>(`/agents/${encodeURIComponent(id)}/debug-detach`, { method: 'POST', body: JSON.stringify({ debug_id: debugId }) }),
  debugReadMem: (id: string, debugId: string, addr: number, size: number) =>
    apiFetch<unknown>(`/agents/${encodeURIComponent(id)}/debug-read-mem`, {
      method: 'POST',
      body: JSON.stringify({ debug_id: debugId, address: addr, size }),
    }),
  debugModules: (id: string, debugId: string) =>
    apiFetch<unknown>(`/agents/${encodeURIComponent(id)}/debug-modules`, { method: 'POST', body: JSON.stringify({ debug_id: debugId }) }),
  debugMemQuery: (id: string, debugId: string, addr: number) =>
    apiFetch<unknown>(`/agents/${encodeURIComponent(id)}/debug-mem-query`, {
      method: 'POST',
      body: JSON.stringify({ debug_id: debugId, address: addr }),
    }),
  // File transfer create (from FilesTab). localPath is optional: when omitted
  // the server resolves it inside its managed artifacts directory, so the UI
  // never hardcodes a server path.
  createTransfer: (id: string, direction: string, remotePath: string, localPath?: string, chunkSize?: number) =>
    apiFetch<unknown>(`/agents/${encodeURIComponent(id)}/transfer`, {
      method: 'POST',
      body: JSON.stringify({ direction, remote_path: remotePath, local_path: localPath || '', chunk_size: chunkSize || 65536 }),
    }),

  // P43-04: stage a browser-picked file into the managed artifacts directory
  // (POST /api/v1/files, streamed multipart). The caller then creates the
  // agent transfer with createTransfer('upload', remotePath, staged.path).
  uploadArtifact: (file: File, name?: string) => {
    const fd = new FormData()
    fd.append('file', file, name || file.name)
    if (name) fd.append('name', name)
    return apiFetch<{ name: string; sha256: string; size: number; path: string }>('/files', {
      method: 'POST',
      body: fd,
    })
  },

  // Builds
  listBuilds: () => apiFetch<BuildConfig[]>('/builds'),
  createBuild: (cfg: BuildConfig) =>
    apiFetch<BuildConfig>('/builds', {
      method: 'POST',
      body: JSON.stringify(cfg),
    }),
  getBuild: (id: string) => apiFetch<BuildConfig>(`/builds/${id}`),
  // downloadBuildUrl kept for reference/tests: the download itself must be an
  // authenticated fetch (window.open carries no Authorization header and the
  // server correctly returns 401 — the old blank-page behaviour).
  downloadBuildUrl: (id: string) => `${BASE}/builds/${id}/download`,

  // downloadBuild fetches the artefact with the operator's bearer token and
  // triggers a browser download via an object URL. Non-2xx responses throw a
  // DownloadError naming the status; the token never appears in a URL.
  downloadBuild: async (id: string): Promise<void> => {
    const token = getToken()
    const res = await fetch(`${BASE}/builds/${id}/download`, {
      headers: token ? { Authorization: `Bearer ${token}` } : {},
    })
    if (!res.ok) {
      throw new DownloadError(res.status)
    }
    const blob = await res.blob()
    // Preferred filename comes from Content-Disposition: attachment; filename="x"
    const cd = res.headers.get('Content-Disposition') || ''
    let filename = ''
    const m = cd.match(/filename\*?=(?:UTF-8'')?"([^"]+)"/i) || cd.match(/filename\*?=(?:UTF-8'')?([^;\s]+)/i)
    if (m) filename = m[1]
    if (!filename) {
      // Fall back to a build-name-based name by target OS.
      let cfg: BuildConfig | null = null
      try { cfg = await api.getBuild(id) } catch { /* name fallback only */ }
      filename = `${cfg?.name || 'build'}${cfg?.os === 'linux' || cfg?.os === 'darwin' ? '.bin' : '.exe'}`
    }
    const url = URL.createObjectURL(blob)
    const a = document.createElement('a')
    a.href = url
    a.download = filename
    document.body.appendChild(a)
    a.click()
    a.remove()
    URL.revokeObjectURL(url)
  },
  deleteBuild: (id: string) =>
    apiFetch<{ deleted: string }>(`/builds/${id}`, { method: 'DELETE' }),

  // Profiles
  listProfiles: () => apiFetch<Profile[]>('/profiles'),
  createProfile: (p: Profile) =>
    apiFetch<Profile>('/profiles', {
      method: 'POST',
      body: JSON.stringify(p),
    }),
  getProfile: (id: string) => apiFetch<Profile>(`/profiles/${id}`),
  deleteProfile: (id: string) =>
    apiFetch<{ deleted: string }>(`/profiles/${id}`, { method: 'DELETE' }),

  // Tasks
  listTasks: (agentId?: string, status?: string) => {
    const params = new URLSearchParams()
    if (agentId) params.set('agent_id', agentId)
    if (status) params.set('status', status)
    const q = params.toString()
    return apiFetch<Task[]>(`/tasks${q ? '?' + q : ''}`)
  },
  createTask: (task: {
    agent_id: string
    command_type: string
    params: unknown
    schedule: { type: string; delay_seconds?: number; interval_seconds?: number }
  }) =>
    apiFetch<Task>('/tasks', {
      method: 'POST',
      body: JSON.stringify(task),
    }),
  getTask: (id: string) => apiFetch<Task>(`/tasks/${id}`),
  cancelTask: (id: string) =>
    apiFetch<{ cancelled: string }>(`/tasks/${id}`, { method: 'DELETE' }),

  // Operators
  listOperators: () => apiFetch<Operator[]>('/operators'),
  createOperator: (name: string, role: string, token: string) =>
    apiFetch<Operator>('/operators', {
      method: 'POST',
      body: JSON.stringify({ name, role, token }),
    }),
  deleteOperator: (id: string) =>
    apiFetch<{ deleted: string }>(`/operators/${id}`, { method: 'DELETE' }),

  // Enrollment tokens
  listEnrollmentTokens: () => apiFetch<EnrollmentToken[]>('/enrollment-tokens'),
  createEnrollmentToken: (agentName: string, ttlHours: number) =>
    apiFetch<EnrollmentToken>('/enrollment-tokens', {
      method: 'POST',
      body: JSON.stringify({ agent_name: agentName, ttl_hours: ttlHours }),
    }),

  // Revoked agents
  listRevokedAgents: () => apiFetch<RevokedAgent[]>('/agents/revoked'),

  // Audit
  queryAudit: (filter: { agent_id?: string; operator_id?: string; action?: string; limit?: number }) => {
    const params = new URLSearchParams()
    if (filter.agent_id) params.set('agent_id', filter.agent_id)
    if (filter.operator_id) params.set('operator_id', filter.operator_id)
    if (filter.action) params.set('action', filter.action)
    if (filter.limit) params.set('limit', String(filter.limit))
    const q = params.toString()
    return apiFetch<AuditEntry[]>(`/audit${q ? '?' + q : ''}`)
  },

  // Agent capabilities + redeploy
  getAgentCapabilities: (id: string) =>
    apiFetch<{ capabilities: string[] }>(`/agents/${encodeURIComponent(id)}/capabilities`),
  redeployAgent: (id: string, capabilities: string[], serverUrl?: string) =>
    apiFetch<{ build_id: string; status: string }>(`/agents/${encodeURIComponent(id)}/redeploy`, {
      method: 'POST',
      body: JSON.stringify({ capabilities, server_url: serverUrl }),
    }),

  // VirusTotal scan
  triggerVTScan: (buildId: string) =>
    apiFetch<{ status: string; message?: string }>(`/builds/${buildId}/vt-scan`, { method: 'POST', body: '{}' }),
  getVTScan: (buildId: string) =>
    apiFetch<{ vt_status: string; detections: number; total: number; report_url: string }>(`/builds/${buildId}/vt-scan`),

  // Phase 4: mode control + topology
  agentModeControl: (id: string, action: string, mode: string, config?: Record<string, unknown>) =>
    apiFetch<unknown>(`/agents/${encodeURIComponent(id)}/mode`, {
      method: 'POST',
      body: JSON.stringify({ action, mode, config }),
    }),
  getAgentMode: (id: string) =>
    apiFetch<unknown>(`/agents/${encodeURIComponent(id)}/mode`),
  getTopology: () => apiFetch<unknown>('/topology'),
  reconfigureAll: (serverUrl: string, token?: string) =>
    apiFetch<unknown>('/reconfigure', {
      method: 'POST',
      body: JSON.stringify({ server_url: serverUrl, token: token || '' }),
    }),
  reconfigureAgent: (id: string, serverUrl: string, token?: string) =>
    apiFetch<unknown>(`/agents/${encodeURIComponent(id)}/reconfigure`, {
      method: 'POST',
      body: JSON.stringify({ server_url: serverUrl, token: token || '' }),
    }),

  // File transfers (global) — P43 canonical state + activity indicator
  listTransfers: (state?: string, agentId?: string) => {
    const q = new URLSearchParams()
    if (state) q.set('state', state)
    if (agentId) q.set('agent_id', agentId)
    const qs = q.toString()
    return apiFetch<FileTransfer[]>(`/transfers${qs ? '?' + qs : ''}`)
  },
  getTransfersActivity: () =>
    apiFetch<{ active: number; interrupted: number; failed: number; updated_at: string }>('/transfers/activity'),
  getTransfer: (id: string) =>
    apiFetch<FileTransfer & { percent: number }>(`/transfers/${id}`),
  interruptTransfer: (id: string) =>
    apiFetch<{ interrupted: string; acked_offset: number }>(`/transfers/${id}/interrupt`, { method: 'POST', body: '{}' }),
  pauseTransfer: (id: string) =>
    apiFetch<{ paused: string }>(`/transfers/${id}/pause`, { method: 'POST', body: '{}' }),
  resumeTransfer: (id: string, localPath?: string) =>
    apiFetch<{ resumed: string }>(`/transfers/${id}/resume`, {
      method: 'POST',
      body: localPath ? JSON.stringify({ local_path: localPath }) : '{}',
    }),
  cancelTransfer: (id: string) =>
    apiFetch<{ cancelled: string }>(`/transfers/${id}/cancel`, { method: 'POST', body: '{}' }),
  deleteTransfer: (id: string) =>
    apiFetch<{ deleted: string }>(`/transfers/${id}`, { method: 'DELETE' }),
  verifyTransfer: (id: string, verifyPath?: string) =>
    apiFetch<{ verified: boolean; expected: string; actual: string }>(`/transfers/${id}/verify`, {
      method: 'POST',
      body: verifyPath ? JSON.stringify({ verify_path: verifyPath }) : '{}',
    }),

  // Security management
  getSecurityStatus: () =>
    apiFetch<SecurityStatus>('/security/status'),
  // P18-04: effective network/security toggles, read-only.
  getSettings: () =>
    apiFetch<SettingsStatus>('/settings'),
  manageBlacklist: (action: string, cidrs?: string[]) =>
    apiFetch<{ blacklist?: string[]; blacklist_count?: number }>('/security/blacklist', {
      method: 'POST',
      body: JSON.stringify({ action, cidrs: cidrs || [] }),
    }),
  getLoginAttempts: () =>
    apiFetch<LoginAttemptsStatus>('/security/login-attempts'),

  // Flow runtime (v1.13.0)
  listFlows: () => apiFetch<FlowRecord[]>('/flows'),
  getFlow: (id: string) => apiFetch<FlowRecord>(`/flows/${id}`),
  createFlow: (flow: Partial<FlowRecord>) =>
    apiFetch<FlowRecord>('/flows', {
      method: 'POST',
      body: JSON.stringify(flow),
    }),
  updateFlow: (id: string, flow: Partial<FlowRecord>) =>
    apiFetch<FlowRecord>(`/flows/${id}`, {
      method: 'PUT',
      body: JSON.stringify(flow),
    }),
  deleteFlow: (id: string) =>
    apiFetch<{ deleted: string }>(`/flows/${id}`, { method: 'DELETE' }),
  enableFlow: (id: string) =>
    apiFetch<{ flow_id: string; enabled: string }>(`/flows/${id}/enable`, {
      method: 'POST',
      body: '{}',
    }),
  disableFlow: (id: string) =>
    apiFetch<{ flow_id: string; enabled: string }>(`/flows/${id}/disable`, {
      method: 'POST',
      body: '{}',
    }),
  runFlowNow: (id: string, agentID: string) =>
    apiFetch<FlowRun>(`/flows/${id}/run-now`, {
      method: 'POST',
      body: JSON.stringify({ agent_id: agentID }),
    }),
  assignFlow: (id: string, agentID: string) =>
    apiFetch<{ flow_id: string; agent_id: string }>(`/flows/${id}/assign`, {
      method: 'POST',
      body: JSON.stringify({ agent_id: agentID }),
    }),
  unassignFlow: (id: string, agentID: string) =>
    apiFetch<{ flow_id: string; agent_id: string; removed: string }>(
      `/flows/${id}/unassign`,
      { method: 'POST', body: JSON.stringify({ agent_id: agentID }) }
    ),
  // P31-157: a relayed agent's id is a path (relay/fwd-srv-073dd2f8/balrog-win),
  // so the id segment must be encoded or the router sees four segments -> 404.
  listAgentFlows: (agentID: string) =>
    apiFetch<FlowRecord[]>(`/agents/${encodeURIComponent(agentID)}/flows`),
  listFlowRuns: (flowID?: string) =>
    apiFetch<FlowRun[]>(`/flow-runs${flowID ? `?flow_id=${flowID}` : ''}`),
  listFlowTemplates: () => apiFetch<FlowTemplate[]>('/flow-templates'),
  instantiateFromTemplate: (templateName: string) =>
    apiFetch<FlowRecord>('/flows/from-template', {
      method: 'POST',
      body: JSON.stringify({ template_name: templateName }),
    }),
  listAgentSurveyEvents: (
    agentID: string,
    opts?: { flow_id?: string; signal?: string; limit?: number }
  ) => {
    const params = new URLSearchParams()
    if (opts?.flow_id) params.set('flow_id', opts.flow_id)
    if (opts?.signal) params.set('signal', opts.signal)
    if (opts?.limit) params.set('limit', String(opts.limit))
    const qs = params.toString()
    return apiFetch<SurveyEvent[]>(
      `/agents/${encodeURIComponent(agentID)}/survey${qs ? `?${qs}` : ''}`
    )
  },

  // Sensor subsystem (v1.14.0) — agent-side catalog + assignment.
  // P31-157: the id segment is encoded like every other /agents/ site; `name`
  // is encoded too — catalog names are plain identifiers today, so encoding is
  // a no-op on them, and it stops a namespaced name ("disk/io") from splitting
  // the segment. Encoding is transport hygiene only, not a name check: the
  // server checks every name against its own sensor registry and refuses an
  // unknown one with 400 before anything is stored — internal/server/
  // sensor_assignments.go handleV1EnableSensor (:267) for a single enable, and
  // handleV1SetAgentSensors (:228) for this wholesale PUT, whose body is
  // all-or-nothing (one unknown key rejects the whole map). The manager's
  // EnableSensor still writes verbatim by design: disable must be able to
  // tombstone a name that has left the catalog.
  getAgentSensors: (agentID: string) =>
    apiFetch<SensorAssignment>(`/agents/${encodeURIComponent(agentID)}/sensors`),
  setAgentSensors: (agentID: string, assignment: Partial<SensorAssignment>) =>
    apiFetch<SensorAssignment>(`/agents/${encodeURIComponent(agentID)}/sensors`, {
      method: 'PUT',
      body: JSON.stringify(assignment),
    }),
  enableSensor: (agentID: string, name: string, args?: Record<string, string>) =>
    apiFetch<{ enabled: string; sensor: string; agent_id: string }>(
      `/agents/${encodeURIComponent(agentID)}/sensors/${encodeURIComponent(name)}/enable`,
      { method: 'POST', body: JSON.stringify({ args: args || {} }) }
    ),
  disableSensor: (agentID: string, name: string) =>
    apiFetch<{ enabled: string; sensor: string; agent_id: string }>(
      `/agents/${encodeURIComponent(agentID)}/sensors/${encodeURIComponent(name)}/disable`,
      { method: 'POST' }
    ),

  // Peers / uplink (P17-02) — POST validates and seals the token server-side;
  // the secret appears only in a request body, never in any response (§6).
  listPeers: () =>
    apiFetch<{ peers: PeerConfigView[] }>('/peers'),
  createPeer: (cfg: { id: string; upstream: string; token: string; enabled?: boolean; listen?: string; max_agents?: number }) =>
    apiFetch<PeerConfigView>('/peers', { method: 'POST', body: JSON.stringify(cfg) }),
  deletePeer: (id: string) =>
    apiFetch<unknown>(`/peers/${encodeURIComponent(id)}`, { method: 'DELETE' }),
  peerAction: (id: string, action: 'enable' | 'disable' | 'dial-now') =>
    apiFetch<{ id: string; state: string }>(`/peers/${encodeURIComponent(id)}/action`, {
      method: 'POST',
      body: JSON.stringify({ action }),
    }),

  // P18-06: server inventory (P21-02/P22-02) — the ONE badge endpoint.
  // First entry is this process; see servers.go handleV1Servers.
  listServers: () => apiFetch<ServersResponse>('/servers'),

}