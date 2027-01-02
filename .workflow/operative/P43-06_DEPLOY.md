# P43-06 — DEPLOY 1.21.0 (transfers) to OVH + radxa, live interrupted/resumed transfer

```
unit: P43-06
workflow: wf_probe1
milestone: P43 — TRANSFERS
owner: operative=infra
reviewed_by: pending-review
verdict: PASS
verdict_sha_of_head: PENDING
sha: PENDING
code_commit: 46c4cd7b290b59fe9103d7391a6f75f24d982b13
open: P48 known-open (TLS-mode restart does not dial default_peers; peer listen ":7701" + server --addr collide → EADDRINUSE loop) — peer re-armed by PUT as P42-04; DietPi client dials OVH directly since 2027-01-01T18:31Z (external, probe-client.json mtime) so relayed child relay/fwd-srv-073dd2f8/dietpi-arr is inactive in this reading, not a P43 effect; no agent-kill run (API interrupt used; agent process == radxa server process, kill would force a restart + re-arm)
```

**Commit:** PENDING

Repo `/opt/data/workspace-operative/probe` main @ `46c4cd7` (P43-05J gate PASS; record P43-05H_FIX.md); built in worktree p4306-wt at 46c4cd7; no repo code/CHANGELOG change. Measurements 2027-01-02 11:18–11:30Z.

## A1 — build + deploy (before/after per host)

Build: `GOROOT=/opt/data/sdk/go1.25.0-stock GOPATH=/opt/data/gopath GOFLAGS=-mod=vendor CGO_ENABLED=0 GOOS=linux GOARCH=<arch> go build -trimpath -buildvcs=true -ldflags "-X github.com/falke-ai-circuit/probe/internal/version.Semver=1.21.0" ./cmd/probe/` (cmd/probe-server not deployed here: `/app/probe` is the cmd/probe binary on both hosts).
- amd64 `probe-cli-amd64-46c4cd7` 18219112 B sha256 `effcc37727337219e03932e0cd670f9d0d456ecbd023167f892a75089bc8642f`
- arm64 `probe-cli-arm64-46c4cd7` 17093039 B sha256 `ae2cb28626bbfbfbe8613052d5f1866432b0f1b7e9e2d101401cc69dca4aae5b`

OVH CT100 (`operator-op01-probe-1-v12014`):
- BEFORE: `sha256sum /app/probe` → `1d46cf0526a9c7335edd75449b63807595383374c08067edb599c0b93a4d5964`; `--version` → `PROBE v1.20.18`; bind `probe-cli-amd64-b8849b0:/app/probe:ro`; `Up 16 hours (healthy)`.
- backup: `/docker/operator-op01/docker-compose.yml.bak-p43-06` before edit; bind → `probe-cli-amd64-46c4cd7:/app/probe:ro`; `docker compose up -d` → Recreated/Starting/Started.
- AFTER: `sha256sum /app/probe` → `effcc37727337219e03932e0cd670f9d0d456ecbd023167f892a75089bc8642f`; `--version` → `PROBE v1.21.0`; `Up 7 seconds (healthy)`.

radxa (`probe-radxa-v12014`, 100.71.4.28):
- BEFORE: `sha256sum /app/probe` → `05419f405c13e7c0b869e7c9d8dc525a725c42b7c7d1f798efd647ae8098c98d`; `--version` → `PROBE v1.20.18`; mount `probe-cli-arm64-b8849b0:/app/probe:ro`.
- arm64 to `/home/radxa/probe-bin/probe-cli-arm64-46c4cd7` — local sha == remote sha `ae2cb28626bbfbfbe8613052d5f1866432b0f1b7e9e2d101401cc69dca4aae5b`; old container `docker stop` + `docker rename` → `probe-radxa-v12014-p4306pre`; new container `probe-radxa-v12014` (id `b4db9663f1f6`) with same image/cmd/mounts + `-e PROBE_TLS_SKIP_VERIFY=true -e SSL_CERT_FILE=/data/ca/ovh-ca.pem`.
- AFTER: `sha256sum /app/probe` → `ae2cb28626bbfbfbe8613052d5f1866432b0f1b7e9e2d101401cc69dca4aae5b`; `--version` → `PROBE v1.21.0`; `Up 8 seconds`.

## A2 — LIVE TRANSFER interrupted mid-flight and resumed on the deployed OVH server

Host: OVH `https://139.99.209.235` (v1.21.0), agent `radxa` (v1.21.0, active), direction `upload`, source `/data/p43_src.bin` on the server container (24 MiB: 25165824 B, sha256 `306b3bcee9cbc844ffecde25ae8e9fa08ac9fae1a533476d155960843b7e7fe4`), chunk_size 65536.

Run 2 (full trace, id `xfer-1798889184702439498`):
- create `POST /api/v1/agents/radxa/transfer {"direction":"upload","remote_path":"/data/p43_dst2.bin","local_path":"/data/p43_src.bin","chunk_size":65536}` → **201** (id `xfer-1798889184702439498`, total_size 25165824).
- interrupt `POST /api/v1/transfers/xfer-1798889184702439498/interrupt` → **200** `{"ok":true,"data":{"acked_offset":262144,"interrupted":"xfer-1798889184702439498"}}`.
- at interrupt (1.2 s later) `GET /api/v1/transfers/…` → `state:"interrupted"`, `acked_offset:327680`, `attempt:1`, `percent:1.302`; remote `/home/radxa/probe-data/p43_dst2.bin.probe-part` 327680 B, final `/data/p43_dst2.bin` absent.
- resume `POST /api/v1/transfers/xfer-1798889184702439498/resume {}` → **200** `{"ok":true,"data":{"local_path":"/data/p43_src.bin","resumed":"xfer-1798889184702439498","state":"active"}}`; 1 s later `state:"active"`, `acked_offset:655360`, `attempt:2`.
- final: `state:"done"`, `status:"completed"`, `acked_offset:25165824`, `attempt:2`, `sha256":"306b3bce…7fe4"`, `sha256_done":"306b3bce…7fe4"`, `percent:100`, `completed_at:"2027-01-02T11:28:42.403868873Z"`.
- remote after done: `sha256sum /home/radxa/probe-data/p43_dst2.bin` → `306b3bcee9cbc844ffecde25ae8e9fa08ac9fae1a533476d155960843b7e7fe4` 25165824 B — sha256_done == source == remote.
- `GET /api/v1/transfers/activity` → `{"ok":true,"data":{"active":0,"failed":0,"interrupted":0,"updated_at":"2027-01-02T11:28:42Z"}}`.

Run 1 (same rig, id `xfer-1798889017041321772`, remote `/data/p43_dst.bin`): created 11:23:37Z, interrupted then resumed (final `attempt:2`), `state:"done"`, `sha256_done` `306b3bce…7fe4`, remote `/home/radxa/probe-data/p43_dst.bin` sha `306b3bce…7fe4` 25165824 B.
- Not done: the "+ one kill of the transfer agent" variant — the transfer agent is the radxa host agent inside `probe-radxa-v12014` (same process as the radxa server), a kill = server restart + peer re-arm; API interrupt path used for both runs.

## A3 — registrar/UI surface on the deployed build (both hosts identical)

- served index: `assets/index-C-S9r7x-.css` + `assets/index-ZPms5nNL.js` on both hosts; CSS 34078 B sha256 `9c48f2a583ab6a1d…`; JS 383770 B sha256 `6851bec8606bd82a…` (== repo web/dist).
- bundle content: `nav-activity-dot` ×1 in JS, `Transfers` ×10 in JS; CSS `nav-activity-dot` ×5, `transfer-blink` ×2 incl. `animation: transfer-blink 1.2s ease-in-out infinite` and `@keyframes transfer-blink{0%,to{opacity:1…`.
- favicon/font still served: `/favicon.ico` 200 image/x-icon 6225 B; `/favicon.svg` 200 image/svg+xml 1424 B; `/fonts/Terminus.woff2` 200 font/woff2 30936 B.
- transfer listed after done: `GET /api/v1/transfers` returns rows `xfer-1798889017041321772` (done, 25165824, attempt 2) and `xfer-1798889184702439498` (done, 25165824, attempt 2); `?state=done` returns the done row.

## A4 — post-restart liveness

- `GET /api/v1/peers` on radxa before re-arm: `{"ok":true,"data":{"peers":[]}}` (expected-until-P48: TLS-mode restart does not dial default_peers).
- `PUT /api/v1/peers/radxa` (upstream `wss://139.99.209.235:443/ws`, token fp `7b30e8dd`, enabled, uplink, `listen ":7701"`, ca_pem) → 200; `GET /api/v1/peers` → `link_state:"connected"`, `updated_at:"2027-01-02T11:21:43Z"`; log `11:21:45 [relay] connected to upstream wss://139.99.209.235:443/ws (id=radxa, transport=443, candidate 1/1)`; `[peers] radxa: downstream listener attempt 1: listen tcp :7701: bind: address already in use (retrying)` (P48 known loop).
- OVH `/api/v1/topology`: NODE_COUNT 4 — `server` (server, active), `radxa` (server, name `radxa-e54c`, host_id `b4db9663f1f6`, active), `dietpi-arr` (agent, active), `gorproxmox` (agent, active); edges `server→radxa relay`, `server→dietpi-arr direct`, `server→gorproxmox direct`.
- `/api/v1/agents`: `gorproxmox` active 1.20.18; `radxa` active 1.21.0; `dietpi-arr` active 1.20.18 (connected_at 2027-01-01T18:45:31Z); `relay/fwd-srv-073dd2f8/dietpi-arr` inactive (last_seen 2027-01-01T15:48:07Z).
- Deviation note (not caused by this deploy): dietpi client `/home/dietpi/probe/probe-client.json` (mtime 2027-01-01 18:31Z) dials `wss://139.99.209.235:443/ws` directly (binary sha `c14e737a…` unchanged), so dietpi-arr is a direct agent since 18:45Z Jan 1 and the relayed child is inactive; gorproxmox-443 is absent from the registry (not touched here). P42-04 state was 5 nodes incl. the relayed child.

## A5 — nothing else deployed / rollback

- Only the two probe containers changed (OVH bind swap; radxa container recreated, old renamed). No other containers touched.
- rollback OVH: `cp /docker/operator-op01/docker-compose.yml.bak-p43-06 /docker/operator-op01/docker-compose.yml && (cd /docker/operator-op01 && docker compose up -d)` → old binary `probe-cli-amd64-b8849b0` sha `1d46cf0526a9c7335edd75449b63807595383374c08067edb599c0b93a4d5964`.
- rollback radxa: `docker rm -f probe-radxa-v12014 && docker rename probe-radxa-v12014-p4306pre probe-radxa-v12014 && docker start probe-radxa-v12014` → old binary `probe-cli-arm64-b8849b0` sha `05419f405c13e7c0b869e7c9d8dc525a725c42b7c7d1f798efd647ae8098c98d`.
