# P33-08L — P33-02 A6a: `[ws] plaintext upgrade from %s` log line + v1.20.17

**Commit:** 7968df1
release/tag: 171c7a2 → v1.20.17
reviewed_by: reviewer
verdict: NEEDS-REVIEW
verdict_sha_of_head: 171c7a2

- unit: P33-08L (wf_probe1, milestone P33)
- base: 5fe16d5 == origin/main at dispatch
- artefact: /opt/data/tmp/probe123/P33/P33-08L_LOG.md

## Changes (file:line)

- `internal/server/server_ws.go:197-203` — in `handleWebSocket`, immediately after the upgrade succeeds (`upgrader.Upgrade` error branch returns at `:191-195`, so rejected upgrades never log):
  ```go
  if r.TLS == nil {
      log.Printf("[ws] plaintext upgrade from %s", s.clientIP(r))
  }
  ```
  IP is the resolved client IP via `s.clientIP(r)` (`internal/server/server.go:863`), the same function the CIDR filter (`ipFilterMiddleware`, `server.go:997`) uses — X-Forwarded-For is honoured only from a peer inside `--trusted-proxy-cidr` (P33-06). TLS upgrades (`r.TLS != nil`) log nothing. No auth/CIDR/TLS behaviour changed.
- `internal/server/p3306_plaintext_upgrade_test.go:14-111` — NEW cell `TestP33_06_PlaintextUpgradeLine`, three sub-cases:
  - `:37` plaintext upgrade logs exactly once with `[ws] plaintext upgrade from 127.0.0.1` (asserts count == 1 after a settle delay);
  - `:60` TLS (`wss://` via `httptest.NewTLSServer`) upgrade emits zero plaintext-upgrade lines;
  - `:86` trusted proxy (`SetTrustedProxyCIDR("127.0.0.1/32")`) + `X-Forwarded-For: 100.64.0.7` logs that resolved IP.

## Cell output

```
$ go test ./internal/server -run 'TestP33_06_PlaintextUpgradeLine' -count=1 -v
=== RUN   TestP33_06_PlaintextUpgradeLine
=== RUN   TestP33_06_PlaintextUpgradeLine/plaintext_upgrade_logs_once_with_the_resolved_IP
=== RUN   TestP33_06_PlaintextUpgradeLine/TLS_upgrade_logs_nothing
=== RUN   TestP33_06_PlaintextUpgradeLine/trusted_proxy_X-Forwarded-For_is_the_logged_IP
--- PASS: TestP33_06_PlaintextUpgradeLine (0.24s)
ok  github.com/falke-ai-circuit/probe/internal/server  0.250s

$ go test ./internal/server -run 'TestP33' -count=1
ok  github.com/falke-ai-circuit/probe/internal/server  2.570s

$ go test ./internal/server -count=1          (log /opt/data/profiles/coder/cache/scratch/p3308l_server.log)
EXIT=1, 305.521s — only the two pre-existing failures:
--- FAIL: TestP3110A_RealAgentDualFallsBackToPlaintext (3.01s)
    p3110a_agent_half_test.go:175: timed out waiting for the plaintext fallback registration
--- FAIL: TestP3113_NoEnrollmentRecordStillRefusesNoPin (3.05s)
    p3113_enroll_k2_test.go:607: timed out waiting for the plaintext fallback registration
FAIL  github.com/falke-ai-circuit/probe/internal/server  305.521s
(P3110A/P3113 known pre-existing at d089b91)

$ go build ./...   → BUILD=0
$ go vet ./...     → VET=0
$ gofmt -l internal/server/server_ws.go internal/server/p3306_plaintext_upgrade_test.go → 0 files
```

## Mutation (removed the log call; restored byte-identical via cmp; `git status --porcelain` empty before commit)

Removed `if r.TLS == nil { log.Printf("[ws] plaintext upgrade from %s", s.clientIP(r)) }`:
```
--- FAIL: TestP33_06_PlaintextUpgradeLine (6.17s)
    --- FAIL: TestP33_06_PlaintextUpgradeLine/plaintext_upgrade_logs_once_with_the_resolved_IP (3.01s)
        p3306_plaintext_upgrade_test.go:49: no "[ws] plaintext upgrade from 127.0.0.1" line after a plaintext upgrade; log=""
RESTORED_M1
```

## CUT v1.20.17

- `CHANGELOG.md:6-14` — `## [1.20.17] — 2026-12-29`, one `### Added` item naming the `[ws] plaintext upgrade from <ip>` line, the resolved client IP (XFF only from `--trusted-proxy-cidr`), TLS upgrades silent, and the rollout T4/T5 `grep -c` gate.
- `Makefile:50` — `VERSION ?= 1.20.16` → `VERSION ?= 1.20.17`
- commit `7968df1` (code + cell), commit `171c7a2 release: v1.20.17 — plaintext ws upgrade log line (P33-02 A6a)`; annotated tag `v1.20.17` on `171c7a2`; `git push origin main` + `git push origin refs/tags/v1.20.17`.

## Tag / ancestry / remote proof

```
$ git rev-parse v1.20.17^{commit}
171c7a2e324e5b1512daf6bcddc3c1f603efa2d3

$ git merge-base --is-ancestor v1.20.17 origin/main   → exit 0
$ git ls-remote origin refs/tags/v1.20.17
cba27d4763c4924deb263f2e341aae26bb692e07	refs/tags/v1.20.17

$ git log --oneline -3 origin/main
171c7a2 release: v1.20.17 — plaintext ws upgrade log line (P33-02 A6a)
7968df1 P33-08L: log [ws] plaintext upgrade from <resolved client IP> on non-TLS /ws upgrades (P33-02 A6a) + TestP33_06_PlaintextUpgradeLine
5fe16d5 P33-08D: record — artefact P33-08D_RELEASE.md

$ grep -n 'VERSION ?=' Makefile
50:VERSION ?= 1.20.17
```

## `git show --stat`

```
$ git show --stat 7968df1
 internal/server/p3306_plaintext_upgrade_test.go | 111 ++++++++++++++++++++++++
 internal/server/server_ws.go                    |   8 ++
 2 files changed, 119 insertions(+)

$ git show --stat 171c7a2
 CHANGELOG.md | 9 +++++++++
 Makefile     | 2 +-
 2 files changed, 10 insertions(+), 1 deletion(-)
```

## Open items

- P3110A / P3113 remain pre-existing failures at d089b91 (full `./internal/server -count=1` 305.521s, only those two; P33 suites green).
- A6a live gate (T4/T5 `docker logs | grep -c '\[ws\] plaintext upgrade'` == 0 after only TLS is open) is an operator/rollout step, not part of this unit; the cell proves 1 plaintext / 0 TLS locally.

P33-08L PASS — /opt/data/tmp/probe123/P33/P33-08L_LOG.md · sha 171c7a2 · tag v1.20.17=171c7a2 · suite TestP33_06_PlaintextUpgradeLine 3 sub PASS ok 0.250s, TestP33 ok 2.570s, full server EXIT=1 305.521s only P3110A/P3113 pre-existing, build/vet 0, gofmt 0, mutation red · open: A6a live T4/T5 grep gate is operator/rollout
