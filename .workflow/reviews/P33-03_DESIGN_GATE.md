# P33-03 — ADVERSARIAL DESIGN GATE of P33-02 (TLS DESIGN)

```
unit: P33-03
workflow: wf_probe1
milestone: P33 — TLS
owner: reviewer=DESIGN-GATE-TLS
reviewed_by: reviewer
verdict: FIX-FIRST
verdict_sha_of_head: 969f3fd
under_review: /opt/data/tmp/probe123/P33/P33_02.md (38170 B, sha256 7991e29fa6d27c7cee3bce793ffa9fc27c498074d6189395b06bc8d5ed82c906 = .workflow/architect/P33-02_TLS_DESIGN.md at 969f3fd)
repo_head: 969f3fd (no commit after the design; all file:line citations checked at this sha)
graded_facts: /opt/data/tmp/probe123/P33/P33-01R_REVIEW.md (c406af2)
```

Design-only gate: no code exists for this design, so seats are answered by citation at HEAD plus the
measured live argv (CT100) where the design leaves a fact open.

## Seat 1 — DOWNGRADE (posture off|require; plaintext paths)

- Plaintext paths at HEAD are topology, not code: four DNATs land on `10.10.10.100:7701`
  (vmbr0 80/443/7701, vmbr1 dst 139.99.209.235) and one on `:7703` (no listener) — P33-01R §1, matches
  design §0.
- The plaintext/TLS choice is ONE expression: `useTLS := *certFile != "" && *keyFile != ""`
  (cmd/probe/serve.go:204, cmd/probe-server/main.go:217) selecting `NewServerWithTLSRateLimit` (:215 /
  :228) vs `NewServerWithRateLimit` (:217 / :230). `Start` (server.go:809) vs `StartTLS` (:895) is the
  only fork; `StartTLS` ends in `ListenAndServeTLS` (:979), `Start` in `ListenAndServe` (:888).
- The design's validator (design §2 D-2, §8 `ValidateTLSPosture` beside `ValidateTokenTTL`,
  server.go:661-672) is a boot refusal — it is enforced before any listener binds. The **listener**
  enforcement only exists if the `useTLS` line above is changed; the design never says so (finding F4).
  Under `require` the leaf comes from `--tls-dir` (design §3), i.e. NEITHER `--cert-file` nor `--key-file`
  is set, so today's expression evaluates false and a coder who adds only the validator + leaf issuance
  still starts plaintext.
- Half a flag pair (`--cert-file` only) is silent plaintext today — confirmed at serve.go:204 /
  main.go:217 (nothing validates the pair). A1/A2a cover it under `require`.
- `/health` and `/ws`: `/ws`, `/ws/` bypass `ipFilterMiddleware` unconditionally (server.go:761-763,
  code confirmed) — the design names it (§5 scope, §5.2 line 307-312) and does not open any other
  plaintext route. `/health`, `/api/v1/health`, `/`, `/openapi.json` stay tokenless over TLS (design §9.5).
- Topology: the tailnet DNATs (tailscale0 9223→10.10.10.100:9223; 9130:9140→bare 10.10.10.100) do not
  reach the probe listener (`--addr 0.0.0.0:7701` measured live on CT100) and are declared out of scope
  (§9.3) — agreed, they are not a probe-plaintext bypass. The 7703 DNAT is dangling (P33-01R §1).
- Transition window: T1 deliberately leaves `ws://…:7701` answering while 443 is TLS; the design gates
  T4 on a counted `[ws] plaintext upgrade` log line (§6 A6a). Stated, not silent.

## Seat 2 — PIN MEANING (ca_pem vs a CA served by the same host)

- The CA is minted locally by `CAManager` (enrollment.go:186-191, :251-273) and only its public cert
  is exported (`CACertPEM()` enrollment.go:193-198). `ca_pem` would be set at BUILD time inside
  `configB64` (`generateConfigB64`, builder.go:380-407 — confirmed today emits no TLS field at all),
  not fetched over the connection it authenticates. A CA pin delivered out-of-band is a meaningful pin:
  the leaf is signed by that CA (design §3) and the client trusts only that CA (TLSConfigFor pattern,
  websocket.go:55-69: `certPool.AppendCertsFromPEM` → `RootCAs`, MinVersion TLS13 line 57).
- Distribution honesty check: the builder runs on the same server that presents the leaf — so the CA
  travels from the same trust root, but embedded in the binary at build time, not over the wire. That is
  how a self-signed deployment pins; it is not TOFU. The design says so (§4 D-4).
- CA rotation: single CA only, no pool (§4 lines 249-252), rotation invalidates every embedded `ca_pem`
  and agents fail closed (x509 errors at handshake), rebuilt/re-enrolled. Stated. No rollover window.
- TOFU / skip-verify reachable? `TLSConfigForPEM` is specified with "no skip-verify arm at all" (§4).
  But the resolution order is `ca_pem → cert → existing P19-01`, and the existing path still honours
  `PROBE_TLS_SKIP_VERIFY=true` (`skipVerify` var websocket.go:33, opt-out branch :71-75, Dial :99-104;
  Dial hard-fails without CA only when the opt-out is unset :76). So skip-verify stays reachable for a
  config that has neither `ca_pem` nor `cert` — acceptable for hand-run clients, and D-4b keeps the
  embedded wss build from ever producing that config. Design §9.6 states it.
- Defect: which CA source wins when both are present is stated two contradictory ways (finding F2).

## Seat 3 — THE GUARD (XFF trust, MASQUERADE, vacuous CIDR row, remaining doorways)

- XFF: `clientIP` reads the first `X-Forwarded-For` entry before `r.RemoteAddr` (server.go:718-727) and
  `ipFilterMiddleware` calls it at :769; `isIPAllowed` :738-753. D-5 removes the header read unless the
  peer is inside `--trusted-proxy-cidr` (default empty), with a logged `ignoring X-Forwarded-For` line.
  That closes the measured 403/200 flip (P33-01R §3: 8.8.8.8 → 403, 10.10.10.5 → 200, none → 200).
- SNAT: the host's `-d 10.10.10.100 --dport 7701 MASQUERADE` rule makes every external request arrive as
  10.10.10.1 (P33-01R §4, conntrack proof), and 10.10.10.0/24 is entry 2 of the live `--allowed-cidr`
  (measured Cmd: `100.64.0.0/10,10.10.10.0/24,172.16.0.0/12`) → guard vacuous. D-6 deletes the rule and
  drops `10.10.10.0/24` — both required, and the design does require both.
- Release boundary of the host change is NOT pinned: §5.2 says the MASQUERADE rule is "already removed at
  T1 or here [T4] if the source-IP probe is deferred", while T1's change column lists only the 443 DNAT
  and A5b says "after the MASQUERADE rule is removed". A coder/operator can read T1 as preserving it.
  (Part of F3's fix: name one step.)
- Doorway left admitting the world: **172.16.0.0/12 stays in the allowlist** (§5.2 line 304), while the
  code's own comment at server.go:705-706 says: "Do NOT allow 172.16.0.0/12 because Docker NAT makes
  external requests appear from that range, bypassing the filter." And CT100 runs a docker-proxy on
  0.0.0.0:7701 (P33-01R §1). With the 10.10.10.1 SNAT removed, whether the source becomes the real
  client or a docker-bridge 172.x address is precisely what A5b must measure; the design gives no rule
  for the 172.x outcome. (F3.)
- Guard scope on `/ws` is honestly stated (§5.2 lines 307-312) — real controls there are
  `--require-api-auth` (live Cmd) and TLS. Tokenless endpoints stay tokenless by decision (§9.5).

## Seat 4 — SEAL-KEY LESSON (volume paths, container recreate)

- CA material: `/data/runtime/ca/ca.crt|ca.key` under the bind volume
  `.../runtime:/data/runtime` (compose:62, command lines 102-103); `ca.key` is written 0600
  (enrollment.go:351). Leaf: `--tls-dir` defaults under `--ca-dir` (§3), same volume when the design's
  `--ca-dir /data/runtime/ca` is passed; D-3b refuses `require` when `--ca-dir` is not explicit (default
  is `/tmp/probe-ca`, serve.go:119-124 — the seal-key fallback pattern also at servers.go:572).
- Recreate behaviour is stated: CA survives (volume); missing leaf is re-issued from the CA at start
  (§3, A3c renewal rule); a `/tmp` CA would be re-minted and invalidate every embedded `ca_pem` — the
  refusal exists to prevent it (D-3b).
- Measured now (design §9.1 open item, closed by this gate): the live CT100 Cmd DOES pass
  `--ca-dir /data/runtime/ca` (full argv: `serve --addr 0.0.0.0:7701 --token *** --admin-password ***
  --allowed-cidr 100.64.0.0/10,10.10.10.0/24,172.16.0.0/12 --require-api-auth --token-ttl 0
  --allow-disabled-token-ttl --e2e=true --registry /data/runtime/registry.json --operator-db
  /data/runtime/operators.json --enrollment-db /data/runtime/enrollment.json --builder-db
  /data/runtime/builds.json --builder-output-dir /data/runtime/builds --builder-go
  /usr/local/go/bin/go --builder-source /src/cmd/probe-client/ --profiles-db
  /data/runtime/profiles.json --ca-dir /data/runtime/ca --audit-log /data/logs/audit.jsonl
  --flows-path /data/runtime/flows.json --blacklist-cidr ""`). So the D-3b refusal won't fire at T1.

## Seat 5 — ACCEPTANCE ROWS (machine-checkability; T0-T5 closure)

- Most rows name a `go test -run` or a curl with an expected literal. Three do not:
  - A3d ("probe command in the deploy unit") has **no command** — not machine-checkable as written.
  - A5c gives "two `curl`s from the two vantages" without the commands.
  - A1's live probe (`http://<host>:7701` → 000, `https://<host>:7701` → 200) only holds in the
    pre-T1 state where `require` puts TLS on `--addr`; under the T1 Cmd the TLS port is 7743 behind 443
    and 7701 is still plaintext (`--tls-transition`). The row needs to say which configuration it is
    measured in.
- T0-T5 closure is specified: T3 deletes the 80 and 7703 DNAT rules ("host:"), gate = Hetzner curl 000 /
  refused; T1 replaces 443→7701 with 443→7743; T4 deletes the two 7701 DNATs and the plaintext listener,
  gate = `curl http://…:7701` → 000, `ss -ltn` no 7701. The ordering rule (80 closes only after 443 is
  TLS) is stated. So "who closes 80/443 and what proves it" holds, except the host-change boundary
  ambiguity in F3.
- A2b's expected output contradicts the design's own issuance rule (F1): a coder cannot satisfy both.

## Cross-check against P33-01R graded facts (c406af2) — no deviation

Design §0 rows re-verified at 969f3fd: serve.go:204/:215 · main.go:217/:228 · server.go:809/:888/:895/:979
· :718-734 · :758-777 · :761-763 · :661-672 · settings_api.go:60-69/:137-143 · websocket.go:33/:55-77/:99
· builder.go:380-407 · enrollment.go:193-198/:256-257/:361 · agent_sec.go:624-627 · servers.go:551-573
· probe-client/main.go:134/:147/:420 · connect.go:40/:195 · agent.go:151/:543 · compose:59-60/:62/:102-103/:114.

## FINDINGS (blocking)

**F1 — §2 D-2 / §3 / A2b: `require` + explicit `--ca-dir` with no leaf is contradictory.**
§3 says the leaf is "issued by the CA on first start", A3a asserts "first start with an empty `--ca-dir`
creates CA + leaf", A3b asserts `require` with `--ca-dir` unset exits 1 and with `--ca-dir
/data/runtime/ca` starts. A2b then runs `--tls-posture require --addr 127.0.0.1:17701 --ca-dir /tmp/x
--token t --e2e=false` and expects exit 1 "refusing to serve plaintext" — but the flag IS given and the
empty dir is exactly A3a's case, so the design's own rules say the server starts. Change §2 D-2 row (a)
(define refusal as: no cert+key pair AND no usable CA-issued leaf AND (no explicit `--ca-dir` or CA
init failed)) and change A2b to a command that hits that refusal (drop `--ca-dir`, or point at a dir
where issuance fails); and state whether a `/tmp/*` `--ca-dir` is itself a refusal (today D-3b only
refuses an ABSENT flag).

**F2 — §4: CA source precedence is stated twice, in opposite orders.**
Table row `cert` (line 218): "wins when set (unchanged behaviour)". Paragraph (line 230):
"resolution: `ca_pem` → PEM pool; else `cert` path". Change one: either the table says "`ca_pem` wins,
`cert` is the fallback" or the paragraph says `cert` first. Also state the precedence for the builder
path (configB64 with both set).

**F3 — §5.2 and §6: the vacuous-row elimination keeps 172.16.0.0/12, and the host change has no fixed
step.** server.go:705-706 (code comment): "Do NOT allow 172.16.0.0/12 because Docker NAT makes external
requests appear from that range, bypassing the filter." CT100 publishes through docker-proxy
(P33-01R §1). §5.2 keeps `172.16.0.0/12` ("Docker-bridge local tooling") while claiming "the vacuous
entry goes", and the same section leaves the MASQUERADE deletion as "at T1 or here [T4]". Change §5.2:
(a) drop `172.16.0.0/12` from the target allowlist, OR make its retention conditional on A5b's measured
source (if the post-MASQUERADE `r.RemoteAddr` is 172.x, the guard is still vacuous and A5b fails);
(b) name ONE step for deleting the dport-7701 MASQUERADE rule (T1 or T4) and put it in that step's
change column.

**F4 — §2 / §8: the useTLS gate is not in the site map, and `--tls-addr` without `--tls-transition` is
undefined.** The plaintext-vs-TLS decision at HEAD is `useTLS := *certFile != "" && *keyFile != ""`
(serve.go:204, main.go:217). Under `require` the leaf is CA-issued under `--tls-dir` with neither
`--cert-file` nor `--key-file`, so that expression is false and the plaintext listener starts unless the
line is changed. Change §8 to name serve.go:204 and main.go:217 with the new rule
(`useTLS := posture == "require" || (cert != "" && key != "")`, leaf paths fed into the TLS constructor)
and add an acceptance step that starts with `require` + `--ca-dir` + NO `--cert-file` and asserts
`ss -ltn` shows a TLS listener only (`openssl s_client` → TLS). In §2, state what `--tls-addr` does when
`--tls-transition` is absent (bind TLS there and close `--addr`, or reject the combination as a boot
error like A6d).

**F5 — §3: SAN type (IP vs DNS) is unspecified and A3a cannot tell the difference.**
`SignAgentCert` (enrollment.go:219-231) sets neither `DNSNames` nor `IPAddresses` — no precedent.
Go verifies an IP dial against `IPAddresses` only; an IP literal placed in `DNSNames` yields
`x509.HostnameError` for every agent, while A3a's check (`openssl x509 -ext subjectAltName | grep
139.99.209.235`) prints `DNS:139.99.209.235` and passes. Change §3 to state: values that parse as an IP
go to `IPAddresses`, others to `DNSNames`; and change A3a's assertion to `IP Address:139.99.209.235`
(plus a Go `cert.VerifyHostname`/handshake sub-case).

## NOTES (non-blocking)

- N1 D-2 refers to `§3.3`; the design has no §3.3 (it is D-3b).
- N2 §9.1 is measured by this gate: the live Cmd passes `--ca-dir /data/runtime/ca` (argv above).
- N3 A3d's 0600 expectation matches the existing writer (enrollment.go:351 writes ca.key 0600).
- N4 "byte-identical" in A1 means behaviour (source and binary necessarily change).
- N5 No TOFU: the only skip-verify arm is the legacy env opt-out (websocket.go:33, :71-75, :99-104),
  excluded from the `ca_pem` path by design §4 and from builder output by D-4b.

## Verdict

FIX-FIRST — seats 2, 4 and 5 hold; seat 1 has an unstated listener gate (F4), seat 3 keeps a known
vacuous CIDR range and an unpinned host-change step (F3), and the acceptance table cannot be satisfied
as written (F1, F2, F5). Re-gate after the five changes; no coder unit arms before owner ratification.

P33-03 FIX-FIRST — /opt/data/tmp/probe123/P33/P33_03.md · verdict FIX-FIRST · sha 969f3fd · open: F1-F5 (A2b/§3 leaf refusal lint, §4 precedence, §5.2 172.16/12 + MASQUERADE step, §8 useTLS gate + --tls-addr, §3 SAN IP-vs-DNS)
