# P33-07F — FIX-FIRST F1+F2+F3 of adversarial gate P33-07

- unit: P33-07F (wf_probe1, milestone P33; fix of /opt/data/tmp/probe123/P33/P33_07.md §0 F1, F2, F3)
- owner: coder
- repo: /opt/data/workspace-operative/probe, main
- base: f216b29 (== origin at dispatch); code commit: b40febd; record commit: <this artefact>
- close header: reviewed_by: pending (re-gate P33-07R booked on close) · verdict: pending · verdict_sha_of_head: b40febd

## F1 — supervisor/serve-factory allowed_cidr default (`cmd/probe/main.go`)

- `cmd/probe/main.go:336-341` — NEW `const defaultAllowedCIDR = "100.64.0.0/10"` (same string as `cmd/probe/serve.go:48`, `cmd/probe-server/main.go:53`, `cmd/probe/config.go` applyDefaults).
- `cmd/probe/main.go:345-354` — NEW `defaultSupervisorServeConfig()` — the serve config the two supervisor branches (`runSupervisor` with no `server` section and `runSupervisorWithAutoStart`) start with; `allowed_cidr` = `defaultAllowedCIDR`. Both inline maps (old :130 and :273) now call it.
- `cmd/probe/main.go:358-381` — NEW `applyServeFactoryDefaults(opts *modes.ServerOptions)`: zero-value defaults incl. `if opts.AllowedCIDR == "" { opts.AllowedCIDR = defaultAllowedCIDR }`; the serve factory closure (:~400) now calls it instead of the inline block whose old default was `"0.0.0.0/0"`.
- No default produces `0.0.0.0/0`. `internal/server/server.go:819` (`0.0.0.0/0` = filter inactive) unchanged — operator-explicit opt-out preserved (cell `explicit_escape_hatch_preserved`).

### Grep `0.0.0.0/0` (whole repo, non-binary, excluding node_modules/.git/dist)

| hit | verdict |
|---|---|
| `cmd/probe-server/main.go:53` flag default `100.64.0.0/10`, help text `Set to 0.0.0.0/0 to disable` | keep — help text only, not a default |
| `cmd/probe/serve.go:48` same | keep — help text only |
| `cmd/probe/main.go:130/273/375` (old) | change — now `defaultAllowedCIDR` / `applyServeFactoryDefaults` |
| `cmd/probe/main.go:339` | new comment only |
| `internal/server/server.go:258-259, :815-819` (`SetAllowedCIDR`: `cidr == "" \|\| cidr == "0.0.0.0/0"` → filter inactive) | keep — the required explicit `--allowed-cidr 0.0.0.0/0` escape hatch |
| `DESIGN_PHASE4.md:103`, `reviews/P11-04_CHAIN_PROOF.md:35,177`, `.workflow/analyst/P10-02*:88`, `.workflow/analyst/P10-05*:161`, `.workflow/reviews/P36-13*:22`, `.workflow/reviews/P33-07_REVIEW.md` | keep — historical design/review artefacts, not code defaults |

## F2 — unified config carries `ca_pem` (`cmd/probe/config.go`)

- `cmd/probe/config.go:64-68` — `ClientConfig.CAPEM string \`json:"ca_pem,omitempty"\`` (same tag as `cmd/probe-client/main.go:154` and `cmd/probe/connect.go:47`).
- `cmd/probe/config.go:376-380` — `ToAgentConfig` sets `CAPEM: []byte(c.CAPEM)`; `CertPath: c.Cert` stays the path form; `protocol.tlsConfigFor` ca_pem-first precedence untouched.
- Example/template unified config enumerating client keys: NONE in the repo (no .json/.yaml unified config template; README's "Config File Fields" list is the flat probe-client schema, which already carries `ca_pem` via P33-05). Nothing to edit.

## F3 — require + operator `--cert-file/--key-file`: embedded anchor must verify the served leaf

Chosen behaviour: **(a) embed the anchor that actually verifies the served leaf; refuse when none does.**
Named refusal (exact string):
`build: --tls-posture require with --cert-file/--key-file but no CA signs the served leaf — pass --ca-dir before building agents`

- `internal/server/server.go:535-540` — NEW `errBuildNoLeafAnchor`.
- `internal/server/server.go:547-602` — NEW `Server.builderCAPEM() ([]byte, error)`:
  - posture != require or no active cert pair (`certFile == "" || keyFile == ""`) → CA-manager CA PEM as before.
  - posture == require with a cert pair: read + parse the served leaf (`s.certFile`), collect intermediates from the same file; x509-verify the leaf against candidate anchor #1 = CA manager's CA (`x509.VerifyOptions{Roots: anchorPool, Intermediates, KeyUsages: ServerAuth}`); on success return the CA PEM.
  - else if the leaf is self-signed (issuer == subject and `CheckSignature` with the leaf's key) → verify the leaf against a pool holding the leaf itself and return the leaf as its own trust anchor PEM.
  - else return `errBuildNoLeafAnchor` (build refused; no unrelated CA emitted).
- `internal/server/builder.go:132-137, :171, :179-187` — `caPEMProvider`/`SetCAPEMProvider`/`caPEM()` now `func() ([]byte, error)`; `generateConfigB64` (:462-469) propagates the error before the ca_pem check, so the refusal aborts the build with empty config. The no-CA refusal string and wss-only condition unchanged.
- `internal/server/server.go:523,1246,1257` — provider wiring now `func() ([]byte, error) { return s.builderCAPEM() }`.
- `internal/server/p3305_build_embed_ca_test.go:37` — test closure updated to the new signature.

## Cells

`cmd/probe/p3307f_test.go` (NEW, 69 lines):
- `TestP33_07F_SupervisorCIDRDefault` — `serve_factory_default_is_tailnet_only`, `supervisor_default_serve_config_is_tailnet_only`, `explicit_escape_hatch_preserved`.
- `TestP33_07F_ClientCAPEMReachesAgentConfig` — JSON `client.ca_pem` → `ToAgentConfig().CAPEM` byte-equal, `CertPath` preserved.

`internal/server/p3307f_certpair_test.go` (NEW, 232 lines):
- `TestP33_07F_CertPairBuildTrustAnchor` — `self-signed-leaf-embeds-leaf-not-unrelated-CA` (emitted `ca_pem` verifies the served leaf; is not the unrelated CA manager PEM), `foreign-CA-signed-leaf-without-issuer-refuses` (exact named refusal, empty config), `CA-manager-signed-leaf-embeds-CA` (regression: CA-signed leaf still embeds the CA manager CA).

```
$ go test ./cmd/probe -run TestP33_07F -count=1 -v
--- PASS: TestP33_07F_SupervisorCIDRDefault (0.00s)  [3 subtests PASS]
--- PASS: TestP33_07F_ClientCAPEMReachesAgentConfig (0.00s)
ok  github.com/falke-ai-circuit/probe/cmd/probe  0.005s

$ go test ./internal/server -run TestP33_07F -count=1 -v
--- PASS: TestP33_07F_CertPairBuildTrustAnchor (0.37s)  [3 subtests PASS]
    p3307f_certpair_test.go:168: embedded anchor verifies served leaf (leaf sha raw len=353, unrelated CA len=635)
    p3307f_certpair_test.go:195: build refused: build: --tls-posture require with --cert-file/--key-file but no CA signs the served leaf — pass --ca-dir before building agents
ok  github.com/falke-ai-circuit/probe/internal/server  0.378s
```

Full suites (`go test ./cmd/probe ./internal/server ./internal/agent ./internal/protocol -count=1`):
```
ok   github.com/falke-ai-circuit/probe/cmd/probe        22.026s
ok   github.com/falke-ai-circuit/probe/internal/agent   30.722s
ok   github.com/falke-ai-circuit/probe/internal/protocol 1.081s
FAIL github.com/falke-ai-circuit/probe/internal/server  270.181s
  --- FAIL: TestP3110A_RealAgentDualFallsBackToPlaintext (p3110a_agent_half_test.go:175: timed out waiting for the plaintext fallback registration)
  --- FAIL: TestP3113_NoEnrollmentRecordStillRefusesNoPin (p3113_enroll_k2_test.go:607: timed out waiting for the plaintext fallback registration)
```
Both failures are pre-existing at base d089b91 (gate §4/§6), unrelated to this diff; no other server failure.

## Mutations (in place, restored byte-identical with `cmp`, `git status --porcelain` empty before commit)

M1 — factory default reverted to `0.0.0.0/0` (`opts.AllowedCIDR = "0.0.0.0/0"` in `applyServeFactoryDefaults`) →
```
--- FAIL: TestP33_07F_SupervisorCIDRDefault/serve_factory_default_is_tailnet_only (0.00s)
    p3307f_test.go:21: serve factory allowed_cidr default = "0.0.0.0/0", want "100.64.0.0/10" (IP filter must not default off)
```
M1b — `defaultAllowedCIDR` constant reverted to `0.0.0.0/0` →
```
--- FAIL: TestP33_07F_SupervisorCIDRDefault/serve_factory_default_is_tailnet_only (0.00s)
    p3307f_test.go:21: serve factory allowed_cidr default = "0.0.0.0/0", want "100.64.0.0/10" ...
--- FAIL: TestP33_07F_SupervisorCIDRDefault/supervisor_default_serve_config_is_tailnet_only (0.00s)
    p3307f_test.go:28: supervisor default serve allowed_cidr = 0.0.0.0/0, want 100.64.0.0/10
```
M2 — drop `CAPEM: []byte(c.CAPEM)` from `ToAgentConfig` →
```
--- FAIL: TestP33_07F_ClientCAPEMReachesAgentConfig (0.00s)
    p3307f_test.go:64: agent.Config.CAPEM = "", want the client.ca_pem text
```
M3 — `builderCAPEM` returns the CA manager CA without verification (`if true { return anchor, nil }`) →
```
--- FAIL: TestP33_07F_CertPairBuildTrustAnchor (0.35s)
    --- FAIL: self-signed-leaf-embeds-leaf-not-unrelated-CA (0.12s)
        p3307f_certpair_test.go:159: emitted ca_pem does not verify the served leaf: x509: certificate signed by unknown authority
    --- FAIL: foreign-CA-signed-leaf-without-issuer-refuses (0.12s)
        p3307f_certpair_test.go:186: build succeeded with an anchor that does not verify the served leaf: eyJjYV...ayJ9
```

## Build / vet / gofmt

```
go build ./...   → exit 0
go vet ./...     → exit 0
gofmt -l <7 touched files> | wc -l → 0
git status --porcelain → empty at code commit b40febd
```

## `git show --stat b40febd`

```
b40febd P33-07F: F1 supervisor allowed_cidr default 100.64.0.0/10 (factory + default serve config); F2 ClientConfig.ca_pem -> agent.Config.CAPEM; F3 cert-pair require build embeds/refuses by x509-verified leaf anchor; cells + mutations
 cmd/probe/config.go                          |  27 ++--
 cmd/probe/main.go                            |  92 ++++++-----
 cmd/probe/p3307f_test.go                     |  69 ++++++++
 internal/server/builder.go                   |  21 ++-
 internal/server/p3305_build_embed_ca_test.go |   2 +-
 internal/server/p3307f_certpair_test.go      | 232 +++++++++++++++++++++++++++
 internal/server/server.go                    |  76 ++++++++-
 7 files changed, 456 insertions(+), 63 deletions(-)
```

## Open items

- P3110A / P3113 remain pre-existing failures at base d089b91 (same text/timeout in the base runs).
- N1 (carried from P33-05R, non-blocking): the operator cert-pair door still bypasses `classifyTLSHosts` at boot, so the builder host is not compared with the leaf SANs; the builder now reads and x509-verifies the served leaf only for the embedded anchor (no SAN-host comparison added — out of F3's blocking scope).
- Observation from the F1 cell (not changed, out of scope): `internal/modes.ServerOptions` has no `json:` tags, so underscore JSON keys in the supervisor serve config (`allowed_cidr`, `registry_path`, `enrollment_path`, …) do not unmarshal into it (measured: `json.Unmarshal({"allowed_cidr":"x"}, &modes.ServerOptions{})` leaves `AllowedCIDR == ""`). The live behaviour therefore comes from the factory default (now `100.64.0.0/10`); an operator-specified `allowed_cidr` in a unified config does not currently reach `ServerOptions` and would need its own unit.
- F1 grep hits outside code: docs/design/review artefacts listed above kept as historical examples.

P33-07F PASS — /opt/data/tmp/probe123/P33/P33-07F_FIX.md · sha b40febd · suite cmd/probe ok 22.026s, agent ok 30.722s, protocol ok 1.081s, server 270.181s (2 pre-existing P3110A/P3113 only), TestP33_07F cmd 4 PASS + server 3 PASS, build/vet 0, gofmt 0, mutations M1/M1b/M2/M3 red · open: P3110A/P3113 pre-existing at d089b91; modes.ServerOptions no json tags (allowed_cidr key ignored, default applies)
