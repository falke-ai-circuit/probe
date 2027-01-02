# P43-05G — re-gate P43 on the fixed head (milestone P43 TRANSFERS)

unit: P43-05G
workflow: wf_probe1
milestone: P43 — TRANSFERS
owner: reviewer=gate
reviewed_by: reviewer
verdict: FIX-FIRST
verdict_sha_of_head: 2fb41f6a882791f7356cf97247538bab64c8d125
code_commit: be9d1013255c818cfd0a7805349052dda89672f4
sha: be9d1013255c818cfd0a7805349052dda89672f4

**Commit:** 2fb41f6a882791f7356cf97247538bab64c8d125

Repo `/opt/data/workspace-operative/probe` main @ `2fb41f6` (record P43-05R_FIX.md), code `be9d101` (6 files, +489/-4). Worktree clean. No deploy; no coder code modified. OVH/radxa untouched.

## Bottom line

FIX-FIRST — one blocking finding (new, F3): resume after a mid-flight kill lands terminal `PART_DIVERGED` on the BUILT binary, for both L2 (agent kill) and L3 (server kill), because the agent's part file is ahead of the durable `acked_offset`. L1 is PASS. The P43-05 F1 wiring finding is closed.

## F1 (previous gate's blocking finding) — CLOSED

- `grep -rn SetTransferPath --include=*.go cmd internal | grep -v _test` now shows callers: `cmd/probe-server/main.go:372`, `cmd/probe/serve.go:350` (`filepath.Join(filepath.Dir(*registryPath), "transfers.json")`), plus the `server.go:1418/1421` definition.
- Built binary proof (rig `/tmp/p4305g`, private dir, `probe-server --registry /tmp/p4305g/data/registry.json`, agent `p43-agent`): API-created transfer `xfer-1798877467787467405` → `/tmp/p4305g/data/transfers.json` exists (833 B at first write), record after interrupt: `{"state":"interrupted","acked_offset":7602176,"attempt":1}`.
- Restart load: server killed (`pkill -9`) mid-transfer twice; after restart `GET /api/v1/transfers/{id}` = `state interrupted reason server_restart` (`xfer-1798877494259924060` acked 6291456, `xfer-1798877924284817056` acked 3145728). Entrypoint tests PASS: `TestP43_05R_TransferPathWired` (cmd/probe-server 1.698s), `TestP43_05R_ServeTransferPathWired` (cmd/probe 1.587s).

## F2 (previous gate's 409 resume race) — CLOSED

- One operator process, private dir: `POST /interrupt` at acked 7602176 → `state interrupted reason operator attempt 1`; immediate `POST /resume {}` → HTTP 200 `{"resumed":…,"state":"active"}`; first active observation `acked_offset 7602176 attempt 2`; terminal `state done acked_offset 25165824 attempt 2`; `sha256_done == sha256 == 23b6ceae238b6fca64550bffa623a02cbbdfb1ed17b4569f482869e673eb5aac` == sha256 of `/tmp/p4305g/src/src.bin` == sha256 of `/tmp/p4305g/agentfs/dst1.bin`. No 409 observed.
- Source read of the serialization fix (`internal/server/filetransfer.go` `acquireExecution(id)` per-transfer run channel; upload/download loops and assembly return when `cur.Attempt != rec.Attempt` and when state != active; `Resume` bumps Attempt): the resumed executor waits for the old one to release before it snapshots `AckedOffset`, so the old attempt can no longer write a chunk after the resume — no hole found; the coder's `TestP43_05R_ImmediateResumeSerializesExecutor` passes.

## F3 — NEW, blocking: L2/L3 resume → terminal PART_DIVERGED

Code path: `internal/server/filetransfer.go:873-877`

```
if partSize > acked {
    tm.MarkFailedCode(rec.ID, TransferErrPartDiverged,
        fmt.Sprintf("agent part holds %d bytes, acked offset is %d", partSize, acked))
```

`acked` here is the record's durable offset — a throttled checkpoint, behind the in-memory ack by ≥1 chunk and behind the agent part by the in-flight chunk(s). Measured on the built binary:

| run | kill | acked (durable) | agent part | resume result |
|---|---|---|---|---|
| L2 `xfer-1798877590860546154` | `pkill -9 probe-client` mid-flight | 4980736 | 5242880 | 200 → `failed PART_DIVERGED` "agent part holds 5242880 bytes, acked offset is 4980736" |
| L3 `xfer-1798877494259924060` | `pkill -9 probe-server` mid-flight | 6291456 | 6815744 | 200 → `failed PART_DIVERGED` "agent part holds 6815744 bytes, acked offset is 6291456" |
| L3 `xfer-1798877924284817056` | `pkill -9 probe-server` (in-memory acked 3932160, durable 3145728) | 3145728 | 4194304 | 200 → `failed PART_DIVERGED` "agent part holds 4194304 bytes, acked offset is 3145728" |

2/2 L3 and 1/1 L2 failed; `PART_DIVERGED` is terminal (retryable set = `{AGENT_GONE}`), so the row is dead. The coder's P43-05R record reports L2 `done` — the outcome is timing-dependent (it passes only when the kill lands with part == acked).

Spec conflict: P43-01 §3 failure table says agent restart with `size > AckedOffset` → `failed PART_DIVERGED`, while acceptance rows L2/L3 require "resume → done". With the §3 rule as written L3 (and L2 whenever a chunk landed unacked) cannot pass.

Fix (one line class): in the resume preflight (`filetransfer.go:873`) when the agent part is longer than the durable `acked_offset`, reconcile the part to `acked` (truncate the agent part to `acked`, then continue from it) instead of `MarkFailedCode(TransferErrPartDiverged)`. Spec §3 row for server restart to be amended by the architect to match. Note: agent-death detection took ~80 s (log `08:15:12 … file_save attempt 1 failed: agent did not respond within 2m0s (timed out)` before `interrupted agent_disconnect`); not a failing item, a latency note for L2.

## Per-item verdicts

| item | claim | method / evidence | verdict |
|---|---|---|---|
| A1 | model fields, status mirror | `TestP43_01_ModelFields` PASS | PASS |
| A2 | state machine | `TestP43_02_StateMachine` + 5 subtests PASS | PASS |
| A3 | interrupt stops at next chunk, persists AckedOffset | `TestP43_02_InterruptMidTransfer` PASS; live: interrupt at 7602176 in transfers.json | PASS |
| A4 | resume continues from AckedOffset, not 0 | `TestP43_02_ResumeFromAcked` PASS; live first active 7602176 attempt 2 | PASS |
| A5 | agent disconnect → interrupted | `TestP43_02_AgentDisconnectIsInterrupted` PASS; live L2 `interrupted agent_disconnect` | PASS |
| A6 | server restart → interrupted(server_restart) | `TestP43_02_ServerRestartMarksInterrupted` PASS; live x2 | PASS |
| A7 | SOURCE_CHANGED both directions | `TestP43_02_SourceChangedUpload/Download` PASS | PASS |
| A8 | assemble + hash | `TestP43_02_AssembleVerify` (4 subtests) PASS; live done sha match | PASS |
| A9 | idempotent create | `TestV1_P43_CreateIdempotent` PASS (3 PASS in `-run TestV1_P43`, ok 0.010s) | PASS |
| A10 | activity counts | `TestV1_P43_Activity` PASS; live `{"active":0,"failed":3,"interrupted":0}` | PASS |
| A11 | resume empty body | `TestV1_P43_ResumeNoBody` PASS; live resume with `{}` 200 | PASS |
| A12 | atomic throttled checkpoint | `TestP43_02_CheckpointCadence` PASS; live transfers.json written on create/interrupt/restart | PASS |
| G1 | dot element only on /transfers | `grep -c nav-activity-dot web/src/components/Sidebar.tsx` → 1 (`Sidebar.tsx:46`) | PASS |
| G2 | no raw colour literals | `web/src/index.css:585-595` uses `var(--activity-dot)`, `var(--yellow-glow)`, `var(--red)`; no hex in the block | PASS |
| G3 | no copy path bypasses transfers | `grep -rn 'fs/download\|file-download' web/src` → 0; `grep -rn 'fsWrite(' web/src --include=*.tsx` → 0 | PASS |
| W1 | dot: idle absent / active is-active / error is-error | vitest `Sidebar.activity.test.tsx`; screenshots verified below | PASS |
| W2 | list state/progress/bytes/actions | vitest `Transfers.actions.test.tsx` (5 states) | PASS |
| W3 | one poller 2s/10s | vitest `activity.test.tsx` | PASS |
| L1 | interrupt → resume → done, sha match | live, `p4305g_walk_trace.json` L1 | PASS |
| L2 | agent kill → interrupted → resume → done | live, trace L2; `done4.json` | FAIL (F3) |
| L3 | server kill → interrupted(server_restart) → resume → done | live, trace L3 run1/run2; `done3.json` | FAIL (F3) |
| S1 | indicator screenshot | `p4305r_dot_active.png` + `p4305r_dot_idle.png` opened (vision): active = amber dot left of Transfers icon, ACTIVE 1, row `active 41943040/104857600 40.0%`; idle = no dot, ACTIVE 0; `.nav-activity-dot.is-active { animation: transfer-blink 1.2s }`. CITED-FROM-CODER (the active shot's rows are fixture-seeded agents `p43r-ci-agen`, `vegas-c2022`) | PASS |
| (d) | actual agent-detail copy path through the list | own API replay: `POST /api/v1/files` 201 (27 B) → `POST /api/v1/agents/p43-agent/transfer` 201 `xfer-1798877964364938385` → done, `sha256_done` == source `b219f66ec16d282f05f7fe9aa2e7567fdc38e7dc8fbb973f86086cda2792a2aa` == dst sha; coder evidence `p4305r_copy_path_evidence.json` also read (201/201/done) | PASS |
| deploy | live OVH/radxa proof | — | owed by P43-06 |

## Suites at HEAD 2fb41f6 (own numbers)

- `go test ./internal/server -run 'TestP43|TestV1_.*Transfer|TestTransferManager' -count=1 -v` → 44 `--- PASS`, 0 `--- FAIL`, 1 `--- SKIP` (`TestV1_CreateTransfer`), `ok github.com/falke-ai-circuit/probe/internal/server 3.630s` (`p4305g_gotest.log`)
- `go test ./internal/server -run 'TestV1_P43' -count=1 -v` → 3 PASS, ok 0.010s
- `go test ./cmd/probe-server ./cmd/probe -run 'TestP43_05R' -count=1 -v` → 2 PASS (`p4305g_cmdtest.log`)
- `cd web && npx vitest run` → Test Files 24 passed (24), Tests 126 passed (126), Duration 5.55s (`p4305g_vitest.log`)
- `go build ./...` rc 0; `go vet ./internal/server ./cmd/probe ./cmd/probe-server` rc 0 (`p4305g_build.log` empty); `npm run build` rc 0, 10.31s, `dist/assets/index-C-S9r7x-.css` 34.08 kB, `index-ZPms5nNL.js` 383.45 kB (`p4305g_webbuild.log`)

## Evidence

- Trace: `/opt/data/tmp/probe123/P43/p4305g_walk_trace.json`; server log `p4305g_server.log`; agent log `p4305g_agent.log`; `done1.json` (L1 done), `done3.json` (L3 run1 failed PART_DIVERGED), `done4.json` (L2 failed PART_DIVERGED); copy-path `p4305g_copy_path_evidence.json`.
- Rig: `/tmp/p4305g` (probe-server 127.0.0.1:17702 TLS, agent `p43-agent`, data dir `/tmp/p4305g/data`, transfer size 24 MiB = 25165824 B, chunk 262144).
- Screenshots (coder's, opened): `/opt/data/tmp/probe123/P43/p4305r_dot_active.png`, `p4305r_dot_idle.png`.

## Limits

- L2/L3 measured with `pkill -9` on host processes (spec says docker restart; same signal class for the server, agent disconnect path identical).
- (d) dot screenshot is the coder's fixture-seeded capture, not re-captured on my rig; the CSS animation and class binding were re-read at head.
- Deploy-scoped cells (live OVH/radxa) are owed by P43-06.
