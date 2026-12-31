# P41-10 — PROBE's own favicon (replaces the ANCHOR set copied in P39-04)

**Commit:** 534102fd5b2a24d1a4e36bb644b4927173bee6d7
reviewed_by: reviewer
verdict: PASS
verdict_sha_of_head: 534102fd5b2a24d1a4e36bb644b4927173bee6d7

Repo: `/opt/data/workspace-operative/probe`, branch `main`.

Owner verbatim (2026-12-30): "You put anchor favicon on probe thats wrong probe should habe its own favicon
same as mantle should have its own."

## Result

PROBE now carries its own mark: a bold cyan **P** on a transparent canvas, with a dark
under-stroke for light browser chrome and a bright cyan gradient for dark chrome. The
silhouette is a solid P (no thin strokes or small details) so the stem and bowl remain
legible at 16 px. The ANCHOR anchor mark, its `aria-label="ANCHOR"`, its comments and
the copied bytes are gone.

![PROBE 16px preview on dark and light](/opt/data/tmp/probe123/P41/P41-10_favicon_preview.png)

Preview: `/opt/data/tmp/probe123/P41/P41-10_favicon_preview.png`
(actual 16 px icon plus 5x nearest-neighbour enlargement on dark and light panels).
Individual proofs: `/opt/data/tmp/probe123/P41/P41-10_favicon_16px_dark.png`,
`/opt/data/tmp/probe123/P41/P41-10_favicon_16px_light.png`.
A vision pass on the rendered preview reported the mark reads clearly as a P on both
dark and light backgrounds; on light the dark outline provides the edge contrast, and
on dark the bright cyan fill carries the mark.

## Files changed

- `web/public/favicon.svg` — new PROBE cyan-P SVG (`role="img" aria-label="PROBE"`),
  replacing the ANCHOR anchor SVG.
- `web/public/favicon.ico` — new multi-resolution ICO (16/32/48).
- `web/public/favicon-16x16.png`, `favicon-32x32.png`, `favicon-48x48.png`,
  `apple-touch-icon.png` (180x180) — generated from the same PROBE geometry.
- `web/index.html` — link comment now names P41-10 PROBE; all six links remain.
- `web/dist/` — rebuilt; the same six assets and `index.html` links are in the built
  tree.
- `web/src/p41_10_favicon.test.ts` — pins the asset set in public + dist, the index
  links, and the absence of any ANCHOR mark/aria-label.
- `CHANGELOG.md` — P41-10 entry under Unreleased / Fixed.

## Asset set — public and dist are byte-identical

```
$ ls -l web/public/favicon* web/public/apple-touch-icon.png \
        web/dist/favicon* web/dist/apple-touch-icon.png
-rw-r--r-- 1 hermes hermes  8790 web/public/apple-touch-icon.png
-rw-r--r-- 1 hermes hermes   805 web/public/favicon-16x16.png
-rw-r--r-- 1 hermes hermes  1641 web/public/favicon-32x32.png
-rw-r--r-- 1 hermes hermes  2548 web/public/favicon-48x48.png
-rw-r--r-- 1 hermes hermes  5176 web/public/favicon.ico
-rw-r--r-- 1 hermes hermes  1085 web/public/favicon.svg
-rw-r--r-- 1 hermes hermes  8790 web/dist/apple-touch-icon.png
-rw-r--r-- 1 hermes hermes   805 web/dist/favicon-16x16.png
-rw-r--r-- 1 hermes hermes  1641 web/dist/favicon-32x32.png
-rw-r--r-- 1 hermes hermes  2548 web/dist/favicon-48x48.png
-rw-r--r-- 1 hermes hermes  5176 web/dist/favicon.ico
-rw-r--r-- 1 hermes hermes  1085 web/dist/favicon.svg
```

```
$ sha256sum web/public/favicon* web/public/apple-touch-icon.png \
            web/dist/favicon* web/dist/apple-touch-icon.png
213fa5eb098fdfc6efcd2b4eec77314326504ab53577799d3a32d21467e5deaa  web/public/favicon-16x16.png
5058ba300f05ab90a36e0fbb5b7893c90a1fc8569ba8ba204ddd7accec857dcb  web/public/favicon-32x32.png
f1d7e07d5f38569db42bb88108fcc58fb8376ec794a219662288cdfc8342962b  web/public/favicon-48x48.png
307d7b6c682cd8cd1bda7c4d47938a5ea4b8624fbcf16e9f018608b489f83589  web/public/favicon.ico
9184f772472c0c0f0627983595187a8fe6d03bc42dc24c07a1aa45405382c576  web/public/favicon.svg
8cc71e1018808dad643189c10ef21ca5aaf879a2efc4d41b6665b2e543962f9a  web/public/apple-touch-icon.png
213fa5eb098fdfc6efcd2b4eec77314326504ab53577799d3a32d21467e5deaa  web/dist/favicon-16x16.png
5058ba300f05ab90a36e0fbb5b7893c90a1fc8569ba8ba204ddd7accec857dcb  web/dist/favicon-32x32.png
f1d7e07d5f38569db42bb88108fcc58fb8376ec794a219662288cdfc8342962b  web/dist/favicon-48x48.png
307d7b6c682cd8cd1bda7c4d47938a5ea4b8624fbcf16e9f018608b489f83589  web/dist/favicon.ico
9184f772472c0c0f0627983595187a8fe6d03bc42dc24c07a1aa45405382c576  web/dist/favicon.svg
8cc71e1018808dad643189c10ef21ca5aaf879a2efc4d41b6665b2e543962f9a  web/dist/apple-touch-icon.png
```

ICO contains all three sizes; PNG dimensions checked:

```
ico format ICO sizes {(32, 32), (16, 16), (48, 48)} default (48, 48)
favicon-16x16.png (16, 16) RGBA
favicon-32x32.png (32, 32) RGBA
favicon-48x48.png (48, 48) RGBA
apple-touch-icon.png (180, 180) RGBA
```

## index.html links, no ANCHOR remains

```
$ grep -n 'rel="icon\|shortcut icon\|apple-touch' web/index.html web/dist/index.html
web/index.html:8:    <link rel="icon" type="image/svg+xml" href="/favicon.svg" />
web/index.html:9:    <link rel="icon" type="image/png" sizes="48x48" href="/favicon-48x48.png" />
web/index.html:10:    <link rel="icon" type="image/png" sizes="32x32" href="/favicon-32x32.png" />
web/index.html:11:    <link rel="icon" type="image/png" sizes="16x16" href="/favicon-16x16.png" />
web/index.html:12:    <link rel="icon" type="image/x-icon" href="/favicon.ico" />
web/index.html:13:    <link rel="shortcut icon" href="/favicon.ico" />
web/index.html:14:    <link rel="apple-touch-icon" sizes="180x180" href="/apple-touch-icon.png" />
web/dist/index.html:8:    <link rel="icon" type="image/svg+xml" href="/favicon.svg" />
web/dist/index.html:9:    <link rel="icon" type="image/png" sizes="48x48" href="/favicon-48x48.png" />
web/dist/index.html:10:    <link rel="icon" type="image/png" sizes="32x32" href="/favicon-32x32.png" />
web/dist/index.html:11:    <link rel="icon" type="image/png" sizes="16x16" href="/favicon-16x16.png" />
web/dist/index.html:12:    <link rel="icon" type="image/x-icon" href="/favicon.ico" />
web/dist/index.html:13:    <link rel="shortcut icon" href="/favicon.ico" />
web/dist/index.html:14:    <link rel="apple-touch-icon" sizes="180x180" href="/apple-touch-icon.png" />
```

```
$ grep -RIn "ANCHOR" web/index.html web/public web/dist
(no output, exit 1)
```

The new SVG declares `aria-label="PROBE"` and `url(#probe-mark)`; no `ANCHOR` or
`aria-label="ANCHOR"` remains in the favicon files.

## Web build

```
$ cd web && npm run build
> probe-web@1.0.0 build
> tsc && vite build

vite v5.4.21 building for production...
✓ 1825 modules transformed.
dist/index.html                   1.02 kB │ gzip:   0.48 kB
dist/assets/index-BP4srehx.css   31.92 kB │ gzip:   6.35 kB
dist/assets/index-ulhSQ9sr.js   379.12 kB │ gzip: 106.18 kB
✓ built in 32.99s
```

## Tests

```
$ cd web && npx vitest run
 ✓ src/p41_10_favicon.test.ts (3 tests) 21ms
...
 Test Files  18 passed (18)
      Tests  103 passed (103)
   Start at  06:07:20
   Duration  24.32s
```

The new P41-10 cell checks all six assets exist in both `web/public` and `web/dist`,
both `index.html` files link all six, neither `index.html` contains `ANCHOR`, and
`favicon.svg` carries `aria-label="PROBE"` and no ANCHOR wording.

## Built binary serves the new assets

Built `/opt/data/tmp/probe123/P41/probe-p410` (17,923,858 B; sha256
`60f542ea2b3ef9c9a4d5fbe15fa3128e512f9f9352f3824eaac313cee1fba214`) with the
standard serve flags on loopback. Unauthenticated requests:

```
$ curl -sS -D hdr -o ico http://127.0.0.1:7833/favicon.ico
HTTP/1.1 200 OK
Accept-Ranges: bytes
Content-Length: 5176
Content-Type: image/vnd.microsoft.icon
...
307d7b6c682cd8cd1bda7c4d47938a5ea4b8624fbcf16e9f018608b489f83589  p410_favicon.ico
```

All other assets served with the expected type and the same bytes as `web/public`:

```
favicon.svg            200  Content-Type: image/svg+xml            1085 B  sha 9184f772…
favicon-16x16.png      200  Content-Type: image/png                 805 B  sha 213fa5eb…
favicon-32x32.png      200  Content-Type: image/png                1641 B  sha 5058ba30…
favicon-48x48.png      200  Content-Type: image/png                2548 B  sha f1d7e07d…
apple-touch-icon.png   200  Content-Type: image/png                8790 B  sha 8cc71e10…
GET /                  200  index carries lines 8-14 icon links
```

Server log confirmed `[ui] embedded frontend registered at /` and
`[server] starting on 127.0.0.1:7833`.

## Open item

No open item for the unit; the new favicon set is committed to `main` and served by
the freshly built probe binary. Deployed OVH/radxa instances pick up the new assets on
the next release/cutover (no deployment was performed in this unit).
