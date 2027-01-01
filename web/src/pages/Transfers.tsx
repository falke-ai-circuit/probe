import { useState, useEffect, useCallback } from 'react'
import { api } from '../api/client'
import type { FileTransfer } from '../api/types'
import { Upload, Download, Play, CheckCircle, XCircle, Loader, RefreshCw, FileText, Ban, Pause, Trash2, ShieldCheck, Square } from 'lucide-react'
import { StyledSelect as Select } from '../components/StyledSelect'

// P43-03 — Transfers page: canonical state, per-state actions, 2 s/10 s poll.
// State is the server's canonical state (queued|active|interrupted|done|failed|
// cancelled); legacy rows without it fall back through the status mirror.

function transferState(t: FileTransfer): string {
  if (t.state) return t.state
  switch (t.status) {
    case 'pending': return 'queued'
    case 'transferring': return 'active'
    case 'paused': return 'interrupted'
    case 'completed': return 'done'
    default: return t.status || 'queued'
  }
}

function ackedOf(t: FileTransfer): number {
  return t.acked_offset ?? t.offset ?? 0
}

function retryableFailed(t: FileTransfer): boolean {
  return transferState(t) === 'failed' && t.error_code === 'AGENT_GONE'
}

export default function Transfers() {
  const [transfers, setTransfers] = useState<FileTransfer[]>([])
  const [loading, setLoading] = useState(true)
  const [error, setError] = useState('')
  const [filter, setFilter] = useState('all')

  const loadTransfers = useCallback(async () => {
    try {
      const t = await api.listTransfers()
      setTransfers(t || [])
      setError('')
    } catch (e) { setError((e as Error).message) }
    finally { setLoading(false) }
  }, [])

  const anyLive = transfers.some(t => {
    const s = transferState(t)
    return s === 'active' || s === 'queued'
  })

  useEffect(() => {
    let alive = true
    let timer: ReturnType<typeof setTimeout> | undefined
    const delay = anyLive ? 2000 : 10000

    const schedule = () => {
      if (!alive || document.hidden) return
      timer = setTimeout(async () => {
        await loadTransfers()
        if (alive) schedule()
      }, delay)
    }
    const tick = async () => {
      await loadTransfers()
      if (alive) schedule()
    }
    const onVisibility = () => {
      if (timer) clearTimeout(timer)
      timer = undefined
      if (!document.hidden && alive) void tick()
    }
    document.addEventListener('visibilitychange', onVisibility)
    void tick()
    return () => {
      alive = false
      if (timer) clearTimeout(timer)
      document.removeEventListener('visibilitychange', onVisibility)
    }
  }, [loadTransfers, anyLive])

  const act = async (fn: () => Promise<unknown>) => {
    try { await fn(); await loadTransfers() }
    catch (e) { setError((e as Error).message) }
  }

  const handleInterrupt = (id: string) => act(() => api.interruptTransfer(id))
  const handleResume = (id: string) => act(() => api.resumeTransfer(id))
  const handleCancel = (id: string) => act(() => api.cancelTransfer(id))
  const handleDismiss = (id: string) => act(() => api.deleteTransfer(id))
  const handleVerify = (id: string) => act(async () => {
    const res = await api.verifyTransfer(id)
    if (!res.verified) throw new Error('SHA256 mismatch: ' + res.actual + ' != ' + res.expected)
  })

  const filtered = transfers.filter(t => filter === 'all' || transferState(t) === filter)

  const stats = {
    total: transfers.length,
    active: transfers.filter(t => ['active', 'queued'].includes(transferState(t))).length,
    completed: transfers.filter(t => transferState(t) === 'done').length,
    failed: transfers.filter(t => transferState(t) === 'failed').length,
  }

  return (
    <div>
      <div className="page-header">
        <h1>File Transfers</h1>
        <p>Global view of all file transfers across every agent</p>
      </div>

      {error && <div className="error-msg">{error}</div>}

      <div className="stat-grid">
        <div className="stat-card">
          <div className="stat-label">Total Transfers</div>
          <div className="stat-value">{stats.total}</div>
        </div>
        <div className="stat-card">
          <div className="stat-label">Active</div>
          <div className="stat-value yellow">{stats.active}</div>
        </div>
        <div className="stat-card">
          <div className="stat-label">Completed</div>
          <div className="stat-value green">{stats.completed}</div>
        </div>
        <div className="stat-card">
          <div className="stat-label">Failed</div>
          <div className="stat-value red">{stats.failed}</div>
        </div>
      </div>

      <div className="card">
        <div className="flex gap-8 mb-16" style={{ alignItems: 'center' }}>
          <div className="card-title" style={{ margin: 0 }}>All Transfers</div>
          <Select value={filter} onChange={e => setFilter(e.target.value)} style={{ width: 'auto', marginBottom: 0 }} aria-label="Filter transfers by state">
            <option value="all">All</option>
            <option value="queued">Queued</option>
            <option value="active">Active</option>
            <option value="interrupted">Interrupted</option>
            <option value="done">Done</option>
            <option value="failed">Failed</option>
            <option value="cancelled">Cancelled</option>
          </Select>
          <button className="btn btn-sm" onClick={loadTransfers}><RefreshCw size={14} /> Refresh</button>
        </div>

        {loading ? <div className="loading">Loading transfers…</div> :
         filtered.length === 0 ? (
           <div className="empty-state">
             <FileText size={32} style={{ opacity: 0.3, marginBottom: 12 }} />
             <div>No file transfers yet</div>
             <div style={{ fontSize: 12, marginTop: 8 }}>Transfer files from the Files tab on any agent</div>
           </div>
         ) : (
          <div className="table-container">
            <table>
              <thead>
                <tr><th>Direction</th><th>Agent</th><th>Remote Path</th><th>State</th><th>Progress</th><th>Bytes</th><th>Source SHA256</th><th>Updated</th><th>Actions</th></tr>
              </thead>
              <tbody>
                {filtered.map(t => {
                  const state = transferState(t)
                  const acked = ackedOf(t)
                  const pct = t.total_size > 0 ? Math.min(100, acked / t.total_size * 100) : 0
                  return (
                    <tr key={t.id} data-state={state}>
                      <td>
                        <span className="flex gap-8" style={{ alignItems: 'center' }}>
                          {t.direction === 'upload' ? <Upload size={14} className="green" /> : <Download size={14} className="green" />}
                          {t.direction}
                        </span>
                      </td>
                      <td className="mono dim" style={{ fontSize: 11 }}>{t.agent_id.slice(0, 12)}…</td>
                      <td className="mono" style={{ fontSize: 12, maxWidth: '200px', overflow: 'hidden', textOverflow: 'ellipsis', whiteSpace: 'nowrap' }}>{t.remote_path}</td>
                      <td><TransferStatusBadge state={state} /></td>
                      <td>
                        <div style={{ width: '110px' }}>
                          <div style={{ fontSize: 10, color: 'var(--text-muted)', marginBottom: 3 }}>
                            {acked} / {t.total_size} · {pct.toFixed(1)}%
                          </div>
                          <div style={{ height: 4, background: 'var(--border)', borderRadius: 2, overflow: 'hidden' }}>
                            <div style={{ height: '100%', width: `${pct}%`, background: 'var(--green)', boxShadow: 'var(--green-glow-dim)', transition: 'width 0.3s' }} />
                          </div>
                        </div>
                      </td>
                      <td className="dim mono" style={{ fontSize: 11 }}>{formatSize(t.total_size)}</td>
                      <td className="dim mono" style={{ fontSize: 10 }}>{t.sha256 ? t.sha256.slice(0, 16) + '…' : '—'}</td>
                      <td className="dim" style={{ fontSize: 11 }}>{new Date(t.updated_at || t.created_at).toLocaleString()}</td>
                      <td>
                        <div className="flex gap-8">
                          {(state === 'active' || state === 'queued') && (
                            <>
                              <button className="btn btn-sm" data-action="interrupt" onClick={() => handleInterrupt(t.id)} title="Interrupt"><Square size={14} /></button>
                              <button className="btn btn-danger btn-sm" data-action="cancel" onClick={() => handleCancel(t.id)} title="Cancel"><Ban size={14} /></button>
                            </>
                          )}
                          {state === 'interrupted' && (
                            <>
                              <button className="btn btn-sm" data-action="resume" onClick={() => handleResume(t.id)} title="Resume"><Play size={14} /></button>
                              <button className="btn btn-danger btn-sm" data-action="cancel" onClick={() => handleCancel(t.id)} title="Cancel"><Ban size={14} /></button>
                            </>
                          )}
                          {state === 'failed' && (
                            <>
                              {retryableFailed(t) && (
                                <button className="btn btn-sm" data-action="resume" onClick={() => handleResume(t.id)} title="Retry"><Play size={14} /></button>
                              )}
                              <button className="btn btn-sm" data-action="dismiss" onClick={() => handleDismiss(t.id)} title="Dismiss"><Trash2 size={14} /></button>
                            </>
                          )}
                          {state === 'done' && (
                            <>
                              <button className="btn btn-sm" data-action="verify" onClick={() => handleVerify(t.id)} title="Verify"><ShieldCheck size={14} /></button>
                              <button className="btn btn-sm" data-action="dismiss" onClick={() => handleDismiss(t.id)} title="Dismiss"><Trash2 size={14} /></button>
                            </>
                          )}
                          {state === 'cancelled' && (
                            <button className="btn btn-sm" data-action="dismiss" onClick={() => handleDismiss(t.id)} title="Dismiss"><Trash2 size={14} /></button>
                          )}
                        </div>
                      </td>
                    </tr>
                  )
                })}
              </tbody>
            </table>
          </div>
        )}
      </div>
    </div>
  )
}

function TransferStatusBadge({ state }: { state: string }) {
  switch (state) {
    case 'done': return <span className="badge badge-green"><CheckCircle size={12} /> done</span>
    case 'active': return <span className="badge badge-yellow"><Loader size={12} /> active</span>
    case 'queued': return <span className="badge badge-yellow">queued</span>
    case 'failed': return <span className="badge badge-red"><XCircle size={12} /> failed</span>
    case 'interrupted': return <span className="badge badge-gray"><Pause size={12} /> interrupted</span>
    case 'cancelled': return <span className="badge badge-red"><Ban size={12} /> cancelled</span>
    default: return <span className="badge badge-gray">{state}</span>
  }
}

function formatSize(b: number): string {
  if (b === 0) return '—'
  if (b < 1024) return `${b} B`
  if (b < 1048576) return `${(b / 1024).toFixed(1)} KB`
  if (b < 1073741824) return `${(b / 1048576).toFixed(1)} MB`
  return `${(b / 1073741824).toFixed(1)} GB`
}
