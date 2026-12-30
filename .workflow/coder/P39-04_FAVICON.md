# P39-04 — PROBE FAVICON (reused from ANCHOR)

unit: P39-04
workflow: wf_probe1 / P39
owner: coder=code
reviewed_by: reviewer
verdict: PASS
**Commit:** 89942b6018c258cf1e3572030c5e790ff0c12f48
verdict_sha_of_head: 89942b6018c258cf1e3572030c5e790ff0c12f48

Repo: /opt/data/workspace-operative/probe (main, web/). Code commit `89942b6`.
No Go source change was needed: `embed.go:15` already has `//go:embed all:web/dist`, so the rebuilt `web/dist` favicon assets are embedded and served by `internal/server/ui.go`.

## A1 — ANCHOR favicon source identified

Source repo: `/opt/data/workspace-coder/ANCHOR` (the ANCHOR application; `/opt/data/projects/ANCHOR` is only the mockup/spec tree and has no favicon asset).
ANCHOR wiring reference: `/opt/data/workspace-coder/ANCHOR/web/index.html:14-18` (`rel="icon"` SVG/32/16/ICO + `apple-touch-icon`).

| asset | ANCHOR path | sha256 |
|---|---|---|
| ICO | `/opt/data/workspace-coder/ANCHOR/web/public/favicon.ico` | `ea3ea9fa587964bb01b72985410670be16ad30050a591c765e644fc93e7a825a` |
| SVG | `/opt/data/workspace-coder/ANCHOR/web/public/favicon.svg` | `b333a95cef689763df49b5d004e83af01c4a2512c43176cc98fefc5238da7b7b` |
| 16x16 PNG | `/opt/data/workspace-coder/ANCHOR/web/public/favicon-16x16.png` | `96bbb8c78c2e962897cb3d1416073b47fcdd716722d29587e44e8eee75e799e6` |
| 32x32 PNG | `/opt/data/workspace-coder/ANCHOR/web/public/favicon-32x32.png` | `e3ffde6525bc287e14b59b151f3869a23e10735a8ee0d176777ae6680dbe12db` |
| 48x48 PNG | `/opt/data/workspace-coder/ANCHOR/web/public/favicon-48x48.png` | `5ebb780a469cfee5353e29eb9a56723ee8133e240e59c9908d65a2f1cb16b9d0` |
| apple-touch | `/opt/data/workspace-coder/ANCHOR/web/public/apple-touch-icon.png` | `888ef6580a7fd5108296b15c0b4022b6fe238fcacf2d30a4fc848d5f15fb72a2` |

ANCHOR asset set has **no `site.webmanifest`** (file search returned none); no manifest is invented.

Copied to `/opt/data/workspace-operative/probe/web/public/` and verified byte-identical (sha256 above; dist copy matches).
Before change: probe `web/index.html` (HEAD `e51668e`) carried no `rel="icon"` / `favicon` link — only charset, viewport and title; `web/public/` did not exist.

## A2 — probe index.html carries icon links; assets in dist

`web/index.html:7-14`:

```
    <!-- P39-04: favicon set reused from ANCHOR (web/public/favicon*) -->
    <link rel="icon" type="image/svg+xml" href="/favicon.svg" />
    <link rel="icon" type="image/png" sizes="48x48" href="/favicon-48x48.png" />
    <link rel="icon" type="image/png" sizes="32x32" href="/favicon-32x32.png" />
    <link rel="icon" type="image/png" sizes="16x16" href="/favicon-16x16.png" />
    <link rel="icon" type="image/x-icon" href="/favicon.ico" />
    <link rel="shortcut icon" href="/favicon.ico" />
    <link rel="apple-touch-icon" sizes="180x180" href="/apple-touch-icon.png" />
```

Built dist contains all six files (`web/dist/favicon.ico`, `favicon.svg`, `favicon-16x16.png`, `favicon-32x32.png`, `favicon-48x48.png`, `apple-touch-icon.png`); built `web/dist/index.html` carries the same links (lines 8-14). `web/dist/favicon.ico` sha256 = `ea3ea9fa587964bb01b72985410670be16ad30050a591c765e644fc93e7a825a`.

## A3 — served live from the built probe binary (no auth)

Built binary: `/opt/data/tmp/probe123/P39/probe-p3904` (18,009,381 B; sha256 `c474476f70dfb6192f3e0a820320eec5110fd42d8a816100f82905f074a1318e`), started with:
`serve --addr 127.0.0.1:7822 --token *** --admin-password adminpass --allowed-cidr 0.0.0.0/0`.

Command (no auth header/cookie): `curl -sS -D hdr -o ico http://127.0.0.1:7822/favicon.ico`

```
HTTP/1.1 200 OK
Accept-Ranges: bytes
Content-Length: 8025
Content-Type: image/vnd.microsoft.icon
Referrer-Policy: no-referrer
Strict-Transport-Security: max-age=31536000; includeSubDomains
X-Content-Type-Options: nosniff
X-Frame-Options: DENY
X-Xss-Protection: 0

8025
ea3ea9fa587964bb01b72985410670be16ad30050a591c765e644fc93e7a825a  p3904_favicon.ico
```

Additional probes:
- `SVG 200 image/svg+xml 2618`
- `PNG32 200 image/png 2461`
- `GET /` returned the built index carrying lines 8-14 icon links.

Evidence files: `/opt/data/tmp/probe123/P39/p3904_ico_hdr.txt`, `/opt/data/tmp/probe123/P39/p3904_favicon.ico`, `/opt/data/tmp/probe123/P39/p3904_server.log`.

## A4 — suites

- `npm run build` → **BUILD_EXIT=0**; `1823 modules transformed`; `dist/index.html 1.02 kB`, `dist/assets/index-yEFMwJM6.css 30.02 kB`, `dist/assets/index-C49pRtEk.js 371.28 kB`; built in `9.63s` (log `/opt/data/tmp/probe123/P39/p3904_web_build.log`).
- `npx vitest run` → **VITEST_EXIT=0**; `Test Files 15 passed (15)`, `Tests 89 passed (89)` (log `/opt/data/tmp/probe123/P39/p3904_vitest.log`).

## Verdict table

| row | method | evidence from disk | verdict |
|---|---|---|---|
| A1 | list ANCHOR public assets + sha256 | `/opt/data/workspace-coder/ANCHOR/web/public/favicon.ico` sha `ea3ea9fa…`; full set table above; no manifest in set | PASS |
| A2 | read probe index + dist listing | `web/index.html:7-14` icon/SVG/PNG/ICO/shortcut/apple links; six files present in `web/dist` with matching sha | PASS |
| A3 | built binary + unauthenticated curl | HTTP 200, `Content-Type: image/vnd.microsoft.icon`, `Content-Length: 8025`, sha `ea3ea9fa…`; SVG 200/2618, PNG 200/2461 | PASS |
| A4 | build + vitest | build exit 0 (1823 modules, 9.63s); vitest 15 files / 89 tests all pass | PASS |

Open item: none. The favicon is in `web/public` and committed `web/dist`; live deployments pick it up on the next release/cutover.
