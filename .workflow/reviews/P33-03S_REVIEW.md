# P33-03S — RE-GATE of P33-02 TLS design (rework r2, 6fce53c)

```
unit: P33-03S
workflow: wf_probe1
milestone: P33 — TLS
owner: reviewer=RE-GATE-TLS-DESIGN-R2
reviewed_by: reviewer
verdict: FIX-FIRST
verdict_sha_of_head: 6fce53c
under_review: /opt/data/tmp/probe123/P33/P33_02.md (65025 B, 548 lines, sha256 e62f0b337dbc3a1e68359c0e40c366cb9f57f6c9085d63f7935e11f1342c0e48 = .workflow/architect/P33-02_TLS_DESIGN.md at 6fce53c; design commit 58+/22-)
prior_gate: /opt/data/tmp/probe123/P33/P33_03R.md (FIX-FIRST at 79e368d, F1-F4)
graded_facts: /opt/data/tmp/probe123/P33/P33-01R_REVIEW.md (c406af2)
```

Line numbers are P33_02.md at 6fce53c. Code citations unchanged from the prior gate were re-checked then;
the r2 edit adds no new code citation except the `$RUN` scratch path (A0) and the T1 `serve.go:41` default
schedule (verified at c406af2, value `100.64.0.0/10,10.10.10.0/24,172.16.0.0/12`).

## A. Prior gate F1-F4 — closed or not

| gate finding | reworked text (cited) | closed? |
|---|---|---|
| **F1** §2 said the live container would REFUSE under require for cause (a) | §2 lines 155-159 rewritten: "the live container runs without cert flags and PASSES `--ca-dir /data/runtime/ca` … so under `require` it would take resolution step **(2)** — the CA loads and a leaf is issued under `--tls-dir` — and it would START, not refuse. No refusal cause fires at the live config." grep `would refuse` → 0 hits. Agrees with §3 D-3b (line 220) and §9.1 (line 465) | **yes** |
| **F2** `--allowed-cidr` had no T-step/owner | §6 T4 change column line 390: "**change `--allowed-cidr 100.64.0.0/10,10.10.10.0/24,172.16.0.0/12` → `--allowed-cidr 100.64.0.0/10`** (§5.2, §7 D-6)", owner "operator (host + compose, incl. the `--allowed-cidr` value)", T4 gate adds "**A5c** (host `403`, public `403`, tailnet `200`)" + `docker inspect … {{json .Config.Cmd}} \| grep -c '100.64.0.0/10'` → 1 and `grep -c '10.10.10.0/24\|172.16.0.0/12'` → 0. §6 T1 change column line 387: "code default: `cmd/probe/serve.go:41` `--allowed-cidr` default becomes `100.64.0.0/10` (inert while the live Cmd passes the explicit old string)", owner "coder (… `serve.go:41` default)". §5.2 line 347-349 "Scheduled and owned (P33-03R F2)". After T4 no step admits 10.10.10.0/24 or 172.16.0.0/12; before T4 the old Cmd value is deliberately unchanged and T4's gate proves the new one | **yes** |
| **F3** A5c not runnable (http to TLS port; tailnet leg no address/command) | A5c line 373: all three legs https + `--cacert`; host leg `https://10.10.10.100:7743/...`; public leg `https://139.99.209.235/...`; tailnet leg names `ssh root@10.10.10.1 'tailscale ip -4'` → `<TSIP>`, then `curl … https://<TSIP>:7743/api/v1/health --cacert ca.crt` → `200` | **NO — scheme fixed, but two legs still cannot return the asserted codes; see F1** |
| **F4** §2 cause (e) vs §3 on unreadable leaf | §2 line 110 cause (e) deleted, folded into (d): "an existing leaf that is unreadable / not a certificate and whose RE-ISSUE failed. **A bad leaf is never its own refusal** …"; line 122 error string now `leaf <path> unusable and re-issue failed`; §3 line 192 "**re-issue from the CA** (the ONLY recovery; never refuse on the old leaf) … there is no separate \"unreadable leaf\" refusal"; §7 D-2 line 426 "causes (a)-(d)". grep `unreadable` → only inside re-issue / cause (d) contexts | **yes** |

F1, F2, F4 closed by the text. F3's scheme fix landed but the row is still not executable — see below.

## B. Finding (blocking)

**F1 — A5c's host and tailnet legs fail TLS hostname verification, and the tailnet leg has no inbound
path; the row asserts 403 and 200 it cannot produce.**
The leaf's SANs are exactly what `--tls-host` names: §3 lines 198-209 (IP-parsing values →
`IPAddresses`, "a SAN mismatch is a refusal, not a warning"), and the only `--tls-host` in the whole
cutover is T1 line 387 `--tls-host 139.99.209.235`. A5c line 373 then dials two other IPs over HTTPS
with `--cacert`:

1. host leg `https://10.10.10.100:7743/...` — cert carries `IP Address:139.99.209.235` only, so the
   host's curl aborts with `x509`/hostname mismatch (`%{http_code}` → 000), never 403;
2. tailnet leg `https://<TSIP>:7743/...` — same mismatch, and independently the path does not exist:
   the tailnet DNAT rules on falke-ovh are 9223 and 9130:9140 only (§0 line 29, P33-01 §1 D5/D6), so a
   packet to `<TSIP>:7743` terminates on falke-ovh, where nothing listens on 7743 (the container's
   published port is at 10.10.10.100:7743 inside CT100). The r2 parenthetical — "there is no tailscale0
   DNAT for 443/7743 … so the tailnet leg dials the host's OWN tailnet address on the published 7743
   port" — draws the opposite conclusion from the measured topology: no DNAT means no reach, not a
   direct dial.

This contradicts the design's own SAN rule and P33-01R's measured DNAT table. Fix (one of):
- add both addresses to the leaf SANs — `--tls-host 139.99.209.235,10.10.10.100` at T1 and the tailnet
  address at T4 (or emit the tailnet IP with `tailscale ip -4` into the T4 Cmd) — and make A5c assert
  the SAN list; or
- keep the leaf as-is and have A5c dial by the certified name (`curl --resolve
  139.99.209.235:7743:<dial-ip>` is NOT valid for an IP SAN — use `--connect-to` or a hostname SAN);
  and add a tailscale0 DNAT rule for 7743 (a host change, with an owner) before asserting the 200, or
  move the tailnet leg to a path that exists (the tailnet 200 leg has never been measured).
State the tailnet leg as UNMEASURED (§9) until the DNAT rule or the SAN exists.

## C. The two original gate questions, answered on this text

**(a) Can a downgrade to plaintext still be reached via 80/443 (or tailscale ingress)?**
No path survives T5. Under `require` the listener gate (§8 lines 441-442) makes the TLS listener the
only one unless `--tls-transition` is set; the table (lines 131-137) covers all combinations, `--tls-addr`
never binds plaintext, and the validator refuses before any bind. 443 is rewritten to the TLS port at T1,
80 and 7703 deleted at T3, 7701 + the dport-7701 MASQUERADE + the two vacuous CIDRs at T4 (change column
line 390, gate proves Cmd carries `100.64.0.0/10` and neither `10.10.10.0/24` nor `172.16.0.0/12`).
The T1→T3 window (80 plaintext to 7701) and T1→T4 (7701 plaintext) are now named explicitly (lines
400-406). tailscale0 ingress (9223, 9130:9140) does not reach this listener (§9.3) — not a probe
plaintext bypass. So: downgrade closed after T4, window named and scheduled; the guard side closes only
when the T4 Cmd edit lands (the gate now checks it).

**(b) Is a pin still meaningful when the CA is served by the host it authenticates?**
Yes. `ca_pem` is embedded at build time (`generateConfigB64`, §4 lines 252, 275-277), the builder fails a
`wss://` build without a CA, precedence is one order `ca_pem` → `cert` → P19-01 (line 255), no
skip-verify arm exists in `TLSConfigForPEM` (lines 267-273), `PROBE_TLS_SKIP_VERIFY` stays only in the
legacy path (§9.6), and a CA/SAN mismatch is a policy verdict with no failover hop (lines 281-288, A4d).
Single CA, no dual pool in the rotation window (lines 290-293). The inherent limit (host holds the CA
key) is stated (line 191). The trust anchor is out-of-band, the wire carries only the leaf.

## D. Cross-check against graded facts and §10

- No new deviation from P33-01R except the A5c tailnet parenthetical above (it re-reads the absence of a
  tailscale0 DNAT as a direct-dial, contradicting §0 line 29).
- §10 r2 table (lines 521-547): the quoted changes match the text at 6fce53c; R1/R2/R4/R5 hold.
  **R3 ("no surviving contradiction / A5c runnable") does not hold** — A5c's two legs fail on the SAN
  and the path, which the r2 table did not check.
- §9 open items still name the unmeasured return-route (A5b at T4); the tailnet 200 leg is not listed
  there and should be (part of F1's fix).

## E. Notes (non-blocking)

- N1 A0 defines `RUN=$(mktemp -d /opt/data/profiles/architect/cache/scratch/p33run.XXXX)` — correct that it
  is not under /tmp (cause (c)); A2e/A3b rows still say `$RUN/ca` and now resolve via A0.
- N2 T4 gate `docker inspect --format '{{json .Config.Cmd}}' … | grep -c '10.10.10.0/24\|172.16.0.0/12'`
  counts lines, not occurrences: with the array on one line a `0` is correct; note it must not be reused
  for a per-element count.
- N3 A5c's public leg runs from Hetzner and expects 403 — that is the IP-filter rejection at the
  intercepting layer; unchanged from r1.
- N4 the `--allowed-cidr` default change at T1 (coder) precedes the live Cmd change at T4 — deliberate
  and stated; ensure the T1 gate still passes with the default changed while the Cmd is explicit.

## Verdict

FIX-FIRST. F1, F2, F4 are closed; F3's scheme and tailnet-address parts landed but A5c still cannot be
executed as written — the leaf SAN covers only 139.99.209.235 and the tailnet path to 7743 does not
exist. Fix the SAN/path (or move the tailnet leg to §9 as unmeasured) and re-gate; no coder unit arms
before owner ratification.

P33-03S FIX-FIRST — /opt/data/tmp/probe123/P33/P33_03S.md · verdict FIX-FIRST · sha 6fce53c · open: A5c host/tailnet legs fail SAN verification (leaf SAN = 139.99.209.235 only) and no tailscale0 path to 7743
