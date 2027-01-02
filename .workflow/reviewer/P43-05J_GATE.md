# P43-05J — re-gate P43 on the fixed head (milestone P43 TRANSFERS)

unit: P43-05J
workflow: wf_probe1
milestone: P43 — TRANSFERS
owner: reviewer=gate
reviewed_by: reviewer
verdict: PASS
verdict_sha_of_head: d5581ff820c00b349667945a54ae1ffacda5109f
code_commit: aceba0ce8638428da6125f4e3fc73d5477cb69af
sha: aceba0ce8638428da6125f4e3fc73d5477cb69af

**Commit:** d5581ff820c00b349667945a54ae1ffacda5109f

Repo `/opt/data/workspace-operative/probe` main @ `d5581ff` (record P43-05H_FIX.md), code `aceba0c` (5 files, +573/-34); spec amendment `086bdf8` (P43-05S). Worktree clean. No deploy; no coder code modified; OVH/radxa untouched.

## Bottom line

PASS — F3 from P43-05G is closed on the built head. L2 3/3 and L3 2/2 killed mid-flight with the agent part ahead of the durable acked offset → interrupted → resume → done, `sha256_done == source == remote`. The truncate path is what made it pass (no `restarting from 0` on any new-agent run; the same state failed `PART_DIVERGED` on be9d101). Old-agent fallback measured live too. Deploy-scoped OVH/radxa cells remain owed by P43-06.

## 1. F3 closure — live, built head, private dir `/tmp/p4305j`

Rig: `probe-server` 127.0.0.1:17703 TLS (built at d5581ff), agent `p43j-agent` (`probe-client`), data dir `/tmp/p4305j/data` (transfers.json), source `/tmp/p4305j/src/src.bin` 25,165,824 B sha256 `3072d3d5c0ea666e6f0fbcfdb5138e91233a9b63a436918aaa90c96609351867`, chunk 524,288 B unless noted. Trace: `p4305j_trace.json`.

L3 (SIGKILL server) — 2/2 PASS (`p4305j_l3_runs.json`)

| id | at kill: durable acked / part / ahead | after restart | resume | final |
|---|---|---|---|---|
| xfer-1798886370141186541 | 3145728 / 3670016 / 524288 (part 3932160 after the last landed chunk) | interrupted, server_restart, acked 3145728, part 3932160 | 200, first active (active,3145728,attempt 2) | done 25165824, attempt 2, sha256_done == source == dst |
| xfer-1798886387415480241 | 3145728 / 3932160 / 786432 | interrupted, server_restart, acked 3145728, part 3932160 | 200, first active (active,3145728,attempt 2) | done 25165824, attempt 2, sha match |

L2 (SIGKILL agent) — 3/3 PASS

| id | at kill: acked / part | detect | at resume: acked / part / ahead | final |
|---|---|---|---|---|
| xfer-1798886408730676982 | 3670016 / 3670016 (durable 3145728, ahead 524288) | interrupted agent_disconnect @3670016, 123 s | 3670016 / 3670016 / 0 | done, attempt 2, sha match |
| xfer-1798886556141242110 (chunk 1048576 → capped 524288) | 2621440 / 3145728 | interrupted agent_disconnect @3145728, 2.1 s | 3145728 / 3145728 / 0 | done, attempt 2, sha match |
| xfer-1798886604132889201 (SIGSTOP at part>acked, then SIGKILL) | 3145728 / 3670016 | interrupted agent_disconnect @3145728, 123 s | 3670016 / 3670016 / **ahead 524288** | done, attempt 2, sha match — no `restarting from 0` line |

Truncate path confirmed, not timing luck: the two L3 runs and L2 l2c resumed with part > acked (ahead 524288 / 786432 / 524288) and completed; `grep -c "restarting from 0" p4305j_server.log` → 1, and that one line belongs to the old-agent fallback run, not to any new-agent run. On be9d101 the identical ahead state returned terminal `PART_DIVERGED` (P43-05G: 3/3 runs).

Old-agent fallback (live): agent binary built at `be9d101` (0 `TruncateTo` hits in its `internal/protocol/messages.go`); interrupt at acked 2621440, part 2621440, then 524288 B appended to the part to reproduce a landed-unacked chunk (part 3145728) → `POST /resume` 200 → log `part ahead by 524288 bytes, truncate unsupported — restarting from 0` → done 25165824, attempt 2, sha256_done == source == dst (`p4305j_old_fallback.json`).

## 2. Code read of aceba0c (`p4305j_diff.txt`, 338 lines)

- Truncate is to `AckedOffset` exactly: `preflightUploadPart` sets `target := acked; FSParams{Path, TruncateTo: &target, ExpectedSize: &target}`; agent `writeFileChunk` does `f.Truncate(n)` then continues the offset>0 path; `handleFSWrite:1521` compares on-disk size to `ExpectedSize` == target. No other producer of `TruncateTo` in the tree (`grep -rn TruncateTo --include=*.go internal cmd | grep -v _test` → messages.go:441, filetransfer.go:866/883/903, agent.go:1472/1549/1550). Truncate never past acked.
- Re-fs_stat guards a truncate that did not take: `newSize, exists2, serr := tm.statUploadPart(...)`; only `exists2 && newSize > acked` enters the fallback; `newSize < acked` lowers acked + checkpoints; `!exists2` restarts at 0.
- Fallback restarts from 0 only after file_remove: `TypeFileRemove` → error/agentError → terminal; then re-stat confirming `afterSize <= acked` → `AckOffset(0); forceCheckpoint(0)`. Line `part ahead by %d bytes, truncate unsupported — restarting from 0`. Verified live above.
- Four terminal PART_DIVERGED cases: (i) fs_stat error while acked>0 — not-found is NOT an error (`ErrNotFound → 0,false,nil`), (ii) part not a regular file (`remoteStatIsRegular`), (iii) remove reported success but part still ahead, (iv) truncate and remove both error. A healthy resume (part==acked, part<acked, part>acked with truncate taking) hits none. `TestP43_05H_PartDivergedCases` (4 subtests) PASS.
- No data-loss path: every truncate/remove is bounded by the durable `AckedOffset`; bytes past it are re-read from the local source (source sha re-checked before the preflight, `filetransfer.go:846-851`) and the assembly hash (`fs_move` :1107 then `SHA_MISMATCH` :1136 upload / :1361 download) is unchanged by aceba0c (only 3 non-test files touched; `fs_move`/hash hunks not in the diff).
- Download leg: local part truncated in place to acked, re-stat, remove-fallback to 0; unit-tested only (`TestP43_05H_DownloadLegTruncatesLocalPart`) — no live download walk this round (L1-L3 are uploads).
- P43-05R serialization + Attempt fencing and SetTransferPath wiring untouched (`git log aceba0c..HEAD -- internal/server/filetransfer.go internal/agent/agent.go` → 0).

## 3. Per-item verdicts

Re-measured at d5581ff unless marked carried.

| item | method | verdict |
|---|---|---|
| A1-A12 | full P43/transfer suite re-run at d5581ff: 52 PASS / 0 FAIL / 1 SKIP (`p4305j_gotest.log`), A1-A12 test functions all present and PASS (TestP43_01_ModelFields, TestP43_02_StateMachine, InterruptMidTransfer, ResumeFromAcked, AgentDisconnectIsInterrupted, ServerRestartMarksInterrupted, SourceChangedUpload/Download, AssembleVerify, CheckpointCadence, TestV1_P43_CreateIdempotent/Activity/ResumeNoBody) | PASS |
| A3/A4/A5/A6/A8 | re-measured live too: interrupt→resume L2/L3 rows §1 | PASS |
| A12 | transfers.json written and reloaded on restart; L3 runs show durable acked < in-memory acked (3145728 vs 3670016), restart rows intact | PASS |
| G1 | web/src unchanged since 740f036 (`git diff --stat 740f036..HEAD -- web/src` → empty); `grep -c nav-activity-dot Sidebar.tsx` → 1 — carried from 740f036 | PASS (carried) |
| G2 | `sed -n 585,595p web/src/index.css \| grep -cE '#[0-9a-fA-F]{3,8}\b'` → 0; tokens `var(--activity-dot)`, `var(--yellow-glow)`, `var(--red)` — carried | PASS (carried) |
| G3 | `grep -rn 'fs/download\|file-download' web/src` → 0; `grep -rn 'fsWrite(' web/src --include=*.tsx` → 0 — carried | PASS (carried) |
| W1-W3 | vitest re-run at d5581ff: Test Files 24 passed (24), Tests 126 passed (126), 8.88s (`p4305j_vitest.log`) | PASS |
| L1 | carried from 740f036 (xfer-1798877467787467405: interrupt 7602176 → resume → done, sha match) — the code path is exercised again by every resume in §1 | PASS (carried + re-exercised) |
| L2 | 3/3 live PASS, §1 (incl. one ahead-at-resume run) | PASS |
| L3 | 2/2 live PASS, §1 | PASS |
| S1 | carried from 740f036 (`p4305r_dot_active.png` amber dot, `p4305r_dot_idle.png` no dot; vision-verified there; UI code unchanged) | PASS (carried) |
| (d) copy path | carried from 740f036 (`p4305g_copy_path_evidence.json`: files 201 → transfer → done, sha match); transfer engine change does not touch the create/assemble path it used | PASS (carried) |
| deploy (OVH/radxa live) | — | owed by P43-06 |

## 4. Suites at HEAD d5581ff (own numbers)

- `go test ./internal/server -run 'TestP43|TestV1_.*Transfer|TestTransferManager' -count=1 -v` → 52 `--- PASS`, 0 `--- FAIL`, 1 `--- SKIP` (TestV1_CreateTransfer), `ok github.com/falke-ai-circuit/probe/internal/server 3.648s`
- `go test ./cmd/probe-server ./cmd/probe -run 'TestP43_05R' -count=1 -v` → 2 PASS (1.14s / 1.26s) (`p4305j_cmdtest.log`)
- `go test ./internal/server ./internal/agent -run 'TestP43_05H' -count=1 -v` → server: 4 top-level + 4 subtests PASS, ok 0.009s; agent: TestP43_05H_TruncateToTruncatesPartBeforeWrite, TestP43_05H_TruncateToThenChunkWrite PASS, ok 0.007s (`p4305j_h_test.log`)
- `cd web && npx vitest run` → 24 files / 126 tests PASS, 8.88s
- `go build ./...` rc 0; `go vet ./...` rc 0 (log 0 bytes); `npm run build` rc 0 (`dist/assets/index-ZPms5nNL.js` 383.45 kB)

## 5. Evidence

- `/opt/data/tmp/probe123/P43/p4305j_trace.json` (L2 ×3, L3 ×2, old-agent fallback, suites), `p4305j_l3_runs.json`, `p4305j_old_fallback.json`, `p4305j_diff.txt`, `p4305j_server.log`, `p4305j_agent.log`, `p4305j_agent_old.log`, `p4305j_gotest.log`, `p4305j_cmdtest.log`, `p4305j_h_test.log`, `p4305j_vitest.log`, `p4305j_build.log`, `p4305j_webbuild.log`.
- Rig `/tmp/p4305j` (never /tmp/p4305, /tmp/p4305g).

## 6. Limits

- L2/L3 use `pkill -9` / SIGSTOP+SIGKILL on host processes (not docker restart); the disconnect and restart paths are the same code.
- One L2 run (l2a) resumed with part == acked (no truncate needed); the truncate path is proven by L3 ×2 and L2 l2c plus the old-agent fallback line.
- Download-leg truncate is unit-tested only.
- Deploy-scoped live OVH/radxa cells: owed by P43-06.
