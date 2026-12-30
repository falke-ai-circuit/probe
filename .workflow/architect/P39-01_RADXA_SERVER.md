```
unit: P39-01
workflow: wf_probe1
milestone: P39 — RADXA AS A SERVER, NOT A CLIENT
owner: architect=architect
repo: /opt/data/workspace-operative/probe (branch main)
head_at_spec: 987a52e
verdict_sha_of_head: 987a52e (spec commit on top — new main sha in the close report)
reviewed_by: pending-P39-02
verdict: NEEDS-REVIEW
inputs: /opt/data/tmp/probe123/P40/P40-01_DIETPI.md §6 (P40-01 amendment, executed 2026-12-30) · P20-03_PREFLIGHT.md (radxa container inventory) · code at 987a52e
open: §8 (forward-path CA knob + StartTLS bootstrapPeers from P40-01 §6.8 remain; radxa container inventory at migration time is measured in T0, not assumed)
```

# P39-01 — RADXA AS A SERVER, NOT A CLIENT (spec)

Owner 2026-12-29 (GR15), verbatim: "radxa is conencted to ovh as client but it should be as server and it should relay itc
clients to ovh server to server".

Spec only. No product code, no host change, no container touched in this unit. Every claim about today's state is quoted
from a file or from a command output in §0; every code citation is at `987a52e`.

## 0. Today, measured (quoted — nothing assumed)

**0.1 OVH sees radxa twice.** From `/opt/data/tmp/probe123/P40/P40-01_DIETPI.md` §6.6 (live `/api/v1/topology`,
2026-12-30 ~11:11Z):

```
edges: server -> radxa (type relay)
       radxa -> relay/fwd-srv-073dd2f8/dietpi-arr (type relayed)
nodes: radxa  type=relay name=radxa version=1.20.18 active=true aliases=["fwd-srv-073dd2f8"]
              identity_confidence=explicit host_id=5097872b5014
              children=[{id: relay/fwd-srv-073dd2f8/dietpi-arr, type: agent, version 1.20.18,
                         relayed true, via: radxa, active true, forwarded true}]
```

and the same record's earlier note (§6.3): "earlier peer id \"ovh\" was replaced by id \"radxa\" so the OVH-side relay node
reads `radxa`". The second radxa identity on OVH is the plain client agent the owner sees as a circle:

- brief, P39-01: "radxa-e54c registers on OVH as a plain agent (type agent in /api/v1/topology, connected_at 2026-11-30,
  liveness ws)".
- the web transform states the same defect in its own comment — `web/src/components/topologyLayout.ts:355-361`:
  "the live OVH payload carries one machine as BOTH a relay and a stale agent row (radxa-e54c, measured 2026-11-30 —
  P30-01 owns the backend cause)".
- what radxa-e54c IS, from `/opt/data/tmp/probe123/wt-p36-03bs-gate/reviews/P20-03_PREFLIGHT.md:57-62` (live file inside
  the `probe-relay` container, `/config/probe-client.json`):

```json
{"server":"ws://139.99.209.235:7701/ws","token":"<redacted>","name":"radxa-e54c",
 "mode":"interactive","maxRetries":0,"backoffMin":"1s","backoffMax":"60s"}
```

  and the container inventory beside it (`P20-03_PREFLIGHT.md:126`): `probe-relay | 172.17.0.3 | — | agent **radxa-e54c** →
  central`.

**0.2 The server-to-server path already exists and already carries radxa's clients (P40-01 §6, executed).**

| what | evidence (P40-01 §6) |
|---|---|
| uplink peer on radxa | §6.3 `POST /api/v1/peers {"id":"radxa","upstream":"wss://139.99.209.235:443/ws","token":"<16, never printed>","enabled":true,"uplink":true,"ca_pem":"<OVH CA>"}` → `200 … "link_state":"retrying"` then `GET /api/v1/peers -> link_state "connected"` |
| OVH holds it as a relay link | §6.3 OVH log `11:04:06 [server] relay connected: id=radxa, magic=0x72` |
| host agent (P30-16) | radxa log `11:04:06 [peers] radxa: host agent dialling upstream wss://139.99.209.235:443/ws as agent id radxa` · OVH log `11:04:07 … [server] agent connected: radxa (linux/arm64, mode=outbound, protocol=2)` |
| forward link | OVH log `[servers] peer up id=radxa link=fwd-srv-073dd2f8 listen=` |
| client relayed to OVH | §6.5 `[relayed agent registered: relay/fwd-srv-073dd2f8/dietpi-arr (relay=fwd-srv-073dd2f8, channel=1)]`; §6.6 exec via OVH → `{"ok":true,"data":{"exit_code":0,"principal":"dietpi","stdout":"DietPi-NAS\n"…}}` |

**0.3 The node type the contract must change is decided in ONE place.** `internal/server/topology_identity.go:645-648`
(`relayNodeFor`): `node := TopologyNode{ ID: rs.relayID, Type: "relay", … }`, and the only node ever typed `server` is
this server itself — `internal/server/api_v1_phase4.go:144-150`:

```go
nodes = append(nodes, TopologyNode{ ID: "server", Type: "server", Name: s.addr, Active: true, Version: s.version })
```

`TopologyNode.Type` is documented as `"server", "relay", "agent"` (`topology_identity.go:98`), so the type exists; no
remote node is ever given it. P33-19 added a `ServerRole` flag that paints an **agent** node with the server glyph
("the graph paints it with the server glyph while its type stays 'agent' — the edge/child contract is unchanged",
`topology_identity.go:99-102`) — that is a glyph, not a server node, and it does not give the node any children.

**0.4 The graph drops a second `type:"server"` node today** (the landmine a naive type change hits):
`web/src/components/topologyLayout.ts:158` coerces any node that is not `relay` to `agent`
(`type: n.type === 'relay' ? 'relay' : 'agent'`), `:422` takes `relays` as `n.type === 'relay'`, and
`web/src/pages/Network.tsx:71` does the same filter — so a peer node typed `server` is in neither `relays` nor `agents`
and vanishes from the graph; `:363` / `Network.tsx:64` pick the root with `nodes.find(n => n.type === 'server')`, which
would also depend on array order once a second server-typed node exists.

## 1. The contract

**One sentence:** a probe server that listens is registered upstream as a `server_role` claim on its existing relay
registration; the upstream publishes that session's node as `type:"server"` with the same children and the same edges;
the machine's own clients reach the upstream over the existing uplink/forward path (`relay_all`); and the parallel plain
client link for that machine is retired.

**1.1 Machinery — what is reused, unchanged.** No new wire role, no new endpoint, no new file:

| layer | existing piece | file:line |
|---|---|---|
| server→server registration | `relay_register` control frame, `RelayMetadata` | `internal/relay/relay.go:455-487`, `internal/relay/mux.go:128-160` |
| server→server link record (dialler side) | `default_peers[id]` + `peers[id]` in `servers.json` (`PROBE_SERVERS_DB` override; else registry dir; else `probe-servers-<pid>.json`) | `internal/server/servers.go:349-376`, `:551-573` |
| operator-intent flag "this peer is my uplink" | `defaultPeerRecord.Uplink` (P25-05R) | `internal/server/servers.go:360` |
| CA for the uplink | `defaultPeerRecord.CAPEM` (P33-15) | `internal/server/servers.go:375` |
| commandable endpoint of a dialling server | the P30-16 host agent — dials upstream under the peer's own id | `internal/server/host_agent.go:1-37`, `:60` |
| clients relayed upstream | `ForwardPolicy` `relay_all`; an unset policy already means `relay_all` semantics | `internal/server/forward_policy.go:50`, `:198-201` |
| link row on the upstream | `peerRecord` (`PeerID`, `LinkID`, `ListenAddrRaw`, `TokenFP`, `SecState`) | `internal/server/servers.go:279-315` |

**1.2 The one new fact on the wire: `server_role` on the registration.** `RelayMetadata`
(`internal/relay/mux.go:128-160`, last field `ServerID` at `:160`) gains:

```go
// P39-01: this relay IS a probe server — it serves its own downstream port.
// Set from cfg.ListenAddr != "" at registration. Absent on older relays:
// absence is "no claim" and the upstream keeps today's `relay` node type.
ServerRole bool `json:"server_role,omitempty"`
```

stamped in `relay.go:466-487` beside `ListenAddr` / `ServerID`:

```go
ServerRole: strings.TrimSpace(r.cfg.ListenAddr) != "",
```

Why a claim and not "non-empty `listen_addr` ⇒ server": a pure forwarder link (`fwd-srv-…`) has no listener and must stay
a `relay` alias; an old server that has not been rebuilt must render exactly as today (back-compat, §5). `ListenAddr` is
already the behavioural fact that makes this true (`ownsListener`, `topology_identity.go:295-297`); `ServerRole` is the
same fact stated once, on the wire, in the vocabulary P33-19 already uses for agents
(`internal/protocol/messages.go:292`, `internal/agent/agent.go:179-182`).

**1.3 The type rule — one line, one place.** In `relayNodeFor` (`internal/server/topology_identity.go:645-660`), after the
`rs.metadata != nil` block:

```go
if rs.metadata.ServerRole {
    node.Type = "server"
}
```

Everything else on the node is unchanged (id = the relay id, `Modes: listen=…`, `ListenAddr`, `HostID`, `Version`,
children, aliases). The `server → radxa` edge stays `Type: "relay"` (`api_v1_phase4.go:197-201`): edge types are the
transport contract (`direct|relay|relayed|uplink`, `topology_identity.go:172`), node types are the glyph; inventing a new
edge type would change every consumer for no gain.

Consequences that MUST be changed with it (the type is an input to four predicates):

| site | today | after |
|---|---|---|
| `topology_identity.go:314` (`mergeProof`, explicit `ServerID` branch) | `if n.Type != "relay" { continue }` | `if n.Type != "relay" && n.Type != "server" { continue }` — a later forwarder link must still merge into a server-typed canonical node |
| `topology_identity.go:348` (host-id branch) | `if n.Type != "relay" || n.HostID != claim.HostID` | `if (n.Type != "relay" && n.Type != "server") || n.HostID != claim.HostID` |
| `web/src/components/topologyLayout.ts:158` | `n.type === 'relay' ? 'relay' : 'agent'` | keep `'relay'` and `'server'` as peer nodes; only `agent` stays `agent` |
| `topologyLayout.ts:167`, `:402`, `:422` and `Network.tsx:48`, `:71` | classify by `=== 'relay'` | peer-server nodes (`type === 'server' && id !== 'server'`) are classified with the relays; the ROOT is the node with `id === 'server'` (`api_v1_phase4.go:145`), never `nodes.find(type==='server')` |

`TopologyGraph.tsx:52-55` already paints `type === 'server'` as the server glyph and `:75` paints `relay` as the rounded
square; no change there.

**1.4 Records after the cutover (OVH side, one `servers.json`):**

| record | key | fields that matter |
|---|---|---|
| `default_peers.radxa` (on RADXA, the dialler) | `radxa` | `upstream wss://139.99.209.235:443/ws`, `uplink:true`, `ca_pem`, `token_sealed`, `token_fp` (`servers.go:349-376`) |
| `peers.radxa` (on OVH) | `radxa` | `peer_id radxa`, `link_id radxa`, `listen_addr_raw :7701`, `state ok/up`, `token_fp 7b30e8dd` |
| `peers["fwd-srv-073dd2f8"]` (on OVH) | forward link | `link_id fwd-srv-…`, no listener → stays `type:"relay"`, folds into `radxa` as an alias (P30-01) |
| registry row `radxa` (OVH) | agent | the P30-16 host agent; kept out of the node list by the `knownNode` rule (`api_v1_phase4.go:386-390`) — the node is `radxa` |
| registry rows `relay/fwd-srv-…/<client>` | relayed | the children of the `radxa` node |
| registry row `radxa-e54c` | agent | **retired** in §3 (`DELETE /api/v1/agents/{id}`, `api_v1.go:334`) |

## 2. Endpoints (unchanged — the contract is a claim, not an API)

| endpoint | used for | change |
|---|---|---|
| `POST /api/v1/peers` / `GET /api/v1/peers` (on radxa) | the uplink peer record (§0.2) | none |
| `GET /api/v1/topology` (OVH) | node type, children, aliases | `type` of a `server_role` node becomes `"server"` |
| `GET /api/v1/servers` (OVH) | peer inventory row for radxa | none (`peerRecord` unchanged) |
| `GET/DELETE /api/v1/agents/{id}` (OVH) | retire `radxa-e54c` | none (`api_v1.go:334`) |
| `POST /api/v1/agents/{id}/forward-policy` (radxa, OVH-side read) | `relay_all` per client | none (already executed, §0.2) |

No new endpoint, no new file, no new process.

## 3. Migration of the `radxa-e54c` agent link (no client break)

**Order is the safety property: the server path is PROVEN commandable before the client link is touched.** The host agent
`radxa` (P30-16) is already the commandable endpoint for the machine (§0.2: `agent connected: radxa`); `radxa-e54c` is a
second, older, plaintext agent inside the `probe-relay` container (§0.1).

| step | who | change | gate before the next step |
|---|---|---|---|
| **T0 — measure** | operator (read-only) | on radxa: `docker ps --format '{{.Names}}'`; `docker inspect probe-relay --format '{{json .Config}}'` → confirm the `radxa-e54c` config is still `ws://139.99.209.235:7701/ws`; OVH: `curl -s -H "Authorization: Bearer $TOKEN" https://139.99.209.235/api/v1/agents/radxa-e54c \| jq -r '.status,.liveness_source,.connected_at'` | record the container name that carries `radxa-e54c` and the current row values |
| **T1 — prove the server path is commandable** | operator | `POST /api/v1/agents/radxa/exec {"command":"hostname"}` on OVH | `{"ok":true,"data":{"exit_code":0,…}}` and `GET /api/v1/agents/radxa` → `status active`; **no** change to radxa-e54c yet |
| **T2 — retire the client link** | operator | `docker stop probe-relay && docker rename probe-relay probe-relay-p39pre` on radxa (rollback copy, stopped); re-arm the peer doc if the radxa server was restarted (`P40-01 §6.8 item 2`: `PUT /api/v1/peers/radxa` after any restart) | `POST /api/v1/agents/radxa/exec {"command":"hostname"}` still `exit_code 0`; `GET /api/v1/topology` shows no node `radxa-e54c`; `GET /api/v1/agents/radxa-e54c` → `status inactive` (or 404 if dropped) |
| **T3 — remove the roster row** | operator | `DELETE /api/v1/agents/radxa-e54c` (`api_v1.go:334`) | `GET /api/v1/topology \| jq -r '[.nodes[] \| select(.id=="radxa-e54c")] \| length'` → `0`; `GET /api/v1/agents` has no `radxa-e54c` row |
| **T4 — the type lands (code)** | coder | §1.2 + §1.3 + §1.4 + the web table | acceptance rows A-P1…A-P6 in §4 |
| **T5 — end-state proof** | operator | run §4 rows A-P1, A-P2, A-P3, A-P6 | `radxa` node `type:"server"`; `dietpi-arr` visible under it; exec through it `exit_code 0` |

**Rollback (T2/T3 only — the code change is a revert):**

```
docker stop probe-relay-p39pre && docker rename probe-relay-p39pre probe-relay && docker start probe-relay   # radxa
```
Then the agent re-registers as `radxa-e54c` on its own (its config is `maxRetries 0` = infinite retries,
`P20-03_PREFLIGHT.md:57-62` / `internal/agent/agent.go:142`), and the topology row returns. The `DELETE` in T3 is the only
irreversible step and it is deliberately last and optional: an inactive stale row is cosmetically wrong, not dangerous.

**What must NOT break:** `dietpi-arr` never touches `radxa-e54c` — its config names `wss://radxa-e54c:7701/ws`
(`P40-01 §6.4`), i.e. radxa's own listener, and it is carried by the forward link `fwd-srv-073dd2f8` (§0.2). T2 stops a
container that is NOT the probe server (`probe-relay`, 172.17.0.3, no ports — `P20-03_PREFLIGHT.md:126`) while the server
container (`probe-radxa-v12014`, 0.0.0.0:7701) keeps running. T0 confirms this before anything is stopped.

## 4. Acceptance rows (each a runnable command with a literal expected output)

`TOKEN` = the OVH API token; `OVH=https://139.99.209.235`.

| id | what a coder/operator unit must prove | command → expected |
|---|---|---|
| A-P1 | the radxa node is typed `server` on OVH | `curl -s -H "Authorization: Bearer $TOKEN" $OVH/api/v1/topology \| jq -r '.nodes[] \| select(.id=="radxa") \| .type'` → `server` |
| A-P2 | radxa's clients are under it, still relayed | `curl -s -H "Authorization: Bearer $TOKEN" $OVH/api/v1/topology \| jq -r '.nodes[] \| select(.id=="radxa") \| .children[] \| .id'` → contains `relay/fwd-srv-073dd2f8/dietpi-arr`; `… \| jq -r '.nodes[] \| select(.id=="radxa") \| .aliases'` → `["fwd-srv-073dd2f8"]` |
| A-P3 | no agent circle for radxa remains | `curl -s -H "Authorization: Bearer $TOKEN" $OVH/api/v1/topology \| jq -r '[.nodes[] \| select(.id=="radxa-e54c")] \| length'` → `0`; `… \| jq -r '[.nodes[] \| select(.type=="agent" and (.id=="radxa" or .id=="radxa-e54c"))] \| length'` → `0` |
| A-P4 | no client break, through the server path | `curl -s -H "Authorization: Bearer $TOKEN" -X POST $OVH/api/v1/agents/dietpi-arr/exec -d '{"command":"hostname"}'` → `{"ok":true,…,"exit_code":0,…"stdout":"DietPi-NAS\n"}`; `POST $OVH/api/v1/agents/radxa/exec -d '{"command":"hostname"}'` → `exit_code 0` |
| A-P5 | Go unit cells pin the rule | `go test ./internal/server -run 'TestP39_01_TopologyServerType' -count=1` → `ok` (3 sub-cases: `server_role` true ⇒ `type:"server"`; absent ⇒ `type:"relay"` unchanged; forwarder link folds as alias into the server node) |
| A-P6 | the graph still draws the peer server | `cd web && npx vitest run src/components/topologyLayout.test.ts src/pages/Network.p3020.test.ts` → all pass, incl. a new P39-01 case: a non-root `type:"server"` node is present in the layout with its children and the root is the `id:"server"` node |
| A-P7 | the wire claim is stamped and optional | `grep -n 'server_role' internal/relay/mux.go internal/relay/relay.go` → `mux.go` struct field, `relay.go` `ServerRole: strings.TrimSpace(r.cfg.ListenAddr) != ""`; old-payload test: `go test ./internal/server -run 'TestP39_01_OldRelayUnchanged' -count=1` → `ok` |

## 5. Back-compat and failure paths

| case | behaviour |
|---|---|
| an upstream that predates the claim (no `server_role` on the wire) | `rs.metadata.ServerRole` false → node type `relay`, exactly today's shape. The `RelayMetadata` field is `omitempty`; old binaries ignore it. |
| a new upstream with an old dialling server | no claim → `relay` node. Deploying the upstream first changes nothing; the node flips to `server` when radxa's server is rebuilt. |
| a forwarder link (`fwd-srv-…`, no listener) | `ListenAddr` empty → `ServerRole` false → stays a `relay` alias folded into the canonical node by `mergeProof` (predicate widened at §1.3). |
| the uplink drops | today's behaviour, unchanged: the peer node stays with `active:false`/reasons (P21-03) and its edge carries the state fields. |
| the host agent cannot start (no unsealed token / no upstream) | `hostAgentConfig` returns `ok=false` — an honest skip; T1 then fails on `POST /agents/radxa/exec` and the migration stops before T2. This is the gate that protects the client link. |
| radxa restarts its server | P40-01 §6.8 item 2: StartTLS does not run `bootstrapPeers` on 1.20.18 — the peer doc is re-armed with `PUT /api/v1/peers/radxa`. Open item (§8), not a P39 change. |

## 6. Non-goals (named so the boundary is explicit)

- No new wire role: `server|relay|agent` stands (`host_agent.go:13` A3).
- No new endpoint, no new file on either side.
- No change to the `ServerRole` (P33-19) agent glyph path; it stays for agents that claim it.
- Not the forward-path CA plumbing, not the `bootstrapPeers` gap, not mTLS (§8).

## 7. Verdict table (brief acceptance A1-A4)

| id | item | method | evidence | verdict |
|---|---|---|---|---|
| A1 | contract (endpoints, records, topology node type) written with file:line of the code that must change | §1.2/§1.3/§1.4 + §1.3 site table; each site carries `file:line` | `internal/relay/mux.go:128-160`, `internal/relay/relay.go:466-487`, `internal/server/topology_identity.go:314`, `:348`, `:645-660`, `internal/server/api_v1_phase4.go:144-150`, `:197-201`, `:386-390`, `web/src/components/topologyLayout.ts:158`, `:167`, `:363`, `:402`, `:422`, `web/src/pages/Network.tsx:48`, `:71` | MET |
| A2 | migration path of the `radxa-e54c` agent link, with the rollback | §3 T0-T5 table + rollback block | T0 quotes `P20-03_PREFLIGHT.md:57-62` (`name:"radxa-e54c"`, container `probe-relay`, no ports) and `P40-01 §6.2` (server container `probe-radxa-v12014`); gate at T1 = `POST /agents/radxa/exec` `exit_code 0`; rollback = rename/start the stopped container | MET |
| A3 | acceptance rows with the exact measurement commands | §4 A-P1…A-P7 | each row is a curl/jq, go test or vitest command with the literal expected output | MET |
| A4 | every claim about today's state quoted from a file or command output, not assumed | §0.1-§0.4 | quotes from `P40-01_DIETPI.md` §6.3/§6.5/§6.6, `P20-03_PREFLIGHT.md:57-62,126`, `topologyLayout.ts:355-361`; code read at `987a52e` | MET — one live re-measure is required: no network path to OVH/radxa from the architect seat (`curl -s -m 8 https://139.99.209.235/api/v1/health` → `000`; `curl -m 10 http://100.71.4.28:7701/api/v1/health` → empty, rc 1), so today's topology is taken from the P40-01 record, not re-read live |

## 8. Open items

1. P40-01 §6.8 items stand: the radxa hop runs on `PROBE_TLS_SKIP_VERIFY=true` + `SSL_CERT_FILE=/data/ca/ovh-ca.pem` (the
   1.20.18 build lacks P33-15 peer `ca_pem` support on the uplink dial and the forward path has no CA knob); and StartTLS
   does not run `bootstrapPeers`, so a radxa server restart needs `PUT /api/v1/peers/radxa`. Neither is fixed here.
2. The radxa container inventory is measured in T0, not assumed: `P20-03_PREFLIGHT.md` is a P20 record; `probe-relayd`,
   `probe-relay443`, `probe-selfagent` may or may not still be running in 2026-12-30's container set.
3. A second server behind radxa on the same box (a listener-collision) is out of scope; `serversPath()`'s
   `PROBE_SERVERS_DB` rule (`servers.go:551-573`) is the existing answer.

P39-01 — /opt/data/tmp/probe123/P39/P39-01_RADXA_SERVER.md · spec for radxa-as-server (server_role claim → topology `type:"server"`, clients relayed over the existing uplink/forward path, radxa-e54c client retired last) · verified_by pending-P39-02
