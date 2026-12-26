# P33-03T — RE-GATE of P33-02 TLS design (rework r3, 504871a)

```
unit: P33-03T
workflow: wf_probe1
milestone: P33 — TLS
owner: reviewer=RE-GATE-TLS-DESIGN-R3
reviewed_by: reviewer
verdict: PASS
verdict_sha_of_head: 504871a
under_review: /opt/data/tmp/probe123/P33/P33_02.md (72482 B, 599 lines, sha256 01589228b6c39967cb440daf89c89b12917e10aa66a8af7cf3ade975e03d748d = .workflow/architect/P33-02_TLS_DESIGN.md at 504871a; r3 diff 66+/15-)
prior_gate: /opt/data/tmp/probe123/P33/P33_03S.md (FIX-FIRST at 650b2af, F1)
```

Line numbers are P33_02.md at 504871a. Value read from the text, not the commit message:
`git diff 650b2af 504871a -- .workflow/architect/P33-02_TLS_DESIGN.md`.

## 1. A5c assertions producible by the written command — HOLDS

A5c (line 379) now asserts two legs only; a tailnet 200 leg is explicitly withdrawn ("**A tailnet 200
leg is NOT asserted here**", pointing at A5e). Host leg:

`ssh root@10.10.10.1 'curl -s -o /dev/null -w "%{http_code}" https://139.99.209.235:7743/api/v1/health --connect-to 139.99.209.235:7743:10.10.10.100:7743 --cacert /tmp/ca.crt'` → 403

- `--connect-to` semantics with an IP SAN, measured locally (curl 8.14.1, self-signed leaf
  `IP Address:127.0.0.1`, server on 127.0.0.2:18443): plain `https://127.0.0.2:18443/ --cacert c.pem`
  → `000`; `https://127.0.0.1:18443/ --connect-to 127.0.0.1:18443:127.0.0.2:18443 --cacert c.pem`
  → `200`. The URL host/cert name stays the certified IP, only the socket moves — the row's premise
  holds.
- The host running that leg (10.10.10.1, reachable with `~/.ssh/hostinger_key`) is Debian 13 trixie
  with `curl 8.14.1` (supports `--connect-to`, added 7.49) — measured on the host. So the command is
  executable where A5c says to run it.
- Public leg `https://139.99.209.235/api/v1/health --cacert /tmp/ca.crt` → 403: URL host = SAN,
  no socket rewrite needed. Farmed at 443→7743 (T1 DNAT), source public IP.
- Tailnet 200 assertion: gone (`grep 'tailnet 200'` → header line 14, A5c's disclaimer, §9.3 3a,
  §10 table only — no acceptance row asserts a tailnet code).

## 2. SAN rule / `--tls-host` / A5c legs / §9.3 agree — HOLDS

| place | value |
|---|---|
| §3 lines 209-215 | leaf carries **one** identity `139.99.209.235`; any other operator leg either adds an address to `--tls-host` or uses `curl --connect-to …` — "never a bare HTTPS request to an uncertified IP" |
| §6 T1 line 394 | `--tls-host 139.99.209.235` — the only `--tls-host` in any T-step (`sed -n 394p` extract: `tls-host 139.99.209.235`) |
| §6 T4 line 397 | no `--tls-host`; gate reads "**A5c** (host `403`, public `403` — the two legs that exist at T4) and A5e" |
| A5c line 379 | both legs dial the certified name (`--connect-to` on the host leg; plain certified URL public) |
| §9.3 item 3a lines 483-497 | "**No tailnet DNAT means no tailnet reach**"; tailnet leg UNMEASURED; the two owned changes (host DNAT rule, or `<TSIP>` in `--tls-host`) are named with owner and neither is scheduled |
| §5.2 lines 349-355 | `100.64.0.0/10` has no live client while the tailnet path is absent; proven by A5e, not by a live request |
| §1 item 5 / §0 item 4 | same reading (tailnet ingress not this listener; tailnet operators only "if a tailnet path … is ever opened — none exists today") |

The reversed reading is gone: `grep -n "no tailscale0 DNAT"` finds only the §9.3 "was wrong (struck in
rework r3)" note and the §10 r3 rows (lines 488, 580, 587, 595); the old parenthetical ("dials the
host's OWN tailnet address") appears nowhere in §1/§3/§5.2/A5c.

## 3. A5e — HOLDS

A5e line 381: `go test ./internal/server -run 'TestP33_05_AllowlistTailnetOnly' -count=1` → `ok`
(3 sub-cases: `100.64.0.7` 200, `10.10.10.1` 403, `172.17.0.1` 403), run "with `--allowed-cidr
100.64.0.0/10`".

- in-set: `100.64.0.7` is inside `100.64.0.0/10` → admitted (200);
- off-set: `10.10.10.1` (inside the dropped `10.10.10.0/24`) → 403, `172.17.0.1` (inside the dropped
  `172.16.0.0/12`) → 403;
- the three codes together prove the entry admits in-set and refuses off-set, and that both vacuous
  entries are gone; the cell is the stated substitute for the withdrawn live tailnet leg (§9.3 item
  3a, A5c, T4 gate all point at it).
- code confirms the mechanism the cell assumes: `internal/server/server.go:680-716` `SetAllowedCIDR`
  adds localhost `127.0.0.0/8` + `::1/128` only (no 172.16.0.0/12 comment at :703-704), so a request
  from 10.10.10.1 / 172.17.0.1 is refused. `TestP33_05_*` does not exist yet — it is a coder-unit
  acceptance row, as A5a/A5d are.

## 4. No regression on the earlier closed items — HOLDS

- P33-03R F1 (`would refuse` at the live config): `grep -c "would refuse"` → 0.
- P33-03R F2 (`--allowed-cidr` scheduled): §5.2 lines 352-355 and §6 T4 line 397 unchanged in
  substance — T4 Cmd change + owner operator, T1 `serve.go:41` default + owner coder, T4 gate greps
  the Cmd value.
- P33-03R F4 (cause (e) vs re-issue): `unreadable leaf` only in re-issue / cause (d) contexts (§3
  line 192, §10 history row 550).
- P33-03S F1 (A5c host+tailnet legs fail SAN; no tailscale0 path): both halves fixed as option (ii) —
  host leg now dials the certified IP through `--connect-to`, tailnet 200 leg withdrawn to §9.3 3a as
  UNMEASURED, no acceptance row asserts it.
- r3 diff is confined to: header, §0 item 5, §3 SAN paragraph, §5.2 allowlist paragraph, A5c, new
  A5e, T4 gate cell, §9.3 3a, §10 r2 row note + r3 table. No T-step change, no new flag, no SAN
  change.

## Notes (non-blocking)

- N1 The `--connect-to` host leg needs curl ≥ 7.49 on 10.10.10.1; measured 8.14.1 there. If the host
  OS is ever replaced, re-check (a pre-7.49 curl errors `option --connect-to: is unknown`).
- N2 §9.3 3a prints the future tailnet command as `curl https://139.99.209.235:7743/... --connect-to
  139.99.209.235:7743:<TSIP>:7743` — correct only once change (a) (the tailscale0 DNAT rule) exists;
  the text says so ("also requires (a) for reach").
- N3 A5e's `10.10.10.1` 403 sub-case overlaps the host-leg assertion in A5c but in a different
  layer (unit allowlist vs live TLS); both are worth keeping.
- N4 A5c's host leg `--cacert /tmp/ca.crt` is the copy written by the preceding `pct exec 100 -- cat`
  on the host that runs the ssh — same convention as r1/r2 (A0 local-pipe), unchanged.

## Verdict

PASS. Items 1-4 hold on the text at 504871a: A5c asserts only what its two commands produce (the
`--connect-to` IP-SAN semantics measured locally and the host's curl version measured on 10.10.10.1);
SAN, `--tls-host`, A5c and §9.3 say one thing; A5e proves the `100.64.0.0/10` entry in-set/off-set;
the r1/r2 closures survive the r3 edit. Gate clause: no coder unit arms before the owner ratifies.

P33-03T PASS — /opt/data/tmp/probe123/P33/P33_03T.md · verdict PASS · sha 504871a · open: no tailnet inbound path to 7743 (tailnet 200 leg UNMEASURED, §9.3 item 3a)
