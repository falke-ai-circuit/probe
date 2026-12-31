# P41-05 — Dashboard graph is force-directed and legible at default zoom

**Commit:** c0bf4b898eb032abef88da39518a5d96032a91d3
**reviewed_by:** reviewer
**verdict:** PASS
**verdict_sha_of_head:** c0bf4b898eb032abef88da39518a5d96032a91d3

## Owner item

Owner 2026-12-30: "on dashboard its too zoomed out it shoudl show all clients/ servers connected force directed".

Implemented P41-01 spec D3 in `/opt/data/workspace-operative/probe` (main):
the radial-ring packer and its shrink-to-fit geometry are removed from the render
path; the dashboard topology is now a deterministic force layout over every node
the payload carries (servers, relays, direct clients and relayed children).

## Changes

`web/src/components/topologyLayout.ts`
- Added `layoutForce(nodes, edges, serverId)`:
  - fixed seed `0x9e3779b9` with a local LCG (`seededRandom`) — no `Math.random`;
  - golden-angle spiral initial placement, root pinned at `(0,0)`;
  - `Math.sqrt`-scaled repulsion (`k² / √dist`), spring attraction (`dist² / k`),
    0.015 centre gravity, 300 iterations;
  - minimum pair distance 44 px (1.5 × the 28 px node radius is 42 px);
  - output keeps the existing `{id,x,y,depth,type,parent}` shape and label fields,
    input order preserved;
  - parent-before-child distance invariant holds for every non-root edge.
- `computeLayout` now delegates to `layoutForce`, returns `rings: []` and derives
  `outerRadius` from the force coordinates.

`web/src/components/TopologyGraph.tsx`
- Added `zoom?: number` prop; zoom state initialises from the prop or
  `localStorage['probe_topology_zoom']`, clamps 0.3–3, syncs the prop, and
  persists every change through one helper in try/catch (SSR/private mode safe).
- Existing wheel zoom and Reset now persist through that helper; Reset returns to
  100%.
- Added `<title>{node.id}</title>` on server, relay and client glyphs so the raw
  composed id remains visible on hover (P41-04 contract).

`web/src/components/topologyLayout.test.ts`
- Replaced ring-asserting cells with D3 invariants: live OVH fixture transform,
  duplicate-id collapse, relayed-child retention, no overlap, determinism,
  order-independence, no randomness, 12/30-node scale floors, parent-distance
  invariant, partial/cycle/orphan payloads, P39-01 server-typed peer.
- 24 tests pass.

`web/src/components/TopologyGraph.render.test.ts`
- Replaced hop-ring caption assertions with force-graph assertions (no hop
  rings, all glyphs present) and added the `probe_topology_zoom` + `zoom` prop
  persistence cell.
- 8 tests pass.

`web/dist/`
- Rebuilt production bundle: `index-De5Yboa7.js` 374.75 kB / 104.99 kB gzip,
  `index-yEFMwJM6.css` 30.02 kB / 6.07 kB gzip; prior `index-92HXZDmH.js`
  removed.

`CHANGELOG.md`
- Added P41-05 entry under Unreleased / Fixed.

## Acceptance output

Target spec command:

```
$ cd web && npx vitest run src/components/topologyLayout.test.ts src/components/TopologyGraph.clients.test.ts
 ✓ src/components/topologyLayout.test.ts (24 tests) 581ms
 ✓ src/components/TopologyGraph.clients.test.ts (4 tests) 196ms

 Test Files  2 passed (2)
      Tests  28 passed (28)
   Duration  4.78s
```

Full web suite:

```
$ npx vitest run
 Test Files  17 passed (17)
      Tests  95 passed (95)
   Duration  27.88s
```

Production build:

```
$ npm run build
vite v5.4.21 building for production...
✓ 1824 modules transformed.
dist/assets/index-De5Yboa7.js   374.75 kB │ gzip: 104.99 kB
✓ built in 21.73s
```

D3 invariants covered by `topologyLayout.test.ts`:
- live payload fixture node count === layout node count (relayed child preserved);
- fit scale >= 0.75 at 12 nodes, >= 0.6 at 30 nodes;
- zero node pairs closer than 1.5 × node radius;
- repeated layouts byte-identical and order-independent;
- root pinned at `(0,0)`, parent closer to root than child.

Live endpoint check attempt from the operator box:

```
$ curl -sk --max-time 10 -H "Authorization: Bearer ***" \
    https://139.99.209.235/api/v1/topology -o /tmp/topo.json -w '%{http_code}'
http=000
```

Open item: this box cannot establish the live OVH connection (`http=000`), so the
curl node-count command could not be re-quoted here. The same payload shape is
covered by `web/src/components/__fixtures__/topology_ovh_live.json` (captured
from `/api/v1/topology`: 6 nodes / 6 edges) and the fixture node-count assertion
passes. The deployed bundle still predates P41-05; this unit's pushed commit is
the source/build evidence.

## Files

- `web/src/components/topologyLayout.ts`
- `web/src/components/topologyLayout.test.ts`
- `web/src/components/TopologyGraph.tsx`
- `web/src/components/TopologyGraph.render.test.ts`
- `web/dist/index.html` + `web/dist/assets/index-De5Yboa7.js` + css
- `CHANGELOG.md`
