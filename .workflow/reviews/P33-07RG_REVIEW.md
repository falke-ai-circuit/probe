VERDICT PASS — FINAL RE-GATE of F2 (P33-07R §2) at head d4ad784 (code c3b1650, main, == origin, clean)
unit: P33-07RG
workflow: wf_probe1
milestone: P33
owner: reviewer=P33-07RG RE-GATE (F2 of P33-07R, fix P33-07FH)
reviewed_by: reviewer
verdict: PASS
verdict_sha_of_head: d4ad7842c9733993a840bf79741b3c9c99abc3c2
toolchain: GOROOT=/opt/data/sdk/go1.25.0-stock GOPATH=/opt/data/gopath GOFLAGS=-mod=vendor; built-agent builder GOROOT=/opt/data/sdk/go1.23.12
measured: 2026-12-29
fix artefact under test: /opt/data/tmp/probe123/P33/P33-07FH_FIX.md (6142 B)

# P33-07RG — F2 live re-proof (supervisor connect carries client.ca_pem)

## 0. Result

| item | verdict | evidence |
|---|---|---|
| F2 — `probe supervisor --config` with `client.ca_pem` only | **CLOSED** | live: `Connected.` + `/api/v1/agents` `supcapem active`; server log `agent connected: supcapem` |
| both supervisor paths share the payload | **YES** | `main.go:133` (`runSupervisor --config`) and `:255` (`runSupervisorWithAutoStart`) both `json.Marshal(connectPayloadFromClient(...))` |
| factory body | **YES** | `buildConnectAgentConfig` `main.go:387-444`, decode struct `CAPEM` at `:399`, `agent.Config.CAPEM: []byte(c.CAPEM)` at `:441`; connect factory closure `:460-466` is the only `RegisterFactory("connect")` and calls it |
| cells payload→factory | **PASS** | `go test ./cmd/probe -run 'TestP33_07FH' -count=1 -v` 2 PASS ok 0.010s |
| reviewer mutations | **RED** | M1 (drop `CAPEM: c.CAPEM`) → `p3307f_test.go:95`; M2 (drop `CAPEM: []byte(c.CAPEM)`) → `:103`; restored, tree clean |
| F1 regression | **HOLDS** | supervisor serve no `allowed_cidr` → `100.64.0.0/10`, 403 from 172.26.0.2; `--allowed-cidr 0.0.0.0/0` → 200, 0 filter lines |
| F3 regression | **HOLDS** | self-signed leaf → `ca_pem` = leaf, `openssl verify` OK, fingerprint `2D:D0:9F:…`, built agent `Connected.`; foreign-CA leaf → exact refusal string |
| C1 regression | **HOLDS** | plaintext 000, https --cacert 200, no-CA 000, TLSv1.3, verify 0 |
| suite | **OK** | `cmd/probe` TestP33 ok 0.009s, `internal/server` TestP33 ok 3.655s, `internal/protocol` ok 0.591s; P3110A/P3113 pre-existing FAIL (same text) |

## 1. F2 — live before / after (same rig as P33-07R §2)

Server: `probe serve --addr 127.0.0.1:17801 --tls-posture require --tls-addr 127.0.0.1:17843 --tls-host 127.0.0.1 --ca-dir /opt/data/tmp/p33_07r/ca --token tok-p33-07rg` (log: `IP filtering enabled: allowed CIDRs 100.64.0.0/10 (+ localhost)`, `[server] starting TLS on 127.0.0.1:17843`).
Config `/opt/data/tmp/p33_07rg/cfg_capem.json`: `client.server wss://127.0.0.1:17843/ws`, `client.token tok-p33-07rg`, `client.name supcapem`, `client.mode silent`, `client.permissions full`, `client.ca_pem` = 631 B server CA (`ca/ca.crt`) — **no `cert`**, no key material.

BEFORE — P33-07R §2 at f36538b (`probe supervisor --config cfg_capem.json`, server `wss://127.0.0.1:17743/ws`):
```
Connection failed (attempt 1): dial wss://127.0.0.1:17743/ws: wss:// dial refused: no CA certificate configured and verification cannot proceed — provide the server's CA cert (cert / --cert-file), or opt out explicitly with PROBE_TLS_SKIP_VERIFY=true, retrying in 1.461871557s
/api/v1/agents → only ('p3307','inactive'), ('p3307r','inactive'); no supcapem
```
(The exact before line quoted in P33-07R §2 was `dial wss://127.0.0.1:17743/ws: wss:// dial refused: no CA certificate configured and verification cannot proceed — provide the server's CA cert (cert / --cert-file), or opt out explicitly with PROBE_TLS_SKIP_VERIFY=true`; reproduced verbatim there.)

AFTER — this gate at d4ad784 (`probe supervisor --config /opt/data/tmp/p33_07rg/cfg_capem.json`):
```
[modes] starting connect
  ✓ connect mode started → wss://127.0.0.1:17843/ws as 'supcapem'
2026/12/29 05:13:41 Connecting to wss://127.0.0.1:17843/ws (mode: outbound)
2026/12/29 05:13:41 Connected.
server log: [server] agent connected: supcapem (linux/amd64, mode=outbound, protocol=2)
GET https://127.0.0.1:17843/api/v1/agents → [('p3307','inactive'), ('p3307r','inactive'), ('supcapem','active')]
```

## 2. Code — no second silent path (read at d4ad784)

- `cmd/probe/main.go:133` — `cfgJSON, _ := json.Marshal(connectPayloadFromClient(uc.Client, *configPath))` (runSupervisor, `supervisor --config`).
- `cmd/probe/main.go:255` — `cfgJSON, _ := json.Marshal(connectPayloadFromClient(uc.Client, configPath))` (runSupervisorWithAutoStart, bare `probe` with config).
- `cmd/probe/main.go:353-366` — `type connectPayload` single shared struct, `CAPEM string \`json:"ca_pem,omitempty"\`` at `:365`; `:368-380` `connectPayloadFromClient` sets `CAPEM: c.CAPEM`.
- `cmd/probe/main.go:387-444` — `buildConnectAgentConfig(cfg json.RawMessage)`; decode struct `CAPEM string \`json:"ca_pem,omitempty"\`` at `:399`; `agent.Config{… CAPEM: []byte(c.CAPEM)}` at `:441`; defaults/URL `"/ws"`/failover validation unchanged.
- `cmd/probe/main.go:460-466` — the one `mgr.RegisterFactory("connect", …)` closure: `ac, err := buildConnectAgentConfig(cfg)` then `modes.NewConnectMode(ac)`.
- `grep -n 'RegisterFactory("connect"\|NewConnectMode\|agent.Config{' cmd/probe/*.go` (non-test) shows only: `config.go:347/372` (`ToAgentConfig`, still used at `main.go:259` only for the log line), `connect.go:223` (`probe connect` subcommand, its own `ConfigFile` with `ca_pem` since P33-05), `main.go:403/420/426/460-465`. No other producer for the supervisor/mgmt-API connect path.

## 3. Cells and reviewer mutations

```
$ go test ./cmd/probe -run 'TestP33_07FH' -count=1 -v
=== RUN   TestP33_07FH_SupervisorConnectPayloadCarriesCAPEM
--- PASS: TestP33_07FH_SupervisorConnectPayloadCarriesCAPEM (0.00s)
=== RUN   TestP33_07FH_ConnectFactoryUsesPayloadCAPEM
--- PASS: TestP33_07FH_ConnectFactoryUsesPayloadCAPEM (0.00s)
ok  github.com/falke-ai-circuit/probe/cmd/probe  0.010s
```
Cell 1 drives `connectPayloadFromClient` → JSON → `buildConnectAgentConfig` (payload→factory, not `ToAgentConfig`); cell 2 drives `registerFactories` + `mgr.StartMode("connect", payload)`.

Worktree `/opt/data/tmp/probe123/wt-p33-07rg` at d4ad784 (removed after):
```
M1 drop `CAPEM: c.CAPEM,` from connectPayloadFromClient:
--- FAIL: TestP33_07FH_SupervisorConnectPayloadCarriesCAPEM (0.00s)
        p3307f_test.go:95: supervisor connect payload ca_pem = "", want the client.ca_pem text (payload dropped it)

M2 drop `CAPEM: []byte(c.CAPEM),` from buildConnectAgentConfig:
--- FAIL: TestP33_07FH_SupervisorConnectPayloadCarriesCAPEM (0.00s)
        p3307f_test.go:103: connect factory agent.Config.CAPEM = "", want the payload ca_pem text
```
Both mutations restored; `git status --porcelain` 0.

## 4. F1 regression (live on the d4ad784 supervisor)

```
POST http://127.0.0.1:9700/api/mgmt/start {"mode":"serve","config":{"addr":"0.0.0.0:17881"}}
→ {"data":{"connect":true,"serve":true},"ok":true}
log: [server] IP filtering enabled: allowed CIDRs 100.64.0.0/10 (+ localhost)
log: [server] starting on 0.0.0.0:17881
curl http://172.26.0.2:17881/api/v1/health → 403; log: [server] IP filter: 403 172.26.0.2 for /api/v1/health
escape: probe serve --addr 0.0.0.0:17882 --allowed-cidr 0.0.0.0/0 → grep -c 'IP filtering enabled' = 0; 172.26.0.2 → 200
```

## 5. F3 regression (live, self-signed pair and foreign-CA leaf)

- Self-signed pair `pair/leaf.crt` (CN=127.0.0.1, SAN IP:127.0.0.1), server 17863, `--cert-file/--key-file` only: build **complete** (`build-fa11a3d5-…_p3307r`); decoded `configB64` `server = wss://127.0.0.1:17863/ws`, `ca_pem` 599 B; `openssl verify -CAfile emitted_pair_ca.pem pair/leaf.crt` → `OK`; anchor fp `2D:D0:9F:2F:F0:6B:1E:D3:D3:81:13:94:A5:23:C7:B4:E3:98:9C:30:F6:7E:57:B0:FD:0F:4A:A5:3E:AA:38:D5` == leaf fp; built agent `agent.go:681: Connected.`; server `agent connected: p3307r (linux/amd64, mode=outbound, protocol=2)`.
- Foreign-CA leaf (issuer `CN=PROBE-CA2`, chain not in `--cert-file`), server 17873: build `status failed`; log `[builder] build build-4fb1159e-… failed: generate config: build: --tls-posture require with --cert-file/--key-file but no CA signs the served leaf — pass --ca-dir before building agents`.

## 6. C1 regression (same require server 17801/17843)

```
plaintext tls-port: 000
https with CA: 200
https no CA: 000
Protocol: TLSv1.3 / Verify return code: 0 (ok)
```

## 7. Suites at d4ad784

```
go test ./cmd/probe ./internal/server -run 'TestP33' -count=1
  ok github.com/falke-ai-circuit/probe/cmd/probe        0.009s
  ok github.com/falke-ai-circuit/probe/internal/server   3.655s
go test ./internal/protocol -count=1                      ok 0.591s
go test ./internal/server -run 'TestP3110A_RealAgentDualFallsBackToPlaintext|TestP3113_NoEnrollmentRecordStillRefusesNoPin' -count=1
  --- FAIL: TestP3110A_RealAgentDualFallsBackToPlaintext (3.05s) p3110a_agent_half_test.go:175: timed out waiting for the plaintext fallback registration
  --- FAIL: TestP3113_NoEnrollmentRecordStillRefusesNoPin (3.10s) p3113_enroll_k2_test.go:607: timed out waiting for the plaintext fallback registration
```
P3110A/P3113 identical text/timing to d089b91 — pre-existing. `go build ./cmd/probe` and `./cmd/probe-server` exit 0 at d4ad784.

## 8. Notes (non-blocking, pre-existing, out of scope per brief)

- N1: unified config `mgmt_addr` is not applied by `probe supervisor --config` — API bound `:9700` (log `Management API on :9700`) while the config said `127.0.0.1:19711`. Pre-existing; did not affect the CA path.
- N2: supervisor payload still drops `e2e_enabled`, path-form `cert`/mTLS pair, `listen`, retry/backoff, `capabilities` (coder's audit table, confirmed by struct read). None makes the `ca_pem` path unusable: live connect above with `ca_pem` only.
- N3: the builder needs the serving process cwd at the repo root (a `probe serve` launched from another cwd fails `target linux/amd64: build failed: exit status 1`); pre-existing environment note.
- Open item unchanged: P3110A/P3113 pre-existing at d089b91.

## VERDICT

**PASS.** F2 is closed live at d4ad784: `probe supervisor --config` with `client.ca_pem` only reaches `Connected.` and registers (`supcapem active`; server `agent connected: supcapem`). Both supervisor connect sites marshal the shared `connectPayloadFromClient` shape; the single connect factory runs `buildConnectAgentConfig` and sets `agent.Config.CAPEM`. Cells drive payload→factory and both reviewer mutations redden the payload cell. F1, F3, C1 re-confirmed live; `TestP33` suites green; P3110A/P3113 pre-existing. P33-08 rollout gate cleared.

P33-07RG PASS — /opt/data/tmp/probe123/P33/P33-07RG_REVIEW.md · sha d4ad7842c9733993a840bf79741b3c9c99abc3c2 · suite cmd/probe TestP33_07FH 2 PASS ok 0.010s, cmd/probe+server TestP33 ok 0.009s/3.655s, protocol ok 0.591s, mutations M1/M2 red, P3110A/P3113 pre-existing FAIL · open: P3110A/P3113 pre-existing at d089b91; supervisor payload still omits e2e_enabled/cert-pair (pre-existing, out of scope)
