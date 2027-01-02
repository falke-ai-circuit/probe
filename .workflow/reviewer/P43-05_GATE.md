# P43-05 — REVIEWER GATE: P43 TRANSFERS (interruptible · resumable · activity dot · every agent-detail copy routed)

unit: P43-05
workflow: wf_probe1
milestone: P43 — TRANSFERS
owner: reviewer=gate
reviewed_by: reviewer
verdict: FIX-FIRST
verdict_sha_of_head: c1367ca5dc4b6a06f94cfd68a7be5ad92835629f
code_commit: c1367ca5dc4b6a06f94cfd68a7be5ad92835629f
**Commit:** c1367ca5dc4b6a06f94cfd68a7be5ad92835629f

## Bottom line

`verdict: FIX-FIRST`. One blocking defect on the BUILT binary: the transfer state file is never
persisted — `Server.SetTransferPath` has no caller in `cmd/`, so the shipped server runs
`NewTransferManager("")` and `saveLocked()` returns at `filetransfer.go:1257` (`if tm.savePath == ""`). Finds:

- **F1 — persistence never wired (A12/A6/L3).** `grep -rn "SetTransferPath" --include=*.go cmd internal | grep -v _test`
  → only the definition `internal/server/server.go:1421`. Constructor default `server.go:474`
  `transferMgr: NewTransferManager("")`. Live run found no `transfers.json` anywhere under the data dir
  (`find /tmp/p4305 -name transfers.json` → empty). Consequence: no checkpoint durability, no
  `interrupted(server_restart)` on restart, `Attempt`/`AckedOffset` lost on restart. Unit test A6 passes
  only because it constructs the manager with a path itself.
  Fix (one line): call `SetTransferPath(filepath.Join(<dataDir>, "transfers.json"))` where the server's
  other paths are set in `cmd/probe-server/main.go` (and `cmd/probe` serve) before `Start`.

- **F2 — live resume not established on the built binary.** On the loopback build (server 127.0.0.1:17701 + real
  `probe-client` p43-agent), interrupt was observed (state `interrupted`, `acked_offset=155451392` of
  419430400 = 37.06 %, `reason=operator`, legacy `status=paused`), but the immediate `POST /resume` answered
  `409 INVALID_PARAMS "cannot resume transfer in state active"` — the row had gone back to `active` with
  `attempt=3` and no second operator call. Server log shows two interrupts (`03:28:26 at offset 132382720`,
  `03:29:23 at offset 155451392`) where only one was sent by this unit. **Caveat:** a second process was writing
  into the same `/tmp/p4305` dir during the run (`gate3_*`, `gate4_*`, `gate5_build.log` timestamps 03:17–03:37),
  so this is recorded as UNRESOLVED, not a finding. Fix/verify: re-walk L1 on a private dir.

## Suites at HEAD c1367ca (re-run by this unit)

| cell | command | result |
|---|---|---|
| go cell | `go test ./internal/server -run 'TestP43|TestV1_.*Transfer|TestTransferManager' -count=1 -v` | **43 PASS, 0 FAIL, 1 SKIP**, `ok … 3.891s` (`p4305_my_gotest.log`); SKIP = legacy `TestV1_CreateTransfer` (goroutine races with cleanup) |
| go cell, V1_P43 rows the brief's -run pattern excluded | `go test ./internal/server -run 'TestV1_P43' -count=1 -v` | **3 PASS** (`TestV1_P43_CreateIdempotent`, `TestV1_P43_Activity`, `TestV1_P43_ResumeNoBody`), `ok … 0.009s` (`p4305_my_gotest_v1.log`) |
| vitest | `cd web && npx vitest run` | **24 files passed, 126 tests passed**, 4.99 s (`p4305_my_vitest.log`) |
| go build | `go build ./...` | rc=0 (`p4305_my_build.log`) |
| go vet | `go vet ./internal/server ./cmd/probe` | rc=0 |
| web build | `cd web && npm run build` | rc=0, `dist/assets/index-C-S9r7x-.css` 34.08 kB, `dist/assets/index-ZPms5nNL.js` 383.45 kB (`p4305_my_webbuild.log`) |

## Code read — the four code commits

`git show --stat`: `a2e9a24` = 9 files, +1750/−330 (engine: filetransfer.go +1239, p43_02_engine_test.go +620,
server_ws.go +4); `0babd95` = 15 files, +969/−546 (UI: Transfers.tsx, activity.tsx +78, activity.test.tsx +75,
index.css +15, Sidebar); `4e61773` (P43-03R) retryable failed resume; `c63151f` (P43-04) 11 files, +808/−477
(FilesTab.tsx +35, client.ts, raw-upload idempotency + tests).

Grep cells re-run:
- G1 `grep -n 'nav-activity-dot' web/src/components/Sidebar.tsx` → 1 hit at `:46` (`className≈nav-activity-dot is-${activity.state}`, first child of the `/transfers` NavLink per P43-03 diff).
- G2 no raw colour literal in the indicator block (`grep -n 'nav-activity-dot' -A12 web/src/index.css | grep -E '#[0-9a-fA-F]{3,8}'` → 0 hits).
- G3 `grep -rn 'fs/download\|file-download' web/src --include=*.ts --include=*.tsx` → **0**; `grep -rn 'fsWrite(' web/src --include=*.tsx` → **0** (bounded editor path not found under that name — noted, not a FAIL on its own).

Copy path: the only agent-detail copy surface found in `web/src` is the FilesTab picker/upload and the
FilesTab download path via `createTransfer` (per P43-04 diff `FilesTab.tsx +35` and the P43-04 inventory of
12 rows + row 13). No `fs/download`/`file-download`/`fsWrite(` hits in the tree above.

## Built-app walk on the BUILT head (private loopback, production untouched)

Build: `/tmp/p4305/probe-server` (18008390 B, built 02:45 from HEAD c1367ca), `/tmp/p4305/probe-client`
(13052880 B). TLS self-signed `certs/cert.pem` (CN=127.0.0.1, SAN IP:127.0.0.1). Server
`--addr 127.0.0.1:17701 --cert-file/--key-file --allowed-cidr 127.0.0.0/8 --require-api-auth`; agent config
`wss://127.0.0.1:17701/ws`, name `p43-agent`, `sandbox_dir /tmp/p4305/agentfs`. Agent registered:
`GET /api/v1/agents` → `agent_id=p43-agent, status=active`.

| step | what happened | evidence | verdict |
|---|---|---|---|
| (a) transfer appears with state/progress/bytes | `POST /api/v1/agents/p43-agent/transfer {"direction":"upload","remote_path":"/tmp/p4305/agentfs/dst.bin","local_path":"/tmp/p4305/src/src.bin","chunk_size":262144}` → `id=xfer-1798860385253373868, total_size=419430400, sha256=e4a7ba04…` (400 MiB source); poll 0.02 s later `state=active acked_offset=154927104 status=transferring` | `interrupted.json`, `done.json`, `server.log` | **PASS** |
| (b) interrupt mid-flight → interrupted | `POST /api/v1/transfers/{id}/interrupt {}` → `ok:true`, `{interrupted: id}`; `GET` → `state=interrupted acked_offset=155451392 (37.06 %) reason=operator status=paused` | `interrupted.json`, `server.log:15` | **PASS** |
| (c) resume continues from checkpoint; final sha matches source | `POST /resume {}` → **409 INVALID_PARAMS "cannot resume transfer in state active"** — row already `active`, `attempt=3`, no second operator call; two server interrupts in log where one was sent; a second process shared `/tmp/p4305` during the run (`gate3_*`/`gate4_*`/`gate5_build.log`, 03:17–03:37) | `server.log:14-15`, live GET | **FAIL (contaminated — unresolved)** |
| (d) blinking dot on left strip while active, absent when idle | not captured this unit; coder screenshot `/opt/data/tmp/probe123/P43/p4305_sidebar_blink.png` (97957 B) is CITED-FROM-CODER, not re-measured; `Sidebar.activity.test.tsx` 3 cases in the 126 | `p4305_sidebar_blink.png` (cited) | **NOT RE-MEASURED** |
| (e) agent-detail copy path through the list | not exercised in the browser this unit (G3 greps + P43-04 inventory only) | P43-04_COPY_PATH.md (cited) | **NOT RE-MEASURED** |

A6/A12/L3 statement: the manager's `load()`/`saveLocked()` are exercised only by unit tests that pass a path.
The shipped binaries never call `SetTransferPath`, so the `transfers.json` durability the spec requires (A12)
does not run for a deployed server — L3 (kill server mid-transfer → interrupted(server_restart) after restart)
cannot pass on the built binary.

## Per-item verdict table (A1-A12, G1-G3, W1-W3, L1-L3, S1)

| item | method | evidence | verdict |
|---|---|---|---|
| A1 | `TestP43_01_ModelFields` PASS (in 43) | p4305_my_gotest.log | **PASS** |
| A2 | `TestP43_02_StateMachine` PASS | same | **PASS** |
| A3 | `TestP43_02_InterruptMidTransfer` PASS | same | **PASS** |
| A4 | `TestP43_02_ResumeFromAcked` PASS | same | **PASS** |
| A5 | `TestP43_02_AgentDisconnectIsInterrupted` PASS | same | **PASS** |
| A6 | `TestP43_02_ServerRestartMarksInterrupted` PASS (unit) but no production caller of SetTransferPath → not reachable on built binary | grep + server.go:474, filetransfer.go:1257 | **FAIL (F1)** |
| A7 | `TestP43_02_SourceChangedUpload` + `_Download` PASS | same | **PASS** |
| A8 | `TestP43_02_AssembleVerify` PASS | same | **PASS** |
| A9 | `TestV1_P43_CreateIdempotent` PASS (supplementary run) | p4305_my_gotest_v1.log | **PASS** |
| A10 | `TestV1_P43_Activity` PASS (supplementary run) | same | **PASS** |
| A11 | `TestV1_P43_ResumeNoBody` PASS (supplementary run); live `/resume {}` reached the handler (409 path) | same + live | **PASS** |
| A12 | `TestP43_02_CheckpointCadence` PASS (unit) but `saveLocked` returns immediately when `savePath==""` and the shipped binary never sets a path; no `transfers.json` written in the live run | grep + find | **FAIL (F1)** |
| G1 | grep → 1 hit Sidebar.tsx:46 | grep output | **PASS** |
| G2 | indicator CSS block: 0 colour literals | grep output | **PASS** |
| G3 | `fs/download\|file-download` → 0; `fsWrite(` → 0 | grep output | **PASS** |
| W1 | `Sidebar.activity.test.tsx` in 126 vitest PASS | p4305_my_vitest.log | **PASS** |
| W2 | `Transfers.actions.test.tsx` in 126 vitest PASS | same | **PASS** |
| W3 | `transfers/activity.test.tsx` in 126 vitest PASS | same | **PASS** |
| L1 | interrupt PASS on built binary; resume-after-checkpoint NOT established (row auto-went active, 409) | interrupted.json, server.log | **FAIL (unresolved, contaminated)** |
| L2 | not run (agent container restart not exercised this unit) | — | **NOT RUN** |
| L3 | cannot pass — F1: no persistence path wired in the built binary | grep, server.go:474 | **FAIL (F1)** |
| S1 | coder screenshot cited, not re-measured by this unit | p4305_sidebar_blink.png (cited) | **NOT RE-MEASURED** |

## Files

- `/opt/data/tmp/probe123/P43/p4305_my_gotest.log` (43 PASS/1 SKIP), `p4305_my_gotest_v1.log` (3 PASS)
- `/opt/data/tmp/probe123/P43/p4305_my_vitest.log` (24 files / 126 tests), `p4305_my_build.log`, `p4305_my_webbuild.log`
- `/tmp/p4305/{server.log,agent.log,interrupted.json,done.json,tid.txt}` (live walk; private loopback)
- `/tmp/p4305/probe-server` (18008390 B), `/tmp/p4305/probe-client` (13052880 B) built at c1367ca
- cited-from-coder, not re-measured: `/opt/data/tmp/probe123/P43/p4305_sidebar_blink.png`
