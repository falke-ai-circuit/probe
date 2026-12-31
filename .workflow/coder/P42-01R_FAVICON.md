# P42-01R — PROBE favicon rework: transparent background, green glowing radar mark

unit: P42-01R
owner: coder=build
reviewed_by: pending-review
verdict: PASS
verdict_sha_of_head: 0cc9930e95e4891f2b69f2ca52ba83130caf28a1
sha: 0cc9930e95e4891f2b69f2ca52ba83130caf28a1

**Commit:** 0cc9930e95e4891f2b69f2ca52ba83130caf28a1

Repo: `/opt/data/workspace-operative/probe`, branch `main`, pushed
`319f577..0cc9930`.

## What changed

Owner correction applied to the whole set: removed the rounded tile and every
background fill, and replaced the near-white ring with a green stroke plus green
glow on a transparent canvas.

| | before (P42-01) | after (P42-01R) |
|---|---|---|
| background | `<rect x="0.6" y="0.6" width="62.8" height="62.8" rx="9.4" fill="url(#probe-tile)" stroke="#3a9a5c"/>` + dark-green `radialGradient` | **no `<rect>`, no `radialGradient`, no `fill="url(...)"`, no tile** |
| mark stroke | `#9dff84` (near-white green) | `#2dff70` = RGB(45,255,112), green |
| glow | green-tinted blur on tile | green `feColorMatrix` stops `#00ff40` / `#1aff59` on transparent |
| geometry | broken ring + inner curved stroke | same broken ring + inner curved stroke, inset `scale(0.94)` for transparent margin |

SVG evidence (`web/public/favicon.svg`, 1,424 B, sha256
`5bf98f71d9b22f7b47014c46ac039b6c71e64e8e85bf8d7ee0b70493f1f1b4fb`):

```
$ grep -n '<rect\|radialGradient\|probe-tile\|9dff84\|fill="url(' web/public/favicon.svg
(no output, exit 1)
```

The only drawing element is the two-path group:

```
<g fill="none" stroke="#2dff70" stroke-linecap="round" stroke-linejoin="round" filter="url(#probe-glow)">
  <g transform="translate(32 32) scale(0.94) translate(-32 -32)">
    <path d="M 21.2 11.9 A 23 23 0 1 1 9.4 28.0" stroke-width="5.6"/>
    <path d="M 29.1 42.8 A 11.2 11.2 0 1 1 42.8 34.9" stroke-width="5.2"/>
  </g>
</g>
```

## Acceptance 1 — transparent background, corner alpha 0 — PASS

SVG has no background element (above). Raster corner RGBA values read from the
committed `web/public` files (all four corners, not just top-left):

```
favicon-16x16.png     (16x16)   corners [(0,0,0,0) x4]  alpha0 149/256   near-white 0
favicon-32x32.png     (32x32)   corners [(0,0,0,0) x4]  alpha0 359/1024  near-white 0
favicon-48x48.png     (48x48)   corners [(0,0,0,0) x4]  alpha0 595/2304  near-white 0
apple-touch-icon.png  (180x180) corners [(0,0,0,0) x4]  alpha0 9366/32400 near-white 0
favicon.ico frame 16  (16x16)   top-left (0,0,0,0)
favicon.ico frame 32  (32x32)   top-left (0,0,0,0)
favicon.ico frame 48  (48x48)   top-left (0,0,0,0)
```

`near-white 0` = no opaque pixel has R,G,B all above 180. The mark is
RGB(45,255,112) green, glow pixels are green; the dark tile is gone.

## Acceptance 2 — green glowing radar-like mark — PASS

Same broken ring (upper-left gap, radius 23, stroke 5.6) plus inner curved
stroke (radius 11.2, stroke 5.2) drawn in `#2dff70`; Gaussian blur is remapped
to green by feColorMatrix (`#00ff40` wide, `#1aff59` tight) and merged under the
source stroke. Transparent canvas — no dark tile behind it.

Renders inspected on dark, light and checkerboard at 16 px and 32 px; the
checkerboard shows through the canvas, ring gap and central opening:

- `/opt/data/tmp/probe123/P42/P42-01R_favicon_preview.png` (actual 16/32 px plus 4x, all three backgrounds)
- `/opt/data/tmp/probe123/P42/P42-01R_favicon_16px_dark.png`
- `/opt/data/tmp/probe123/P42/P42-01R_favicon_16px_light.png`
- `/opt/data/tmp/probe123/P42/P42-01R_favicon_16px_checker.png`
- `/opt/data/tmp/probe123/P42/P42-01R_favicon_32px_dark.png`
- `/opt/data/tmp/probe123/P42/P42-01R_favicon_32px_light.png`
- `/opt/data/tmp/probe123/P42/P42-01R_favicon_32px_checker.png`

Rendered-preview pass (vision): 32 px reads as a bright-green broken ring with
separate inner curved stroke and green halo; checkerboard visible through the
gaps and transparent margin; no opaque box/tile. At 16 px the inner arm is
small but the mark stays green and transparent (0 near-white pixels).

![P42-01R favicon proof preview](/opt/data/tmp/probe123/P42/P42-01R_favicon_preview.png)

## Acceptance 3 — six files, public/dist byte-identical, links intact — PASS

`web/public` and `web/dist` both carry the same six files; `cmp -s` for every
pair returned identical, and sha256 matches on both trees:

```
5bf98f71d9b22f7b47014c46ac039b6c71e64e8e85bf8d7ee0b70493f1f1b4fb  favicon.svg            1424 B
10ec558284b2c6f09e9f7964d7ada3f8c0a538de2801a76bbf3760ed9505efa1  favicon.ico            6225 B
2d82b3dbd5be962c678fa55d72e42d1199074c8977d30b68d8d301c45400ba84  favicon-16x16.png       643 B
4b408675b0ef28c38faf21437fef0c9ac32eccc1d86498402d5c6016519c1797  favicon-32x32.png      2152 B
bdc06029d6a49712336a2f447d78f48d146d1f1b3081c2926743430948a6421f  favicon-48x48.png      4241 B
c642b0e9dbfdf6608ffec609bf52a65363b18c385e2ce90f38745a31efe9db72  apple-touch-icon.png  32146 B
```

`web/index.html` and `web/dist/index.html` each retain 7 icon links (lines
8-14): svg, 48 png, 32 png, 16 png, ico, shortcut ico, apple-touch-icon.
`favicon.ico` carries 16/32/48 frames (all corner alpha 0).

## Acceptance 4 — build, tests, proofs — PASS

```
$ cd web && npm run build
✓ 1825 modules transformed.
✓ built in 6.66s

$ cd web && npx vitest run
Test Files  18 passed (18)
     Tests  105 passed (105)
  Duration  21.50s

$ cd web && npx vitest run src/p42_01_favicon.test.ts
✓ src/p42_01_favicon.test.ts (3 tests)
Tests  3 passed (3)
```

`src/p42_01_favicon.test.ts` now also asserts all six assets are byte-identical
between public and dist and asserts the SVG has no `#9dff84`, `probe-tile`,
`radialGradient`, `<rect` or `fill="url(` and carries `stroke="#2dff70"`.

## Acceptance 5 — commit AND PUSH — PASS

Code/assets commit `0cc9930e95e4891f2b69f2ca52ba83130caf28a1` pushed to
`origin/main` (`319f577..0cc9930`). No deployment performed (P42-04 owns the
deploy); P41 capture/topology changes untouched.

## Open item

Deployment of P42-01..03 is the separate operative unit P42-04; no P42-01R
acceptance item open.
