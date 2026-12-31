# P41-12 — graph legibility for the small fleet

unit: P41-12
owner: coder=build
reviewed_by: pending-review
verdict: PASS
verdict_sha_of_head: 85f930bfbf57d44d257ef5eb9e1bc4f73e5b2603
sha: 85f930bfbf57d44d257ef5eb9e1bc4f73e5b2603

**Commit:** 85f930bfbf57d44d257ef5eb9e1bc4f73e5b2603

Repo: `/opt/data/workspace-operative/probe`, branch `main`, pushed to
`https://github.com/falke-ai-circuit/probe.git` (`a15c82b..85f930b`).

P41-12 fixes gate item (3) of P41-08 (`77611a5252bd05a869d61cc3291ed9358f060289`):
force layout and the zoom control passed, but the small fleet rendered at
CTM 0.5752 with an 8 px label bbox at the default 100% view. The existing
0.75/0.6 scale floors in `topologyLayout.test.ts` were only exercised by the
12- and 30-node fixtures.

## Code changed

- `web/src/components/topologyLayout.ts` — added `fitTopologyScale(layout,
  width, height)`: per-axis extents (`2 * (maxAbsX + RING_LABEL_ROOM)` and
  `2 * (maxAbsY + RING_LABEL_ROOM)`), `FIT_MARGIN = 24`, node-count floor
  `SMALL_GRAPH_FIT_FLOOR = 0.75` at `SMALL_GRAPH_NODE_LIMIT = 12` nodes and
  `LARGE_GRAPH_FIT_FLOOR = 0.6` above, capped at `MAX_FIT_SCALE = 1.4`.
  The deterministic concentric-ring placement, sorting and parent-before-child
  ordering are untouched.
- `web/src/components/TopologyGraph.tsx` — the fit `useMemo` now delegates to
  `fitTopologyScale` instead of fitting one bounding circle
  (`2 * (outerRadius + 76)`) with a 0.25 floor. Main labels are
  `LABEL_FONT_SIZE = 13` (was 11), sub-labels `SUB_FONT_SIZE = 10` (was 9),
  status/uplink text `STATUS_FONT_SIZE = 9` (was 8). Persisted zoom
  (`localStorage['probe_topology_zoom']`) and the zoom buttons are unchanged.
- `web/src/components/topologyLayout.test.ts` — added the live 6-node fixture
  case (`topology_ovh_live.json`) asserting `fitTopologyScale(layout, 1128,
  338) >= 0.75` and `fitTopologyScale(layout, 900, 340) >= 0.75`; the helper
  now calls the exported `fitTopologyScale` rather than reimplementing the fit.
- `web/dist/` — rebuilt production bundle (`index-DzoAcC7G.js`, 379,659 B,
  `index-BP4srehx.css`, 31,920 B); `index-ulhSQ9sr.js` removed.
- `CHANGELOG.md` — P41-12 entry under `### Fixed`.

## Tests

- `npx vitest run src/components/topologyLayout.test.ts --reporter=basic`
  → **25 passed** (includes the new 6-node floor assertion).
- `npx vitest run src/components/TopologyGraph.nav.test.ts` → **6 passed**.
- `npx vitest run src/components/TopologyGraph.p3019.test.ts` → **4 passed**.
- `npx vitest run src/components/TopologyGraph.render.test.ts` → **8 passed**.
- `npm run build` (`tsc && vite build`) → exit 0, `✓ 1825 modules
  transformed`, `✓ built in 53.10s`.
- No `__tmp_p4112*.test.ts` scratch files remain; `git status -sb` is clean.

## Built artifact and live proof

Built from `85f930bfbf57d44d257ef5eb9e1bc4f73e5b2603` with
`GOROOT=/opt/data/sdk/go1.25.0-stock`, `CGO_ENABLED=0`, `GOOS=linux
GOARCH=amd64`, `-trimpath -buildvcs=true`, `-ldflags "-s -w -X
github.com/falke-ai-circuit/probe/internal/version.Semver=1.20.18"`:

```
probe-cli-amd64-85f930b
sha256 9a0b7937b167d3590e231312a4b8748293b1eb9aa1b1cc8186a2bb38e8e60add
12,771,512 bytes
--version: PROBE v1.20.18
```

Deployed to the OVH CT100 server container `operator-op01-probe-1-v12014`
(compose `/docker/operator-op01/docker-compose.yml`, backup
`.bak-p41-12`; bind line changed `probe-cli-amd64-88fd319:/app/probe:ro` →
`probe-cli-amd64-85f930b:/app/probe:ro`). Container `running healthy`;
`docker exec ... sha256sum /app/probe` returns `9a0b7937…`.

The bundled UI was loaded through the CT100 loopback relay at 1440×900
(`panel 1128×338`, the P41-08 gate box). Served index references
`assets/index-DzoAcC7G.js`; `GET /assets/index-DzoAcC7G.js` → HTTP 200,
379,659 B.

Measured in the browser on the built bundle at default zoom (zoom readout
`100%`, `localStorage['probe_topology_zoom'] == '1'`):

| measurement | before (P41-08 gate) | after (built 85f930b) |
|---|---|---|
| panel box | 1128 × 338 | 1128 × 338 |
| CTM at default 100% | **0.5752** | **0.9859** |
| main label font-size | 11 px | **13 px** |
| main label bbox height | **8 px** | **17 px** |
| node cluster bbox | 218 × 168 px | **357 × 258.1 px** |
| cluster position | collapsed in panel corner | x=688.9..1045.9, y=213.7..471.8; center (867.4, 342.8) vs panel center (837, 324) |
| node groups rendered | 6 | 5 live; 6-node fixture fit = **0.9190** at 1128×338 |

The live payload after the deploy currently has 5 topology nodes
(`server`, `radxa`, `dietpi-arr`, `gorproxmox`, `gorproxmox-443`), so the
rendered live CTM is 0.9859. The saved 6-node fixture used by the gate and by
the new test computes `fitTopologyScale(layout, 1128, 338) = 0.9190`
(`outerRadius = 175.43`, 6 nodes) — above the 0.75 floor asserted in the test.

## Invariants retained

- `probe_topology_zoom` is still the persisted key; live readback `"1"` at
  default and zoom readout `100%`.
- `computeLayout` remains deterministic (sorted ids, no randomness); ring
  membership, ring radius formulas and `parent-before-child` ordering are
  unchanged. The existing 25 topology layout tests, including parent-before-
  child checks, pass.
- The zoom control remains `− / 100% / + / Reset`; the fit change only changes
  the baseline fit fed into the existing zoom state.

## Residual / open items

- `relay/fwd-srv-073dd2f8/dietpi-arr` is currently `inactive` after the
  P41-12 server container recreation; this is the P41-11 relay client state,
  not a P41-12 code change. The live 6-node fixture measurement is provided
  by the committed fixture and test instead.
- The P41-11 residual remains: window capture through the framebuffer backend
  names a composited window with `501 PRIMITIVE_UNSUPPORTED`; screen/region
  capture is green. No P41-12 scope change.
