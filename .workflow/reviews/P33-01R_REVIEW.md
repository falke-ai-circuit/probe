# P33-01R — GATE of P33-01 exposure dossier (re-measured from the primaries)

```
unit: P33-01R
workflow: wf_probe1
milestone: P33
owner: reviewer=gate-of-exposure-dossier
reviewed_by: reviewer
verdict: PASS
verdict_sha_of_head: e57d52e
graded: /opt/data/tmp/probe123/P33/P33_01.md (= .workflow/analyst/P33-01_EXPOSURE_DOSSIER.md at e57d52e, 180 lines, 14090 B)
graded_repo_head: 89f30031367edcbb503bdf17d6c62aadab02e5e2 (main; `git diff e57d52e..HEAD -- internal/server cmd` empty — code at HEAD is the code the dossier cites)
measured_at: 2026-12-26T14:30:00Z (UTC)
```

## (1) §1 doorway enumeration: PASS

`iptables -t nat -S` on falke-ovh (ssh -i hostinger_key root@139.99.209.235) reproduces the dossier's 7 PREROUTING rules and POSTROUTING exactly:

```
-A PREROUTING -i vmbr0 -p tcp --dport 7701  -j DNAT --to-destination 10.10.10.100:7701
-A PREROUTING -i vmbr0 -p tcp --dport 7703  -j DNAT --to-destination 10.10.10.100:7703
-A PREROUTING -i vmbr0 -p tcp --dport 80    -j DNAT --to-destination 10.10.10.100:7701
-A PREROUTING -i vmbr0 -p tcp --dport 443   -j DNAT --to-destination 10.10.10.100:7701
-A PREROUTING -i tailscale0 -p tcp --dport 9223 -j DNAT --to-destination 10.10.10.100:9223
-A PREROUTING -d 139.99.209.235/32 -i vmbr1 -p tcp --dport 7701 -j DNAT --to-destination 10.10.10.100:7701
-A PREROUTING -i tailscale0 -p tcp --dport 9130:9140 -j DNAT --to-destination 10.10.10.100
-A POSTROUTING -j ts-postrouting
-A POSTROUTING -s 10.10.10.0/24 -o vmbr0 -j MASQUERADE
-A POSTROUTING -d 10.10.10.100/32 -p tcp --dport 7701 -j MASQUERADE
-A ts-postrouting -m mark 0x40000/0xff0000 -j MASQUERADE
```
`-L PREROUTING -v -x -n --line-numbers` live counters: 7701 3,363,194 · 7703 171 · 80 142,180 · 443 672,521 · 9223 5 · vmbr1 79,161 · 9130:9140 663; FORWARD policy ACCEPT. `nft list ruleset | grep -ciE 'dnat|masquerade'` → 0.

7703 is dangling as stated: `pct exec 100 -- ss -ltnp | grep -c ':7703'` → 0; `pct exec 100 -- docker ps --format '{{.Ports}}' | grep -c 7703` → 0; the only 80/443/7701/7703 listener is `docker-proxy pid 1557100 0.0.0.0:7701`. CT100 publishes 9130-9140 via agent-core-hermes-1 (matches D6).

## (2) §2 tokenless responses from Hetzner: PASS

From 128.140.61.103 (`curl -4 ifconfig.me` → 128.140.61.103), one request per doorway × path:

```
80   /health 200 · /api/v1/health 200 · /api/v1/agents 401 · / 200
443  /health 200 · /api/v1/health 200 · /api/v1/agents 401 · / 200
7701 /health 200 · /api/v1/health 200 · /api/v1/agents 401 · / 200
7703 000 (connection refused, 0.255 s) on all four paths
9223 000 from Hetzner (tailnet-only, as D5 states)
openssl s_client -connect 139.99.209.235:443 → ssl3_get_record:wrong version number
```
Body sizes as quoted: /health 150 B, /api/v1/health 300 B, / 445 B, /openapi.json 41,474 B; /metrics → 200 445 B (SPA); /logreport/ → 502. Hairpin from this host (`ifconfig.me` → 139.99.209.235): 7701 → 200, 80/443/7703/9223 → 000 — matches D7 and the `-i` matching claim.

## (3) §4 the guard: PASS

`pct exec 100 -- docker inspect --format '{{json .Config.Cmd}}' operator-op01-probe-1-v12013`:
```
--allowed-cidr 100.64.0.0/10,10.10.10.0/24,172.16.0.0/12  --require-api-auth  --token-ttl 0
--allow-disabled-token-ttl  --e2e=true  --blacklist-cidr ""   (no --relay-allowlist)
```
(+ `--admin-password <value>` present in argv — matches §6; value not copied here.)

Startup log (container StartedAt 2026-12-14T20:30:13Z):
```
2026/12/14 20:30:14 [relay-allowlist] policy=allow-all entries=[]
2026/12/14 20:30:14 [server] IP filtering enabled: allowed CIDRs 100.64.0.0/10,10.10.10.0/24,172.16.0.0/12 (+ localhost)
```
XFF rows re-measured from Hetzner on /api/v1/health: no header → 200; `X-Forwarded-For: 8.8.8.8` → 403; `X-Forwarded-For: 10.10.10.5` → 200; on :80 with 8.8.8.8 → 403.

Code at HEAD (89f3003), read directly:
- `internal/server/server.go:718-734` — `clientIP` returns the first non-empty `X-Forwarded-For` entry, else host part of `r.RemoteAddr` (comment starts 716).
- `internal/server/server.go:761-763` — `/ws` and `/ws/` bypass `ipFilterMiddleware`; 769 applies `isIPAllowed(clientIP(r))`.
- `internal/server/server.go:705-712` — localhost CIDRs appended; `:680-714` builds allowedCIDRs.

## (4) §5 SNAT: PASS

`-A POSTROUTING -d 10.10.10.100/32 -p tcp -m tcp --dport 7701 -j MASQUERADE` present (4,262,931 pkts live). `ip route get 10.10.10.100` → `dev vmbr1 src 10.10.10.1`; vmbr1 10.10.10.1/24.

Conntrack rows prove the rewrite (host `conntrack -L`, reply tuple names 10.10.10.1):
```
tcp 6 431998 ESTABLISHED src=94.250.181.36 dst=139.99.209.235 sport=55196 dport=7701
       src=10.10.10.100 dst=10.10.10.1 sport=7701 dport=55196 [ASSURED]
tcp 6 6 CLOSE src=128.140.61.103 dst=139.99.209.235 sport=38052 dport=7701
       src=10.10.10.100 dst=10.10.10.1 sport=7701 dport=38052 [ASSURED]
```
Container log for the Hetzner requests: `missing bearer token from 10.10.10.1:54712: /api/v1/agents` (14:35:19) — source seen by the app is 10.10.10.1, and 10.10.10.1 ∈ 10.10.10.0/24 (allowed-cidr entry 2).

Inheriting set closed by the rules themselves: 80, 443, 7701 (vmbr0), vmbr1-dst-139.99.209.235:7701 — the four DNATs that land on 10.10.10.100:7701. Non-inheriting: 7703 (DNAT to :7703, no MASQUERADE match, no listener), tailscale0 9223, tailscale0 9130:9140 (DNAT to bare 10.10.10.100, port preserved — no 7701 match); 10.10.10.0/24→vmbr0 MASQUERADE is outbound-only.

## Findings

None blocking. Non-blocking notes (line/citation drift only; all four rows hold as measured):

- N1 `server_token.go` log call-site cited as 214/221; at HEAD the `r.RemoteAddr` lines are 221/223/228. `clientIP` cited 716-734 → function 718-734 (comment 716-717). `isReservedPath` cited ui.go:17-24 → 14-22. No claim changes.
- N2 `relay_identity.go:19-27` is the policy doc comment (flag omitted → allow-all), not the implementing check; the substantive claim is separately measured (startup log `policy=allow-all entries=[]`, no `--relay-allowlist` in Cmd).
- N3 live counters moved between dossier and re-measure (7701 3,358,148 → 3,363,194; POSTROUTING 4,257,516 → 4,262,931) — expected; sizes matched exactly (41,474 / 150 / 300 / 445 B; /logreport/ 502; 7703 000 @ 0.255 s).

## Verdict

PASS — §1, §2, §4, §5 all re-measured from falke-ovh, CT100, Hetzner and the repo at HEAD; no over-claim or unverifiable row. P33-02 TLS design may consume the dossier.
