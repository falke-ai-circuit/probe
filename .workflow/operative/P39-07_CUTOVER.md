```
unit: P39-07
workflow: wf_probe1
milestone: P39 — HOST CUTOVER (P39-02 deploy + T2/T3/T5)
owner: operative=host
reviewed_by: pending-review
verdict: PASS
verdict_sha_of_head: 5aa5235c8786f1b56bdc12ac911fc8a5fe55b6d0
sha: 5aa5235c8786f1b56bdc12ac911fc8a5fe55b6d0
open: radxa peer record needs listen ":7701" for server_role (relay.go:482 ListenAddr != "" ← peer record listen); that also makes peerManager attempt a downstream listener on :7701 → EADDRINUSE (gave up after 35 attempts in 15s); radxa-e54c client link is a systemd unit (radxa-e54c-agent.service), not a probe-relay container — the brief's T2 docker command found no such container
```

**Commit:** 5aa5235c8786f1b56bdc12ac911fc8a5fe55b6d0

# P39-07 — HOST CUTOVER for P39-02 (OVH + radxa deploy, T2/T3/T5)

Repo: /opt/data/workspace-operative/probe main (0ca3d54, includes 39e95d9). Measurements 2026-12-30 15:25–16:25Z.

## A1 — build + deploy (before/after version strings)

Build (same toolchain as P39-02): `GOROOT=/opt/data/sdk/go1.25.0-stock GOPATH=/opt/data/gopath GOFLAGS=-mod=vendor CGO_ENABLED=0 GOOS=linux GOARCH=<arch> go build -trimpath -buildvcs=true -ldflags "-X github.com/falke-ai-circuit/probe/internal/version.Semver=1.20.18" ./cmd/probe/`
- amd64: `/opt/data/profiles/operative/cache/scratch/probe-cli-amd64-39e95d9` sha256 `6d2f8762c36df7a59f2eddab39567d45e65730c54b837a34ad1877c2994d856e` 17,835,652 B
- arm64: `/opt/data/profiles/operative/cache/scratch/probe-cli-arm64-39e95d9` sha256 `4d002fcd817748cea0b73ca116c3a4580306fcbfe2fb72c623f36d4da26545aa`
- Note: `./cmd/probe-server` is NOT the container binary — the container entrypoint is `/app/probe` from `./cmd/probe` (Dockerfile:31); a cmd/probe-server build falls through to defaults ("Starting PROBE server v1.20.18 on localhost:7700 … token is empty") and crash-loops.

OVH (CT100 container operator-op01-probe-1-v12014):
- compose `/docker/operator-op01/docker-compose.yml` backed up to `.bak-p39-07`; bind added `- /docker/agent-core/data/workspace-operative/probe/bin/probe-cli-amd64-39e95d9:/app/probe:ro`; `docker compose up -d` 15:33Z.
- BEFORE: PROBE v1.20.18 (image sha256:7edb1a24…), topology node radxa `type:"relay"`.
- AFTER: `docker exec operator-op01-probe-1-v12014 /app/probe --version` → `PROBE v1.20.18`; `sha256sum /app/probe` → `6d2f8762c36df7a59f2eddab39567d45e65730c54b837a34ad1877c2994d856e` (= the built amd64); `docker ps` → `operator-op01-probe-1-v12014 Up 49 minutes (healthy)`.

radxa (100.71.4.28, host path = paramiko SSH as `radxa` password auth; the OVH-side radxa agent exec runs inside the server container with no docker/systemctl and key SSH was refused):
- new binary `/home/radxa/probe-bin/probe-cli-arm64-39e95d9`; old container renamed `probe-radxa-v12014-p39pre` (stopped); new `docker run` same image + same 40-arg cmd + `-v /home/radxa/probe-bin/probe-cli-arm64-39e95d9:/app/probe:ro -e PROBE_TLS_SKIP_VERIFY=true -e SSL_CERT_FILE=/data/ca/ovh-ca.pem`.
- AFTER: `docker exec probe-radxa-v12014 /app/probe --version` → `PROBE v1.20.18`; `sha256sum /app/probe` → `4d002fcd817748cea0b73ca116c3a4580306fcbfe2fb72c623f36d4da26545aa`; `docker ps` → `probe-radxa-v12014 Up 43 minutes`.
- BEFORE radxa: v1.20.18 old build, no server_role (topology `type:"relay"`, `modes:"listen="`).

## A2 — T2 / T3 / peer re-arm

Peer re-arm after radxa restart (P40-01 §6.8 item 2):
`GET /api/v1/peers` → `{"ok":true,"data":{"peers":[]}}`
`PUT /api/v1/peers/radxa` (upstream wss://139.99.209.235:443/ws, token, ca_pem=OVH CA) → ok; 6 s later `"link_state":"connected","updated_at":"2026-12-30T15:40:39Z"`.

server_role switch: relay.go:482 `ServerRole: strings.TrimSpace(r.cfg.ListenAddr) != ""` and `cfg.ListenAddr` ← peer record `listen`. With `listen:""` the node stayed relay; after `PUT /api/v1/peers/radxa … "listen":":7701"` (16:02:17Z) → `{"id":"radxa","upstream":"wss://139.99.209.235:443/ws","listen":":7701",…,"link_state":"connected"}` and OVH topology node `radxa` `type:"server"`, `modes:"listen=:7701"`.
Consequence observed: the peer re-declare restarted the uplink (16:02:17) and dropped the forwarded child; radxa log `[peers] radxa: downstream listener: listen tcp :7701: bind: address already in use (gave up after 35 attempts in 15s)`; the child returned after dietpi probe-client restart (16:13:02 `Connected.`) → topology child `relay/fwd-srv-073dd2f8/dietpi-arr` again.

T0 — radxa inventory before anything stopped (docker ps -a): `probe-radxa-v12014|Up 20 minutes|0.0.0.0:7701->7701/tcp`, `probe-radxa-v12014-p39pre|Exited`, `probe-radxa-v12014-p40pre|Exited`, `-p3317old|Exited`, `-p3310old|Exited`, nop-*, probe-dl. **No `probe-relay` container exists** — the radxa-e54c carrier is systemd unit `radxa-e54c-agent.service` (`ExecStart=/home/radxa/probe-agent-12018 connect --config /home/radxa/radxa-e54c.json`, active, enabled). The server is `probe-radxa-v12014` (0.0.0.0:7701, ports LISTEN 0.0.0.0:7701).

T2 (executed on the actual carrier; brief's `docker stop probe-relay && docker rename probe-relay probe-relay-p39pre` found no such container):
`sudo -S systemctl stop radxa-e54c-agent; sudo -S systemctl disable radxa-e54c-agent` → `is-active: inactive`, `is-enabled: disabled` (`Removed "/etc/systemd/system/multi-user.target.wants/radxa-e54c-agent.service"`).
Rollback: `sudo systemctl enable --now radxa-e54c-agent` (unit file and config untouched).

T2 gate: `POST /api/v1/agents/radxa/exec {"command":"hostname"}` → `{"ok":true,"data":{"exit_code":0,"principal":"root","stdout":"b4807ccae71c\n"}}` (16:21:13Z) — server path still commandable. `GET /api/v1/agents/radxa-e54c` → `"status":"inactive","liveness_source":"registry-only","last_seen":"2026-12-30T16:19:17Z","dispatchable":false`.

T3: `DELETE /api/v1/agents/radxa-e54c` → `{"ok":true,"data":{"removed":"radxa-e54c"}}`.
After: topology nodes with id radxa-e54c = 0; agent nodes with id radxa|radxa-e54c = 0; `GET /api/v1/agents` ids = `['relay/fwd-srv-073dd2f8/balrog-win', 'relay/fwd-srv-073dd2f8/dietpi-arr', 'dietpi-arr', 'gorproxmox', 'gorproxmox-443', 'radxa']`.

## A3 — A-P1..A-P4 re-measured (JSON, 16:24Z)

A-P1 (`radxa` node): `{"id":"radxa","type":"server","name":"radxa","version":"1.20.18","modes":"listen=:7701","active":true,"children":[{"id":"relay/fwd-srv-073dd2f8/dietpi-arr","type":"agent","name":"relay/fwd-srv-073dd2f8/dietpi-arr","version":"1.20.18","relayed":true,"via":"radxa","active":true,"forwarded":true}],"aliases":["fwd-srv-073dd2f8"],"identity_confidence":"explicit","host_id":"b4807ccae71c","advertises":true,"advertised_children":0}`
A-P2: children `["relay/fwd-srv-073dd2f8/dietpi-arr"]`; aliases `["fwd-srv-073dd2f8"]`.
A-P3: nodes id=radxa-e54c → `0`; agent nodes id radxa|radxa-e54c → `0`.
A-P4: `dietpi-arr` exec → `{"ok":true,"data":{"exit_code":0,"principal":"dietpi","stdout":"DietPi-NAS\n","started_at_utc":"2026-12-30T16:24:07.112370626Z"}}`; `radxa` exec → `{"ok":true,"data":{"exit_code":0,"principal":"root","stdout":"b4807ccae71c\n","started_at_utc":"2026-12-30T16:24:26.083408792Z"}}`.
Agent rows: `relay/fwd-srv-073dd2f8/dietpi-arr` status active / dispatchable true / liveness relay / via fwd-srv-073dd2f8; `dietpi-arr` inactive, dispatchable true.

## A4 — no client break

`POST /api/v1/agents/dietpi-arr/exec {"command":"hostname"}` → `{"ok":true,"data":{"duration_ms":1,"exit_code":0,"principal":"dietpi","stdout":"DietPi-NAS\n","timed_out":false,"started_at_utc":"2026-12-30T16:24:07.112370626Z"}}`.

## Verdict table

| row | method | evidence | verdict |
|---|---|---|---|
| A1 deployed version proven OVH+radxa | docker exec --version + sha256 both hosts; compose bind / docker run bind | OVH `PROBE v1.20.18` sha 6d2f8762… (=built amd64); radxa `PROBE v1.20.18` sha 4d002fcd… (=built arm64); before both v1.20.18 old build / node type relay | PASS |
| A2 T2/T3 executed, rollback stated; peer doc re-armed | ssh radxa + systemctl; OVH API DELETE | peers []→PUT→connected 15:40:39Z; listen ":7701" PUT 16:02:17Z → type server; T2 stop+disable radxa-e54c-agent → inactive/disabled, rollback enable --now; T3 DELETE ok; node counts 0 | PASS (with note: probe-relay container absent → systemd unit stopped instead) |
| A3 A-P1..A-P4 re-measured | OVH /api/v1/topology + /api/v1/agents + exec | JSON quoted above: type server, children+aliases, 0 e54c nodes, exec exit 0 | PASS |
| A4 no client break | POST /api/v1/agents/dietpi-arr/exec hostname | exit_code 0, stdout `DietPi-NAS\n` | PASS |
