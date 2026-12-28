VERDICT PASS P33-04 serve TLS wiring 266eb17 · gated 2e3d0db · cells 7/7 (P33_02 17 cases, P33_03 issue/renewal, P33_04 matrix/transition/settings) ok 2.791s · P1804 ok 0.520s · build/vet 0 gofmt 0 · cause-(c) mutation red · live require+ca-dir: TLS 1.3, plaintext 000, https 200 · open: A3d (CT100 volume) is operator/T1

# P33-04G — GATE of P33-04 (SERVE TLS WIRING, design §2 + §3)

```
unit: P33-04G
workflow: wf_probe1
milestone: P33
owner: reviewer=P33-04G GATE (P33-04)
reviewed_by: reviewer
verdict: PASS
verdict_sha_of_head: 2e3d0db75178eb76b16e5b14757326373ecbda30
repo: /opt/data/workspace-operative/probe (main, clean, HEAD==origin)
head: 2e3d0db (P33-04 record), parent 266eb17 (P33-04 code), base 15941a6 (P36-17 record)
child artefact: /opt/data/tmp/probe123/P33/P33_04.md (10075 B)
toolchain (mine, same as coder): go1.25.0 stock, GOROOT=/opt/data/sdk/go1.25.0-stock, GOPATH=/opt/data/gopath, GOFLAGS=-mod=vendor
measured: 2026-12-28
```

SHAPE: `SHAPE reuse internal/server/tls_posture.go:ValidateTLSPosture` — one validator + one resolver in `internal/server`, both entrypoints call `server.ResolveTLS` (serve.go:230, main.go:243); no second copy of the rule in cmd/. Listener gate edit reuses `StartTLS` + a `tlsSniffListener` wrapper, no new listener goroutine for TLS.

## 1. Diff

```
$ git diff --stat 15941a6..266eb17
 cmd/probe-server/main.go                  |  57 ++-
 cmd/probe/serve.go                        |  57 ++-
 internal/server/p3304_tls_posture_test.go | 576 +++++++++++++++++++++
 internal/server/server.go                 |  96 +++--
 internal/server/settings_api.go           |  30 +-
 internal/server/tls_posture.go            | 493 +++++++++++++++++++++
 6 files changed, 1260 insertions(+), 49 deletions(-)
$ git show --stat 2e3d0db
 .workflow/reviews/P33_04.md | 101 ++++++++++++++++++++++++++++++++++++++  (record only)
```

No `internal/agent`, no `web/dist`, no DNAT/compose, no `.go` outside `internal/server` + the two cmds. Default posture `off` in both flag tables (serve.go:32 `fs.String("tls-posture", server.TLSPostureOff, …)`, main.go:37 `flag.String("tls-posture", server.TLSPostureOff, …)`); `ResolveTLS` maps `""` → `off` (tls_posture.go:376-378).

## 2. ValidateTLSPosture — the one rule (tls_posture.go:97-138)

Read against §2 (design lines 110-127). Every refusal is one string, flag named:

| input | code | live (my run) |
|---|---|---|
| `--tls-posture yes` | :106 `unknown --tls-posture %q: valid values are off and require` | `probe serve` exit 1; `probe-server` exit 1; `Error: unknown --tls-posture "yes": valid values are off and require` |
| off + `--tls-addr`/`--tls-transition` | :100-102 `--tls-addr requires --tls-posture require (…)` | `serve --tls-addr 127.0.0.1:17704` exit 1 |
| require + transition, no `--tls-addr` | :111-113 `--tls-transition requires --tls-addr — there is no separate plaintext address to keep open` | exit 1, exact string |
| require + full pair | :116-118 returns nil BEFORE the temp checks (cause (c) only when the CA is the source — §2) | case `require-pair-stray-tmp-ca` passes (pair + `--ca-dir /tmp/x` NOT refused) |
| require + half pair | :120-125 names the missing flag | `serve --tls-posture require --cert-file /c.pem` exit 1 `Error: --tls-posture require: --cert-file given without --key-file (a half pair is a boot error under require, not a plaintext server)` |
| require, no pair, `!caDirExplicit` | :127-129 `no certificate — pass both --cert-file and --key-file, or pass --ca-dir on a persistent volume so the leaf can be issued from the CA; refusing to serve plaintext` | exit 1, exact string; `ss -ltn \| grep -c 17701` → 0 |
| require + `--ca-dir /tmp/x` | :131-133 `--ca-dir %s is a temporary path — the CA there is container-layer and is lost on recreate; pass --ca-dir on a persistent volume` | exit 1, exact string |
| require + temp `--tls-dir` | :134-136 same for `--tls-dir` | case `require-tmp-tlsdir` |
| `caDirExplicit` | serve.go:139-144 / main.go:159-164: `PROBE_CA_DIR != ""` OR `fs.Visit` saw `ca-dir`; the `/tmp/probe-ca` default does not count | live: unset env + no flag → refused (above) |

`tlsIsTempDir` (:69-91): `filepath.Abs`+`Clean`, prefixes `/tmp`, `/var/tmp`, `os.TempDir()`; matches `abs == p || strings.HasPrefix(abs, p+"/")` — so `/tmpfoo` is not matched and `/tmp/x` is. Skips `""`/`"/"`. Cause (c) recorded in the design as cause (c) (no letter (e) — the deleted refusal is gone).

Live start with require + explicit ca-dir: see §4.

## 3. ResolveTLS order + issuance (tls_posture.go:374-420, 244-271, 287-368)

- order enforced in one function: off → `UseTLS = CertFile != "" && KeyFile != ""` (:387-390); require (1) pair → uses it, no CA touched (:393-397); (2) explicit `--ca-dir` → `loadForRequire` → CA fingerprint log → SAN classification → leaf usable? else `issueServerLeaf` (:400-419); (3) unreachable — `ValidateTLSPosture` refused before (no pair + !explicit returned at :127).
- `loadForRequire` (:244-271): mints ONLY when neither `ca.crt` nor `ca.key` exists (:253-258); partial material → error `incomplete CA material in %s: ca.crt present=%v ca.key present=%v` (:259-260); unreadable/malformed → `loadFromPEM` error; never re-mints over existing material.
- `leafUsable` (:287-310): rejects on read error, non-CERTIFICATE PEM, ParseCertificate error, `NotAfter` within 30 days (`time.Now().Add(30*24h).After(leaf.NotAfter)`), `leaf.CheckSignatureFrom(ca) != nil` (superseded CA), missing key file. A bad leaf is never its own refusal — it goes to `issueServerLeaf`, and only an issuance error returns `--tls-posture require: leaf %s unusable and re-issue failed: %v — refusing to serve plaintext` (:411-414). CA init error: `--tls-posture require: CA init failed in %s: %v — refusing to serve plaintext` (:401-403).
- `issueServerLeaf` (:314-368): ECDSA `curveForCA()` P-256, 90 days, `ExtKeyUsageServerAuth`, `IsCA:false`, serial 128-bit random, `writeFileAtomic` cert 0644 / key 0600, log `[tls] issued server leaf serial=%s notAfter=%s sans=%s` (:366).
- `logCAFingerprint` (:275-281): `[ca] ca.crt sha256=%x serial=%s notAfter=%s` — public cert only (`cm.caCert.Raw`), printed on every CA-source resolve (:404).
- File modes measured live: `600 run/ca/ca.key`, `644 run/ca/ca.crt`, `600 run/ca/tls/server.key`, `644 run/ca/tls/server.crt` (matches §3 table and cell IssueLeaf:246-259).
- SAN type rule (classifyTLSHosts :213-238): `net.ParseIP != nil` → `IPAddresses`; else `tlsValidHostname` → `DNSNames`; else error `invalid --tls-host value %q: not an IP and not a hostname`. `tlsValidHostname` (:167-189) rejects `:/ \ space [ ]`, empty labels, >63 per label, >253, leading/trailing `-`, non-alnum-hyphen. Empty `--tls-host` → `--addr` host when not `0.0.0.0`/`::`, else `FallbackHost` (:216-221) — live leaf `sans=IP:127.0.0.1` for `--addr 127.0.0.1:17702`; cell `default-sans-from-addr` covers both fallbacks.
- Cell IssueLeaf asserts: `IPAddresses=[139.99.209.235]` only, `DNSNames=[probe.example.net]` only, `VerifyHostname(IP) == nil`, `VerifyHostname(host) == nil`, IP not in DNSNames, `NotAfter` > 80d, one `[ca] ca.crt sha256=<64hex> serial=` line, one `[tls] issued server leaf` line.

## 4. Listener matrix + live measurements (my runs, binary built from 266eb17 by me)

`server.go` StartTLS (:1065-1110): `listenAddr = s.tlsAddr` if set else `s.addr`; transition (`:1088-1098`) opens `plainSrv` on `s.addr` with the WARNING line `[tls] WARNING: transition mode — plaintext listener %s is OPEN alongside TLS %s; --tls-transition must be removed to close it`; TLS serves `ServeTLS(tlsSniffListener{ln})` (:1110); `Close` closes `plainSrv` (:1136-1137).

Live (binary `/opt/data/tmp/probe123/p33-04g/probe`, fresh `run/ca` under `/opt/data/tmp/probe123/p33-04g` — not /tmp):

```
$ probe serve --tls-posture require --addr 127.0.0.1:17702 --ca-dir …/run/ca --token t --e2e=false
[ca] ca.crt sha256=eb1d310db879f0028b20f53c8119a6e5f32181dd9deee11aa17cef9795f04b93 serial=47130532148219656731928744889090394323 notAfter=2036-12-25T18:23:23Z
[tls] issued server leaf serial=308953524646220075963276557616986674261 notAfter=2027-03-28T18:23:23Z sans=IP:127.0.0.1
[server] starting TLS on 127.0.0.1:17702
openssl s_client → Protocol: TLSv1.3, subject=O=PROBE, CN=127.0.0.1, issuer=O=PROBE, CN=PROBE-CA
curl http://127.0.0.1:17702/health          → 000
curl --cacert run/ca/ca.crt https://127.0.0.1:17702/health → 200
```

- A2e closed live: require + `--ca-dir` + no pair → TLS listener only on `--addr` (no `--tls-addr`), handshake TLS 1.3, plaintext `000`, HTTPS with the CA `200`. That also covers the matrix row `require | absent | absent` which the committed cell file does NOT exercise (its listener cell passes `--tls-addr`).
- Corrupt-leaf re-issue live: wrote `not a certificate` into `run/ca/tls/server.crt`, restarted same argv → log `[ca] … serial=471305…` (same CA) + `[tls] issued server leaf serial=148323244954666114564897886443947580392`, `https_after_corrupt_leaf=200`; no refusal.
- Superseded-CA re-issue live: new empty `run2/ca` + old leaf/key copied in → log `[ca] … serial=94771030743200508130236526740645710793` (new CA) + `[tls] issued server leaf serial=249619772562337979431622567274138310832`, `https_after_superseded=200`. Confirms `CheckSignatureFrom` path never refuses on a foreign-CA leaf.
- `tlsSniffListener` (:454-493): peeks the first byte via `tlsSniffConn.Read`; `!= 0x16` → `Conn.Close()` and `io.EOF` (no bytes written) → plaintext client sees a closed socket (curl `000`), not Go's `400 Bad Request`. Sound and narrow: only wraps the TLS listener (the transition plaintext listener uses plain `http.Server{}` :1089); one byte consumed and replayed unchanged for TLS; hitless for any real ClientHello (0x16); the single-byte sniff adds no buffering beyond one byte. Edge: a non-TLS prober now gets a close rather than an error page — that is the design's intent (A2e).
- Transition cell: `TestP33_04_TransitionTwoListeners` dials both (plaintext GET 200 + TLS dial) and asserts the WARNING once. A2c settings state: `TestP33_04_SettingsState` covers `tlsStateFor` cases + HTTP `/api/v1/settings` `"state":"transition"` and `"require_tls"`; `tlsStateFor` (:64-73) returns `transition`/`require_tls` for require, leaves the off branches byte-identical (`ok_plain_http`, `tls_without_client_ca`, `ok_tls_mtls`).

## 5. Cells + mutation + non-regression

```
$ go test ./internal/server -run 'TestP33_02|TestP33_03|TestP33_04' -count=1
--- PASS: TestP33_02_TLSPosture            (17 sub-cases)
--- PASS: TestP33_02_OffUnchanged
--- PASS: TestP33_03_IssueLeaf             (5 sub-cases)
--- PASS: TestP33_03_LeafRenewal
--- PASS: TestP33_04_ListenerMatrixAndHandshake
--- PASS: TestP33_04_TransitionTwoListeners
--- PASS: TestP33_04_SettingsState
ok  github.com/falke-ai-circuit/probe/internal/server  2.791s
$ go test ./internal/server -run 'TestP1804' -count=1   → ok 0.520s
$ go build ./... && go vet ./...                         → OK
$ gofmt -l <6 changed files> | wc -l                     → 0
$ git status --porcelain | wc -l                         → 0 (after build)
```

Refusal cells are load-bearing, not vacuous: reviewer mutation in a worktree at 266eb17 removed the `tlsIsTempDir(caDir)` guard (:131-133) → `--- FAIL: TestP33_02_TLSPosture/require-tmp-ca` and `/require-vartmp-ca`, top-level `FAIL` (worktree removed, repo clean). The cases compare the error SUBSTRING per cause (`wantErr`), and the cause-(a) case `require-no-cert` only passes because `caDirExplicit=false` is refused before any stat. The OffUnchanged cell would go red if off stopped passing the pair through.

Coverage vs §2/§3 acceptance rows:
- A2a cell + live both binaries; A2b cell + live (exit 1, messages, no listener); A2c cell (the docker-logs form is the operator T1); A2d cell; A2e cell + live (mine); A3a cell; A3b cell + live (`[ca]` line); A3c cell.
- NOT covered by this unit: **A3d** — live CA files on the CT100 volume surviving a recreate is a `pct exec 100`/compose measurement, operator step of §6 T1 (not a coder cell; the repo has no CT100 access). Also the §2 matrix row `require|absent|absent` and the "malformed leaf / superseded CA" §3 branches have NO committed cell — I measured both live (§4); a future cell would pin them. And A2c's live `docker logs … | grep -c 'WARNING: transition mode'` is not run here (cell asserts the log line).

## Notes (non-blocking)

- N1 — transition mode starts `plainSrv.ListenAndServe` in a goroutine and only logs `[tls] transition plaintext listener stopped: %v` if the `--addr` bind fails; TLS keeps serving and `/api/v1/settings` still says `transition` while the plaintext doorway is actually closed. Bind failure is not a defined refusal in the design; worth a follow-up if transition is ever run with a busy `--addr`.
- N2 — `--tls-addr` equal to `--addr` with `--tls-transition` binds the plaintext listener first (:1089 goroutine) and then `net.Listen(listenAddr)` fails `address already in use`, so `StartTLS` returns an error and the process exits — loud, but not one of the §2 refusal strings (no matrix row covers the equality case).
- N3 — `leafUsable` only `Stat`s `server.key`; a key that does not match `server.crt` is judged usable, and the mismatch surfaces as a `ServeTLS` load error at boot (process exits, no plaintext served). Not in §3's list; the usual cause (mint path) always writes a matching pair.
- N4 — `tlsSniffConn.Read` sets `checked` on the first `Read`; if that read returns `0, nil` (net.Conn never does in practice) the listener would pass through without a sniff. Not reachable with TCP sockets.

## VERDICT

**PASS** — both entrypoints call the one `ValidateTLSPosture` via `ResolveTLS` before any listener (serve.go:230, main.go:243); §2's refusal strings are reproduced verbatim live (unknown value, off+tls-addr, transition-without-addr, half pair, no cert, `/tmp` ca-dir); pair-with-stray-`/tmp` is allowed; the resolution order is pair → explicit CA → refuse with strict CA load (never re-mints over partial material) and `leafUsable` (30-day window, CA signature, key present) feeding `issueServerLeaf` (90d, 644/600, `[tls] issued …`); `[ca] ca.crt sha256=<64hex> serial=…` printed live; live require run on `--addr` gives TLS 1.3 + `https 200` + plaintext `000`; corrupt and superseded-CA leaves re-issue without refusal and the new leaf verifies; `tlsStateFor` reports `require_tls`/`transition` with the off strings untouched; cells 7/7 pass (17-case posture table, IssueLeaf 5 sub-cases, renewal, matrix/handshake, transition, settings), P1804 ok, build/vet/gofmt clean, cause-(c) mutation reddens `require-tmp-ca`/`require-vartmp-ca`; diff is 6 files, no agent/web/compose. Uncovered: A3d (operator/CT100) and no committed cell for `require|absent|absent` + the malformed/foreign-CA leaf branches (both measured live by me).

P33-04G PASS — /opt/data/tmp/probe123/P33/P33-04G_REVIEW.md · sha 2e3d0db75178eb76b16e5b14757326373ecbda30 · suite P33_02/03/04 7/7 ok 2.791s, P1804 ok 0.520s, build/vet 0, gofmt 0, cause-(c) mutation red · open: A3d live CT100 volume is operator/T1; no committed cell for require|absent|absent and malformed/superseded-CA leaf (measured live)
