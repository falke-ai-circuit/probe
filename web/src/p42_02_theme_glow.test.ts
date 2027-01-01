// P42-02 — operator-grade theme + dashboard glow contract.
//
// Owner 2026-12-31: 'theme is too cartoonish also and we lost glows on dashboard'.
// P39-03 imported ANCHOR M13-01 (6px radii, Inter, bright navy surfaces) and
// rewrote the glow tokens to a dim accent-alpha shadow. P42-02 fixed the radii,
// hover tokens and dashboard glows; P42-03 superseded its MANTLE-derived web
// fonts with the self-hosted Terminus face. Glows stay PROBE's green tokens.
import { describe, it, expect } from 'vitest'
import { readFileSync } from 'node:fs'
import { join, resolve } from 'node:path'

const SRC = resolve(__dirname)
const css = readFileSync(join(SRC, 'index.css'), 'utf8')
const rootBlock = css.slice(css.indexOf(':root'), css.indexOf('}', css.indexOf(':root')) + 1)
const afterRoot = css.slice(css.indexOf('}', css.indexOf(':root')) + 1)
const dashboard = readFileSync(join(SRC, 'pages', 'Dashboard.tsx'), 'utf8')
const graph = readFileSync(join(SRC, 'components', 'TopologyGraph.tsx'), 'utf8')

const COLOUR_LITERAL = /#[0-9a-fA-F]{3,8}\b|rgba?\s*\(/

function ruleBlock(selectorStart: string, text = css): string {
  const at = text.indexOf(selectorStart)
  if (at < 0) return ''
  const open = text.indexOf('{', at)
  const close = text.indexOf('}', open)
  return text.slice(open + 1, close)
}

describe('P42-02 operator theme + dashboard glow', () => {
  it('T1 tight radii and calmer interaction tokens are the single source', () => {
    expect(rootBlock).toContain('--radius: 3px;')
    expect(rootBlock).toContain('--transition: 140ms ease-out;')
    expect(rootBlock).toContain('--hover-bg: var(--accent-a06);')
    expect(rootBlock).toContain('--hover-bg-strong: var(--accent-a10);')
    expect(rootBlock).toContain('--hover-shadow: 0 0 0 1px var(--accent-a10), 0 0 10px var(--accent-a06);')
    expect(rootBlock).toContain('--focus-ring: 0 0 0 1px var(--accent-a50), 0 0 8px var(--accent-a20);')
  })

  it('T2 self-hosted Terminus type stack across UI, mono and display (P42-03 supersedes MANTLE fonts)', () => {
    const beforeRoot = css.slice(0, css.indexOf(':root'))
    expect(beforeRoot).toContain('@font-face')
    expect(beforeRoot).toContain("font-family: 'Terminus'")
    expect(beforeRoot).toContain("url('/fonts/Terminus.woff2') format('woff2')")
    expect(beforeRoot).toContain("url('/fonts/Terminus.ttf') format('truetype')")
    expect(beforeRoot).not.toContain('fonts.googleapis')
    expect(css).not.toContain('@import')
    expect(rootBlock).toContain("--font-mono: 'Terminus', ui-monospace, 'Cascadia Mono', 'Consolas', monospace;")
    expect(rootBlock).toContain("--font-ui: 'Terminus', ui-monospace, 'Cascadia Mono', 'Consolas', monospace;")
    expect(rootBlock).toContain('--font-display: var(--font-ui);')
    expect(rootBlock).toContain('--font-sans: var(--font-ui);')
    expect(rootBlock).not.toMatch(/JetBrains|Orbitron|Share Tech|'Inter'/)
  })

  it('T3 glow tokens live in :root and consume the green accent ramp', () => {
    for (const token of ['--green-glow', '--green-glow-strong', '--green-glow-dim',
      '--dashboard-glow', '--dashboard-glow-strong', '--graph-node-glow', '--graph-edge-glow']) {
      expect(rootBlock, `missing ${token}`).toContain(token + ':')
    }
    expect(rootBlock).toMatch(/--green-glow:\s*[^;]*var\(--accent-a60\)[^;]*var\(--accent-a30\)/)
    expect(rootBlock).toMatch(/--dashboard-glow:\s*[^;]*var\(--accent-a25\)[^;]*var\(--accent-a12\)/)
    expect(rootBlock).toMatch(/--dashboard-glow-strong:\s*[^;]*var\(--accent-a40\)[^;]*var\(--accent-a20\)/)
    expect(rootBlock).toContain('--graph-node-glow: drop-shadow(0 0 4px var(--accent-a60)) drop-shadow(0 0 14px var(--accent-a30));')
    expect(rootBlock).toContain('--graph-edge-glow: drop-shadow(0 0 3px var(--accent-a40));')
  })

  it('T4 dashboard cards carry the restored glow, token-only', () => {
    expect(dashboard).toContain('className="dashboard-page"')
    const stat = ruleBlock('.dashboard-page .stat-card {')
    expect(stat).toContain('box-shadow: var(--dashboard-glow)')
    expect(stat).toContain('border-color: var(--border-glow)')
    expect(stat).toContain('linear-gradient(180deg, var(--bg-card) 0%, var(--bg-deep) 100%)')
    expect(COLOUR_LITERAL.test(stat)).toBe(false)
    const statHover = ruleBlock('.dashboard-page .stat-card:hover {')
    expect(statHover).toContain('box-shadow: var(--dashboard-glow-strong)')
    expect(statHover).toContain('border-color: var(--accent-a60)')
    const card = ruleBlock('.dashboard-page .card {')
    expect(card).toContain('box-shadow: var(--dashboard-glow)')
    expect(card).toContain('border-color: var(--border-glow)')
    expect(COLOUR_LITERAL.test(card)).toBe(false)
    const cardHover = ruleBlock('.dashboard-page .card:hover {')
    expect(cardHover).toContain('box-shadow: var(--dashboard-glow-strong)')
    expect(ruleBlock('.dashboard-page .stat-card::before {')).toContain('box-shadow: var(--green-glow)')
  })

  it('T5 graph panel, active nodes and edges glow through the token set', () => {
    expect(graph).toContain("const glow = active ? 'var(--graph-node-glow)' : 'none'")
    expect(graph).toContain('boxShadow: \'var(--dashboard-glow)\'')
    expect(graph).toContain("style={{ filter: edgeActive ? 'var(--graph-edge-glow)' : 'none' }}")
    expect(graph).toContain('style={{ filter: glow }}')
    expect(graph).toContain('borderRadius: \'var(--radius)\'')
    expect(graph).not.toContain('drop-shadow(${glow})')
    expect(afterRoot).not.toMatch(/#[0-9a-fA-F]{3,8}\b|rgba?\s*\(/)
  })
})
