# P32-07H — re-gate of P32-07F (rework of P32-07 per P32-07G F1) at d1775ec

```
unit: P32-07H
workflow: wf_probe1
milestone: P32 — REVOCATION-AWARE FAILOVER (re-gate)
owner: reviewer=REGATE-REVOCATION-FAILOVER
reviewed_by: reviewer
verdict: PASS
verdict_sha_of_head: d1775ece5bb7ad0da48bc81abe6bc35527b14d30
graded: d1775ece5bb7ad0da48bc81abe6bc35527b14d30 (base a5b967e; 2 files, +134/-3)
prior: P32-07 at 3678993 → P32-07G FIX-FIRST (F1); /opt/data/tmp/probe123/P32/P32-07G_REVIEW.md
under_review: /opt/data/tmp/probe123/P32/P32-07F_REVOCATION.md (7211 B, sha256 e8d2a04c6e9b…)
worktree: /opt/data/tmp/probe123/wt-p32-07h @ d1775ec (clean), GOROOT=/opt/data/sdk/go1.23.12, GOFLAGS=-mod=vendor
measured: 2026-12-27
```

SHAPE: no new index mover, no second resolver. The fix calls the existing `agent.ResolveFailoverRevocation` (`internal/agent/targets.go:41-53`) from the existing connect factory (`cmd/probe/main.go:416-426`) and assigns its return value where the raw field was previously copied (`main.go:443`) — `SHAPE reuse internal/agent/targets.go:ResolveFailoverRevocation`. `agent.New`'s `resolveFailoverRevocation` fallback (`targets.go:56-63`) stays as the in-process net for direct `agent.Config` callers (N5, by design). The three anonymous supervisor payload structs (`main.go:148,294,397`) are untouched — N1 of P32-07G, out of scope.

## F1 — closed (measured on the built binary and the HTTP boundary)

Fix as landed (`git diff a5b967e d1775ec -- cmd/probe/main.go`, the only non-test hunk):

```go
failoverRev, ferr := agent.ResolveFailoverRevocation(c.FailoverRevocation)
if ferr != nil {
    return nil, ferr
}
...
FailoverRevocation: failoverRev,
```

Live supervisor, built at d1775ec (`pp3207h supervisor --mgmt-addr 127.0.0.1:19735`, log `p3207h_sup.log`):

```
POST /api/mgmt/start {"mode":"connect","config":{...,"failover_revocation":"strcit"}}
  HTTP=400
  {"error":"create mode connect: failover_revocation \"strcit\" is not a known value: use \"degraded\" (default: hop allowed, session marked revocation_state=unconfirmed) or \"strict\" (hop refused while revocation propagation is unconfirmed)","ok":false}
GET /api/mgmt/status after the refused start
  {"data":{},"ok":true}                                   ← no connect mode registered
POST /api/mgmt/start with "failover_revocation":"strict"
  HTTP=200 {"data":{"connect":true},"ok":true}            ← GET status: {"data":{"connect":true},"ok":true}
grep -c "unusable failover_revocation" p3207h_sup.log → 0
```

Contrast with P32-07G's measurement at 3678993: same POST returned `{"data":{"connect":true},"ok":true}` and the log carried `unusable failover_revocation; using degraded: failover_revocation`. The fail-open path is gone.

## Cells at d1775ec (`cmd/probe/p3207f_factory_test.go`, 121 lines, 3 top-level cells)

- `TestP3207F_ConnectFactoryRefusesUnknownFailoverRevocation` (:23) — `StartMode("connect", {"failover_revocation":"strcit"})` returns an error containing `"strcit"` and both valid spellings; `mgr.GetMode("connect") == nil`.
- `TestP3207F_ConnectFactoryAcceptsValidFailoverRevocation` (:46) — subtests `empty-default` / `degraded` / `strict` / `strict-whitespace-case` accepted (mode built, stopped).
- `TestP3207F_MgmtStartHTTP400NamesValue` (:77) — real `net.Listen` + `StartManagementAPI()`, POST `"strcit"` → `http.StatusBadRequest`, body contains `strcit`, no `"ok":true`, `GetMode("connect") == nil`.

My run: 3/3 PASS (+4 subtests).

### M1 mutation re-run (validation removed → `failoverRev := c.FailoverRevocation`)

```
p3207f_factory_test.go:29: StartMode(connect) accepted failover_revocation=strcit, want a named error
--- FAIL: TestP3207F_ConnectFactoryRefusesUnknownFailoverRevocation (0.00s)
p3207f_factory_test.go:108: POST /api/mgmt/start with failover_revocation=strcit → HTTP 200, want 400
--- FAIL: TestP3207F_MgmtStartHTTP400NamesValue (0.02s)
```

Both factory cells go red; `AcceptsValid` stays green (correct — it only asserts the happy path). Restored via `git checkout -- cmd/probe/main.go`; `git status --porcelain` → 0 lines.

## Re-measured at d1775ec

```
$ go build ./...                    BUILD=0
$ go vet ./...                      VET=0
$ gofmt -l cmd/probe/main.go cmd/probe/p3207f_factory_test.go   (empty)
$ go test ./internal/agent ./cmd/probe ./cmd/probe-client -run TestP3207 -count=1 -v
    12 top-level PASS / 0 FAIL  (9 × TestP3207 + 3 × TestP3207F; 6 subtests PASS)
    ok internal/agent 3.367s · ok cmd/probe 1.811s · ok cmd/probe-client 1.352s ; T=0
$ go test ./internal/agent ./cmd/probe ./cmd/probe-client -run 'TestP3204|TestP3205|TestP3206' -count=1 -v
    23 PASS / 0 FAIL  (P3204 14, P3205 5, P3206 4) ; T=0
$ go test -race ./internal/agent ./cmd/probe -run TestP3207 -count=1
    ok internal/agent 4.409s · ok cmd/probe 2.169s ; RACE=0
```

Logs: `/opt/data/tmp/probe123/P32/p3207h_t.log`, `p3207h_reg.log`, `p3207h_race.log`, `p3207h_sup.log`.

P32-07G items 1/2/4/6 still hold: the diff `a5b967e..d1775ec` touches only `cmd/probe/main.go` (factory) and the new test, so the walker/state/status code behind items 1, 2, 4 is byte-identical to 3678993 where I measured them; all 9 original `TestP3207` cells still PASS at d1775ec (above).

## Item 4 — the count discrepancy: git is right, the artefact is wrong; nothing missing

`git show --stat d1775ec` and `git diff --numstat a5b967e d1775ec` agree: **2 files, +134/−3** — `cmd/probe/main.go` +13/−3, `cmd/probe/p3207f_factory_test.go` +121/−0 (121 lines, `wc -l`). The P32-07F artefact line 99 says "2 files +100/−3 (`cmd/probe/main.go` 13+/3−, `p3207f_factory_test.go` new 87 lines)" — its own arithmetic is consistent (13+87=100) but 34 lines short of the committed test. The committed 121 lines contain exactly the 3 cells the artefact describes (`grep -n "^func Test"` → :23 :46 :77) and all 3 pass; nothing in the commit is undescribed and nothing described is absent. The 87 figure is stale (comment blocks + the HTTP cell's polling loop). Filed as N1 below — documentation only, no code impact.

## Notes (non-blocking)

- N1: P32-07F artefact line 99 understates the test size (87 lines / +100 vs measured 121 / +134) — see above. The artefact's other numbers re-measured true: 12 PASS, 23 regressions, -race ok, build/vet 0, gofmt empty.
- N2: N1 of P32-07G stands — three anonymous supervisor payload structs (`main.go:148,294,397`), no `connectModePayload`; out of scope per brief, still for the §1.4 landing unit.
- N3: N2 (sensor Description text), N3 (candidate-index clamp in `initCandidateStateLocked`), N4 (strict also refuses the session-drop hop) of P32-07G unchanged and still non-blocking; d1775ec touches none of them.
- N4: remaining raw pass-throughs (`main.go:156,302`, `config.go:229` legacy flatten, `config.go:387` `ToAgentConfig`) all read from a config already validated by `LoadConfig` (`config.go:160,185`; measured in P32-07G: `supervisor --config` exits 1). No fifth unvalidated ingress exists (`grep -rn "FailoverRevocation:" --include=*.go cmd internal | grep -v _test` → 4 sites, all listed).

## VERDICT

**PASS** — F1 closed on my own live measurement (HTTP 400 naming `strcit`, `ok:false`, no mode started; valid values accepted; `unusable failover_revocation` no longer logged), the two factory cells bite under M1, and P32-07G items 1/2/4/6, the regressions, `-race`, build/vet and gofmt all hold at d1775ec. The only discrepancy is a documentation count in the coder artefact (N1), reconciled against `git show --stat`.

P32-07H PASS — /opt/data/tmp/probe123/P32/P32-07H_REVIEW.md · verdict PASS · sha d1775ec (graded; this review's commit noted in the report) · open: N1 connectModePayload collapse out of scope; P32-07F artefact count stale (87/100 vs 121/134)
