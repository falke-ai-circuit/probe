```
unit: P33-02
owner: architect=tls-design
workflow: wf_probe1
milestone: P33
repo: /opt/data/workspace-operative/probe (branch main)
design_sha: c406af2 (HEAD at write; internal/server, internal/protocol, internal/agent and cmd have no commit between the code read for P33-01 and this sha)
verdict_sha_of_head: c406af2
reviewed_by: pending-P33-03
verdict: NEEDS-REVIEW
inputs: P33-01_EXPOSURE_DOSSIER.md at e57d52e (PASS, P33-01R at c406af2)
open: §9 (3 unmeasured facts — live --ca-dir, live agent transport, host return-route after the MASQUERADE rule is removed)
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
   client set is fleet agents plus a handful of tailnet operators, all of which can carry the server's
   own CA (§4). If a public CA is wanted later, only the CA *source* changes: `tlsConfigFor` builds a
   `RootCAs` pool from PEM (websocket.go:59-69) and would take a system-root pool instead.

**The plaintext 7701 listener is the hole this design closes, in two steps rather than one**, because the
live container is plaintext today (P33-01 §2) and a live fleet cannot be cut in one restart: §2 makes
"TLS on" a posture with a refusal rule, §6 is the transition that removes the plaintext listener and the
80/443 doorways.

**Acceptance**

| id | what a coder unit must prove | command / expected |
|---|---|---|
| A1 | with `--tls-posture off` the server is byte-identical to today (plaintext listener, `ListenAndServe`); with `--tls-posture require --cert-file c --key-file k` the listener speaks TLS 1.3 on the same port and `http://` to it returns a TLS error, not 200 | `go test ./internal/server -run 'TestP33_01_.*' -count=1`; live probe from the Hetzner vantage: `curl -s -o /dev/null -w '%{http_code}' http://<host>:7701/health` → `000`, `curl -s https://<host>:7701/health` → `200`, `openssl s_client -connect <host>:7701` → `Protocol: TLSv1.3` |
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
| `require` | TLS is mandatory | **refuse to start** (exit 1, before any listener binds) when ANY of: (a) no cert+key pair and no CA-issued leaf (§3) is resolvable; (b) exactly one of `--cert-file`/`--key-file` is given; (c) the leaf is unreadable, not a certificate, or `NotAfter` is in the past; (d) `--ca-dir` was not supplied explicitly (§3.3). Then: the plaintext listener is **not** opened — under `require` the ONLY listener is the TLS one. |

Error text is the contract (one string per cause, naming the flag):

```
Error: --tls-posture require: no certificate configured — pass --cert-file/--key-file, or seed the
CA-issued leaf at <tls-dir>/server.crt; refusing to serve plaintext
Error: --tls-posture require: --cert-file given without --key-file (a half pair is a boot error under
require, not a plaintext server)
Error: --tls-posture require: leaf <path> not valid after 2026-12-01T00:00:00Z — renew before serving
Error: --tls-posture require: --ca-dir not set (default /tmp/probe-ca is container-layer and is lost on
recreate) — pass --ca-dir on a persistent volume
```

**Transition knob (one, and it is loud):** `--tls-transition` (bool, default false). Under `require`,
`--tls-transition` with `--tls-addr <addr>` additionally opens the plaintext `--addr` listener for the
rollout window (§6 T1). Each start logs
`[tls] WARNING: transition mode — plaintext listener %s is OPEN alongside TLS %s; --tls-transition must
be removed to close it`, and `/api/v1/settings` reports `tls.state = "transition"`. Without
`--tls-transition` there is no plaintext listener under `require` at all.

**Reporting.** `tlsStateFor` (settings_api.go:60-69) gains the posture, so the settings payload
(:92-100, :137-143) says the truth:

| posture | cert | state string |
|---|---|---|
| off | none | `ok_plain_http` (unchanged — an operator reading today's string has no behaviour change) |
| off | pair | `tls_without_client_ca` / `ok_tls_mtls` (unchanged) |
| require | pair, no transition | `require_tls` |
| require | pair + `--tls-transition` | `transition` |
| require | none | impossible — process exited 1 at boot |

**Default is `off`.** The live container runs without cert flags and would refuse to start under
`require`; that refusal is the feature and it is an operator act (§6 T1), never a silent change.

**Acceptance**

| id | what a coder unit must prove | command / expected |
|---|---|---|
| A2a | `ValidateTLSPosture` lives in `internal/server`; both entrypoints call it; unknown value is a boot error | `go test ./internal/server -run 'TestP33_02_TLSPosture' -count=1`; `probe serve --tls-posture yes` → exit 1 naming the flag; `probe-server --tls-posture yes` → same string |
| A2b | under `require` with no cert the process exits 1 before binding (`ss -ltn` shows no new socket) and the message contains `refusing to serve plaintext` | run the binary with `--tls-posture require --addr 127.0.0.1:17701 --ca-dir /tmp/x --token t --e2e=false` → exit `1`, `ss -ltn \| grep -c 17701` → `0` |
| A2c | under `require` + `--tls-transition` the settings payload reports `state == "transition"` and the startup log carries the word `WARNING: transition mode` | `curl -s /api/v1/settings \| jq -r .tls.state` → `transition`; `docker logs` → 1 matching line per start |
| A2d | `off` preserves today: `--cert-file` without `--key-file` starts plaintext, exit 0 (documented non-regression, not a new refusal) | `go test ./internal/server -run 'TestP33_02_OffUnchanged' -count=1` |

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
| CA key (`ca.key`) + CA cert (`ca.crt`) | the server process only; never leaves the volume; never sent by itself | `<--ca-dir>/ca.key`, `<--ca-dir>/ca.crt` (existing, enrollment.go:256-257) | 10 years | manual, break-glass: move the dir aside, restart → new CA logged as a break-glass event, every agent's embedded CA becomes stale and those agents fail closed (§4.3) |
| server leaf (`server.crt` + `server.key`) | the server process; issued by the CA on first start and on renewal | `<--tls-dir>/server.crt`, `<--tls-dir>/server.key`; `--tls-dir` defaults to `<--ca-dir>/tls` | 90 days, ECDSA P-256 (`curveForCA`, enrollment.go:361; used at :211) | at startup: leaf missing, unreadable, or `NotAfter - 30d < now`, or its issuer serial ≠ current CA serial → re-issue from the CA, atomic write, log `[tls] issued server leaf serial=%s notAfter=%s sans=%s` |
| agent leaf (mTLS) | **not used in this design** — the live server has no `--client-ca` (P33-01 §4) and the design does not add one | — | — | deferred; noted in §9 |

**SANs.** The leaf must verify against the name the agents dial. New flag `--tls-host` (repeatable,
comma-separated) supplies SANs; with none given, the SANs are the value of `--addr`'s host if it is not
0.0.0.0 and, else, the server's own advertised host (`ensureServerIdentity`, server.go:956). An
external agent dials the server by the address its config names — today 139.99.209.235 (P33-01 §1 D3) —
so the operator sets `--tls-host 139.99.209.235` (or a DNS name once one exists). **A SAN mismatch is a
refusal, not a warning**: the agent gets `x509.HostnameError` and stops (§4.3).

**The container-layer rule is enforced, not documented (D-3b).** Under `--tls-posture require` the
process refuses to start when `--ca-dir` was not given explicitly (`--ca-dir` flag absent and
`PROBE_CA_DIR` empty) — because the default is `/tmp/probe-ca` (serve.go:123) and a CA that dies with
the container mints a new CA on the next start, silently invalidating every agent's embedded copy. The
same check applies to `--tls-dir` when it is given. Under `off` the default is untouched.

**CA presence marker for the operator:** on every start the server logs one line with the CA's SHA-256
fingerprint of the **public** certificate only (`[ca] ca.crt sha256=<hex> serial=<n> notAfter=<t>`),
never the key. This is the value an operator compares with a built agent's embedded `ca_pem` (§4).

**Acceptance**

| id | what a coder unit must prove | command / expected |
|---|---|---|
| A3a | first start with an empty `--ca-dir` creates CA + leaf; the leaf verifies against the CA (`openssl verify -CAfile ca.crt server.crt` → `server.crt: OK`) and carries every `--tls-host` SAN | `go test ./internal/server -run 'TestP33_03_IssueLeaf' -count=1`; run in a scratch dir; `openssl x509 -in server.crt -noout -ext subjectAltName \| grep 139.99.209.235` |
| A3b | `--tls-posture require` with `--ca-dir` unset exits 1 with the container-layer message; with `--ca-dir /data/runtime/ca` it starts | exit `1` on the first, log line `[ca] ca.crt sha256=` on the second |
| A3c | renewal: a leaf whose `NotAfter` is 10 days away is re-issued at startup (new serial, new notAfter ≥ 90d) and the old file is replaced atomically; a leaf valid >30d is not touched (mtime unchanged) | `go test ./internal/server -run 'TestP33_03_LeafRenewal' -count=1` — 2 cases, mtime comparison |
| A3d | CA files live under the volume in the live stack: `ls -l /data/runtime/ca/ca.key` inside CT100 shows mode `0600` and the file survives `docker compose up -d --force-recreate` | probe command in the deploy unit; expected: `-rw-------` and unchanged CA fingerprint before/after |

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

| field | form | who sets it | resolution |
|---|---|---|---|
| `cert` | file path (existing) | operator with a config file | wins when set (unchanged behaviour) |
| `ca_pem` | PEM text of the CA certificate (`-----BEGIN CERTIFICATE-----…`), **never a key** | builder: `generateConfigB64` (builder.go:380-407) sets `configMap["ca_pem"]` from the server CA's `CACertPEM()` (enrollment.go:193-198) at build time; `configMap["server"]` is set to `wss://<tls-host>:<tls-port>/ws` in the same map | used when `cert` is empty |

New config field on BOTH schemas — `probe-client/main.go:147` area (`ConfigFile`) and
`cmd/probe/connect.go:40` area — because they are one operator contract (the comment at
probe-client/main.go:159-162 says exactly this about the `agent_sec` fields):
`CAPEM string \`json:"ca_pem"\``, carried to `agent.Config.CAPEM []byte` (agent.go:148-155 area, beside
`CertPath` at :151).

Verify path: add `protocol.TLSConfigForPEM(caPEM []byte) (*tls.Config, error)` beside `TLSConfigFor`
(websocket.go:55-77) — same body, `certPool.AppendCertsFromPEM(caPEM)` instead of `os.ReadFile`, same
`MinVersion: tls.VersionTLS13`, **no** skip-verify arm at all. `Dial` (websocket.go:86) gains the
resolution: `ca_pem` → PEM pool; else `cert` path → existing `TLSConfigFor`; else existing P19-01
behaviour (hard fail, or the logged `PROBE_TLS_SKIP_VERIFY=true` opt-out at :71-75). No temp file is
written for the PEM — a file under `/tmp` would be the container-layer mistake in a new place.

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
| A4c | no key material in the emitted config: the decoded `configB64` contains no `PRIVATE KEY` and no `ca.key` bytes | assert on the decoded JSON in the same test |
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

on falke-ovh, so DNAT preserves the client address to the container. The return path is already intact:
the container's own egress is NATed by the *other* rule `-A POSTROUTING -s 10.10.10.0/24 -o vmbr0 -j
MASQUERADE` (P33-01 §1), and replies to a DNAT'd connection are reverse-translated by conntrack before
POSTROUTING (this is the standard DNAT-without-SNAT arrangement; the measured check is A5b below,
because the host routing was NOT measured in P33-01 — §9).

Then, and only then, the allowlist means what it says. **And the vacuous entry goes**: drop
`10.10.10.0/24` from `--allowed-cidr` (10.10.10.1 is the host — admitting the host's own SNAT address is
what admitted the world), leaving `100.64.0.0/10` (tailnet operators) and `172.16.0.0/12` (Docker-bridge
local tooling), plus the localhost ranges the code appends itself (server.go:707-712).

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
| A5b | on falke-ovh after the MASQUERADE rule is removed: a request from 128.140.61.103 to :7701 appears in the container as `r.RemoteAddr` = 128.140.61.103 (not 10.10.10.1), the response returns 200, and `conntrack -L` shows the reply tuple going back to 128.140.61.103 | host probe: `pct exec 100 -- docker logs operator-op01-probe-1-v12013 \| tail` shows the client IP; `curl -s -m 6 http://139.99.209.235:7701/health` → `200`; `conntrack -L \| grep dport=7701` shows `dst=128.140.61.103` on the reply |
| A5c | with `10.10.10.0/24` removed from `--allowed-cidr`, a request from the host itself (10.10.10.1) to the API is 403 while a tailnet client (100.64.x) is not | two `curl`s from the two vantages; expected `403` and `200` |
| A5d | `--trusted-proxy-cidr 10.10.10.1` restores header trust ONLY for a peer in that range and logs no `ignoring` line | `go test ./internal/server -run 'TestP33_05_TrustedProxy' -count=1` |

---

## 6. Transition — plaintext 7701 during rollout, and what closes 80/443

The cut is staged because the fleet is live on `ws://` today (P33-01 §2) and one listener cannot be
TLS and plaintext at once (server.go:809 vs :895). Each step is reversible in one command; each step
has a gate that must be measured before the next.

| step | change (what) | gate to pass before the next step |
|---|---|---|
| **T0 — measure** | no change | `docker inspect --format '{{json .Config.Cmd}}'` on CT100 shows the FULL argv, incl. whether `--ca-dir` is passed (§9); `ls -l /data/runtime/ca` shows whether a CA exists today; registry shows how many agents are live and which ones are embedded builds (`configB64 != ""`) |
| **T1 — TLS up beside plaintext** | compose Cmd: `--tls-posture require --ca-dir /data/runtime/ca --tls-dir /data/runtime/tls --tls-host 139.99.209.235 --tls-addr 0.0.0.0:7743 --tls-transition`; publish `7743:7743` (compose:59-60 beside 7701); host: `iptables -t nat -A PREROUTING -i vmbr0 -p tcp --dport 443 -j DNAT --to-destination 10.10.10.100:7743` (replacing the 443→7701 rule) | A1 probe green on `https://139.99.209.235:443/health` from Hetzner; `ws://…:7701` still answers; `curl http://139.99.209.235:443/health` → `000` (443 is no longer plaintext) |
| **T2 — new agents carry wss + CA** | any agent built or re-enrolled after T1 gets `server: wss://139.99.209.235:443/ws` and `ca_pem` (§4); no server change | `[tls]` handshakes logged for the rebuilt agents; their `configB64` decodes with `ca_pem` present |
| **T3 — close 80 and 7703** | host: delete the DNAT rules `-i vmbr0 --dport 80 → 10.10.10.100:7701` and `-i vmbr0 --dport 7703 → 10.10.10.100:7703` (P33-01 §1 rules 3 and 2); 80 and 7703 become closed ports | from Hetzner: `curl -m 6 http://139.99.209.235:80/health` → connection refused/`000`; `:7703` refused (it already is — the rule was dangling) |
| **T4 — close the plaintext listener** | remove `--tls-transition`; the plaintext `--addr` listener stops existing; host: delete the two remaining 7701 DNAT rules (vmbr0:7701 and vmbr1:7701) and the `-d 10.10.10.100 --dport 7701 MASQUERADE` rule (§5.2, already removed at T1 or here if the source-IP probe is deferred); compose: drop the `7701:7701` publish (compose:59-60), move the healthcheck (compose:114) to `https://localhost:7743/api/v1/health` with `--cacert /data/runtime/ca/ca.crt`; end state: **one doorway — 443 → 10.10.10.100:7743, TLS only** — or move TLS back to 7701 and drop 443 as well, which is the same state with the port renamed | from Hetzner: `curl http://139.99.209.235:7701/health` → `000`; `curl https://139.99.209.235:443/api/v1/health` → `200`; `ss -ltn` in CT100 shows no plaintext 7701 listener; `curl -s /api/v1/settings \| jq -r .tls.state` → `require_tls` |
| **T5 — prove the void is closed** | no change; re-run the P33-01 §4 XFF matrix against the TLS doorway | `X-Forwarded-For: 10.10.10.5` from Hetzner → `403` (was `200`); `X-Forwarded-For: 8.8.8.8` → `403`; no header → `403` on the API from a public source IP (was `200`) |

Ordering rule that makes T3 safe: 80 and 7703 close only after T1 proved 443 is TLS (a plaintext 80 is a
bypass of a TLS-only 443 — an attacker takes the ws:// path he can still reach). T4 removes the
plaintext listener only after every live agent is on `wss://` (gate: the count of plaintext `/ws`
upgrades in the server log over 24h is the criterion; the design adds one counter line for it —
`[ws] plaintext upgrade from %s` — so the gate is a `grep -c`, not an opinion).

**Acceptance**

| id | what a coder unit must prove | command / expected |
|---|---|---|
| A6a | the server logs `[ws] plaintext upgrade from <ip>` for every non-TLS `/ws` upgrade and does NOT log it for TLS ones | `go test ./internal/server -run 'TestP33_06_PlaintextUpgradeLine' -count=1`; live: `docker logs … \| grep -c '\[ws\] plaintext upgrade'` → 0 at T4 |
| A6b | the healthcheck in compose works over TLS with the CA (`--cacert`), exit 0 | `pct exec 100 -- docker inspect --format '{{.State.Health.Status}}' operator-op01-probe-1-v12013` → `healthy` after T4 |
| A6c | end state: no plaintext listener and one TLS doorway | `pct exec 100 -- ss -ltnp \| grep -c ':7701'` → `0` (or only 7743); Hetzner `curl` matrix of T5 gives the expected status per row |
| A6d | the transition knob cannot be left on silently: with `--tls-transition` and `--tls-posture off` the process exits 1 (the flag is only meaningful under require), and with require it always logs the WARNING line | `probe serve --tls-posture off --tls-transition …` → exit `1`, message names `--tls-transition requires --tls-posture require` |

---

## 7. Decision log

| id | decision | why | cost accepted |
|---|---|---|---|
| D-1 | TLS terminates in the probe server (`StartTLS`, server.go:895), no reverse proxy | one listener, one mux (server.go:781), one middleware chain (:947-953); client already speaks wss (websocket.go:99); a proxy covers 2 of 7 doorways and adds a second TLS surface | no ACME/public CA; operators must carry the server CA (D-4). A public CA later changes only the RootCAs source |
| D-2 | `--tls-posture off\|require`, validated in `internal/server`, default `off` | today's "two optional flags" cannot express "must be TLS": half a pair is silent plaintext (serve.go:204) and the state says `ok_plain_http` (settings_api.go:63) | one new flag on both entrypoints; `off` keeps every existing deployment byte-identical |
| D-3 | server leaf issued by the existing CA (`CAManager`), 90d, ECDSA P-256, SANs from `--tls-host`; CA 10y; both under the volume | reuses the CA that already exists (enrollment.go:185-273) and the volume that already exists (compose:102-103); no operator openssl step | CA rotation invalidates every embedded CA copy (D-4) |
| D-3b | under `require`, an unset `--ca-dir` is a boot refusal | the default is `/tmp/probe-ca` (serve.go:123) — the seal-key lesson (servers.go:572): a key under `/tmp` is container-layer and dies on recreate, silently re-minting a CA | one explicit flag on every deployment that wants TLS |
| D-4 | CA travels as `ca_pem` (PEM bytes) in the agent config; `cert` (path) stays; new `protocol.TLSConfigForPEM`; builder must emit `ca_pem` for `wss://` or fail the build | an embedded single-EXE agent (probe-client/main.go:134) has no file to point at; the builder today emits no TLS field at all (builder.go:380-407) | one new config field on both schemas; CA rotation ⇒ rebuild |
| D-4b | no TOFU, no skip-verify in the PEM path; a CA/SAN/expiry failure is a POLICY class verdict (no failover hop) | P19-01 removed silent skip-verify (websocket.go:76); P32-02 §2.2 already classifies TLS verification failure as policy | an embedded agent with a stale CA stops instead of hopping — intentional |
| D-5 | `clientIP` ignores `X-Forwarded-For` unless the peer is in `--trusted-proxy-cidr` (default empty) | the header is caller-set (P33-01 §4); measured 403/200 flip on one header value | a real proxy deployment must set the flag — none exists today |
| D-6 | delete the dport-7701 MASQUERADE rule on the host and drop `10.10.10.0/24` from `--allowed-cidr` | with SNAT in place every external request is 10.10.10.1 ∈ the list (P33-01 §5) — the guard is vacuous until the source is real | a host change and one routing risk (A5b measures it; §9 lists it as unmeasured) |
| D-7 | staged cutover T0→T5 with `--tls-transition` as the only plaintext allowance, and a `[ws] plaintext upgrade` log line as the T4 gate | one listener cannot be TLS and plaintext (server.go:809/:895); the gate must be a count, not a judgement | one boolean flag and one log line |

---

## 8. Site map for the coder (file:line at c406af2)

| site | change |
|---|---|
| `internal/server/server.go:661-672` (beside `ValidateTokenTTL`) | NEW `ValidateTLSPosture(posture string, certFile, keyFile string, caDirSet bool) error` — the one rule both entrypoints call |
| `cmd/probe/serve.go:27-29, :35, :119-123, :199-215` | add `--tls-posture`, `--tls-addr`, `--tls-dir`, `--tls-host`, `--tls-transition`, `--trusted-proxy-cidr`; call the validator before any listener; refuse the `/tmp` ca-dir default under require |
| `cmd/probe-server/main.go:32-34, :40, :104, :135-139, :217-228` | same flags and same validator (parity with `serve.go`) |
| `internal/server/server.go:522-538, :895-979` | `NewServerWithTLS*` already carries cert/key/clientCA; add leaf resolution (`--tls-dir`, issue/renew via CA) and the second listener for `--tls-addr` + transition |
| `internal/server/enrollment.go:185-273` | NEW `IssueServerCert(sans []string) (certPEM, keyPEM []byte, err error)` on `CAManager`; log line with the CA public sha256/serial in `loadOrGenerate` |
| `internal/server/settings_api.go:60-69, :92-100, :137-143` | posture in `tlsStateFor`; state strings `require_tls`, `transition`, `ok_plain_http` (unchanged for off) |
| `internal/server/server.go:718-734` (clientIP), `:758-777` (middleware), `:680-714` (SetAllowedCIDR) | `--trusted-proxy-cidr`; XFF only from a trusted peer; the `ignoring X-Forwarded-For` log line |
| `internal/protocol/websocket.go:55-77, :86-112` | NEW `TLSConfigForPEM([]byte)`; `Dial` resolution order `ca_pem` → `cert` → P19-01 fail/opt-out |
| `cmd/probe-client/main.go:137-169, :420` · `cmd/probe/connect.go:40-44, :189-224` | `CAPEM string \`json:"ca_pem"\`` on both schemas; `agent.Config.CAPEM` beside `CertPath` (agent.go:151) |
| `internal/server/builder.go:380-407` | `configMap["ca_pem"]` from `CACertPEM()`; `server` becomes `wss://…`; build FAILS when `wss` and no CA |
| `internal/agent/agent.go:543` | pass the PEM to `Dial` (the single dial site) |
| `docker-compose.yml:59-60, :69-109, :114` | publish 7743 during transition; `--tls-*` flags; healthcheck over TLS with `--cacert` at T4 |
| host (falke-ovh iptables) | T1 DNAT 443→7743; T3 delete 80, 7703; T4 delete 7701 ×2 and the dport-7701 MASQUERADE |

---

## 9. Open items (UNMEASURED — a coder unit must not assume these)

1. **Live `--ca-dir`**: P33-01 §4 quoted a subset of the live Cmd. Whether CT100 passes `--ca-dir
   /data/runtime/ca` today is unmeasured; T0 measures it with the full `docker inspect`. If it is
   passed, a CA already exists and §3 reuses it; if not, `require` refuses to start until it is added.
2. **Host return path after removing the dport-7701 MASQUERADE rule** (§5.2): P33-01 measured the SNAT
   mechanism, not the no-SNAT path. A5b is the measuring cell; if replies do not return, the fallback is
   D-5 only (guard uses RemoteAddr, which stays 10.10.10.1) and the public API must close by DNAT
   rather than by CIDR — named here so the design is not treated as proven on this point.
3. **Tailnet doorways** (tailscale0 9223, 9130:9140 → bare 10.10.10.100): non-probe services, not this
   listener, not covered by this TLS design; P33-01 §7 also leaves `ts-postrouting` (mark 0x40000)
   unmeasured. Out of scope, named so the boundary is explicit.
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
