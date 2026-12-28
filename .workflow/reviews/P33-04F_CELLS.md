# P33-04F — CELLS for the three unpinned P33-04 serve-side branches (test-only)

- unit: P33-04F (wf_probe1, milestone P33; gate gap named by /opt/data/tmp/probe123/P33/P33-04G_REVIEW.md §5)
- owner: coder
- repo: /opt/data/workspace-operative/probe, main
- base: `b304840`, code commit `f97db87`, record commit `<this artefact>`
- close header: reviewed_by: pending · verdict: pending · verdict_sha_of_head: f97db87
- diff: TEST-ONLY — `internal/server/p3304f_tls_cells_test.go` (227 lines, new). No production `.go` change.

## 1. Cells (internal/server/p3304f_tls_cells_test.go) — through the real ResolveTLS / StartTLS path

- `TestP33_04F_RequireAbsentAbsent` (branch a, §2 matrix row `require | --tls-addr absent | --tls-transition absent`):
  ResolveTLS with CADir, no TLSAddr, Transition false, Addr = free 127.0.0.1 port → resolves TLSAddr=="" and
  Transition==false; StartTLS via `NewServerWithTLSRateLimit` + `SetTLSPosture("require","",false)`;
  asserts: TLS 1.3 handshake on `--addr` with the CA pool completes, HTTPS GET /health = 200; a plaintext
  `GET /health HTTP/1.1` on the same address gets NO response — the read returns an error that is not a
  timeout and the bytes are not `HTTP/…`; `srv.plainSrv == nil`; the server owns the address alone (a second
  `net.Listen("tcp", addr)` fails).
- `TestP33_04F_MalformedLeafReissued` (branch b): issue CA+leaf, overwrite `server.crt` and `server.key` with
  garbage → second ResolveTLS succeeds (no refusal), leaf serial changed, new leaf verifies against the CA
  (serverAuth), log contains `[tls] issued server leaf serial=`, then the server starts on a free addr and a
  TLS dial with the CA pool (ServerName 127.0.0.1) completes.
- `TestP33_04F_ForeignCALeafReissued` (branch c): two CAs (current `caDir`, `otherDir`); stage a leaf signed by
  the OTHER CA into the current `tlsDir` (asserted: it does NOT verify against the current CA); ResolveTLS with
  the current CA succeeds, serial changed, new leaf verifies against the current CA with ExtKeyUsageServerAuth
  and FAILS against the foreign CA; server starts and a TLS dial with the current CA completes.

## 2. Run output

```
$ go test ./internal/server -run 'TestP33_04F|TestP33_02|TestP33_03|TestP33_04' -count=1
ok  github.com/falke-ai-circuit/probe/internal/server  2.501s
```
(10 top-level cells: the 7 from P33-04 + the 3 new. New-cell verbose run at green:)
```
--- PASS: TestP33_04F_RequireAbsentAbsent (0.25s)
--- PASS: TestP33_04F_MalformedLeafReissued (0.13s)
--- PASS: TestP33_04F_ForeignCALeafReissued (0.23s)
PASS
ok  github.com/falke-ai-circuit/probe/internal/server  0.621s
```

## 3. Mutation (throwaway edit, restored with `git checkout -- internal/server/tls_posture.go`)

Guarded branch removed: `leafUsable` issuer check disabled (`if ca != nil && false && leaf.CheckSignatureFrom(ca) != nil`).
```
--- FAIL: TestP33_04F_ForeignCALeafReissued (0.19s)
    p3304f_tls_cells_test.go:209: foreign-CA leaf was not re-issued (serial unchanged)
FAIL
FAIL	github.com/falke-ai-circuit/probe/internal/server	0.195s
```
After restore: `git status --porcelain` showed only the new untracked test file; the full P33 run above is green.

## 4. Build / vet / gofmt

```
export GOROOT=/opt/data/sdk/go1.25.0-stock PATH=/opt/data/sdk/go1.25.0-stock/bin:$PATH GOPATH=/opt/data/gopath GOFLAGS=-mod=vendor
go build ./...                        → exit 0
go vet ./internal/server              → exit 0
gofmt -l internal/server/p3304f_tls_cells_test.go | wc -l → 0
```

## 5. `git show --stat f97db87`

```
f97db87 P33-04F: cells for the three unpinned P33-04 serve-side branches (test-only)
 internal/server/p3304f_tls_cells_test.go | 227 ++++++++++++++++++++++++++++++++
 1 file changed, 227 insertions(+)
```

## 6. Findings / open items

- Behaviour matches the gate's description for all three branches: (a) one TLS listener on `--addr`, plaintext
  closed with no response; (b) malformed leaf re-issued, server starts; (c) foreign-CA leaf re-issued and the
  new leaf verifies only against the current CA. No vacuous cell.
- OPEN (unchanged, not in this unit): A3d — live CA files on the CT100 volume surviving a recreate — stays
  operator/T1; the `plaintext curl 000` assertion relies on the `tlsSniffListener` closing non-0x16 first bytes
  (already production behaviour since 266eb17).

## 7. Close

P33-04F PASS — /opt/data/tmp/probe123/P33/P33-04F_CELLS.md · sha f97db87 · suite P33_02/03/04/04F 10 cells ok 2.501s, build/vet 0, gofmt 0, issuer-guard mutation red · open: A3d live CT100 volume stays operator/T1
