import { describe, expect, it } from 'vitest'
import { readFileSync, statSync } from 'node:fs'
import { resolve } from 'node:path'

const WEB = resolve(__dirname, '..')
const PUBLIC = resolve(WEB, 'public')
const DIST = resolve(WEB, 'dist')
const ASSETS = [
  'favicon.svg',
  'favicon.ico',
  'favicon-16x16.png',
  'favicon-32x32.png',
  'favicon-48x48.png',
  'apple-touch-icon.png',
]

// P41-10: PROBE has its own cyan-P favicon set. The raster files are copied into
// web/dist at build time; the built index must link every one of them.
describe('P41-10 — PROBE favicon set', () => {
  it('ships all six PROBE assets in web/public and web/dist', () => {
    for (const asset of ASSETS) {
      for (const dir of [PUBLIC, DIST]) {
        expect(statSync(resolve(dir, asset)).size, `${dir}/${asset}`).toBeGreaterThan(0)
      }
    }
  })

  it('links every PROBE favicon from the source and built index', () => {
    const html = readFileSync(resolve(WEB, 'index.html'), 'utf8')
    const dist = readFileSync(resolve(DIST, 'index.html'), 'utf8')
    for (const asset of ASSETS) {
      expect(html, `source index missing ${asset}`).toContain(`/${asset}`)
      expect(dist, `built index missing ${asset}`).toContain(`/${asset}`)
    }
    expect(html).not.toContain('ANCHOR')
    expect(dist).not.toContain('ANCHOR')
  })

  it('is a PROBE mark, not ANCHOR, and carries no ANCHOR aria-label', () => {
    const svg = readFileSync(resolve(PUBLIC, 'favicon.svg'), 'utf8')
    expect(svg).toContain('aria-label="PROBE"')
    expect(svg).not.toContain('ANCHOR')
    expect(svg).not.toContain('anchor')
    expect(svg).toContain('url(#probe-mark)')
  })
})
