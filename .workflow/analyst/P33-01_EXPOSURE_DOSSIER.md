# P33-01 — EXPOSURE DOSSIER: public doorways, tokenless endpoints, source IP per layer, the allowlist the guard evaluates, SNAT-to-10.10.10.1

unit: P33-01
owner: analyst=exposure-dossier
repo: /opt/data/workspace-operative/probe  (branch main, commit 547a3a235d79d3e982942b4bec3bae354f36bc90)
measured_at: 2026-12-26 (UTC)
reviewed_by: pending-P33-01R
verdict: NEEDS-REVIEW
verdict_sha_of_head: 547a3a235d79d3e982942b4bec3bae354f36bc90

Substrate (read-only; no code change, no host change):
- falke-ovh 139.99.209.235 (Proxmox, `vmbr0 inet 139.99.209.235/24`, `vmbr1 inet 10.10.10.1/24`) — reachable via `ssh -i /opt/data/.ssh/hostinger_key root@139.99.209.235`
- CT100 10.10.10.100 — `pct exec 100` from the host; probe container `operator-op01-probe-1-v12013`, `0.0.0.0:7701->7701/tcp`
- external vantage: falke-pbs-hetzner 128.140.61.103 (`ssh -i /opt/data/.ssh/hetzner_vps_key`), a different network, used for all "as the internet" requests
- analyst container egress is on the SAME host (hairpin, `ifconfig.me` = 139.99.209.235): from there 80/443/7703 are refused because PREROUTING only has a vmbr1 rule for 7701. Every doorway verdict below therefore uses the Hetzner vantage; the hairpin is itself evidence for the `-i` matching.

---

## 1. Doorways — every DNAT rule, enumerated

Method: `iptables -t nat -S` + `-L -v -x -n --line-numbers` on falke-ovh at 2026-12-26T13:27:32Z (`nft list ruleset` → 0 dnat/masquerade hits; portable ruleset).

```
PREROUTING (vmbr0 = public NIC):
 1  vmbr0  tcp dpt:7701        DNAT → 10.10.10.100:7701      3,358,148 pkts
 2  vmbr0  tcp dpt:7703        DNAT → 10.10.10.100:7703          166 pkts
 3  vmbr0  tcp dpt:80          DNAT → 10.10.10.100:7701        142,123 pkts
 4  vmbr0  tcp dpt:443         DNAT → 10.10.10.100:7701        672,227 pkts
 5  tailscale0 dpt:9223        DNAT → 10.10.10.100:9223             5 pkts
 6  -d 139.99.209.235/32 -i vmbr1 tcp dpt:7701 → 10.10.10.100:7701  79,153 pkts
 7  tailscale0 dpt:9130:9140   DNAT → 10.10.10.100                   663 pkts
POSTROUTING:
 -A POSTROUTING -j ts-postrouting
 -A POSTROUTING -s 10.10.10.0/24 -o vmbr0 -j MASQUERADE
 -A POSTROUTING -d 10.10.10.100/32 -p tcp --dport 7701 -j MASQUERADE    4,257,516 pkts
 -A ts-postrouting -m mark --mark 0x40000/0xff0000 -j MASQUERADE
FORWARD policy ACCEPT
```

| # | public doorway | DNAT target | listener on CT100 | verdict |
|---|---|---|---|---|
| D1 | 139.99.209.235:80 | 10.10.10.100:7701 | docker-proxy pid 1557100 0.0.0.0:7701 | PROVEN, live |
| D2 | 139.99.209.235:443 | 10.10.10.100:7701 | same | PROVEN, live — speaks plain HTTP (TLS ClientHello → `wrong version number`) |
| D3 | 139.99.209.235:7701 | 10.10.10.100:7701 | same | PROVEN, live |
| D4 | 139.99.209.235:7703 | 10.10.10.100:7703 | NONE (`ss -ltnp` on CT100 → only :7701; docker ps → no 7703) | DANGLING: rule exists with 166 pkts, connect refused (254 ms, from Hetzner) |
| D5 | tailscale0:9223 | 10.10.10.100:9223 | — | tailnet-only ingress (`-i tailscale0`); not reachable from Hetzner or from the analyst container |
| D6 | tailscale0:9130-9140 | 10.10.10.100 (all ports) | CT100 publishes 9130-9140 (agent-core) | tailnet-only ingress |
| D7 | (not public) vmbr1, dst 139.99.209.235:7701 | 10.10.10.100:7701 | same docker-proxy | hairpin path for host-local containers; reachable from the analyst container (7701 → 200), refused for 80/443/7703 because no vmbr1 rule exists for them |

---

## 2. What answers on each doorway, without a token (measured by request)

Method: from 128.140.61.103 (Hetzner) at 2026-12-26T13:30:22Z, `curl -s -m 6 http://139.99.209.235:<port><path>`.

| port | /health | /api/v1/health | /api/v1/agents | / | verdict |
|---|---|---|---|---|---|
| 80 | 200 | 200 | 401 | 200 | answers = the probe server on 7701, identical to 7701 |
| 443 | 200 | 200 | 401 | 200 | same (plain HTTP; TLS handshake fails) |
| 7701 | 200 | 200 | 401 | 200 | direct |
| 7703 | 000 connection refused | 000 | 000 | 000 | no listener; DNAT blackhole |

Tokenless route sweep at 7701 (same vantage):

| status | paths |
|---|---|
| 200 | /health (150 B, active_agents 2, server_version v1.20.13, total 3), /api/v1/health (300 B), / (SPA index.html 445 B), /openapi.json (41,474 B) |
| 200 but not an endpoint | /metrics, /healthz → 445 B SPA index.html (not in isReservedPath ui.go:17-24 → SPA fallback) |
| 401 | /ws, /api/v1/agents, /api/v1/servers, /api/v1/topology, /api/v1/chain, /api/v1/relays, /api/v1/peers, /api/v1/settings, /api/v1/security/status, /api/v1/credentials, /api/v1/operators, /api/v1/audit, /api/v1/builds, /api/v1/tasks, /api/v1/flows, /api/v1/enrollment-tokens, /api/v1/agents/revoked, /api/agents, /api/agent/x, /download/nonexistent, /api/download/nonexistent |
| 502 | /logreport/ — no auth gate in the handler (server_proxy.go:73-88), proxies to http://localhost:8642 with no token check; 502 = nothing listening there |
| 404 | /api/v1/version (path does not exist) |

What /api/v1/health returns without a token: `{"active_agents":2,"identity":{"name":"add4045f5ced","listen_addr":"add4045f5ced:7701","version":"v1.20.13","role":"local"},"ping_timeouts_total":738,"server_version":"v1.20.13","stale_agents":1,"stale_threshold_seconds":90,"status":"ok","total_agents":3,"uptime_seconds":1011805}` — names the server identity and fleet shape; no tokens, no paths, no secret.

Code: /health = server_health.go:11 (no auth call); /api/v1/health = api_v1.go:584 (no v1CheckAuth); /openapi.json = openapi.go:564 (no auth call); UI registered in ui.go:28-45; v1 auth gate = api_v1.go:87-120 (`--require-api-auth` on → 401, measured).

---

## 3. Real source IP at each layer

| layer | value seen | evidence |
|---|---|---|
| client (Hetzner) | 128.140.61.103 | `curl -4 ifconfig.me` on 128.140.61.103 → 128.140.61.103 |
| host PREROUTING, pre-DNAT, pre-SNAT | src=128.140.61.103 dst=139.99.209.235 dport=7701 | `conntrack -L` on falke-ovh: `tcp … src=128.140.61.103 dst=139.99.209.235 sport=56756 dport=7701 src=10.10.10.100 dst=10.10.10.1 sport=7701 dport=56756 [ASSURED]` (reply tuple names 10.10.10.1 as the far side) |
| host POSTROUTING, after MASQUERADE | 10.10.10.1 | rule `-A POSTROUTING -d 10.10.10.100/32 -p tcp --dport 7701 -j MASQUERADE`; egress IF is vmbr1 (`ip route get 10.10.10.100` → `dev vmbr1 src 10.10.10.1`); vmbr1 inet 10.10.10.1/24 → MASQUERADE takes 10.10.10.1 |
| CT100 → docker publish → container | 10.10.10.1 unchanged (no CT-level rewrite) | container log lines from the three Hetzner probes: `2026/12/26 13:30:23 [server] missing bearer token from 10.10.10.1:50304: /api/v1/agents`, then 13:30:26 :34444, 13:30:28 :56772 |
| probe app `r.RemoteAddr` | 10.10.10.1 | same log lines; server_token.go:214/221 print `r.RemoteAddr` |
| probe guard `clientIP(r)` | 10.10.10.1 when no XFF; **first X-Forwarded-For value when the header is present** | server.go:716-734 |

So: the only layer that ever holds the real client IP is the host's conntrack/conntrack tuple. Everything from CT100 up sees 10.10.10.1.

---

## 4. The allowlist the guard actually evaluates

Live flags (from `docker inspect --format '{{json .Config.Cmd}}' operator-op01-probe-1-v12013`, 2026-12-26):
`--allowed-cidr 100.64.0.0/10,10.10.10.0/24,172.16.0.0/12` · `--require-api-auth` · `--token-ttl 0 --allow-disabled-token-ttl` · `--e2e=true` · `--blacklist-cidr ""` · no `--relay-allowlist`.

Live startup log (CT100, 2026-12-14 20:30:14):
`[relay-allowlist] policy=allow-all entries=[]`
`[server] IP filtering enabled: allowed CIDRs 100.64.0.0/10,10.10.10.0/24,172.16.0.0/12 (+ localhost)`

| guard | what it evaluates | code | verdict |
|---|---|---|---|
| ipFilterMiddleware | `--allowed-cidr` (3 CIDRs) + 127.0.0.0/8, ::1/128 appended (server.go:705-712); /ws exempt (server.go:761-763) | server.go:758-776; list at server.go:680-714 | ACTIVE, MEASURED |
| the IP it compares | `clientIP(r)` = first `X-Forwarded-For` entry if the header is present, else `r.RemoteAddr` | server.go:716-734 | MEASURED, and the header is client-controlled |
| blacklistMiddleware | `--blacklist-cidr` = "" → no ranges parsed → inactive | security.go:33-77,100-114 | INACTIVE (empty) |
| relay allowlist | policy=allow-all (flag omitted) → no relay id/fingerprint check | relay_identity.go:19-27; settings_api.go:149-151 | NOT an IP allowlist; allow-all |

XFF proof (from Hetzner, 2026-12-26T13:30, same tokenless path):
- no header → 200
- `X-Forwarded-For: 8.8.8.8` → **403**
- `X-Forwarded-For: 10.10.10.5` → **200**
- `X-Forwarded-For: 8.8.8.8` on :80 → **403**

Consequence: the guard is evaluated against a value the caller can set. Deny is reachable for everyone who sends a foreign XFF (self-403, no auth needed), and allow is trivially restored by sending a 10.10.10.x value. It is not the thing that protects the API — `--require-api-auth` is (401 measured on every /api/v1 route).

---

## 5. SNAT-to-10.10.10.1 — mechanism PROVED, inheriting ports named

Mechanism (all three clauses are measured, not inferred):
1. PREROUTING DNAT rewrites dst to 10.10.10.100:7701 for the four rules in § 1 (80, 443, 7701, vmbr1-dst-public-7701).
2. POSTROUTING then matches the POST-DNAT destination: `-A POSTROUTING -d 10.10.10.100/32 -p tcp --dport 7701 -j MASQUERADE` (4,257,516 pkts).
3. MASQUERADE rewrites the source to the egress interface address; the route is `10.10.10.100 dev vmbr1 src 10.10.10.1` and vmbr1 is 10.10.10.1/24 → source becomes 10.10.10.1. Confirmed end-to-end: conntrack reply tuple `src=10.10.10.100 dst=10.10.10.1`; probe log `from 10.10.10.1:<port>` for a request whose client was 128.140.61.103.

Ports that inherit it (they DNAT into 10.10.10.100:7701, hence match the MASQUERADE rule):

| inheriting doorway | DNAT rule |
|---|---|
| 80 | PREROUTING -i vmbr0 --dport 80 → 10.10.10.100:7701 |
| 443 | PREROUTING -i vmbr0 --dport 443 → 10.10.10.100:7701 |
| 7701 | PREROUTING -i vmbr0 --dport 7701 → 10.10.10.100:7701 |
| 7701 via vmbr1 (dst 139.99.209.235) | PREROUTING -d 139.99.209.235/32 -i vmbr1 --dport 7701 → 10.10.10.100:7701 |

Ports that do NOT inherit it (named so the list is closed): 7703 (DNATs to :7703 — no MASQUERADE rule matches dport 7703; also no listener), tailscale0 9223 and 9130:9140 (DNAT to :9223 and to bare 10.10.10.100; no 7701 MASQUERADE match; tailnet ingress only). The `-s 10.10.10.0/24 -o vmbr0 MASQUERADE` rule is outbound-from-subnet and irrelevant to these doorways. `ts-postrouting` is mark-gated (0x40000) and was not exercised.

Consequence for the guard: 10.10.10.1 ∈ 10.10.10.0/24 (the second allowed-cidr entry), so every external request to 80/443/7701 passes ipFilterMiddleware as if it were internal. At those doorways the IP filter contributes nothing; the bearer token (`--require-api-auth`) is the only gate, plus the tokenless endpoints in § 2.

---

## 6. Observations (found on the way; not required by the brief)

- 443 DNATs to a plain-HTTP listener: a TLS ClientHello gets `wrong version number`; a plain `http://…:443/health` answers 200. Nothing terminates TLS on this host.
- 7703: DNAT rule exists with 166 packets but CT100 has no listener on 7703 — closed port that still eats the DNAT (refused from outside). No owner found in docker ps / ss.
- /logreport/ has no auth gate and proxies to localhost:8642 with whatever the caller sends (502 today because nothing listens there). server_proxy.go:73-88.
- /openapi.json is tokenless: 41,474 B of route/schema documentation describing the whole v1 API.
- The probe container's argv contains `--admin-password <value>` (visible in `docker inspect` / `/proc/<pid>/cmdline` on CT100). Value not copied here. Anyone with docker/host read on CT100 can read the console password.

---

## 7. NOT CHECKED

NOT CHECKED: behaviour of a request from an IP outside 10.10.10.0/24 that is NOT SNAT'd (7703 path) → leaves unsupported the claim that ipFilterMiddleware would have blocked it (the middleware is never reached: no listener).
NOT CHECKED: whether `ts-postrouting` (mark 0x40000) would MASQUERADE tailnet traffic to 10.10.10.100 → leaves the tailnet doorways' source IP unmeasured (they are not reachable from either vantage used here).
NOT CHECKED: host INPUT/FORWARD hardening beyond the shown chains (observed FORWARD policy ACCEPT with two 7701 ACCEPT rules) → no claim made about attack surface on other host ports.
NOT CHECKED: whether any consumer relies on `X-Forwarded-For` to attribute callers → leaves the exposure of the audit log's source IP unassessed (audit uses r.RemoteAddr or clientIP — only clientIP was read here).
NOT CHECKED: CT100 docker iptables (DOCKER chain) → not inspected; the container-observed source (10.10.10.1) already proves no CT-level rewrite on this path.

---

## Commands run

```
ssh -i /opt/data/.ssh/hostinger_key root@139.99.209.235  (falke-ovh)
  iptables -t nat -S; iptables -t nat -L PREROUTING -v -x -n --line-numbers; ... POSTROUTING ... FORWARD
  ip -4 -o addr show vmbr0 | vmbr1 ; ip route get 10.10.10.100 ; conntrack -L | grep dport=7701
  nft list ruleset | grep -ci dnat|masquerade   → 0
  pct exec 100 -- ss -ltnp | grep 7701          → docker-proxy 0.0.0.0:7701
  pct exec 100 -- docker ps --format ...        → operator-op01-probe-1-v12013 0.0.0.0:7701->7701/tcp
  pct exec 100 -- docker inspect --format '{{json .Config.Cmd}}' → flags quoted in § 4
  pct exec 100 -- docker logs operator-op01-probe-1-v12013 | grep "IP filtering enabled|relay-allowlist"
ssh -i /opt/data/.ssh/hetzner_vps_key root@128.140.61.103  (external vantage)
  curl http://139.99.209.235:{80,443,7701,7703,9223}/{health,/api/v1/health,/api/v1/agents,/}
  curl 28-path tokenless sweep → table § 2
  curl -H "X-Forwarded-For: 8.8.8.8" ... :7701/api/v1/health → 403 ; -H "X-Forwarded-For: 10.10.10.5" → 200
  curl -vk https://139.99.209.235:443/health → wrong version number
```

sha256 of this file is recorded by the close artefact / commit message (artefact lives in /opt/data/tmp/probe123/P33/P33_01.md and .workflow/analyst/P33-01_EXPOSURE_DOSSIER.md).
