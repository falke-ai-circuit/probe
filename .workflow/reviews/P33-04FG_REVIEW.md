VERDICT PASS P33-04F cells aa58a67 · cells f97db87 (test-only) · 10/10 P33 tests ok 8.350s · 3 mutations: foreign-CA guard, malformed-usable, plainSrv-when-empty each redden their cell · build/vet 0 gofmt 0 · F1: main worktree arrived dirty with the leafUsable CheckSignatureFrom guard removed (coder mutation leak, restored by reviewer) · open: A3d operator/T1 CT100

# P33-04FG — GATE of P33-04F (test-only cells for the three P33-04G s5 gaps)

```
unit: P33-04FG
workflow: wf_probe1
milestone: P33
owner: reviewer=P33-04FG GATE (P33-04F)
reviewed_by: reviewer
verdict: PASS
verdict_sha_of_head: aa58a678ed5de7c15560a2727d0d2c595c07bbb8
head: aa58a67 (P33-04F record), parent f97db87 (P33-04F cells), base b304840 (P33-04G gate)
repo: /opt/data/workspace-operative/probe (main, HEAD==origin; clean after F1 restore)
child artefact: /opt/data/tmp/probe123/P33/P33-04F_CELLS.md (4584 B)
toolchain: go1.25.0 stock, GOROOT=/opt/data/sdk/go1.25.0-stock, GOPATH=/opt/data/gopath, GOFLAGS=-mod=vendor
measured: 2026-12-28
```

SHAPE: `SHAPE none` — P33-04F adds test code only (one `_test.go`), no product path; cells reuse `p3304StartServer`/`ResolveTLS`/`StartTLS` from P33-04, no parallel helpers except `x509VerifyOptions` (4 lines) locally.

## 1. Diff — test-only

```
$ git show --stat f97db87
 internal/server/p3304f_tls_cells_test.go | 227 +++++++++++++++++++++++++++++++
 1 file changed, 227 insertions(+)
$ git show --stat aa58a67
 .workflow/reviews/P33-04F_CELLS.md | 82 ++++++++++++++++++++++++++++++++++++++
```
No production `.go`, no `web/dist`, no cmd. Build/vet/gofmt: `go build ./... && go vet ./...` → BUILD_VET_OK; `gofmt -l internal/server/p3304f_tls_cells_test.go | wc -l` → 0.

## F1 — main worktree arrived DIRTY with a product mutation (blocking if left; restored)

At gate start, before I touched anything:

```
$ git status --porcelain
 M internal/server/tls_posture.go
$ git diff internal/server/tls_posture.go
@@ -300,9 +300,6 @@ func leafUsable(certPath, keyPath string, ca *x509.Certificate) bool {
 	if ca != nil && leaf.CheckSignatureFrom(ca) != nil {
 		return false          ← 3 lines DELETED (CheckSignatureFrom guard gone)
 	}
$ stat … 2026-12-28 19:44:56 UTC   (record commit aa58a67 at 19:14:49 UTC)
```

The committed tree is correct (`f97db87`/`aa58a67` touch the test + record only); the mutation exists only as an uncommitted working-tree edit, 30 min after the record commit, contradicting P33-04F_CELLS.md §3 (“restored with `git checkout -- internal/server/tls_posture.go` … `git status --porcelain` showed only the new untracked test file”). Effect if left: the next unit running `go test` or building from the main tree would fail `TestP33_04F_ForeignCALeafReissued` and would ship an issuer that accepts a leaf signed by a foreign CA (A3c regression). I restored the file with `git checkout -- internal/server/tls_posture.go` (`git status --porcelain | wc -l` → 0) and committed no source change. This is a coder mutation-leak process defect, not a defect in the committed cells — verdict unaffected.

## 2. The three cells, read at f97db87 (227 lines) — real path, load-bearing

Helpers: `p3304StartServer` (p3304_tls_posture_test.go:432-443) calls `NewServerWithTLSRateLimit` + `SetTLSPosture` + `srv.StartTLS("", "")` on a goroutine — the real serve path; `p3304WriteLeafWithLifetime` (:177) signs with `cm.caCert`/`cm.caKey` of the named CA and writes into `tlsDir`; `p3304CAPool`/`p3304ReadLeaf` read the on-disk files. No mocked handshake.

(a) `TestP33_04F_RequireAbsentAbsent` — :35-111. `ResolveTLS` with `Posture: require, CADir, CADirExplicit: true, Addr: addr, TLSHosts: ["127.0.0.1"]`, `TLSAddr` absent, `Transition: false`; asserts `res.TLSAddr == "" && !res.Transition` (:48); real server start, `p3304WaitTCP`; **`srv.plainSrv != nil` → fatal** (:56-58); `srv.srv.Addr == addr` (:59); TLS 1.3 handshake with CA pool (:65-72); `https://addr/health` = 200 (:74-82); plaintext `GET /health` on the SAME addr must produce neither an `HTTP/` line (:95-97), nor `rerr == nil` (:98-100), nor a `net.Error` timeout (:101-103) — i.e. a 400 answer fails, a hang fails, only a genuine close/EOF/reset passes; second `net.Listen(addr)` must fail (:107-110) → the TLS listener owns `--addr` alone.
Bite: mutation M-A (below) → `:57 plainSrv must be nil when --tls-transition is absent`.

(b) `TestP33_04F_MalformedLeafReissued` — :120-170. First `ResolveTLS` → `serial0`; overwrite `server.crt` with `this is not a certificate\n` and `server.key` with `this is not a key\n`; capture log; second `ResolveTLS` MUST succeed (not refuse) (:140-143); same paths, `UseTLS`; on-disk leaf serial != `serial0` (:147-150); new leaf verifies vs CA pool with `ExtKeyUsageServerAuth` (:151-154); `[tls] issued server leaf serial=` in captured log (:155); server starts and TLS dial succeeds (:160-169).
Bite: mutation M-B (below) → `:147 leaf not PEM`.

(c) `TestP33_04F_ForeignCALeafReissued` — :175-227. Builds current CA and a second `other-ca` via `ResolveTLS`, stages a leaf signed by `other-ca` into the current `tls` dir via `p3304WriteLeafWithLifetime(…, otherDir, tlsDir, 90d)`; asserts staged serial == foreign (`:191`) and staged does NOT verify against the current pool (`:195-197`); restart with current CA must succeed (:200-203); serial changes (:208-210); re-issued leaf verifies against the current CA (:211) and must NOT verify against the foreign CA (:214-216); server starts; TLS dial with the current pool succeeds (:217-226).
Bite: M-C (below) → `:209 foreign-CA leaf was not re-issued (serial unchanged)`.

## 3. Run at clean aa58a67 + mutations

```
$ go test ./internal/server -run 'TestP33_04F|TestP33_02|TestP33_03|TestP33_04' -count=1 -v
--- PASS: TestP33_02_TLSPosture (0.00s)        --- PASS: TestP33_02_OffUnchanged (0.00s)
--- PASS: TestP33_03_IssueLeaf (2.47s)         --- PASS: TestP33_03_LeafRenewal (1.12s)
--- PASS: TestP33_04_ListenerMatrixAndHandshake (0.50s)
--- PASS: TestP33_04_TransitionTwoListeners (0.51s)
--- PASS: TestP33_04_SettingsState (0.06s)
--- PASS: TestP33_04F_RequireAbsentAbsent (0.54s)
--- PASS: TestP33_04F_MalformedLeafReissued (0.93s)
--- PASS: TestP33_04F_ForeignCALeafReissued (2.19s)
PASS  ok github.com/falke-ai-circuit/probe/internal/server 8.350s   (10/10)
```

Mutations (all run by me; worktree `/opt/data/tmp/probe123/wt-p33-04fg` at aa58a67, removed; repo clean):
- **M-C** (observed on the dirty main tree before restore — the exact edit in F1): `leafUsable` `CheckSignatureFrom` guard deleted → `--- FAIL: TestP33_04F_ForeignCALeafReissued (0.72s)` (foreign leaf not re-issued).
- **M-B** (my worktree): `leafUsable` returns true for non-CERTIFICATE PEM → `--- FAIL: TestP33_04F_MalformedLeafReissued (0.22s)` · `p3304f_tls_cells_test.go:147: leaf not PEM`.
- **M-A** (my worktree): `server.go` `if s.tlsTransition {` → `if s.tlsTransition || s.tlsAddr == "" {` (plainSrv opened when TLSAddr empty) → `--- FAIL: TestP33_04F_RequireAbsentAbsent (0.41s)` · `p3304f_tls_cells_test.go:57: plainSrv must be nil when --tls-transition is absent`.

## 4. Coverage judgment

P33-04G s5 named exactly three cell-less branches: (i) §2 matrix row `require | --tls-addr absent | --tls-transition absent`, (ii) malformed/unreadable leaf re-issue, (iii) superseded/foreign-CA leaf re-issue. All three now have committed cells driven through `ResolveTLS` + `StartTLS`, and each cell is red under its own mutation. **The gap is closed.**

Still without a committed cell (accepted at P33-04G, unchanged): **A3d** — CA files on the CT100 volume surviving `docker compose up -d --force-recreate` is an operator/T1 measurement (`pct exec 100`), not a repo cell. Also still uncelled and NOT in the §2/§3 row list: P33-04G N3 (a key that does not match the cert is judged usable by `leafUsable`, fails at ServeTLS load) — non-blocking, no design row; every §2/§3 acceptance row A2a–A2e/A3a–A3c now has a cell (A3b also live-verified at P33-04G), A3d is the only operator row.

## Notes

- N1 — `x509VerifyOptions` (:113-115) — the only new helper; wraps `VerifyOptions{Roots: pool, KeyUsages: [ServerAuth]}`; fine.
- N2 — `p3304WriteLeafWithLifetime` (pre-existing from P33-04) signs with the CA private key directly; it is a staging tool for the cell, not production code.
- N3 — The `RequireAbsentAbsent` cell leaves the transition path unexercised by design; transition is covered by `TestP33_04_TransitionTwoListeners`.

P33-04FG PASS — /opt/data/tmp/probe123/P33/P33-04FG_REVIEW.md · sha aa58a678ed5de7c15560a2727d0d2c595c07bbb8 · suite P33_02/03/04 + 3 new cells 10/10 ok 8.350s, build/vet 0, gofmt 0, 3 mutations red (foreign-guard, malformed-usable, plainSrv-when-empty) · open: A3d operator/T1 CT100; F1 coder mutation leak in main worktree was present at gate start and restored by reviewer
