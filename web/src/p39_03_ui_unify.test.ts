// P39-03 — UI unification contract: one font stack, one colour token block,
// zero native select usages, one custom dropdown component, one highlight family.
import { describe, it, expect } from 'vitest'
import { readFileSync, readdirSync, statSync } from 'node:fs'
import { join, resolve } from 'node:path'

const SRC = resolve(__dirname)
const css = readFileSync(join(SRC, 'index.css'), 'utf8')
const rootBlock = css.slice(css.indexOf(':root'), css.indexOf('}', css.indexOf(':root')) + 1)

function walk(dir: string, out: string[] = []): string[] {
  for (const name of readdirSync(dir)) {
    const p = join(dir, name)
    if (statSync(p).isDirectory()) walk(p, out)
    else if (p.endsWith('.tsx') || (p.endsWith('.ts') && !p.includes('.test.'))) out.push(p)
  }
  return out
}

describe('P39-03 UI unification', () => {
  it('U1 one font stack: self-hosted Terminus across UI, mono and display, no competing literal', () => {
    expect(rootBlock).toContain('--font-sans: var(--font-ui)')
    expect(rootBlock).toContain("--font-ui: 'Terminus', ui-monospace, 'Cascadia Mono', 'Consolas', monospace")
    expect(rootBlock).toContain("--font-mono: 'Terminus', ui-monospace, 'Cascadia Mono', 'Consolas', monospace")
    expect(rootBlock).toContain('--font-display: var(--font-ui)')
    const afterRoot = css.slice(css.indexOf('}', css.indexOf(':root')) + 1)
    const fontDecls = [...afterRoot.matchAll(/font-family\s*:([^;}]*)/g)].map(m => m[1].trim())
    const literalFonts = fontDecls.filter(v => !/^(var\(--font-(sans|mono|ui|display)\)|inherit)$/.test(v))
    expect(literalFonts, 'literal font-family outside the token block: ' + literalFonts.join(' | ')).toEqual([])
  })

  it('U2 colour tokens are the only raw palette in CSS; components consume tokens', () => {
    const afterRoot = css.slice(css.indexOf('}', css.indexOf(':root')) + 1)
    expect(afterRoot.match(/#[0-9a-fA-F]{3,8}\b|rgba?\s*\(/g) || []).toEqual([])
    for (const token of ['--accent', '--success', '--warning', '--danger', '--focus-ring', '--selection-bg']) {
      expect(rootBlock).toContain(token + ':')
    }
  })

  it('U3 no native select remains; one StyledSelect component is imported by all call sites', () => {
    const files = walk(SRC)
    const native: string[] = []
    let users = 0
    for (const f of files) {
      const text = readFileSync(f, 'utf8')
      if (/<select[\s>]/.test(text) || /<\/select>/.test(text)) native.push(f.replace(SRC + '/', ''))
      if (text.includes("StyledSelect as Select") && !f.endsWith('StyledSelect.tsx')) users++
    }
    expect(native, 'native select still present: ' + native.join(', ')).toEqual([])
    expect(users).toBeGreaterThanOrEqual(8)
  }, 30000)

  it('U4 unified focus / hover / selection highlight rules use tokens', () => {
    expect(css).toContain('::selection { background: var(--selection-bg); color: var(--selection-fg); }')
    expect(css).toContain(':where(a, button, input, textarea, summary, [tabindex], [role="option"], [role="menuitem"]):focus-visible')
    expect(css).toContain('.p39-select-option.is-active, .p39-select-option:hover')
  })
})
