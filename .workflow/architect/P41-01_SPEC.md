```
unit: P41-01
workflow: wf_probe1
milestone: P41 — five reported probe defects, ONE spec
owner: architect=spec
repo: /opt/data/workspace-operative/probe (branch main)
head_at_spec: a3b81ce
verdict_sha_of_head: a3b81ce
reviewed_by: pending-P41-02
verdict: NEEDS-REVIEW
amended_by: P41-01 addendum (D4: encoded routes / existing rows / relay_delete prefix / identities kept working — explicit)
inputs: owner GR15 2026-12-30 (five verbatim reports, §0) · P39-01/02 (radxa as server, node type=server) · P39-05 gate (live OVH serves pre-P39-03/04 UI) · P31 topology identity notes
open: D1 causes not reproducible in code at a3b81ce — three of four layers proved working by probe (§1.1) and a fourth candidate added (§D1 candidate (d), the 409 CAPABILITY_MISSING gate, server_api.go:199-214 / api_v1.go:174-182, decided by row A1.0 before any code); the acceptance cell is a UI-level test, not an API call. D2 corrected by measurement: the X11 capture backend is ALREADY in the tree (capture_linux.go, //go:build linux, GetImage over the agent's x11Conn) — the live failures are headless Linux clients (typed PRIMITIVE_UNSUPPORTED / reason noBackend, geometry_linux.go:71-88) and the stale deployed build (P39-05), so the change is capability truth + error vocabulary, not a new backend. D3 force layout is a replacement of the layout engine, not a tweak.
```

# P41-01 — five reported defects, one spec

Owner (GR15) verbatim, 2026-12-30:

```
1) "i cannot operate client that is forwarded from radxa to ovh ( it opens but no terminal nor filesystem is visible )"
2) "screenshots on probe dont works on any client"
3) "on dashboard its too zoomed out it shoudl show all clients/ servers connected force directed"
4) "relayed client is named relay/fwd-srv-073dd2f8/dietpi-arr for example but it should be named relay/radxa-e54c/dietpi-arr not some meaningless hash"
5) "clicking on client or server in dasboard still shows out of colour drop down menus and we should be able to open server/cleitn window or remove or decomission it etc"
```

Spec only; no code, no host change. Citations at `a3b81ce`. D1..D5 below, each: root-cause location (file:line), change, risk,
re-runnable acceptance check.

---

## D1 — relayed client is not operable in the UI

**Reported:** opens, but no terminal and no filesystem.

**Measured at `a3b81ce` — three of four layers WORK, quoted:**

| layer | probe | result |
|---|---|---|
| router param | `node -e` with the repo's react-router-dom 6.26: `matchRoutes([{path:'/agents/:id'},{path:'*'}], '/agents/relay%2Ffwd-srv-073dd2f8%2Fdietpi-arr')` | `{"route":"/agents/:id","params":{"id":"relay/fwd-srv-073dd2f8/dietpi-arr"}}`; the un-encoded form matches `*` |
| Go mux | `/opt/data/sdk/go1.23.12/bin/go run` a 15-line mux probe with `POST /api/v1/agents/{id}/exec` | `/api/v1/agents/relay%2Ffwd-srv-073dd2f8%2Fdietpi-arr/exec` → `MATCHED id="relay/fwd-srv-073dd2f8/dietpi-arr"` status 200; un-encoded → 404 |
| UI calls | `web/src/api/client.ts:94-190`: every call is `encodeURIComponent(id)` | encoded |
| tab render | `web/src/pages/AgentDetail.tsx:17-29` (`tabs`), `:101-102` (`activeTab === 'Terminal' && id && <TerminalTab …>`) | unconditional; the same code in the deployed-era file at `39e95d9` (grep of `git show 39e95d9:web/src/pages/AgentDetail.tsx`) |
| navigation | `TopologyGraph.tsx:421`, `Dashboard.tsx:86`, `:156`, `Agents.tsx:136`, `:152` all `encodeURIComponent` | encoded |

So the composed id reaches `AgentDetail` intact, the route matches, the API resolves `relay/<link>/<name>`
(`internal/server/relay_routes.go:272-307` `resolveAgentTransport` → relay route), and the tab is rendered whenever `id`
is present. **The live symptom is therefore not reachable from the source at `a3b81ce`; the remaining candidates are (a)
the browser URL carries the UN-encoded path (react-router `*` → `<Navigate to="/" replace/>`, `App.tsx:48`), (b) a stale
deployed bundle, (c) a tab that renders an empty body because the request failed and the error is swallowed, (d) a typed
409 the tab prints as nothing.**

**Candidate (d), measured location:** the capability gate — `internal/server/server_api.go:199-214` refuses
`exec{as:"SYSTEM"}` on `registry.GetHealth(agentID).Capabilities` via `hasCapabilityStrict`; `api_v1.go:174-182`
reformats any body containing `"lacks required capability"` into `409 CAPABILITY_MISSING` with
`{"agent_id":…,"ran":false,"exit_code":null}`. `fs-list` (`api_v1.go:353`) and `capture` (`:385-386`) ride the same
`v1WrapAgentHandler` (`:154-168`, `agentID := r.PathValue("id")` at `:156`). `capabilities_elevation.go:28-31`
(`defaultCapabilities`) includes `"exec"`, `"filesystem"`, `"capture"` — so if the relayed registry row carries that
list, the gate passes and (d) is excluded; if the relayed registration writes an empty list, the gate refuses
everything and the symptom is exactly "it opens but no terminal nor filesystem". A relayed row's capability list is
UNMEASURED here — row A1.0 reads it before any code is written. `resolveAgentTransport`
(`relay_routes.go:272-307`) resolves the composed id through `s.conns[agentID]` or `relayRouteFor(agentID)`; a miss is
`missingRouteError` (`:311-318`) `RefusalRouteGone` "no route: not in the direct conn-map and no relay channel carries
it" — the other answer A1.0 can return.

**Change (three small, each removable-one-at-a-time):**

1. **C-1a route accepts both spellings** — `web/src/App.tsx:36` `path="/agents/:id"` → keep it, and add
   `path="/agents/*"` rendering the same `AgentDetail`. `AgentDetail` reads the id through one helper
   `useAgentId()` in `web/src/api/agentId.ts` (new, 10 lines): `decodeURIComponent` of the raw remainder, exactly once.
   Deterministic for encoded and un-encoded URLs (probe above: the un-encoded form currently lands on `*`).
2. **C-1b no silent empty body** — `AgentDetail.tsx:101-110`: every tab renders inside the same wrapper and, when a tab's
   first request fails, the pane shows the typed error (the pattern `FilesTab.tsx:32` already uses: `setError(...)`).
   Terminal tab: `TerminalTab.tsx:34-38` — on `ApiError`, print `code + message` (not the raw `.message` only).
3. **C-1c the acceptance cell is a UI cell, not an API call** — new `web/src/pages/AgentDetail.relayed.test.tsx`
   (vitest + @testing-library, mount `AgentDetail` under `MemoryRouter initialEntries=['/agents/relay%2Ffwd-srv-073dd2f8%2Fdietpi-arr']`
   with a mocked `fetch` returning `{"ok":true,…}`): asserts (i) the composed id reaches `/api/v1/agents/relay%2F…/exec`
   in the captured URL, (ii) the Terminal `<input placeholder="Enter command…">` and the Files pane are in the DOM.
   Same test with the un-encoded entry asserts the page still renders (C-1a).

**Risk:** the un-encoded route opens a path that now exists for every composed id; the helper normalises exactly once
(no double-decode). Nothing on the server changes.

**Acceptance (re-runnable):**
```
# A1.0 — decides which candidate is live, run BEFORE any code, output in the unit close:
curl -s -X POST -H "Authorization: Bearer $TOKEN" \
  "https://139.99.209.235/api/v1/agents/relay%2Ffwd-srv-073dd2f8%2Fdietpi-arr/exec" \
  -d '{"command":"hostname"}' | jq -c '{ok,code:.error.code,msg:.error.message}'
#   ok:true                    → (d) excluded, the API half works today (candidate (a)/(b)/(c) stand)
#   code CAPABILITY_MISSING    → (d) is live: the relayed row's capability list must be written from the relayed hello
#   code REFUSAL_ROUTE_GONE    → the route key is not the composed id; resolveAgentTransport's key is the defect
curl -s -H "Authorization: Bearer $TOKEN" \
  "https://139.99.209.235/api/v1/agents/relay%2Ffwd-srv-073dd2f8%2Fdietpi-arr/capabilities" | jq -c '.data.capabilities'
```
```
cd web && npx vitest run src/pages/AgentDetail.relayed.test.tsx     # ok, 2 cases
curl -s -o /dev/null -w '%{http_code}\n' -H "Authorization: Bearer $TOKEN" \
  -X POST https://139.99.209.235/api/v1/agents/relay%2Ffwd-srv-073dd2f8%2Fdietpi-arr/exec -d '{"command":"hostname"}'
# → 200, and body {"ok":true,…,"stdout":"DietPi-NAS\n","exit_code":0}   (the API half is already true today)
```
AND the redeploy of the built bundle to OVH (P39-05 open item: live OVH serves a pre-P39-03/04 UI — the operator's
browser is NOT running the `a3b81ce` bundle). A fix proven in vitest but not deployed leaves the report true.

---

## D2 — screenshots fail on every client

**What the path is, measured at `a3b81ce`:** `POST /api/v1/agents/{id}/capture` (`api_v1.go:385-386`,
`v1WrapAgentHandler("capture", s.handleAgentCapture)`) → agent `handleCapture` (`internal/agent/capture.go:217`) →
backend choice at `capture.go:276-310`:

    capture.go:278   if a.usesPlatformDisplayCapture() {
    capture.go:304   frame, err := seam.Capture(capturePlan{Ref: ref, Kind: kind, Window: winID, Rect: rect})
    capture_display.go:28-35  usesPlatformDisplayCapture(): runtime.GOOS != "linux"  → platform.CaptureDisplay (BitBlt / screencapture)
    capture_linux.go:1-40     //go:build linux — the X11 backend is ALREADY in the tree (GetImage over the agent's own
                              x11Conn, x11GetImage = 73, _NET_WM_CM_S0): "Linux reads through the same X11 connection
                              its tree/geometry path uses" (capture_display.go:24-26)
    capabilities_elevation.go:28-31  defaultCapabilities includes "capture" — the capability gate at
                              server_api.go:199-214 is NOT what refuses capture

**Root cause — a headless Linux client has no display, and the refusal is typed, not a bug:**
`internal/agent/geometry_linux.go:71-88` (`noBackendFor`): when no X11 display is available the agent answers
`ErrPrimitiveUnsupported` with `"capture: context %q has no display to capture; no X11 display is available and this
build's capture backend is X11 only"`, `reason: noBackend`. So on every headless Linux client (dietpi, radxa's
containers, CTs — i.e. "any client" in this fleet) capture cannot work by construction, and on Windows it does
(P31-171R: `capture` on Windows worked). The P31-171R record of `501` / `503 "streaming requires a display capture
tool (import or scrot not found)"` is the DEPLOYED OLDER build on `radxa-e54c` (1.20.13-era stream path); at
`a3b81ce` there is no `import`/`scrot` lookup anywhere in `internal/` (grep: 0 non-test hits) — the tool-name path in
that message is gone.

So there are two separate operator facts behind "screenshots dont work on any client":

- R1 — headless Linux clients have no display: today that is a typed refusal (`ErrPrimitiveUnsupported`, `noBackend`)
  that `ScreenTab.tsx` shows as a raw message, and the tab keeps offering a Screen button as if it could work.
- R2 — the deployed agent/UI on the fleet is older than `a3b81ce` (P39-05: live OVH serves a pre-P39-03/04 UI; the
  `radxa-e54c` agent answers with the tool-name 503). A fix that lives only in `a3b81ce` is not on the clients.
- R3 (UNMEASURED) — whether a relayed capture result (a whole image) crosses the relayed endpoint frame door
  (`relay_ws.go:909` composed-channel door, `:1203` registered-channel door) at full size, and whether the
  `stream-frame` poll over a composed id works. The stream-frame path for a composed id is covered by
  `internal/server/p31162_relayed_stream_frame_test.go:128-140` (percent-encoded route) — that covers the ROUTE, not
  the payload size.

**Change (do NOT add an X11 backend — it already exists):**

1. **Capability truth, so the button stops lying.** The agent's advertised capability list must drop `capture` when
   `usesPlatformDisplayCapture()` is false AND the X11 connection cannot be opened (one `Available()` probe on the
   seam / on the display-open path, `capture.go:289` `openContextDisplay`). The elevated-set list
   (`capabilities_elevation.go:28-31`) is not edited — the availability answer is applied at
   `a.advertisedCapabilities()` (`agent_sec.go:737`). A client that cannot capture then reads
   `capabilities` without `capture`, and the capability gate at `server_api.go:199-214` refuses in milliseconds.
2. **One error vocabulary in the UI.** `ScreenTab.tsx:41,110` renders `ApiError.code` verbatim
   (`PRIMITIVE_UNSUPPORTED` with `reason: noBackend`, `CAPABILITY_MISSING`, `NO_FRAME`, `AMBIGUOUS_STREAM`) and stops
   the poll on the first two; `NO_FRAME` keeps waiting (P31-169 behaviour, `:78-110`). The Screen tab is disabled with
   the reason line when the capability is absent (the D1 C-1b tab gate shares this code).
3. **R2 is a deploy row, not a code row**: rebuild + redeploy agent and web bundle (the release cut named in
   Cross-cutting). Without it the fleet still runs the tool-name build.
4. **Headless is answered honestly, not papered over.** A virtual display (Xvfb) or a DRM/portal backend is OUT of
   scope for P41 and named here so the absence is deliberate.
5. **R3**: if A2.4 fails, the relayed frame door carries the capture result at full size, or the refusal is typed and
   the UI says so; the frame size in bytes goes into the close report.

**Risk:** conditional `capture` in the capability list changes a value operators compare across versions — the list
becomes per-client truth, which is what the gate always assumed. A relayed image frame is large; its size must be
MEASURED (A2.4) before any relayed-door change, not after.

**Acceptance:**
```
# per client — one direct Windows, one direct headless Linux, one relayed:
curl -s -H "Authorization: Bearer $TOKEN" "https://139.99.209.235/api/v1/agents/<escaped id>/capabilities" | jq -c '.data.capabilities'
#   → lists "capture" iff the client has a display
curl -s -X POST -H "Authorization: Bearer $TOKEN" "https://139.99.209.235/api/v1/agents/<escaped id>/capture" -d '{}' \
   | jq -c '.ok, .error.code, .error.message'
#   → display client: ok true; headless: ok false + CAPABILITY_MISSING (gate) or PRIMITIVE_UNSUPPORTED (no display)
#     — never a 200 with empty pixels
go test ./internal/agent -run 'TestP41_02_CaptureAvailability' -count=1            # seam available → capability present + ok;
                                                                                   # seam unavailable → capability absent + typed refusal
go test ./internal/server -run 'TestP41_02_RelayedCaptureFrame' -count=1           # A2.4 — composed-id relayed frame, size recorded
cd web && npx vitest run src/components/agent/ScreenTab.test.ts                    # PRIMITIVE_UNSUPPORTED/CAPABILITY_MISSING shown,
                                                                                   # poll stops; NO_FRAME keeps polling
```

---

## D3 — dashboard graph too zoomed out; must be force-directed, all clients and servers

**Current shape (file:line):** `web/src/components/topologyLayout.ts:300-360` — `depthOf` computes a depth per node
(`depth = parent depth + 1`) and `:280-340` packs nodes into concentric rings by depth; `TopologyGraph.tsx` then
shrinks the SVG to fit the viewport (the "zoom" knob is a fit-to-view scale, not a user zoom). Every depth-2/3 node is
one ring further out, so the scale shrinks with each hop.

**Change:** replace the ring packer with a force-directed layout in the same module — new `layoutForce(nodes, edges)`
in `topologyLayout.ts` (deterministic: fixed seed, `Math.sqrt`-scaled repulsion, ~300 iterations, `O(n²)` is fine at
≤200 nodes), keeping `TopologyData` as the input and the output shape (`{id,x,y,depth,type,parent}`) as-is so
`TopologyGraph.tsx` and the 5 vitest files that import `dataFromRaw` keep compiling. Rules:
- every node the payload carries is a node in the layout — **all** connected clients and servers, including a
  `type:"server"` peer (P39-01) and relayed children (`topologyLayout.ts:402` flattening stays);
- min node distance / fixed initial radius so the default zoom shows the whole graph at ≥ the current font size
  (assert a **scale floor**: `viewBox` fit scale ≥ 0.75 at 12 nodes, ≥ 0.6 at 30);
- pin the root (`id:"server"`) at the centre, never let it drift;
- user zoom is the browser's (wheel) — a `zoom` prop on `TopologyGraph` with a reset, persisted per user in
  `localStorage['probe_topology_zoom']`.

**Risk:** layout tests (`topologyLayout.test.ts`, `TopologyGraph.clients.test.ts`, `…p3019…`, `…nav…`,
`…render…`) assert positions/rings — they must be rewritten against the invariants (no overlap, parent closer to root
than child, deterministic across runs), not against coordinates. Screenshot-level look is the owner's call: the
acceptance cell asserts scale + node count, not aesthetics.

**Acceptance:**
```
cd web && npx vitest run src/components/topologyLayout.test.ts src/components/TopologyGraph.clients.test.ts   # ok
# new case: layoutForce over the live payload fixture — node count === payload node count (no dropped relayed child),
# fit scale >= 0.6 at 30 nodes, zero node pairs closer than 1.5 × node radius, two runs byte-identical
curl -s -H "Authorization: Bearer $TOKEN" https://139.99.209.235/api/v1/topology | jq '.nodes|length'
```

---

## D4 — relayed client name: `relay/fwd-srv-073dd2f8/dietpi-arr` must read `relay/radxa-e54c/dietpi-arr`

**Where the hash comes from:** the composed id is built from the FORWARDER link id, not the peer id —
`internal/server/forward_uplink.go:12` ("server registers the forwarded agent as `relay/<link id>/<agent name>`");
the link id is generated per forward session (`forward_policy.go:343-350` `forwardLinkID`/`forwardLinkIDLocked`,
`fwd-srv-<8 hex>`), while the operator-facing peer name lives in `peerRecord.PeerID` (`servers.go:279-315`) and is
`radxa` on OVH today (P40-01 §6.3). The topology already merges the forward link onto the peer node by host-id and
exposes the alias (`aliases:["fwd-srv-073dd2f8"]`), but the CHILD's id keeps the hash.

**Decision — display alias, NOT a rename of the id.** The composed id is load-bearing in at least six places and none of
them can be rekeyed safely for rows that already exist:

| consumer | why the id must stay stable |
|---|---|
| registry row key + `forward_policy.go:963,1081` (filed id, policy lookup, forwarding decisions) | every policy and forward rule is stored against the composed id |
| `relay_delete.go:171` (`DELETE /api/v1/servers/{id}` prefix scan `relay/<link>/`) | deletes by prefix; a rekey orphans rows |
| `agent_identities.go:8-24,366` (identity + deny-list keyed on composed vs bare) | a renamed id is a NEW identity (re-enrollment, pins, denies) |
| `relay_routes.go` route map key; `agent_ward.go:39,111` (L3 record key `composedID()`) | the live channel's key is installed at handshake |
| `l3_terminus.go:66-77` (L3 AAD uses the composed id) | a different id = a different AEAD input = channel refused |
| existing registry rows / audit rows / topology `via` | historical |

So: **`id` unchanged; `name` (the display string) becomes the peer name.** Consequences kept working by
construction: encoded routes unchanged (the id is byte-identical — D1's mux probe), existing registry/audit/policy rows
unchanged, `relay_delete` prefix scan unchanged, agent identities unchanged. Server-side change: the topology node for a
relayed child sets `Name` from the canonical parent node's `Name` when the parent is a merged peer/server node —
`topology_identity.go:695-720` (`agentNode.Name = vc.agentID` is today the composed id) plus the edge/`via` stays the
link id. Concretely in `relayNodeFor` when `rs.metadata.ServerID`/alias merge resolves to a peer node with id `radxa`
(or `radxa-e54c` after the P39 migration), the child `Name` is `relay/<peer name>/<bare name>`, `ID` unchanged.
Web: `clientDisplayName()` in `Dashboard.tsx` (and the Agents/AgentDetail breadcrumb) reads `name` when it is present
and not equal to the id — it already prefers `a.name || a.agent_id` (`Agents.tsx:136`), so the change is on the server.

**Same rule for the id one day (not this unit):** if a rename is ever wanted, it is a rekey with a migration that
rewrites registry + policy + deny rows in one transaction and bumps the identity epoch; named here as the alternative
that was rejected, with the reason (six key surfaces, §above).

**Risk:** two different links can carry the same bare client name → the display name repeats while ids differ; the UI
must show the id on hover (`title={id}`). `aliases` and `via` keep the link id so `relay_delete` and the graph edges
still resolve.

**Acceptance:**
```
curl -s -H "Authorization: Bearer $TOKEN" https://139.99.209.235/api/v1/topology \
 | jq -r '.nodes[] | select(.id|startswith("relay/")) | "\(.id) -> \(.name)"'
# → relay/fwd-srv-073dd2f8/dietpi-arr -> relay/radxa-e54c/dietpi-arr   (id unchanged)
go test ./internal/server -run 'TestP41_04_RelayedChildNameFromPeer' -count=1     # ok
```

---

## D5 — node menu: themed, and it must open / remove / decommission

**Today:** the graph's node select renders a bare `<select>`-style menu — `P39-03` replaced 16 native selects with
`StyledSelect` (`web/src/components/StyledSelect.tsx`), but the topology node action menu is not one of them
(`TopologyGraph.tsx:405-425`: one button `open` + `navigate` at `:421`). Off-colour dropdowns = an un-themed
`<select>`/native popup outside the `:root` token set (`P39-03` record: "0 raw literals outside").

**Change:**
1. **menu surface** — `web/src/components/ActionMenu.tsx` (already exists) wrapped in `StyledSelect`'s popover
   tokens; no native `<select>` on the graph (`grep -c '<select' web/src/components/TopologyGraph.tsx` → 0).
2. **actions, per node type** — the menu offers only what the endpoint allows:

| node type | Open | Remove | Decommission |
|---|---|---|---|
| `server` (root, id `server`) | — (it is the page) | — | — |
| peer `server` (`type:"server"`, id `radxa`) | open the server window (`/agents/radxa`, the P30-16 host agent) | `DELETE /api/v1/servers/{id}` (`api_v1.go:564`, `relay_delete.go:161-213` — removes the peer record; the machine's server keeps running) | — |
| `relay` (link, e.g. `fwd-srv-…`) | — | `DELETE /api/v1/servers/{link}` (relay link row) | — |
| `agent` (direct or relayed) | `/agents/{id}` | `DELETE /api/v1/agents/{id}` (`api_v1.go:334`, refuses 409 `AGENT_CONNECTED` while live — `api_v1.go:662-670`) | `DELETE /api/v1/agents/{id}` after the caller disconnects it = the row is gone and the agent cannot re-register while its token is revoked; the decommission action therefore posts to the revocation surface **and** the delete |

**Decommission vs remove — the contract:** *remove* = drop the row/record now (`DELETE`; refused while live). *Decommission*
= stop the thing coming back: for an **agent**, revoke its identity (the deny list — `agent_identities.go:366`) then
delete the row; for a **server**, remove its peer record AND remove its uplink so it cannot re-adopt
(`relay_delete.go` already removes `servers.doc.Peers[id]`; the forward-uplink wiring must be torn down by the same
call — `RetireForwarder`, `forward_policy.go:383`). Decommission asks twice (typed confirm) and reports the endpoint
that answered.

**Risk:** `DELETE` on a live relay/agent returns 409 — the UI must show the typed code and offer "disconnect first"
rather than a dead click. Server decommission must not touch radxa's own `probe serve` (it is a record on OVH).

**Acceptance:**
```
grep -c '<select' web/src/components/TopologyGraph.tsx        # 0
cd web && npx vitest run src/components/TopologyGraph.nav.test.ts   # ok, incl. per-type action set
curl -s -o /dev/null -w '%{http_code}\n' -X DELETE -H "Authorization: Bearer $TOKEN" \
  https://139.99.209.235/api/v1/servers/fwd-srv-073dd2f8      # 404 after a decommission; 200/204 on a live relay row
curl -s -X DELETE -H "Authorization: Bearer $TOKEN" https://139.99.209.235/api/v1/agents/radxa
# → 409 AGENT_CONNECTED while the host agent is live (the menu must surface this, not a dead click)
```

---

## Cross-cutting

- **Nothing here contradicts P39-01/02:** the peer server node stays `type:"server"` (P39-01 §1.3); D4 reads the peer
  name from that same node; D5 gives the `type:"server"` node its own action row.
- **Nothing here contradicts the P31 relay identity notes:** the composed id stays `relay/<link>/<name>`
  (`topology_identity.go` P31-08/`relay_blind.go`), the peer name is a display `name`, and the alias/`via`/edge
  contract is unchanged.
- **Deploy is part of the fix for D1/D3/D5** — the live OVH bundle is pre-P39-03/04 (P39-05 open item). A UI fix that
  is not built and redeployed does not close the report.

## Open items

1. D1: the failing layer is not provable from source at `a3b81ce`; the first coder step is a browser capture of the
   network row for the relayed detail page (and whether the operator's browser is on the pre-P39 bundle).
2. D2: no new capture backend — the X11 seam exists at a3b81ce. The open work is the availability probe feeding the capability list and the UI error vocabulary, plus the release cut that puts the current build on the clients; a virtual display (Xvfb) for headless Linux is out of scope and named as such.
3. D3: force layout is a replacement engine; the five existing layout vitest files assert ring coordinates and must be
   rewritten to invariants.
4. D5: the revocation surface used by "decommission an agent" must be named by the coder (the deny-list API), since the
   brief here only fixes the contract.

P41-01 — /opt/data/tmp/probe123/P41/P41-01_SPEC.md · five defects, one spec · verified_by pending-P41-02
