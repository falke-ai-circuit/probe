# P33-05FH — FIX-FIRST R1+R2 of re-gate P33-05GG: builderWSSURL uses the leaf's own host resolution, never a wildcard

- unit: P33-05FH (wf_probe1, milestone P33; fix of /opt/data/tmp/probe123/P33/P33-05GG_REVIEW.md §2 R1, R2 + fix items 1, 2)
- owner: coder
- repo: /opt/data/workspace-operative/probe, main
- base: 17bee05 (== origin at dispatch); code commit: ed5bcc46c3ac50c520f1a90eb447b91f9185489b; record commit: <this artefact>
- close header: reviewed_by: pending (re-gate P33-05R booked on close) · verdict: pending · verdict_sha_of_head: ed5bcc46c3ac50c520f1a90eb447b91f9185489b

## Changes (file:line)

`internal/server/tls_posture.go`
- `:156-166` — `TLSFallbackHost` uses `tlsHostnameLookup` (package var = `os.Hostname`, so cell (d) can force the fallback empty).
- `:168-181` — NEW `tlsHostUnspecified(v) bool`: true for `""` and any `net.IP` with `IsUnspecified()` (`0.0.0.0`, `::`, `[::]`).
- `:235` — classifyTLSHosts: the `--addr` host leg now treats unspecified via `tlsHostUnspecified(h)` and falls back to `fallbackHost` (so `--addr 0.0.0.0:7701` with no `--tls-host` boots on the hostname fallback, per cell (a)).
- `:245-247` — NEW rejection at every value leg (each `--tls-host` value, and the fallback host derived from `--advertised-addr`): `invalid TLS host value %q: unspecified address (0.0.0.0/::) cannot be a certificate SAN`.

`internal/server/server.go`
- `:18` — `errors` import.
- `:534-537` — NEW `errBuildNoTLSHost` — the named refusal (exact string):
  `build: --tls-posture require but no TLS host resolves — refusing to build an agent without a verifiable wss endpoint`
- `:546-570` — `builderWSSURL() (string, error)` rewritten: host now comes from `classifyTLSHosts(s.tlsHosts, s.addr, TLSFallbackHost(strings.TrimSpace(s.advertisedAddr)))` — the SAME helper and inputs ResolveTLS uses at tls_posture.go:405 (`w.TLSHosts, w.Addr, w.FallbackHost`) — first DNS name else first IP from the returned SAN set; unspecified host → `errBuildNoTLSHost`; classify error → `%w: %v` on the same named refusal; port from `tlsAddr` else `addr`, path `/ws`; `("", nil)` when posture != require (pass-through preserved).
- `:523,1246,1258` — provider closures updated to `func() (string, error) { return s.builderWSSURL() }`.

`internal/server/builder.go`
- `:136-140` — `wssURLProvider func() (string, error)`.
- `:143-150` — `SetWSSURLProvider(fn func() (string, error))`.
- `:152-167` — `wssURL() (string, error)` (nil provider → `("", nil)`).
- `:437-445` — `generateConfigB64`: `wss, err := bm.wssURL(); if err != nil { return "", err }`; non-empty wss overrides `serverURL` (existing ca_pem/no-CA logic unchanged).

`internal/server/p3305fh_host_test.go` (NEW, 183 lines) — `TestP33_05FH_BuilderHostResolution`:
- `:27` `R1 require wildcard addr falls back to TLSFallbackHost` — ResolveTLS(require, addr 0.0.0.0:7701, tlsAddr 0.0.0.0:7743, no tls-host, no advertised, FallbackHost=TLSFallbackHost("")) boots, leaf `DNSNames[0] == TLSFallbackHost("")`, build from `ws://139.99.209.235:7701/ws` yields `server == wss://<fallback>:7743/ws` and parsable `ca_pem`.
- `:83` `R2 tls-host 0.0.0.0 refused at boot` — classifyTLSHosts and ResolveTLS both error with `unspecified address`.
- `:113` `R2 advertised 0.0.0.0 refused and never emitted` — classifyTLSHosts(nil, "0.0.0.0:7701", TLSFallbackHost("0.0.0.0:7701")) and ResolveTLS error; builderWSSURL errors and the returned URL contains neither `0.0.0.0` nor `::`.
- `:153` `R1 no host resolves refuses the build` — `tlsHostnameLookup` forced empty; builderWSSURL and generateConfigB64 return the named refusal, config empty (no pass-through).

## Cells / suite (toolchain pinned: GOROOT=/opt/data/sdk/go1.25.0-stock GOPATH=/opt/data/gopath GOFLAGS=-mod=vendor)

```
$ go test ./internal/server -run 'TestP33_04_BuildEmbedsCA|TestP33_05FH' -count=1 -v
--- PASS: TestP33_04_BuildEmbedsCA (0.60s)
    --- PASS: no_CA_loaded_fails_the_build (0.06s)
    --- PASS: ws_URL_needs_no_CA (0.00s)
    --- PASS: require_TLS_endpoint_overrides_a_plaintext_request (0.04s)
    --- PASS: off_posture_keeps_ServerURL_pass-through (0.03s)
--- PASS: TestP33_05FH_BuilderHostResolution (1.11s)
    --- PASS: R1_require_wildcard_addr_falls_back_to_TLSFallbackHost (0.45s)
    --- PASS: R2_tls-host_0.0.0.0_refused_at_boot (0.21s)
    --- PASS: R2_advertised_0.0.0.0_refused_and_never_emitted (0.25s)
    --- PASS: R1_no_host_resolves_refuses_the_build (0.20s)
ok  github.com/falke-ai-circuit/probe/internal/server  1.731s

$ go test ./internal/server -run 'TestP33_04_BuildEmbedsCA|TestP33_05FH|TestP33_02_TLSPosture|TestP33_03_IssueLeaf|TestP33_04_ListenerMatrixAndHandshake|TestP33_04F' -count=1
ok  github.com/falke-ai-circuit/probe/internal/server  11.912s

$ go test ./internal/agent -run 'TestP33_04_CAEmbed|TestP33_04_CA_PEMWinsOverCert|TestP32_02_CA_MismatchDoesNotFailover' -count=1
ok  github.com/falke-ai-circuit/probe/internal/agent  2.046s

$ go test ./internal/protocol -count=1
ok  github.com/falke-ai-circuit/probe/internal/protocol  0.630s
```

Observed refusal strings (from `-v` log lines):
- `classifyTLSHosts refused: invalid TLS host value "0.0.0.0": unspecified address (0.0.0.0/::) cannot be a certificate SAN`
- `classifyTLSHosts(advertised 0.0.0.0) refused: invalid TLS host value "0.0.0.0": unspecified address (0.0.0.0/::) cannot be a certificate SAN`
- `build refused: build: --tls-posture require but no TLS host resolves — refusing to build an agent without a verifiable wss endpoint: invalid --tls-host value "": not an IP and not a hostname`

## Mutations (in place, restored byte-identical, `cmp` verified, `git status --porcelain` empty before commit)

M1 — old "" fallback restored for the R1 config (`if len(s.tlsHosts) == 0 { return "", nil }` inserted at top of builderWSSURL) →
```
--- FAIL: TestP33_05FH_BuilderHostResolution (1.46s)
    --- FAIL: TestP33_05FH_BuilderHostResolution/R1_require_wildcard_addr_falls_back_to_TLSFallbackHost (0.64s)
        p3305fh_host_test.go:73: server = ws://139.99.209.235:7701/ws, want wss://81ceaa34591f:7743/ws (builder must use the leaf's host resolution)
    --- FAIL: TestP33_05FH_BuilderHostResolution/R1_no_host_resolves_refuses_the_build (0.29s)
```
(`RESTORED1`)

M2 — unspecified-IP rejection removed (`if false && tlsHostUnspecified(v)` in classifyTLSHosts) →
```
--- FAIL: TestP33_05FH_BuilderHostResolution (1.25s)
    --- FAIL: TestP33_05FH_BuilderHostResolution/R2_tls-host_0.0.0.0_refused_at_boot (0.00s)
        p3305fh_host_test.go:86: classifyTLSHosts accepted --tls-host 0.0.0.0
    --- FAIL: TestP33_05FH_BuilderHostResolution/R2_advertised_0.0.0.0_refused_and_never_emitted (0.00s)
        p3305fh_host_test.go:117: classifyTLSHosts(advertised 0.0.0.0) = <nil>, want unspecified-address refusal
```
(`RESTORED2`)

## Build / vet / gofmt

```
go build ./...                 → exit 0
go vet ./internal/server ./cmd/... → exit 0
gofmt -l <4 touched files> | wc -l → 0
git status --porcelain         → empty before the close commit
```

## `git show --stat ed5bcc4`

```
ed5bcc4 P33-05FH: builderWSSURL takes host from classifyTLSHosts resolution (fallback hostname, no wildcard), refuse build when require resolves no host; cells a-d
 internal/server/builder.go           |  24 +++--
 internal/server/p3305fh_host_test.go | 183 +++++++++++++++++++++++++++++++++++
 internal/server/server.go            |  53 +++++-----
 internal/server/tls_posture.go       |  24 ++++-
 4 files changed, 252 insertions(+), 32 deletions(-)
```

## Open items

- P3110A / P3113 remain pre-existing at base d089b91 (not re-run in this unit; full `./internal/server` not run — targeted cells + agent + protocol green).
- A4a/A4c/A4d untouched (no internal/agent or internal/protocol file in ed5bcc4; agent + protocol cells re-run green).

P33-05FH PASS — /opt/data/tmp/probe123/P33/P33-05FH_FIX.md · sha ed5bcc46c3ac50c520f1a90eb447b91f9185489b · suite BuildEmbedsCA 5 PASS + TestP33_05FH 5 PASS ok 1.731s, server targeted ok 11.912s, agent cells ok 2.046s, protocol ok 0.630s, build/vet 0, gofmt 0, mutations M1/M2 red · open: P3110A/P3113 pre-existing at d089b91
