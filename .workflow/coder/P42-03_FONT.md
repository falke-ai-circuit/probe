# P42-03 — PROBE UI font = self-hosted computer-system face (Terminus)

unit: P42-03
owner: coder=build
reviewed_by: pending-review
verdict: PASS
verdict_sha_of_head: 2d4765b920ff41e83fdb4831abdc88ba6e999fdd
sha: 2d4765b920ff41e83fdb4831abdc88ba6e999fdd

**Commit:** 2d4765b920ff41e83fdb4831abdc88ba6e999fdd

Repo: `/opt/data/workspace-operative/probe`, branch `main`, pushed
`ba02bfc..2d4765b`.

Owner 2026-12-31: *"we font is shitty i think we used something more computer
system like terminus or something sexy as that"*; follow-up: *"mantle is example
of very sexy style and fonts etc"* — type feel only, PROBE's green colouring and
layout kept.

## What changed

P42-02's MANTLE-derived web fonts (JetBrains Mono / Share Tech Mono / Orbitron)
are replaced by **Terminus**, self-hosted in `web/public/fonts` and embedded in
the built binary — no CDN, no `@import`.

| | before (P42-02, 5001dc3) | after (P42-03) |
|---|---|---|
| UI font | `'JetBrains Mono'` | `'Terminus'` |
| mono font | `'JetBrains Mono', 'Share Tech Mono', ...` | `'Terminus', ui-monospace, 'Cascadia Mono', 'Consolas', monospace` |
| display font | `'Orbitron'` | `var(--font-ui)` = Terminus |
| remote fonts | Google Fonts `@import` | **removed** — local `@font-face` only |
| face source | CDN | `/fonts/Terminus.woff2` (30,936 B) + `/fonts/Terminus.ttf` (118,548 B) in `web/public` and copied to `web/dist` |

`web/src/index.css` head now carries the local face:

```css
@font-face {
  font-family: 'Terminus';
  src: url('/fonts/Terminus.woff2') format('woff2'),
       url('/fonts/Terminus.ttf') format('truetype');
  font-weight: 400;
  font-style: normal;
  font-display: swap;
}
```

Tokens (`:root`, still the ONLY raw-colour block):

```css
--font-mono: 'Terminus', ui-monospace, 'Cascadia Mono', 'Consolas', monospace;
--font-ui: 'Terminus', ui-monospace, 'Cascadia Mono', 'Consolas', monospace;
--font-display: var(--font-ui);
--font-sans: var(--font-ui);
```

`html, body, button, input, textarea, select, table, ...` already consume
`var(--font-sans)`; `code, pre, kbd, samp, .mono, .p39-select-trigger,
.p39-select-option` consume `var(--font-mono)` — both resolve to Terminus, so
code/kbd stay on the mono token.

Font provenance: Terminus TTF family `Terminus` / style `Medium` (GPL-2.0 notice
+ full license in `web/public/fonts/Terminus.LICENSE.txt`). Source:
`https://github.com/chrissimpkins/codeface/tree/master/fonts/terminus`.

File hashes (public and dist are byte-identical):

```
91e9490a79fecd90bd789c849c6f2a6d044dd5c8e574bd1380d8b777019ef92e  Terminus.woff2  (30936 B)
6b8fa4d5b78dc659df8e3d49ec89c8b2bdb93a21ff8d78d02dfbcb4fdadf030d  Terminus.ttf    (118548 B)
6e667e23163b529e0c78eb8e738ef00366af7d491533126876648f475060ffc7  Terminus.LICENSE.txt (18224 B)
```

## Loaded-face proof (live embedded server, Chromium)

Local server on `127.0.0.1:7853` serving the built `probe-p4203` binary, login
via API (no credentials printed), then DOM/font inspection:

```
document.fonts.status            -> loaded
document.fonts.check('12px Terminus') -> True
document.fonts.check('14px Terminus') -> True
document.fonts entries            -> Terminus|400|normal|loaded
getComputedStyle(body).fontFamily -> Terminus, ui-monospace, "Cascadia Mono", Consolas, monospace
getComputedStyle(h1).fontFamily   -> Terminus, ui-monospace, "Cascadia Mono", Consolas, monospace
.mono fontFamily                  -> Terminus, ui-monospace, "Cascadia Mono", Consolas, monospace
font resource requests            -> http://127.0.0.1:7853/fonts/Terminus.woff2  (only font request; no googleapis)
HTTP /fonts/Terminus.woff2        -> 200 bytes=30936 type=font/woff2
HTTP /fonts/Terminus.ttf          -> 200 bytes=118548 type=font/ttf
```

The font file is actually loaded (not a fallback): `document.fonts` reports
`Terminus|400|normal|loaded` and the only font resource fetched is the local
`/fonts/Terminus.woff2`. Computed family on body, h1 and `.mono` is the Terminus
token stack.

## Legibility (12–14 px)

Live computed sizes on the dashboard: nav `13px`, page subtitle `13px`, buttons
`12px`, stat labels `10px`, `.mono` `11px`. Screenshot at 1440x1300:

`/opt/data/tmp/probe123/P42/P42-03_font_dashboard.png`
sha256 `b02aa82e6aa91be1ed7416d3fad092017df1d5712a71d2acab3618ba21d34dc4`

MEDIA:/opt/data/tmp/probe123/P42/P42-03_font_dashboard.png

Visual check: bitmap/system monospace geometry (uniform strokes, sharp corners,
slashed zero, serifed 1); labels and values crisp at 12–14 px; no clipping,
overlap or wrapping break in the six stat cards, sidebar, header or graph.
Muted metadata/empty-state copy is intentionally dim (same contrast as before);
it remains legible at 100% zoom.

## Verification

Targeted contracts:

```
$ cd web && npx vitest run src/p39_03_ui_unify.test.ts src/style-tokens.test.ts src/p42_02_theme_glow.test.ts src/p42_03_font.test.ts
✓ src/p39_03_ui_unify.test.ts (4 tests) 9ms
✓ src/p42_02_theme_glow.test.ts (5 tests) 25ms
✓ src/style-tokens.test.ts (5 tests) 57ms
✓ src/p42_03_font.test.ts (3 tests) 21ms
Test Files  4 passed (4)
     Tests  17 passed (17)
```

Full web suite:

```
$ cd web && npx vitest run
Test Files  20 passed (20)
     Tests  113 passed (113)
  Duration  24.56s
```

Build (web + embedded Go binary, no deploy):

```
$ cd web && npm run build
dist/index.html                   1.05 kB │ gzip:   0.50 kB
dist/assets/index-Booq8t7_.css   33.48 kB │ gzip:   6.51 kB
dist/assets/index-C8s5wcH2.js   379.48 kB │ gzip: 106.30 kB
✓ built in 8.59s

$ GOROOT=/opt/data/sdk/go1.25.0-stock /opt/data/sdk/go1.25.0-stock/bin/go build \
    -trimpath -o /opt/data/tmp/probe123/P42/probe-p4203 ./cmd/probe
$ /opt/data/tmp/probe123/P42/probe-p4203 --version
PROBE v1.20.18
```

`p42_03_font.test.ts` 3/3: woff2/TTF/license files present with valid magic
bytes; `@font-face` local-only, no Google Fonts or `@import`; one Terminus token
stack across UI/mono/display with `code/kbd` on `--font-mono`; legacy JetBrains /
Orbitron / Share Tech / Inter names absent. `p39_03_ui_unify.test.ts` 4/4,
`style-tokens.test.ts` 5/5, `p42_02_theme_glow.test.ts` 5/5 and
`p42_01_favicon.test.ts` 3/3 stay green.

`style-tokens.test.ts` T1 root-slice was fixed from `css.indexOf('}')` to the
brace after `:root` because the new `@font-face` block closes before `:root`;
the token assertions are unchanged. `p42_02_theme_glow.test.ts` T2 now pins the
Terminus stack (P42-03 supersedes the font choice); glow assertions T1/T3/T4/T5
are untouched.

Favicon set untouched; no deploy (P42-04 owns deploy).

## Open item

Terminus ships one weight (Regular/Medium); headings/700 weights use browser
synthetic bold. If a true Terminus bold face is wanted, add `Terminus-Bold` as a
second `@font-face` in a follow-up. P42-04 deploys P42-01..03.
