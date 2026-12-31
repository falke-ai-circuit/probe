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

// P42-01: PROBE's favicon is the owner-supplied glowing green broken-ring mark
// (replacing the P41-10 cyan P). Raster files are copied into web/dist at build
// time and the built index must link every one of them.
describe('P42-01 — PROBE favicon set', () => {
  it('ships all six PROBE assets byte-identical in web/public and web/dist', () => {
    for (const asset of ASSETS) {
      for (const dir of [PUBLIC, DIST]) {
        expect(statSync(resolve(dir, asset)).size, `${dir}/${asset}`).toBeGreaterThan(0)
      }
      const pub = readFileSync(resolve(PUBLIC, asset))
      const dist = readFileSync(resolve(DIST, asset))
      expect(Buffer.compare(pub, dist), `${asset} public != dist`).toBe(0)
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

  it('is the transparent green glowing broken-ring mark, not a tile or cyan P', () => {
    const svg = readFileSync(resolve(PUBLIC, 'favicon.svg'), 'utf8')
    expect(svg).toContain('aria-label="PROBE"')
    expect(svg).not.toContain('ANCHOR')
    expect(svg).not.toContain('anchor')
    expect(svg).toContain('id="probe-glow"')
    expect(svg).toContain('stroke="#2dff70"')
    expect(svg).not.toContain('#9dff84')
    expect(svg).not.toContain('probe-tile')
    expect(svg).not.toContain('radialGradient')
    expect(svg).not.toContain('<rect')
    expect(svg).not.toContain('fill="url(')
    expect(svg).not.toContain('probe-mark')
    expect(svg).not.toContain('#0b7f99')
  })
})
