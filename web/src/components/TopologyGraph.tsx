import { useState, useEffect, useCallback, useRef, useMemo } from 'react'
import { useNavigate } from 'react-router-dom'
import { api } from '../api/client'
import { Maximize2, Minimize2, RefreshCw, X } from 'lucide-react'
import {
  computeLayout,
  type TopologyData,
  type TopologyNode,
  type PositionedNode,
  type LayoutRing,
} from './topologyLayout'

// Re-exported so existing consumers (Network.tsx) keep importing the payload
// types from the component. The layout itself lives in topologyLayout.ts.
export type { TopologyData, TopologyNode }

// margin kept clear of the canvas edge when fitting the rings to the viewport
const FIT_MARGIN = 24
// radial room reserved outside the outermost ring for its labels
const RING_LABEL_ROOM = 76
// panel height when not fullscreen (the canvas is measured, this is its box)
const DEFAULT_HEIGHT = 340

// --- Node shape renderers ---

function NodeShape({ node, onClick, onDragStart }: {
  node: PositionedNode
  onClick: () => void
  onDragStart: (e: React.MouseEvent) => void
}) {
  const active = node.active !== false && node.connected
  const color = active ? '#00ff41' : '#4a5a4a'
  const glow = active ? '0 0 8px rgba(0,255,65,0.6)' : 'none'
  const opacity = active ? 1 : 0.4
  const strokeDash = active ? 'none' : '4,3'
  const label = node.name || node.id
  const rawVer = node.version || ''
  const sub = rawVer ? (rawVer.startsWith('v') ? rawVer : `v${rawVer}`) : ''
  const statusLabel = active ? '' : 'INACTIVE'
  // Labels sit on the outside of the ring, at the node's own angle, so they
  // never cross the edge that arrives from the centre. Dragging a node moves
  // its label with it — the offsets are relative to (x, y), not absolute.
  const lx = node.x + node.labelDx
  const ly = node.y + node.labelDy
  const anchor = node.labelAnchor

  if (node.type === 'server') {
    // Hexagon
    const s = 28
    const pts = [
      [node.x, node.y - s],
      [node.x + s * 0.866, node.y - s * 0.5],
      [node.x + s * 0.866, node.y + s * 0.5],
      [node.x, node.y + s],
      [node.x - s * 0.866, node.y + s * 0.5],
      [node.x - s * 0.866, node.y - s * 0.5],
    ].map(p => p.join(',')).join(' ')
    return (
      <g style={{ cursor: 'pointer', opacity }} onClick={onClick} onMouseDown={onDragStart}>
        <polygon points={pts} fill="rgba(0,255,65,0.08)" stroke={color} strokeWidth={2} strokeDasharray={strokeDash}
          style={{ filter: `drop-shadow(${glow})` }} />
        <text x={node.x} y={node.y + 48} textAnchor="middle" fill={color} fontSize={11} fontFamily="monospace">{label}</text>
        {sub && <text x={node.x} y={node.y + 62} textAnchor="middle" fill="#5a7a5a" fontSize={9} fontFamily="monospace">{sub}</text>}
        {statusLabel && <text x={node.x} y={node.y + 76} textAnchor="middle" fill="#ff4444" fontSize={8} fontFamily="monospace">{statusLabel}</text>}
      </g>
    )
  }

  if (node.type === 'relay') {
    // Square
    const s = 24
    return (
      <g style={{ cursor: 'pointer', opacity }} onClick={onClick} onMouseDown={onDragStart}>
        <rect x={node.x - s} y={node.y - s} width={s * 2} height={s * 2} rx={4}
          fill="rgba(0,255,65,0.08)" stroke={color} strokeWidth={2} strokeDasharray={strokeDash}
          style={{ filter: `drop-shadow(${glow})` }} />
        <text x={lx} y={ly} textAnchor={anchor} fill={color} fontSize={11} fontFamily="monospace">{label}</text>
        {sub && <text x={lx} y={ly + 14} textAnchor={anchor} fill="#5a7a5a" fontSize={9} fontFamily="monospace">{sub}</text>}
        {statusLabel && <text x={lx} y={ly + 28} textAnchor={anchor} fill="#ff4444" fontSize={8} fontFamily="monospace">{statusLabel}</text>}
      </g>
    )
  }

  // Agent = circle
  const r = 22
  return (
    <g style={{ cursor: 'pointer', opacity }} onClick={onClick} onMouseDown={onDragStart}>
      <circle cx={node.x} cy={node.y} r={r} fill="rgba(0,255,65,0.08)" stroke={color} strokeWidth={2} strokeDasharray={strokeDash}
        style={{ filter: `drop-shadow(${glow})` }} />
      <text x={lx} y={ly} textAnchor={anchor} fill={color} fontSize={11} fontFamily="monospace">{label}</text>
      {sub && <text x={lx} y={ly + 14} textAnchor={anchor} fill="#5a7a5a" fontSize={9} fontFamily="monospace">{sub}</text>}
      {statusLabel && <text x={lx} y={ly + 28} textAnchor={anchor} fill="#ff4444" fontSize={8} fontFamily="monospace">{statusLabel}</text>}
    </g>
  )
}

// --- Main component ---

export function TopologyGraph({ data: externalData }: {
  // Optional pre-fetched topology. When given, the component stops its own
  // polling and renders the caller's data instead — existing consumers that
  // pass nothing keep the default self-fetch behaviour.
  data?: TopologyData | null
} = {}) {
  const navigate = useNavigate()
  const [data, setData] = useState<TopologyData | null>(null)
  const [error, setError] = useState('')
  const [fullscreen, setFullscreen] = useState(false)
  const [zoom, setZoom] = useState(1)
  const [pan, setPan] = useState({ x: 0, y: 0 })
  const containerRef = useRef<HTMLDivElement>(null)
  const dragState = useRef<{ type: 'pan' | 'node'; id?: string; startX: number; startY: number; origX?: number; origY?: number } | null>(null)
  const [nodeOverrides, setNodeOverrides] = useState<Record<string, { x: number; y: number }>>({})
  const [selectedNode, setSelectedNode] = useState<TopologyNode | null>(null)
  const [reconfigureUrl, setReconfigureUrl] = useState('')
  const [reconfigureToken, setReconfigureToken] = useState('')
  const [reconfigureResult, setReconfigureResult] = useState('')
  const [showReconfigureAll, setShowReconfigureAll] = useState(false)

  const fetchTopology = useCallback(async () => {
    try {
      const raw = await api.getTopology() as { nodes: any[]; edges: any[] }
      // Transform API response to component-expected format
      const serverNode = raw.nodes.find(n => n.type === 'server')
      const agentNodes = raw.nodes.filter(n => n.type === 'agent')
      const relayNodes = raw.nodes.filter(n => n.type === 'relay')

      // Build parent map from edges
      // API emits parent→child edges ({from: server, to: agent}); map child → parent
      const parentMap: Record<string, string> = {}
      for (const e of raw.edges || []) {
        parentMap[e.to] = e.from
      }

      const transform = (n: any): TopologyNode => ({
        id: n.id,
        name: n.name,
        version: n.version,
        type: n.type,
        connected: n.active !== false,
        active: n.active !== false,
        parent: parentMap[n.id],
        relayed: n.relayed || n.id.startsWith('relay/'),
      })

      const transformed: TopologyData = {
        server: serverNode ? { id: serverNode.id, name: serverNode.name, version: serverNode.version, connected: true, active: true } : { id: 'server', name: 'server', connected: true, active: true },
        agents: agentNodes.map(transform),
        relays: relayNodes.map(transform),
      }
      setData(transformed)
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
  const [size, setSize] = useState({ w: 900, h: fullscreen ? 600 : 340 })
  useEffect(() => {
    const el = containerRef.current
    if (!el) return
    const measure = () => setSize({ w: el.clientWidth || 900, h: el.clientHeight || 340 })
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
    if (!layout || !layout.outerRadius) return 1
    const extent = 2 * (layout.outerRadius + RING_LABEL_ROOM)
    const raw = Math.min((width - 2 * FIT_MARGIN) / extent, (height - 2 * FIT_MARGIN) / extent)
    return Math.max(0.25, Math.min(1.4, raw))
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

  const handleNodeClick = (id: string) => {
    if (id === data?.server.id) {
      // Server node clicked — open reconfigure-all dialog
      setShowReconfigureAll(true)
      setReconfigureUrl('')
      setReconfigureResult('')
      return
    }
    // Agent/relay node clicked — open edit dialog
    const node = [...(data?.agents || []), ...(data?.relays || [])].find(n => n.id === id)
    if (node) {
      setSelectedNode(node)
      setReconfigureUrl('')
      setReconfigureResult('')
    }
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
    background: '#0a0f0a',
    border: '1px solid var(--border-glow)',
    borderRadius: 4,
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
                  stroke="#1a2a1a"
                  strokeWidth={1}
                  strokeDasharray="2,6"
                />
                <text
                  x={Math.cos(ring.labelAngle) * ring.radius}
                  y={Math.sin(ring.labelAngle) * ring.radius}
                  textAnchor="middle"
                  fill="#3a4a3a"
                  fontSize={9}
                  fontFamily="monospace"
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
              return (
                <line
                  key={i}
                  x1={from.x} y1={from.y} x2={to.x} y2={to.y}
                  stroke={edgeActive ? '#00ff41' : '#4a5a4a'}
                  strokeWidth={1.5}
                  strokeDasharray={edge.relayed ? '6,4' : (edgeActive ? 'none' : '4,3')}
                  opacity={edgeActive ? 0.6 : 0.3}
                />
              )
            })}
            {/* Nodes */}
            {positionedNodes.map(n => (
              <NodeShape
                key={n.id}
                node={n}
                onClick={() => handleNodeClick(n.id)}
                onDragStart={e => handleMouseDown(e, n.id)}
              />
            ))}
          </g>
        </svg>
      )}

      {/* Agent edit dialog */}
      {selectedNode && (
        <div style={{
          position: 'absolute', top: '50%', left: '50%', transform: 'translate(-50%,-50%)',
          background: '#0d130d', border: '1px solid #00ff41', borderRadius: 6, padding: 20,
          minWidth: 360, zIndex: 20, boxShadow: '0 0 20px rgba(0,255,65,0.15)',
        }}>
          <div style={{ display: 'flex', justifyContent: 'space-between', marginBottom: 12 }}>
            <strong style={{ color: '#00ff41', fontFamily: 'monospace' }}>{selectedNode.name}</strong>
            <button className="btn btn-sm" onClick={() => setSelectedNode(null)}><X size={14} /></button>
          </div>
          <div style={{ fontSize: 11, color: '#5a7a5a', marginBottom: 12, fontFamily: 'monospace' }}>
            ID: {selectedNode.id} | {selectedNode.relayed ? 'Relayed' : 'Direct'} | {selectedNode.version || '—'}
          </div>
          <button className="btn btn-sm" style={{ width: '100%', marginBottom: 12 }}
            onClick={() => navigate(`/agents/${selectedNode.id}`)}>
            Open Agent Detail →
          </button>
          <div style={{ borderTop: '1px solid #1a2a1a', paddingTop: 12 }}>
            <div style={{ fontSize: 11, color: '#5a7a5a', marginBottom: 6 }}>RECONFIGURE SERVER</div>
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
              <div style={{ fontSize: 11, marginTop: 6, fontFamily: 'monospace', color: reconfigureResult.startsWith('✓') ? '#00ff41' : '#ff4444' }}>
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
          background: '#0d130d', border: '1px solid #00ff41', borderRadius: 6, padding: 20,
          minWidth: 400, zIndex: 20, boxShadow: '0 0 20px rgba(0,255,65,0.15)',
        }}>
          <div style={{ display: 'flex', justifyContent: 'space-between', marginBottom: 12 }}>
            <strong style={{ color: '#00ff41', fontFamily: 'monospace' }}>Reconfigure All Agents</strong>
            <button className="btn btn-sm" onClick={() => setShowReconfigureAll(false)}><X size={14} /></button>
          </div>
          <div style={{ fontSize: 11, color: '#5a7a5a', marginBottom: 12 }}>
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
            <div style={{ fontSize: 11, marginTop: 6, fontFamily: 'monospace', color: reconfigureResult.startsWith('✓') ? '#00ff41' : '#ff4444' }}>
              {reconfigureResult}
            </div>
          )}
        </div>
      )}
    </div>
  )
}