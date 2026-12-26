```
unit: P33-02
owner: architect=tls-design
amended_by: P33-03 F1-F5 (rework r1) · P33-03R F1-F4 (rework r2) · P33-03S F1 (rework r3), this file
workflow: wf_probe1
milestone: P33
repo: /opt/data/workspace-operative/probe (branch main)
design_sha: c406af2 (code read; P33-03 re-verified every citation at 969f3fd)
head_at_fix: 6fce53c (rework r2, graded by P33-03S)
verdict_sha_of_head: 6fce53c (graded by P33-03S; rework r3 commits on top — new main sha in the close report)
reviewed_by: pending-P33-03T
verdict: NEEDS-REVIEW
inputs: P33-01_EXPOSURE_DOSSIER.md at e57d52e (PASS, P33-01R at c406af2) · P33_03.md at 2716e66 (FIX-FIRST, F1-F5) · P33_03R.md at 869b21f (FIX-FIRST, F1-F4) · P33_03S.md at 650b2af (FIX-FIRST, F1)
open: §9.2 (host return-route without the dport-7701 MASQUERADE — A5b at T4) · §9.3 item 3a (no tailnet inbound path to 7743 — tailnet 200 leg UNMEASURED, removed from A5c)
```

# P33-02 — TLS DESIGN: server-native wss, cert issuance/distribution, the void CIDR guard

Design only. No product code in this unit. Every `file:line` is at c406af2 unless it is a dossier
reference, which is marked `(P33-01 §n)`.

---

## 0. Substrate this design answers to (measured, P33-01 + P33-01R)

| fact | source |
|---|---|
| PREROUTING DNAT on vmbr0: 80, 443, 7701 → 10.10.10.100:7701; 7703 → 10.10.10.100:7703 (no listener); vmbr1 dst 139.99.209.235:7701 → 10.10.10.100:7701 | P33-01 §1 |
| tailscale0: 9223 → 10.10.10.100:9223, 9130:9140 → 10.10.10.100 (bare, port preserved) | P33-01 §1 D5/D6 |
| POSTROUTING: `-A POSTROUTING -d 10.10.10.100/32 -p tcp --dport 7701 -j MASQUERADE`; every external request reaches the server as 10.10.10.1 | P33-01 §5 |
| `--allowed-cidr 100.64.0.0/10,10.10.10.0/24,172.16.0.0/12` contains 10.10.10.1 ⇒ the guard admits the world | P33-01 §4 |
| `clientIP(r)` = first `X-Forwarded-For` entry when present, else `r.RemoteAddr` host | server.go:718-734 |
| `/ws` and `/ws/` bypass `ipFilterMiddleware` | server.go:761-763 |
| live container: no `--cert-file`/`--key-file`; `:443` answers plaintext 200; `openssl s_client` → wrong version number | P33-01 §2, §6 |
| TLS flags exist and are wired: `useTLS := *certFile != "" && *keyFile != ""` → `NewServerWithTLSRateLimit` | cmd/probe/serve.go:204, :215 · cmd/probe-server/main.go:217, :228 |
| server listener is either plaintext (`ListenAndServe`, server.go:888) or TLS (`ListenAndServeTLS`, server.go:979) — one port, never both | server.go:809, :895 |
| half a flag pair (`--cert-file` only) starts plaintext with no error | serve.go:204 · main.go:217 |
| TLS state reported as `ok_plain_http` when either flag is empty | settings_api.go:60-69, :137-143 |
| client already speaks `wss://` and refuses to dial without a CA unless `PROBE_TLS_SKIP_VERIFY=true` | websocket.go:99, :55-77, :33 |
| client CA comes from one config field `cert` (a FILE PATH) | probe-client/main.go:147 · connect.go:40 · connect.go:195 · probe-client/main.go:420 |
| builder embeds only `server/token/name/mode/permissions/capabilities` (+ optional sandbox_dir/backoff*/maxRetries) in `configB64` — no CA, no TLS port | builder.go:380-407 · probe-client/main.go:134 |
| CA manager: `ca.crt`/`ca.key` under `--ca-dir`; default `/tmp/probe-ca`; live compose passes `/data/runtime/ca` (bind mount) | enrollment.go:251-273 · serve.go:119-123 · compose:102-103, :62 |
| `--ca-dir` absent from the live Cmd as quoted by P33-01 §4 (subset) — unmeasured, §9 | P33-01 §4 |
| server mints only per-AGENT certs (`SignAgentCert`); no server-leaf issuance exists | enrollment.go:202-247, :846 |
| K1 key file lives beside `servers.json`; store dir falls back to `/tmp/probe-servers-<pid>.json` when no registry path is set | agent_sec.go:624-627 · servers.go:551-573 |
| no PROXY-protocol parser anywhere in the tree | `grep -rn 'proxyproto|PROXY protocol' internal cmd` → 0 |

---

## 1. Where TLS terminates — the probe server itself (server-native wss)

**Decision (D-1):** TLS terminates in the probe server process, on the container listener, via the
existing `StartTLS` path. No reverse proxy is introduced on falke-ovh.

Why this and not a host reverse proxy, against this exact topology:

1. **The chain is `DNAT → container` today and nothing else.** All four public doorways land on
   10.10.10.100:7701 (P33-01 §1). A host proxy inserts a fifth component on that chain, owns its own
   cert, its own renewal and its own X-Forwarded-For policy — a second TLS surface and a second place
   for the §5 defect to reappear, for one listener that already terminates HTTP.
2. **One mux, one auth gate.** `/ws`, `/api/v1/*`, `/openapi.json`, `/health` and the SPA are served
   from one `http.ServeMux` built in `registerRoutes` (server.go:781) and wrapped by the middleware
   chain at server.go:947-953. In-process TLS keeps that single gate; a proxy puts the token gate and
   the IP gate on opposite sides of a hop.
3. **The client already requires this shape.** `ws://` skips TLS config entirely and `wss://` hard-fails
   without a CA (websocket.go:99-104, :76). The client change is the CA *source* (§4), not the transport.
4. **The tailnet ingress is not this listener and must not be presented as if it were.** tailscale0
   DNATs 9223 → 9223 and 9130:9140 → bare 10.10.10.100 (agent-core), bypassing 7701 entirely
   (P33-01 §1 D5/D6). A host proxy in front of 7701 would cover two of seven doorways and would create
   the impression that the tailnet path is behind a TLS boundary it never touches. Those paths are
   tailnet-only ingress and are out of this unit's scope; they are named in §9.
5. **What a proxy would buy is not needed.** ACME/public-CA automation is the one real advantage. The
   client set is fleet agents (plus, if a tailnet path to the listener is ever opened — none exists today,
   §9.3 item 3a — a handful of tailnet operators), all of which can carry the server's own CA (§4). If a public CA is wanted later, only the CA *source* changes: `tlsConfigFor` builds a
   `RootCAs` pool from PEM (websocket.go:59-69) and would take a system-root pool instead.

**The plaintext 7701 listener is the hole this design closes, in two steps rather than one**, because the
live container is plaintext today (P33-01 §2) and a live fleet cannot be cut in one restart: §2 makes
"TLS on" a posture with a refusal rule, §6 is the transition that removes the plaintext listener and the
80/443 doorways.

**Acceptance**

| id | what a coder unit must prove | command / expected |
|---|---|---|
| A1 (config stated — F4/N): measured in TWO named configurations, not a `<host>` placeholder: **(i) `require` + `--cert-file/--key-file` on `--addr`, no `--tls-addr`** and **(ii) the T1 configuration (`require --tls-addr 0.0.0.0:7743 --tls-transition`, 443→7743)**. `off` stays byte-behavioural to today. | `go test ./internal/server -run 'TestP33_01_.*' -count=1` → `ok`; (i) `curl -s -o /dev/null -w '%{http_code}' http://127.0.0.1:17702/health` → `000`, `curl -s -k https://127.0.0.1:17702/health` → `200`, `openssl s_client -connect 127.0.0.1:17702 </dev/null 2>&1 \| grep -c 'Protocol: TLSv1.3'` → `1`; (ii) the §6 T1 gate row (`https 443 → 200`, `http 443 → 000`, `http 7701 → 200`) |
| A1b | `grep -rn 'proxyproto\|PROXY protocol' --include=*.go internal cmd \| wc -l` stays `0` — this design adds no proxy layer | `0` |

---

## 2. TLS as a POSTURE — `--tls-posture off|require`, not two optional flags

**Today's surface** is a pair of optional flags whose only effect is `useTLS := *certFile != "" &&
*keyFile != ""` (serve.go:204, main.go:217): a half pair silently serves plaintext, an absent pair
silently serves plaintext, and `/api/v1/settings` reports the state as `ok_plain_http`
(settings_api.go:63). There is no way for an operator — or a check — to ask "is this endpoint required
to be TLS?". The live container has neither flag (P33-01 §2), so the answer today is "no".

**Decision (D-2):** add one flag, on both server entrypoints, validated in `internal/server` so the two
cannot drift (the precedent is exactly this shape: `ValidateTokenTTL` at server.go:661-672, called at
serve.go:199 and main.go:104):

```
--tls-posture off|require   (default off)
```

| value | meaning | behaviour |
|---|---|---|
| `off` (default) | today | `serve.go:204` rule unchanged; `--cert-file`/`--key-file` both present ⇒ TLS on `--addr`, else plaintext on `--addr`. No new refusal. An existing deployment that changes nothing keeps working. |
| `require` | TLS is mandatory | certificate resolution runs in ONE order: **(1)** both `--cert-file` AND `--key-file` given → those files are used; **(2)** else `--ca-dir` given explicitly → the CA loads (or is minted when `ca.crt`/`ca.key` are absent) and the leaf is issued/renewed under `--tls-dir` (§3) → used; **(3)** else **refuse to start** (exit 1, before any listener binds). Refusal causes, exhaustively: (a) no pair AND `--ca-dir` not explicit (flag absent and `PROBE_CA_DIR` empty); (b) exactly one of `--cert-file`/`--key-file` given; (c) the resolved `--ca-dir` or `--tls-dir` path is a temporary path (`/tmp`, `/var/tmp`, `os.TempDir()` at any prefix) — evaluated ONLY when the CA is the certificate source, i.e. under step (2); a `--cert-file`/`--key-file` pair with a stray `--ca-dir /tmp/x` is not refused by (c); (d) CA init or leaf ISSUANCE failed — unwritable `--ca-dir`/`--tls-dir`, malformed or unreadable `ca.key`/`ca.crt`, or an existing leaf that is unreadable / not a certificate and whose RE-ISSUE failed. **A bad leaf is never its own refusal**: a leaf that is missing, unreadable, malformed, past `NotAfter`, or signed by a superseded CA is re-issued from the CA at startup (§3, A3c); the refusal is cause (d) only when that re-issue cannot be written. **`require` + explicit `--ca-dir` + no leaf STARTS and issues** (A3a) — the refusal is the absent `--ca-dir`, never an empty one. Then: the plaintext listener is **not** opened — under `require` the ONLY listener is the TLS one. |

Error text is the contract (one string per cause, naming the flag):

```
Error: --tls-posture require: no certificate — pass both --cert-file and --key-file, or pass --ca-dir
on a persistent volume so the leaf can be issued from the CA; refusing to serve plaintext
Error: --tls-posture require: --cert-file given without --key-file (a half pair is a boot error under
require, not a plaintext server)
Error: --tls-posture require: --ca-dir /tmp/x is a temporary path — the CA there is container-layer and
is lost on recreate; pass --ca-dir on a persistent volume
Error: --tls-posture require: CA init failed in <dir>: <err> — refusing to serve plaintext
Error: --tls-posture require: leaf <path> unusable and re-issue failed: <err> — refusing to serve plaintext
```

A `/tmp/* --ca-dir` (or `/var/tmp/*`, or the OS temp dir) is ITSELF a refusal under `require` (cause c),
not only an absent flag: the flag being present with a container-layer path is the seal-key failure with
a flag in front of it.

**Listener flags — `--tls-addr` and `--tls-transition`, every combination defined:**

| posture | `--tls-addr` | `--tls-transition` | what listens |
|---|---|---|---|
| `require` | absent | absent | ONE TLS listener on `--addr` |
| `require` | `X` | absent | ONE TLS listener on `X`; `--addr` is NOT opened (this is the T4 end state, as a boot-time configuration) |
| `require` | `X` | true | TLS on `X` **and** plaintext on `--addr` (the T1 rollout window) |
| `require` | absent | true | **boot error**: `--tls-transition requires --tls-addr` — there is no separate plaintext address to keep open |
| `off` | any | any | **boot error**: `--tls-addr requires --tls-posture require` (off is today's surface, unchanged) |

`--tls-addr` NEVER binds a plaintext listener. In transition mode each start logs
`[tls] WARNING: transition mode — plaintext listener %s is OPEN alongside TLS %s; --tls-transition must
be removed to close it`, and `/api/v1/settings` reports `tls.state = "transition"`. Without
`--tls-transition` there is no plaintext listener under `require` at all.

**Reporting.** `tlsStateFor` (settings_api.go:60-69) gains the posture, so the settings payload
(:92-100, :137-143) says the truth:

| posture | cert source | state string |
|---|---|---|
| off | none | `ok_plain_http` (unchanged — an operator reading today's string has no behaviour change) |
| off | pair | `tls_without_client_ca` / `ok_tls_mtls` (unchanged) |
| require | pair OR CA-issued leaf, no `--tls-transition` | `require_tls` |
| require | either, + `--tls-transition` | `transition` |
| require | none | impossible — process exited 1 at boot |

**Default is `off`.** The live container runs without cert flags and PASSES `--ca-dir /data/runtime/ca`
(P33-03 measured the full argv, §9.1), so under `require` it would take resolution step **(2)** — the CA
loads and a leaf is issued under `--tls-dir` — and it would START, not refuse. No refusal cause fires at
the live config. The default stays `off` because switching the posture is an operator act (§6 T1), never
a silent change: nothing flips `off` → `require` except editing the compose Cmd.

**Acceptance**

| id | what a coder unit must prove | command / expected |
|---|---|---|
| A0 | (i) every local-pipe row is run as two commands or with `tee` where the harness eats exit codes — the `\|` cells below are shell pipes, expect the exit code of the LAST stage; (ii) the shell variables used in the rows are defined once here: `RUN=$(mktemp -d /opt/data/profiles/architect/cache/scratch/p33run.XXXX)` (a scratch dir, NEVER under /tmp — a /tmp `--ca-dir` is cause (c)), `CA=$RUN/ca/ca.crt`, `TOKEN` = the instance's `--token` value | standing note, no test |
| A2a | `ValidateTLSPosture` lives in `internal/server`; both entrypoints call it; unknown value is a boot error | `go test ./internal/server -run 'TestP33_02_TLSPosture' -count=1` → `ok`; `probe serve --tls-posture yes` → exit `1`, stderr contains `--tls-posture`; `probe-server --tls-posture yes` → same string |
| A2b | refusal cause (a): no pair, `--ca-dir` not explicit → exit 1 before any bind; refusal cause (c): `--ca-dir /tmp/x` → exit 1 with the temporary-path message | `(unset PROBE_CA_DIR; probe serve --tls-posture require --addr 127.0.0.1:17701 --token t --e2e=false); echo $?` → `1`, stderr contains `no certificate`; second run with `--ca-dir /tmp/x` → `1`, stderr contains `is a temporary path`; after each: `ss -ltn \| grep -c 17701` → `0` |
| A2c | under `require` + `--tls-transition` + `--tls-addr` the settings payload reports `state == "transition"` and the startup log carries `WARNING: transition mode` | `curl -s -H "Authorization: Bearer $TOKEN" https://127.0.0.1:17702/api/v1/settings --cacert $CA \| jq -r .tls.state` → `transition`; `docker logs operator-op01-probe-1-v12013 2>&1 \| grep -c 'WARNING: transition mode'` → `1` per start |
| A2d | `off` preserves today: `--cert-file` without `--key-file` starts plaintext, exit 0 (documented non-regression, not a new refusal) | `go test ./internal/server -run 'TestP33_02_OffUnchanged' -count=1` → `ok` |
| A2e | the listener gate itself (F4): `require` + explicit `--ca-dir` + NO `--cert-file`/`--key-file` starts a TLS listener only | start `probe serve --tls-posture require --addr 127.0.0.1:17702 --ca-dir $RUN/ca --token t --e2e=false` in a scratch dir; `ss -ltn \| grep -c 17702` → `1`; `openssl s_client -connect 127.0.0.1:17702 </dev/null 2>&1 \| grep -c 'Protocol: TLSv1.3'` → `1`; `curl -s -o /dev/null -w '%{http_code}' http://127.0.0.1:17702/health` → `000` |

---

## 3. Cert issuance — who holds what, where, and what survives a container recreate

**Facts.** The server's CA is minted and stored by `CAManager` under `--ca-dir` as `ca.crt` + `ca.key`
(enrollment.go:251-273); the default when the flag is absent is `/tmp/probe-ca` (serve.go:122-123); the
compose file passes `/data/runtime/ca`, a bind-mounted volume (compose:102-103, :62). The CA is used
today only to sign per-**agent** certificates at enrollment (enrollment.go:202-247, :846). The server
has **no** leaf of its own: `certFile`/`keyFile` come only from the flags. The K1 key file is stored
beside `servers.json` (agent_sec.go:624-627); when no registry path is given that directory falls back
to `/tmp/probe-servers-<pid>.json` (servers.go:572) — the **seal-key lesson**: a key that lives under
`/tmp` is container-layer, is not on the compose volume (compose:61-64), and silently disappears on
recreate, leaving every peer's pin stale.

**Decision (D-3):** one CA for both purposes, and the server leaf is ISSUED BY IT — no separate
self-signed listener cert, no operator-run openssl.

| material | holder | path | lifetime | rotation |
|---|---|---|---|---|
| CA key (`ca.key`) + CA cert (`ca.crt`) | the server process only; never leaves the volume; never sent by itself | `<--ca-dir>/ca.key`, `<--ca-dir>/ca.crt` (existing, enrollment.go:256-257) | 10 years | manual, break-glass: move the dir aside, restart → new CA logged as a break-glass event, every agent's embedded CA becomes stale and those agents fail closed (D-4: TLS verify failure stops the dial) |
| server leaf (`server.crt` + `server.key`) | the server process; issued by the CA on first start and on renewal — `require` + an explicit `--ca-dir` + no leaf therefore STARTS and issues (A3a); only an ISSUANCE failure refuses (§2 D-2 cause d) — same rule for an unusable leaf: re-issue, refuse only if the re-issue cannot be written | `<--tls-dir>/server.crt`, `<--tls-dir>/server.key`; `--tls-dir` defaults to `<--ca-dir>/tls` | 90 days, ECDSA P-256 (`curveForCA`, enrollment.go:361; used at :211) | at startup: leaf missing, unreadable, malformed, `NotAfter - 30d < now`, or its issuer serial ≠ current CA serial → **re-issue from the CA** (the ONLY recovery; never refuse on the old leaf), atomic write, log `[tls] issued server leaf serial=%s notAfter=%s sans=%s`. If the re-issue cannot be written, that is a boot refusal of §2 cause (d) — there is no separate "unreadable leaf" refusal |
| agent leaf (mTLS) | **not used in this design** — the live server has no `--client-ca` (P33-01 §4) and the design does not add one | — | — | deferred; noted in §9 |

**SANs — type rule (F5).** The leaf must verify against the name the agents dial, and Go verifies an IP
literal against `x509.Certificate.IPAddresses` ONLY and a hostname against `DNSNames` ONLY (there is no
precedent to copy: `SignAgentCert`, enrollment.go:219-231, sets neither field). So, for every value in
`--tls-host` (repeatable, comma-separated):

| value | goes to | example |
|---|---|---|
| parses as an IP (`net.ParseIP(v) != nil`) | `x509.Certificate.IPAddresses` | `139.99.209.235` → `IP Address:139.99.209.235` |
| anything else | `x509.Certificate.DNSNames` | `probe.example.net` → `DNS:probe.example.net` |

A value that is neither (a hostname with a port, a malformed literal) is a BOOT ERROR naming the value —
never silently dropped and never put in both fields. With no `--tls-host` given, the SANs are `--addr`'s
host when it is not 0.0.0.0, else the server's advertised host (`ensureServerIdentity`, server.go:956),
classified by the same rule. An external agent dials the server by the address its config names — today
139.99.209.235 (P33-01 §1 D3) — so the operator sets `--tls-host 139.99.209.235` and the leaf carries
`IP Address:139.99.209.235`. The leaf therefore carries **one** identity:
`139.99.209.235`, the address agents and the public leg dial (T1's sole `--tls-host`). Any operator leg
that must reach the listener by a different address either adds that address to `--tls-host` (it becomes
another SAN, §3 type rule) or keeps the certified name and moves only the socket with
`curl --connect-to 139.99.209.235:7743:<dial-ip>:7743` (A5c) — never a bare HTTPS request to an
uncertified IP. **A SAN mismatch is a refusal, not a warning**: the agent gets
`x509.HostnameError` and stops (§4, "What a mismatch does").

**The container-layer rule is enforced, not documented (D-3b).** Under `--tls-posture require` the
process refuses to start when `--ca-dir` was not given explicitly (`--ca-dir` flag absent and
`PROBE_CA_DIR` empty), AND ALSO when the resolved `--ca-dir` or `--tls-dir` is a temporary path (`/tmp`,
`/var/tmp`, `os.TempDir()` prefix) — a flag pointing at `/tmp/x` is the same container-layer CA with a
flag in front of it, and is refusal cause (c) of §2. The reason is unchanged: the default is
`/tmp/probe-ca` (serve.go:123) and a CA that dies with the container mints a new CA on the next start,
silently invalidating every agent's embedded copy. Under `off` the default is untouched. (The live
CT100 Cmd passes `--ca-dir /data/runtime/ca` — measured by P33-03 — so this refusal does not fire at T1.)

**CA presence marker for the operator:** on every start the server logs one line with the CA's SHA-256
fingerprint of the **public** certificate only (`[ca] ca.crt sha256=<hex> serial=<n> notAfter=<t>`),
never the key. This is the value an operator compares with a built agent's embedded `ca_pem` (§4).

**Acceptance**

| id | what a coder unit must prove | command / expected |
|---|---|---|
| A3a | first start with an empty but EXPLICIT `--ca-dir` creates CA + leaf; the leaf verifies against the CA; an IP `--tls-host` lands in `IPAddresses` (NOT `DNSNames`) and a hostname in `DNSNames`; Go's own `VerifyHostname` accepts the IP | `go test ./internal/server -run 'TestP33_03_IssueLeaf' -count=1` → `ok` (sub-case: `cert.VerifyHostname("139.99.209.235") == nil`, and `grep -c 'DNS:139.99.209.235'` on the dump → `0`); `openssl x509 -in $RUN/ca/tls/server.crt -noout -ext subjectAltName \| grep -c 'IP Address:139.99.209.235'` → `1` |
| A3b | `--tls-posture require` with `--ca-dir` unset exits 1 with the `no certificate` message; with `--ca-dir $RUN/ca` it starts and logs the CA fingerprint | `(unset PROBE_CA_DIR; probe serve --tls-posture require --addr 127.0.0.1:17702 --token t --e2e=false); echo $?` → `1`; same with `--ca-dir $RUN/ca` → startup log line matching `^\[ca\] ca.crt sha256=[0-9a-f]{64} serial=` (count `1`) |
| A3c | renewal: a leaf whose `NotAfter` is 10 days away is re-issued at startup (new serial, notAfter ≥ 90d) and replaced atomically; a leaf valid >30d is not touched | `go test ./internal/server -run 'TestP33_03_LeafRenewal' -count=1` → `ok` (2 sub-cases: `leaf renewed` / `leaf untouched`, mtime equal) |
| A3d | CA files live under the volume in the live stack and survive a recreate | `pct exec 100 -- stat -c '%a %n' /data/runtime/ca/ca.key /data/runtime/ca/ca.crt` → `600 /data/runtime/ca/ca.key` and `644 /data/runtime/ca/ca.crt`; `pct exec 100 -- sha256sum /data/runtime/ca/ca.crt` before and after `docker compose up -d --force-recreate` → identical hex on both lines |

---

## 4. CA distribution to clients and to builder-generated agents

**Today.** An agent verifies TLS against ONE config field: `cert` — a **path** to a PEM file
(probe-client/main.go:147, connect.go:40, `CertPath` set at connect.go:195 and
probe-client/main.go:420). `TLSConfigFor` reads that path into a `RootCAs` pool and hard-fails when the
path is empty and `PROBE_TLS_SKIP_VERIFY != true` (websocket.go:55-77). A builder-generated agent is a
single EXE with its config embedded as `configB64` (probe-client/main.go:134), and `generateConfigB64`
writes no TLS field at all (builder.go:380-407) — so an embedded client has no way to verify anything
except the env opt-out, which is exactly the failure mode P19-01 removed for file configs.

**Decision (D-4): the CA travels inside the config, as PEM bytes, in a second field `ca_pem`; `cert`
stays as the path form for hand-run clients.**

| field | form | who sets it | resolution (ONE order, `ca_pem` first) |
|---|---|---|---|
| `ca_pem` | PEM text of the CA certificate (`-----BEGIN CERTIFICATE-----…`), **never a key** | builder: `generateConfigB64` (builder.go:380-407) sets `configMap["ca_pem"]` from the server CA's `CACertPEM()` (enrollment.go:193-198) at build time; `configMap["server"]` is set to `wss://<tls-host>:<tls-port>/ws` in the same map | **1st** — used whenever present, even if `cert` is also set |
| `cert` | file path (existing) | operator with a config file | **2nd** — used when `ca_pem` is empty (unchanged path-form behaviour) |

**Precedence, stated once:** `ca_pem` → `cert` → the P19-01 rule (hard failure, or the logged
`PROBE_TLS_SKIP_VERIFY=true` opt-out, websocket.go:71-75). A config carrying BOTH fields resolves
`ca_pem` and never reads the `cert` path. The builder path obeys the same order by construction: it
emits `ca_pem` and NEVER emits `cert` (a build record's own cert path, if one were added later, is not
forwarded into `configB64`).

New config field on BOTH schemas — `probe-client/main.go:147` area (`ConfigFile`) and
`cmd/probe/connect.go:40` area — because they are one operator contract (the comment at
probe-client/main.go:159-162 says exactly this about the `agent_sec` fields):
`CAPEM string \`json:"ca_pem"\``, carried to `agent.Config.CAPEM []byte` (agent.go:148-155 area, beside
`CertPath` at :151).

Verify path: add `protocol.TLSConfigForPEM(caPEM []byte) (*tls.Config, error)` beside `TLSConfigFor`
(websocket.go:55-77) — same body, `certPool.AppendCertsFromPEM(caPEM)` instead of `os.ReadFile`, same
`MinVersion: tls.VersionTLS13`, **no** skip-verify arm at all. `Dial` (websocket.go:86) gains the
resolution in the same ONE order as the table above: `ca_pem` → `TLSConfigForPEM`; else `cert` path →
existing `TLSConfigFor`; else existing P19-01 behaviour (hard fail, or the logged
`PROBE_TLS_SKIP_VERIFY=true` opt-out at :71-75). No temp file is written for the PEM — a file under
`/tmp` would be the container-layer mistake in a new place.

**Builder refuses to build an unverifiable agent (D-4b).** `generateConfigB64` must emit `ca_pem`
whenever the build's server URL scheme is `wss`; if the CA is not available (`caManager` nil or empty
PEM, enrollment.go:193-198), the build FAILS with a named error
(`build: server URL is wss:// but no CA is loaded — pass --ca-dir before building agents`), never a
client that can only connect by disabling verification.

**What a mismatch does: stops, loudly, and never hops.** A leaf signed by a different CA, an expired
leaf, or a SAN that does not match the dialled name raise `x509.UnknownAuthorityError` /
`x509.CertificateInvalidError` / `x509.HostnameError` inside the TLS handshake — the dial fails, the
agent logs the `dial … : tls: …` error and takes the ordinary reconnect backoff. It is NOT a transport
failure: the P32-02 failover design classifies TLS verification failure as a `policy` verdict (its §2.2
class table, row "TLS certificate verification failure") precisely so a multi-server client cannot hop
away from a CA it does not trust. No TOFU: `wss://` without a CA never verifies an unauthenticated
peer (websocket.go:76).

**CA rotation.** Rotating the CA (§3) invalidates every embedded `ca_pem`: agents fail closed and are
rebuilt/re-enrolled. The operator signal is the CA fingerprint line (§3) plus the agents' errors. Two
CAs are NOT accepted in one pool in this design — a pool that trusts a retiring CA is how an old CA
outlives its decommission; if a rollover window is wanted it is a follow-on with an explicit list, §9.

**Acceptance**

| id | what a coder unit must prove | command / expected |
|---|---|---|
| A4a | a client config with `ca_pem` and no `cert` completes a wss handshake against the server's leaf and reports `RootCAs` loaded; with `ca_pem` of a DIFFERENT CA it fails with an `x509` error in the dial path, no retry loop reset, exit non-zero under a single-attempt test | `go test ./internal/agent -run 'TestP33_04_CAEmbed' -count=1` (2 sub-cases: match → connected, mismatch → dial error containing `x509`) |
| A4b | `generateConfigB64` for a `wss://` server URL emits `ca_pem` that `x509.CertPool.AppendCertsFromPEM` accepts, and fails the build when no CA is loaded | `go test ./internal/server -run 'TestP33_04_BuildEmbedsCA' -count=1`; decode `configB64` in a test and assert `ca_pem` parses |
| A4c | no key material in the emitted config: the decoded `configB64` contains no `PRIVATE KEY` and no `ca.key` bytes; and a config with BOTH `ca_pem` and `cert` resolves `ca_pem` | `go test ./internal/server -run 'TestP33_04_BuildEmbedsCA' -count=1` → `ok` (sub-case asserts `strings.Contains(decoded, "PRIVATE KEY") == false`); precedence sub-case: `go test ./internal/agent -run 'TestP33_04_CA_PEMWinsOverCert' -count=1` → `ok` (a nonexistent `cert` path + valid `ca_pem` connects) |
| A4d | a single-attempt dial of a leaf signed by another CA lands on the POLICY class, not transport: candidate-1 dial counter == 0 in the P32 failover test harness | `go test ./internal/agent -run 'TestP32_02_CA_MismatchDoesNotFailover' -count=1` (cross-links P32-02 §2.2 row 253) |

---

## 5. The void CIDR guard

**What is wrong, as three separate statements** (all from P33-01 §4 + P33-01R):

1. `ipFilterMiddleware` compares `isIPAllowed(clientIP(r))` (server.go:758-777, :738-753).
2. `clientIP(r)` returns the FIRST `X-Forwarded-For` entry when the header is present (server.go:718-727)
   — a value the caller chooses. Measured: `X-Forwarded-For: 8.8.8.8` → 403, `X-Forwarded-For:
   10.10.10.5` → 200, no header → 200 (P33-01 §4).
3. Behind the host's `--dport 7701 MASQUERADE` rule every external request arrives from 10.10.10.1
   (P33-01 §5), and 10.10.10.1 ∈ 10.10.10.0/24 which is the second entry of `--allowed-cidr`
   (serve.go:41 default; live Cmd P33-01 §4). So the guard's honest path (no header) admits the world,
   and the guard's dishonest path (with header) can be made to deny or allow at will.

### 5.1 `clientIP` stops trusting an unconfigured header (D-5)

`clientIP` returns the host part of `r.RemoteAddr` **always**, and consults `X-Forwarded-For` only when
the peer itself is inside an explicitly configured proxy range (`--trusted-proxy-cidr`, comma-separated,
default empty = the header is never read). When an untrusted request carries the header, one log line:
`[server] IP filter: ignoring X-Forwarded-For %q from untrusted peer %s`. There is no PROXY protocol in
the tree today (`grep` 0 hits, §0) and this design does not add one — a protocol only a proxy can send
has nothing to send it.

### 5.2 The guard is only meaningful once the real source is in the request (D-6)

With 5.1 and the MASQUERADE rule alive, `clientIP` returns 10.10.10.1 for every external request —
still admitted by `10.10.10.0/24`. The design therefore also requires the **host change**: delete

```
-A POSTROUTING -d 10.10.10.100/32 -p tcp --dport 7701 -j MASQUERADE
```

on falke-ovh, at **T4** and only T4 (§6 — the step is named once, in T4's change column, and nowhere
else), so DNAT preserves the client address to the container. The return path is already intact:
the container's own egress is NATed by the *other* rule `-A POSTROUTING -s 10.10.10.0/24 -o vmbr0 -j
MASQUERADE` (P33-01 §1), and replies to a DNAT'd connection are reverse-translated by conntrack before
POSTROUTING (this is the standard DNAT-without-SNAT arrangement; the measured check is A5b below,
because the host routing was NOT measured in P33-01 — §9).

Then, and only then, the allowlist means what it says. **And BOTH vacuous entries go** (F3): the target
allowlist is `100.64.0.0/10` (tailnet operators) plus the localhost ranges the code appends itself
(server.go:707-712), and nothing else — the `100.64.0.0/10` entry has no live client while the tailnet
has no inbound path to 7743 (§9.3 item 3a) and is proven by unit test A5e, not by a live request. **Scheduled and owned (P33-03R F2):** the live value becomes
`--allowed-cidr 100.64.0.0/10` in **T4**'s compose Cmd (owner: operator), the T4 gate carries A5c and
greps the compose Cmd value; the code default at `cmd/probe/serve.go:41` becomes `100.64.0.0/10` in
**T1**'s coder change (owner: coder, inert while the live Cmd passes the explicit string). Dropped, with the reason for each:

| entry dropped | why |
|---|---|
| `10.10.10.0/24` | 10.10.10.1 is the host — admitting the host's own SNAT address is what admitted the world (P33-01 §5) |
| `172.16.0.0/12` | the code's own comment forbids it: server.go:705-706 `Do NOT allow 172.16.0.0/12 because Docker NAT makes external requests appear from that range, bypassing the filter` — and CT100 publishes through docker-proxy on 0.0.0.0:7701 (P33-01R §1), so if the post-MASQUERADE source turns out to be a 172.x bridge address, keeping this entry would re-open the guard to the whole internet. Retention is NOT made conditional on A5b: the entry is dropped unconditionally, and A5b's 172.x outcome is a FAILURE of A5b (the source was not restored), not a licence to keep the range. |

A5b therefore has exactly two outcomes: `RemoteAddr == the real client` (pass, guard is meaningful) or
`RemoteAddr == 10.10.10.1` / `172.x` (fail — the guard stays vacuous, and the public API closes by DNAT
instead): §9.2.

**Scope statement (so nobody believes the guard protects /ws):** `/ws` and `/ws/` bypass the filter
(server.go:761-763) by design — agents connect from the internet. The guard's scope is the HTTP
API/UI on the public listener, and on that surface the real controls are `--require-api-auth` and, after
this unit, TLS (§1, §2). Public tokenless endpoints remain what P33-01 §2 measured: `/health`,
`/api/v1/health`, `/`, `/openapi.json` — that inventory is a separate decision (not a TLS decision) and
is out of scope here.

**Acceptance**

| id | what a coder unit must prove | command / expected |
|---|---|---|
| A5a | with `--trusted-proxy-cidr` empty, a request from 127.0.0.1 with `X-Forwarded-For: 8.8.8.8` is NOT rejected and NOT granted on the header's account: it is evaluated as 127.0.0.1 (localhost, allowed), and the log carries `ignoring X-Forwarded-For`; from a peer outside the allowlist with `X-Forwarded-For: 10.10.10.5` it is 403 | `go test ./internal/server -run 'TestP33_05_XFFIgnored' -count=1` (2 sub-cases) |
| A5b | at T4, after the dport-7701 MASQUERADE rule is deleted: a request from 128.140.61.103 to the TLS doorway (443→7743) appears in the container as `r.RemoteAddr` = 128.140.61.103 (NOT 10.10.10.1, NOT 172.x), the response returns 200, and the reply tuple returns to 128.140.61.103 | from the Hetzner vantage: `curl -s -m 6 -o /dev/null -w '%{http_code}' https://139.99.209.235/api/v1/health --cacert /tmp/ca.crt` → `200`; `pct exec 100 -- docker logs --since 60s operator-op01-probe-1-v12013 2>&1 \| grep -c '128.140.61.103'` → `≥1`; `conntrack -L 2>/dev/null \| grep -c 'dst=128.140.61.103'` (on falke-ovh) → `≥1` |
| A5c | at the T4 state (allowlist = `100.64.0.0/10` + localhost; TLS on 7743; leaf SAN = `139.99.209.235` only, §3), the API answers 403 from the host and from a public source. Both legs dial the CERTIFIED name and move the socket with `--connect-to` (a `--resolve`/URL to another IP would fail hostname verification — the SAN is an IP SAN for 139.99.209.235 and nothing else) | host leg: `pct exec 100 -- cat /data/runtime/ca/ca.crt > /tmp/ca.crt` then `ssh root@10.10.10.1 'curl -s -o /dev/null -w "%{http_code}" https://139.99.209.235:7743/api/v1/health --connect-to 139.99.209.235:7743:10.10.10.100:7743 --cacert /tmp/ca.crt'` → `403` (URL/SNI/cert name = 139.99.209.235, socket = 10.10.10.100:7743, server sees source 10.10.10.1, no longer in the list); public leg from Hetzner: `curl -s -o /dev/null -w '%{http_code}' https://139.99.209.235/api/v1/health --cacert /tmp/ca.crt` → `403`. **A tailnet 200 leg is NOT asserted here** — there is no inbound path from the tailnet to 7743 at design_sha (tailscale0 carries no DNAT rule for 7743 — §9.3 item 3a), so the 100.64.0.0/10 entry is proven by a unit test instead: A5e |
| A5d | `--trusted-proxy-cidr 10.10.10.1` restores header trust ONLY for a peer in that range and logs no `ignoring` line | `go test ./internal/server -run 'TestP33_05_TrustedProxy' -count=1` |
| A5e | the tailnet entry of the target allowlist is real and the vacuous ones are gone: with `--allowed-cidr 100.64.0.0/10`, a request whose RemoteAddr is `100.64.0.7` is admitted and one from `10.10.10.1` or `172.17.0.1` is 403 — this is the only live proof of the `100.64.0.0/10` entry while the tailnet has no inbound path to 7743 (§9.3) | `go test ./internal/server -run 'TestP33_05_AllowlistTailnetOnly' -count=1` → `ok` (3 sub-cases: `100.64.0.7` 200, `10.10.10.1` 403, `172.17.0.1` 403) |

---

## 6. Transition — plaintext 7701 during rollout, and what closes 80/443

The cut is staged because the fleet is live on `ws://` today (P33-01 §2) and one listener cannot be
TLS and plaintext at once (server.go:809 vs :895). Each step is reversible in one command; each step
has a gate that must be measured before the next.

| step | change (what) | owner | gate to pass before the next step |
|---|---|---|---|
| **T0 — measure** | no change | operator (read-only probe) | MEASURED by P33-03: the CT100 argv passes `--ca-dir /data/runtime/ca` and no `--cert-file`/`--key-file`; `ls -l /data/runtime/ca` (CA files present?); `pct exec 100 -- docker ps --format '{{.Names}}'` → `operator-op01-probe-1-v12013`; registry live-agent count and which are embedded builds (`configB64 != ""`) |
| **T1 — open the TLS doorway beside plaintext** | compose Cmd adds `--tls-posture require --tls-dir /data/runtime/tls --tls-host 139.99.209.235 --tls-addr 0.0.0.0:7743 --tls-transition` (keeps the existing `--ca-dir /data/runtime/ca` and `--addr 0.0.0.0:7701`); publish `7743:7743` (compose:59-60 beside 7701); host: replace the 443→7701 DNAT with `iptables -t nat -A PREROUTING -i vmbr0 -p tcp --dport 443 -j DNAT --to-destination 10.10.10.100:7743`; **code default**: `cmd/probe/serve.go:41` `--allowed-cidr` default becomes `100.64.0.0/10` (the live Cmd still passes the explicit old string until T4, so the default change is inert until then) | coder (flags, leaf issuance, A2e, `serve.go:41` default) then operator (compose + one host rule) | A1-in-T1-config (below): `curl -s -o /dev/null -w '%{http_code}' https://139.99.209.235/api/v1/health --cacert /tmp/ca.crt` → `200`; `curl -s -o /dev/null -w '%{http_code}' http://139.99.209.235:7701/health` → `200` (plaintext still up, transition running); `curl -s -o /dev/null -w '%{http_code}' http://139.99.209.235:443/health` → `000` |
| **T2 — agents move to wss + ca_pem** | rebuild/re-enroll the fleet: built agents get `server: wss://139.99.209.235:443/ws` and `ca_pem` (§4); no server change | operator | from the server log: `pct exec 100 -- docker logs --since 24h operator-op01-probe-1-v12013 2>&1 \| grep -c 'TLS'` ≥ live agent count; one agent's `configB64` decoded in a throwaway Go test yields `ca_pem` with `BEGIN CERTIFICATE` (`grep -c` → 1) |
| **T3 — close 80 and 7703** | host: delete the DNAT rules `-i vmbr0 --dport 80 → 10.10.10.100:7701` and `-i vmbr0 --dport 7703 → 10.10.10.100:7703` (P33-01 §1 rules 3 and 2) | operator (falke-ovh iptables) | from Hetzner: `curl -s -m 6 -o /dev/null -w '%{http_code}' http://139.99.209.235:80/health` → `000`; same on `:7703` → `000` |
| **T4 — close the plaintext doorway, the SNAT, and the vacuous CIDR entries** | compose Cmd: remove `--tls-transition` (and `--tls-addr` may stay: TLS on 7743, `--addr` no longer opened); **change `--allowed-cidr 100.64.0.0/10,10.10.10.0/24,172.16.0.0/12` → `--allowed-cidr 100.64.0.0/10`** (§5.2, §7 D-6); drop the `7701:7701` publish (compose:59-60); healthcheck (compose:114) → `curl -sf --cacert /data/runtime/ca/ca.crt https://localhost:7743/api/v1/health`; host: delete the two 7701 DNAT rules (vmbr0:7701, vmbr1:7701) and delete `-A POSTROUTING -d 10.10.10.100/32 -p tcp --dport 7701 -j MASQUERADE` (the §5.2 rule — this is the ONE step that deletes it) | operator (host + compose, incl. the `--allowed-cidr` value) · coder (healthcheck line) | `curl -s -o /dev/null -w '%{http_code}' http://139.99.209.235:7701/health` → `000`; `pct exec 100 -- ss -ltnp \| grep -c ':7701'` → `0` and `grep -c ':7743'` → `1`; **A5c** (host `403`, public `403` — the two legs that exist at T4) and A5e; A5b passes (RemoteAddr is the real client, NOT 10.10.10.1 / 172.x); `pct exec 100 -- docker inspect --format '{{json .Config.Cmd}}' operator-op01-probe-1-v12013 \| grep -c '100.64.0.0/10'` → `1` and `grep -c '10.10.10.0/24\|172.16.0.0/12'` → `0`; `curl -s -H "Authorization: Bearer $TOKEN" https://139.99.209.235/api/v1/settings --cacert /tmp/ca.crt \| jq -r .tls.state` → `require_tls`; `docker inspect --format '{{.State.Health.Status}}' operator-op01-probe-1-v12013` → `healthy` |
| **T5 — end-state proof (no change)** | no change; run the P33-01 §4 XFF matrix against the TLS doorway and prove no plaintext path remains | operator (probe) | `X-Forwarded-For: 10.10.10.5` from Hetzner → `403`; `X-Forwarded-For: 8.8.8.8` → `403`; no header from a public IP → `403`; `pct exec 100 -- docker logs --since 24h operator-op01-probe-1-v12013 2>&1 \| grep -c '\[ws\] plaintext upgrade'` → `0`; `curl http://139.99.209.235/health` → `000` |

**Who closes 80/443, and what proves it.** 80 and 443 are closed by the **host firewall owner (operator,
falke-ovh iptables)** — not by the probe image. 443 is rewritten to the TLS port at **T1** (it never
closes; it stops being plaintext), 80 is deleted at **T3**, and both proofs are Hetzner-vantage curls
whose `%{http_code}` is `000` (T1 gate for 443-plaintext, T3 gate for 80). 7703 (dangling) closes in the
same T3 change. 7701 (plaintext) and the dport-7701 MASQUERADE rule close at **T4**, one step, and the
proof is the T4 gate above.

Ordering rule that makes T3 safe: 80 and 7703 close only after T1 proved 443 is TLS (a plaintext 80 is a
bypass of a TLS-only 443 — an attacker takes the ws:// path he can still reach). **The exposure window is
named, not glossed (N1): from T1 until T3, 80 is still DNATed to plaintext 7701, so the public plaintext
path exists for the whole T1→T3 interval and not only "after T1"; 7701 itself stays plaintext until T4.
That is why T3 follows T1 in the same operator session — the gate it must pass is the T1 gate, and the
window closes the moment the 80 rule is deleted.** T4 removes the
plaintext listener only after every live agent is on `wss://` (gate: the count of plaintext `/ws`
upgrades in the server log over 24h is the criterion; the design adds one counter line for it —
`[ws] plaintext upgrade from %s` — so the gate is a `grep -c`, not an opinion).

**Acceptance**

| id | what a coder unit must prove | command / expected |
|---|---|---|
| A6a | the server logs `[ws] plaintext upgrade from <ip>` for every non-TLS `/ws` upgrade and NOT for TLS ones; after T4 the count is 0 | `go test ./internal/server -run 'TestP33_06_PlaintextUpgradeLine' -count=1` → `ok`; live at T4/T5: `pct exec 100 -- docker logs --since 24h operator-op01-probe-1-v12013 2>&1 \| grep -c '\[ws\] plaintext upgrade'` → `0` |
| A6b | the healthcheck in compose works over TLS with the CA (`--cacert`), exit 0 | `pct exec 100 -- docker inspect --format '{{.State.Health.Status}}' operator-op01-probe-1-v12013` → `healthy` after T4 |
| A6c | end state: no plaintext listener, one TLS listener, and the closed doorways answer nothing | `pct exec 100 -- ss -ltnp \| grep -c ':7701'` → `0`; `pct exec 100 -- ss -ltnp \| grep -c ':7743'` → `1`; Hetzner: `curl -s -o /dev/null -w '%{http_code}' http://139.99.209.235/health` → `000`, `curl -s -o /dev/null -w '%{http_code}' http://139.99.209.235:80/health` → `000` |
| A6d | the flags cannot be left on silently: `--tls-transition` + `--tls-posture off` → exit 1; `--tls-addr` + `--tls-posture off` → exit 1; `--tls-transition` with no `--tls-addr` under require → exit 1 | three runs of `probe serve …`; each `echo $?` → `1`; stderr contains `--tls-addr requires --tls-posture require` (both off-cases) and `--tls-transition requires --tls-addr` (third) |

---

## 7. Decision log

| id | decision | why | cost accepted |
|---|---|---|---|
| D-1 | TLS terminates in the probe server (`StartTLS`, server.go:895), no reverse proxy | one listener, one mux (server.go:781), one middleware chain (:947-953); client already speaks wss (websocket.go:99); a proxy covers 2 of 7 doorways and adds a second TLS surface | no ACME/public CA; operators must carry the server CA (D-4). A public CA later changes only the RootCAs source |
| D-2 | `--tls-posture off\|require`, validated in `internal/server`, default `off`; refusal set = §2 causes (a)-(d) (a bad leaf is re-issued, never its own refusal); `require` + explicit `--ca-dir` + no leaf STARTS and issues | today's "two optional flags" cannot express "must be TLS": half a pair is silent plaintext (serve.go:204) and the state says `ok_plain_http` (settings_api.go:63) | one new flag on both entrypoints; `off` keeps every existing deployment byte-behavioural (N4) |
| D-3 | server leaf issued by the existing CA (`CAManager`), 90d, ECDSA P-256, SANs from `--tls-host`; CA 10y; both under the volume | reuses the CA that already exists (enrollment.go:185-273) and the volume that already exists (compose:102-103); no operator openssl step | CA rotation invalidates every embedded CA copy (D-4) |
| D-3b | under `require`, an unset `--ca-dir` OR a `--ca-dir`/`--tls-dir` resolving under `/tmp`, `/var/tmp` or `os.TempDir()` is a boot refusal | the default is `/tmp/probe-ca` (serve.go:123) — the seal-key lesson (servers.go:572): a key under `/tmp` is container-layer and dies on recreate, silently re-minting a CA | one explicit flag on every deployment that wants TLS |
| D-4 | CA travels as `ca_pem` (PEM bytes) in the agent config; `cert` (path) stays; new `protocol.TLSConfigForPEM`; builder must emit `ca_pem` for `wss://` or fail the build | an embedded single-EXE agent (probe-client/main.go:134) has no file to point at; the builder today emits no TLS field at all (builder.go:380-407) | one new config field on both schemas; CA rotation ⇒ rebuild |
| D-4b | no TOFU, no skip-verify in the PEM path; a CA/SAN/expiry failure is a POLICY class verdict (no failover hop) | P19-01 removed silent skip-verify (websocket.go:76); P32-02 §2.2 already classifies TLS verification failure as policy | an embedded agent with a stale CA stops instead of hopping — intentional |
| D-5 | `clientIP` ignores `X-Forwarded-For` unless the peer is in `--trusted-proxy-cidr` (default empty) | the header is caller-set (P33-01 §4); measured 403/200 flip on one header value | a real proxy deployment must set the flag — none exists today |
| D-6 | delete the dport-7701 MASQUERADE rule on the host (at T4, §6) and drop BOTH vacuous entries `10.10.10.0/24` and `172.16.0.0/12` from `--allowed-cidr`; target allowlist = `100.64.0.0/10` + localhost | with SNAT in place every external request is 10.10.10.1 ∈ the list (P33-01 §5); and server.go:705-706 forbids 172.16.0.0/12 by name because Docker NAT makes external requests appear from it — CT100 publishes through docker-proxy (P33-01R §1) | a host change and one routing risk (A5b measures it at T4; §9.2 keeps the fallback) |
| D-7 | staged cutover T0→T5, one change per step, owner per step; `--tls-transition` is the only plaintext allowance; a `[ws] plaintext upgrade` log line is the T4 gate | one listener cannot be TLS and plaintext (server.go:809/:895); the gate must be a count, not a judgement | one boolean flag and one log line |

---

## 8. Site map for the coder (file:line at c406af2)

| site | change |
|---|---|
| `internal/server/server.go:661-672` (beside `ValidateTokenTTL`) | NEW `ValidateTLSPosture(posture string, certFile, keyFile string, caDir, tlsDir string, caDirExplicit, transition, tlsAddrSet bool) error` — the one rule both entrypoints call; the temporary-path check lives here too |
| **`cmd/probe/serve.go:204`** (the listener gate — F4) | `useTLS := *certFile != "" && *keyFile != ""` → **`useTLS := posture == "require" \|\| (*certFile != "" && *keyFile != "")`**, and the resolved pair fed into the TLS constructor: when `useTLS` is true the call at `:215` (`NewServerWithTLSRateLimit`) receives the resolved leaf paths (`--cert-file/--key-file`, or the CA-issued `server.crt/server.key` from `--tls-dir`), never the empty flag pair. The `:217` (`NewServerWithRateLimit`) branch is reachable only when `posture == "off"` and the pair is empty. Without this line a `require` server with a CA leaf still starts plaintext — this is the gate, the validator is only the refusal |
| **`cmd/probe-server/main.go:217`** (the same gate on the other entrypoint) | same expression, same constructor at `:228`; the `:230` plaintext branch only under `off` |
| `cmd/probe/serve.go:27-29, :35, :41, :119-123, :199-215` | add `--tls-posture`, `--tls-addr`, `--tls-dir`, `--tls-host`, `--tls-transition`, `--trusted-proxy-cidr`; call the validator before any listener; refuse the `/tmp` ca-dir path under require |
| `cmd/probe-server/main.go:32-34, :40, :104, :135-139` | same flags and same validator (parity with `serve.go`) |
| `internal/server/server.go:522-538, :895-979` | `NewServerWithTLS*` already carries cert/key/clientCA; add leaf resolution (`--tls-dir`, issue/renew via CA) and the two-listener case (`--tls-addr` + `--tls-transition`: TLS on `--tls-addr`, plaintext on `--addr`, both `http.Server` instances from one `registerRoutes`) |
| `internal/server/enrollment.go:185-273` | NEW `IssueServerCert(sans []string) (certPEM, keyPEM []byte, err error)` on `CAManager`; log line with the CA public sha256/serial in `loadOrGenerate` |
| `internal/server/settings_api.go:60-69, :92-100, :137-143` | posture in `tlsStateFor`; state strings `require_tls`, `transition`, `ok_plain_http` (unchanged for off) |
| `internal/server/server.go:718-734` (clientIP), `:758-777` (middleware), `:680-714` (SetAllowedCIDR) + `cmd/probe/serve.go:41` default | `--trusted-proxy-cidr`; XFF only from a trusted peer; the `ignoring X-Forwarded-For` log line; the `--allowed-cidr` default and the live Cmd become `100.64.0.0/10` (drop `10.10.10.0/24` and `172.16.0.0/12`) |
| `internal/protocol/websocket.go:55-77, :86-112` | NEW `TLSConfigForPEM([]byte)`; `Dial` resolution order `ca_pem` → `cert` → P19-01 fail/opt-out |
| `cmd/probe-client/main.go:137-169, :420` · `cmd/probe/connect.go:40-44, :189-224` | `CAPEM string \`json:"ca_pem"\`` on both schemas; `agent.Config.CAPEM` beside `CertPath` (agent.go:151) |
| `internal/server/builder.go:380-407` | `configMap["ca_pem"]` from `CACertPEM()`; `server` becomes `wss://…`; `cert` is never emitted into `configB64`; build FAILS when `wss` and no CA |
| `internal/server/enrollment.go:219-231` (`SignAgentCert` — the no-precedent site) | the new `IssueServerCert` sets `IPAddresses` for IP-parsing `--tls-host` values and `DNSNames` otherwise (§3 SAN table) — do not copy `SignAgentCert`, it sets neither |
| `internal/agent/agent.go:543` | pass the PEM to `Dial` (the single dial site) |
| `docker-compose.yml:59-60, :69-109, :114` | publish 7743 during transition; `--tls-*` flags; healthcheck over TLS with `--cacert` at T4 |
| host (falke-ovh iptables, owner: operator) | T1 DNAT 443→7743; T3 delete 80, 7703; T4 delete 7701 ×2 and the dport-7701 MASQUERADE (the only step that deletes it) |

---

## 9. Open items (UNMEASURED — a coder unit must not assume these)

1. **Live `--ca-dir` — MEASURED by P33-03, closed.** The full CT100 Cmd passes `--ca-dir
   /data/runtime/ca` and no `--cert-file`/`--key-file` (`serve --addr 0.0.0.0:7701 --token ***
   --admin-password *** --allowed-cidr 100.64.0.0/10,10.10.10.0/24,172.16.0.0/12 --require-api-auth
   --token-ttl 0 --allow-disabled-token-ttl --e2e=true --registry /data/runtime/registry.json …
   --ca-dir /data/runtime/ca --audit-log /data/logs/audit.jsonl --flows-path /data/runtime/flows.json
   --blacklist-cidr ""`). So §2 cause (a) does not fire at T1; the CA directory exists on the volume.
2. **Host return path after removing the dport-7701 MASQUERADE rule** (§5.2, deleted at T4): P33-01 measured the SNAT
   mechanism, not the no-SNAT path. A5b is the measuring cell; if replies do not return, the fallback is
   D-5 only (guard uses RemoteAddr, which stays 10.10.10.1) and the public API must close by DNAT
   rather than by CIDR — named here so the design is not treated as proven on this point. A 172.x
   outcome fails A5b and is NOT a reason to restore `172.16.0.0/12` (§5.2).
3. **Tailnet doorways** (tailscale0 9223, 9130:9140 → bare 10.10.10.100): non-probe services, not this
   listener, not covered by this TLS design; P33-01 §7 also leaves `ts-postrouting` (mark 0x40000)
   unmeasured. Out of scope, named so the boundary is explicit.
   **3a. Tailnet path to the TLS listener — UNMEASURED, no inbound path exists at design_sha (P33-03S F1).**
   The tailscale0 DNAT rules on falke-ovh are 9223 and 9130:9140 only (P33-01 §1 D5/D6, §0 line 29);
   there is no rule for 443 or 7743, and the container's published port lives at 10.10.10.100:7743 inside
   CT100 where the tailnet cannot reach it. **No tailnet DNAT means no tailnet reach** — a tailnet peer
   dialling the host's tailnet address on 7743 hits a host port with nothing behind it, and the earlier
   "direct dial" reading of this absence was wrong (struck in rework r3). Consequence, stated plainly:
   the `100.64.0.0/10` entry in the target allowlist (§5.2) has **no live client** until an inbound path
   exists; it is proven by unit test A5e, not by a live request, and **no tailnet 200 leg is asserted in
   A5c**. To make the tailnet 200 leg real later, one of two owned changes is needed and neither is in
   this cutover: (a) a host rule `iptables -t nat -A PREROUTING -i tailscale0 -p tcp --dport 7743 -j DNAT
   --to-destination 10.10.10.100:7743` (owner: operator, falke-ovh iptables) — with it the tailnet leg
   becomes `curl https://139.99.209.235:7743/api/v1/health --connect-to 139.99.209.235:7743:<TSIP>:7743
   --cacert ca.crt` from a tailnet host (the source seen by the server is the peer's 100.x address, in
   the list) → 200; or (b) add `<TSIP>` to `--tls-host` at T4 (also requires (a) for reach). Until then
   the tailnet reachability claim is open and tracked here, not asserted in an acceptance row.
4. **mTLS**: `--client-ca` and `RequireAndVerifyClientCert` exist (server.go:930-941) and agent
   `clientCert`/`clientKey` fields exist (probe-client/main.go:148-149). Not used: the design takes
   server-auth TLS + the existing `--require-api-auth` token + the E2E layer (ws frames) as the posture
   for this milestone. Adding mTLS later is additive (`--client-ca` + `clientCert` in the same config
   map as `ca_pem`).
5. **Public tokenless endpoints** (`/health`, `/api/v1/health`, `/`, `/openapi.json`) stay tokenless
   under TLS; whether to gate them is an exposure decision for a separate unit, not a TLS one.
6. **`PROBE_TLS_SKIP_VERIFY`**: still honoured in the `cert` path (websocket.go:71-75) and absent from
   the `ca_pem` path (D-4). The server cannot detect a client that skips verification; the setting is
   the client's own risk and stays logged on the client side.

---

## 10. Rework r1 — P33-03 F1-F5, change table

Gate: `/opt/data/tmp/probe123/P33/P33_03.md` (14949 B, commit 2716e66), verdict FIX-FIRST, F1-F5. Every
row below is a change made IN THIS FILE; section numbers are this file's own.

| id | gate finding | section changed | change made (quoted) | method | verdict |
|---|---|---|---|---|---|
| F1 | §2 D-2 / §3 / A2b contradiction: `require` + explicit `--ca-dir` + no leaf | §2 D-2 row, §2 error block, §3 leaf row, §3 D-3b, A2b, A3b | §2 D-2 now states the resolution order "**(1)** both `--cert-file` AND `--key-file` given → those files are used; **(2)** else `--ca-dir` given explicitly → … the leaf is issued/renewed under `--tls-dir` …; **(3)** else **refuse to start**", and "**`require` + explicit `--ca-dir` + no leaf STARTS and issues** (A3a) — the refusal is the absent `--ca-dir`, never an empty one." A2b runs cause (a) with `unset PROBE_CA_DIR` and no `--ca-dir` → exit 1 `no certificate`, and cause (c) `--ca-dir /tmp/x` → exit 1 `is a temporary path`. `/tmp/*` stated as its own refusal: "A `/tmp/* --ca-dir` (or `/var/tmp/*`, or the OS temp dir) is ITSELF a refusal under `require` (cause c), not only an absent flag" | read-back of the three sections | addressed |
| F2 | §4 precedence stated twice in opposite orders | §4 field table + new precedence paragraph + `Dial` paragraph, A4c | "**Precedence, stated once:** `ca_pem` → `cert` → the P19-01 rule"; table column now reads "**1st** — used whenever present, even if `cert` is also set" / "**2nd** — used when `ca_pem` is empty"; builder: "it emits `ca_pem` and NEVER emits `cert`" | read-back + A4c sub-case | addressed |
| F3 | §5.2 keeps `172.16.0.0/12`; MASQUERADE deletion has no fixed step | §5.2 allowlist table + new par., §5.2 MASQUERADE para, §6 T4 change+owner column, §7 D-6, §8 host row, A5b, A5c, §9.2 | "the target allowlist is `100.64.0.0/10` (tailnet operators) plus the localhost ranges … and nothing else"; 172.16.0.0/12 dropped with the code's own comment quoted (server.go:705-706) and "Retention is NOT made conditional on A5b"; the MASQUERADE rule is "at **T4** and only T4 (§6 — the step is named once, in T4's change column, and nowhere else)" and T4's change column now lists it | read-back + §6 table | addressed |
| F4 | §8 misses the `useTLS` gate; `--tls-addr` without `--tls-transition` undefined | §8 site map (new bold rows), §2 listener table, A2e, A1 | §8: "**`cmd/probe/serve.go:204`** (the listener gate — F4) `useTLS := *certFile != "" && *keyFile != ""` → **`useTLS := posture == "require" || (*certFile != "" && *keyFile != "")`**, and the resolved pair fed into the TLS constructor"; same for `main.go:217`; §2 listener table row "`require` / `X` / absent / ONE TLS listener on `X`; `--addr` is NOT opened"; new A2e starts `require` + `--ca-dir` + no `--cert-file` and expects `ss -ltn … 17702 → 1` + `Protocol: TLSv1.3` | read-back + A2e | addressed |
| F5 | §3 SAN type unspecified; A3a check passes on `DNS:139.99.209.235` | §3 SAN paragraph + new type table, A3a | "parses as an IP (`net.ParseIP(v) != nil`) → `x509.Certificate.IPAddresses` … anything else → `x509.Certificate.DNSNames`"; A3a now asserts `grep -c 'IP Address:139.99.209.235'` → `1` AND `grep -c 'DNS:139.99.209.235'` → `0` AND a Go `cert.VerifyHostname("139.99.209.235") == nil` sub-case | read-back + A3a | addressed |

**Reconciled sentences (R2) — the rule, once each:**

- postures/refusal: "`(1)` … `(2)` … `(3)` else **refuse to start**"; "`require` + explicit `--ca-dir` + no leaf STARTS and issues"; "`require` / `X` / absent / ONE TLS listener on `X`; `--addr` is NOT opened".
- CA path: "A `/tmp/* --ca-dir` (or `/var/tmp/*`, or the OS temp dir) is ITSELF a refusal under `require` (cause c), not only an absent flag."
- CA source: "**Precedence, stated once:** `ca_pem` → `cert` → the P19-01 rule".
- allowlist: "the target allowlist is `100.64.0.0/10` (tailnet operators) plus the localhost ranges the code appends itself (server.go:707-712), and nothing else."
- host change: "at **T4** and only T4 (§6 — the step is named once, in T4's change column, and nowhere else)".
- listener gate: "`useTLS := posture == "require" || (*certFile != "" && *keyFile != "")`" (§8, both entrypoints), echoed by A2e.

**Acceptance items of this rework**

| item | method | verdict |
|---|---|---|
| R1 F1-F5 addressed with section cited | the table above (section column + quoted change) | 5/5 |
| R2 no rule stated twice in opposite orders | "Reconciled sentences" list: one sentence per rule, quoted from the section that owns it | met — §4 table and paragraph now carry the same order; §5.2 drops 172.16/12 unconditionally; T4 is the single MASQUERADE step |
| R3 every A* row is a runnable command or a named test with a quoted expected output | all rows rewritten as `go test -run '…'` or a curl/openssl/ss/stat command with `→ <literal>`; A0 records the local-pipe convention; A3d and A5c now carry full commands; A1 names its two configurations | met |
| R4 T0-T5: one change per step, one owner column, proof for who closes 80/443 | §6 table now has an `owner` column and a "Who closes 80/443, and what proves it" paragraph: host firewall owner = operator, 443 rewritten at T1, 80 deleted at T3, proofs = Hetzner `%{http_code}` → `000` | met |
| R5 header | `verdict: NEEDS-REVIEW`, `reviewed_by: pending-P33-03R`, `verdict_sha_of_head: 969f3fd (graded by P33-03; rework r1 commits on top — new main sha in the close report)` | met |

### Rework r2 — P33-03R F1-F4 (gate /opt/data/tmp/probe123/P33/P33_03R.md, 12439 B, commit 869b21f, verdict FIX-FIRST)

| id | gate finding | section changed | change made (quoted) | method | verdict |
|---|---|---|---|---|---|
| F1 | §2 line 155-157 said the live container would REFUSE under `require` for cause (a) | §2 "Default is `off`" paragraph (was lines 155-157) | rewritten: "under `require` it would take resolution step **(2)** — the CA loads and a leaf is issued under `--tls-dir` — and it would START, not refuse. No refusal cause fires at the live config. The default stays `off` because switching the posture is an operator act (§6 T1), never a silent change" | read-back against §3 D-3b and §9.1 | addressed |
| F2 | `--allowed-cidr` edit had no T-step and no owner; `serve.go:41` default unscheduled | §6 T1 change + owner, §6 T4 change + owner + gate, §5.2 allowlist paragraph | T4 change column: "**change `--allowed-cidr 100.64.0.0/10,10.10.10.0/24,172.16.0.0/12` → `--allowed-cidr 100.64.0.0/10`** (§5.2, §7 D-6)"; T4 owner "operator (host + compose, incl. the `--allowed-cidr` value)"; T4 gate adds "**A5c** (host `403`, public `403`, tailnet `200`)" plus `docker inspect --format '{{json .Config.Cmd}}' … \| grep -c '100.64.0.0/10'` → `1` and `grep -c '10.10.10.0/24\|172.16.0.0/12'` → `0`; T1 change column adds "**code default**: `cmd/probe/serve.go:41` `--allowed-cidr` default becomes `100.64.0.0/10` (the live Cmd still passes the explicit old string until T4, so the default change is inert until then)" with owner "coder (… `serve.go:41` default)"; §5.2: "**Scheduled and owned (P33-03R F2):** the live value becomes `--allowed-cidr 100.64.0.0/10` in **T4**'s compose Cmd (owner: operator) … the code default at `cmd/probe/serve.go:41` becomes `100.64.0.0/10` in **T1**'s coder change" | read-back of §6 table | addressed |
| F3 | A5c not runnable (plain `http://` to a TLS listener; tailnet leg had no address and no command) | A5c row (§5.2 acceptance) | all three legs HTTPS: host leg "`pct exec 100 -- cat /data/runtime/ca/ca.crt > /tmp/ca.crt` then `ssh root@10.10.10.1 'curl -s -o /dev/null -w \"%{http_code}\" https://10.10.10.100:7743/api/v1/health --cacert /tmp/ca.crt'` → `403`"; public leg unchanged (`https://139.99.209.235/api/v1/health --cacert /tmp/ca.crt` → `403`); tailnet leg now names the address and the command: "`ssh root@10.10.10.1 'tailscale ip -4'` → `<TSIP>` (100.x.y.z), then from a tailnet host `curl -s -o /dev/null -w '%{http_code}' https://<TSIP>:7743/api/v1/health --cacert ca.crt` → `200`", **SUPERSEDED by rework r3 (P33-03S F1 row below): the tailnet parenthetical was a reversed reading of §0 line 29 and is struck** | read-back + §10 R3 restated | addressed |
| F4 | §2 cause (e) (refuse on unreadable leaf) contradicted §3 rotation (re-issue on unreadable leaf) | §2 D-2 row (causes), §2 error block, §3 leaf row (holder + rotation columns) | cause (e) deleted; cause (d) owns it: "(d) CA init or leaf ISSUANCE failed — unwritable `--ca-dir`/`--tls-dir`, malformed or unreadable `ca.key`/`ca.crt`, or an existing leaf that is unreadable / not a certificate and whose RE-ISSUE failed. **A bad leaf is never its own refusal**: a leaf that is missing, unreadable, malformed, past `NotAfter`, or signed by a superseded CA is re-issued from the CA at startup (§3, A3c); the refusal is cause (d) only when that re-issue cannot be written."; error string now "`leaf <path> unusable and re-issue failed: <err> — refusing to serve plaintext`"; §3 rotation column: "**re-issue from the CA** (the ONLY recovery; never refuse on the old leaf) … If the re-issue cannot be written, that is a boot refusal of §2 cause (d) — there is no separate \"unreadable leaf\" refusal" | read-back of §2 and §3 | addressed |
| N1-N5 | ordering-window wording, `$RUN`/`$CA` undefined, A1(ii) pointer, cause (c) scope, §3 note | §6 ordering paragraph, A0, A1(ii), §2 cause (c), §3 D-3b | ordering paragraph now states the window: "from T1 until T3, 80 is still DNATed to plaintext 7701, so the public plaintext path exists for the whole T1→T3 interval"; A0 defines "`RUN=$(mktemp -d /opt/data/profiles/architect/cache/scratch/p33run.XXXX)` … `CA=$RUN/ca/ca.crt`, `TOKEN` = the instance's `--token` value"; A1(ii) now points at "the §6 T1 gate row"; cause (c) now reads "evaluated ONLY when the CA is the certificate source, i.e. under step (2); a `--cert-file`/`--key-file` pair with a stray `--ca-dir /tmp/x` is not refused by (c)" | read-back | addressed |

**Reconciled sentences (r2 R2) — one statement per question:**

- live config under `require`: "the live container … PASSES `--ca-dir /data/runtime/ca` …, so under `require` it would take resolution step **(2)** … and it would START, not refuse" (§2) · "this refusal does not fire at T1" (§3 D-3b — kept, N5 satisfied: its antecedent is now the absent-`--ca-dir` refusal, not a refusal that fires) · "So §2 cause (a) does not fire at T1" (§9.1). Three sections, one answer.
- allowlist: "the target allowlist is `100.64.0.0/10` … and nothing else" (§5.2) · "the live value becomes `--allowed-cidr 100.64.0.0/10` in **T4**'s compose Cmd (owner: operator)" (§5.2) · T4 change column and T4 gate (§6) · D-6 (§7) · §8 row. One value, one step, one owner.
- bad leaf: "**A bad leaf is never its own refusal** … the refusal is cause (d) only when that re-issue cannot be written" (§2) · "**re-issue from the CA** (the ONLY recovery; never refuse on the old leaf)" (§3). No surviving "refuse on an unreadable leaf" text.
- A5c: one scheme (https, `--cacert`) on every leg; the tailnet leg is withdrawn in rework r3 and moved to §9.3 item 3a as UNMEASURED.

**Acceptance items of rework r2**

| item | method | verdict |
|---|---|---|
| R1 each of the four findings addressed with the exact section changed | the r2 table above (id → section → quoted change) | 4/4 |
| R2 §2 / §3 / §9.1 re-read for consistency, reconciled sentences quoted | "Reconciled sentences (r2 R2)" above | met — F1's sentence now agrees with §3 D-3b and §9.1 |
| R3 grep of the design for `refuse` / `re-issue` / `allowed-cidr` shows no surviving contradiction | r2 grep: one rule per question; the only remaining refusal causes are (a)-(d), and "unreadable" appears only beside re-issue / cause (d) | met |
| R4 §10 change table has one row per rework | this r2 table (F1, F2, F3, F4 + the N-notes row) | met |
| R5 header | `reviewed_by: pending-P33-03R2`, `verdict: NEEDS-REVIEW`, `verdict_sha_of_head: 79e368d (graded by P33-03R; rework r2 commits on top — new main sha in the close report)` | met |

### Rework r3 — P33-03S F1 (gate /opt/data/tmp/probe123/P33/P33_03S.md, 9326 B, commit 650b2af, verdict FIX-FIRST)

**Chosen option: (ii) — the leaf stays `139.99.209.235` only; A5c dials the certified name and moves the
socket with `--connect-to`; the tailnet 200 leg is withdrawn from A5c and recorded as UNMEASURED
(§9.3 item 3a), with the two owned changes that would make it real named there and neither scheduled
in this cutover.** No SAN is added, no CN is invented, and no acceptance row asserts a code it cannot
produce.

| id | gate finding | section changed | change made (quoted) | method | verdict |
|---|---|---|---|---|---|
| F1 | A5c host and tailnet legs fail hostname verification (SAN = `139.99.209.235` only) and the tailnet leg has no inbound path; the r2 parenthetical read the absent tailscale0 DNAT backwards | §3 SAN paragraph, A5c, new A5e, §6 T4 gate, §9.3 new item 3a, §1 item 5, §5.2 allowlist paragraph, r2 row neutralised | §3: "The leaf therefore carries **one** identity: `139.99.209.235` … any operator leg that must reach the listener by a different address either adds that address to `--tls-host` … or keeps the certified name and moves only the socket with `curl --connect-to 139.99.209.235:7743:<dial-ip>:7743` (A5c) — never a bare HTTPS request to an uncertified IP"; A5c host leg: "`ssh root@10.10.10.1 'curl -s -o /dev/null -w \"%{http_code}\" https://139.99.209.235:7743/api/v1/health --connect-to 139.99.209.235:7743:10.10.10.100:7743 --cacert /tmp/ca.crt'` → `403` (URL/SNI/cert name = 139.99.209.235, socket = 10.10.10.100:7743, server sees source 10.10.10.1, no longer in the list)"; A5c now says "**A tailnet 200 leg is NOT asserted here**" and points at A5e; A5e new: `go test ./internal/server -run 'TestP33_05_AllowlistTailnetOnly' -count=1` → `ok` (3 sub-cases `100.64.0.7` 200, `10.10.10.1` 403, `172.17.0.1` 403); T4 gate: "**A5c** (host `403`, public `403` — the two legs that exist at T4) and A5e"; §9.3 item 3a: "**No tailnet DNAT means no tailnet reach** … the earlier \"direct dial\" reading of this absence was wrong (struck in rework r3)" | read-back of §3, A5c, A5e, §9.3 against §0 line 29 and P33-01 §1 D5/D6 | addressed |

**Reconciled sentences (r3 R2) — SAN, `--tls-host`, A5c and §9.3 say one thing:**

- SAN / `--tls-host`: §3 "the leaf carries **one** identity: `139.99.209.235`" · T1 line 387 `--tls-host 139.99.209.235` (the only `--tls-host` in the cutover) · T4 adds no `--tls-host` · §3 rule "parses as an IP → `x509.Certificate.IPAddresses`". One value, one place.
- dialling: §3 "keeps the certified name and moves only the socket with `curl --connect-to …`" · A5c host leg `--connect-to 139.99.209.235:7743:10.10.10.100:7743` · A5c public leg `https://139.99.209.235/…` (no `--connect-to` needed: the URL is the certified IP) · §9.3 item 3a "(a) … the tailnet leg becomes `curl https://139.99.209.235:7743/api/v1/health --connect-to 139.99.209.235:7743:<TSIP>:7743 --cacert ca.crt`". One dialling rule on every leg that exists.
- tailnet: §9.3 item 3a "**no tailnet 200 leg is asserted in A5c**" · A5c "**A tailnet 200 leg is NOT asserted here**" · T4 gate "**A5c** (host `403`, public `403` — the two legs that exist at T4) and A5e" · §5.2 "the `100.64.0.0/10` entry has no live client … proven by unit test A5e". No row asserts a tailnet code.
- the reversed reading: grep `no tailscale0 DNAT` → the struck sentence is gone; §9.3 item 3a states "**No tailnet DNAT means no tailnet reach**"; §0 item 4 and §1 item 5 say the same.

**Acceptance items of rework r3**

| item | method | verdict |
|---|---|---|
| R1 F1 answered with the chosen option named | "**Chosen option: (ii)**" paragraph above | met — option (ii), leaf unchanged, tailnet leg withdrawn to §9.3 item 3a |
| R2 SAN text, the `--tls-host` values, A5c's legs and §9.3's tailnet paragraph all agree | the four reconciled sentences above, each quoted from its section | met |
| R3 grep for `no tailscale0 DNAT` shows the reversed reading gone | grep runs over §0, §1, §3, §5.2, §6, §9.3, §10: the only surviving occurrence is the struck-word note in this table; the reversed claim itself appears nowhere | met |
| R4 §10 has a rework r3 row per change | this table (F1 + the reconciled list) | met |
| R5 header | `reviewed_by: pending-P33-03T`, `verdict: NEEDS-REVIEW`, `verdict_sha_of_head: 6fce53c (graded by P33-03S; rework r3 commits on top — new main sha in the close report)` | met |

P33-02 REWORK r3 — /opt/data/tmp/probe123/P33/P33_02.md · sha 6fce53c · findings addressed 1/1 · open: no tailnet inbound path to 7743 (tailnet 200 leg UNMEASURED, §9.3 item 3a)
