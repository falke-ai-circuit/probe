VERDICT FIX-FIRST P33-05 CA distribution 1544074 (code e09beea) · cells CAEmbed 2/2 + PEMWinsOverCert + P32_02_CA_Mismatch 1.758s; BuildEmbedsCA 2/2 0.108s; protocol ok 0.386s; 3 mutations red · F1: builder never sets `server` to wss://<tls-host>:<tls-port>/ws — configMap["server"] = build.ServerURL verbatim, ws:// under require yields no ca_pem and an unreachable agent · pre-existing P3110A/P3113 reproduced at d089b91

# P33-05G — GATE of P33-05 (CA distribution, design §4 A4a-A4d)

```
unit: P33-05G
workflow: wf_probe1
milestone: P33
owner: reviewer=P33-05G GATE (P33-05)
reviewed_by: reviewer
verdict: FIX-FIRST
verdict_sha_of_head: 154407422232986beab794bf896dd2b7303c5869
head: 1544074 (P33-05 record), parent e09beea (P33-05 code), base d089b91 (P33-04FG gate)
repo: /opt/data/workspace-operative/probe (main, HEAD==origin, clean)
child artefact: /opt/data/tmp/probe123/P33/P33_05.md (7885 B, header reviewed_by pending)
design: /opt/data/tmp/probe123/P33/P33_02.md §4 (lines 242-310), field table line 257, site map line 459, A4 rows 304-307
toolchain: go1.25.0 stock, GOROOT=/opt/data/sdk/go1.25.0-stock, GOPATH=/opt/data/gopath, GOFLAGS=-mod=vendor
measured: 2026-12-28
```

SHAPE: `SHAPE parallel internal/protocol/websocket.go:TLSConfigForPEM` beside `TLSConfigFor` — the design (§4) mandates a second constructor so `ca_pem` never touches a file; same MinVersion/AppendCertsFromPEM body, no skip-verify arm. All other added code extends existing symbols (`Dial`/`DialWithTimeout` gain a `caPEM []byte` param; `BuilderManager.caPEMProvider`; `ClassifyDialFailure` already had policy branches from P32-02).

## 1. Diff — 10 files, +421/-57 (`git show --stat e09beea`)

`cmd/probe-client/main.go` 38 | `cmd/probe/connect.go` 38 | `internal/agent/agent.go` 5 | `internal/agent/p2313_inbound_decrypt_test.go` 2 | `internal/agent/p3305_ca_embed_test.go` 188 | `internal/protocol/p1901_tls_test.go` 24 | `internal/protocol/websocket.go` 40 | `internal/server/builder.go` 35 | `internal/server/p3305_build_embed_ca_test.go` 99 | `internal/server/server.go` 9. Record `1544074` adds `.workflow/reviews/P33_05.md` (120). Verified: cmd diffs are gofmt re-alignment of the ConfigFile block + one new field/wiring line each; no other product change.

## 2. A4a — CA in the config, PEM in, TLS1.3, no skip-verify — VERDICT: holds

- Both schemas carry `CAPEM string \`json:"ca_pem,omitempty"\``: cmd/probe-client/main.go:152-154 and cmd/probe/connect.go:45-47; wired `CAPEM: []byte(fcfg.CAPEM)` at main.go:476 and connect.go:230; `agent.Config.CAPEM []byte` at agent.go:152-154; the single dial site agent.go:631 passes `a.cfg.CAPEM` into `protocol.DialWithTimeout`.
- `tlsConfigFor` (websocket.go:66-71): `if len(caPEM) > 0 { return TLSConfigForPEM(caPEM) }`, else `TLSConfigFor(certPath)` (P19-01 rule untouched). `TLSConfigForPEM` (:49-59): `&tls.Config{MinVersion: tls.VersionTLS13}`, `x509.NewCertPool`, `AppendCertsFromPEM` false → `failed to parse ca_pem`, `RootCAs` set, no `InsecureSkipVerify` field anywhere in the function. `Dial`/`DialWithTimeout` (:108-135) carry `caPEM []byte` and pass it to `tlsConfigFor`.
- No file write for the PEM: `grep -n "TempFile\|WriteFile\|CreateTemp" internal/protocol/websocket.go` → 0 hits.
- Cell `TestP33_04_CAEmbed` — `matching_ca_pem_connects`: dial with `Config{CAPEM: caPEM}` (CertPath empty) succeeds, server sees a TCP connection, `TLSConfigForPEM(caPEM).RootCAs != nil`; `mismatched_ca_pem_fails_with_x509`: dial with a different CA's PEM fails, error contains `x509`, server saw the connection (handshake attempted), `ClassifyDialFailure(err) == failurePolicy`.

## 3. A4b — builder embeds CA; no key; refusal — VERDICT: acceptance row holds, **server-URL requirement does NOT → F1**

What holds:
- `generateConfigB64` (builder.go:404-443): for `wss://` `caPEM := bm.caPEM()`; `configMap["ca_pem"] = string(caPEM)`; empty → `build: server URL is wss:// but no CA is loaded — pass --ca-dir before building agents` (exact design string). `cert` key never written (only `ca_pem`, `server`, `token`, `name`, `mode`, `permissions`, `capabilities` + optionals).
- Provider wired to the real CA manager: server.go:519 (NewServer), :1195 (SetCADir), :1205 (SetBuilderPath) → `s.caManager.CACertPEM()` (enrollment.go:194-198 returns `caCertPEM`, which is set from the cert PEM at :296/:342, never the key).
- Cell `TestP33_04_BuildEmbedsCA` (99 lines): decodes `configB64`; asserts `ca_pem` non-empty, `AppendCertsFromPEM` accepts, no `PRIVATE KEY` in `ca_pem` (and in the whole decoded JSON), no `cert` key, `m["server"] == build.ServerURL`; subtests: no CA loaded → error containing the exact refusal string; `ws://` build → no `ca_pem`.

**F1 (blocking, A4b gap) — the builder never sets `server` to `wss://<tls-host>:<tls-port>/ws`; it echoes the request's ServerURL.**
- Design §4 field table (P33_02.md:257): "`configMap[\"server\"]` is **set to `wss://<tls-host>:<tls-port>/ws` in the same map`"; §8 site map (:459): "`configMap[\"ca_pem\"]` from `CACertPEM()`; **`server` becomes `wss://…`**; `cert` is never emitted; build FAILS when `wss` and no CA".
- Code: builder.go:406 `"server": build.ServerURL` — unchanged from before this unit; the wss branch (:417) is gated only on `strings.HasPrefix(strings.ToLower(build.ServerURL), "wss://")`. Nothing in the server derives a wss URL from `--tls-addr`/`--tls-posture`/`--tls-host` (repo grep for `wss://` producers in non-test server code: builder.go:417 check only; `web/src/pages/Builder.tsx:31` hard-codes a default `wss://localhost:7700/ws`). The coder confirms it in P33_05.md §Open items: "a server-derived TLS URL (from `--tls-host` / `--tls-addr`) is not built here".
- Consequence measured against the design's own goal: under `--tls-posture require` the plaintext listener is not opened (P33-04G live-measured), so a build request with a `ws://` ServerURL (the pre-TLS operator value) succeeds, emits **no `ca_pem`**, and produces an embedded agent whose `server` is plaintext on a TLS-only port — the exact "agent that cannot verify/connect" class D-4b exists to refuse. The cell cannot catch this: it asserts `m["server"] == build.ServerURL` (echo of the input) and never tests a build performed by a server in `require`.
- Not acceptable as merely an open item: the design states the builder sets the value (two places), the check is one of the four A4 rows' subject, and the gap survives a builder that is otherwise correct.

**Item 1 (fix):** give `BuilderManager` the server's TLS endpoint the same way it gets the CA — a provider from `Server` (e.g. `SetWSSURLProvider(func() string { … })` built from the active `--tls-posture`/`--tls-host`/`--tls-port`(=`--tls-addr` port)/`/ws`), and in `generateConfigB64`: when the server is in `require` (or a TLS listener is active) set `configMap["server"]` to that wss URL (replacing/overriding a plaintext `ServerURL`, or refusing a `ws://` request with a named error — state which in the artefact); when no TLS endpoint exists, keep today's `ServerURL` pass-through. **Item 2 (cell):** extend `TestP33_04_BuildEmbedsCA` with a case where the builder is wired to a server `require` endpoint and a build with `ws://…` input yields `server == "wss://<tls-host>:<tls-port>/ws"` (or the named refusal) and a `ca_pem`; mutation: revert the assignment to `build.ServerURL` → cell red.

## 4. A4c — precedence ca_pem → cert → P19-01; no key material — VERDICT: holds

- `tlsConfigFor` (websocket.go:66-71) checks `len(caPEM) > 0` FIRST and returns before any `os.ReadFile(certPath)` — no cert read when ca_pem is set. `Dial`/`DialWithTimeout` same path (:135).
- Cell `TestP33_04_CA_PEMWinsOverCert`: dial with `certPath="/nonexistent/ca-cert-path.pem"` + valid `caPEM` connects. Mutation M1 (order swapped) → `read cert: open /nonexistent/ca-cert-path.pem: no such file or directory` FAIL.
- No key: `generateConfigB64` writes only `ca_pem` from `CACertPEM()`; cell asserts `strings.Contains(raw, "PRIVATE KEY") == false`. (Also `ca_pem` is only the cert PEM.)

## 5. A4d — TLS verification failure is POLICY; walk does not hop — VERDICT: holds

- `ClassifyDialFailure` (walker.go:52-79): unauthorized dial → policy; `*SealedRefusal` → policy; `*tls.CertificateVerificationError` → policy; `x509.UnknownAuthorityError` → policy; `x509.HostnameError` → policy; else transport. The walk advances only on transport (`walker.go:330`).
- Cell `TestP32_02_CA_MismatchDoesNotFailover`: cand0 leaf signed by a foreign CA, agent trusts only the good CA; asserts cand0 dialled ≥1, **cand1 dials == 0**, the raw error contains `x509`, and `ClassifyDialFailure(err) == failurePolicy`. Passed (1.33s).
- Mutations: M3 (certErr branch returns transport) → `p3305_ca_embed_test.go:175: TLS verification failure on candidate 0 advanced the walk: candidate 1 dialled 2 times, want 0` + `CAEmbed/mismatched_ca_pem_fails_with_x509` fails at :138 (`classified as transport, want policy`). M2 (builder refusal removed) → `TestP33_04_BuildEmbedsCA/no_CA_loaded_fails_the_build` FAIL at :79.

## 6. Suite + mutations + pre-existing failures

```
$ go test ./internal/agent -run 'TestP33_04_CAEmbed|TestP33_04_CA_PEMWinsOverCert|TestP32_02_CA_MismatchDoesNotFailover' -count=1 -v
--- PASS: TestP33_04_CAEmbed (0.28s)  [matching_ca_pem_connects, mismatched_ca_pem_fails_with_x509]
--- PASS: TestP33_04_CA_PEMWinsOverCert (0.09s)
--- PASS: TestP32_02_CA_MismatchDoesNotFailover (1.33s)
ok  github.com/falke-ai-circuit/probe/internal/agent  1.758s
$ go test ./internal/server -run 'TestP33_04_BuildEmbedsCA' -count=1 -v
--- PASS: TestP33_04_BuildEmbedsCA (0.10s) [no_CA_loaded_fails_the_build, ws_URL_needs_no_CA]
ok  github.com/falke-ai-circuit/probe/internal/server  0.108s
$ go test ./internal/protocol -count=1        → ok 0.386s
```

Mutations at 1544074 in throwaway worktree `/opt/data/tmp/probe123/wt-p33-05g` (removed; repo clean): M1 precedence swap → `TestP33_04_CA_PEMWinsOverCert` FAIL; M2 builder refusal deleted → `no_CA_loaded_fails_the_build` FAIL; M3 certErr policy→transport → `TestP32_02_CA_MismatchDoesNotFailover` + `CAEmbed` mismatch FAIL. Each mutation reverts via `git checkout --`. Reviewer mutations match the coder's three; cells bite.

**P3110A / P3113 judgement — PRE-EXISTING, not a P33-05 regression.** Ran the two tests myself at HEAD 1544074: `TestP3110A_RealAgentDualFallsBackToPlaintext` FAIL 3.03s `p3110a_agent_half_test.go:175: timed out waiting for the plaintext fallback registration`; `TestP3113_NoEnrollmentRecordStillRefusesNoPin` FAIL 3.08s `p3113_enroll_k2_test.go:607: same message`; suite `FAIL 6.173s`. Same two, same messages, at clean base d089b91 in a throwaway worktree (`/opt/data/tmp/probe123/wt-p33-05g-base`): FAIL 3.04s / 3.33s, `FAIL 6.405s`. Path check: both cells build `agent.New(agent.Config{URL: ws://…, E2EEnabled:false, AgentSec: dual})` in-package — a plaintext dial; the only P33-05 edit on that path is the added `CAPEM` argument (nil) to `DialWithTimeout`, and `websocket.go` uses `tlsConfigFor` only in the `wss` branch; the config-schema diffs (`cmd/probe-client`, `cmd/probe/connect`) are not compiled into these server-package cells. No P33-05 change causes them. Failing identically at base → pre-existing; not fixed here, no verdict weight.

## Hygiene

- `git status --porcelain` at open and close → empty; HEAD 1544074 == origin.
- No product file mutated in the main tree; all four worktrees I created (`wt-p33-05g` ×3 runs, `wt-p33-05g-base`) removed and pruned (`ls /opt/data/tmp/probe123 | grep -c wt-p33-05g` → 0).

## Notes (non-blocking)

- N1 same as F1 evidence: `m["server"] == build.ServerURL` is asserted in the cell, so the echo is pinned, not the design value; fix item 2 replaces that assertion.
- N2 `TLSConfigForPEM` has no skip-verify arm by construction; `PROBE_TLS_SKIP_VERIFY` only affects the `cert`-path fallback inside `TLSConfigFor` (design-consistent: an explicit env opt-out remains available for the path form, not for `ca_pem`).
- N3 `p2313_inbound_decrypt_test.go` and `p1901_tls_test.go` changes are call-site adaptations to the new `Dial`/`DialWithTimeout` signature (nil `caPEM`), mandated, not behaviour changes.

## VERDICT

**FIX-FIRST** — A4a, A4c, A4d hold with load-bearing cells and red mutations; A4b's emit/refusal half holds, but the design's §4 field-table requirement that the builder set `configMap["server"]` to `wss://<tls-host>:<tls-port>/ws` is not implemented (builder.go:406 echoes `build.ServerURL`; no wss derivation anywhere) and has no cell (the cell asserts the echo). Item 1: builder sets/overrides `server` with the server's wss endpoint when TLS is active, or refuses a `ws://` build under `require` with a named error. Item 2: cell + mutation for that path. Pre-existing P3110A/P3113 failures reproduce at base d089b91 — not from this unit.

P33-05G FIX-FIRST — /opt/data/tmp/probe123/P33/P33-05G_REVIEW.md · sha 154407422232986beab794bf896dd2b7303c5869 · suite agent cells 3/3 ok 1.758s, BuildEmbedsCA 2/2 ok 0.108s, protocol ok 0.386s, 3 mutations red, P3110A/P3113 pre-existing at d089b91 · open: F1 builder does not set server=wss://<tls-host>:<tls-port>/ws (cfgMap["server"]=build.ServerURL; ws:// under require → no ca_pem, unreachable agent), needs cell
