# P42-01 — PROBE favicon = owner's supplied green broken-ring mark

**Commit:** 01d59eca4141799d31c2c10b64a5e106b65bbd57
reviewed_by: reviewer
verdict: PASS
verdict_sha_of_head: 01d59eca4141799d31c2c10b64a5e106b65bbd57

Repo: `/opt/data/workspace-operative/probe`, branch `main`.

Owner verbatim (2026-12-31): "probe favicon is shitty it should use this as favicon" + image.
Source asset: `/opt/data/tmp/probe123/P41/probe_favicon_source.jpg` (43x39 px, 847 B, RGB JPEG;
glowing green broken ring + curved stroke on a black field).

## Path taken: clean vector redraw (not an upscaled raster)

The 43x39 JPEG was traced into a clean 64x64 vector mark in `web/public/favicon.svg`:
a neon-green broken ring (thick arc, single upper-left gap, rounded caps), a separate
inner curved C stroke, and a soft green Gaussian glow on a near-black rounded tile.
The vector's SVG filter carries the glow, so it holds the source look without shipping
the low-res JPEG pixels. The PNG/ICO/Apple set is rasterized from the same geometry so
every asset is the same owner mark.

The redraw is deliberately bolder than the 43x39 source so the broken ring and inner
curved stroke remain distinct at 16 px: outer ring radius 23 / stroke 5.6, inner C
radius 11.2 / stroke 5.2, with a single dark moat between them. P41-10's cyan P and
the P39-04 ANCHOR mark are fully retired.

![P42-01 PROBE favicon preview — 16px and 32px on dark and light](/opt/data/tmp/probe123/P42/P42-01_favicon_preview.png)

Preview: `/opt/data/tmp/probe123/P42/P42-01_favicon_preview.png` (actual 16 px and 32 px
on dark `#080c14` and light `#f8fafc`, plus enlarged views).
Individual proofs: `/opt/data/tmp/probe123/P42/P42-01_favicon_16px_dark.png`,
`/opt/data/tmp/probe123/P42/P42-01_favicon_16px_light.png`,
`/opt/data/tmp/probe123/P42/P42-01_favicon_32px_dark.png`,
`/opt/data/tmp/probe123/P42/P42-01_favicon_32px_light.png`.
A rendered-preview pass reported the mark reads as a glowing green broken ring with a
separate inner curved stroke at 32 px on both backgrounds and at 16 px (the 16 px glow
is slightly soft; no material legibility defect).

## Asset set — public and dist are byte-identical

```
$ ls -l web/public/favicon* web/public/apple-touch-icon.png \
        web/dist/favicon* web/dist/apple-touch-icon.png
-rw-r--r-- 1 hermes hermes 24240 web/public/apple-touch-icon.png
-rw-r--r-- 1 hermes hermes   897 web/public/favicon-16x16.png
-rw-r--r-- 1 hermes hermes  2319 web/public/favicon-32x32.png
-rw-r--r-- 1 hermes hermes  4146 web/public/favicon-48x48.png
-rw-r--r-- 1 hermes hermes  7536 web/public/favicon.ico
-rw-r--r-- 1 hermes hermes  1600 web/public/favicon.svg
-rw-r--r-- 1 hermes hermes 24240 web/dist/apple-touch-icon.png
-rw-r--r-- 1 hermes hermes   897 web/dist/favicon-16x16.png
-rw-r--r-- 1 hermes hermes  2319 web/dist/favicon-32x32.png
-rw-r--r-- 1 hermes hermes  4146 web/dist/favicon-48x48.png
-rw-r--r-- 1 hermes hermes  7536 web/dist/favicon.ico
-rw-r--r-- 1 hermes hermes  1600 web/dist/favicon.svg
```

```
$ sha256sum web/public/favicon* web/public/apple-touch-icon.png \
            web/dist/favicon* web/dist/apple-touch-icon.png
ddf497dc3b4bda4b1da5a4df248293d402a1989465d6d613f2893defbc4c20bf  web/public/favicon-16x16.png
55536691e3edc5dfa1d1c689df9d5f2f5d1c0346b98f4804a757605d47e3418d  web/public/favicon-32x32.png
187e9b940f883a3c2eb6b2d2639d0846035bf0987349e528a28109873a06579a  web/public/favicon-48x48.png
c91ea3b0565c858dd084ab4a53987fc6cd8f885f166d4359bf37894c66dfca93  web/public/favicon.ico
146c793395bf10ee4210e83c6d4a021f3ebd03b998c3226529cec30bf92d4d15  web/public/favicon.svg
379bbff107ee6e50affa984b4f0db59d7ca9e9f1ff84c35bc26f36af9e835d1f  web/public/apple-touch-icon.png
ddf497dc3b4bda4b1da5a4df248293d402a1989465d6d613f2893defbc4c20bf  web/dist/favicon-16x16.png
55536691e3edc5dfa1d1c689df9d5f2f5d1c0346b98f4804a757605d47e3418d  web/dist/favicon-32x32.png
187e9b940f883a3c2eb6b2d2639d0846035bf0987349e528a28109873a06579a  web/dist/favicon-48x48.png
c91ea3b0565c858dd084ab4a53987fc6cd8f885f166d4359bf37894c66dfca93  web/dist/favicon.ico
146c793395bf10ee4210e83c6d4a021f3ebd03b998c3226529cec30bf92d4d15  web/dist/favicon.svg
379bbff107ee6e50affa984b4f0db59d7ca9e9f1ff84c35bc26f36af9e835d1f  web/dist/apple-touch-icon.png
```

## index.html links + no ANCHOR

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

`web/index.html:7` now reads `<!-- P42-01: PROBE favicon = owner-supplied green
broken-ring mark (web/public/favicon*) -->`. The new SVG has
`role="img" aria-label="PROBE"`, `id="probe-glow"`, and stroke `#9dff84`; no ANCHOR
mark/aria-label and no P41-10 cyan-P gradient (`#0b7f99`/`probe-mark`) remains.

## Web build

```
$ cd web && npm run build
> probe-web@1.0.0 build
> tsc && vite build

vite v5.4.21 building for production...
✓ 1825 modules transformed.
dist/index.html                   1.05 kB │ gzip:   0.49 kB
dist/assets/index-BP4srehx.css   31.92 kB │ gzip:   6.35 kB
dist/assets/index-ulhSQ9sr.js   379.12 kB │ gzip: 106.18 kB
✓ built in 19.99s
```

## Tests

```
$ cd web && npx vitest run
 ✓ src/p42_01_favicon.test.ts (3 tests) 38ms
...
 Test Files  18 passed (18)
      Tests  103 passed (103)
   Start at  10:00:55
   Duration  37.26s
```

The P42-01 cell checks all six assets exist in `web/public` and `web/dist`, both
`index.html` files link all six, neither `index.html` contains `ANCHOR`, and the SVG
carries `aria-label="PROBE"` + `probe-glow` + `#9dff84` with no ANCHOR wording and no
P41-10 cyan-P marker.

## Built binary serves the owner mark

Built `/opt/data/tmp/probe123/P42/probe-p4201` (17,944,330 B; sha256
`c0b2840ee7bc436969786c418a227d36b8eea29f7f7f5b49c7791835f3169b26`), started with
`serve --addr 127.0.0.1:7844 --token *** --admin-password adminpass --allowed-cidr
0.0.0.0/0`. Unauthenticated requests:

```
$ curl -sS -D hdr -o ico http://127.0.0.1:7844/favicon.ico
HTTP/1.1 200 OK
Accept-Ranges: bytes
Content-Length: 7536
Content-Type: image/vnd.microsoft.icon
Referrer-Policy: no-referrer
...
c91ea3b0565c858dd084ab4a53987fc6cd8f885f166d4359bf37894c66dfca93  p4201_favicon.ico
```

All six assets return 200 with the expected content type and match `web/public`:

```
favicon.ico            200  Content-Type: image/vnd.microsoft.icon  7536 B  sha c91ea3b0…
favicon.svg            200  Content-Type: image/svg+xml             1600 B  sha 146c7933…
favicon-16x16.png      200  Content-Type: image/png                  897 B  sha ddf497dc…
favicon-32x32.png      200  Content-Type: image/png                 2319 B  sha 55536691…
favicon-48x48.png      200  Content-Type: image/png                 4146 B  sha 187e9b94…
apple-touch-icon.png   200  Content-Type: image/png                24240 B  sha 379bbff1…
GET /                  200  index carries lines 8-14 icon links
```

Server log confirmed `[ui] embedded frontend registered at /` and
`[server] starting on 127.0.0.1:7844`.

## Open item

No open item for the unit; the owner's green broken-ring mark is committed to `main`
and served by the freshly built probe binary. Deployed OVH/radxa instances pick up the
new assets on the next release/cutover (no deployment was performed in this unit).
