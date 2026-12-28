# P33-05F — FIX-FIRST F1 of gate P33-05G: builder sets configMap["server"] to the server's wss endpoint

- unit: P33-05F (wf_probe1, milestone P33; gate gap named by /opt/data/tmp/probe123/P33/P33-05G_REVIEW.md §3 F1 + Item 1/Item 2)
- owner: coder
- repo: /opt/data/workspace-operative/probe, main
- base: e07a124 (== origin at dispatch), code commit: a1771f7, record commit: <this artefact>
- close header: reviewed_by: pending · verdict: pending · verdict_sha_of_head: a1771f7
- behaviour chosen: **(a) override** — when the server has an active TLS posture (`require`) the builder SETS `configMap["server"]` to the server's own `wss://<tls-host>:<tls-port>/ws` endpoint, overriding a plaintext `ws://` request ServerURL; the emitted config then carries `ca_pem`. With no TLS endpoint (posture `off`), the request ServerURL passes through unchanged.

## Changes (file:line)

- `internal/server/builder.go:136-155` — `BuilderManager.wssURLProvider func() string`, `SetWSSURLProvider(fn)` (mutex-guarded), `wssURL()`.
- `internal/server/builder.go:432-434` — `generateConfigB64`: `serverURL := build.ServerURL; if wss := bm.wssURL(); wss != "" { serverURL = wss }`; `configMap["server"] = serverURL`; the wss branch (ca_pem emit / no-CA refusal) keys on that resolved `serverURL`, so a `ws://` request on a require server yields wss + `ca_pem`.
- `internal/server/server.go:58` — `tlsHosts []string` field.
- `internal/server/server.go:527-531` — `SetTLSHosts(hosts []string)`.
- `internal/server/server.go:533-566` — `builderWSSURL()`: returns "" when posture != `require`; host = first `--tls-host` value, else `--addr` host when not `0.0.0.0`/`::`, else `--advertised-addr` host; port from `--tls-addr` else `--addr`; returns `wss://host:port/ws` (`net.JoinHostPort`).
- `internal/server/server.go:523,1240,1252` — Server wires `builder.SetWSSURLProvider(func() string { return s.builderWSSURL() })` at construction, in `SetCADir`, in `SetBuilderPath`.
- `cmd/probe/serve.go:431`, `cmd/probe-server/main.go:423` — `srv.SetTLSHosts(server.SplitTLSHosts(*tlsHost))` after `SetTLSPosture`.
- `internal/server/p3305_build_embed_ca_test.go:103-151` — NEW subtest `require TLS endpoint overrides a plaintext request` (NewServer + SetCADir + SetBuilderPath + SetTLSPosture("require","0.0.0.0:7743",false) + SetTLSHosts(["139.99.209.235"]); ws:// request → `server == wss://139.99.209.235:7743/ws`, `ca_pem` parses, no `PRIVATE KEY`, no `cert`); `:138-151` NEW subtest `off posture keeps ServerURL pass-through`.

No A4a/A4c/A4d code or cells changed (agent/protocol cells re-run green below).

## Cell + suite

```
$ go test ./internal/server -run 'TestP33_04_BuildEmbedsCA' -count=1 -v
--- PASS: TestP33_04_BuildEmbedsCA (0.14s)
    --- PASS: TestP33_04_BuildEmbedsCA/no_CA_loaded_fails_the_build (0.01s)
    --- PASS: TestP33_04_BuildEmbedsCA/ws_URL_needs_no_CA (0.01s)
    --- PASS: TestP33_04_BuildEmbedsCA/require_TLS_endpoint_overrides_a_plaintext_request (0.00s)
    --- PASS: TestP33_04_BuildEmbedsCA/off_posture_keeps_ServerURL_pass-through (0.00s)
ok  github.com/falke-ai-circuit/probe/internal/server  0.155s

$ go test ./internal/agent -run 'TestP33_04_CAEmbed|TestP33_04_CA_PEMWinsOverCert|TestP32_02_CA_MismatchDoesNotFailover' -count=1
ok  github.com/falke-ai-circuit/probe/internal/agent  2.301s

$ go test ./internal/protocol -count=1
ok  github.com/falke-ai-circuit/probe/internal/protocol  0.604s
```

## Mutation (in place, restored byte-identical, `cmp` verified)

Disabled the override (`if wss := bm.wssURL(); false && wss != "" {`) →
```
--- FAIL: TestP33_04_BuildEmbedsCA (0.10s)
    --- FAIL: TestP33_04_BuildEmbedsCA/require_TLS_endpoint_overrides_a_plaintext_request (0.00s)
        p3305_build_embed_ca_test.go:119: server = ws://139.99.209.235:7701/ws, want wss://139.99.209.235:7743/ws (builder must use the server's wss endpoint)
```
Restored from backup (`RESTORED`, `cmp -s` identical); `git status --porcelain` after commit empty.

## Build / vet / gofmt

```
export GOROOT=/opt/data/sdk/go1.25.0-stock PATH=/opt/data/sdk/go1.25.0-stock/bin:$PATH GOPATH=/opt/data/gopath GOFLAGS=-mod=vendor
go build ./...                        → exit 0
go vet ./internal/server ./cmd/...    → exit 0
gofmt -l <touched files> | wc -l      → 0
```

## `git show --stat a1771f7`

```
a1771f7 P33-05F: builder sets configMap[server] to the server's wss endpoint (mens builderWSSURL provider) + cell
 cmd/probe-server/main.go                     |  2 ++
 cmd/probe/serve.go                           |  2 ++
 internal/server/builder.go                   | 35 ++++++++++++++++--
 internal/server/p3305_build_embed_ca_test.go | 53 ++++++++++++++++++++++++++++
 internal/server/server.go                    | 46 ++++++++++++++++++++++++
 5 files changed, 136 insertions(+), 2 deletions(-)
```

## Open items

- P3110A / P3113 remain pre-existing (reproduce at base d089b91; full server suite not re-run in this unit — targeted cell + agent + protocol suites green).
- Under `--tls-transition` the builder still overrides `server` to the wss endpoint (posture is `require` with a plaintext fallback); the plaintext port stays reachable for pre-TLS agents until T4. Not a design conflict — the emitted agent is the new wss one.

P33-05F PASS — /opt/data/tmp/probe123/P33/P33-05F_FIX.md · sha a1771f7 · suite BuildEmbedsCA 5/5 ok 0.155s, agent cells ok 2.301s, protocol ok 0.604s, build/vet 0, gofmt 0, override mutation red · open: builder uses server wss endpoint in require (override) and passes through in off; P3110A/P3113 pre-existing
