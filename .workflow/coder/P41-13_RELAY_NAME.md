# P41-13 — canonical relay server name and silent self-claim merge

unit: P41-13
owner: coder=build
reviewed_by: pending-review
verdict: PASS
verdict_sha_of_head: d733ca4be40b2037430ecdeadef37699100d2198
sha: d733ca4be40b2037430ecdeadef37699100d2198

**Commit:** d733ca4be40b2037430ecdeadef37699100d2198

Repo: `/opt/data/workspace-operative/probe`, branch `main`, pushed to
`https://github.com/falke-ai-circuit/probe.git` (`f58614b..d733ca4`, force-with-lease after amending out a 417/415 handler reformat; the pushed tree carries only the 3-line `server_name` field in `relay_ws.go`).

## Acceptance

### 1. Relayed display alias on the live topology payload; composed id unchanged — PASS

Decision: **the alias is display-only; the composed id remains identity.** The relay advertises its canonical server name on a new optional wire field `server_name` beside the unchanged `server_id`; the relay node keeps its registration `id`, and the relayed child keeps `relay/<relayID>/<name>`. The display alias is resolved in `internal/server/topology_identity.go` (`relayNodeFor` names the relay node; `relayedDisplayNames`/`relayChildDisplayName` set the child's `name` to `relay/<server_name>/<name>`), with the wire value carried by `internal/relay/mux.go` (`RelayMetadata.ServerName`), `internal/relay/relay.go` (registration `ServerName` from the relay's canonical host name), `internal/server/peers.go` (`Server.canonicalHostname()` from TLS hosts), and `internal/server/relay_ws.go` (`relayMetadata.ServerName` decode). No id, route, policy or `relay_delete` prefix changed.

Live `/api/v1/topology` after deploy (17:42Z):
- node id `radxa`: `name:"radxa-e54c"`, `host_id:"72541154d3c4"`, `identity_confidence:"explicit"`, `aliases:["fwd-srv-073dd2f8"]`, `active:true`;
- child id `relay/fwd-srv-073dd2f8/dietpi-arr` (unchanged): `name:"relay/radxa-e54c/dietpi-arr"`, `via:"radxa"`, `active:true`.
- `GET /api/v1/agents` row: `agent_id:"relay/fwd-srv-073dd2f8/dietpi-arr"`, `name:"relay/radxa-e54c/dietpi-arr"`, `status:"active"`.

Tests: `TestP41_13_RelayServerNameAlias` (server) asserts id unchanged, name aliased, `via` canonical, edges resolve, registry `AgentID` unchanged, and both list/detail APIs carry the alias.

### 2. Topology merge resolves; no repeated self-claim warning — PASS

Before (old 77611a5/runtime, gate `P41-08_GATE.md`): ~76 lines/min of
`topology: radxa declares server_id "radxa" and no relay node carries that name - keeping its own node instead of merging on host_id "72541154d3c4"`; local old-container check at 16:16:56Z/16:17:56Z logged 2 in 2m.

After (deployed `d733ca4` OVH container, 15-minute window ending ~17:50Z):
`docker logs --since 15m operator-op01-probe-1-v12014 2>&1 | grep -c "declares server_id"` → `0`.
Log shows the merge on the explicit claim instead:
`2026/12/31 17:36:50 [server] relay connected: id=radxa, magic=0x20`
`2026/12/31 17:42:26 [server] relay connected: id=fwd-srv-073dd2f8, magic=0x9D`
Topology has one `radxa` node (alias `fwd-srv-073dd2f8`), no `fwd-server-…` duplicate.

Test: `TestP41_13_SelfClaimSilentOrphanWarns` asserts a self-claim on an empty topology logs no `declares server_id` warning and does not prove a merge, while an orphan `ServerID` still logs the attribution warning (real attribution failures remain loud). `TestP41_13_RelayServerNameAlias` asserts the RelayServerName merge logs no self-claim warning.

### 3. Graph label for the relayed client — PASS

Measured on the live served UI via browser DOM (17:49Z):
`g[data-node-id="relay/fwd-srv-073dd2f8/dietpi-arr"]` text =
`["relay/radxa-e54c/dietpi-arr", "v1.20.18", "via radxa-e54c"]`;
parent `g[data-node-id="radxa"]` text = `["radxa-e54c", "v1.20.18"]`.
No bare `dietpi-arr` label remains on the relayed node. Unit: `web/src/components/topologyLayout.test.ts` P41-13 describe + existing `clientDisplayName`; full file 26/26 passing.

### 4. Tests quoted with counts; commit AND PUSH — PASS

```
go test ./internal/server -run 'TestP41_13' -count=1 -v
--- PASS: TestP41_13_RelayServerNameAlias (0.00s)
--- PASS: TestP41_13_SelfClaimSilentOrphanWarns (0.00s)
--- PASS: TestP41_13_CanonicalHostnameFromTLSHosts (0.00s)
ok  github.com/falke-ai-circuit/probe/internal/server 0.011s

go test ./internal/relay -run 'TestP41_13' -count=1 -v
--- PASS: TestP41_13_ServerNameWireShape (0.00s)
ok  github.com/falke-ai-circuit/probe/internal/relay 0.006s

go test ./internal/server ./internal/relay -count=1
ok  github.com/falke-ai-circuit/probe/internal/server 499.456s
ok  github.com/falke-ai-circuit/probe/internal/relay 28.123s

npx vitest run src/components/topologyLayout.test.ts
1 file, 26 tests passed

go build ./...
BUILD_OK
```

Commit pushed: `d733ca4be40b2037430ecdeadef37699100d2198` on `main` (`## main...origin/main`, clean).

### 5. Deploy the build the same way as P41-11/P41-12 — PASS

OVH CT100:
- built `probe-cli-amd64-d733ca4`, size 12,771,512 B, sha256 `fb7af6b743d15c4de1771e169e86b4e153f1c748284e61a025bc2c127934000a`; `--version` → `PROBE v1.20.18`;
- `pct push 100` → `/docker/agent-core/data/workspace-operative/probe/bin/probe-cli-amd64-d733ca4` (755);
- backup `/docker/operator-op01/docker-compose.yml.bak-p41-13`;
- bind updated `probe-cli-amd64-85f930b` → `probe-cli-amd64-d733ca4`; `docker compose up -d` → Recreated/Started; container `Up 8 seconds (healthy)`;
- `/app/probe` sha256 = `fb7af6b743d15c4de1771e169e86b4e153f1c748284e61a025bc2c127934000a` (matches built binary).

Radxa relay (needed so the new `server_name` field is advertised): arm64 `8b933085bf4ab5a8f32d744b0d1a8304d7dc0b87821498f3b69de1298cd1f5fb`, container `probe-radxa-v12014` recreated on `probe-cli-arm64-d733ca4`, `/app/probe` sha matches, rollback container `probe-radxa-v12014-p4111pre` kept; peer re-armed (`PUT /api/v1/peers/radxa` 200), DietPi client restarted to re-attach its channel; `dietpi-arr` forwarded active at 17:42Z.

## Open item

Re-gate `P41-14` remains (reviewer). No acceptance item open; the only residual is the pre-existing dietpi-arr capture backend error (`X11 only`, visible in agent `last_error`) outside P41-13 scope.
