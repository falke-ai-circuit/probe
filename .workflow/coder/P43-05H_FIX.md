# P43-05H — amended resume-preflight rule (F3: part ahead of durable acked offset)

unit: P43-05H (the P43-05S amendment text calls this fix P43-05T — same unit)
workflow: wf_probe1
owner: coder=build
reviewed_by: pending-review
verdict: PASS
verdict_sha_of_head: aceba0ce8638428da6125f4e3fc73d5477cb69af
code_commit: aceba0ce8638428da6125f4e3fc73d5477cb69af
sha: aceba0ce8638428da6125f4e3fc73d5477cb69af

**Commit:** aceba0ce8638428da6125f4e3fc73d5477cb69af

Repo: `/opt/data/workspace-operative/probe`, branch `main`, starting HEAD `086bdf8` (P43-05S spec amendment; code head `be9d101`).
Code commit `aceba0c` pushed `086bdf8..aceba0c`. No deploy (P43-06 owns); OVH/radxa untouched.

## F3 verdict — PASS

Gate finding `/opt/data/tmp/probe123/P43/P43-05G_GATE.md` § F3: resume after agent kill L2 / server kill L3 landed terminal `failed PART_DIVERGED` because the agent part was longer than durable `acked_offset` (gate rows: L2 5242880 vs 4980736; L3 6815744 vs 6291456; L3 4194304 vs 3145728).

Implemented against the amended rule in `/opt/data/tmp/probe123/P43/P43-05S_SPEC_AMEND.md` §1/§3/D-8:

- **Upload leg**: durable `acked` is reconciled by `preflightUploadPart`; when `partSize > AckedOffset` it sends `file_save` with the additive optional `FSParams.TruncateTo *int64` (plus `ExpectedSize = AckedOffset`, empty data). The agent truncates `f.Truncate(n)` before the write branch and verifies the resulting size. The server re-`fs_stat`s, then continues from `AckedOffset`. If the truncate did not take (old agent ignores the field or rejects it), it falls back to `file_remove`, re-`fs_stat`s, sets `AckedOffset = 0`, and logs exactly `[transfer] %s: part ahead by %d bytes, truncate unsupported — restarting from 0`.
- **Download leg**: server-local part is truncated in place with `os.Truncate(localPart, AckedOffset)`, re-`stat`, then continues from `AckedOffset`; no protocol change.
- **Terminal `PART_DIVERGED` only for the four §1/§3 cases**: (i) part `fs_stat` error other than not-exist while `AckedOffset > 0`; (ii) part is not a regular file (`is_dir` or non-regular mode); (iii) truncate or remove reports success but re-`fs_stat` still shows `size > AckedOffset`; (iv) truncate and `file_remove` both error. Assembly hash mismatch remains `SHA_MISMATCH` (`filetransfer.go` hash check unchanged).
- **P43-05R intact**: per-transfer executor serialization (`acquireExecution`) and `Attempt` fencing at the upload/download checkpoints remain unchanged; F1 `SetTransferPath` wiring and F2 immediate-interrupt resume are untouched. `TestP43_05R_ImmediateResumeSerializesExecutor` and both `TestP43_05R` entrypoint tests pass (see suites).

### Live table — L2 / L3 runs (private `/tmp/p4305h`, port 17711)

Source: `/tmp/p4305h/src/src.bin` 25165824 bytes, sha256 `26dbc63bfc8e07704bd7128c0b863463fff06f572789d52fbd03cd2fc46c6a5f`; built binaries from `aceba0c`; script `/opt/data/profiles/coder/cache/scratch/p43_05h_live.py`; raw trace `/opt/data/tmp/probe123/P43/p4305h_live_trace.json`; logs `p4305h_server.log`, `p4305h_agent.log`, `p4305h_live_console.log`.

Kill was issued while the transfer was active and the agent part was ahead of the durable `transfers.json` acked offset (monitor condition: part >= 2 MiB and part > durable acked; kill SIGKILL mid-chunk). `acked`/`part` below are the durable values at resume after interruption/restart; `part - acked` is the repaired excess.

| Run | Kill | acked | part | ahead | Resume result | sha256_done == source == remote |
|---|---|---:|---:|---:|---|---|
| L2_1 `xfer-1798883611126598669` | SIGKILL `probe-client` (mid-chunk; monitor part 2097152, durable acked 1048576) | 1835008 | 2097152 | 262144 | HTTP 200 → `done` (attempt 2) | `26dbc63b…` true |
| L2_2 `xfer-1798883741277910402` | SIGKILL `probe-client` (mid-chunk; monitor part 2097152, durable acked 1048576) | 1835008 | 2097152 | 262144 | HTTP 200 → `done` (attempt 2) | `26dbc63b…` true |
| L3_1 `xfer-1798883870681275430` | SIGKILL `probe-server` (mid-chunk; monitor part 2097152, durable acked 1048576) | 1048576 | 2097152 | 1048576 | HTTP 200 → `done` (attempt 2) | `26dbc63b…` true |
| L3_2 `xfer-1798883879448147869` | SIGKILL `probe-server` (mid-chunk; monitor part 2097152, durable acked 1048576) | 1048576 | 2097152 | 1048576 | HTTP 200 → `done` (attempt 2) | `26dbc63b…` true |

L2 interruption reason was `agent_disconnect` (server marked interrupted after the in-flight forward timeout); L3 interruption reason after restart was `server_restart` (load marked the active row and `/resume` ran the same preflight). All four resume paths took the upload truncate branch, reached `done`, and `sha256_done == sha256 == remote sha`.

**L1 spot-check (PASS)**: `xfer-1798883603085290665`, interrupt 200 at `acked_offset=6291456`, state `interrupted reason=operator`, `/resume` 200, terminal `done`, sha match `26dbc63b…` (trace `l1.pass=true`).

### Unit coverage

`go test ./internal/server ./internal/agent -run 'TestP43_05H|TestFSWrite' -count=1` PASS.

- `TestP43_05H_UploadPartAheadTruncatesAndCompletes` — part > acked → truncate to 4, re-stat, writes from offset 4, `done` with matching sha.
- `TestP43_05H_PartDivergedCases`:
  - `i_fs_stat_error_while_acked>0` — `failed PART_DIVERGED`;
  - `ii_part_is_not_a_regular_file` — `failed PART_DIVERGED` (`is_dir=true`);
  - `iii_remove_reports_success_but_part_still_ahead` — truncate ignored + `file_remove` no-op success → re-stat still > acked → `failed PART_DIVERGED`;
  - `iv_truncate_and_remove_both_error` — truncate error + `file_remove` error → `failed PART_DIVERGED`.
- `TestP43_05H_OldAgentFallbackRemovesAndRestartsFromZero` — old-agent ignore: truncate reports success but re-stat still ahead → `file_remove` → acked 0 → log contains `part ahead by 4 bytes, truncate unsupported — restarting from 0` → restarts write at offset 0 → `done` with matching sha.
- `TestP43_05H_DownloadLegTruncatesLocalPart` — local part 8 bytes with acked 4 → `os.Truncate` to 4 → download `done` sha match.
- Agent: `TestP43_05H_TruncateToTruncatesPartBeforeWrite` and `TestP43_05H_TruncateToThenChunkWrite` — `truncate_to` truncates before write, result `Verified`/size, combined truncate+chunk at offset works.
- Existing `TestFSWriteRefusesZeroByteWithoutExpectedSize` / `TestFSWriteEmptyFileWhenExpectedSizeZero` still pass (truncate-only is the only zero-data exception).

## Fix diff stat

`git show --stat --oneline aceba0c`:

```
 internal/agent/agent.go                   |  31 +++-
 internal/agent/p43_05h_truncate_test.go   |  53 ++++++
 internal/protocol/messages.go             |   4 +
 internal/server/filetransfer.go           | 233 ++++++++++++++++++++----
 internal/server/p43_05h_preflight_test.go | 286 ++++++++++++++++++++++++++++++
 5 files changed, 573 insertions(+), 34 deletions(-)
```

Numstat: `agent.go` 27+/4−, `p43_05h_truncate_test.go` 53+/0−, `messages.go` 4+/0−, `filetransfer.go` 203+/30−, `p43_05h_preflight_test.go` 286+/0−.

## Suite counts

- `go test ./internal/server -run 'TestP43|TestV1_.*Transfer|TestTransferManager' -count=1` → PASS `ok 4.027s`; verbose run 37 top-level PASS, 1 SKIP, 0 FAIL, `ok 2.863s` (`p4305h_go_server_suite.log`, `p4305h_go_server_suite_v.log`).
- `go test ./cmd/probe-server ./cmd/probe -run 'TestP43_05R' -count=1` → PASS `cmd/probe-server 3.119s`, `cmd/probe 3.040s` (`p4305h_cmd_suite.log`).
- `go test ./internal/protocol ./internal/agent -count=1` → PASS `protocol 0.279s`, `agent 29.777s`.
- `go build ./...` → RC 0 (`p4305h_build.log`); `go vet ./...` → RC 0 (`p4305h_vet.log`).
- `npm run build` → RC 0, 1826 modules, 7.54s (`p4305h_webbuild.log`); dist matches prior assets (`index-C-S9r7x-.css`, `index-ZPms5nNL.js`), no dist drift committed.
- `go test ./internal/server -run 'TestP43_05H' -count=1 -v` → 4 top-level tests + 4 subtests PASS.

## Open item

P43-05G reviewer re-gate on the built binary (L2/L3 acceptance rows now backed by the live table above).
