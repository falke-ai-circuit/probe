# P36-16 — COMPOSED-ID PANEL LABEL (journey irregularity 2)

- unit: P36-16 (wf_probe1, milestone P36)
- owner: coder
- repo: /opt/data/workspace-operative/probe, main
- base: `f96bf2f` (P36-15G gate), commit `0944575`
- close header: reviewed_by: pending · verdict: pending · verdict_sha_of_head: 0944575

## 1. Cause (verified on disk)

`internal/relay/relay.go` advertised child `Name = clientID(relayID, name)` → `relay/<relayID>/<name>` (same as
its id), so the dashboard showed the composed id in the cross-server panel Client cell and in the graph label while
the Agents page shows the short name. Web-side display only; the wire name and the id are untouched.

## 2. Change (web/src only, no Go)

- `web/src/components/topologyLayout.ts:461` — new exported `clientDisplayName(node)`: returns the node name with the
  `<origin>/` prefix stripped (`relay/<origin>/…` or `<origin>/…`) ONLY when the name's origin segment equals the
  node's `origin` field; a mismatched or absent origin returns the full name unchanged. Node `id` is never altered.
- `web/src/pages/Dashboard.tsx:86` — panel Client cell now renders `{clientDisplayName(c)}`; the `<Link>` target
  still uses `encodeURIComponent(c.id)` (`/agents/relay%2Fradxa-e54c%2Fedge-1`).
- `web/src/components/TopologyGraph.tsx:36,8` — graph label uses `clientDisplayName(node)`; the `via <origin>` line
  under it is unchanged.
- `web/dist` rebuilt (`index-C9dvRMgr.js`, css unchanged `index-zQE7acMa.css`).

Wire contract untouched: no change to `internal/relay` (relay still advertises the composed Name); no Go file
touched.

## 3. Cell — `web/src/components/crossServerClients.test.ts`

Fixture now carries the real wire shape (`name: 'relay/radxa-e54c/edge-1'`). New cell **D5**:
- panel link text `edge-1`, href `/agents/relay%2Fradxa-e54c%2Fedge-1` (id link target unchanged);
- origin cell `radxa-e54c` intact;
- graph labels contain `edge-1` and `via radxa-e54c`, and NOT the composed `relay/radxa-e54c/edge-1`;
- helper: matching origin → `edge-1` (both `relay/<origin>/` and `<origin>/` forms); mismatched origin
  (`fwd-server-b` vs `relay/radxa-e54c/edge-1`) → the full id (no silent truncation); no origin (`direct-1`) →
  unchanged.

Mutation (panel cell reverted to `{c.name || c.id}`, one line, restored afterwards):
```
× D1 AssertionError: expected 'relay/radxa-e54c/edge-1' to be 'edge-1'
× D5 AssertionError: expected 'relay/radxa-e54c/edge-1' to be 'edge-1'
Tests 2 failed | 3 passed  → restored: 5 passed
```
So the cell is red at the pre-fix code and green at the fix.

## 4. Evidence — computed DOM text (harness over the built components)

```
PANEL_ROW_CELLS=["edge-1","radxa-e54c","active","announced"]
PANEL_LINK_HREF=/agents/relay%2Fradxa-e54c%2Fedge-1
GRAPH_LABELS=["1 hop","2 hops","operator","direct-1","radxa-e54c","edge-1","v1.20.14","via radxa-e54c"]
CROSS_SERVER_NAME=[{"id":"relay/radxa-e54c/edge-1","name":"relay/radxa-e54c/edge-1","origin":"radxa-e54c"}]
```
Pre-fix panel cell was `relay/radxa-e54c/edge-1` (mutation output above). No screenshot taken (DOM strings quoted).

## 5. Suite

```
cd web && CI=true npx vitest run  → Test Files 13 passed (13), Tests 81 passed (81)   (80 at base + D5)
npm run build                     → ✓ built in 12.62s; index-C9dvRMgr.js
go build ./... → exit 0;  go vet ./... → exit 0   (no Go file touched)
git show --stat 0944575: TopologyGraph.tsx +3, crossServerClients.test.ts +40, topologyLayout.ts +18,
                         Dashboard.tsx +4, dist/index.html 2, index-D3cEj7hH.js → index-C9dvRMgr.js
```

## 6. Open item

- `clientDisplayName` handles the `relay/<origin>/` and `<origin>/` prefix forms; any future advertised-id shape
  that encodes the origin differently (e.g. a double-composed `relay/a/relay/b/x`) is left whole by design —
  P36-16G may call that out as a follow-up if the wire introduces such ids.

## 7. Close

P36-16 PASS — /opt/data/tmp/probe123/P36/P36-16_COMPOSED_ID.md · sha 0944575 · suite web 13 files/81 passed, npm build exit 0, go build 0 vet 0 · open: only the two known prefix shapes are stripped; double-composed ids stay whole by design
