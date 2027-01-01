```
unit: P42-04
workflow: wf_probe1
milestone: P42 — CUTOVER (P42-01..03: favicon set, theme tokens, Terminus font)
owner: operative=infra
reviewed_by: pending-review
verdict: PASS
verdict_sha_of_head: d62b84e66242d31672646a5794e65916c78514e1
sha: d62b84e66242d31672646a5794e65916c78514e1
open: relayed child re-registers only after the DietPi probe-client restart (post-restart OVH exec was 503 AGENT_UNAVAILABLE until client restart at 01:48:44Z); peer listen ":7701" still logs EADDRINUSE downstream-listener retries; /favicon.ico content-type is image/x-icon (not image/vnd.microsoft.icon)
```

**Commit:** d62b84e66242d31672646a5794e65916c78514e1

# P42-04 — HOST CUTOVER for P42 (build b8849b0)

Repo: /opt/data/workspace-operative/probe main HEAD b8849b0 (content 2d4765b). Built in worktree p4204-wt at b8849b0. Measurements 2027-01-01 01:21–01:50Z.

## A1 — build + deploy

Build: `GOROOT=/opt/data/sdk/go1.25.0-stock GOPATH=/opt/data/gopath GOFLAGS=-mod=vendor CGO_ENABLED=0 GOOS=linux GOARCH=<arch> go build -trimpath -buildvcs=true -ldflags "-X github.com/falke-ai-circuit/probe/internal/version.Semver=1.20.18" ./cmd/probe/`
- amd64 `probe-cli-amd64-b8849b0` 18119894 B sha256 `1d46cf0526a9c7335edd75449b63807595383374c08067edb599c0b93a4d5964`
- arm64 `probe-cli-arm64-b8849b0` 17003789 B sha256 `05419f405c13e7c0b869e7c9d8dc525a725c42b7c7d1f798efd647ae8098c98d`

OVH CT100 (`operator-op01-probe-1-v12014`):
- BEFORE: /app/probe sha `3046b03846d8a8d086bdad215fa8ee05b1a84b5a1891df4339f4673c3e7ab6ad` (bind `probe-cli-amd64-89d65c0:/app/probe:ro`).
- backup: `/docker/operator-op01/docker-compose.yml.bak-p42-04` (2593 B) before edit; bind → `probe-cli-amd64-b8849b0:/app/probe:ro`; `docker compose up -d`.
- AFTER: `sha256sum /app/probe` → `1d46cf0526a9c7335edd75449b63807595383374c08067edb599c0b93a4d5964`; `--version` → `PROBE v1.20.18`; `Up 27 minutes (healthy)`.

radxa (`probe-radxa-v12014`, 100.71.4.28):
- BEFORE: old container (renamed `probe-radxa-v12014-p4204pre`) mount `probe-cli-arm64-d733ca4:/app/probe:ro`, sha `8b933085bf4ab5a8f32d744b0d1a8304d7dc0b87821498f3b69de1298cd1f5fb`.
- new: arm64 to `/home/radxa/probe-bin/probe-cli-arm64-b8849b0` (remote sha == local `05419f40…`); `docker run -d` new container `probe-radxa-v12014` with same image/cmd/mounts + `-e PROBE_TLS_SKIP_VERIFY=true -e SSL_CERT_FILE=/data/ca/ovh-ca.pem`.
- AFTER: `sha256sum /app/probe` → `05419f405c13e7c0b869e7c9d8dc525a725c42b7c7d1f798efd647ae8098c98d`; `--version` → `PROBE v1.20.18`; `Up 25 minutes`.

## A2 — served index + favicon (both hosts)

- index refs on both hosts: `assets/index-Booq8t7_.css` + `assets/index-C8s5wcH2.js` (200 text/css 33481 B sha256 `5f3a912eadc55267474adb66ffe10e6d20d4dc7f220537ca1b38cec7616075b2`; 200 text/javascript 379805 B sha256 `8b63ace6583b0b3735ec11312bd346c9203b0e80699ac840e9261a35223f5592`) — both equal the repo `web/dist` files.
- `/favicon.ico` both hosts 200 `image/x-icon` 6225 B sha256 `10ec558284b2c6f0…`; `/favicon.svg` both 200 `image/svg+xml` 1424 B sha256 `5bf98f71d9b22f7b…`; `/apple-touch-icon.png` 200 image/png 32146 B; `/favicon-32x32.png` 200 image/png 2152 B (all match repo dist hashes).

## A3 — live page: font + theme measured on served CSS (both hosts, identical sha)

- Terminus: `@font-face{font-family:Terminus;src:url(/fonts/Terminus.woff2) format("woff2"),url(/fonts/Terminus.ttf) format("truetype");…}`; `/fonts/Terminus.woff2` 200 font/woff2 30936 B sha256 `91e9490a79fecd90…`; `/fonts/Terminus.ttf` 200 font/ttf 118548 B sha256 `6b8fa4d5b78dc659…`; "Terminus" ×5 in CSS.
- theme tokens: `--bg-primary: #070a08`, `--accent: #2ed66a`, `--border-glow: rgba(46,214,106,.32)`, `--dashboard-glow: 0 0 18px var(--accent-a25), 0 0 42px var(--accent-a12), inset 0 0 18px var(--accent-a04)`, `--dashboard-glow-strong: 0 0 0 1px var(--accent-a30), 0 0 22px var(--accent-a40), 0 0 54px var(--accent-a20)…`, `--graph-node-glow: drop-shadow(0 0 4px var(--accent-a60)) drop-shadow(0 0 14px var(--accent-a30))`; CSS occurrences measured on served css: `glow` 73, `dashboard-glow` 6, `border-glow` 24.
- screenshot: none taken.

## A4 — post-restart liveness + topology

- peer on radxa re-armed: `PUT /api/v1/peers/radxa` (upstream `wss://139.99.209.235:443/ws`, token fp `7b30e8dd`, `listen ":7701"`, ca_pem 630 B) → 200; `GET /api/v1/peers` → `link_state:"connected"`, updated_at `2027-01-01T01:38:38Z`.
- DietPi `probe-client` restart 01:48:44Z → journal `Connecting to wss://radxa-e54c:7701/ws as 'dietpi-arr' (mode: silent)` … `Connected.`
- OVH `/api/v1/topology`: NODE_COUNT 5 — `server` (server, active), `radxa` (server, name `radxa-e54c`, host_id `7505b843aafc`, active, children `[("relay/fwd-srv-073dd2f8/dietpi-arr","relay/radxa-e54c/dietpi-arr", active=true, via="radxa")]`), `dietpi-arr` (agent, inactive), `gorproxmox` (agent, active), `gorproxmox-443` (agent, inactive).
- relayed exec: `POST /api/v1/agents/relay%2Ffwd-srv-073dd2f8%2Fdietpi-arr/exec {"command":"hostname"}` → 200 `{"ok":true,"data":{"exit_code":0,"principal":"dietpi","stdout":"DietPi-NAS\n","started_at_utc":"2027-01-01T01:49:08Z"}}`.
- NOTE (first post-restart attempt, before the DietPi client restart): same call → 503 `AGENT_UNAVAILABLE … relay/fwd-srv-073dd2f8/dietpi-arr has no route`; child appeared only after the client restart (same pattern as P41-07).

## A5 — nothing else deployed / rollback

- Only the two probe containers changed: OVH `operator-op01-probe-1-v12014` (compose bind swap) and radxa `probe-radxa-v12014` (new container, old renamed `probe-radxa-v12014-p4204pre`); no other containers touched.
- rollback OVH: `cp /docker/operator-op01/docker-compose.yml.bak-p42-04 /docker/operator-op01/docker-compose.yml` + `docker compose up -d` → old binary `probe-cli-amd64-89d65c0` sha `3046b03846d8a8d086bdad215fa8ee05b1a84b5a1891df4339f4673c3e7ab6ad`.
- rollback radxa: `docker rm -f probe-radxa-v12014 && docker rename probe-radxa-v12014-p4204pre probe-radxa-v12014 && docker start probe-radxa-v12014` → old binary `probe-cli-arm64-d733ca4` sha `8b933085bf4ab5a8f32d744b0d1a8304d7dc0b87821498f3b69de1298cd1f5fb`.
