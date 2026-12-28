# P36-08 — X-SERVER ANNOUNCED CLIENTS ON EVERY DASHBOARD

unit: P36-08
workflow: wf_probe1
milestone: P36
owner: coder=X-SERVER ANNOUNCED CLIENTS ON EVERY DASHBOARD
repo: /opt/data/workspace-operative/probe (branch main)
base_head: d82451d (P36-07 gate of P36-06)
head_sha: 991e385a615a963095ee8dfa0be6e1b265a0982b
reviewed_by: pending
verdict: pending
verdict_sha_of_head: 991e385a615a963095ee8dfa0be6e1b265a0982b

## 1. Where the clients were, and what changed

Server side (already present, unchanged): `internal/server/topology_identity.go:724-756`
puts an advertised child on the peer node's `children` with `via: <peer id>`,
`active: true`, `forwarded: <peer's claim>`; the server dedupes within and across
sessions. The client that announced them is therefore in `/api/v1/topology`
already — nested under the peer/relay node.

Web side (changed):

- `web/src/components/topologyLayout.ts:29-35` — `TopologyNode` gains `origin`,
  `originName` (the other server/connection the client arrived through) and
  `forwarded` (the peer's own claim, read for display only).
- `web/src/components/topologyLayout.ts:415-434` — after the children flatten,
  clients are deduped by id (an announced client that ALSO has a live channel,
  or is announced by two peers, keeps ONE entry; the active copy wins) and
  every client whose parent is not this server is stamped `origin`/`originName`.
- `web/src/components/topologyLayout.ts:55-59, 444-452` — `TopologyData` gains
  `crossServer: TopologyNode[]` (the deduped origin-bearing clients), so the
  render no longer has to walk the tree to find them.
- `web/src/components/TopologyGraph.tsx:102-107` — a cross-server client's graph
  label carries `via <origin>` under the version line.
- `web/src/pages/Dashboard.tsx:12, 19-33` — the Dashboard now fetches `/topology`
  itself (same 5 s poll) and hands the SAME transformed document to
  `<TopologyGraph data={topo} />` (which already supported caller-owned data and
  stops its own poll), so graph and list cannot disagree.
- `web/src/pages/Dashboard.tsx:60-98` — new card `#cross-server-clients`
  "Clients via other servers (N)": one row per announced client — Client (link to
  AgentDetail), Origin server / connection (`originName`), Status
  (`StatusBadge` active/inactive — live status from the node's `active`),
  Path (`forwarded` | `announced`). Always rendered: with none announced the
  panel shows the empty-state sentence instead of disappearing (the panel is
  visible on a server that currently has none).

The peer node is not removed and direct clients keep no origin: asserted below.

## 2. Test cell — web/src/components/crossServerClients.test.ts (new, 126 lines)

Renders the REAL `Dashboard` (api mocked to the fixture payload) and reads the
DOM it emits.

    npx vitest run src/components/crossServerClients.test.ts
     ✓ src/components/crossServerClients.test.ts (4 tests)
     Test Files  1 passed (1)
          Tests  4 passed (4)

- D1 — the announced client (relay child, `via: radxa-e54c`) appears in the
  panel: one row, cells `edge-1 | radxa-e54c | ACTIVE | announced`.
- D2 — the same client id announced by two peers (`radxa-e54c` and
  `fwd-server-b`) renders ONCE in the panel and ONCE in the graph.
- D3 — the peer node `radxa-e54c` is still on the graph, `direct-1` unchanged,
  the graph text carries `via radxa-e54c`, and a direct client has no `origin`.
- D4 — `dataFromRaw` marks origin/originName, dedupes by client id, and leaves
  `relays` untouched (`['fwd-server-b','radxa-e54c']`).

Red against the pre-edit code: D1 has no goal here — `#cross-server-clients`
does not exist and `dataFromRaw` has no `crossServer`/`origin` before this unit,
so D1/D2/D3/D4 all fail at d82451d (no panel, no `via` label, `undefined`
origin). Measured shape of the pre-edit code: `grep -c crossServer` at d82451d
= 0.

## 3. Suite

    cd web && CI=true npx vitest run
      Test Files  13 passed (13)
           Tests  79 passed (79)     (was 12 files / 75 before this unit; +4 cells)
      Duration  6.04s
    cd web && npm run build
      dist/index.html                   0.44 kB
      dist/assets/index-BtwJUjoY.css   27.16 kB
      dist/assets/index-ZGVjav2C.js   367.64 kB
      ✓ built in 4.99s                       → exit 0
    Go untouched (no .go file in the diff) — no build/vet run needed

## 4. Screenshots (re-captured at full page height in P36-09F — F1 fix)

`/opt/data/tmp/probe123/P36/shots/p3608_Dashboard_before.png` — 1000×700, 23516 B, md5 5d86c576f4dd113af8ec2a1c71ae20e3
`/opt/data/tmp/probe123/P36/shots/p3608_Dashboard_after.png`  — 1000×700, 39935 B, md5 8ed281f31d8c78c0c0db37a850be95a2

Both are the same 1000×700 frame (headless Chromium, `--window-size=1000,700`,
full page), so the before/after pair compares at one height. The earlier pair
(780×380) cropped above the new card — that was F1 in the P36-09 gate.

Harness: hand-built DOM pages `p3608_Dashboard_{before,after}.html` using the
repo's real `index.css` (shots/p3606_after.css copy) — the P36-01/P36-06
precedent (browser-rendered DOM, not the live OVH deployment; unit was no-deploy).
The after harness's status cell uses the real `StatusBadge` markup
(`<span class="badge badge-green">active</span>` — see `web/src/components/
StatusBadge.tsx`), corrected in P36-09F; the prior `badge badge-active` class
does not exist in `index.css` and rendered as bare text.

Before (vision-inspected): header, Topology card with `radxa-e54c`, `operator`,
`edge-1`, `v1.20.14`, the solid relay line and the dashed line — NO `via` line,
NO card/table below the graph; the rest of the frame is empty background.
After (vision-inspected): same graph plus `via radxa-e54c` under `edge-1`, and
the card `CLIENTS VIA OTHER SERVERS (1)` with columns `CLIENT | ORIGIN SERVER /
CONNECTION | STATUS | PATH` and one row `edge-1 | radxa-e54c | active (green
badge pill) | announced`.

## 5. Commit

    991e385 P36-08: clients announced over another server's connection are first-class on every dashboard …

     web/dist/assets/index-BwIbHciS.js → index-ZGVjav2C.js | 182 ++---
     web/dist/index.html                                  |   2 +-
     web/src/components/TopologyGraph.tsx                 |   7 +-
     web/src/components/crossServerClients.test.ts        | 126 ++++
     web/src/components/topologyLayout.ts                 |  37 +-
     web/src/pages/Dashboard.tsx                          |  49 +-
     6 files changed, 307 insertions(+), 96 deletions(-)

Pushed to origin/main at 991e385.

## 6. Open item

Live measurement at `d82451d` on OVH (`/api/v1/topology`, operator token):
`radxa-e54c advertises=true advertised_children=0` and no relay children — the
peer currently announces ZERO clients, so on today's live OVH dashboard the
panel reads 0 / empty-state. The announce path is: the relay sends its
advertised snapshot at REGISTRATION (`internal/relay/relay.go:480`) and the
server's read loop accepts a later `advertised_children` frame
(`internal/server/relay_ws.go:1755`) but no sender of that later frame was found
in `internal/relay` — a peer whose clients connect AFTER registration may keep
reporting zero upstream. That is the server-side leg (Go) and is NOT part of
this web unit; flagged for a follow-up unit.

P36-08 PASS — /opt/data/tmp/probe123/P36/P36-08_CROSS_SERVER_CLIENTS.md · sha 991e385 · suite vitest 13 files/79 passed/0 failed, npm run build exit 0 (367.64 kB bundle), crossServerClients cell 4/4, Go untouched · open: live OVH peer radxa-e54c advertises 0 children; relay only sends its advertised snapshot at registration (internal/relay/relay.go:480), no re-advertise sender found — Go follow-up needed
