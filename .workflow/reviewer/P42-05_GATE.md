# P42-05 — GATE: owner asks (1) favicon mark, (2) operator-grade theme with glows, (3) Terminus UI font — walked on the DEPLOYED probe

unit: P42-05
workflow: wf_probe1 / P42
owner: reviewer=acceptance
reviewed_by: reviewer
verdict: PASS
verdict_sha_of_head: 3819207a711178b51988c45473c8506691418f83
**Commit:** 3819207a711178b51988c45473c8506691418f83

## Head measured and deployed builds

- Head measured: `3819207a711178b51988c45473c8506691418f83` — `/opt/data/workspace-operative/probe`, branch `main`,
  `git status --porcelain` empty. Content build `b8849b0` (record commits above it: `d62b84e` P42-04, `3819207`).
- OVH CT100 container `operator-op01-probe-1-v12014`: `/app/probe` sha256
  `1d46cf0526a9c7335edd75449b63807595383374c08067edb599c0b93a4d5964`, bind `probe-cli-amd64-b8849b0:/app/probe:ro`,
  `--version` → `PROBE v1.20.18`.
- radxa container `probe-radxa-v12014`: `/app/probe` sha256
  `05419f405c13e7c0b869e7c9d8dc525a725c42b7c7d1f798efd647ae8098c98d`, bind `probe-cli-arm64-b8849b0:/app/probe:ro`,
  `--version` → `PROBE v1.20.18`, status `running`.
- Both equal the P42-04 claim for build `b8849b0`; served index refs `assets/index-Booq8t7_.css` (33481 B, sha256
  `5f3a912e…`) + `assets/index-C8s5wcH2.js` (379805 B, sha256 `8b63ace6…`) equal repo `web/dist` byte-for-byte.
- Route: 139.99.209.235 is IP-filtered from this seat. Everything below was read from the deployed server through
  CT100 nsenter → container netns `127.0.0.1:7701` (tcpfwd 27545/27546) → ssh `-L 18546`, headless Chrome at
  `https://127.0.0.1:18546`. No local build, no mocked API.

## Verdict table

| # | owner ask | measured | evidence | verdict |
|---|---|---|---|---|
| 1 | tab shows the owner's favicon mark | index head links 7 icon rels (svg + 48/32/16 PNG + ico + shortcut + apple-touch); `/favicon.svg` 200 `image/svg+xml` 1424 B; `/favicon.ico` 200 6225 B; all four renders show the green broken-ring mark | `p4205_index.html`, `p4205_favicon.svg`, `p4205_favicon.ico`, `shots/p4205_favicon_checker_served.png` | **PASS** |
| 2 | operator-grade theme; dashboard glows visible | bg `#070a08`, accent `#2ed66a`, `--dashboard-glow` computed on 6 `.stat-card` + 2 `.card`, graph node computed `filter: drop-shadow(...)` ×2; 3 px radii, zero emoji; screenshot shows dark terminal console with green card/edge glow and glowing graph nodes | `p4205_dash_default.png`, `p4205_agent_theme.png`, `p4205_assets_index-Booq8t7_.css` | **PASS** |
| 3 | UI font is the computer-system face (Terminus-like) | `document.fonts` → Terminus `status: loaded`; `document.fonts.check('16px Terminus')` true; computed body/button/h1 `font-family: Terminus, ui-monospace, …`; CSS `@font-face` → `/fonts/Terminus.woff2` (200, 30936 B) + `.ttf`; zero external URLs in CSS | `p4205_assets_index-Booq8t7_.css`, DOM measurement below | **PASS** |
| 2-add | favicon transparency + green glow, no tile | corner RGBA `(0,0,0,0)` on 16/32/48 PNG, apple-touch 180 and all three ICO frames; 595/2304 px transparent at 48 (25.8 %), 1150 px partial-alpha halo; opaque core `(45,255,112)`, halo `(0,255,64)`; checkerboard visible around mark | `p4205_favicon_checker_48.png`, `p4205_favicon_checker_served.png` | **PASS** |

## 1 — favicon: mark served, transparent, green with glow

- Served index (`p4205_index.html`, 1048 B, HTTP 200) head carries: `/favicon.svg` (image/svg+xml), `/favicon-48x48.png`,
  `/favicon-32x32.png`, `/favicon-16x16.png`, `/favicon.ico` (rel icon + shortcut), `/apple-touch-icon.png` (180×180);
  browser `document.querySelectorAll('link[rel*=icon]')` resolves all 7 to the served origin.
- Served files, all HTTP 200 from the deployed server: `favicon.svg` 1424 B sha256 `5bf98f71…`; `favicon.ico` 6225 B
  sha256 `10ec5582…` (sizes 16/32/48); `favicon-16x16.png` 643 B; `favicon-32x32.png` 2152 B; `favicon-48x48.png` 4241 B;
  `apple-touch-icon.png` 32146 B.
- Transparency (decoded served files): corner RGBA `(0,0,0,0)` on 16×16, 32×32, 48×48, 180×180 and for every ICO frame
  (16/32/48). Transparent pixel counts: 16 → 149/256 (58.2 %), 32 → 359/1024 (35.1 %), 48 → 595/2304 (25.8 %),
  apple-touch → 9366/32400 (28.9 %). 48×48 alpha histogram: 0 → 595, 1–128 → 1150, 129–254 → 193, 255 → 366 — the
  partial-alpha band is the glow halo.
- Colour: opaque core `(45,255,112)` (dominant, 357 px at 48), halo samples `(0,255,64)` / `(0,255,0)`, peak halo
  `(26,255,90,128)`. SVG source: `stroke="#2dff70"`, `filter=url(#probe-glow)` (two Gaussian blurs, green colour matrix),
  `role="img" aria-label="PROBE"`, canvas comment "transparent canvas, no tile or background shape"; no background rect.
- Rendered on a checkerboard from the served origin (`p4205_favicon_checker_served.png`: svg @160, 48 png @144 nearest,
  ico @64, 16 png @64 nearest): checkerboard visible around and inside the mark on all four, no tile behind, green core
  with glow halo. Local 6× nearest composites: `p4205_favicon_checker_48.png`, `p4205_favicon_checker_32.png`.

## 2 — theme: operator-grade, glows back

- Rendered computed tokens on the deployed page: `--accent #2ed66a`, `--bg-primary #070a08`,
  `--border-glow rgba(46,214,106,.32)`,
  `--dashboard-glow 0 0 18px rgba(46,214,106,.25), 0 0 42px rgba(46,214,106,.12), inset 0 0 18px rgba(46,214,106,.04)`,
  `--graph-node-glow drop-shadow(0 0 4px rgba(46,214,106,.6)) drop-shadow(0 0 14px rgba(46,214,106,.3))`.
- Live DOM sweep of the deployed dashboard: 9 elements carry a box-shadow containing `46, 214, 106` — 6 `.stat-card`,
  2 `.card`, 1 other; graph node plate computed `filter` = the two-drop-shadow glow above. Served CSS counts:
  `glow` 73, `dashboard-glow` 6, `border-glow` 24.
- "Not cartoonish" measures: body background `rgb(7,10,8)`; every non-zero border-radius in the page is `3px`
  (17 elements — no pill/large-round geometry); zero emoji glyphs in the rendered text.
- Screenshots from the deployed probe: `p4205_dash_default.png` (dashboard: dark console, green edge/box glow on topo
  panel, table panel and stat cards, glowing active nodes, monospace type) and `p4205_agent_theme.png` (agent detail).

## 3 — font: Terminus served from the host and used by the rendered page

- Served CSS `@font-face{font-family:Terminus;src:url(/fonts/Terminus.woff2) format("woff2"),url(/fonts/Terminus.ttf)
  format("truetype");font-weight:400;font-style:normal;font-display:swap}`; the CSS references **no** external URL
  (regex over the sheet → zero `http(s)://`), only `/fonts/Terminus.woff2` and `/fonts/Terminus.ttf`.
- Served from the deployed host: `/fonts/Terminus.woff2` 200 `font/woff2` 30936 B sha256 `91e9490a…`;
  `/fonts/Terminus.ttf` 200 `font/ttf` 118548 B sha256 `6b8fa4d5…`.
- Rendered page (deployed origin): `document.fonts` = `[{family: Terminus, status: loaded, weight: 400}]`;
  `document.fonts.check('16px Terminus')` → `true`; computed `body` font-family
  `Terminus, ui-monospace, "Cascadia Mono", Consolas, monospace` (14 px); buttons 14 px / 12 px, `h1` 20 px weight 700 —
  all Terminus-first. `performance.getEntriesByType('resource')` shows `/fonts/Terminus.woff2` fetched from the same
  origin as the page (no CDN).

## Carried P42-04 open items

- `/favicon.ico` content-type `image/x-icon` (observed this pass; 6225 B) rather than `image/vnd.microsoft.icon` —
  still true, not an owner-visible defect: browsers accept `image/x-icon` for `.ico` and the tab mark renders.
- peer listen `:7701` EADDRINUSE retries — `docker logs --since 30m operator-op01-probe-1-v12014 | grep -c EADDRINUSE`
  → **0** in this window; no live noise, not owner-visible.
- relayed child re-registers only after the DietPi client restart — live `/api/v1/topology` this pass:
  `relay/fwd-srv-073dd2f8/dietpi-arr` → name `relay/radxa-e54c/dietpi-arr`, `relayed:true via:radxa active:true
  forwarded:true`; `declares server_id` count in 30 min → 0. Child is active, not owner-visible.

## Files

- `/opt/data/tmp/probe123/P42/p4205_index.html`, `p4205_index.hdr`
- `/opt/data/tmp/probe123/P42/p4205_assets_index-Booq8t7_.css`, `p4205_assets_index-C8s5wcH2.js`
- `/opt/data/tmp/probe123/P42/p4205_favicon.ico`, `p4205_favicon.svg`, `p4205_favicon-16x16.png`, `p4205_favicon-32x32.png`,
  `p4205_favicon-48x48.png`, `p4205_apple-touch-icon.png`, `p4205_fonts_Terminus.woff2`, `p4205_fonts_Terminus.ttf`
- `/opt/data/tmp/probe123/P42/p4205_dash_default.png`, `p4205_agent_theme.png`
- `/opt/data/tmp/probe123/P42/p4205_favicon_checker_served.png`, `p4205_favicon_checker_48.png`, `p4205_favicon_checker_32.png`,
  `favicon_checker.html`
