# P33-17 — PORT TOPOLOGY BACK TO 7701 wss, 443 DNAT -> 7701

unit: P33-17
owner: operative
workflow: wf_probe1 / P33
reviewed_by: reviewer
verdict: NEEDS-REVIEW
sha: c61d265690aa9332761c0df11f31c9a8c33d8d5b
Commit: c61d265690aa9332761c0df11f31c9a8c33d8d5b
verdict_sha_of_head: c61d265690aa9332761c0df11f31c9a8c33d8d5b

## Verdict table

| # | acceptance item | method | evidence (from disk) | verdict |
|---|-----------------|--------|----------------------|---------|
| A1 | `openssl s_client -connect 139.99.209.235:443 -servername 139.99.209.235` -> TLSv1.3 + PROBE-CA | from Hetzner 128.140.61.103 | `subject=O = PROBE, CN = 139.99.209.235`, `issuer=O = PROBE, CN = PROBE-CA`, `Verify return code: 0 (ok)`, `Protocol: TLSv1.3`, `Cipher: TLS_AES_128_GCM_SHA256` | PASS |
| A2 | `openssl s_client -connect 139.99.209.235:7701` -> same handshake | from Hetzner | same subject/issuer/verify code/TLSv1.3 | PASS |
| A3 | plaintext http on 443 and 7701 -> refuses | `curl http://…:443/` and `:7701/health` | 443: `code=000 err=Recv failure: Connection reset by peer`; 7701: same | PASS |
| A4 | gorproxmox active + dispatchable, liveness ws; one exec round-trip exit 0 | `GET /api/v1/agents`, `POST /api/v1/agents/gorproxmox/exec` | `gorproxmox 1.20.18 active True ws plaintext 2026-12-29T20:42:24Z`; exec `{"ok":true,"data":{"exit_code":0,"stdout":"proxmox\n",...}}` | PASS |
| A5 | radxa probe server on 7701 wss: /health over wss 7701 from the radxa host; radxa-e54c agent active | `curl --cacert radxa-ca https://100.71.4.28:7701/health`; OVH agents | `{"active_agents":0,"server_version":"v1.20.18",…,"status":"ok",…}`; `radxa-e54c 1.20.18 active True ws … 20:42:24Z` | PASS |
| A6 | `[ws] plaintext upgrade` grep count 0 on both servers | docker logs since restart | OVH `0`; radxa `0` | PASS |
| A7 | started-at only the intended container; data volumes intact | `docker inspect StartedAt` diff on CT100; mounts | diff = 1 row changed (probe) + 1 parked row added; volumes unchanged (`operator-op01_probe-data:/data`, runtime, logs, secrets) | PASS |

## 1. OVH — listener to 7701, DNAT 443 + 7701 -> 7701

Container `operator-op01-probe-1-v12014` recreated from the same image
(`sha256:7edb1a24…`, v1.20.18) with the same 4 volumes and the same flags except `--tls-addr 0.0.0.0:7701`
(`--tls-posture require --tls-host 139.99.209.235,10.10.10.100`, `--addr 0.0.0.0:7701`), publishing `0.0.0.0:7701->7701`
(443 no longer published). Old container parked: `operator-op01-probe-1-v12014-p3317old` (rollback).
New container `23b56df186df…`, StartedAt `2026-12-29T20:39:11.481424666Z`.

```
2026/12/29 20:39:14 [ca] ca.crt sha256=8e3083d433df6ab9e00715d02c4f5a790d8be28d12adc900dd1b0160427aa263 serial=326643779569584391989194264164811372799 notAfter=2036-07-31T16:11:59Z
2026/12/29 20:39:14 [server] starting TLS on 0.0.0.0:7701
```

Host DNAT (persisted to /etc/iptables/rules.v4):

```
-A PREROUTING -i vmbr0 -p tcp -m tcp --dport 443  -j DNAT --to-destination 10.10.10.100:7701
-A PREROUTING -i vmbr0 -p tcp -m tcp --dport 7701 -j DNAT --to-destination 10.10.10.100:7701
-A POSTROUTING -d 10.10.10.100/32 -p tcp -m tcp --dport 7701 -j MASQUERADE
```

`/api/v1/settings` (https 7701, CA-verified): `{'enabled': True, 'cert_path': '/data/runtime/ca/tls/server.crt', 'key_path': '/data/runtime/ca/tls/server.key', 'client_ca_path': '', 'ca_configured': False, 'mtls_active': False, 'state': 'require_tls'}`

## 2. Handshakes / refusals (from Hetzner 128.140.61.103)

```
== s_client 443
subject=O = PROBE, CN = 139.99.209.235
issuer=O = PROBE, CN = PROBE-CA
Verify return code: 0 (ok)
    Protocol  : TLSv1.3
    Cipher    : TLS_AES_128_GCM_SHA256
== s_client 7701
subject=O = PROBE, CN = 139.99.209.235
issuer=O = PROBE, CN = PROBE-CA
Verify return code: 0 (ok)
    Protocol  : TLSv1.3
    Cipher    : TLS_AES_128_GCM_SHA256
== plaintext 443
code=000 err=Recv failure: Connection reset by peer
== plaintext 7701
code=000 err=Recv failure: Connection reset by peer
```

## 3. Clients

```
gorproxmox 1.20.18 active True  ws plaintext 2026-12-29T20:42:24Z
radxa-e54c 1.20.18 active True  ws plaintext 2026-12-29T20:42:24Z
gorproxmox-443 1.20.14 inactive False registry-only
dietpi-arr 1.20.13 inactive False registry-only
balrog-win 1.20.13 inactive False registry-only

POST https://10.10.10.100:7701/api/v1/agents/gorproxmox/exec {"command":"hostname"}
{"ok":true,"data":{"duration_ms":1,"exit_code":0,"principal":"root","replayed":false,"stdout":"proxmox\n","timed_out":false,…}}
```

Server log after restart: `20:40:24 [server] agent connected: radxa-e54c (linux/arm64, mode=outbound, protocol=2)`,
`20:40:24 [server] agent connected: gorproxmox (linux/amd64, mode=outbound, protocol=2)`.
`[ws] plaintext upgrade` count since 20:39: **0**.

## 4. Radxa — 7701 wss

Container `probe-radxa-v12014` recreated (same image digest, same volumes, same args) adding
`--tls-posture require --tls-addr 0.0.0.0:7701 --tls-host 100.71.4.28,radxa-e54c,192.168.137.11`. Old container parked
`probe-radxa-v12014-p3317old`. New container `a135a6b284cf…`.

```
2026/12/29 20:41:43 [ca] ca.crt sha256=b205e8a21a78212e6bdda3cf2d20a4ba0d49e9c508a21c0a9247be8778ad68e3 serial=177618207775967984920125893789566802926 notAfter=2036-11-21T22:30:49Z
2026/12/29 20:41:43 [tls] issued server leaf serial=75730481419857646188072962807612783172 notAfter=2027-03-29T20:41:43Z sans=IP:100.71.4.28,IP:192.168.137.11,DNS:radxa-e54c
2026/12/29 20:41:43 [server] starting TLS on 0.0.0.0:7701
```

`curl --cacert radxa-ca https://100.71.4.28:7701/health` (from falke-ovh, tailnet):
`{"active_agents":0,"server_version":"v1.20.18","stale_agents":2,"stale_threshold_seconds":90,"status":"ok","total_agents":2,"uptime_seconds":25}`
plaintext http on 7701: `code=000 err=Empty reply from server`. `[ws] plaintext upgrade` count: 0.
radxa-e54c agent: active (OVH list above; its systemd unit `radxa-e54c-agent` connects wss://139.99.209.235:443/ws, unchanged).

## 5. StartedAt (CT100)

```
$ diff /root/p3317_startedat_before.txt /root/p3317_startedat_after.txt
19c19
< /operator-op01-probe-1-v12014 2026-12-29T15:31:47.225219105Z
---
> /operator-op01-probe-1-v12014 2026-12-29T20:39:11.481424666Z
21a22
> /operator-op01-probe-1-v12014-p3317old 2026-12-29T15:31:47.225219105Z
```
Only the intended container changed (parked row is the superseded instance, kept for rollback).

## 6. Open item

New clients built on OVH now get `wss://<tls-host>:7701/ws` (builder derives from the TLS listener port) — the SANs on the
leaf are still `139.99.209.235,10.10.10.100` and the builder must pick a host; if a builder run resolves to a host outside
the SAN list it will be refused (existing behaviour). Radxa leaf SANs cover 100.71.4.28 / radxa-e54c / 192.168.137.11 only
— clients on other radxa addresses (192.168.137.12x, 10.70.x) will fail TLS verification until added via `--tls-host`.
