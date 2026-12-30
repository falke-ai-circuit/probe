# P33-19 — RADXA AS SERVER GLYPH (owner ask)

- **Unit:** P33-19
- **Workflow:** wf_probe1 — Milestone P33
- **Owner:** coder=coder
- **Reviewed_by / reviewer:** reviewer (pending re-gate)
- **Verdict:** PASS
- **Commit:** 69379fbea1cce5d6cf6c232dbf4856005bc20ca2 (+ CHANGELOG 3fbcbac8ab13297a444b150c31c9f8d0ad1c2898)
- **verdict_sha_of_head:** 3fbcbac8ab13297a444b150c31c9f8d0ad1c2898
- **Repo:** /opt/data/workspace-operative/probe (main), record `.workflow/coder/P33-19_SHAPE.md`
- **Date:** 2026-12-30

Owner quote (GR15, 2026-12-29): 'also another thing radxa is shown wrong it should be hexa shape not circle since radxa is server all servers are hexa in probe in dashboart or topology'.

## What changed

- `internal/protocol/messages.go` — `AgentInfo.ServerRole bool json:"server_role,omitempty"`.
- `internal/agent/agent.go` Config `ServerRole`, `agent_sec.go` `agentInfoEnvelope` reports it.
- `cmd/probe/config.go` + `connect.go` + `main.go` — `"server_role": true` in agent config; supervisor auto-sets it when the same unified config starts `serve` (`startServe`), so a host running both is marked without an extra flag.
- `internal/server/registry.go` — `AgentRecord.ServerRole`; `Register(..., serverRole ...bool)` records the per-connection claim (an absent claim clears a stale one).
- `internal/server/server_ws.go`, `relay_ws.go` — 4 `Register` call sites pass `info.ServerRole`.
- `internal/server/topology_identity.go` — `TopologyNode.ServerRole json:"server_role,omitempty"`; relayed channel children copy it from the registry.
- `internal/server/api_v1_phase4.go` — agent node copies `agentInfo.ServerRole`.
- `web/src/components/topologyLayout.ts` — `TopologyNode.server_role?`; `dataFromRaw` carries `n.server_role === true`.
- `web/src/components/TopologyGraph.tsx` — server glyph is a six-point `<polygon>` hexagon for `node.type === 'server'` OR `node.server_role === true`; relay stays rounded `<rect rx=4>`, client stays circle.
- Tests: new `internal/server/p3319_server_role_test.go` (2 cells); P30-19 cells updated to hexagon contract + new radxa cell `TopologyGraph.p3019.test.ts` A1/A1b/A1c; render cell updated.

## Verdict table

| Row | Claim | Method | Evidence from disk | Verdict |
|-----|-------|--------|--------------------|---------|
| A1 | `/api/v1/topology` marks a node that runs probe serve with the server role (radxa-e54c row quoted) | Live OVH server (new binary from 69379fb) + radxa agent updated to new arm64 binary with `"server_role": true` in `/home/radxa/radxa-e54c.json`; topology read from CT100 against 127.0.0.1:7701 | `RADXA_NODE {"id": "radxa-e54c", "type": "agent", "server_role": true, "name": "radxa-e54c", "version": "1.20.18", "active": true, "forward_policy": "local"}`; agent record `{'agent_id': 'radxa-e54c', 'status': 'active', 'connection_started_at': '2026-12-30T00:57:42Z', 'server_role': True}` (new agent process, uptime 73 s at read); Go cells `TestP3319_TopologyMarksServerRoleAgent`, `TestP3319_RegisterResetsServerRoleOnClaim` PASS | PASS |
| A2 | Graph paints that node with the server glyph (hexagon) — component file:line + cell | Source + vitest DOM cells | `web/src/components/TopologyGraph.tsx:55` `if (node.type === 'server' \|\| node.server_role === true)` → `<polygon points={…6 points…}>`; `TopologyGraph.p3019.test.ts` `A1c: an agent that declared server_role paints the server hexagon (radxa case)` PASS; `A1` local server hexagon 6-point polygon PASS | PASS |
| A3 | server/relay/client stay distinguishable; P30-19/P36-01 cells updated and green | vitest `src/components/TopologyGraph` (4 files) | 4 files / 16 tests pass: server = 6-point polygon (1), relay = rounded rect rx=4 (2), client = circle + core (no rect/polygon); `TopologyGraph.render.test.ts` updated (polygon 1, sharp server rect 0), `TopologyGraph.clients.test.ts` unchanged and green | PASS |
| A4 | Suite counts: touched Go packages, web build, node cells | `go test ./internal/protocol ./cmd/probe ./internal/agent ./internal/server -count=1`; `npm run build`; `npx vitest run src/components/TopologyGraph`; `go vet`/`go build` | `internal/protocol` ok 1.502 s; `cmd/probe` ok 65.062 s; `internal/server` **ok 633.492 s**; `internal/agent` FAIL only the two P1402 input-timing cells under load (`TestP1402GapEchoTracksMeasuredInterval`, `TestP1402ConfiguredWindowSetsSpacing` — same family as the P1402DoubleClick flake, unrelated to P33-19); isolated rerun `-count=3` all 6 PASS (`ok .../internal/agent 1.739s`, EXIT=0). `go build ./...` EXIT=0, `go vet ./internal/server ./internal/agent ./cmd/probe ./internal/protocol` EXIT=0; targeted cells `ok .../internal/server 13.927 s` (21 cells PASS); web `npm run build` exit 0 (15.73 s, `index-CCp6W97x.js`); vitest 16/16. Logs: `/opt/data/tmp/probe123/P33/p3319_gotest.log`, `p3319_cells.log`, `p3319_webbuild.log` | PASS |

## Deploy notes (live verification)

- OVH server container `operator-op01-probe-1-v12014`: binary replaced with `/tmp/probe-p3319-amd64` (sha256 `4812fd38…`, built from 69379fb, chmod 755 before `docker cp`), backup at `/tmp/probe.p3319bak` on CT100; restart, `/health` 200 (`server_version v1.20.18`).
- Radxa agent: arm64 binary (sha256 `7aaff7fc…`) uploaded through OVH `fs/upload` to `/home/radxa/probe-agent-12018.new`, sha256 verified, moved over `/home/radxa/probe-agent-12018`; config `radxa-e54c.json` backed up to `radxa-e54c.json.p3319bak` and patched `server_role: true`; agent process restarted via `kill -TERM` (unit `Restart=always`), reconnected 00:57:42Z and reported `server_role: true`.
- Radxa has no passwordless sudo and no ssh key from this host; the agent exec + fs API over OVH was the channel.

## Open items

- The live OVH container and radxa agent run builds from 69379fb on the v1.20.18 version label; the next release cut should carry P33-19.
- `internal/agent` P1402 input timing cells are load-sensitive (pre-existing flake family); not touched by P33-19.
