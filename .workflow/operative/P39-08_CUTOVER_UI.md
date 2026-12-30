```
unit: P39-08
workflow: wf_probe1
milestone: P39 — HOST CUTOVER UI (P39-03/04 deploy)
owner: operative=infra
reviewed_by: pending-review
verdict: PASS
verdict_sha_of_head: 57e5afa760eb6ea35ce03b7caf866f410c5616d1
sha: 57e5afa760eb6ea35ce03b7caf866f410c5616d1
open: radxa restart needs peer re-arm PUT (listen ":7701") + dietpi probe-client restart to re-register the relayed child (same as P39-07); exec hostname on the radxa host agent returns the container id (cba56ad3e75f)
```

**Commit:** 57e5afa760eb6ea35ce03b7caf866f410c5616d1

# P39-08 — HOST CUTOVER for P39-03/04 (UI unification + favicon) at 0d70c53

Repo: /opt/data/workspace-operative/probe, build worktree at 0d70c53. Measurements 2026-12-30 22:00–22:07Z.

## A1 — build + deploy (same route as P39-07: bind the binary into the container)

Build: `git worktree add …/p3908-wt 0d70c53`; `GOROOT=/opt/data/sdk/go1.25.0-stock GOPATH=/opt/data/gopath GOFLAGS=-mod=vendor CGO_ENABLED=0 GOOS=linux GOARCH=<arch> go build -trimpath -buildvcs=true -ldflags "-X github.com/falke-ai-circuit/probe/internal/version.Semver=1.20.18" ./cmd/probe/`
- amd64: `probe-cli-amd64-0d70c53` 17,901,180 B sha256 `b441e82bcb7fa521dcdde7c215aab7ce16dedf97e7d58af725df8a66cdf738e4`
- arm64: `probe-cli-arm64-0d70c53` 16,794,803 B sha256 `0f17aa255e1eabcd65a180d4158983fe050a35532fadb115229aacc2c333e572`

OVH (CT100 container operator-op01-probe-1-v12014):
- binary pushed to `/docker/agent-core/data/workspace-operative/probe/bin/probe-cli-amd64-0d70c53` (sha matches); compose `/docker/operator-op01/docker-compose.yml` backup `.bak-p39-08`, bind line changed `probe-cli-amd64-39e95d9:/app/probe:ro` → `probe-cli-amd64-0d70c53:/app/probe:ro` (line 17); `docker compose up -d` → `Container operator-op01-probe-1-v12014 Recreated/Starting/Started`.
- AFTER: `Up 9 seconds (healthy)`; `docker exec … sha256sum /app/probe` → `b441e82bcb7fa521dcdde7c215aab7ce16dedf97e7d58af725df8a66cdf738e4`; `/app/probe --version` → `PROBE v1.20.18`.

radxa (100.71.4.28, host via paramiko ssh, user radxa):
- binary at `/home/radxa/probe-bin/probe-cli-arm64-0d70c53` (sha matches); old container renamed `probe-radxa-v12014-p3908pre` (stopped); new container `probe-radxa-v12014` id `cba56ad3e75f` with same image + same cmd + `-v /home/radxa/probe-bin/probe-cli-arm64-0d70c53:/app/probe:ro -e PROBE_TLS_SKIP_VERIFY=true -e SSL_CERT_FILE=/data/ca/ovh-ca.pem`.
- AFTER: `Up 8 seconds`; `docker exec … sha256sum /app/probe` → `0f17aa255e1eabcd65a180d4158983fe050a35532fadb115229aacc2c333e572`; `--version` → `PROBE v1.20.18`.
- post-restart: `PUT /api/v1/peers/radxa` (upstream wss://139.99.209.235:443/ws, listen ":7701", ca_pem OVH CA) → `"link_state":"connected","updated_at":"2026-12-30T22:04:04Z"`; dietpi probe-client restarted 22:04:09 → `Connected.`; OVH topology node radxa: `type:"server"`, `modes:"listen=:7701"`, children `["relay/fwd-srv-073dd2f8/dietpi-arr"]`, aliases `["fwd-srv-073dd2f8"]`, host_id `cba56ad3e75f`.

## A2 — UI/favicon before → after (curl, both hosts)

BEFORE (22:00Z, both OVH and radxa): `GET /favicon.ico` → `HTTP/2 200`, `content-type: text/html; charset=utf-8`, `content-length: 445` (pre-P39-03/04 fallback).

AFTER (22:05Z):
- OVH: `HTTP/2 200`, `content-type: image/x-icon`, `content-length: 8025`
- radxa: `HTTP/2 200`, `content-type: image/x-icon`, `content-length: 8025`
- index asset reference both: `assets/index-C49pRtEk.js` + `assets/index-yEFMwJM6.css`; asset fetch → `200 text/javascript; charset=utf-8 371594` on both.

## A3 — no break (exec)

- `POST /api/v1/agents/dietpi-arr/exec {"command":"hostname"}` → `{"ok":true,"data":{"exit_code":0,"principal":"dietpi","stdout":"DietPi-NAS\n","started_at_utc":"2026-12-30T22:06:11.058127809Z"}}`
- `POST /api/v1/agents/radxa/exec {"command":"hostname"}` → `{"ok":true,"data":{"exit_code":0,"principal":"root","stdout":"cba56ad3e75f\n","started_at_utc":"2026-12-30T22:06:37.037034924Z"}}`

## Verdict table

| row | method | evidence | verdict |
|---|---|---|---|
| A1 deployed 0d70c53 both hosts | docker exec sha+version; compose bind / docker run bind | OVH sha b441e82b…, radxa sha 0f17aa25…, both `PROBE v1.20.18`; before = 39e95d9 builds (6d2f8762…/4d002fcd…) | PASS |
| A2 live UI serves new favicon/assets | curl headers + body size on both | before 200 text/html 445 B → after 200 image/x-icon 8025 B; index-C49pRtEk.js 200 text/javascript 371594 | PASS |
| A3 no client break | OVH exec hostname on dietpi-arr + radxa | both exit_code 0, stdout DietPi-NAS / cba56ad3e75f | PASS |
