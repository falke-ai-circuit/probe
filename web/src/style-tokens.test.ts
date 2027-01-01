// P36-06 — one interaction token set for every hover / dropdown / menu state.
//
// Cells:
//   T1 the interaction tokens exist in :root of src/index.css
//   T2 no :hover / menu / dropdown / select / option rule in index.css carries a
//      raw colour literal (hex or rgba/rgb) — it must use var(--…)
//   T3 no <select> element in src/**/*.tsx carries an inline colour literal
//   T4 no <select> carries the divergent `toolbar-input` / `form-group` / `input`
//      class (the three that styled dropdowns differently per page)
import { describe, it, expect } from 'vitest'
import { readFileSync, readdirSync, statSync } from 'node:fs'
import { join, resolve } from 'node:path'

const SRC = resolve(__dirname)
const css = readFileSync(join(SRC, 'index.css'), 'utf8')

const REQUIRED_TOKENS = [
  '--hover-bg',
  '--hover-bg-strong',
  '--hover-shadow',
  '--danger-hover-bg',
  '--menu-bg',
  '--menu-border',
  '--menu-shadow',
  '--menu-item-hover-bg',
  '--menu-item-hover-fg',
  '--field-bg',
  '--field-fg',
  '--field-border',
  '--option-bg',
  '--option-fg',
]

const COLOUR_LITERAL = /#[0-9a-fA-F]{3,8}\b|rgba?\s*\(/

function walk(dir: string, out: string[] = []): string[] {
  for (const name of readdirSync(dir)) {
    const p = join(dir, name)
    if (statSync(p).isDirectory()) walk(p, out)
    else if (p.endsWith('.tsx')) out.push(p)
  }
  return out
}

// cssRuleBlocks returns {selector, body} for every flat rule in index.css.
function cssRuleBlocks(text: string): { selector: string; body: string }[] {
  const stripped = text.replace(/\/\*[\s\S]*?\*\//g, '')
  const out: { selector: string; body: string }[] = []
  const re = /([^{}]+)\{([^{}]*)\}/g
  let m: RegExpExecArray | null
  while ((m = re.exec(stripped)) !== null) {
    out.push({ selector: m[1].trim(), body: m[2] })
  }
  return out
}

describe('P36-06 interaction tokens', () => {
  it('T1 defines the hover/dropdown/menu token set in :root', () => {
    const root = css.slice(css.indexOf(':root'), css.indexOf('}', css.indexOf(':root')))
    for (const t of REQUIRED_TOKENS) {
      expect(root, `missing token ${t}`).toContain(t + ':')
    }
  })

  it('T2 no hover/menu/dropdown/select rule uses a raw colour literal', () => {
    const stateRe = /:hover|\bmenu\b|dropdown|(^|[\s,>])select\b|\boption\b|kebab/i
    const offenders = cssRuleBlocks(css)
      .filter(({ selector }) => stateRe.test(selector))
      .filter(({ body }) => COLOUR_LITERAL.test(body))
      .map(({ selector }) => selector)
    expect(offenders, 'raw colour literal in state rule: ' + offenders.join(' | ')).toEqual([])
  })

  it('T3 no <select> element carries an inline colour literal', () => {
    const files = walk(SRC)
    const offenders: string[] = []
    for (const f of files) {
      const text = readFileSync(f, 'utf8')
      const re = /<select[\s\S]*?>/g
      let m: RegExpExecArray | null
      while ((m = re.exec(text)) !== null) {
        if (COLOUR_LITERAL.test(m[0])) offenders.push(`${f.replace(SRC + '/', '')}: ${m[0].slice(0, 120)}`)
      }
    }
    expect(offenders, offenders.join('\n')).toEqual([])
  })

  it('T4 no <select> uses a divergent per-page class', () => {
    const files = walk(SRC)
    const offenders: string[] = []
    for (const f of files) {
      const text = readFileSync(f, 'utf8')
      const re = /<select[\s\S]*?>/g
      let m: RegExpExecArray | null
      while ((m = re.exec(text)) !== null) {
        if (/className="(toolbar-input|form-group|input)"/.test(m[0])) {
          offenders.push(`${f.replace(SRC + '/', '')}: ${m[0].slice(0, 120)}`)
        }
      }
    }
    expect(offenders, offenders.join('\n')).toEqual([])
  })

  // P36-15 — the always-rendered <button class="sidebar-toggle"> (Sidebar.tsx)
  // had NO base rule outside the max-width media query, so on desktop it
  // computed UA-native chrome (background rgb(239,239,239), 26px wide white
  // strip at x=0). T5 pins a tokenised base rule + a desktop hide rule.
  it('T5 P36-15 .sidebar-toggle has a tokenised base rule and is hidden on desktop', () => {
    const text = css.replace(/\/\*[\s\S]*?\*\//g, '')
    // mediaBlocks: every @media query with its (one-level) body.
    const media: { query: string; body: string }[] = []
    const re = /@media\s*([^{]*)\{/g
    let m: RegExpExecArray | null
    while ((m = re.exec(text)) !== null) {
      let depth = 1
      let j = re.lastIndex
      while (j < text.length && depth > 0) {
        if (text[j] === '{') depth++
        else if (text[j] === '}') depth--
        j++
      }
      media.push({ query: m[1].trim(), body: text.slice(re.lastIndex, j - 1) })
      re.lastIndex = j
    }
    // Base rules = the css with every @media block cut out.
    let base = ''
    let cur = 0
    for (const mm of media) {
      const at = text.indexOf('@media' + (mm.query ? '' : ''), cur)
      // locate this block's start by its query text
      const starts = text.indexOf(mm.query, cur)
      base += text.slice(cur, starts)
      const open = text.indexOf('{', starts)
      let depth = 1
      let j = open + 1
      while (j < text.length && depth > 0) {
        if (text[j] === '{') depth++
        else if (text[j] === '}') depth--
        j++
      }
      cur = j
      void at
    }
    base += text.slice(cur)

    const baseRules = cssRuleBlocks(base).filter(({ selector }) => /(^|[\s,])\.sidebar-toggle\b/.test(selector))
    expect(baseRules.length, 'no base .sidebar-toggle rule outside @media').toBeGreaterThan(0)
    const body = baseRules[0].body
    expect(body, 'base rule must use the interaction tokens').toContain('var(--bg-card)')
    expect(body).toContain('var(--green)')
    expect(COLOUR_LITERAL.test(body), 'base .sidebar-toggle rule carries a raw colour literal: ' + body).toBe(false)

    const desktop = media.find(({ query, body }) => /min-width:\s*769px/.test(query) && /\.sidebar-toggle\b/.test(body))
    expect(desktop, 'no desktop hide rule for .sidebar-toggle (@media min-width: 769px)').toBeDefined()
    expect(desktop!.body.replace(/\s+/g, ' '), 'desktop rule must hide the toggle').toContain('display: none')

    const mobile = media.find(({ query, body }) => /max-width:\s*768px/.test(query) && /\.sidebar-toggle\b/.test(body))
    if (mobile) {
      expect(mobile.body, 'mobile .sidebar-toggle must stay visible').not.toContain('display: none')
    } else {
      // no mobile override: the base rule's display is what mobile gets
      expect(body, 'base .sidebar-toggle must stay visible (display: flex) for mobile').toContain('display: flex')
    }
  })
})
