# P33-08DG — RE-GATE of the release chain (P33-08D, P33-08L, tags v1.20.15/16/17)

**Commit:** 34e3856d98ae66afb0bc7d49b15f4c41a4460aee
unit: P33-08DG
workflow: wf_probe1
milestone: P33
owner: reviewer=P33-08DG RELEASE-CHAIN RE-GATE (P33-08D NEEDS-REVIEW + P33-08L)
reviewed_by: reviewer
verdict: PASS
verdict_sha_of_head: 34e3856d98ae66afb0bc7d49b15f4c41a4460aee
repo: /opt/data/workspace-operative/probe, main, HEAD 34e3856 == origin/main, clean
toolchain: GOROOT=/opt/data/sdk/go1.25.0-stock GOPATH=/opt/data/gopath GOFLAGS=-mod=vendor
judged artefacts: /opt/data/tmp/probe123/P33/P33-08D_RELEASE.md (7085 B), /opt/data/tmp/probe123/P33/P33-08L_LOG.md (5597 B)
measured: 2026-12-29

## 0. Verdict lines

| item | verdict |
|---|---|
| 1. P33-08D — docs + cuts v1.20.15 / v1.20.16 | **PASS** |
| 2. P33-08L — A6a log line (`[ws] plaintext upgrade from %s`) | **PASS** |
| 3. v1.20.17 — tag ancestry, stat, tree | **PASS** |
| overall rollout gate | **PASS** |

## 1. P33-08D — PASS

### 1.1 Tags — annotated, on origin, ancestors, pointing at the right commits

```
$ git rev-parse v1.20.15 v1.20.16 v1.20.17^{} / ls-remote
v1.20.15 tagobj=6aaf0947714e6beaa7264600a2e76dc6aaa8e07b commit=9144faf670b107bff9cb9d1a67cc621154e75d68 remote=6aaf0947714e6beaa7264600a2e76dc6aaa8e07b
v1.20.16 tagobj=5df5e7209bb182d53159d4198618ee2ccbecc7f5 commit=019f135b8a8b64c328d901639044a340538b66f0 remote=5df5e7209bb182d53159d4198618ee2ccbecc7f5
v1.20.17 tagobj=cba27d4763c4924deb263f2e341aae26bb692e07 commit=171c7a2e324e5b1512daf6bcddc3c1f603efa2d3 remote=cba27d4763c4924deb263f2e341aae26bb692e07
$ git cat-file -t v1.20.15/v1.20.16/v1.20.17 → tag (annotated; cat-file -p: object <commit>, type commit)
$ git merge-base --is-ancestor v1.20.15|v1.20.16|v1.20.17 origin/main → exit 0 each
```

### 1.2 v1.20.15 = P36 section verbatim and nothing else

`git diff b4d43cc 9144faf -- CHANGELOG.md` touches only the heading and the two-line intro:
```
-## [Unreleased] — P36 milestone (after v1.20.14)
+## [1.20.15] — 2026-12-29
-The release cut owns the version entry; this section records the P36 changes that are merged but not in a
-released binary yet.
+The P36 dashboard/topology/relay changes merged after v1.20.14.
```
All P36 items unchanged. `git show --stat 9144faf` → `CHANGELOG.md | 5 ++---`, `Makefile | 2 +-`. `Makefile:50` `VERSION ?= 1.20.15`.

### 1.3 v1.20.16 = P33 only; every claim sourced

`git show --stat 019f135` → CHANGELOG.md +46, Makefile 2, README.md 25, docs/SECURITY.md 14. CHANGELOG at 019f135 has four Added, three Changed, three Removed entries — all P33; no P36 item.

Commit sources named in the CHANGELOG exist and match:
```
266eb17 P33-04: serve TLS wiring — --tls-posture off|require, CA-issued leaf, TLS listener matrix
f97db87 P33-04F: cells for the three unpinned P33-04 serve-side branches (test-only)
e09beea P33-05: CA distribution — ca_pem config field, TLSConfigForPEM, builder ca_pem + refusal, policy class cells
a1771f7 P33-05F: builder sets configMap[server] to the server's wss endpoint (builderWSSURL provider)
ed5bcc4 P33-05FH: builderWSSURL takes host from classifyTLSHosts resolution (fallback hostname, no wildcard)
b40febd P33-07F: F1 supervisor allowed_cidr default 100.64.0.0/10; F2 ...
c3b1650 P33-07FH: F2 — connect payload carries client.ca_pem and the connect factory sets agent.Config.CAPEM
7e22c3e P33-06: allowed-cidr must see the real source — clientIP returns the RemoteAddr host
4e1fc67 P33-06B: supervisor/unified-config allowed-cidr default is tailnet-only (100.64.0.0/10)
```
Claim spot-checks against code:
- TLS posture flags/defaults: `cmd/probe/serve.go:32-36` (`--tls-posture` default `server.TLSPostureOff`, `--tls-addr`, `--tls-dir`, `--tls-host` comma-separated, `--tls-transition`), `:48` `--allowed-cidr` default `100.64.0.0/10`, `:49` `--trusted-proxy-cidr` default empty. README.md:127-152 matches those flags and defaults line for line.
- `tls.state`: `internal/server/settings_api.go:110` `State string \`json:"state"\`` inside `TLS struct … \`json:"tls"\``.
- `ca_pem`: README.md:146 and `cmd/probe/connect.go:45-47`; precedence over `cert` verified in P33-05G/P33-07R.
- Builder refusals: `internal/server/builder.go:140-148` (wss URL provider error on no host), `:424-441` (ca_pem refusal); R1 no-host cell `p3305fh_host_test.go:153-175` uses `errBuildNoTLSHost`.
- `--trusted-proxy-cidr` + clientIP: `7e22c3e` diff removes the unconditional `r.Header.Get("X-Forwarded-For")` path in `clientIP` and adds the trusted-CIDR gate; flags added at `serve.go:49` and the probe-server flag set.

`### Removed` truthfulness (grepped the P33 range):
- legacy `100.64.0.0/10,10.10.10.0/24,172.16.0.0/12` on both entrypoints — `git show 7e22c3e` shows the old default string deleted in both `serve.go` and `cmd/probe-server/main.go` and replaced by `100.64.0.0/10`. ✓
- unified-config `10.10.10.0/24` + `172.16.0.0/12` — `git show 4e1fc67 -- cmd/probe/config.go`: `- uc.Server.AllowedCIDR = "100.64.0.0/10,10.10.10.0/24,172.16.0.0/12"` → `100.64.0.0/10`. ✓
- supervisor `0.0.0.0/0` default — b40febd (`applyServeFactoryDefaults` → `defaultAllowedCIDR`, verified live P33-07R/P33-07RG: 403 from 172.26.0.2). ✓
- unconditional XFF trust — 7e22c3e diff above. ✓
- `useTLS := certFile != "" && keyFile != ""` — `git show 266eb17` deletes that line twice (serve.go, probe-server main.go). ✓

### 1.4 README / docs / no stale Unreleased

- README.md:5 `**Version:** v1.20.16` ✓
- README.md:127-152 `## TLS posture and CA distribution` matches the flags; README.md ca_pem documented with precedence ✓
- docs/SECURITY.md:104 `## 5. Access model — IP allowlist and the TLS doorway (P33-04/05/06/07)` ✓
- `git grep -c Unreleased HEAD -- CHANGELOG.md` → no hits (exit 1) ✓; top heading at 171c7a2 is `## [1.20.17] — 2026-12-29`.
- docs/RELEASE-PROTOCOL.md untouched by 019f135 (not in its stat) ✓.

### 1.5 Notes on P33-08D (non-blocking)

- N1: the child artefact's header was repaired to `verdict: NEEDS-REVIEW` while its body's last line still reads `P33-08D PASS` — cosmetic mismatch inside the record; this gate supersedes both.
- N2: v1.20.15's tree already contains the P33 code (two cuts on main in the prescribed order); revealed in the artefact's own note, not a defect of this gate.
- N3: the A6a claim the brief named for v1.20.16 was correctly NOT included at b4d43cc (absent from tree) and is delivered in v1.20.17 — see §2.

**P33-08D: PASS** — every CHANGELOG/README/SECURITY claim sourced to a commit in the P33 range; v1.20.15 is the P36 section with only heading/intro+Makefile changed; v1.20.16 is P33-only and its Removed list matches the deleted code; tags annotated, on origin, ancestors of main; no stale `[Unreleased]`.

## 2. P33-08L — PASS (A6a log line)

### 2.1 Code at `/opt/data/workspace-operative/probe/internal/server/server_ws.go` (HEAD 34e3856)

```
191	conn, err := upgrader.Upgrade(w, r, nil)
192	if err != nil {
193		log.Printf("[server] upgrade failed: %v", err)
194		return
195	}
201	if r.TLS == nil {
202		log.Printf("[ws] plaintext upgrade from %s", s.clientIP(r))
203	}
```
- Log call is AFTER the successful `upgrader.Upgrade` and behind `r.TLS == nil`; TLS (`r.TLS != nil`) upgrades log nothing; IP is `s.clientIP(r)` (`server.go`, the same resolver the CIDR filter uses — XFF only from `--trusted-proxy-cidr`).
- Rejected upgrades: auth failure returns at `server_ws.go` before the upgrader (`[server] auth rejected from %s`, 401) and the `upgrader.Upgrade` error branch returns before the log; a non-`/ws` path never reaches `handleWebSocket`. No `[ws] plaintext upgrade` line can come from a rejected upgrade.

### 2.2 Cell — my run

```
$ go test ./internal/server -run 'TestP33_06_PlaintextUpgradeLine' -count=1 -v
=== RUN   TestP33_06_PlaintextUpgradeLine
=== RUN   TestP33_06_PlaintextUpgradeLine/plaintext_upgrade_logs_once_with_the_resolved_IP (0.06s)
=== RUN   TestP33_06_PlaintextUpgradeLine/TLS_upgrade_logs_nothing (0.16s)
=== RUN   TestP33_06_PlaintextUpgradeLine/trusted_proxy_X-Forwarded-For_is_the_logged_IP (0.00s)
--- PASS: TestP33_06_PlaintextUpgradeLine (0.23s)
ok  github.com/falke-ai-circuit/probe/internal/server  0.233s
```

### 2.3 My own mutations (worktree wt-p33-08dg at 34e3856, restored, removed)

M1 — drop the whole `if r.TLS == nil { log.Printf(...) }` block:
```
--- FAIL: TestP33_06_PlaintextUpgradeLine (6.18s)
        p3306_plaintext_upgrade_test.go:49: no "[ws] plaintext upgrade from 127.0.0.1" line after a plaintext upgrade; log=""
        p3306_plaintext_upgrade_test.go:106: no "[ws] plaintext upgrade from 100.64.0.7" line from a trusted proxy peer; log=""
```
M2 — log unconditionally (drop the `r.TLS == nil` guard, keep the call):
```
--- FAIL: TestP33_06_PlaintextUpgradeLine (0.22s)
        p3306_plaintext_upgrade_test.go:80: TLS upgrade emitted a plaintext upgrade line; log="2026/12/29 07:24:44 [ws] plaintext upgrade from 127.0.0.1\n"
```
Both restored; `git status --porcelain` 0 in the worktree.

### 2.4 Release cut containment

- `git show --stat 7968df1` → `internal/server/p3306_plaintext_upgrade_test.go | 111 +`, `internal/server/server_ws.go | 8 +` (code + cell only; no behavioural change to auth/CIDR/TLS).
- CHANGELOG at 171c7a2: `## [1.20.17] — 2026-12-29`, one `### Added` item for the `[ws] plaintext upgrade from <ip>` line; Makefile:50 `VERSION ?= 1.20.17`.
- depth: the P33-02 A6a design item exists at `.workflow/architect/P33-02_TLS_DESIGN.md`; the T4/T5 live grep is an operator step (not claimed done here).

**P33-08L: PASS** — line present at `server_ws.go:201-203`, only after a successful upgrade and only when `r.TLS == nil`, IP via `s.clientIP(r)`; cell 3 sub-cases PASS; my M1 (drop log) and M2 (log unconditionally) both red; rejected upgrades cannot log.

## 3. v1.20.17 — PASS

```
$ git rev-parse v1.20.17^{commit} → 171c7a2e324e5b1512daf6bcddc3c1f603efa2d3
$ git ls-remote origin refs/tags/v1.20.17 → cba27d4763c4924deb263f2e341aae26bb692e07 (== git rev-parse v1.20.17, annotated tag obj; cat-file -p → object 171c7a2…, type commit)
$ git merge-base --is-ancestor v1.20.17 origin/main → exit 0
$ git show --stat 171c7a2 → CHANGELOG.md | 9 +++++++++, Makefile | 2 +- (10 insertions, 1 deletion)
$ git show --stat 7968df1 → p3306_plaintext_upgrade_test.go | 111 +, server_ws.go | 8 +
```
`git status --porcelain` 0 at HEAD 34e3856 == origin/main.

## 4. Suites at 34e3856

```
$ go test ./internal/server -run 'TestP33' -count=1   → ok  github.com/falke-ai-circuit/probe/internal/server  4.951s
$ go test ./cmd/probe -count=1                         → ok  github.com/falke-ai-circuit/probe/cmd/probe        47.334s
$ go build ./...                                       → BUILD=0
$ go vet ./...                                         → VET=0
```
Known pre-existing at d089b91: P3110A, P3113 (not re-run here; unchanged — no product code touched by P33-08D/08L outside the A6a log line and its cell).

## 5. Notes (non-blocking)

- N1 (P33-08D): repaired header says NEEDS-REVIEW, body close line says PASS — record cosmetic only, superseded by this gate.
- N2: v1.20.15 tree already carries P33 code (order of the two cuts on main); stated in the 08D artefact.
- N3: A6a live T4/T5 `docker logs | grep -c '[ws] plaintext upgrade'` is an operator/rollout step; the local cell proves 1 plaintext / 0 TLS.
- N4: P33-08L artefact header says `verdict: NEEDS-REVIEW` and `verdict_sha_of_head: 34e3856` (child had written 171c7a2, rebound at close) — superseded here.

## VERDICT

**PASS.** P33-08D: every release-note/README/SECURITY claim sourced to a P33-range commit; v1.20.15 P36-only (heading/intro+Makefile), v1.20.16 P33-only with a truthful Removed list; tags annotated, on origin, ancestors. P33-08L: A6a line implemented at `server_ws.go:201-203` (post-upgrade, `r.TLS == nil`, `s.clientIP(r)`), cell 3/3 PASS, my drop-log and unconditional-log mutations red. v1.20.17: tag on 171c7a2, CHANGELOG+Makefile only, tree clean. Suites green; build/vet 0; P3110A/P3113 pre-existing. P33-08 rollout gate cleared.

P33-08DG PASS — /opt/data/tmp/probe123/P33/P33-08DG_REVIEW.md · sha 34e3856d98ae66afb0bc7d49b15f4c41a4460aee · suite TestP33_06_PlaintextUpgradeLine 3 sub PASS ok 0.233s, server TestP33 ok 4.951s, cmd/probe ok 47.334s, build/vet 0, mutations M1 drop-log / M2 unconditional-log red · open: A6a live T4/T5 grep gate is operator/rollout; P3110A/P3113 pre-existing at d089b91
