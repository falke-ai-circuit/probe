# P42-07 — PROBE LOOK ROUND 2 documentation

unit: P42-07
owner: coder=build
reviewed_by: pending-review
verdict: PASS
verdict_sha_of_head: d3d71774444077303d2eca4eb6f7aa587f7b1a24
sha: d3d71774444077303d2eca4eb6f7aa587f7b1a24

**Commit:** d3d71774444077303d2eca4eb6f7aa587f7b1a24

Repo: `/opt/data/workspace-operative/probe`, branch `main`, pushed
`594afbb..d3d7177`.

Before / after SHAs:

- before: `594afbbe14e79ea82ef4153ce2f008ec75bd1f15` (HEAD at unit start)
- docs commit: `d3d71774444077303d2eca4eb6f7aa587f7b1a24`
- deployed rework code: `b8849b077eba75df8acc24d10c00d0f5d71c775a` (P42-04)

Diff stat (`git show --stat --oneline HEAD`):

```
d3d7177 P42-07: document look round 2 rework (P42-01R favicon, P42-02 theme/glows, P42-03 Terminus)
 CHANGELOG.md | 36 +++++++++++++++++++++++++++++-------
 1 file changed, 29 insertions(+), 7 deletions(-)
```

Docs only: `git diff --name-only` is `CHANGELOG.md`; no product code, web
assets or tests changed.

## Acceptance 1 — CHANGELOG entries for P42-01R, P42-02, P42-03

Added lines in the final `CHANGELOG.md` (line numbers from `nl -ba`):

```
    33	### Changed
    34	
    35	- **Operator-grade PROBE theme + restored dashboard glows** (P42-02): P39-03's ANCHOR-derived
    36	  rounded/Inter look is replaced by a tighter operator theme — `--radius: 3px`, calmer
    37	  hover/focus tokens, near-black green surfaces and PROBE green `--accent: #2ed66a` — while
    38	  keeping the ONE `:root` token architecture (0 raw colour literals outside `:root`). Dashboard
    39	  `.stat-card` / `.card` and the topology panel gain token-driven `--dashboard-glow` /
    40	  `--dashboard-glow-strong` halos; active graph nodes and edges use `--graph-node-glow` /
    41	  `--graph-edge-glow`. Its MANTLE-derived font choice was superseded by P42-03 below. Deployed
    42	  in P42-04 at `b8849b0` (`assets/index-Booq8t7_.css`, `assets/index-C8s5wcH2.js`).
    43	- **Self-hosted Terminus UI font** (P42-03): replaces the Inter / JetBrains Mono / Orbitron web
    44	  fonts with Terminus embedded in the repo — `web/public/fonts/Terminus.woff2` (30,936 B) +
    45	  `Terminus.ttf` (118,548 B) + GPL-2.0 licence — loaded by a local `@font-face` with no Google
    46	  Fonts CDN `@import`. `--font-sans`, `--font-ui`, `--font-mono` and `--font-display` all resolve
    47	  to Terminus while `code`/`kbd` stay on the mono token; legacy Inter/JetBrains/Orbitron names
    48	  are gone from the stylesheet. Deployed in P42-04 at `b8849b0`; the embedded binary serves
    49	  `/fonts/Terminus.woff2`.
```

P42-01R entry and the revised P42-01 wording:

```
    90	- **PROBE favicon is the owner-supplied green broken-ring mark** (P42-01, revised by P42-01R):
    91	  the P41-10 generated cyan P is retired. The initial P42-01 cut was revised by P42-01R — see the
    92	  P42-01R entry below for the shipped transparent green glowing set. `index.html` links all six
    93	  files; the built binary serves `/favicon.ico` as `image/vnd.microsoft.icon`.
    94	- **PROBE favicon reworked to a transparent green glowing radar mark** (P42-01R): supersedes the
    95	  initial P42-01 set. `web/public/favicon.svg` has no background rect or tile — a green (`#2dff70`)
    96	  broken ring plus inner curved stroke on a transparent canvas with a green glow; the matching
    97	  `favicon.ico` / 16 / 32 / 48 PNG / 180 px apple-touch set is byte-identical in `web/public` and
    98	  `web/dist`. Shipped `favicon.ico` 6225 B, `favicon.svg` 1424 B; `index.html` links all six; the
    99	  built binary serves `/favicon.ico` as `image/vnd.microsoft.icon`. Deployed in P42-04 at
   100	  `b8849b0`.
```

Evidence quoted from the brief / prior units: P42-04 deployed `b8849b0` with
`assets/index-Booq8t7_.css` / `assets/index-C8s5wcH2.js`, `favicon.ico` 6225 B +
`favicon.svg` 1424 B, `/fonts/Terminus.woff2`; P42-05 gate PASS.

## Acceptance 2 — P42-01 entry no longer claims a tile / opaque background

Lines 90–93: the P42-01 entry now says only that the initial cut was revised
by P42-01R and points to the P42-01R entry. It contains no `near-black`,
`opaque` or tile claim for the shipped favicon; the transparent mark is
described in the P42-01R entry at lines 94–100.

## Acceptance 3 — README.md

README does not name favicons, fonts, `web/public` or `index.html`; grep against
the final tree:

```
$ grep -niE 'favicon|font|terminus|webfont|web/public|index\.html' README.md
(no output, exit 1)
```

README.md is therefore left unchanged — there is no UI-assets/fonts section to
update. Its only web mention is the Flow WebUI overview, which names neither
assets nor type.

## Acceptance 4 — docs only

```
$ git show --stat --oneline HEAD
d3d7177 P42-07: document look round 2 rework (P42-01R favicon, P42-02 theme/glows, P42-03 Terminus)
 CHANGELOG.md | 36 +++++++++++++++++++++++++++++-------
 1 file changed, 29 insertions(+), 7 deletions(-)

$ git status --short
(clean)
```

## Acceptance 5 — committed and pushed; SHAs + diff stat recorded above

Pushed `594afbb..d3d7177` to `origin/main`. Before SHA
`594afbbe14e79ea82ef4153ce2f008ec75bd1f15`; docs commit
`d3d71774444077303d2eca4eb6f7aa587f7b1a24`; deployed rework code
`b8849b077eba75df8acc24d10c00d0f5d71c775a`. Diff stat is quoted in the header
and Acceptance 4.

Suite: not run — docs-only change, no product code/web assets/tests touched.

## Open item

CHANGELOG still carries the historical P39-03 / P41-10 lines (Inter + JetBrains
Mono; cyan-P favicon) as history; they are superseded by the P42 entries and
were intentionally left as record. P42-05 gate / P42-04 deploy already closed.
