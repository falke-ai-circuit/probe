VERDICT FIX-FIRST P36-08 (cross-server announced clients) 991e385 vitest 13 files/79 passed/0 failed · build exit 0 · cell 4/4 green at head, 4/4 RED at d82451d · blocking: after screenshot does not show the new card

# P36-09 — GATE of P36-08 (X-SERVER ANNOUNCED CLIENTS ON EVERY DASHBOARD)

```
unit: P36-09
workflow: wf_probe1
milestone: P36
owner: reviewer=CROSS-SERVER-CLIENTS-GATE
reviewed_by: reviewer
verdict: FIX-FIRST
verdict_sha_of_head: 991e385a615a963095ee8dfa0be6e1b265a0982b
graded sha: 991e385a615a963095ee8dfa0be6e1b265a0982b (base d82451d; worktree clean; 6 files +307/–96)
child artefact: /opt/data/tmp/probe123/P36/P36-08_CROSS_SERVER_CLIENTS.md (6919 B)
repo: /opt/data/workspace-operative/probe (main)
measured: 2026-12-28
```

SHAPE: `SHAPE reuse web/src/components/topologyLayout.ts:dataFromRaw` — origin/crossServer derived inside the existing transform, reusing the existing `TopologyGraph data` prop (`TopologyGraph.tsx:114-118,151`) and the existing `StatusBadge` component; the only new code is fields on `TopologyNode`/`TopologyData`, one filter/sort block, one card in `Dashboard.tsx`, one `via` text line in `NodeShape`, and the cell file. No parallel helper, no second topology fetch.

## 1. Diff — verified from the hunks (not the child's summary)

`git show --stat 991e385` → 6 files, +307/–96: `web/dist/index.html`, `web/dist/assets/index-BwIbHciS.js → index-ZGVjav2C.js` (rename), `web/src/components/TopologyGraph.tsx` (7), `web/src/components/crossServerClients.test.ts` (126, new), `web/src/components/topologyLayout.ts` (37), `web/src/pages/Dashboard.tsx` (49). No `.go` file → Go untouched.

Clause-by-clause against the ask:

- `topologyLayout.ts:29-35` — `TopologyNode` gains `forwarded?`, `origin?`, `originName?`. ✓
- `topologyLayout.ts:424-437` (read in file) — `nameById` built from the top-level `nodes` (server payload name per id); `uniqueById` Map dedupes `agents` by `a.id` keeping the active copy (`!prev || (!prev.active && a.active)`); `serverId = serverNode ? String(serverNode.id) : 'server'`; every agent with `parent && parent !== serverId` gets `origin = parent`, `originName = nameById[parent] || parent`; `crossServer = uniqueAgents.filter(a => !!a.origin)`. ✓ dedupe by client id, origin + originName per client.
- `topologyLayout.ts:449-456` — return exposes `agents: uniqueAgents`, `crossServer`, `relays` untouched. ✓ (peer rows stay in `relays`; the walk no longer drops them — `relays` computed as before at `:416-420`).
- `TopologyGraph.tsx:101-107` — for `node.origin` only, a third `<text>` line `via ${node.originName || node.origin}`; `statusLabel` moved from `ly+28` to `ly+40` to make room. Peer and direct nodes keep their old labels. ✓
- `Dashboard.tsx:22-32` — `api.getTopology()` added to the existing `Promise.all` (same 5 s `setInterval`), `setTopo(dataFromRaw(raw))`; the same `topo` is passed to `<TopologyGraph data={topo} />`, so the graph and the list share one document. ✓
- `Dashboard.tsx:65-99` — card `id="cross-server-clients"`, title `Clients via other servers (N)`, table `Client | Origin server / connection | Status | Path`, cells `Link to /agents/<id>` name, `originName || origin`, `StatusBadge status={active ? 'active':'inactive'}`, `forwarded ? 'forwarded' : 'announced'`; empty-state sentence when count is 0; panel always rendered. ✓
- The status is the node's `active` from the payload (server sets `Active: true` for an advertised child, `topology_identity.go:749`), refreshed by the 5 s poll — live in the sense of the polled payload (see N2: the server's copy only refreshes when the peer re-advertises).

## 2. Cell — re-run by me, head and base

Head (`cd web && CI=true npx vitest run src/components/crossServerClients.test.ts`): 4 tests, all pass, as part of the full run below.

Base — scratch worktree at `d82451d` (`/opt/data/tmp/probe123/wt-p36-09`, head's test file copied in, node_modules symlinked):
```
× D1  no cross-server clients panel on the dashboard: expected null not to be null
× D2  expected +0 to be 1
× D3  expected [ '1 hop', '2 hops', 'operator', … ] to include 'via radxa-e54c'
× D4  crossServer list missing: expected undefined to be defined
Test Files 1 failed (1) · Tests 4 failed (4)
```
All four red at the base — the cell bites. `git grep -c crossServer d82451d -- web/src` → 0 files; at 991e385 → 3 files (6/3/3). Cell fixture is an announced child under two relays (`radxa-e54c`, `fwd-server-b`) with the same id plus a direct client `direct-1`; D1 asserts cells `edge-1 | radxa-e54c | active | announced`, D2 one row + one graph label `edge-1`, D3 `radxa-e54c` and `direct-1` still on the graph + `via radxa-e54c` present + `direct.origin === undefined`, D4 `crossServer.length === 1`, id, origin, originName, active, `relays === ['fwd-server-b','radxa-e54c']`.

## 3. Suite and build — my runs

```
cd web && CI=true npx vitest run     Test Files  13 passed (13) · Tests  79 passed (79) · Duration 6.12s
cd web && npm run build              ✓ 1822 modules transformed → ✓ built in 6.19s → BUILD_EXIT=0
  dist/assets/index-ZGVjav2C.js     367.64 kB │ gzip: 102.45 kB
  dist/assets/index-BtwJUjoY.css    27.16 kB
  git status --short -- web/dist → 0 (rebuilt bundle byte-matches the committed dist)
```
`grep -c "Clients via other servers" web/dist/assets/index-ZGVjav2C.js` → 1 (the card ships in the embedded bundle).

## 4. Screenshots — BLOCKING FINDING F1

Files present: `p3608_Dashboard_before.png` (71116 B) and `p3608_Dashboard_after.png` (54428 B), plus `p3608_Dashboard_{before,after}.html`. Harness HTML: after has `#cross-server-clients` (1 match) with row cells `<a href="#">edge-1</a> | <td class="mono">radxa-e54c</td> | <span class="badge badge-active">ACTIVE</span> | <td class="dim">announced</td>` and the graph's `via radxa-e54c` line; before has 0 matches for the panel — the HTML pair is right.

The PNGs are **780×380** (both, checked with PIL) and stop at the bottom of the graph card. I opened the after PNG (vision): it shows header, Topology card, nodes `radxa-e54c`, `operator`, `edge-1` with `v1.20.14` and `via radxa-e54c`, the relay line and the dashed line — **no "Clients via other servers" card, no status badge, no path cell, no row**. The card exists in the HTML but sits below the 380 px viewport crop.

The child artefact §4 (lines 97–100) states: "After: same graph plus `via radxa-e54c` under the client, and the 'Clients via other servers (1)' card listing `edge-1 | radxa-e54c | ACTIVE | announced`." The cited artefact/shot does not show that. Gate item 3 is failed as posed ("open them; confirm the after shot really shows the 'Clients via other servers' card with an origin label and a live status badge").

The DOM the cell renders at head does contain the card (D1 asserts the panel and its four cells; see §2/§3), so the defect is confined to the screenshot artefact, not the UI code — but the evidence asked for is the shot.

## 5. Owner's words against the delivered surface

"For wf probe it should be visible in ovh dashboard or in any server dashboard announced clients from another server connection."

- Visible on the dashboard: the panel is on `Dashboard.tsx` (the `/` landing page) and always rendered — empty-state sentence when 0, table rows when the payload carries announced children (§1, D1). A relay child in the payload (`via` set, not this server) is listed with its name, origin server/connection, status badge and path; the same client also keeps its `via <origin>` label on the graph (§1, D3).
- Any server dashboard, not OVH-only: the card is in the shared React `Dashboard`, built into the single bundle that `embed.go` embeds (`web/dist`), and `/api/v1/topology` is served per server (`api/client.ts:387`). Nothing in the diff is host- or peer-name specific (grep `991e385` for `139.99`/`100.73`/`radxa` in the changed source: only the test fixture names `radxa-e54c`/`fwd-server-b`). Any probe server with an advertising peer renders the same card.
- Peer node not hidden, direct clients unchanged: `relays` untouched (D4), D3 asserts `radxa-e54c` and `direct-1` are still graph labels and a direct client has no `origin`.

Live OVH state (explicitly not a gate failure of this web unit, per the brief): the child reports `radxa-e54c advertises=true advertised_children=0`, i.e. the panel reads 0 / empty-state on today's OVH dashboard until the peer announces children. I did not re-measure the live API (no-deploy unit; not required by the gate). The child's Go open item cites `internal/relay/relay.go:480` (snapshot sent in the registration frame — confirmed at :480 `Advertised: r.advertisedSnapshot()`) and `internal/server/relay_ws.go:1755` (`case "advertised_children":` — confirmed); `git grep advertised_children internal/relay` shows no send outside registration in the non-test relay code. So: announced clients are renderable and rendered by this unit; whether the live peer announces any is the booked Go follow-up.

## Notes (non-blocking)

- N1 — the cell fixture's announced ids are `relay/radxa-e54c/edge-1`; the dedupe is by raw id, so "announced AND connected live keeps ONE entry" holds only when the server emits the same id for both. It does: `topology_identity.go:738-740` skips an advertised child whose id is already in `seen` (the live channel copy wins). Test-only D4 comment is consistent with that.
- N2 — "live StatusBadge" = the node's `active` from the 5 s `/topology` poll; for an announced child the server stores `Active: true` at advertisement time (`topology_identity.go:749`), and with no re-advertise sender (the child's open item) that value does not change until registration again. Display is consumer-correct; the liveness of the value is the Go follow-up.
- N3 — dedupe tie-break when the same id appears twice ACTIVE keeps the first in walk order (`if (!prev || (!prev.active && a.active))`); if the same client is both a direct child of this server and announced by a peer at the same id, server-side `seen` already prevents both arriving, so web-side order does not surface today. Preferring `parent === serverId` would be a cheap belt-and-braces rule.
- N4 — `uniqueAgents` is sorted by id (`localeCompare`) before return, so the Dashboard graph node order is alphabetical rather than payload order; layout is position-derived, no existing test or label depends on order (79/79 green).
- N5 — the empty-state path (0 announced) is rendered but not asserted by the cell; the after-HTML shows the populated card only. Rendered in the same branch chain, non-blocking.
- N6 — harness links `p3606_after.css` (md5 17fa8007…, the post-P36-06 index.css) for both before/after; correct, the P36-08 change has no CSS and the dist CSS hash is unchanged (`index-BtwJUjoY.css`).

## Minimal fix list (blocking F1 only)

1. Re-capture `p3608_Dashboard_after.png` at full page height (or scroll to include the card) so the "Clients via other servers (1)" card with the `edge-1 | radxa-e54c | ACTIVE | announced` row is in the frame; keep the graph line visible in the same frame if possible. Re-capture the before shot at the same height for comparison.
2. Correct §4 lines 97–100 of `P36-08_CROSS_SERVER_CLIENTS.md` to match what the new shots show (or confirm once the shots show it).

No code change requested by this gate.

## VERDICT

**FIX-FIRST** — code and evidence of behaviour verified from disk: diff hunks match every child claim (crossServer derived in `dataFromRaw`, dedupe by id, origin/originName, Dashboard card with origin + StatusBadge + path on the same fetch as the graph, graph `via <origin>`, peer kept, direct clients unchanged, Go untouched); cell 4/4 green at head and 4/4 red at d82451d; vitest 13 files/79 passed/0 failed; `npm run build` exit 0 with bundle byte-match and the card string in `index-ZGVjav2C.js`; the surface is the shared embedded Dashboard, not OVH-only. One blocking evidence defect: the after screenshot is cropped at 780×380 and does not show the new "Clients via other servers" card that §4 says it shows (F1, fix list above). Live OVH peer announcing 0 children is the booked Go follow-up, not a gate failure of this web unit.

P36-09 FIX-FIRST — /opt/data/tmp/probe123/P36/P36-09_REVIEW.md · sha 991e385 · suite vitest 13 files/79 passed/0 failed, cell 4/4 at head and 4/4 red at d82451d, build exit 0 (bundle byte-match, card string present) · open: F1 after screenshot 780×380 cropped — does not show the "Clients via other servers" card (plus Go follow-up: live peer advertises 0 children)
