# P33-07FH — FIX-FIRST F2 of re-gate P33-07R: supervisor connect payload → factory → agent.Config.CAPEM

- unit: P33-07FH (wf_probe1, milestone P33; fix of /opt/data/tmp/probe123/P33/P33-07R_REVIEW.md §2 F2)
- owner: coder
- repo: /opt/data/workspace-operative/probe, main
- base: 8e85b2d (== origin at dispatch); code commit: c3b1650; record commit: <this artefact>
- close header: reviewed_by: pending (re-gate P33-07RG booked on close) · verdict: pending · verdict_sha_of_head: c3b1650

## Changes (file:line)

`cmd/probe/main.go`
- `:353-366` — NEW shared `type connectPayload struct` — replaces the two duplicated anonymous payload structs (`runSupervisor --config` old :137-152 and `runSupervisorWithAutoStart` old :276-294) so both supervisor paths marshal the SAME shape; adds `CAPEM string \`json:"ca_pem,omitempty"\`` beside `failover_revocation`.
- `:368-380` — NEW `connectPayloadFromClient(c *ClientConfig, configPath string) connectPayload` — sets `CAPEM: c.CAPEM` (plus server/token/name/mode/permissions/config_path/failover_revocation).
- `:133` (`runSupervisor --config`) and `:255` (`runSupervisorWithAutoStart`) — both connect start sites now `json.Marshal(connectPayloadFromClient(uc.Client, …))`.
- `:387-444` — NEW `buildConnectAgentConfig(cfg json.RawMessage) (agent.Config, error)` — the former inline connect-factory decode/validate/build body, extracted so the factory and the cell run the same code; decode struct carries `CAPEM string \`json:"ca_pem,omitempty"\`` (`:399`); `agent.Config` gains `CAPEM: []byte(c.CAPEM)` (`:441`). `failover_revocation` validation, defaults, URL `/ws` suffix, E2E default unchanged.
- `:465-472` — connect factory closure is now `ac, err := buildConnectAgentConfig(cfg); … return modes.NewConnectMode(ac), nil`.
- `cmd/probe/config.go` unchanged (ClientConfig.CAPEM + ToAgentConfig from P33-07F remain).

No change to F1 (allowed_cidr defaults), F3 (`builderCAPEM`), `protocol.tlsConfigFor` ca_pem-first precedence, or `internal/agent`.

## Cell

`cmd/probe/p3307f_test.go`
- `:75` `TestP33_07FH_SupervisorConnectPayloadCarriesCAPEM` — takes a `UnifiedConfig` `ClientConfig` with `ca_pem`, marshals `connectPayloadFromClient` (the exact builder both supervisor paths call), asserts the JSON payload carries `"ca_pem"` equal to the config text, then feeds that JSON to `buildConnectAgentConfig` (the exact body the connect factory runs) and asserts `agent.Config.CAPEM` byte-equals the text, URL and Name preserved.
- `:115` `TestP33_07FH_ConnectFactoryUsesPayloadCAPEM` — `registerFactories(mgr)` + `mgr.StartMode("connect", payload)` succeeds with a `ca_pem` payload and stops cleanly (factory wiring sanity).

```
$ go test ./cmd/probe -run TestP33_07FH -count=1 -v
=== RUN   TestP33_07FH_SupervisorConnectPayloadCarriesCAPEM
--- PASS: TestP33_07FH_SupervisorConnectPayloadCarriesCAPEM (0.00s)
=== RUN   TestP33_07FH_ConnectFactoryUsesPayloadCAPEM
--- PASS: TestP33_07FH_ConnectFactoryUsesPayloadCAPEM (0.00s)
ok  github.com/falke-ai-circuit/probe/cmd/probe  0.005s

$ go test ./cmd/probe -count=1
ok  github.com/falke-ai-circuit/probe/cmd/probe  21.298s

$ go test ./internal/server -run 'TestP33' -count=1
ok  github.com/falke-ai-circuit/probe/internal/server  5.441s
```

## Mutations (in place, restored byte-identical, `cmp` verified, `git status --porcelain` empty before commit)

M1 — payload field assignment removed (`CAPEM: c.CAPEM,` dropped from `connectPayloadFromClient`; struct field with omitempty then marshals absent) →
```
--- FAIL: TestP33_07FH_SupervisorConnectPayloadCarriesCAPEM (0.00s)
    p3307f_test.go:95: supervisor connect payload ca_pem = "", want the client.ca_pem text (payload dropped it)
```
M2 — factory assignment removed (`CAPEM: []byte(c.CAPEM),` dropped from `buildConnectAgentConfig`'s `agent.Config`) →
```
--- FAIL: TestP33_07FH_SupervisorConnectPayloadCarriesCAPEM (0.00s)
    p3307f_test.go:103: connect factory agent.Config.CAPEM = "", want the payload ca_pem text
```

## Other ClientConfig fields — supervisor payload/factory drop audit

| field | carries through payload→factory? | verdict |
|---|---|---|
| Server, Token, Name, Mode, Permissions, FailoverRevocation | yes | keep |
| CAPEM | yes — fixed this unit | fixed |
| E2EEnabled (`e2e_enabled`) | no — payload structs omit it though the factory decodes `*bool` (defaults true) | named pre-existing absence; NOT fixed per brief |
| Cert (path form), ClientCert, ClientKey, CertFile, KeyFile | no — payload/factory set neither `CertPath` nor the client/inbound pair | out-of-scope pre-existing (ca_pem is the sanctioned transport; path-form supervisor passthrough is a separate gap) |
| Listen | no — factory always builds `Mode: "outbound"` | out-of-scope pre-existing |
| MaxRetries, BackoffMin, BackoffMax, TokenFile | no | out-of-scope pre-existing |
| SandboxDir, Capabilities | no | out-of-scope pre-existing |

## Build / vet / gofmt

```
go build ./...            → exit 0
go vet ./cmd/probe        → exit 0
gofmt -l <2 touched files> → 0
git status --porcelain    → empty at code commit c3b1650
```

## `git show --stat c3b1650`

```
c3b1650 P33-07FH: F2 — connect payload carries client.ca_pem and the connect factory sets agent.Config.CAPEM (both supervisor paths); payload->factory cells
 cmd/probe/main.go        | 192 ++++++++++++++++++++++++-----------------------
 cmd/probe/p3307f_test.go |  57 ++++++++++++++
 2 files changed, 157 insertions(+), 92 deletions(-)
```

## Open items

- P3110A / P3113 remain pre-existing failures at base d089b91 (not re-run here; full `./internal/server` not run — `-run TestP33` green).
- Other dropped supervisor client fields listed in the audit table remain out-of-scope pre-existing gaps (notably `e2e_enabled`, the path-form `cert`/mTLS fields, `listen`, retry/backoff, `capabilities`).

P33-07FH PASS — /opt/data/tmp/probe123/P33/P33-07FH_FIX.md · sha c3b1650 · suite cmd/probe TestP33_07FH 2 PASS ok 0.005s, cmd/probe full ok 21.298s, server TestP33 ok 5.441s, build/vet 0, gofmt 0, mutations M1/M2 red · open: P3110A/P3113 pre-existing at d089b91
