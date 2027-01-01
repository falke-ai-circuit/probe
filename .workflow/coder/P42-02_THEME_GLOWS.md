# P42-02 — PROBE theme de-cartoonified + dashboard glows restored

unit: P42-02
owner: coder=build
reviewed_by: pending-review
verdict: PASS
verdict_sha_of_head: 5001dc34eab30404a99fbd0b44098810e36f5c4f
sha: 5001dc34eab30404a99fbd0b44098810e36f5c4f

**Commit:** 5001dc34eab30404a99fbd0b44098810e36f5c4f

Repo: `/opt/data/workspace-operative/probe`, branch `main`, pushed
`60276e7..5001dc3`.

Owner 2026-12-31: *"theme is too cartoonish also and we lost glows on dashboard"*;
follow-up: *"mantle is example of very sexy style and fonts etc, however we have a
different colouring and application is different on probe"*.

## What changed

One token block in `web/src/index.css`; every rule consumes a token. PROBE keeps
its green palette and layout; only the ANCHOR M13-01 surface feel is replaced.

| | before (P39-03, 543e384) | after (P42-02) |
|---|---|---|
| radius | `--radius: 6px` | `--radius: 3px` |
| UI font | `--font-sans: 'Inter', system-ui, ...` | `--font-ui: 'JetBrains Mono', -apple-system, sans-serif`; `--font-mono: 'JetBrains Mono', 'Share Tech Mono', 'Consolas', monospace` |
| display font | mono only | `--font-display: 'Orbitron', 'Share Tech Mono', monospace` (sidebar/login mark, page h1, card titles) |
| surfaces | bright navy `#0a0a0f / #161622 / #1e1e2e` | near-black green `#070a08 / #0f1512 / #1b2821` |
| accent | dark `#008a00` | PROBE green `#2ed66a` with `#46f086` dim / `#1d8a48` hover |
| hover | `--hover-bg: accent-a10`, `--hover-bg-strong: accent-a20`, `--hover-shadow: 0 0 12px accent-a04` | calmer `accent-a06` / `accent-a10`, `0 0 0 1px accent-a10, 0 0 10px accent-a06` |
| focus | 2px ring + 14px glow | 1px ring + 8px glow |
| green glow | emerald `rgba(16,185,129,...)` + dim `#008a00` | one family: `var(--accent-a60/a40/a30/a20/a15/a12)` layered 4–44px |
| transition | per-rule hard-coded 0.1/0.15/0.2s | `--transition: 140ms ease-out` token added; key rules remain calm |

### Dashboard glows restored (token-only)

New `:root` tokens:

```
--green-glow: 0 0 6px var(--accent-a60), 0 0 16px var(--accent-a30), 0 0 30px var(--accent-a12);
--green-glow-strong: 0 0 8px var(--accent-a60), 0 0 20px var(--accent-a40), 0 0 44px var(--accent-a20);
--green-glow-dim: 0 0 4px var(--accent-a35);
--dashboard-glow: 0 0 18px var(--accent-a25), 0 0 42px var(--accent-a12), inset 0 0 18px var(--accent-a04);
--dashboard-glow-strong: 0 0 0 1px var(--accent-a30), 0 0 22px var(--accent-a40), 0 0 54px var(--accent-a20), inset 0 0 22px var(--accent-a06);
--graph-node-glow: drop-shadow(0 0 4px var(--accent-a60)) drop-shadow(0 0 14px var(--accent-a30));
--graph-edge-glow: drop-shadow(0 0 3px var(--accent-a40));
```

`Dashboard.tsx` root now carries `className="dashboard-page"` (one line); the
dashboard-only rules give `.stat-card` and `.card` a green rim + layered halo
and a stronger hover halo; the stat-card top bar is 2px with `--green-glow`.
`TopologyGraph.tsx` panel gets `boxShadow: 'var(--dashboard-glow)'`, active
nodes and the client core use `--graph-node-glow`, active edges use
`--graph-edge-glow`, and modal/panel radii use `var(--radius)`.

Before: P39-03 had dimmed `NodeShape` to `0 0 8px rgba(0,138,0,0.60)` and flat
cards with a `--hover-shadow` of `0 0 12px accent-a04`; no dashboard layer.
After: `--graph-node-glow` is a two-stop green drop-shadow and the cards/graph
panel carry `--dashboard-glow` — visible in the captures below.

## Before / after screenshots (live local server, 1440x1300)

Same server build, same empty-fleet data (`0 agents`, six stat cards, one local
hexagon), viewport 1440x1300, authentic layout (no mocked payload).

- Before (`f385cdda0ca6ac30fe4ebcd6e42915f20b5a03cd38a97933e63124c49272c617`):
  `/opt/data/tmp/probe123/P42/P42-02_dashboard_before.png`
- After (`bc4c4d304ad0aff066b04c55f70609faac4468f059b8863184591fc76e90b34d`):
  `/opt/data/tmp/probe123/P42/P42-02_dashboard_after.png`

MEDIA:/opt/data/tmp/probe123/P42/P42-02_dashboard_before.png
MEDIA:/opt/data/tmp/probe123/P42/P42-02_dashboard_after.png

Visual check (vision pass on the saved PNGs): before = Inter body + matte cards,
logo-only glow; after = squared Orbitron display headings, mono UI, tighter
corners, green glow on the graph panel/hexagon, the six stat cards, the logo and
active metric values. No overflow or layout breakage.

## Verification

Targeted contracts (P42-02 + unchanged token/unification gates):

```
$ cd web && npx vitest run src/p39_03_ui_unify.test.ts src/style-tokens.test.ts src/p42_02_theme_glow.test.ts
✓ src/p42_02_theme_glow.test.ts (5 tests) 15ms
✓ src/style-tokens.test.ts (5 tests) 64ms
✓ src/p39_03_ui_unify.test.ts (4 tests) 79ms
Test Files  3 passed (3)
     Tests  14 passed (14)
```

Full web suite:

```
$ cd web && npx vitest run
Test Files  19 passed (19)
     Tests  110 passed (110)
  Duration  33.05s
```

Build (web + embedded Go binary, no deploy):

```
$ cd web && npm run build
dist/assets/index-hqYLtLGI.css   33.46 kB │ gzip: 6.56 kB
dist/assets/index-l06DYY28.js   379.48 kB │ gzip: 106.30 kB
✓ built in 27.13s

$ GOROOT=/opt/data/sdk/go1.25.0-stock /opt/data/sdk/go1.25.0-stock/bin/go build \
    -trimpath -o /opt/data/tmp/probe123/P42/probe-p4202 ./cmd/probe
$ /opt/data/tmp/probe123/P42/probe-p4202 --version
PROBE v1.20.18
```

Token-architecture proof: `p39_03_ui_unify.test.ts` U2 scans every CSS rule
after `:root` for `#hex` / `rgb(` / `rgba(` and requires zero matches;
`p42_02_theme_glow.test.ts` T4/T5 repeat the literal check on the new
dashboard/graph rules and require `--dashboard-glow` / `--graph-node-glow`
references. `style-tokens.test.ts` 5/5 (T1–T5) passes.

Favicon untouched by this unit: all six files remain byte-identical across
`web/public` and `web/dist`; `p42_01_favicon.test.ts` 3/3 pass.

## Open item

P42-03 (separate coder unit) may refine the Orbitron/Share Tech Mono font
choices; this unit's type tokens are the current base. P42-04 owns the deploy —
nothing was deployed here.
