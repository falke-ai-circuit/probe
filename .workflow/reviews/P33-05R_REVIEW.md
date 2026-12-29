VERDICT PASS P33-05R re-gate of P33-05FH (R1+R2 of P33-05GG) at 3430031 (code ed5bcc4) · BuildEmbedsCA 4 sub PASS + TestP33_05FH 4 sub PASS ok 0.244s · agent cells ok 2.153s · protocol ok 0.169s · build/vet 0 · gofmt 0 · -race ok 3.904s · reviewer mutations MA (addr-leg fallback) + MB (build refusal) red, restored · R1 closed: leaf DNSNames=[81ceaa34591f] == builderWSSURL wss://81ceaa34591f:7743/ws; R2 closed: 0.0.0.0/:: refused at every leg; refusal errBuildNoTLSHost on require-no-host

# P33-05R — RE-GATE of P33-05GG R1+R2 (fix P33-05FH)

```
unit: P33-05R
workflow: wf_probe1
milestone: P33
owner: reviewer=P33-05R RE-GATE (R1+R2 of P33-05GG, fix P33-05FH)
reviewed_by: reviewer
verdict: PASS
verdict_sha_of_head: 3430031b2516f011be14b0bfe2ece0920f400ede
head: 3430031 (P33-05FH record), code ed5bcc4, base 17bee05 (P33-05GG gate)
repo: /opt/data/workspace-operative/probe (main, HEAD==origin, clean)
fix artefact: /opt/data/tmp/probe123/P33/P33-05FH_FIX.md (8180 B)
prior residuals: /opt/data/tmp/probe123/P33/P33-05GG_REVIEW.md §2 R1/R2
toolchain: GOROOT=/opt/data/sdk/go1.25.0-stock GOPATH=/opt/data/gopath GOFLAGS=-mod=vendor
measured: 2026-12-29
```

`git show --stat ed5bcc4`: 4 files, +252/−32 — `internal/server/builder.go` 24, `internal/server/p3305fh_host_test.go` 183 (new), `internal/server/server.go` 53, `internal/server/tls_posture.go` 24. Matches the brief.

## 1. R1 closed — one host resolution, same helper + same inputs as the leaf

- `internal/server/server.go:546-570` `builderWSSURL() (string, error)`: `sans, err := classifyTLSHosts(s.tlsHosts, s.addr, TLSFallbackHost(strings.TrimSpace(s.advertisedAddr)))`; host = `sans.DNS[0]` else `sans.IPs[0].String()`; `tlsHostUnspecified(host)` → `errBuildNoTLSHost`; port from `tlsAddr` else `addr`; `net.JoinHostPort(host, port) + "/ws"`; `("", nil)` when posture != require.
- Leaf path: `internal/server/tls_posture.go:425` `sans, err := classifyTLSHosts(w.TLSHosts, w.Addr, w.FallbackHost)`, and both entrypoints pass `FallbackHost: server.TLSFallbackHost(*advertisedAddr)` (`cmd/probe/serve.go:241`, `cmd/probe-server/main.go:254`) — the same inputs and the same helper as builderWSSURL. The old ad-hoc chain in server.go is gone: `grep tlsHostFromAddr internal/server/*.go | grep -v _test` → only `tls_posture.go:142,155,234` (helper + TLSFallbackHost + classifyTLSHosts), none in server.go.
- Emitted host == leaf SAN entry (reviewer probe, throwaway worktree at 3430031, deleted; `-v` output):

```
TLSFallbackHost("") = "81ceaa34591f"
leaf DNSNames=[81ceaa34591f] IPAddresses=[]
builderWSSURL() = "wss://81ceaa34591f:7743/ws" err=<nil>
builderWSSURL(tls-host IP) = "wss://139.99.209.235:7743/ws" err=<nil>
builderWSSURL(advertised host) = "wss://srv.example.net:7743/ws" err=<nil>
builderWSSURL(advertised 0.0.0.0) = "" err=build: --tls-posture require but no TLS host resolves — refusing to build an agent without a verifiable wss endpoint: invalid TLS host value "0.0.0.0": unspecified address (0.0.0.0/::) cannot be a certificate SAN
builderWSSURL(tls-host DNS+IP) = "wss://a.example.net:7743/ws" err=<nil>
builderWSSURL(off) = "" err=<nil>
```

The DNSNames[0] string `81ceaa34591f` equals the host in the emitted `wss://81ceaa34591f:7743/ws` — same byte string; cell (a) asserts both (`p3305fh_host_test.go:52` and `:72`).

## 2. R2 closed — unspecified host rejected at every leg, can never reach a SAN or a URL

`internal/server/tls_posture.go:171-181` `tlsHostUnspecified(v)` = "" or `net.ParseIP(...).IsUnspecified()` (strips `[`/`]`). Usage:
- `:245` inside the `classifyTLSHosts` value loop — rejects any `--tls-host` value, and the fallback value when it lands in `values`.
- `:235` on the `--addr` host leg: `if tlsHostUnspecified(h) { h = fallbackHost }` — so a wildcard `--addr` boots on the fallback rather than becoming a SAN.
- Advertised leg: `TLSFallbackHost` passes `0.0.0.0` through, then `:245` rejects it (probe line above; cell (c)).
- Belt-and-braces in the builder: `server.go:560` `tlsHostUnspecified(host)` → `errBuildNoTLSHost`.

Measured refusals (cell `-v` log): `classifyTLSHosts refused: invalid TLS host value "0.0.0.0": unspecified address (0.0.0.0/::) cannot be a certificate SAN`; `classifyTLSHosts(advertised 0.0.0.0) refused: …`; builder `""` + error for advertised 0.0.0.0 (probe above).

## 3. Refusal — no ws:// pass-through, no ca_pem-less config on require-no-host

- `internal/server/server.go:537` `errBuildNoTLSHost = errors.New("build: --tls-posture require but no TLS host resolves — refusing to build an agent without a verifiable wss endpoint")` — string matches the brief verbatim.
- `internal/server/builder.go:438-445`: `wss, err := bm.wssURL(); if err != nil { return "", err }` → refusal propagates out of `generateConfigB64` before any `configMap` is built; `wss != ""` overrides `serverURL`; the ca_pem / no-CA logic below is unchanged (`builder.go:461` refusal string intact).
- Cell (d) forces `tlsHostnameLookup` empty, then asserts `builderWSSURL` and `generateConfigB64` both return `errBuildNoTLSHost` and `b64 == ""` (`p3305fh_host_test.go:165-180`). Log: `build refused: build: --tls-posture require but no TLS host resolves — refusing to build an agent without a verifiable wss endpoint: invalid --tls-host value "": not an IP and not a hostname`.

## 4. Cells + my own mutations

```
$ go test ./internal/server -run 'TestP33_04_BuildEmbedsCA|TestP33_05FH' -count=1 -v
--- PASS: TestP33_04_BuildEmbedsCA (0.04s)
    --- PASS: no_CA_loaded_fails_the_build (0.00s)
    --- PASS: ws_URL_needs_no_CA (0.00s)
    --- PASS: require_TLS_endpoint_overrides_a_plaintext_request (0.00s)
    --- PASS: off_posture_keeps_ServerURL_pass-through (0.00s)
--- PASS: TestP33_05FH_BuilderHostResolution (0.19s)
    --- PASS: R1_require_wildcard_addr_falls_back_to_TLSFallbackHost (0.07s)
    --- PASS: R2_tls-host_0.0.0.0_refused_at_boot (0.04s)
    --- PASS: R2_advertised_0.0.0.0_refused_and_never_emitted (0.04s)
    --- PASS: R1_no_host_resolves_refuses_the_build (0.03s)
ok  github.com/falke-ai-circuit/probe/internal/server  0.244s
```

Reviewer mutations (throwaway worktree `/opt/data/tmp/probe123/wt-p33-05r` at 3430031, not the coder's M1/M2; restored from backup, `cmp -s` exact, worktree removed):

MA — rule "`--addr` wildcard host falls back to fallbackHost": `if tlsHostUnspecified(h) { h = fallbackHost }` → `if false && …` (tls_posture.go:235) →
```
--- FAIL: TestP33_05FH_BuilderHostResolution (0.19s)
    --- FAIL: TestP33_05FH_BuilderHostResolution/R1_require_wildcard_addr_falls_back_to_TLSFallbackHost (0.06s)
        p3305fh_host_test.go:42: require + addr 0.0.0.0 + no tls-host must boot: invalid TLS host value "0.0.0.0": unspecified address (0.0.0.0/::) cannot be a certificate SAN
```

MB — rule "build refuses when require resolves no host": `if err != nil { return "", err }` → `if err != nil { wss = "" }` in `generateConfigB64` →
```
--- FAIL: TestP33_05FH_BuilderHostResolution (0.80s)
    --- FAIL: TestP33_05FH_BuilderHostResolution/R1_no_host_resolves_refuses_the_build (0.04s)
        p3305fh_host_test.go:173: generateConfigB64 passed the request URL through on a require server with no host: eyJjYX...rIn0=
```

## 5. Untouched surfaces + build

```
$ go test ./internal/agent -run 'TestP33_04_CAEmbed|TestP33_04_CA_PEMWinsOverCert|TestP32_02_CA_MismatchDoesNotFailover' -count=1
ok  github.com/falke-ai-circuit/probe/internal/agent  2.153s
$ go test ./internal/protocol -count=1
ok  github.com/falke-ai-circuit/probe/internal/protocol  0.169s
$ go build ./...            → exit 0
$ go vet ./internal/server ./cmd/... → exit 0
$ gofmt -l <4 touched files> | wc -l → 0
$ go test -race ./internal/server -run 'TestP33_04_BuildEmbedsCA|TestP33_05FH' -count=1
ok  github.com/falke-ai-circuit/probe/internal/server  3.904s
```

No `internal/agent` or `internal/protocol` file in ed5bcc4; A4a/A4c/A4d behaviour and the no-CA refusal string are unchanged (`grep -n "wss:// but no CA is loaded" internal/server/builder.go` → `:461`).

## 6. Hygiene

`git status --porcelain | wc -l` = 0; worktrees: `ls /opt/data/tmp/probe123 | grep -c wt-p33-05r` = 0; HEAD 3430031b2516f011be14b0bfe2ece0920f400ede == origin. P3110A/P3113 remain pre-existing at d089b91 — no verdict weight.

## 7. Notes (non-blocking)

- N1: with `--cert-file/--key-file` under `require`, `ResolveTLS` takes door (1) (tls_posture.go:412-417) and never calls `classifyTLSHosts`; the builder still derives its host from `--tls-host`/`--addr`/`TLSFallbackHost`, which is not compared against the operator-supplied leaf's SANs. Same derivation inputs as before this fix — not a regression; the CA path (T1/T4) is the one where leaf and builder host are now provably identical.
- N2: `tlsHostnameLookup` is a package var mutated by cell (d). Package has 0 `t.Parallel()` tests and `-race` on the two cells is green (3.904s); watch the seam if parallel tests are added.

## VERDICT

**PASS.** R1 closed: `builderWSSURL` calls the same `classifyTLSHosts(s.tlsHosts, s.addr, TLSFallbackHost(advertised))` that issues the leaf (`tls_posture.go:425`), takes DNS[0] else IPs[0]; measured leaf `DNSNames=[81ceaa34591f]` and emitted `wss://81ceaa34591f:7743/ws`; the old chain does not survive. R2 closed: `tlsHostUnspecified` rejects 0.0.0.0/::/[::] at the `--tls-host` legs, the `--addr` fallback leg and the advertised fallback, and the builder re-checks. Refusal: require with no resolved host returns `errBuildNoTLSHost` from `generateConfigB64` with no config, no pass-through. Cells 4/4 new + 4/4 existing green; my own mutations MA and MB redden exactly the intended cells and were restored. No blocking residual; family P33-05 not parked.

P33-05R PASS — /opt/data/tmp/probe123/P33/P33-05R_REVIEW.md · sha 3430031b2516f011be14b0bfe2ece0920f400ede · suite BuildEmbedsCA 4 sub + TestP33_05FH 4 sub ok 0.244s, agent cells ok 2.153s, protocol ok 0.169s, build/vet 0, gofmt 0, -race ok 3.904s, mutations MA/MB red · open: N1 flag-pair cert under require bypasses classifyTLSHosts (leaf SAN vs derived host unchecked, pre-existing, non-blocking)
