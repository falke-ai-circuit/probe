# P33-20 — T4 CLOSE-OUT: allowed-cidr reduction + 7701 MASQUERADE drop

unit: P33-20
owner: operative
workflow: wf_probe1 / P33
reviewed_by: reviewer
verdict: NEEDS-REVIEW
sha: c8ff2a82701eacb16777f05385a58c25ae2f2442
Commit: c8ff2a82701eacb16777f05385a58c25ae2f2442
verdict_sha_of_head: c8ff2a82701eacb16777f05385a58c25ae2f2442

## Verdict table

| # | acceptance item | method | evidence (from disk) | verdict |
|---|-----------------|--------|----------------------|---------|
| A1 | new container args + new `[server] IP filtering enabled: allowed CIDRs …` line | `docker inspect .Config.Cmd`; `docker logs` | `--allowed-cidr 100.64.0.0/10,94.250.181.36/32`, `--tls-addr 0.0.0.0:7701`, `--tls-posture require`; log `2026/12/30 04:38:37 [server] IP filtering enabled: allowed CIDRs 100.64.0.0/10,94.250.181.36/32 (+ localhost)` | PASS |
| A2 | Hetzner request -> 403 + IP filter log line naming the source | `curl -sk -D - https://139.99.209.235:7701/api/v1/health` from 128.140.61.103 | `HTTP/2 403`, body `forbidden`; log `2026/12/30 04:39:40 [server] IP filter: 403 128.140.61.103 for /api/v1/health` | PASS |
| A3 | allowed clients still active: registry last_seen for gorproxmox and radxa-e54c after the recreate | registry.json + docker logs + probe | `gorproxmox 1.20.18 active last_seen=2026-12-30T04:40:58Z connection_started_at=04:38:40Z last_heartbeat=04:40:40Z`; `radxa-e54c 1.20.18 active connection_started_at=04:38:40Z last_heartbeat=04:40:40Z last_seen=2026-12-30T00:58:41Z (field not rewritten)`; log `04:38:40 [server] agent connected: gorproxmox`, `04:38:40 [server] agent connected: radxa-e54c`; radxa tailnet 100.71.4.28:7701 -> 200; 94.250.181.36 traffic present in logs (TLS handshake lines, not 403) | PASS |
| A4 | MASQUERADE rule gone and persisted | `iptables -t nat -S`; `grep -c "MASQUERADE.*7701" /etc/iptables/rules.v4` | nat list has only the two PREROUTING DNAT lines; rules.v4 count = 0 (backup `/root/rules.v4.p3320bak`) | PASS |

## 1. Change

Live compose file found at `/docker/operator-op01/docker-compose.yml` (CT100) — the repo copy at
`/docker/agent-core/data/workspace-operative/probe/docker-compose.yml` was a stale mirror (image ae9b044, no TLS flags).
Backup: `/docker/operator-op01/docker-compose.yml.bak-pre-P33-20`. New file mirrors the running container
(image `sha256:7edb1a24…`, container_name `operator-op01-probe-1-v12014`, port 7701, four volumes incl.
`/var/lib/probe` secrets, TLS flags, `--allowed-cidr 100.64.0.0/10,94.250.181.36/32`, `--e2e=true`).
`docker compose config` validated; container brought up with `docker compose -f … up -d` (not `docker run`).

Healthcheck: the old /dev/tcp plaintext probe cannot work on a TLS-only 7701 — replaced with
`printf "GET /api/v1/health HTTP/1.0\r\n\r\n" | openssl s_client -quiet -connect 127.0.0.1:7701 -CAfile /data/runtime/ca/ca.crt | head -1 | grep -q " 200 "`
(openssl present in the image). Container: `5de5e4d6632c`, StartedAt `2026-12-30T04:38:36.804599796Z`,
`Up 9 minutes (healthy) 0.0.0.0:7701->7701/tcp`. Old container parked as `operator-op01-probe-1-v12014-p3320old` (rollback).

```
$ docker inspect operator-op01-probe-1-v12014 --format '{{json .Config.Cmd}}'  (excerpt)
--allowed-cidr 100.64.0.0/10,94.250.181.36/32 … --tls-posture require --tls-addr 0.0.0.0:7701 --tls-host 139.99.209.235,10.10.10.100

$ docker logs … | grep "IP filtering enabled"
2026/12/30 04:38:37 [server] IP filtering enabled: allowed CIDRs 100.64.0.0/10,94.250.181.36/32 (+ localhost)
```

## 2. Host NAT (falke-ovh)

```
$ iptables -t nat -D POSTROUTING -d 10.10.10.100/32 -p tcp -m tcp --dport 7701 -j MASQUERADE
$ netfilter-persistent save          # run-parts … 25-ip6tables save
$ iptables -t nat -S | grep -E "7701|443"
-A PREROUTING -i vmbr0 -p tcp -m tcp --dport 443  -j DNAT --to-destination 10.10.10.100:7701
-A PREROUTING -i vmbr0 -p tcp -m tcp --dport 7701 -j DNAT --to-destination 10.10.10.100:7701
$ grep -c "MASQUERADE.*7701" /etc/iptables/rules.v4
0
```

## 3. Hetzner refusal (from 128.140.61.103)

```
$ curl -sk -m 12 -D - https://139.99.209.235:7701/api/v1/health
HTTP/2 403
content-type: text/plain; charset=utf-8
BODY: forbidden

$ docker logs … | grep 128.140.61.103
2026/12/30 04:39:40 [server] IP filter: 403 128.140.61.103 for /api/v1/health
2026/12/30 04:40:00 [server] IP filter: 403 128.140.61.103 for /api/v1/health
```

## 4. Allowed clients after the recreate (04:38:37)

```
gorproxmox  1.20.18 active  last_seen=2026-12-30T04:40:58Z  connection_started_at=2026-12-30T04:38:40Z  last_heartbeat=2026-12-30T04:40:40Z
radxa-e54c  1.20.18 active  last_seen=2026-12-30T00:58:41Z  connection_started_at=2026-12-30T04:38:40Z  last_heartbeat=2026-12-30T04:40:40Z
04:38:40 [server] agent connected: gorproxmox (linux/amd64, mode=outbound, protocol=2)
04:38:40 [server] agent connected: radxa-e54c (linux/arm64, mode=outbound, protocol=2)
```
radxa-e54c `last_seen` field reads 00:58:41Z (not rewritten by the heartbeat path) — `connection_started_at`
and `last_heartbeat` are the fresh post-recreate values. `dispatchable` in registry.json is a stored field (the API
computes it per read); not re-measured via API because the operator call from CT100 now matches the filter (below).

Honest note on the two allowed sources:
- radxa tailnet: from CT100 `curl -sk https://100.71.4.28:7701/api/v1/health` -> `200` (probed; radxa's own server).
- site SNAT 94.250.181.36: probed `https://94.250.181.36:443/api/v1/health` from CT100 -> `code 000` (no route from
  CT100 to that address); the log shows live TLS traffic from 94.250.181.36 (e.g. `04:41:40 http: TLS handshake error
  from 94.250.181.36:33662: EOF`) and gorproxmox reconnected at 04:38:40 — the SNAT path passes the filter.

## 5. Side effect to note

With MASQUERADE gone the container sees real source addresses, so the operator path from CT100
(`https://10.10.10.100:7701`) is now itself filtered: `[server] IP filter: 403 10.10.10.100 for /api/v1/health`.
API calls must come from the tailnet range or the site SNAT, or from inside the container (loopback exempt).

## 6. Rollback

`docker compose -f /docker/operator-op01/docker-compose.yml` from the backup
(`docker-compose.yml.bak-pre-P33-20`, or the older parked container `…-p3320old`) + restore
`/root/rules.v4.p3320bak` + `netfilter-persistent reload`.

## 7. Open item

Operator-side API access from CT100 (10.10.10.100) is now 403 by design — any script that calls the probe API from
CT100 must move to a tailnet/SNAT source or the container loopback.
