VERDICT FIX-FIRST P33-05GG re-gate of P33-05F (F1 of P33-05G) at e7d705b (code a1771f7) · BuildEmbedsCA 4/4 ok 0.086s · agent cells ok 2.613s · protocol ok 0.492s · reviewer mutation red · F1 closed where a host resolves; residual R1: require + no --tls-host + wildcard --addr + no advertised → builderWSSURL "" → ws:// pass-through with no ca_pem (measured server=ws://139.99.209.235:7701/ws ca_pem=false); R2: --tls-host 0.0.0.0 or --advertised-addr 0.0.0.0 emits wss://0.0.0.0:7743/ws

# P33-05GG — RE-GATE of P33-05G F1 only (fix P33-05F)

```
unit: P33-05GG
workflow: wf_probe1
milestone: P33
owner: reviewer=P33-05GG RE-GATE (F1 of P33-05G, fix P33-05F)
reviewed_by: reviewer
verdict: FIX-FIRST
verdict_sha_of_head: e7d705be94cce754f0488064fa13950c3c8cc08a
head: e7d705b (P33-05F record), code a1771f7, base e07a124 (P33-05G gate)
repo: /opt/data/workspace-operative/probe (main, HEAD==origin, clean)
fix artefact: .workflow/reviews/P33-05F_FIX.md (77 lines, 5589 B) = /opt/data/tmp/probe123/P33/P33-05F_FIX.md
prior gate: /opt/data/tmp/probe123/P33/P33-05G_REVIEW.md §3 F1 + Item 1/Item 2
toolchain: go1.25.0 stock, GOROOT=/opt/data/sdk/go1.25.0-stock, GOPATH=/opt/data/gopath, GOFLAGS=-mod=vendor
measured: 2026-12-28
```

`git show --stat a1771f7`: 5 files, +136/−2 — `cmd/probe-server/main.go` 2, `cmd/probe/serve.go` 2, `internal/server/builder.go` 35, `internal/server/p3305_build_embed_ca_test.go` 53, `internal/server/server.go` 46. No `internal/agent/*` or `internal/protocol/*` file in the diff → A4a/A4c/A4d code untouched (re-run green, §4).

## 1. What the fix does (verified on disk at e7d705b)

- `internal/server/builder.go:136-155` — `wssURLProvider func() string`, `SetWSSURLProvider` (:144, mutex-guarded), `wssURL()` (:150, trims; nil provider → "").
- `internal/server/builder.go:432-434` — `serverURL := build.ServerURL; if wss := bm.wssURL(); wss != "" { serverURL = wss }`; map key `"server": serverURL`; the `wss://` branch now keys on the resolved `serverURL` (`strings.HasPrefix(strings.ToLower(serverURL), "wss://")`), so a `ws://` request on a require server yields the wss URL **and** ca_pem (or the no-CA refusal).
- `internal/server/server.go:529` `SetTLSHosts`; `:538-570` `builderWSSURL()`: posture != require → ""; host = `tlsHosts[0]` else `tlsHostFromAddr(s.addr)` when not `""`/`0.0.0.0`/`::`/`[::]` else `tlsHostFromAddr(s.advertisedAddr)`; port from `tlsAddr` else `addr`; `wss://` + `net.JoinHostPort(host, port)` + `/ws`; "" if host or port empty.
- Provider wired: server.go:523 (`NewServer`), :1240 (`SetCADir`), :1252 (`SetBuilderPath`). `SetTLSHosts(server.SplitTLSHosts(*tlsHost))` called from `cmd/probe/serve.go:431` and `cmd/probe-server/main.go:423` right after `SetTLSPosture`.
- Cell additions `internal/server/p3305_build_embed_ca_test.go:103-151`: `require_TLS_endpoint_overrides_a_plaintext_request` (NewServer 0.0.0.0:7701 + SetCADir(caDir) + SetTLSPosture("require","0.0.0.0:7743",false) + SetTLSHosts(["139.99.209.235"]); request `ws://139.99.209.235:7701/ws` → `server == wss://139.99.209.235:7743/ws`, ca_pem parses, no `PRIVATE KEY`, no `cert`); `off_posture_keeps_ServerURL_pass-through`.

F1's primary case (`--tls-host` set, as T1/T4's `--tls-host 139.99.209.235`): **closed**, cell bites (reviewer mutation §3).

## 2. Residual finding — builderWSSURL host resolution when no host resolves (R1, R2)

The brief's question: what does the builder emit when every host is empty or `0.0.0.0`? Measured with a reviewer probe (package-internal test `zz_p3305gg_probe_test.go`, run in a throwaway worktree at e7d705b, removed):

```
[require, addr 0.0.0.0, no tls-host, no advertised] builderWSSURL=""
[require, tls-host 0.0.0.0] builderWSSURL="wss://0.0.0.0:7743/ws"
[require, addr 0.0.0.0, advertised 0.0.0.0] builderWSSURL="wss://0.0.0.0:7743/ws"
[require, addr localhost:7700] builderWSSURL="wss://localhost:7700/ws"
[require, tls-host IP (cell case)] builderWSSURL="wss://139.99.209.235:7743/ws"
[off, tls-host set] builderWSSURL=""
[emit empty-host require ws://] server=ws://139.99.209.235:7701/ws ca_pem=false
```

(Probe labels verbatim; the last line is the decoded `configB64` under the empty-host require server for a `ws://` request.)

**R1 (blocking, F1 recurs in a bootable config).** `--tls-posture require --addr 0.0.0.0:7701` with no `--tls-host` and no `--advertised-addr` (or PROBE_ADVERTISED_ADDR) **boots**: `ValidateTLSPosture`/`ResolveTLS` take `FallbackHost = TLSFallbackHost("")` = `os.Hostname()` (tls_posture.go:154-161) and issue the leaf with that hostname SAN; nothing refuses. `builderWSSURL` (:538-565) does not consult the SAN fallback: host stays `""` → returns `""` → `generateConfigB64` keeps the request URL. A build from the UI with the plaintext `ws://…:7701/ws` then succeeds with `server=ws://…` and **no `ca_pem`** on a require server — the exact F1 symptom P33-05G named, reachable without any operator typo. My Item 1 said "when the server is in require … set that wss URL; when no TLS endpoint exists, keep pass-through" — here the TLS endpoint DOES exist (listener on 0.0.0.0:7743) and the builder treats it as none.

**R2 (blocking, unusable endpoint emitted instead of refusal).** An explicit `--tls-host 0.0.0.0` is accepted by `classifyTLSHosts` as an IP SAN (tls_posture.go:228-231; no unspecified-IP rejection) and `builderWSSURL` takes `tlsHosts[0]` verbatim → `wss://0.0.0.0:7743/ws`. The same happens when `--advertised-addr 0.0.0.0:7701`: the wildcard check runs only on the `--addr` leg (server.go:546-551), not on the advertised leg → `wss://0.0.0.0:7743/ws`. A remote agent cannot dial 0.0.0.0 and cannot verify it against a leaf; the builder should fall back to the SAN fallback or refuse, not emit it.

Neither case is covered by the cell (`TestP33_04_BuildEmbedsCA` only wires `SetTLSHosts(["139.99.209.235"])` and the off posture); a mutation of the host fallback would not redden it.

### Fix items

1. `builderWSSURL`: mirror the `classifyTLSHosts` host rule exactly — after `--tls-host` and a non-wildcard `--addr`, fall back to `TLSFallbackHost(s.advertisedAddr)` (advertised host, else OS hostname) so a require server always has the same host the leaf SANs were issued for; and treat any unspecified host (`""`, `0.0.0.0`, `::`, `[::]`) as absent at every step — from `--tls-host`, `--addr`, and `--advertised-addr` (do not emit `wss://0.0.0.0:…`). If after that no host resolves (should be unreachable since FallbackHost is hostname), return an error from the builder path rather than "" so `generateConfigB64` refuses instead of pass-through.
2. Cell: (a) require + `--addr 0.0.0.0:7701` + no `--tls-host` + no advertised → `server` is a non-wildcard `wss://…:7743/ws` with `ca_pem` (or a named refusal); (b) `--tls-host 0.0.0.0` or `--advertised-addr 0.0.0.0:7701` → never emits `wss://0.0.0.0/::`; mutation: drop the FallbackHost leg or re-admit `0.0.0.0` → cell red.

## 3. Suite, mutation (reviewer's own)

```
$ go test ./internal/server -run 'TestP33_04_BuildEmbedsCA' -count=1 -v
--- PASS: TestP33_04_BuildEmbedsCA (0.08s)
    --- PASS: no_CA_loaded_fails_the_build (0.00s)
    --- PASS: ws_URL_needs_no_CA (0.00s)
    --- PASS: require_TLS_endpoint_overrides_a_plaintext_request (0.00s)
    --- PASS: off_posture_keeps_ServerURL_pass-through (0.00s)
ok  github.com/falke-ai-circuit/probe/internal/server  0.086s
```

Reviewer mutation (throwaway worktree `/opt/data/tmp/probe123/wt-p33-05gg` at e7d705b; form different from the coder's `false &&`): override gated on the request already being wss — `if wss := bm.wssURL(); wss != "" && strings.HasPrefix(strings.ToLower(build.ServerURL), "wss://") {` →

```
--- FAIL: TestP33_04_BuildEmbedsCA (0.11s)
    --- FAIL: require_TLS_endpoint_overrides_a_plaintext_request (0.00s)
        p3305_build_embed_ca_test.go:119: server = ws://139.99.209.235:7701/ws, want wss://139.99.209.235:7743/ws
```

Restored with `git checkout -- internal/server/builder.go`; worktree removed, probe file removed; `git status --porcelain` → 0.

## 4. A4a/A4c/A4d untouched — re-run green at e7d705b

```
$ go test ./internal/agent -run 'TestP33_04_CAEmbed|TestP33_04_CA_PEMWinsOverCert|TestP32_02_CA_MismatchDoesNotFailover' -count=1
ok  github.com/falke-ai-circuit/probe/internal/agent  2.613s
$ go test ./internal/protocol -count=1
ok  github.com/falke-ai-circuit/probe/internal/protocol  0.492s
```

`git show --stat a1771f7` contains no `internal/agent` or `internal/protocol` file. P3110A/P3113 pre-existing at base d089b91 (P33-05G §6) — no verdict weight.

## 5. Hygiene

- HEAD e7d705be94cce754f0488064fa13950c3c8cc08a == origin; `git status --porcelain` empty at start and end (the reviewer probe file was removed from the main tree).
- Worktrees created: `wt-p33-05gg` (removed, pruned; `ls /opt/data/tmp/probe123 | grep -c wt-p33-05gg` → 0).
- No product code changed by the reviewer.

## VERDICT

**FIX-FIRST.** F1's primary case is closed and the cell bites (override verified builder.go:432-434, providers wired, cell 4/4, reviewer mutation red). Residual: R1 — a bootable `require` server with no `--tls-host`, wildcard `--addr` and no advertised host gives `builderWSSURL() == ""`, so `generateConfigB64` passes a `ws://` request through with no `ca_pem` (measured `server=ws://139.99.209.235:7701/ws ca_pem=false`) — the F1 symptom survives, because the builder ignores the SAN `FallbackHost` the certificate was issued for; R2 — `--tls-host 0.0.0.0` or `--advertised-addr 0.0.0.0:7701` emits `wss://0.0.0.0:7743/ws` instead of falling back/refusing. Fix item 1 (mirror classifyTLSHosts' host fallback; reject unspecified hosts at every step; refuse rather than pass through when posture=require and no host resolves) + item 2 (cells + mutation for both).

P33-05GG FIX-FIRST — /opt/data/tmp/probe123/P33/P33-05GG_REVIEW.md · sha e7d705be94cce754f0488064fa13950c3c8cc08a · suite BuildEmbedsCA 4/4 ok 0.086s, agent cells ok 2.613s, protocol ok 0.492s, reviewer mutation red · open: R1 require + no tls-host + wildcard addr + no advertised → builderWSSURL "" → ws:// pass-through no ca_pem; R2 wildcard host emits wss://0.0.0.0:7743/ws
