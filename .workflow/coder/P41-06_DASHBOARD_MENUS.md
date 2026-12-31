# P41-06 — Dashboard node menu is themed and offers open / remove / decommission

**Commit:** fe9aa3f48ab7f19d412be0b23d864150f7ed09f4
**reviewed_by:** reviewer
**verdict:** PASS
**verdict_sha_of_head:** fe9aa3f48ab7f19d412be0b23d864150f7ed09f4

## Owner item

Owner 2026-12-30: "clicking on client or server in dasboard still shows out of colour drop down menus and we
should be able to open server/cleitn window or remove or decomission it etc".

Implemented P41-01 spec D5 in `/opt/data/workspace-operative/probe` (main):
clicking a topology node opens a token-themed action menu instead of an unthemed/native
popover, with only the actions the node type allows.

## Changes

`web/src/components/ActionMenu.tsx`
- Added `MenuSurface`, a click-anchored fixed-position menu using the same `--menu-*`
  popover tokens as `StyledSelect`/`.kebab-menu-fixed`, viewport-clamped, closes on
  outside click and Escape. Existing `ActionMenu` kept intact.

`web/src/components/TopologyGraph.tsx`
- Replaced the node-click edit dialog with a `MenuSurface` action menu.
- Per-type action set:
  - root `server` — no open/remove/decommission; `Reconfigure All Agents…` remains.
  - peer `server` (`type:"server"`, e.g. `radxa`) — `Open Server Window` (navigates to
    `/agents/{id}` via `encodeURIComponent`) and `Remove Server`
    (`DELETE /api/v1/servers/{id}`).
  - `relay` — `Remove Relay` (`DELETE /api/v1/servers/{id}`).
  - `agent` (direct or relayed) — `Open Agent Detail` (encoded `<id>` route, keeps
    P31-152), `Reconfigure Agent…`, `Remove Agent`, `Decommission Agent`.
- Decommission requires a typed confirm (the displayed client name or the raw id);
  then posts `POST /api/v1/agents/{id}/revoke` and `DELETE /api/v1/agents/{id}` and
  reports both endpoints that answered.
- 409 `AGENT_CONNECTED` / `RELAY_CONNECTED` surfaces the typed code and
  "disconnect it first, then retry" instead of a dead click; any action failure shows
  the endpoint and typed error.
- Menu title uses the display name (`clientDisplayName`) per P41-04; the raw id stays
  on hover (`title`), and graph glyphs carry `data-node-id` for the per-type tests.

`web/src/api/client.ts`
- Added `revokeAgent(id)` (`POST /agents/{id}/revoke`) and `deleteServer(id)`
  (`DELETE /servers/{id}`).

`web/src/index.css`
- Added `.graph-node-menu` / `.graph-menu-*` rules using only the shared `--menu-*`,
  `--danger-*`, `--accent-*`, `--text*` tokens; no raw colour literals.

`internal/server/relay_delete.go`
- After a successful server/relay row delete, calls `s.RetireForwarder()` as required
  by D5 ("the forward-uplink wiring must be torn down by the same call"), so a
  decommissioned peer record cannot be re-adopted by an old link.

`web/src/components/TopologyGraph.nav.test.ts`
- Extended the P31-152 navigation cell and added P41-06 cells:
  per-type menu labels, 409 refusal text, remove success/report, typed-confirm
  decommission (revoke then delete), and peer-server remove endpoint.
- 6 tests pass.

`CHANGELOG.md`
- Added P41-06 entry under Unreleased / Fixed.

`web/dist/`
- Rebuilt production bundle: `index-ulhSQ9sr.js` 379.12 kB / 106.18 kB gzip,
  `index-BP4srehx.css` 31.92 kB / 6.35 kB gzip.

## Acceptance output

No native `<select>` in the graph:

```
$ grep -c '<select' web/src/components/TopologyGraph.tsx
0
```

Spec target test cell:

```
$ cd web && npx vitest run src/components/TopologyGraph.nav.test.ts
 ✓ src/components/TopologyGraph.nav.test.ts (6 tests) 401ms

 Test Files  1 passed (1)
      Tests  6 passed (6)
   Duration  2.65s
```

Full web suite:

```
$ npx vitest run
 Test Files  17 passed (17)
      Tests  100 passed (100)
   Duration  23.11s
```

Production build:

```
$ npm run build
vite v5.4.21 building for production...
✓ 1825 modules transformed.
dist/assets/index-ulhSQ9sr.js   379.12 kB │ gzip: 106.18 kB
dist/assets/index-BP4srehx.css   31.92 kB │ gzip:   6.35 kB
✓ built in 32.75s
```

Go surface (delete/revoke wiring + P41-04/P41-05 compatibility):

```
$ go test ./internal/server -run 'TestP3018|TestP4104|TestP3001|TestV1_ListAgents|TestV1_GetAgent' -count=1
ok  github.com/falke-ai-circuit/probe/internal/server  7.590s
$ go build ./...
GOBUILD_OK
```

Live OVH DELETE checks (spec D5 acceptance commands) could not be re-quoted from this
box: outbound `curl https://139.99.209.235` returns `http=000` (connection blocked from
the operator container), same open item carried from P41-04/P41-05. The UI actions and
endpoint paths are covered by the vitest cells above; deployed bundle still predates
P41-06 and the live DELETE checks remain an open deploy-time item.

## Files

- `web/src/components/ActionMenu.tsx`
- `web/src/components/TopologyGraph.tsx`
- `web/src/components/TopologyGraph.nav.test.ts`
- `web/src/api/client.ts`
- `web/src/index.css`
- `internal/server/relay_delete.go`
- `web/dist/index.html` + `web/dist/assets/index-ulhSQ9sr.js` + css
- `CHANGELOG.md`
