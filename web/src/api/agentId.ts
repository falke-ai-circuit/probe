import { useLocation } from 'react-router-dom'

// P41-02: one source for the agent id in the detail route. Relayed agents
// have ids like `relay/<link>/<name>`, which arrive either percent-encoded
// (`/agents/relay%2F...`) or as raw segments (`/agents/relay/...`). Both
// spellings must identify the same agent; decode the raw remainder exactly
// once so a `%` in a name is not decoded twice.
export function useAgentId(): string | undefined {
  const { pathname } = useLocation()
  const m = /^\/agents\/(.+)$/.exec(pathname)
  if (!m) return undefined
  try { return decodeURIComponent(m[1]) } catch { return m[1] }
}
