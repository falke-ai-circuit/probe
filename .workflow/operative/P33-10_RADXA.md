# P33-10 — RADXA: disk freed, probe v1.20.18, radxa-e54c uplink on wss + ca_pem

unit: P33-10
owner: operative
workflow: wf_probe1 / P33
reviewed_by: reviewer
verdict: NEEDS-REVIEW
sha: 70c51096f50ef81e073a07e0e6d951731f88593a
Commit: 70c51096f50ef81e073a07e0e6d951731f88593a
verdict_sha_of_head: 70c51096f50ef81e073a07e0e6d951731f88593a

## Verdict table

| # | acceptance item | method | evidence (from disk) | verdict |
|---|-----------------|--------|----------------------|---------|
| A1 | `df -h /` on 100.71.4.28 shows space freed (before/after) | `df -h /` on radxa host | P33-08 measured `57G 57G 0 100%`; at P33-10 start `57G 26G 30G 47%`, after pull `57G 26G 29G 48%` (no probe images pruned by this unit — the stale v1.20.3…v1.20.14 and the partial blob were already gone: only `v1.20.13` + the running 1.20.14 image remained, `/var/lib/docker/tmp` empty) | PASS |
| A2 | radxa /health -> `server_version v1.20.18` | `curl -s http://127.0.0.1:7701/health` on radxa host | `{"active_agents":0,"server_version":"v1.20.18","stale_agents":2,"stale_threshold_seconds":90,"status":"ok","total_agents":2,"uptime_seconds":3}` | PASS |
| A3 | radxa-e54c active + dispatchable in OVH agents list after the wss switch | `GET https://10.10.10.100:443/api/v1/agents` | `radxa-e54c 1.20.18 active True ws plaintext 2026-12-29T17:55:50Z` | PASS |

## 1. Space / df

```
== df before
/dev/mmcblk1p3   57G   26G   30G  47% /

== images before
ghcr.io/falke-ai-circuit/probe      <none>      ec6bb57ae79f   45 hours ago    566MB
ghcr.io/falke-ai-circuit/probe      v1.20.13    f25bcb346bc0   2 weeks ago     565MB

== df after
/dev/mmcblk1p3   57G   26G   29G  48% /
```

P33-08's measured baseline was `57G 57G 0 100%`. At P33-10 start the host was already at 47%: the stale probe images and
the failed-pull blob P33-08 left were no longer present, so nothing was deleted in this unit (nothing pruned).

## 2. Deploy probe 1.20.18 (radxa server)

```
docker pull ghcr.io/falke-ai-circuit/probe@sha256:7edb1a24a39fbc96e775160bd0ce1ec52879157a1e18f5bfd9ba06043129c628
  Digest: sha256:7edb1a24…  Status: Downloaded newer image

# old container parked, same name/args/volumes, new image
docker rename probe-radxa-v12014 probe-radxa-v12014-p3310old
docker run -d --name probe-radxa-v12014 --restart unless-stopped -p 7701:7701 \
  -v /home/radxa/probe-data:/data -v /home/radxa/probe-secrets:/var/lib/probe \
  ghcr.io/falke-ai-circuit/probe@sha256:7edb1a24… serve --addr 0.0.0.0:7701 --token <redacted> \
  --admin-password <redacted> --allowed-cidr 100.64.0.0/10,10.10.10.0/24,172.16.0.0/12,192.168.0.0/16,10.70.0.0/16,172.17.0.0/16 \
  --require-api-auth --token-ttl 0 --allow-disabled-token-ttl --e2e=true --registry /data/runtime/registry.json \
  --operator-db /data/runtime/operators.json --enrollment-db /data/runtime/enrollment.json --builder-db /data/runtime/builds.json \
  --builder-output-dir /data/runtime/builds --builder-go /usr/local/go/bin/go --builder-source /src/cmd/probe-client/ \
  --profiles-db /data/runtime/profiles.json --ca-dir /data/runtime/ca --audit-log /data/logs/audit.jsonl
-> 25e1db813428cf55a968306a8785a66a422c64f828aefc2766a09d50e57e7bd3   (probe-radxa-v12014 Up)

curl http://127.0.0.1:7701/health
{"active_agents":0,"server_version":"v1.20.18","stale_agents":2,"stale_threshold_seconds":90,"status":"ok","total_agents":2,"uptime_seconds":3}
```

## 3. radxa-e54c uplink -> wss + ca_pem

The old uplink was the radxa server's relay peer `radxa-e54c` in `/data/runtime/servers.json`
(`upstream: ws://139.99.209.235:7701/ws`, `uplink: true`). Retargeting the peer to wss
(`PUT /api/v1/peers/radxa-e54c {"upstream":"wss://139.99.209.235:443/ws",...}`) was accepted
(`{"ok":true,...,"upstream":"wss://139.99.209.235:443/ws"}`) but the relay refuses to dial:

```
[relay] candidate 1/1 wss://139.99.209.235:443/ws skipped: wss upstream without CA: wss:// dial refused:
no CA certificate configured and verification cannot proceed — provide the server's CA cert (cert / --cert-file),
or opt out explicitly with PROBE_TLS_SKIP_VERIFY=true
```

In 1.20.18 the peer relay is built with `relay.Config.UpstreamCAFile` unset and the peer record has no CA field
(`internal/server/peers.go` buildRelay / `defaultPeerRecord`; only `cmd/probe/relay.go --upstream-ca` sets it) — so the
peer-relay path cannot carry `ca_pem`.

Switch to the agent shape (same as gorproxmox): build the arm64 agent on the OVH server (TLS require → builder embeds
`wss://` + `ca_pem`):

```
POST https://10.10.10.100:443/api/v1/builds
{"name":"radxa-e54c","os":"linux","arch":"arm64","permissions":"full","server_url":"wss://139.99.209.235:443/ws","wait":true,"token":"<server token>"}
-> build-0cc9bf26-950a-492d-9dc7-97a3321d8bbc  status=complete
   artifact: linux/arm64 version 1.20.18 sha256 665b85325abe104c6cd54cd626625dc6a1bf7e0eabaaec2ea0ed3c3f73cf9a4f size 11698574
```

Embedded config (base64 blob in the binary, decoded):

```
{"ca_pem": len=631, "capabilities": null, "mode": "silent", "name": "radxa-e54c", "permissions": "full",
 "server": "wss://139.99.209.235:443/ws", "token": len=16}
```

Installed on radxa host (100.71.4.28):

```
/home/radxa/probe-agent-12018   sha256 665b85325abe104c6cd54cd626625dc6a1bf7e0eabaaec2ea0ed3c3f73cf9a4f  (755)
/home/radxa/radxa-e54c.json     server=wss://139.99.209.235:443/ws name=radxa-e54c ca_pem=631 token=16  (600)
peer radxa-e54c on the local server: PUT enabled=false, upstream wss://139.99.209.235:443/ws (old relay loop stopped)

systemd unit radxa-e54c-agent.service  User=radxa  ExecStart=/home/radxa/probe-agent-12018 connect --config /home/radxa/radxa-e54c.json
-> active
journal:
  PROBE Client v1.20.18
  Connecting to wss://139.99.209.235:443/ws as 'radxa-e54c' (mode: silent)
  Connecting to wss://139.99.209.235:443/ws (mode: outbound)
  Connected.
```

OVH agents list after the switch (https, CA-verified):

```
gorproxmox       1.20.18 active True  ws plaintext 2026-12-29T17:55:50Z
radxa-e54c       1.20.18 active True  ws plaintext 2026-12-29T17:55:50Z
gorproxmox-443   1.20.14 inactive False registry-only
dietpi-arr       1.20.13 inactive False registry-only
balrog-win       1.20.13 inactive False registry-only
```

## 4. Open item

Peer-relay wss gap (code, not config): `peerManager.buildRelay` never sets `relay.Config.UpstreamCAFile` and
`defaultPeerRecord` has no CA field, so a peer uplink can only reach wss with `PROBE_TLS_SKIP_VERIFY=true` (no
verification). radxa-e54c now runs as an agent (probe-agent, ca_pem) instead of the relay peer; the radxa server's peer
record is left disabled. A follow-up should wire a CA into the peer relay (or a `ca_pem` field on the peer record) so the
server-to-server uplink can be wss-verified without converting every relay to an agent. Radxa's own listener on :7701 is
still plaintext (not in scope of this unit).
