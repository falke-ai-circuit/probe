VERDICT FIX-FIRST — re-gate of P33-07F at head f36538b (code b40febd, main, == origin, clean)
unit: P33-07R
workflow: wf_probe1
milestone: P33
owner: reviewer=P33-07R RE-GATE (F1/F2/F3 of P33-07, fix P33-07F)
reviewed_by: reviewer
verdict: FIX-FIRST
verdict_sha_of_head: f36538b54c4cac9b7db28cc7fd99e9b77ffd2e51
toolchain: GOROOT=/opt/data/sdk/go1.25.0-stock GOPATH=/opt/data/gopath GOFLAGS=-mod=vendor; binaries built from f36538b
measured: 2026-12-29

# P33-07R — RE-GATE of F1, F2, F3 (P33-07 §0)

## 0. Result

| item | verdict | evidence |
|---|---|---|
| F1 supervisor default `allowed_cidr` | **CLOSED** | live mgmt-API serve with no `allowed_cidr` → filter ON 100.64.0.0/10, 403 from 172.26.0.2; escape hatch `--allowed-cidr 0.0.0.0/0` still disables (200, no IP-filter line) |
| F2 unified config `ca_pem` on supervisor path | **NOT CLOSED** | live `probe supervisor --config` with `client.ca_pem` still dials "wss:// dial refused: no CA certificate configured"; the field is parsed into `ClientConfig`/`ToAgentConfig` but dropped from the connect payload sent to the mode factory |
| F3 cert-pair build anchor | **CLOSED** | self-signed leaf → emitted `ca_pem` = the leaf (verifies); foreign-CA leaf → refused with the exact named string; built agent Connected |
| C1 regression | **HOLDS** | plaintext 000 on TLS port, https --cacert 200, no-CA 000, TLSv1.3 verify 0, server.crt OK |

## 1. F1 — CLOSED

- Code at f36538b: `cmd/probe/main.go:336-341` `const defaultAllowedCIDR = "100.64.0.0/10"`; `:345-354` `defaultSupervisorServeConfig()` (both former inline maps :130/:273 now call it); `:358-381` `applyServeFactoryDefaults(opts)` (serve factory closure calls it at :394). `grep -n "0\.0\.0\.0/0" cmd/probe/main.go` → no default; only the flag help/comment. `internal/server/server.go:819` (SetAllowedCIDR `0.0.0.0/0` → filter inactive) unchanged.
- Live (supervisor on :9700, `POST /api/mgmt/start {"mode":"serve","config":{"addr":"0.0.0.0:17781"}}`, no `allowed_cidr` in config):
  - response `{"data":{"serve":true},"ok":true}`
  - log: `[server] IP filtering enabled: allowed CIDRs 100.64.0.0/10 (+ localhost)` and `[server] starting on 0.0.0.0:17781`
  - `curl http://172.26.0.2:17781/api/v1/health` → **403**; log `[server] IP filter: 403 172.26.0.2 for /api/v1/health`
  - (P33-07 F1 pre-fix: no IP-filter line; 200 from 172.26.0.2.)
- Escape hatch still explicit-only: `probe serve --addr 0.0.0.0:17782 --allowed-cidr 0.0.0.0/0` → `grep -c "IP filtering enabled" esc.log` = **0**; `curl http://172.26.0.2:17782/api/v1/health` → **200**.
- Note (non-blocking, coder's own observation confirmed by reading `internal/modes/server_mode.go:22-52`): `ServerOptions` has no `json:` tags, so an `allowed_cidr` key in the mgmt-API serve config does not unmarshal; the supervisor serve path always gets the safe factory default. Operator override in that path is via CLI flag only. Not a residual for F1.

## 2. F2 — NOT CLOSED

Live re-run on my own commands at f36538b (require server `wss://127.0.0.1:17743/ws`, CA `/opt/data/tmp/p33_07r/ca/ca.crt`; config `cfg_capem.json` = `{"mgmt_addr":"127.0.0.1:19710","token":"tok-p33-07r","client":{"server":"wss://127.0.0.1:17743/ws","token":"tok-p33-07r","name":"supcapem","mode":"silent","permissions":"full","e2e_enabled":false,"ca_pem":"-----BEGIN CERTIFICATE-----…"}}`):

```
$ probe supervisor --config cfg_capem.json
[modes] starting connect
  ✓ connect mode started → wss://127.0.0.1:17743/ws as 'supcapem'
Connecting to wss://127.0.0.1:17743/ws (mode: outbound)
Connection failed (attempt 1): dial wss://127.0.0.1:17743/ws: wss:// dial refused: no CA certificate configured and verification cannot proceed — provide the server's CA cert (cert / --cert-file), or opt out explicitly with PROBE_TLS_SKIP_VERIFY=true, retrying in 1.461871557s
Connection failed (attempt 2): … retrying in 2.743285173s
```
Server `/api/v1/agents` lists only `('p3307','inactive','2026-12-29T02:14:34Z')` — no `supcapem`. Identical failure to P33-07 F2.

Cause (code read):
- `cmd/probe/main.go:137-152` (runSupervisor `--config`) payload struct = `server, token, name, mode, permissions, config_path, failover_revocation` — **no `ca_pem`**.
- `cmd/probe/main.go:276-294` (runSupervisorWithAutoStart, bare `probe` with a config) same payload struct — **no `ca_pem`**.
- `cmd/probe/main.go:400-455` connect factory decodes that payload and builds `agent.Config{Mode, Version, URL, Token, Name, Permissions, ConfigPath, E2EEnabled, FailoverRevocation}` — **no `CAPEM` field**; `CAPEM` exists on `agent.Config` (`internal/agent/agent.go:154`) and is used at `:631`.
- `agentCfg := uc.ToAgentConfig()` (`main.go:270`) is consumed only by the log line at `:296` (`agentCfg.URL`, `agentCfg.Name`). The P33-07F addition `CAPEM: []byte(c.CAPEM)` (`cmd/probe/config.go:379`) therefore never leaves `ToAgentConfig`: on both supervisor paths the agent receives `CAPEM == nil`. The new cell `TestP33_07F_ClientCAPEMReachesAgentConfig` asserts `ToAgentConfig().CAPEM` directly (`cmd/probe/p3307f_test.go:62-64`) and does not pass the field through the payload/factory, so it stays green while the live path is unfixed; my M-B (delete that line) only reddens the unit cell.

Fix direction: add `CAPEM string \`json:"ca_pem,omitempty"\`` to both connect payload structs (`main.go:137-152`, `:276-294`) and to the connect factory decode (`:400-409`), set `CAPEM: []byte(c.CAPEM)` in the factory's `agent.Config` (`:441-453`); add a cell that runs the payload → factory path (or the `StartMode("connect", …)` payload) and asserts `agent.Config.CAPEM` is non-empty. (Also note `e2e_enabled` is absent from both payloads — pre-existing, out of scope.)

## 3. F3 — CLOSED

- Self-signed operator leaf (`CN=127.0.0.1`, SAN `IP:127.0.0.1`, issuer `CN=127.0.0.1`; server 17763/17767-token, `--tls-posture require --cert-file pair/leaf.crt --key-file pair/leaf.key`, no `--ca-dir`):
  - `POST /api/v1/builds` (`server_url: wss://127.0.0.1:17763/ws`, wait:true) → `complete`, `build-8e672fdf-…_p3307r`.
  - Decoded `configB64` from the produced binary: keys `['ca_pem','capabilities','mode','name','permissions','server','token']`, `server = wss://127.0.0.1:17763/ws`, `ca_pem` 599 B.
  - `openssl verify -CAfile emitted_pair_ca.pem pair/leaf.crt` → `pair/leaf.crt: OK`; emitted anchor fingerprint `2D:D0:9F:2F:…:38:D5` == served leaf fingerprint (not `/tmp/probe-ca` CA `F0:2F:7F:…`).
  - Built agent run: `agent.go:681: Connected.`; server log `[server] agent connected: p3307r (linux/amd64, mode=outbound, protocol=2)` — no x509 loop.
- Foreign-CA leaf (issuer `CN=PROBE-CA2`, chain not in `--cert-file`): build `status failed`; server log
  `[builder] build 77798660-… failed: generate config: build: --tls-posture require with --cert-file/--key-file but no CA signs the served leaf — pass --ca-dir before building agents` — exact named refusal, no unrelated CA emitted.
- CA-manager-signed regression: `TestP33_07F_CertPairBuildTrustAnchor/CA-manager-signed-leaf-embeds-CA` PASS (in the TestP33_07F run).

## 4. C1 regression — HOLDS on my commands (server 17701/17743, CA 17701 ca dir)

```
plaintext tls-port: 000
https with CA: 200
https no CA: 000
Protocol: TLSv1.3 / Verify return code: 0 (ok)
openssl verify -CAfile ca/ca.crt -verify_ip 127.0.0.1 ca/tls/server.crt → OK
```

## 5. Suites at f36538b

```
go test ./cmd/probe ./internal/server -run 'TestP33' -count=1
  ok github.com/falke-ai-circuit/probe/cmd/probe      0.018s
  ok github.com/falke-ai-circuit/probe/internal/server 2.721s
go test ./internal/agent -run 'TestP33_|TestP32_02' -count=1  → ok 2.101s
go test ./internal/protocol -count=1                          → ok 0.414s
go test ./internal/server -run 'TestP3110A_RealAgentDualFallsBackToPlaintext|TestP3113_NoEnrollmentRecordStillRefusesNoPin' -count=1
  --- FAIL: TestP3110A_RealAgentDualFallsBackToPlaintext (3.03s) p3110a_agent_half_test.go:175: timed out waiting for the plaintext fallback registration
  --- FAIL: TestP3113_NoEnrollmentRecordStillRefusesNoPin (3.07s) p3113_enroll_k2_test.go:607: timed out waiting for the plaintext fallback registration
```
P3110A/P3113 same text and timing as at d089b91 — pre-existing, no weight. `go build` of probe and probe-server exit 0 at f36538b.

## 6. Reviewer mutations (worktree /opt/data/tmp/probe123/wt-p33-07r at f36538b, restored, removed, tree clean)

M-A `applyServeFactoryDefaults` default → `0.0.0.0/0`:
```
--- FAIL: TestP33_07F_SupervisorCIDRDefault (0.00s)
        p3307f_test.go:21: serve factory allowed_cidr default = "0.0.0.0/0", want "100.64.0.0/10" (IP filter must not default off)
```
M-B delete `CAPEM: []byte(c.CAPEM)` from `ToAgentConfig`:
```
--- FAIL: TestP33_07F_ClientCAPEMReachesAgentConfig (0.00s)
```
M-C `builderCAPEM` returns the CA-manager anchor without verifying:
```
--- FAIL: TestP33_07F_CertPairBuildTrustAnchor (0.85s)
        p3307f_certpair_test.go:159: emitted ca_pem does not verify the served leaf: x509: certificate signed by unknown authority
        p3307f_certpair_test.go:186: build succeeded with an anchor that does not verify the served leaf: eyJjYV...ayJ9
```

## 7. Notes

- N1 (carried, non-blocking): operator cert-pair door still bypasses `classifyTLSHosts` at boot; builder host vs leaf SAN not compared. Unchanged by this fix.
- N2 (new, non-blocking): `internal/modes.ServerOptions` has no json tags → `allowed_cidr` in the supervisor serve config object is ignored (safe: default 100.64.0.0/10 now applies); explicit override on that path only via `probe serve --allowed-cidr`.
- N3: `e2e_enabled` is not in the supervisor connect payload (pre-existing); with F2's fix the payload struct should carry the client TLS fields together.
- Scope for P33-08: F2R blocks rollout of the unified/supervisor path with `ca_pem` (the config cannot connect to a require wss server at all through the supervisor); F1/F3 and C1 hold.

## VERDICT

**FIX-FIRST.** F1 closed (live 403 from off-list source, filter enabled 100.64.0.0/10, escape hatch intact), F3 closed (self-signed leaf embedded and connected; foreign-CA leaf refused with the exact string), C1 holds. F2 not closed: `client.ca_pem` is parsed and set in `ToAgentConfig`, but the supervisor connect payload structs (`cmd/probe/main.go:137-152`, `:276-294`) and the connect factory (`:400-455`) drop it, so `probe supervisor --config` with `ca_pem` still dials `wss:// dial refused: no CA certificate configured` (live, at f36538b). The new cell only tests `ToAgentConfig` and cannot catch it.

P33-07R FIX-FIRST — /opt/data/tmp/probe123/P33/P33-07R_REVIEW.md · sha f36538b54c4cac9b7db28cc7fd99e9b77ffd2e51 · suite cmd/probe TestP33 ok 0.018s, server TestP33 ok 2.721s, agent TestP33_|TestP32_02 ok 2.101s, protocol ok 0.414s, P3110A/P3113 pre-existing FAIL, mutations M-A/M-B/M-C red · open: F2R supervisor connect payload (main.go:137-152/276-294/400-455) drops ca_pem — live dial refused
