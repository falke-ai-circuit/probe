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
    const root = css.slice(css.indexOf(':root'), css.indexOf('}'))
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
})
