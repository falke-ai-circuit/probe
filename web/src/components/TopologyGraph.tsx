import { useState, useEffect, useCallback, useRef, useMemo } from 'react'
import { useNavigate } from 'react-router-dom'
import { api, ApiError, errorText } from '../api/client'
import { Maximize2, Minimize2, RefreshCw, X } from 'lucide-react'
import { MenuSurface } from './ActionMenu'
import {
  computeLayout,
  dataFromRaw,
  clientDisplayName,
  fitTopologyScale,
  type TopologyData,
  type TopologyNode,
  type PositionedNode,
} from './topologyLayout'

// Re-exported so existing consumers (Network.tsx) keep importing the payload
// types from the component. The layout itself lives in topologyLayout.ts.
export type { TopologyData, TopologyNode, TopologyUplink } from './topologyLayout'

// P41-12: the default view must stay legible; main labels are 13 layout px
// and the fit floor keeps their rendered height above the 8 px failure.
const LABEL_FONT_SIZE = 13
const SUB_FONT_SIZE = 10
const STATUS_FONT_SIZE = 9
// panel height when not fullscreen (the canvas is measured, this is its box)
const DEFAULT_HEIGHT = 340
const ZOOM_STORAGE_KEY = 'probe_topology_zoom'

function clampZoom(z: number): number {
  return Math.max(0.3, Math.min(3, Number.isFinite(z) ? z : 1))
}

function readStoredZoom(): number {
  try {
    if (typeof localStorage === 'undefined') return 1
    const raw = Number(localStorage.getItem(ZOOM_STORAGE_KEY))
    return Number.isFinite(raw) && raw > 0 ? clampZoom(raw) : 1
  } catch {
    return 1
  }
}

function persistZoom(z: number): void {
  try {
    if (typeof localStorage !== 'undefined') localStorage.setItem(ZOOM_STORAGE_KEY, String(z))
  } catch {
    // storage unavailable (private mode / SSR) — zoom still works in-memory
  }
}

// --- Node shape renderers ---

function NodeShape({ node, onClick, onDragStart }: {
  node: PositionedNode
  onClick: (e: React.MouseEvent) => void
  onDragStart: (e: React.MouseEvent) => void
}) {
  const active = node.active !== false && node.connected
  const color = active ? 'var(--green)' : 'var(--text-dim)'
  const glow = active ? 'var(--graph-node-glow)' : 'none'
  const opacity = active ? 1 : 0.4
  const strokeDash = active ? 'none' : '4,3'
  const label = clientDisplayName(node)
  const rawVer = node.version || ''
  const sub = rawVer ? (rawVer.startsWith('v') ? rawVer : `v${rawVer}`) : ''
  const statusLabel = active ? '' : 'INACTIVE'
  // Labels sit on the outside of the ring, at the node's own angle, so they
  // never cross the edge that arrives from the centre. Dragging a node moves
  // its label with it — the offsets are relative to (x, y), not absolute.
  // The server's own offsets (labelDy 48, middle anchor) come from the layout,
  // so its label keeps sitting directly under the box at the centre.
  const lx = node.x + node.labelDx
  const ly = node.y + node.labelDy
  const anchor = node.labelAnchor

  // P33-19: every probe server paints as a HEXAGON — the local server node
  // AND an agent that declared it runs a probe server on its host
  // (`server_role`, e.g. radxa). The relay stays the ROUNDED square and
  // clients stay CIRCLES; three silhouettes, so the shape says which is which
  // without reading the label.
  if (node.type === 'server' || node.server_role === true) {
    const R = 28
    const pts = [0, 1, 2, 3, 4, 5]
      .map(i => {
        const a = (Math.PI / 3) * i
        return `${(node.x + R * Math.cos(a)).toFixed(1)},${(node.y + R * Math.sin(a)).toFixed(1)}`
      })
      .join(' ')
    return (
      <g data-node-id={node.id} style={{ cursor: 'pointer', opacity }} onClick={onClick} onMouseDown={onDragStart}>
        <title>{node.id}</title>
        <polygon points={pts}
          fill="var(--accent-a08)" stroke={color} strokeWidth={2} strokeDasharray={strokeDash}
          style={{ filter: glow }} />
        <text x={lx} y={ly} textAnchor={anchor} fill={color} fontSize={LABEL_FONT_SIZE} style={{ fontFamily: 'var(--font-mono)' }}>{label}</text>
        {sub && <text x={lx} y={ly + 14} textAnchor={anchor} fill="var(--text-dim)" fontSize={SUB_FONT_SIZE} style={{ fontFamily: 'var(--font-mono)' }}>{sub}</text>}
        {statusLabel && <text x={lx} y={ly + 28} textAnchor={anchor} fill="var(--red)" fontSize={STATUS_FONT_SIZE} style={{ fontFamily: 'var(--font-mono)' }}>{statusLabel}</text>}
      </g>
    )
  }

  if (node.type === 'relay') {
    // Square. Also the glyph for this server's upstream peer: a peer that is
    // named but down keeps its square, dashed and grey, because "down but
    // named" must not read as "absent" (P30-20).
    const s = 24
    return (
      <g data-node-id={node.id} style={{ cursor: 'pointer', opacity }} onClick={onClick} onMouseDown={onDragStart}>
        <title>{node.id}</title>
        <rect x={node.x - s} y={node.y - s} width={s * 2} height={s * 2} rx={4}
          fill="var(--accent-a08)" stroke={color} strokeWidth={2} strokeDasharray={strokeDash}
          style={{ filter: glow }} />
        <text x={lx} y={ly} textAnchor={anchor} fill={color} fontSize={LABEL_FONT_SIZE} style={{ fontFamily: 'var(--font-mono)' }}>{label}</text>
        {sub && <text x={lx} y={ly + 14} textAnchor={anchor} fill="var(--text-dim)" fontSize={SUB_FONT_SIZE} style={{ fontFamily: 'var(--font-mono)' }}>{sub}</text>}
        {statusLabel && <text x={lx} y={ly + 28} textAnchor={anchor} fill="var(--red)" fontSize={STATUS_FONT_SIZE} style={{ fontFamily: 'var(--font-mono)' }}>{statusLabel}</text>}
        {node.stateReason && <text x={lx} y={ly + 42} textAnchor={anchor} fill="var(--orange)" fontSize={STATUS_FONT_SIZE} style={{ fontFamily: 'var(--font-mono)' }} data-uplink-reason={node.stateReason}>{node.stateReason}</text>}
      </g>
    )
  }

  // Client = circle (P36-01). Every probe client — a direct agent or one
  // carried through a relay — paints as a CIRCLE with a filled core. The
  // circle is the client's silhouette (the server keeps its wide rect, the
  // relay its rounded square) and the core marks it on the hop rings; the
  // core reuses the node's own colour, so no new colour enters the graph.
  const r = 22
  return (
    <g data-node-id={node.id} style={{ cursor: 'pointer', opacity }} onClick={onClick} onMouseDown={onDragStart} data-node-kind="client">
      <title>{node.id}</title>
      <circle cx={node.x} cy={node.y} r={r} fill="var(--accent-a08)" stroke={color} strokeWidth={2} strokeDasharray={strokeDash}
        style={{ filter: glow }} />
      <circle cx={node.x} cy={node.y} r={7} fill={color} fillOpacity={active ? 0.45 : 0.15} style={{ filter: active ? 'var(--graph-node-glow)' : 'none' }} />
      <text x={lx} y={ly} textAnchor={anchor} fill={color} fontSize={LABEL_FONT_SIZE} style={{ fontFamily: 'var(--font-mono)' }}>{label}</text>
      {sub && <text x={lx} y={ly + 14} textAnchor={anchor} fill="var(--text-dim)" fontSize={SUB_FONT_SIZE} style={{ fontFamily: 'var(--font-mono)' }}>{sub}</text>}
      {/* P36-08: a client announced over another server's connection carries
          its origin under the label, so the graph says which link it came by. */}
      {node.origin && (
        <text x={lx} y={ly + (sub ? 26 : 14)} textAnchor={anchor} fill="var(--text-dim)" fontSize={SUB_FONT_SIZE} style={{ fontFamily: 'var(--font-mono)' }}>{`via ${node.originName || node.origin}`}</text>
      )}
      {statusLabel && <text x={lx} y={ly + 40} textAnchor={anchor} fill="var(--red)" fontSize={STATUS_FONT_SIZE} style={{ fontFamily: 'var(--font-mono)' }}>{statusLabel}</text>}
    </g>
  )
}

// --- Main component ---

export function TopologyGraph({ data: externalData, zoom: zoomProp }: {
  // Optional pre-fetched topology. When given, the component stops its own
  // polling and renders the caller's data instead — existing consumers that
  // pass nothing keep the default self-fetch behaviour.
  data?: TopologyData | null
  // Optional user zoom (1 = fit). When omitted, the component keeps its own
  // state and persists it per user under probe_topology_zoom.
  zoom?: number
} = {}) {
  const navigate = useNavigate()
  const [data, setData] = useState<TopologyData | null>(null)
  const [error, setError] = useState('')
  const [fullscreen, setFullscreen] = useState(false)
  const [zoom, setZoomState] = useState(() => clampZoom(zoomProp ?? readStoredZoom()))
  useEffect(() => {
    if (zoomProp !== undefined) setZoomState(clampZoom(zoomProp))
  }, [zoomProp])
  const setZoom = (next: number | ((z: number) => number)) => {
    setZoomState(prev => {
      const raw = typeof next === 'function' ? next(prev) : next
      const z = clampZoom(raw)
      persistZoom(z)
      return z
    })
  }
  useEffect(() => { persistZoom(zoom) }, [zoom])
  const [pan, setPan] = useState({ x: 0, y: 0 })
  const containerRef = useRef<HTMLDivElement>(null)
  const dragState = useRef<{ type: 'pan' | 'node'; id?: string; startX: number; startY: number; origX?: number; origY?: number } | null>(null)
  const [nodeOverrides, setNodeOverrides] = useState<Record<string, { x: number; y: number }>>({})
  const [selectedNode, setSelectedNode] = useState<TopologyNode | null>(null)
  const [nodeMenu, setNodeMenu] = useState<{ node: TopologyNode; x: number; y: number } | null>(null)
  const [menuBusy, setMenuBusy] = useState(false)
  const [menuResult, setMenuResult] = useState<{ ok: boolean; text: string } | null>(null)
  const [confirmDecommission, setConfirmDecommission] = useState<string | null>(null)
  const [reconfigureUrl, setReconfigureUrl] = useState('')
  const [reconfigureToken, setReconfigureToken] = useState('')
  const [reconfigureResult, setReconfigureResult] = useState('')
  const [showReconfigureAll, setShowReconfigureAll] = useState(false)

  const fetchTopology = useCallback(async () => {
    try {
      const raw = await api.getTopology() as { nodes: any[]; edges: any[] }
      // Transform lives in topologyLayout.ts so the real payload can be run
      // through it in a test — the nesting rule is where a hop goes missing —
      // and so the server's OWN uplink edges (P30-20) arrive in the layout
      // instead of being dropped on the floor by the component's own copy.
      setData(dataFromRaw(raw))
      setError('')
    } catch (e) {
      setError((e as Error).message)
    }
  }, [])

  useEffect(() => {
    if (externalData !== undefined) {
      // Caller-owned data: no polling of our own.
      setData(externalData)
      return
    }
    fetchTopology()
    const interval = setInterval(fetchTopology, 5000)
    return () => clearInterval(interval)
  }, [fetchTopology, externalData])

  // Canvas size is MEASURED, not assumed: the container is 100% of the page in
  // the normal view and 100vw in fullscreen, so the rings are centred on the
  // real viewport rather than on a hard-coded 900px assumption.
  const [size, setSize] = useState({ w: 900, h: fullscreen ? 600 : DEFAULT_HEIGHT })
  useEffect(() => {
    const el = containerRef.current
    if (!el) return
    const measure = () => setSize({ w: el.clientWidth || 900, h: el.clientHeight || DEFAULT_HEIGHT })
    measure()
    if (typeof ResizeObserver === 'undefined') {
      window.addEventListener('resize', measure)
      return () => window.removeEventListener('resize', measure)
    }
    const ro = new ResizeObserver(measure)
    ro.observe(el)
    return () => ro.disconnect()
  }, [fullscreen])

  const width = size.w
  const height = size.h

  // Recompute only when the payload changes: a poll that returns the same
  // topology must not move a single pixel, and the ring geometry is stable for
  // the same input by construction.
  const layout = useMemo(() => (data ? computeLayout(data) : null), [data])

  // Fit the rings into the canvas. The picture is centred on the server and
  // scaled so the outermost ring plus room for its radial labels stays inside
  // the viewport — a fleet that outgrows the canvas shrinks, it never clips.
  const fit = useMemo(() => {
    if (!layout) return 1
    return fitTopologyScale(layout, width, height)
  }, [layout, width, height])

  const scale = zoom * fit
  const nodes = layout ? layout.nodes : []
  const edges = layout ? layout.edges : []
  const rings = layout ? layout.rings : []

  // Apply drag overrides
  const positionedNodes = nodes.map(n => {
    const ov = nodeOverrides[n.id]
    return ov ? { ...n, x: ov.x, y: ov.y } : n
  })

  const nodeById = (id: string) => positionedNodes.find(n => n.id === id)

  const handleNodeClick = (node: TopologyNode, e: React.MouseEvent) => {
    e.stopPropagation()
    setNodeMenu({ node, x: e.clientX, y: e.clientY })
    setMenuResult(null)
    setConfirmDecommission(null)
    setMenuBusy(false)
  }

  const closeNodeMenu = () => {
    if (!menuBusy) setNodeMenu(null)
  }

  const removeNodeLocally = (id: string) => {
    setData(prev => prev ? {
      ...prev,
      relays: prev.relays.filter(n => n.id !== id),
      agents: prev.agents.filter(n => n.id !== id),
    } : prev)
    if (externalData === undefined) fetchTopology()
  }

  const actionPath = (node: TopologyNode, method: 'DELETE' | 'POST', suffix = '') =>
    `${method === 'DELETE' ? 'DELETE' : 'POST'} /api/v1/${node.type === 'relay' || node.type === 'server' ? 'servers' : 'agents'}/${encodeURIComponent(node.id)}${suffix}`

  const actionFailure = (method: 'DELETE' | 'POST', node: TopologyNode, e: unknown, suffix = '') => {
    const code = e instanceof ApiError
      ? e.code
      : (typeof e === 'object' && e !== null && 'code' in e ? String((e as { code?: unknown }).code ?? '') : '')
    const hint = code === 'AGENT_CONNECTED' || code === 'RELAY_CONNECTED'
      ? ' — disconnect it first, then retry'
      : ''
    return `${actionPath(node, method, suffix)} failed: ${errorText(e)}${hint}`
  }

  const handleRemoveNode = async (node: TopologyNode) => {
    setMenuBusy(true)
    setMenuResult(null)
    try {
      if (node.type === 'relay' || node.type === 'server') await api.deleteServer(node.id)
      else await api.deleteAgent(node.id)
      removeNodeLocally(node.id)
      setMenuResult({ ok: true, text: `${actionPath(node, 'DELETE')} → 200` })
    } catch (e) {
      setMenuResult({ ok: false, text: actionFailure('DELETE', node, e) })
    } finally {
      setMenuBusy(false)
    }
  }

  const handleDecommissionAgent = async (node: TopologyNode) => {
    if (confirmDecommission !== node.name && confirmDecommission !== node.id) return
    setMenuBusy(true)
    setMenuResult(null)
    let text = ''
    try {
      await api.revokeAgent(node.id)
      text = `${actionPath(node, 'POST', '/revoke')} → 200`
      await api.deleteAgent(node.id)
      text += `; ${actionPath(node, 'DELETE')} → 200`
      removeNodeLocally(node.id)
      setMenuResult({ ok: true, text })
    } catch (e) {
      const failed = text
        ? `${text}; ${actionFailure(text.includes('/revoke') ? 'DELETE' : 'POST', node, e, text.includes('/revoke') ? '' : '/revoke')}`
        : actionFailure('POST', node, e, '/revoke')
      setMenuResult({ ok: false, text: failed })
    } finally {
      setMenuBusy(false)
    }
  }

  const openNodeDetail = (node: TopologyNode) => {
    setNodeMenu(null)
    navigate(`/agents/${encodeURIComponent(node.id)}`)
  }

  const openReconfigureAgent = (node: TopologyNode) => {
    setNodeMenu(null)
    setSelectedNode(node)
    setReconfigureUrl('')
    setReconfigureResult('')
  }

  const openReconfigureAll = () => {
    setNodeMenu(null)
    setShowReconfigureAll(true)
    setReconfigureUrl('')
    setReconfigureResult('')
  }

  const handleReconfigureAgent = async () => {
    if (!selectedNode || !reconfigureUrl) return
    try {
      setReconfigureResult('Sending...')
      const res = await api.reconfigureAgent(selectedNode.id, reconfigureUrl, reconfigureToken || undefined)
      setReconfigureResult(`✓ Agent reconnecting to ${reconfigureUrl}`)
      setTimeout(() => { setSelectedNode(null); setReconfigureResult('') }, 3000)
    } catch (e) {
      setReconfigureResult(`✗ ${(e as Error).message}`)
    }
  }

  const handleReconfigureAll = async () => {
    if (!reconfigureUrl) return
    try {
      setReconfigureResult('Broadcasting to all agents...')
      const res = await api.reconfigureAll(reconfigureUrl, reconfigureToken || undefined)
      const r = res as { count?: number; new_url?: string }
      setReconfigureResult(`✓ Reconfigure sent to ${r.count || 0} agents → ${r.new_url || reconfigureUrl}`)
      setTimeout(() => { setShowReconfigureAll(false); setReconfigureResult('') }, 4000)
    } catch (e) {
      setReconfigureResult(`✗ ${(e as Error).message}`)
    }
  }

  const handleMouseDown = (e: React.MouseEvent, nodeId?: string) => {
    e.stopPropagation()
    if (nodeId) {
      const n = nodeById(nodeId)
      dragState.current = { type: 'node', id: nodeId, startX: e.clientX, startY: e.clientY, origX: n?.x, origY: n?.y }
    } else {
      dragState.current = { type: 'pan', startX: e.clientX, startY: e.clientY }
    }
  }

  const handleMouseMove = (e: React.MouseEvent) => {
    if (!dragState.current) return
    const ds = dragState.current
    // Screen pixels -> layout pixels. Both the user's zoom AND the automatic
    // fit scale sit between the two, so a drag over a shrunk canvas still moves
    // the node under the cursor by the same on-screen distance.
    const eff = zoom * fit
    const dx = (e.clientX - ds.startX) / eff
    const dy = (e.clientY - ds.startY) / eff
    if (ds.type === 'pan') {
      setPan(prev => ({ x: prev.x + (e.clientX - ds.startX), y: prev.y + (e.clientY - ds.startY) }))
      dragState.current = { ...ds, startX: e.clientX, startY: e.clientY }
    } else if (ds.type === 'node' && ds.id && ds.origX != null && ds.origY != null) {
      setNodeOverrides(prev => ({ ...prev, [ds.id!]: { x: ds.origX! + dx, y: ds.origY! + dy } }))
    }
  }

  const handleMouseUp = () => { dragState.current = null }

  const handleWheel = (e: React.WheelEvent) => {
    const delta = e.deltaY > 0 ? 0.9 : 1.1
    setZoom(z => Math.max(0.3, Math.min(3, z * delta)))
  }

  const containerStyle: React.CSSProperties = {
    position: fullscreen ? 'fixed' : 'relative',
    top: fullscreen ? 0 : 'auto',
    left: fullscreen ? 0 : 'auto',
    width: fullscreen ? '100vw' : '100%',
    // Fixed, never derived from the measurement: the measurement reads this
    // element's own height, so feeding it back would be a layout loop.
    height: fullscreen ? '100vh' : DEFAULT_HEIGHT,
    background: 'var(--bg-card)',
    border: '1px solid var(--border-glow)',
    borderRadius: 'var(--radius)',
    boxShadow: 'var(--dashboard-glow)',
    overflow: 'hidden',
    zIndex: fullscreen ? 9999 : 'auto',
    marginBottom: 16,
  }

  return (
    <div ref={containerRef} style={containerStyle}>
      <div style={{ position: 'absolute', top: 8, right: 8, zIndex: 10, display: 'flex', gap: 4 }}>
        <button className="btn btn-sm" onClick={() => setZoom(z => Math.max(0.3, z * 0.9))}>−</button>
        <span className="mono dim" style={{ fontSize: 11, lineHeight: '28px', padding: '0 4px' }}>{(zoom * 100).toFixed(0)}%</span>
        <button className="btn btn-sm" onClick={() => setZoom(z => Math.min(3, z * 1.1))}>+</button>
        <button className="btn btn-sm" onClick={() => { setZoom(1); setPan({ x: 0, y: 0 }); setNodeOverrides({}) }}>Reset</button>
        <button className="btn btn-sm" onClick={() => setFullscreen(f => !f)}>
          {fullscreen ? <Minimize2 size={14} /> : <Maximize2 size={14} />}
        </button>
      </div>

      {error && <div className="error-msg" style={{ margin: 8 }}>{error}</div>}

      {!data && !error && <div className="loading" style={{ padding: 20 }}>Loading topology…</div>}

      {data && (
        <svg
          width="100%"
          height="100%"
          onMouseDown={e => handleMouseDown(e)}
          onMouseMove={handleMouseMove}
          onMouseUp={handleMouseUp}
          onMouseLeave={handleMouseUp}
          onWheel={handleWheel}
          style={{ cursor: dragState.current?.type === 'pan' ? 'grabbing' : 'default' }}
        >
          <g transform={`translate(${width / 2 + pan.x},${height / 2 + pan.y}) scale(${scale})`}>
            {/* Hop rings — one dashed circle per depth, captioned with the hop
                count. These are what make "how far is this node" readable. */}
            {rings.map(ring => (
              <g key={`ring-${ring.depth}`}>
                <circle
                  cx={0} cy={0} r={ring.radius}
                  fill="none"
                  stroke="var(--border)"
                  strokeWidth={1}
                  strokeDasharray="2,6"
                />
                <text
                  x={Math.cos(ring.labelAngle) * ring.radius}
                  y={Math.sin(ring.labelAngle) * ring.radius}
                  textAnchor="middle"
                  fill="var(--text-dim)"
                  fontSize={SUB_FONT_SIZE}
                  style={{ fontFamily: 'var(--font-mono)' }}
                >
                  {ring.depth} hop{ring.depth === 1 ? '' : 's'}
                </text>
              </g>
            ))}
            {/* Edges */}
            {edges.map((edge, i) => {
              const from = nodeById(edge.from)
              const to = nodeById(edge.to)
              if (!from || !to) return null
              const edgeActive = to.active !== false && to.connected
              // P30-20: an uplink segment is drawn edge-to-edge on the node
              // silhouettes (server edge → upstream edge) so it reads as a link
              // between two shapes rather than a line through them. When
              // degraded it keeps drawing — dashed and grey, with the reason in
              // a <title> — because "down but named" is the promise; a
              // suppressed line would render the link as absent, which is the
              // defect P30-20 removes.
              const inset = edge.uplink ? 24 : 0
              const dx = to.x - from.x
              const dy = to.y - from.y
              const len = Math.hypot(dx, dy) || 1
              const ux = dx / len
              const uy = dy / len
              return (
                <line
                  key={i}
                  x1={from.x + ux * inset} y1={from.y + uy * inset}
                  x2={to.x - ux * inset} y2={to.y - uy * inset}
                  stroke={edgeActive ? 'var(--green)' : 'var(--text-dim)'}
                  strokeWidth={1.5}
                  strokeDasharray={edge.relayed || edge.degraded ? '6,4' : (edgeActive ? 'none' : '4,3')}
                  opacity={edgeActive ? 0.75 : 0.3}
                  style={{ filter: edgeActive ? 'var(--graph-edge-glow)' : 'none' }}
                  data-edge-type={edge.uplink ? 'uplink' : (edge.relayed ? 'relayed' : 'direct')}
                  data-edge-state={edge.uplink ? (edge.degraded ? 'down' : 'up') : undefined}
                >
                  {edge.uplink && (
                    <title>{`${edge.address || ''}${edge.degraded ? ` — down: ${edge.reason || 'no reason reported'}` : ' — up'}`}</title>
                  )}
                </line>
              )
            })}
            {/* Nodes */}
            {positionedNodes.map(n => (
              <NodeShape
                key={n.id}
                node={n}
                onClick={(e) => handleNodeClick(n, e)}
                onDragStart={e => handleMouseDown(e, n.id)}
              />
            ))}
          </g>
        </svg>
      )}

      {/* P41-06 — click-a-node action menu. Same --menu-* tokens as
          StyledSelect/ActionMenu; no native select anywhere in the graph. */}
      {nodeMenu && (() => {
        const nm = nodeMenu.node
        const display = clientDisplayName(nm)
        const isRoot = nm.id === data?.server.id
        const isServer = nm.type === 'server' || nm.server_role === true
        const isRelay = nm.type === 'relay'
        const isAgent = !isRoot && !isServer && !isRelay
        return (
          <MenuSurface x={nodeMenu.x} y={nodeMenu.y} onClose={closeNodeMenu} label={`${display} actions`}>
            <div className="graph-menu-title" title={nm.id}>
              <strong title={nm.id}>{display}</strong>
              <span className="graph-menu-kind">{isRoot ? 'this server' : (isServer ? 'server' : (isRelay ? 'relay' : 'client'))}</span>
            </div>
            {isRoot && (
              <button className="graph-menu-item" disabled={menuBusy} onClick={openReconfigureAll}>
                Reconfigure All Agents…
              </button>
            )}
            {!isRoot && isServer && (
              <>
                <button className="graph-menu-item" disabled={menuBusy} onClick={() => openNodeDetail(nm)}>
                  Open Server Window
                </button>
                <button className="graph-menu-item is-danger" disabled={menuBusy} onClick={() => handleRemoveNode(nm)}>
                  Remove Server
                </button>
              </>
            )}
            {isRelay && (
              <button className="graph-menu-item is-danger" disabled={menuBusy} onClick={() => handleRemoveNode(nm)}>
                Remove Relay
              </button>
            )}
            {isAgent && (
              <>
                <button className="graph-menu-item" disabled={menuBusy} onClick={() => openNodeDetail(nm)}>
                  Open Agent Detail
                </button>
                <button className="graph-menu-item" disabled={menuBusy} onClick={() => openReconfigureAgent(nm)}>
                  Reconfigure Agent…
                </button>
                <button className="graph-menu-item is-danger" disabled={menuBusy} onClick={() => handleRemoveNode(nm)}>
                  Remove Agent
                </button>
                <button className="graph-menu-item is-danger" disabled={menuBusy} onClick={() => setConfirmDecommission('')}>
                  Decommission Agent
                </button>
              </>
            )}
            {isAgent && confirmDecommission !== null && (
              <div className="graph-menu-confirm">
                <div className="graph-menu-hint">
                  Decommission revokes the agent identity, then deletes the row. Type&nbsp;
                  <span className="mono" title={nm.id}>{display}</span> to confirm.
                </div>
                <input
                  className="input"
                  aria-label="Decommission confirmation"
                  placeholder={display}
                  value={confirmDecommission}
                  onChange={e => setConfirmDecommission(e.target.value)}
                />
                <button
                  className="graph-menu-item is-danger"
                  disabled={menuBusy || (confirmDecommission !== display && confirmDecommission !== nm.id)}
                  onClick={() => handleDecommissionAgent(nm)}
                >
                  Confirm Decommission
                </button>
                <button className="graph-menu-item" disabled={menuBusy} onClick={() => setConfirmDecommission(null)}>
                  Cancel
                </button>
              </div>
            )}
            {menuResult && (
              <div role="status" className={`graph-menu-result${menuResult.ok ? '' : ' is-error'}`}>
                {menuResult.text}
              </div>
            )}
          </MenuSurface>
        )
      })()}

      {/* Agent edit dialog */}
      {selectedNode && (
        <div style={{
          position: 'absolute', top: '50%', left: '50%', transform: 'translate(-50%,-50%)',
          background: 'var(--menu-bg)', border: '1px solid var(--menu-border)', borderRadius: 'var(--radius)', padding: 20,
          minWidth: 360, zIndex: 20, boxShadow: 'var(--menu-shadow)',
        }}>
          <div style={{ display: 'flex', justifyContent: 'space-between', marginBottom: 12 }}>
            <strong style={{ color: 'var(--green)', fontFamily: 'var(--font-mono)' }}>{selectedNode.name}</strong>
            <button className="btn btn-sm" onClick={() => setSelectedNode(null)}><X size={14} /></button>
          </div>
          <div style={{ fontSize: 11, color: 'var(--text-dim)', marginBottom: 12, fontFamily: 'var(--font-mono)' }}>
            ID: {selectedNode.id} | {selectedNode.relayed ? 'Relayed' : 'Direct'} | {selectedNode.version || '—'}
          </div>
          <button className="btn btn-sm" style={{ width: '100%', marginBottom: 12 }}
            onClick={() => navigate(`/agents/${encodeURIComponent(selectedNode.id)}`)}>
            Open Agent Detail →
          </button>
          <div style={{ borderTop: '1px solid var(--border)', paddingTop: 12 }}>
            <div style={{ fontSize: 11, color: 'var(--text-dim)', marginBottom: 6 }}>RECONFIGURE SERVER</div>
            <input
              className="input" style={{ width: '100%', marginBottom: 6, fontSize: 12 }}
              placeholder="ws://new-server:80/ws"
              value={reconfigureUrl}
              onChange={e => setReconfigureUrl(e.target.value)}
            />
            <input
              className="input" style={{ width: '100%', marginBottom: 6, fontSize: 12 }}
              placeholder="Token (optional, keep existing if empty)"
              value={reconfigureToken}
              onChange={e => setReconfigureToken(e.target.value)}
            />
            <button className="btn btn-sm" style={{ width: '100%' }}
              disabled={!reconfigureUrl}
              onClick={handleReconfigureAgent}>
              <RefreshCw size={12} /> Reconnect Agent
            </button>
            {reconfigureResult && (
              <div style={{ fontSize: 11, marginTop: 6, fontFamily: 'var(--font-mono)', color: reconfigureResult.startsWith('✓') ? 'var(--green)' : 'var(--red)' }}>
                {reconfigureResult}
              </div>
            )}
          </div>
        </div>
      )}

      {/* Reconfigure all dialog (click server node) */}
      {showReconfigureAll && (
        <div style={{
          position: 'absolute', top: '50%', left: '50%', transform: 'translate(-50%,-50%)',
          background: 'var(--menu-bg)', border: '1px solid var(--menu-border)', borderRadius: 'var(--radius)', padding: 20,
          minWidth: 400, zIndex: 20, boxShadow: 'var(--menu-shadow)',
        }}>
          <div style={{ display: 'flex', justifyContent: 'space-between', marginBottom: 12 }}>
            <strong style={{ color: 'var(--green)', fontFamily: 'var(--font-mono)' }}>Reconfigure All Agents</strong>
            <button className="btn btn-sm" onClick={() => setShowReconfigureAll(false)}><X size={14} /></button>
          </div>
          <div style={{ fontSize: 11, color: 'var(--text-dim)', marginBottom: 12 }}>
            Broadcast new server address to all connected agents. They will save the new config and reconnect.
          </div>
          <input
            className="input" style={{ width: '100%', marginBottom: 6, fontSize: 12 }}
            placeholder="ws://new-server:80/ws"
            value={reconfigureUrl}
            onChange={e => setReconfigureUrl(e.target.value)}
          />
          <input
            className="input" style={{ width: '100%', marginBottom: 6, fontSize: 12 }}
            placeholder="Token (optional, keep existing if empty)"
            value={reconfigureToken}
            onChange={e => setReconfigureToken(e.target.value)}
          />
          <button className="btn btn-sm" style={{ width: '100%' }}
            disabled={!reconfigureUrl}
            onClick={handleReconfigureAll}>
            <RefreshCw size={12} /> Broadcast to All Agents
          </button>
          {reconfigureResult && (
            <div style={{ fontSize: 11, marginTop: 6, fontFamily: 'var(--font-mono)', color: reconfigureResult.startsWith('✓') ? 'var(--green)' : 'var(--red)' }}>
              {reconfigureResult}
            </div>
          )}
        </div>
      )}
    </div>
  )
}
