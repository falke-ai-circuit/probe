# P41-04 — Relayed client naming (owner item 4)

**Commit:** 42d6c1c24fd07e40cab764b3f4d655fed7c49109
reviewed_by: reviewer
verdict: PASS
verdict_sha_of_head: 42d6c1c24fd07e40cab764b3f4d655fed7c49109

D4 decision applied: display alias, not an id rename. A relayed child's
operator-facing `name` follows the canonical relay/server parent
(`relay/radxa-e54c/dietpi-arr`); its registry/routing `id` remains the composed
`relay/<forwarder-link>/<agent>` string. No registry, policy, audit, route,
delete-prefix or identity row was rekeyed.

## Changes

- `internal/server/topology_identity.go`
  - `relayNodeFor` merge path rewrites every child's display `Name` from the
    canonical parent node's `Name` + the bare child name; `ID` is unchanged.
  - `relayChildDisplayName` derives the bare name by stripping either the
    session link prefix or the canonical parent prefix.
  - `relayedDisplayNames` builds the same canonical map for the agent list and
    detail responses.
- `internal/server/api_v1.go`
  - `GET /api/v1/agents` and `GET /api/v1/agents/{id}` apply the display alias
    to `name` while returning the unchanged `agent_id`.
- `web/src/components/TopologyGraph.tsx`, `Dashboard.tsx`, `Agents.tsx`,
  `AgentDetail.tsx`
  - keep `clientDisplayName()`/`name || id` rendering; raw id is exposed on
    hover via `title={id}` / SVG `<title>`.
- `internal/server/p4104_relayed_naming_test.go`
  - new `TestP41_04_RelayedChildNameFromPeer`: exact owner input
    `relay/fwd-srv-073dd2f8/dietpi-arr` → name
    `relay/radxa-e54c/dietpi-arr`, id unchanged; edge resolves to canonical
    parent; registry/API identity still keyed on composed id; list and detail
    API surfaces return the display alias.
- `CHANGELOG.md`: Unreleased Fixed entry.

## D4 acceptance — commands and output

```
$ go test ./internal/server -run 'TestP41_04_RelayedChildNameFromPeer' -count=1 -v
=== RUN   TestP41_04_RelayedChildNameFromPeer
    p4104_relayed_naming_test.go:61: relay/fwd-srv-073dd2f8/dietpi-arr -> relay/radxa-e54c/dietpi-arr
--- PASS: TestP41_04_RelayedChildNameFromPeer (0.17s)
ok  	github.com/falke-ai-circuit/probe/internal/server	0.177s
```

```
$ go test ./internal/server -run 'TestP41_04_RelayedChildNameFromPeer|TestP3001_|TestP3901_|TestP2309|TestV1_ListAgents|TestV1_GetAgent' -count=1
ok  	github.com/falke-ai-circuit/probe/internal/server	1.247s
```

```
$ go test ./internal/server -run 'TestP31162_|TestP3120_|TestP3130_|TestP31161_' -count=1
ok  	github.com/falke-ai-circuit/probe/internal/server	8.389s
```

```
$ go build ./... && go vet ./internal/server
# exit 0, no output
```

```
$ cd web && npx vitest run && npm run build
Test Files  17 passed (17)
     Tests  95 passed (95)
vite v5.4.21 building for production...
✓ 1824 modules transformed.
dist/assets/index-92HXZDmH.js   372.03 kB │ gzip: 103.82 kB
✓ built in 26.36s
```

The acceptance endpoint check is exercised in-process by the same test
(`GET /api/v1/topology` returns the canonical node with child
`id=relay/fwd-srv-073dd2f8/dietpi-arr`, `name=relay/radxa-e54c/dietpi-arr`;
`GET /api/v1/agents` and `GET /api/v1/agents/{encoded-id}` return the same
`name` and original `agent_id`). The live OVH endpoint still serves the
pre-P41-04 binary until the release binary is deployed.

## D4 addendum / non-contradiction checks

- Composed id unchanged: `p4104...test.go` asserts child `id ==
  relay/fwd-srv-073dd2f8/dietpi-arr`; registry `GetHealth(childID)` resolves
  the same row; API detail `agent_id` unchanged.
- `via` and edge resolve to the canonical peer node (`radxa-e54c`), not the
  forwarder alias; `assertEdgesResolve` passes.
- Existing `P3001_` topology identity, `P3901_` server-role, `P2309` via,
  P41-02/P41-03 and `TestV1_ListAgents`/`TestV1_GetAgent` tests pass.
- P39 UI is preserved (client display helpers untouched apart from `title`).

## Open item

- Live OVH/radxa binaries still predate this commit; deploy the rebuilt
  binary/bundle to make the external `curl /api/v1/topology` output show the
  new name. No code/schema blocker.
