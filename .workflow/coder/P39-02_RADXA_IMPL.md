# P39-02 — RADXA AS A SERVER (implementation of P39-01)

unit: P39-02
workflow: wf_probe1 / P39
owner: coder=coder
reviewed_by: reviewer
verdict: PASS
sha: 39e95d9
verdict_sha_of_head: 39e95d9

Repo: /opt/data/workspace-operative/probe (main). Code commit `39e95d9`
(pushed). Measurements 2026-12-30 13:20–14:05Z. Commands run with
`GOROOT=/opt/data/sdk/go1.25.0-stock GOPATH=/opt/data/gopath
GOFLAGS=-mod=vendor`, node from `/opt/hermes/tools/node-26.12.1-linux-x64/bin`.

## A1 — contract implemented (file:line, quoted)

1. **Wire claim `server_role` on relay registration**
   - `internal/relay/mux.go:164`:
     `ServerRole bool `json:"server_role,omitempty"`` in `RelayMetadata`.
   - `internal/relay/relay.go:482`:
     `ServerRole: strings.TrimSpace(r.cfg.ListenAddr) != "",` beside
     `ServerID: relayID` in the registration metadata.
   - `internal/server/relay_ws.go:41`: `ServerRole bool
     `json:"server_role,omitempty"`` added to the server's separate
     `relayMetadata` decode struct. **Why outside the spec's listed files:**
     the receiving server decodes the registration into `relayMetadata`
     (`relay_ws.go:17`), not `relay.RelayMetadata`; without this field the
     upstream would never see the claim.
2. **Topology types a server-role relay node `server`**
   - `internal/server/topology_identity.go:675-677`:
     `if rs.metadata.ServerRole { node.Type = "server" }` in `relayNodeFor`
     (id, modes, ListenAddr, HostID, Version, children, aliases unchanged).
   - `mergeProof` widened: `topology_identity.go:317`
     `if n.Type != "relay" && n.Type != "server" { continue }` (explicit
     ServerID branch); `:351` `if (n.Type != "relay" && n.Type != "server")
     || n.HostID != claim.HostID { continue }` (host-id branch) — a later
     forwarder link still folds into the server-typed canonical node.
3. **Web keeps a non-root server-typed peer node; root by id**
   - `web/src/components/topologyLayout.ts:158` keeps `server` as a peer
     type (`... : n.type === 'server' ? 'server' : 'agent'`), `:164-168`
     treats relay/server as one peer class on dedupe;
     `:366` root is `nodes.find(n => String(n.id) === 'server')`, never
     `type==='server'`; `:405` and `:425` classify peer server nodes with
     relays (root excluded by id).
   - `web/src/pages/Network.tsx:64` root `raw.nodes.find(n => n.id ===
     'server')`; `:71` relays filter includes peer `type==='server'` and
     excludes `id==='server'`. `:48` already preserved `server`.
4. **Tests**
   - `internal/server/p3901_server_type_test.go`: `TestP39_01_TopologyServerType`
     (3 sub-cases: true⇒server, absent⇒relay, forwarder folds as alias with
     child under server-typed peer) and `TestP39_01_OldRelayUnchanged`.
   - `web/src/components/topologyLayout.test.ts` P39-01 describe: peer
     server node arrives BEFORE root, root is `id:"server"`, peer kept with
     its child at depth 1/2.

## A2 — migration steps (commands + outputs)

- **T0 OVH rows — measured** (OVH API through the allowed source
  `--interface 100.71.204.96` from falke-ovh; token via `POST /api/v1/login`):
  - `GET /api/v1/agents/radxa-e54c` →
    `{'agent_id':'radxa-e54c','status':'active','liveness_source':'ws','connected_at':'2026-11-30T22:40:18Z','version':'1.20.18'}`
  - `GET /api/v1/agents/radxa` →
    `{'agent_id':'radxa','status':'active','liveness_source':'ws','connected_at':'2026-12-30T10:47:33Z','version':'1.20.18'}`
  - `GET /api/v1/topology` pre-change → node `radxa type=relay
    children=['relay/fwd-srv-073dd2f8/dietpi-arr']
    aliases=['fwd-srv-073dd2f8']`; node `radxa-e54c type=agent`; edge
    `server -> radxa (type relay)` and `server -> radxa-e54c (direct)`.
    Saved: `/opt/data/tmp/probe123/P39/t0_topology_pre.json`.
- **T0 radxa container inventory — NOT MEASURED (blocked, not assumed):**
  the `radxa` host agent exec runs inside a container (`/app`,
  `/proc/1/cgroup` docker, `.dockerenv`); `docker ps` /
  `docker inspect probe-relay` via `POST /api/v1/agents/radxa/exec` returned
  `exit 127 sh: 1: docker: not found`; `systemctl` also absent. Direct SSH
  to `100.71.4.28` was already refused (`Permission denied (publickey,
  password)` in the P33-19 session). T2's target container name therefore
  remains the one recorded in P40-01 §6.2 (`probe-radxa-v12014` server,
  `probe-relay` client) and must be confirmed on the radxa host before T2.
- **T1 gate — PASSED (live):**
  `POST /api/v1/agents/radxa/exec {"command":"hostname"}` →
  `{"ok":true,"data":{"exit_code":0,"principal":"root","duration_ms":6,"stdout":"5097872b5014\n"}}`;
  `GET /api/v1/agents/radxa` → `status active`. The host agent path is
  commandable, so the migration is safe to proceed to T2 when the operator
  takes it. (Read-only checks through the same path: `dietpi-arr` hostname
  → `{"exit_code":0,"principal":"dietpi","stdout":"DietPi-NAS\n"}`.)
- **T2 (retire client link) — NOT DONE:** `docker stop probe-relay && docker
  rename probe-relay probe-relay-p39pre` is a host action on radxa; T0
  could not confirm the container list from this seat. Rollback is untouched.
- **T3 (DELETE /api/v1/agents/radxa-e54c) — NOT DONE:** operator step,
  deliberately last/irreversible per spec §3.
- **T4 (code) — DONE:** commit `39e95d9` on probe main (pushed).
- **T5 (end-state proof) — NOT DONE:** requires new binaries deployed to
  OVH and radxa (both currently run v1.20.18, no P39-02) and T2/T3; that is
  the operator/host cutover the brief says not to take.

## A3 — acceptance rows measured

| row | measured | evidence | verdict |
|---|---|---|---|
| A-P1 radxa type server on OVH | NO — OVH still runs prior v1.20.18; radxa sends no claim yet; code not deployed (host action) | live pre-change topology `radxa type=relay`; Go cell `TestP39_01_TopologyServerType/server_role_true_publishes_type_server` PASS proves rule | PENDING DEPLOY (unit PASS) |
| A-P2 clients under radxa, aliases | children/alias YES today; node type still relay (A-P1) | live node: `children=['relay/fwd-srv-073dd2f8/dietpi-arr']`, `aliases=['fwd-srv-073dd2f8']` | PARTIAL — children/aliases PASS; type pending |
| A-P3 no radxa agent circle | NO — `radxa-e54c` still active (T2/T3 not taken) | live `GET /agents/radxa-e54c` status active, 1 node `type=agent` | PENDING T2/T3 |
| A-P4 no client break through server path | YES, current path | `dietpi-arr` exec: `{"ok":true,"data":{"exit_code":0,"principal":"dietpi","stdout":"DietPi-NAS\n"}}`; `radxa` exec: `exit_code 0 stdout 5097872b5014` | PASS (pre-cutover) |
| A-P5 Go unit cells | PASS | `go test ./internal/server -run 'TestP39_01_TopologyServerType' -count=1` → `ok ... 0.169s`; 3/3 sub-cases PASS | PASS |
| A-P6 graph keeps peer server | PASS | `npx vitest run src/components/topologyLayout.test.ts src/pages/Network.p3020.test.ts` → `2 files, 28 tests passed` (new P39-01 case); full vitest `14 files, 85 tests passed` | PASS |
| A-P7 wire claim stamped/optional | PASS | grep: `mux.go:164 ServerRole bool json:"server_role,omitempty"`, `relay.go:482 ServerRole: strings.TrimSpace(r.cfg.ListenAddr) != ""`; `go test ./internal/server -run 'TestP39_01_OldRelayUnchanged' -count=1` → `ok ... 0.169s` | PASS |

Quoted pre-change topology (saved `t0_topology_pre.json`):
`NODE radxa type relay children ['relay/fwd-srv-073dd2f8/dietpi-arr'] aliases ['fwd-srv-073dd2f8']`;
`NODE radxa-e54c type agent`; `EDGES radxa: [{'from':'server','to':'radxa','type':'relay'},
{'from':'radxa','to':'relay/fwd-srv-073dd2f8/dietpi-arr','type':'relayed'},
{'from':'server','to':'radxa-e54c','type':'direct'}]`.

## A4 — suites (counts)

- `go build ./...` → `BUILD=0`; `go vet ./internal/relay ./internal/server` → `VET=0`.
- `go test ./internal/relay -count=1` → `ok .../internal/relay 28.119s` (`RELAY_EXIT=0`).
- `go test ./internal/server -run 'TestP39_01_' -count=1 -v` → PASS, `ok ... 0.169s` (3 sub-cases + OldRelayUnchanged).
- `go test ./internal/server -timeout 20m -count=1` → `ok .../internal/server 549.176s` (`SERVER_EXIT=0`). A first concurrent run (server + relay suites together) hit Go's default 10m timeout at `TestP33_04_TransitionTwoListeners`; that test passes isolated (`TestP33_04_TransitionTwoListeners|TestP39_01_` `ok ... 1.566s`) and the full rerun alone passed 549.176s.
- Web: `npm run build` → `BUILD_EXIT=0`, `1822 modules transformed`, `dist/assets/index-UsDgK_Um.js 368.40 kB`, 38.31s; `npx vitest run` → `14 passed (14)`, `85 passed (85)` tests. Targeted `topologyLayout.test.ts Network.p3020.test.ts` → `2 files, 28 tests passed`.

## Verdict table

| row | method | evidence | verdict |
|---|---|---|---|
| A1 | code read + grep + git show | 4 code points quoted above (`mux.go:164`, `relay.go:482`, `relay_ws.go:41`, `topology_identity.go:317,351,675-677`, `topologyLayout.ts:158,164,168,366,405,425`, `Network.tsx:64,71`); tests added | PASS |
| A2 | live OVH API + radxa exec; T2/T3 left | T0 rows/topology quoted; T1 `hostname` exit 0; T0 radxa docker inventory blocked (docker absent in agent container); T2/T3/T5 operator/host steps left | PARTIAL (T0/T1/T4 done; host cutover left) |
| A3 | live API + Go cells + vitest | A-P4/A-P5/A-P6/A-P7 PASS quoted; A-P1/A-P2(type)/A-P3 pending deploy + T2/T3, stated plainly | PARTIAL (measured rows PASS) |
| A4 | go build/vet/test + npm build/vitest | BUILD=0, VET=0; relay 28.119s exit 0; server 549.176s exit 0; targeted 0.169s; vitest 14/85, build exit 0 | PASS |

Commit `39e95d9` touches: `internal/relay/mux.go`, `internal/relay/relay.go`,
`internal/server/relay_ws.go`, `internal/server/topology_identity.go`,
`internal/server/p3901_server_type_test.go`, `web/src/components/topologyLayout.ts`,
`web/src/components/topologyLayout.test.ts`, `web/src/pages/Network.tsx`,
`web/dist/index.html`, `web/dist/assets/index-UsDgK_Um.js` (old
`index-X0OBGd4e.js` removed).

Open item: deploy the new server binary to OVH and radxa (rebuild radxa
server so its peer relay emits `server_role`), re-arm `PUT /api/v1/peers/radxa`
if radxa restarts (P40-01 §6.8 item 2), then T2 stop/rename `probe-relay`,
T3 DELETE `radxa-e54c`, T5 re-measure A-P1/A-P2/A-P3/A-P6. Radxa container
inventory at T0 remains unconfirmed on the radxa host (agent runs inside
container without docker/systemctl; direct SSH refused).
