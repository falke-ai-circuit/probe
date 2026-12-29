VERDICT FIX-FIRST — adversarial gate of P33-04 / P33-05 / P33-06 at head e2831c3 (main, == origin, clean)
unit: P33-07
workflow: wf_probe1
milestone: P33
owner: reviewer=P33-07 ADVERSARIAL GATE (P33-04/05/06)
reviewed_by: reviewer
verdict: FIX-FIRST
verdict_sha_of_head: e2831c38766f6ff502b13a8e49b51a94d5414bf6
toolchain: GOROOT=/opt/data/sdk/go1.25.0-stock GOPATH=/opt/data/gopath GOFLAGS=-mod=vendor
measured: 2026-12-29

# P33-07 — ADVERSARIAL GATE of C1 (P33-04), C2 (P33-05), C3 (P33-06)

## 0. Breaking findings (each with file:line + command)

### F1 — C3: the supervisor default is `0.0.0.0/0` (IP filter OFF), not `100.64.0.0/10`

- `cmd/probe/main.go:375` (serve factory default): `if opts.AllowedCIDR == "" { opts.AllowedCIDR = "0.0.0.0/0" }`.
- `cmd/probe/main.go:130` (`runSupervisor --config`, startServe with no `server` section) and `cmd/probe/main.go:273` (`runSupervisorWithAutoStart`, same branch) hand-build the same map: `"allowed_cidr": "0.0.0.0/0"`.
- `internal/server/server.go:749`: `if cidr == "" || cidr == "0.0.0.0/0" { s.ipFilterActive = false }` — filter disabled, allow all. No `[server] IP filtering enabled` log line is printed for this case.
- Live proof (supervisor started from `/opt/data/tmp/p33_07/bin/probe`; mgmt API on :9700):
  `POST /api/mgmt/start {"mode":"serve","config":{"addr":"0.0.0.0:17781"}}` → `{"data":{"serve":true},"ok":true}`; log `[server] starting on 0.0.0.0:17781`; `grep -c 'IP filtering enabled' sup2.log` → 0.
  `curl http://172.26.0.2:17781/api/v1/health` → **200** from a 172.16.0.0/12 address (the range the design drops).
  Control `probe serve --addr 0.0.0.0:17782 --allowed-cidr 100.64.0.0/10` → **403** from the same 172.26.0.2.
- This falsifies C3's "the CIDR default on BOTH entrypoints and the supervisor/unified config path is `100.64.0.0/10` only" / "no other code default keeps the dropped ranges": the supervisor-managed serve path keeps an allow-all default.
- Note: bare `probe` with no config starts the supervisor but starts no serve (`mgmt status` = `{}`), so `:273` is reached via `runSupervisorWithAutoStart` with a config whose `server` section is absent; the factory default `:375` is reached live via the mgmt API above.

### F2 — C2: the supervisor/unified config path cannot carry `ca_pem`

- `cmd/probe/config.go:53-79` `ClientConfig` has `cert`, `certFile`, `clientCert`, `clientKey` — **no `ca_pem` field**. `ToAgentConfig` (`cmd/probe/config.go:368-391`) sets `CertPath: c.Cert` and never sets `agent.Config.CAPEM` (field exists at `internal/agent/agent.go:154`, used at `:631`).
- Live: `probe supervisor --config cfg_capem.json` with `client.server = wss://127.0.0.1:17743/ws`, `client.token`, `client.ca_pem = <server CA PEM>` →
  `Connection failed (attempt 1): dial wss://127.0.0.1:17743/ws: wss:// dial refused: no CA certificate configured and verification cannot proceed — provide the server's CA cert (cert / --cert-file), or opt out explicitly with PROBE_TLS_SKIP_VERIFY=true, retrying in 1.447758423s`
  (the field is silently ignored by `json.Unmarshal`; the require server refuses wss with no trust anchor).
- This falsifies "the CA travels inside the client config" on the supervisor path the brief names (the two design schemas, `cmd/probe-client/main.go:154` and `cmd/probe/connect.go:47`, do carry it; the third one, the unified config, does not).

### F3 — C2: under `require` + `--cert-file/--key-file`, the builder emits a CA that did not sign the leaf

- Worker server: `--tls-posture require --tls-addr 127.0.0.1:17763 --cert-file foreign.crt --key-file foreign.key` (no `--ca-dir`; `serve.go:336` still calls `srv.SetCADir(*caDir)` with the empty default, so `caManager` points at `/tmp/probe-ca` and `builder.caPEM()` returns that CA: `internal/server/server.go:1243-1249` + `builder.go:459-464`).
- Build via the live API (`POST /api/v1/builds`, `server_url: "wss://127.0.0.1:17763/ws"`, wait:true) → `complete`. Decoded `configB64` from the produced binary: `server = wss://127.0.0.1:17763/ws`, `ca_pem` sha256 `5e18a333f9e081c1bfa3826b5842c083350900a56f19194f244b78b9a510096d`; emitted CA x509 fingerprint `F0:2F:7F:55:…:62` = `/tmp/probe-ca/ca.crt` (`F0:2F:7F:55:95:87:BC:BD:29:C1:A3:A5:CF:B5:63:C3:88:5D:6B:1A:35:FF:18:3C:69:C6:97:52:68:C0:F0:62`); the served leaf is self-signed `CN=127.0.0.1`, fingerprint `10:14:34:B1:…:7B`.
- Built agent run: `Connection failed (attempt 1): dial: tls: failed to verify certificate: x509: certificate signed by unknown authority, retrying in 1.255976209s` (retry loop).
- The config carries a CA, but not the server's: the built agent can never verify its own server, and the build was not refused. (Design §4's refusal "server URL is wss:// but no CA is loaded" does not trigger because an unrelated CA is "loaded".)

## 1. C1 (P33-04) — HELD on my commands

Listers/posture, live binaries built from e2831c3 (`go build -o … ./cmd/probe ./cmd/probe-server`):

| probe | result |
|---|---|
| `curl http://127.0.0.1:17743/api/v1/health` (plaintext → TLS port) | `000` |
| `curl http://127.0.0.1:17701/api/v1/health` (plaintext → `--addr` under require) | `000` |
| `curl --cacert ca/ca.crt https://127.0.0.1:17743/api/v1/health` | `200` |
| `curl https://127.0.0.1:17743/api/v1/health` (no CA) | `000` |
| `openssl s_client -connect 127.0.0.1:17743 -CAfile ca/ca.crt` | `New, TLSv1.3, Cipher is TLS_AES_128_GCM_SHA256`, `Verify return code: 0 (ok)` |
| leaf | `subject=O=PROBE, CN=127.0.0.1`, `issuer=O=PROBE, CN=PROBE-CA`, `X509v3 Subject Alternative Name: IP Address:127.0.0.1`, `notBefore=Dec 29 02:07:59 2026 GMT notAfter=Mar 29 02:08:59 2027 GMT` |
| `openssl verify -CAfile ca/ca.crt -verify_ip 127.0.0.1 ca/tls/server.crt` | `ca/tls/server.crt: OK` |
| probe-server (127.0.0.1:17771 / --tls-addr 17773) | plaintext 17773 `000`, plaintext 17771 `000`, `--cacert ca3/ca.crt` https 17773 `200`; log `issued server leaf … sans=IP:127.0.0.1` |
| both binaries, `--tls-posture require` with no cert/CA | identical: `Error: --tls-posture require: no certificate — pass both --cert-file and --key-file, or pass --ca-dir on a persistent volume so the leaf can be issued from the CA; refusing to serve plaintext` |
| non-CA leaf: `--cert-file foreign.crt --key-file foreign.key` (self-signed CN=127.0.0.1) | `curl --cacert ca/ca.crt` → `000`; `curl --cacert foreign.crt` → `200` (design §2 door (1): an operator pair is trusted only by whoever trusts that leaf; a client pinned to the server CA rejects it) |

One rule: both entrypoints call the same `server.ResolveTLS` (`cmd/probe/serve.go:230`, `cmd/probe-server/main.go:243`); both flags lists share the same `--tls-*` definitions. C1 holds.

## 2. C2 (P33-05) — HELD for the built agent path; broke on supervisor path (F2) and cert-pair build (F3)

- Live build against the require server (CA door, `--ca-dir /opt/data/tmp/p33_07/ca`, `--tls-host 127.0.0.1`), request `server_url: "ws://139.99.209.235:7701/ws"`; artifact `build-63732fb5-…_p3307`, 12,150,675 B, sha256 `0231e361b28602fedaef84d08738940c7cd50bf808401206ec0fb922159695bc`.
- Decoded `configB64` from the built binary (3 copies found, identical): keys `['ca_pem','capabilities','mode','name','permissions','server','token']`; `server = wss://127.0.0.1:17743/ws` (override of the ws:// request), `cert` absent, `PRIVATE KEY` occurrences in config `0`, `key fields []`, `ca_pem` 631 chars starting `-----BEGIN CERTIFICATE-----`.
- The built binary ran against the server: `Connected.`; server log `[server] agent connected: p3307 (linux/amd64, mode=outbound, protocol=2)`; `/api/v1/agents` listed `p3307`.
- `build: server URL is wss:// but no CA is loaded — pass --ca-dir before building agents` cell green (`TestP33_04_BuildEmbedsCA` sub `no_CA_loaded_fails_the_build`, in `TestP33_` run).
- `PROBE_TLS_SKIP_VERIFY` is an env-only opt-out read at `internal/protocol/websocket.go:33` (sets `InsecureSkipVerify` at `:95`); no config field reaches it (`grep` on `cmd/probe/config.go`, `cmd/probe-client/main.go`, `cmd/probe/connect.go` → only that env). `TLSConfigForPEM` has no skip arm (`websocket.go:49-59`); mutation M2 below shows the mismatch cell bites.
- F2/F3 as above.

## 3. C3 (P33-06) — clientIP/XFF held; CIDR default broke in the supervisor path (F1)

- `internal/server/server.go:793-816` `clientIP`: host from `RemoteAddr`; XFF returned only after `s.isTrustedProxy(host)` (`:854`); otherwise `warnIgnoredXFF(r, xff, host)` and `return host`.
- Live: peer `172.26.0.2` + `X-Forwarded-For: 100.64.0.7` → `403` on `--allowed-cidr 100.64.0.0/10`; log `[server] IP filter: ignoring X-Forwarded-For "100.64.0.7" from untrusted peer 172.26.0.2`. With `--trusted-proxy-cidr 172.16.0.0/12`: same header → `200`; no header → `403`.
- Entrypoint defaults: `cmd/probe/serve.go:48` `100.64.0.0/10`, `cmd/probe-server/main.go:53` `100.64.0.0/10`. Unified config default landed: `cmd/probe/config.go:287-292` sets `100.64.0.0/10`; `TestP33_06B_ApplyDefaultsCIDR` PASS.
- `grep -rn '10\.10\.10\.0/24\|172\.16\.0\.0/12' --include=*.go cmd internal` (non-test) → only comments in `cmd/probe/config.go:290`, `internal/server/server.go:746,773`; no code default carries the dropped ranges literally — but `main.go:130/273/375` carry `0.0.0.0/0` (F1), a superset.
- F1 as above.

## 4. Cells run (all green at clean e2831c3)

```
go test ./internal/server -run 'TestP33_' -count=1        → ok github.com/falke-ai-circuit/probe/internal/server 5.336s
go test ./internal/agent  -run 'TestP33_|TestP32_02' -count=1 → ok github.com/falke-ai-circuit/probe/internal/agent 2.068s
go test ./internal/protocol -count=1                       → ok github.com/falke-ai-circuit/probe/internal/protocol 0.373s
go test ./cmd/probe -run 'TestP33' -count=1                → ok github.com/falke-ai-circuit/probe/cmd/probe 0.006s
go test ./internal/server -run 'TestP33_05_XFFIgnored|TestP33_05_TrustedProxy' -count=1 -v
  --- PASS: TestP33_05_XFFIgnored (0.00s) [untrusted_header_dropped_peer_evaluated, outside_allowlist_header_cannot_admit]
  --- PASS: TestP33_05_TrustedProxy (0.00s)
```

## 5. Reviewer mutations (throwaway worktree /opt/data/tmp/probe123/wt-p33-07 at e2831c3; restored byte-exact; removed; tree clean)

M1 (C1) — `internal/server/tls_posture.go` force `Transition: true` in every resolved posture:
```
--- FAIL: TestP33_04F_RequireAbsentAbsent (0.25s)
FAIL github.com/falke-ai-circuit/probe/internal/server 0.505s
```
M2 (C2) — `internal/protocol/websocket.go` `TLSConfigForPEM` adds `InsecureSkipVerify: true`:
```
--- FAIL: TestP33_04_CAEmbed (0.99s)
    --- FAIL: TestP33_04_CAEmbed/mismatched_ca_pem_fails_with_x509 (0.67s)
        p3305_ca_embed_test.go:129: dial with a DIFFERENT ca_pem succeeded — verification is not enforced
```
M3 (C3) — `cmd/probe/config.go` applyDefaults back to `10.10.10.0/24,172.16.0.0/12`:
```
--- FAIL: TestP33_06B_ApplyDefaultsCIDR (0.00s)
        p3306b_applydefaults_test.go:19: supervisor allowed_cidr default = "10.10.10.0/24,172.16.0.0/12", want "100.64.0.0/10"
```

## 6. Notes to rule on (explicit)

- N1 from P33-05R (`--cert-file/--key-file` under require skips `classifyTLSHosts`): confirmed by reading `tls_posture.go:412-417` (door (1) returns before `classifyTLSHosts`); it is the same door that produces F3. Ruled: not itself a C1 break (the operator's pair is the SAN source), but F3 is the builder consequence and is reported.
- P3110A / P3113 pre-existing failures at d089b91: not part of these three claims; not re-run here; no weight.
- Compose/DNAT unchanged until T4 (P33-08): not penalised, not checked.
- `probe` bare with no config starts the supervisor but no serve (mgmt status `{}`), recorded under F1.

## VERDICT

**FIX-FIRST.** C1 holds on my own live commands (both binaries: plaintext 000 on TLS port and on `--addr`, TLS 1.3 + CA-verified 200, non-CA leaf rejected by a CA-pinned client, identical refusal text, one `ResolveTLS` rule). C2 holds for the built-agent path (emitted config = ca_pem only, wss override, no key/cert, built binary connects) but fails on the supervisor `--config` path (F2: no `ca_pem` field; dial refused live) and on the `--cert-file/--key-file` require server (F3: builder emits the default CA that did not sign the leaf; built agent fails x509). C3 holds for clientIP/XFF and for the three code defaults that were fixed, but fails on the supervisor serve default (F1: `0.0.0.0/0`, filter disabled, live 200 from 172.26.0.2 vs 403 control). Cells green; my three mutations each red; tree clean.

P33-07 FIX-FIRST — /opt/data/tmp/probe123/P33/P33_07.md · sha e2831c38766f6ff502b13a8e49b51a94d5414bf6 · suite server TestP33_ ok 5.336s, agent TestP33_|TestP32_02 ok 2.068s, protocol ok 0.373s, cmd/probe TestP33 ok 0.006s, XFF cells PASS, mutations M1/M2/M3 red · open: F1 supervisor default allowed_cidr 0.0.0.0/0 (cmd/probe/main.go:130/273/375); F2 ClientConfig/ToAgentConfig drop ca_pem; F3 cert-pair build emits unrelated CA
