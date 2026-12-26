# P36-02 — GATE of P36-01 (dashboard — clients as circles)

```
unit: P36-02
workflow: wf_probe1
milestone: P36 — DASHBOARD: CLIENTS AS CIRCLES
owner: reviewer=gate-of-dashboard-circles
reviewed_by: reviewer
verdict: PASS
verdict_sha_of_head: 89f3003
graded: commit 89f30031367edcbb503bdf17d6c62aadab02e5e2 (P36-01) in /opt/data/workspace-operative/probe main
artefact_of_unit: /opt/data/tmp/probe123/P36/P36-01_DASHBOARD_CIRCLES.md (3638 B)
repo_head_measured: c406af2 (P33-01R review commit). `git diff --stat 89f3003..HEAD -- web/` → empty; nothing between 89f3003 and HEAD touches web/, so the working tree measured here equals 89f3003 for web/.
measured_at: 2026-12-26T15:10:00Z (UTC)
```

## (1) Clients render as circles — PASS

`git show 89f3003 -- web/src/components/TopologyGraph.tsx` (+7/-2): only the client (fall-through `agent`) branch of `NodeShape` changed.
- `web/src/components/TopologyGraph.tsx:96-99` at 89f3003 — node `<g>` gains `data-node-kind="client"`; new core `<circle cx cy r={7} fill={color} fillOpacity={active ? 0.35 : 0.15} />`; outer `<circle r={22} strokeWidth={2} strokeDasharray={strokeDash}>` unchanged.
- Server branch `:49-59` (`halfW 34`, sharp corners, no `rx`) and relay branch `:71-80` (`rx={4}` rounded square) untouched; node type union is `'server' | 'agent' | 'relay'` (`topologyLayout.ts:27`), so the circle branch is client-only.
- No other file changed outside web/ (see (4)).

## (2) Render/test cell — PASS

Targeted (HEAD c406af2, web/ == 89f3003):
```
$ cd web && CI=true npx vitest run src/components/TopologyGraph.clients.test.ts
✓ src/components/TopologyGraph.clients.test.ts (4 tests) 89ms
Test Files 1 passed (1) | Tests 4 passed (4)
```
Full suite:
```
$ CI=true npx vitest run
Test Files 11 passed (11) | Tests 71 passed (71)
```
Red claim verified by running the same test file against pre-change code (detached worktree at e57d52e = 89f3003^, new test copied in):
```
× C1 … client drew 1 circle(s); want outer ring + core: expected 1 to be 2
× C2 … direct client drew 1 circle(s); want 2: expected 1 to be 2
× C3 … nested client drew 1 circle(s); want 2: expected 1 to be 2
× C4 … expected 1 to be 2
Test Files 1 failed (1) | Tests 4 failed (4)
```
Test content inspected: C1 asserts circles-only (no `rect`, no `polygon`), `circles.length === 2`, outer `stroke-width=2`, and `core.fill === outer.stroke`; C2/C3 assert 2 circles for the direct client and the `dataFromRaw` nested client; C4 asserts 2 circles, `stroke-dasharray=4,3`, label + `INACTIVE` text present, core fill == stroke. Cells bite.

## (3) Screenshot evidence — PASS

Files exist in /opt/data/tmp/probe123/P36/shots: before.png (24384 B), after.png (13477 B), before.svg, after.svg, before.html, after.html (md5 of the two PNGs differ).

SVG/DOM counts (parsed):
```
before.svg  circle 4  r22 2  r7 0  rect 3  data-node-kind=client 0
after.svg   circle 6  r22 2  r7 2  rect 3  data-node-kind=client 2
```
before.html/after.html diff: only the two client `<g>` blocks change — the after blocks carry `data-node-kind="client"` and the `r="7"` core circle; server rect (sharp, halfW 34) and both relay rects (`rx="4"`, one dashed inactive) identical; hop rings and edges unchanged.

Opened both PNGs: before shows two hollow green circle rings (client-1, direct-1) with dark empty interiors; after shows the same two circles with a filled green core dot (bullseye). Rect node count 3 in both. Matches the artefact's `circle_src 4 → 6, r7 0 → 2, rect 3` claim.

## (4) No unrelated layout change — PASS

`git show --stat 89f3003`:
```
web/dist/assets/index-CiifwtTc.js => index-B6Of0f-v.js | 2 +-
web/dist/index.html                                     | 2 +-
web/src/components/TopologyGraph.clients.test.ts        | 145 +++++
web/src/components/TopologyGraph.tsx                    |   9 +-
4 files changed, 154 insertions(+), 4 deletions(-)
```
No .go files. Fresh `npm run build` in a worktree at 89f3003: exit 0, `1822 modules transformed`, `dist/assets/index-B6Of0f-v.js 366.21 kB`, and the rebuilt `web/dist/index.html` + `index-B6Of0f-v.js` hash byte-identical to the committed blobs (48afbd44… / 8411391b…; worktree clean after build).

## Findings

None blocking. Notes (non-blocking):

- N1 The screenshots come from a harness page wrapping the component's DOM (the four-node fixture includes `client-1` instead of the test's relayed `eas1`); both PNGs were opened and show the claimed hollow → core difference, and the SVG counts match.
- N2 The client branch is the catch-all `else` (after server/relay); currently only `'agent'` reaches it, so a future third node type would silently inherit the circle glyph — not a defect of this change.
- N3 `web/src/components/TopologyGraph.render.test.ts:66` already pinned server rect / relay squares / agent circles; it still passes in the 71-test run.

## Verdict

PASS — clients paint the circle + filled core; the cell fails on pre-change code and passes after; screenshots show the change; build reproduces the committed dist byte-for-byte; no unrelated change. P36-01 may close on this verdict.
