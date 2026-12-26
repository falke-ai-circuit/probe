# P33-03R — RE-GATE of P33-02 TLS design (rework r1, 79e368d)

```
unit: P33-03R
workflow: wf_probe1
milestone: P33 — TLS
owner: reviewer=RE-GATE-TLS-DESIGN
reviewed_by: reviewer
verdict: FIX-FIRST
verdict_sha_of_head: 79e368d
under_review: /opt/data/tmp/probe123/P33/P33_02.md (55161 B, 512 lines, sha256 eb687f85769dd52fe9fbd3b35099d49d59af29cb18ba630e2d0e5cd6bcae4089 = .workflow/architect/P33-02_TLS_DESIGN.md at 79e368d; design commit 178+/80-)
prior_gate: /opt/data/tmp/probe123/P33/P33_03.md (FIX-FIRST at 969f3fd, F1-F5)
graded_facts: /opt/data/tmp/probe123/P33/P33-01R_REVIEW.md (c406af2)
```

All line numbers below are lines of P33_02.md at 79e368d. Code citations re-checked at c406af2 (the
design's design_sha); new citations added by the rework verified there, not taken on trust.

## A. Prior gate F1-F5 — closed or not

| gate finding | reworked text (cited) | closed? |
|---|---|---|
| **F1** require + explicit `--ca-dir` + no leaf: refusal set, `/tmp` own refusal, consistency | §2 D-2 line 110: resolution `(1)` pair → `(2)` explicit `--ca-dir` → issue under `--tls-dir` → `(3)` else refuse; causes (a)-(e) enumerated `(a) no pair AND --ca-dir not explicit … (c) temporary path … (e) leaf exists but unreadable`; line 125-127 "/tmp/* --ca-dir … is ITSELF a refusal … (cause c)"; A2b line 165 runs (a) with `unset PROBE_CA_DIR` no `--ca-dir` → 1 `no certificate`, then `--ca-dir /tmp/x` → 1 `is a temporary path`; A3b line 229 with `--ca-dir $RUN/ca` starts + logs fingerprint | **NO — one contradictory sentence left; see F1** |
| **F2** precedence stated twice in opposite orders | §4 table lines 250-251 (`ca_pem` "**1st** … even if `cert` is also set", `cert` "**2nd**"); line 253 "**Precedence, stated once:** `ca_pem` → `cert` → the P19-01 rule"; lines 255-257 "the builder path obeys the same order by construction: it emits `ca_pem` and NEVER emits `cert`", echoed in §8 line 443 and A4c line 299 (nonexistent `cert` path + valid `ca_pem` connects) | **yes** |
| **F3** 172.16.0.0/12 retained; MASQUERADE step unpinned | §5.2 lines 342-344 "the target allowlist is `100.64.0.0/10` … plus the localhost ranges … and nothing else"; lines 346-349 drop table, both entries with reasons, "Retention is NOT made conditional on A5b"; line 335 "at **T4** and only T4"; §6 T4 change column line 385 lists the `-A POSTROUTING … --dport 7701 -j MASQUERADE` deletion as "the ONE step that deletes it"; §7 D-6 line 423; §8 line 447. No other T-step names it (grep: MASQUERADE appears at lines 30, 312, 328, 332, 335, 337-338, 385, 392, 423, 447, 459, 489 — no T1/T3 mention) | **text addressed — but the allowlist edit itself has no step; see F2** |
| **F4** useTLS gate missing; `--tls-addr` w/o `--tls-transition` undefined | §8 lines 433-434 bold rows name `cmd/probe/serve.go:204` and `cmd/probe-server/main.go:217` with `useTLS := posture == "require" \|\| (*certFile != "" && *keyFile != "")` and "the resolved pair fed into the TLS constructor"; §2 listener table lines 131-137 defines all five combinations incl. `require/absent/absent` (one TLS listener on `--addr`), `require/X/absent` (`--addr` NOT opened), `require/X/true` (transition), `require/absent/true` (boot error), `off/any/any` (boot error); A2e line 168 runs `require` + `--ca-dir` + no cert flags, expects `ss` 1, `Protocol: TLSv1.3` 1, `http` 000; A6d line 408 asserts the three boot errors | **yes** |
| **F5** SAN IP vs DNS unspecified; A3a grep too weak | §3 table lines 198-201 (`net.ParseIP(v) != nil` → `x509.Certificate.IPAddresses`; else `DNSNames`), line 203 neither → boot error; line 204-206 default SAN rule; A3a line 228 asserts `VerifyHostname("139.99.209.235") == nil`, `grep -c 'DNS:139.99.209.235'` → 0, `grep -c 'IP Address:139.99.209.235'` → 1 | **yes** |

Score: F2, F4, F5 closed by the text; F1 closed in §2 D-2 and §3 but re-opened by one §2 sentence; F3's
prose closed but the change it demands is not scheduled.

## B. Findings (blocking)

**F1 — §2 line 155-157 still says the live container would REFUSE under `require` for cause (a); the
reworked rule says it STARTS and issues.**
Line 155-157: "The live container runs without cert flags (P33-03 measured the full argv: no
`--cert-file`, `--ca-dir /data/runtime/ca` present) so it would refuse under `require` only for cause
(a)". Cause (a) (line 110) is "no pair AND `--ca-dir` not explicit (flag absent and `PROBE_CA_DIR`
empty)" — the live Cmd passes `--ca-dir /data/runtime/ca` explicitly, so resolution step (2) applies and
the server starts and issues. §9.1 line 458 says the opposite of line 156: "So §2 cause (a) does not
fire at T1"; §3 line 218 also says "this refusal does not fire at T1". Two sections of the rework answer
the same question both ways. Change line 155-157 to: under `require` the live container would START
(step 2, explicit `--ca-dir`) and issue a leaf — the operator act is T1, not a refusal.

**F2 — the `--allowed-cidr` edit (§5.2 lines 342-344, §7 D-6, §8 line 440, A5c line 368) has no step and
no owner in §6.**
§6 T1-T5 (lines 379-386) never changes `--allowed-cidr`. T4's change column edits the compose Cmd but
lists only: remove `--tls-transition`, drop the `7701:7701` publish, healthcheck over TLS — plus the
host DNAT/MASQUERADE deletions. The live compose Cmd (quoted §9.1 line 455) is
`--allowed-cidr 100.64.0.0/10,10.10.10.0/24,172.16.0.0/12`, and the default at serve.go:41 is the same
(verified at c406af2). An operator executing T4 from the table leaves 10.10.10.0/24 and 172.16.0.0/12 in
place: after the MASQUERADE deletion the host's 10.10.10.1 is still admitted, so the guard stays
vacuous and A5c fails. Also `cmd/probe/serve.go:41` (the default) is in §8 but no T-step owns the flag.
Fix: add `--allowed-cidr 100.64.0.0/10` to T4's change column with an owner, and add A5c to T4's gate.

**F3 — A5c cannot pass at the state it is measured in (T5), and its tailnet leg has no address or
command.**
A5c line 368 host leg: `ssh root@10.10.10.1 'curl … http://10.10.10.100:7743/api/v1/health …'` → `403`.
After T1/T4 port 7743 is the TLS listener (T4 change line 385: "`--tls-addr` may stay: TLS on 7743";
T4's own healthcheck uses `https://localhost:7743`); a plain `http://` request to a Go TLS listener
answers 400/000, never 403. Third leg: "from the tailnet operator: same URL over the tailnet address →
`200`" — no address, no command, and no tailscale0 DNAT exists for 443 or 7743 (the tailscale0 rules are
9223 and 9130:9140 only, §0 line 29), so which address a tailnet operator should dial is unstated. This
also falsifies §10 R3 ("every A* row is a runnable command"). Fix: host leg `https://…:7743` with
`--cacert`; name the tailnet address + command for the third leg.

**F4 — §2 cause (e) and §3 rotation give opposite rules for an unreadable leaf.**
§2 D-2 line 110 cause (e): "a leaf exists but is unreadable or not a certificate" → **refusal** (error
string line 122 `leaf <path> unreadable or not a certificate`). §3 leaf row line 190: "at startup: leaf
missing, **unreadable**, or `NotAfter - 30d < now`, or its issuer serial ≠ current CA serial → **re-issue**
from the CA, atomic write". A coder cannot implement both. Fix: pick one (state the precedence, e.g.
unreadable file → re-issue fails → then cause (d)/(e)), and remove the losing wording.

## C. The two original gate questions, answered on the reworked text

**(a) Can a downgrade to plaintext still be reached via 80/443 (or tailscale ingress)?**
No path survives T5, and the path that exists during the cut is named and scheduled. Under `require`
the listener gate (§8 lines 433-434) makes the TLS listener the only one unless `--tls-transition` is
set (table lines 131-137); `--tls-addr` never binds plaintext (line 139); the validator is a boot
refusal before any bind (§2 D-2, §8 line 435). 443 is rewritten to the TLS port at T1, 80 and 7703
deleted at T3 (gates: `%{http_code}` 000 from Hetzner), 7701 + the SNAT at T4 (`ss -ltn` 0 on :7701).
Tailscale0 9223 / 9130:9140 do not reach this listener (§9.3, P33-01 §1) — not a bypass. The window
T1→T3 still exposes plaintext on 80→7701 and 7703→(nothing), and on 7701 until T4: the design states
this in the ordering paragraph (lines 395-399) but note that until T3 an attacker keeps plaintext 80
access even after agents move to wss — acceptable only because T3 follows T1 immediately; the design
should say so in the T1 gate (non-blocking, N1). No new plaintext route is created by the rework.
The guard side is not answerable until F2 lands (10.10.10.0/24 stays allowed if nobody edits the Cmd).

**(b) Is a pin still meaningful when the CA is served by the host it authenticates?**
Yes, as a build-time trust root, and the rework states it. `ca_pem` is placed by `generateConfigB64` in
`configB64` at build time (§4 lines 250, 273-277) and never fetched over the connection it
authenticates; builder FAILS if a `wss://` build has no CA (D-4b). Precedence is one order
(`ca_pem` → `cert` → P19-01, line 253), and a config with both resolves `ca_pem` (A4c). No skip-verify
arm exists in `TLSConfigForPEM` (§4 lines 265-271); `PROBE_TLS_SKIP_VERIFY` remains only in the legacy
`cert` path (§9.6) and the builder cannot emit such a config (D-4b). A CA/serial/SAN mismatch is a
`policy` verdict, no failover hop (§4 lines 279-286, A4d). Rotation: single CA only, no dual pool
(lines 288-291); agents fail closed and are rebuilt. So the pin is meaningful — the trust anchor is
embedded out-of-band, the wire only carries the leaf; the one inherent limit (the host holds the CA
key) is stated (line 189) and is not a TOFU weakness.

## D. Cross-check against graded facts (P33-01R, c406af2) and runnable rows

- New citations introduced by the rework, verified at c406af2: server.go:705-712 (comment + `127.0.0.0/8`
  and `::1/128` loop), :929-941 (mTLS `RequireAndVerifyClientCert` + `ClientCAs`), :955-956
  `ensureServerIdentity`, :946-953 middleware order, settings_api.go:60-69 (`tlsStateFor`), :92-100 (TLS
  struct), :137-143 (state assembly), probe-client/main.go:147-149 (`cert`, `clientCert`, `clientKey`),
  connect.go:189-199 (`agent.Config` literal, `CertPath` at :195), serve.go:41 (`allowed-cidr` default
  string). All match.
- No deviation from P33-01R facts except the F1 sentence (line 156 says no `--cert-file` and
  `--ca-dir /data/runtime/ca` present — correct — and then draws the wrong consequence).
- §10 change table rows R1-R5: R1/R2/R4/R5 are supportable from the text; **R3 ("every A* row is a
  runnable command or a named test with a quoted expected output — met") is not**: A5c's tailnet leg
  has no command/address and its host leg uses the wrong scheme at T5 (F3). A3d (line 231) and A5c's
  first two legs now carry commands — that part of the prior finding is fixed.
- A2e/A3a/A3b use `$RUN`/`$CA` without defining them in the row; a coder can infer the scratch dir, but
  the row should name it (N2).

## E. Notes (non-blocking)

- N1 §6 ordering paragraph (lines 395-399): state the T1→T3 exposure explicitly (80 is plaintext to 7701
  for the whole interval; it is not only "after T1").
- N2 A2e/A3a/A3b reference `$RUN`/`$CA` without defining them.
- N3 A1(ii) says "the T1 gate row above" — the T1 gate is in §6, not above (§1).
- N4 §2 cause (c): when a cert/key pair IS given and `--ca-dir /tmp/x` is also passed, the text does not
  say whether (c) fires; state "cause (c) is evaluated for the CA only when the CA is the source".
- N5 §3 line 218 note "(The live CT100 Cmd passes --ca-dir /data/runtime/ca — measured by P33-03 — so
  this refusal does not fire at T1.)" is the sentence §2 line 156 contradicts.

## Verdict

FIX-FIRST. F2, F4, F5 are closed and both gate questions are answered by the reworked text; F1 is
re-opened by one sentence in §2 (line 156), the allowlist change F3 demanded is still unscheduled in
§6 (F2), A5c is not runnable as written at T5 (F3), and a new contradiction exists between §2 cause (e)
and §3 on an unreadable leaf (F4). Re-gate after these four edits; no coder unit arms before owner
ratification.

P33-03R FIX-FIRST — /opt/data/tmp/probe123/P33/P33_03R.md · verdict FIX-FIRST · sha 79e368d · open: F1 §2 line 156 refusal sentence, F2 --allowed-cidr has no T-step, F3 A5c scheme/tailnet leg, F4 cause (e) vs §3 unreadable leaf
