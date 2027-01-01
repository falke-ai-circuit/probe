// P42-03 — UI font contract: self-hosted computer-system face (Terminus).
//
// Owner 2026-12-31: 'we font is shitty i think we used something more computer
// system like terminus or something sexy as that'. P42-02 had put the
// MANTLE-derived JetBrains Mono/Orbitron web fonts in place; P42-03 supersedes
// that type choice with Terminus served from web/public/fonts (no CDN).
import { describe, it, expect } from 'vitest'
import { existsSync, readFileSync, statSync } from 'node:fs'
import { join, resolve } from 'node:path'

const SRC = resolve(__dirname)
const WEB = resolve(SRC, '..')
const css = readFileSync(join(SRC, 'index.css'), 'utf8')
const html = readFileSync(join(WEB, 'index.html'), 'utf8')
const rootBlock = css.slice(css.indexOf(':root'), css.indexOf('}', css.indexOf(':root')) + 1)
const beforeRoot = css.slice(0, css.indexOf(':root'))
const fontsDir = join(WEB, 'public', 'fonts')

describe('P42-03 Terminus self-hosted UI font', () => {
  it('T1 the woff2 + ttf face files are checked into web/public/fonts', () => {
    const woff2 = join(fontsDir, 'Terminus.woff2')
    const ttf = join(fontsDir, 'Terminus.ttf')
    expect(existsSync(woff2), 'missing ' + woff2).toBe(true)
    expect(existsSync(ttf), 'missing ' + ttf).toBe(true)
    expect(statSync(woff2).size).toBeGreaterThan(10000)
    expect(statSync(ttf).size).toBeGreaterThan(50000)
    expect(readFileSync(woff2).subarray(0, 4).toString('ascii')).toBe('wOF2')
    expect(readFileSync(ttf).subarray(0, 4).toString('hex')).toBe('00010000')
    const lic = join(fontsDir, 'Terminus.LICENSE.txt')
    expect(existsSync(lic), 'missing font licence').toBe(true)
    expect(readFileSync(lic, 'utf8')).toContain('GNU General Public License')
  })

  it('T2 @font-face loads Terminus locally; no Google Fonts or CDN @import remains', () => {
    expect(beforeRoot).toContain('@font-face')
    expect(beforeRoot).toContain("font-family: 'Terminus';")
    expect(beforeRoot).toContain("url('/fonts/Terminus.woff2') format('woff2')")
    expect(beforeRoot).toContain("url('/fonts/Terminus.ttf') format('truetype')")
    expect(beforeRoot).toContain('font-display: swap;')
    expect(css).not.toContain('@import')
    expect(css).not.toContain('fonts.googleapis')
    expect(css).not.toContain('fonts.gstatic')
    expect(css).not.toMatch(/JetBrains|Orbitron|Share Tech|'Inter'|family=Inter/)
    expect(html).not.toContain('fonts.googleapis')
    expect(html).not.toContain('fonts.gstatic')
    expect(html).not.toContain('@import')
  })

  it('T3 one Terminus token stack drives UI, mono and display; code/kbd keep mono', () => {
    expect(rootBlock).toContain("--font-mono: 'Terminus', ui-monospace, 'Cascadia Mono', 'Consolas', monospace;")
    expect(rootBlock).toContain("--font-ui: 'Terminus', ui-monospace, 'Cascadia Mono', 'Consolas', monospace;")
    expect(rootBlock).toContain('--font-sans: var(--font-ui);')
    expect(rootBlock).toContain('--font-display: var(--font-ui);')
    expect(css).toContain('body {\n  font-family: var(--font-ui);')
    const monoRule = css.slice(css.indexOf('code, pre, kbd, samp'))
    expect(monoRule.slice(0, monoRule.indexOf('}'))).toContain('font-family: var(--font-mono);')
    expect(rootBlock).not.toMatch(/JetBrains|Orbitron|Share Tech|'Inter'/)
  })
})
