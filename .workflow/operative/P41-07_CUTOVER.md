```
unit: P41-07
workflow: wf_probe1
milestone: P41 — HOST CUTOVER (P41-02..06 + P41-10)
owner: operative=infra
reviewed_by: pending-review
verdict: PASS
verdict_sha_of_head: 0dc163ac10863004c8ebce7a60b297619e55613d
sha: 0dc163ac10863004c8ebce7a60b297619e55613d
open: favicon served as image/x-icon (5176 B) not image/vnd.microsoft.icon; topology child name is relay/radxa/dietpi-arr (peer id) not relay/radxa-e54c/dietpi-arr; relayed exec needs URL-encoded id (%2F) — unencoded path → 404
```

**Commit:** 0dc163ac10863004c8ebce7a60b297619e55613d

# P41-07 — HOST CUTOVER for P41 (build cdf76e5)

Repo: /opt/data/workspace-operative/probe main HEAD cdf76e5. Build worktree at cdf76e5. Measurements 2026-12-31 06:35–06:43Z.

## A1 — build + deploy (same route as P39-07/08)

Build: `GOROOT=/opt/data/sdk/go1.25.0-stock GOPATH=/opt/data/gopath GOFLAGS=-mod=vendor CGO_ENABLED=0 GOOS=linux GOARCH=<arch> go build -trimpath -buildvcs=true -ldflags "-X github.com/falke-ai-circuit/probe/internal/version.Semver=1.20.18" ./cmd/probe/`
- amd64 `probe-cli-amd64-cdf76e5` sha256 `27ac8ea6e9a8ddd9323d20b224bea09537b4b9c6e4aefe9f6048d99e90557c54`
- arm64 `probe-cli-arm64-cdf76e5` sha256 `7250e1f39399dc3a2fe5f1a33280e2943e7b91550762f31544f1c1a6d67e6dc1`

OVH CT100 (`operator-op01-probe-1-v12014`):
- BEFORE: sha `1049bdc6f99f24175c881ebb5541e37cdef029fef9ec9a9203bc5b97a3eccb1f`, UI `assets/index-BBnbOPiv.js` + `index-yEFMwJM6.css`, favicon 8025 text/html-era image/x-icon.
- binary pushed `/docker/agent-core/data/workspace-operative/probe/bin/probe-cli-amd64-cdf76e5`; compose backup `.bak-p41-07`, bind `probe-cli-amd64-2befbc5:/app/probe:ro` → `probe-cli-amd64-cdf76e5:/app/probe:ro` (line 17); `docker compose up -d` → Recreated/Started.
- AFTER: `Up 8 seconds (healthy)`; `sha256sum /app/probe` → `27ac8ea6…`; `--version` → `PROBE v1.20.18`.

radxa (`probe-radxa-v12014`, host 100.71.4.28):
- BEFORE: 0d70c53 build sha `0f17aa25…` (P39-08), UI `assets/index-C49pRtEk.js`.
- arm64 binary to `/home/radxa/probe-bin/probe-cli-arm64-cdf76e5`; old container renamed `probe-radxa-v12014-p4107pre` (stopped); new container id `72541154d3c4` with same image + same cmd + `-v /home/radxa/probe-bin/probe-cli-arm64-cdf76e5:/app/probe:ro -e PROBE_TLS_SKIP_VERIFY=true -e SSL_CERT_FILE=/data/ca/ovh-ca.pem`.
- AFTER: `Up 8 seconds`; `sha256sum /app/probe` → `7250e1f39399dc3a2fe5f1a33280e2943e7b91550762f31544f1c1a6d67e6dc1`; `--version` → `PROBE v1.20.18`.
- post-restart: `PUT /api/v1/peers/radxa` with `listen":":7701"` → `link_state:"connected"`, updated 06:39:22Z; DietPi `systemctl restart probe-client` 06:39:31 → `Connected.`; topology child back.

## A2 — live UI + favicon (both hosts)

- index refs both hosts: `assets/index-ulhSQ9sr.js` + `assets/index-BP4srehx.css`; asset 200 `text/javascript; charset=utf-8` 379443 B.
- `/favicon.ico` both hosts: `HTTP/2 200`, `content-type: image/x-icon`, `content-length: 5176` (before: 8025 B, the P39-04 ANCHOR set).
- NOTE: content-type observed `image/x-icon`, brief expected `image/vnd.microsoft.icon`; body size 5176 B matches.

## A3 — topology + relayed exec + live action

- `/api/v1/topology` node count `5`: `['server', 'radxa', 'dietpi-arr', 'gorproxmox', 'gorproxmox-443']`.
- radxa node: `type:"server"`, `modes:"listen=:7701"`, `aliases:["fwd-srv-073dd2f8"]`, `host_id:"72541154d3c4"`; child: `{"id":"relay/fwd-srv-073dd2f8/dietpi-arr","name":"relay/radxa/dietpi-arr","version":"1.20.18","relayed":true,"via":"radxa","active":true,"forwarded":true}`. Name is `relay/radxa/dietpi-arr` (P41-04 uses peer id `radxa`), brief expected `relay/radxa-e54c/dietpi-arr`.
- relayed client exec: `POST /api/v1/agents/relay%2Ffwd-srv-073dd2f8%2Fdietpi-arr/exec {"command":"hostname"}` → `{"ok":true,"data":{"exit_code":0,"principal":"dietpi","stdout":"DietPi-NAS\n","started_at_utc":"2026-12-31T06:42:58Z"}}`; unencoded id path → `404 page not found`.
- live menu action (decommission, stale inactive row): `POST /api/v1/agents/relay%2Ffwd-srv-073dd2f8%2Fbalrog-win/revoke` → `{"ok":true,"data":{"revoked":"relay/fwd-srv-073dd2f8/balrog-win"}}`; `DELETE …/balrog-win` → `{"ok":true,"data":{"removed":"relay/fwd-srv-073dd2f8/balrog-win"}}`; agents after: 5 rows (stale row gone).

## Verdict table

| row | method | evidence | verdict |
|---|---|---|---|
| A1 both hosts new sha | docker exec sha+version | OVH 27ac8ea6…, radxa 7250e1f3…, both PROBE v1.20.18; before OVH 1049bdc6…, radxa 0f17aa25… | PASS |
| A2 live UI new bundle + favicon | curl index refs, asset, favicon | both: index-ulhSQ9sr.js / index-BP4srehx.css 200; favicon 200 5176 B (content-type image/x-icon observed) | PASS (content-type note) |
| A3 topology child + relayed exec + live action | /api/v1/topology, encoded exec, revoke+delete | child name relay/radxa/dietpi-arr active; exec 200 exit 0 DietPi-NAS; revoke+delete ok; node count 5 | PASS (name note) |
