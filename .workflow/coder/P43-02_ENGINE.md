# P43-02 — TRANSFERS engine: interruptible · resumable · durable

unit: P43-02
owner: coder=build
reviewed_by: pending-review
verdict: PASS
verdict_sha_of_head: a2e9a24d08ddab510663b402e35836a79b5f657e
sha: a2e9a24d08ddab510663b402e35836a79b5f657e

**Commit:** a2e9a24d08ddab510663b402e35836a79b5f657e

Repo: `/opt/data/workspace-operative/probe`, branch `main`, pushed
`706417a..a2e9a24` (code); record commit is the `.workflow/coder/P43-02_ENGINE.md`
commit beside it and is reported in the close line.

## Delivered

- `internal/server/filetransfer.go` — `FileTransfer` extended in place:
  `LocalPath`, `AckedOffset`, `SHA256Done`, canonical `State`
  (`queued|active|interrupted|done|failed|cancelled`), legacy `Status` mirror,
  `Reason`, `ErrorCode`, `SourceSize`, `SourceMtimeUnix`, `IdemKey`, `Attempt`,
  `StartedAt`, `CompletedAt`; `Offset` retained as legacy mirror. State
  transition validation (only P43-01 §1 transitions legal), explicit
  interrupt/resume/cancel/fail/done verbs, `Activity()` counts, idempotent
  create matching `IdemKey + (agent,direction,remote,total,sha)`, download
  source digest capture.
- Part-file assembly: upload writes `<RemotePath>.probe-part` then `fs_move`
  part→final; download writes `<LocalPath>.probe-part` then renames; both hash
  the assembled result and store `SHA256Done`; mismatch → `failed SHA_MISMATCH`;
  source stat/hash divergence → `failed SOURCE_CHANGED`; part larger than
  `AckedOffset` → `failed PART_DIVERGED`.
- Durability: `saveLocked()` uses atomic tmp+fsync+rename (`writeFileAtomic`);
  per-chunk `AckOffset` checkpoints at `max(1 MiB, 500 ms)`, forced on
  transitions; `load()` turns an `active` record into
  `interrupted(server_restart)` while keeping `UpdatedAt`.
- Wire: no new agent message type. `internal/agent/agent.go` `writeFileChunk`
  now refuses an offset past the existing part with typed `OFFSET_CONFLICT`
  (`actual_size` detail); the server aligns `AckedOffset` to the reported size
  and re-sends, never silently truncating.
- HTTP (`api_v1.go`, `api_v1_transfer.go`, `api_v1_fs_transfer.go`):
  `POST /api/v1/transfers/{id}/interrupt` (alias `/pause`) returns
  `{interrupted, acked_offset}`; `DELETE /api/v1/transfers/{id}` terminal-only
  (409 while active); `GET /api/v1/transfers/activity` returns
  `{active, interrupted, failed, updated_at}`; `GET /api/v1/transfers` filters
  `?state=&agent_id=`; create honours `Idempotency-Key` header or body
  `transfer_id` (same payload 200 same id, different payload 409
  `IDEMPOTENCY_CONFLICT`); resume accepts empty body and uses persisted
  `LocalPath`; verify defaults the path and marks `failed SHA_MISMATCH` on
  mismatch; raw upload records `Idempotency-Key`.
- D-4 knob: `PROBE_TRANSFER_AUTO_RESUME=0|1` (default off) and config field
  `server.auto_resume_transfers` (mapped to the env knob in `applyDefaults`);
  reconnect hook resumes `interrupted(agent_disconnect)` rows for that agent,
  capped at 3 attempts.

## Acceptance table — A1..A12

Command (quoted):

```
$ GOROOT=/opt/data/sdk/go1.25.0-stock GOPATH=/opt/data/gopath GOFLAGS=-mod=vendor \
    go test ./internal/server -run 'TestP43_|TestV1_P43_' -count=1
ok  github.com/falke-ai-circuit/probe/internal/server  4.367s
```

| row | test | verdict | evidence |
|---|---|---|---|
| A1 | `TestP43_01_ModelFields` | PASS | JSON round-trip carries all §1 fields; legacy mirror table `queued→pending, active→transferring, interrupted→paused, done→completed, failed, cancelled`; grep `AckedOffset\|IdemKey\|ErrorCode\|SHA256Done` in `filetransfer.go` = 38 hits |
| A2 | `TestP43_02_StateMachine` | PASS | legal rows queued→active, active→interrupted→active, active→cancelled/done/failed, interrupted→cancelled/failed; illegal active Resume, done Interrupt/Resume, cancelled Resume, failed Interrupt all error |
| A3 | `TestP43_02_InterruptMidTransfer` | PASS | fake writer interrupts after chunk 1 → writes ≤1, state `interrupted(operator)`, `acked_offset=4`, reload from `transfers.json` still interrupted/4/paused |
| A4 | `TestP43_02_ResumeFromAcked` | PASS | resume with `acked_offset=4` and agent part size 4 → first `fs_write` Offset = 4; completion done, `sha256_done == sha256` |
| A5 | `TestP43_02_AgentDisconnectIsInterrupted` | PASS | 3× `ForwardRefusal AGENT_NOT_CONNECTED` → state `interrupted`, reason `agent_disconnect`, not failed |
| A6 | `TestP43_02_ServerRestartMarksInterrupted` | PASS | active record saved → new manager load → `interrupted(server_restart)`, `UpdatedAt` unchanged |
| A7 | `TestP43_02_SourceChangedUpload` + `TestP43_02_SourceChangedDownload` | PASS | upload local bytes edited → failed `SOURCE_CHANGED`; download agent hash differs from captured SHA → failed `SOURCE_CHANGED` |
| A8 | `TestP43_02_AssembleVerify` (upload match/mismatch, download match/mismatch) | PASS | upload `fs_move` part→remote + matching hash → done; mismatch → failed `SHA_MISMATCH`; download rename part→local + hash match → done, mismatch → failed `SHA_MISMATCH` |
| A9 | `TestV1_P43_CreateIdempotent` | PASS | same key+payload → 201 then 200 same id; different payload → 409 `IDEMPOTENCY_CONFLICT` |
| A10 | `TestV1_P43_Activity` | PASS | `GET /api/v1/transfers/activity` → active=1 interrupted=1 failed=1 + updated_at; manager `Activity()` iterates direct counts, no list scan |
| A11 | `TestV1_P43_ResumeNoBody` | PASS | `POST /transfers/{id}/resume` nil body → 200, response `local_path` = persisted `LocalPath`, Attempt advanced |
| A12 | `TestP43_02_CheckpointCadence` | PASS | 20×64 KiB chunk acks → ≤3 durable writes; forced interrupt persists `acked_offset=1310720`; state JSON valid; no `.tmp-*` leftovers |

Supporting checks:

```
$ GOROOT=/opt/data/sdk/go1.25.0-stock GOPATH=/opt/data/gopath GOFLAGS=-mod=vendor go build ./...
BUILD=0
$ GOROOT=/opt/data/sdk/go1.25.0-stock GOPATH=/opt/data/gopath GOFLAGS=-mod=vendor \
    go vet ./internal/server ./internal/agent ./cmd/probe
VET=0
$ git diff --check
(clean)
```

Existing transfer regressions were updated for the P43 canonical state contract
(`interrupted → active`; legacy status mirror `transferring`):
`TestTransferManager_PauseResume`, `TestV1_ResumeTransfer`; full targeted run
also included `TestTransferManager_*` and `TestV1_{ListTransfers,GetTransfer,PauseTransfer,ResumeTransfer,VerifyTransfer}` — all pass.

## Decisions D-1..D-5

- D-1 `state` canonical, legacy `status` read-only mirror — kept; tests A1/A2.
- D-2 `<RemotePath>.probe-part` + `fs_move`; no new agent type — kept; A8.
- D-3 agent disconnect is `interrupted`, never `failed` — kept; A5.
- D-4 auto-resume knob `PROBE_TRANSFER_AUTO_RESUME` / `server.auto_resume_transfers`,
  default off, MaxAttempts 3 — named and wired; no test (spec: knob named, no test).
- D-5 exclusions X1–X4 unchanged; no UI (§4) or agent-detail copy paths (§5)
  touched. `web/src` has zero changes in this commit.

## Commits and scope

Code commit `a2e9a24d08ddab510663b402e35836a79b5f657e`, 9 files, +1750/-330:
`cmd/probe/config.go`, `internal/agent/agent.go`, `internal/server/api_v1.go`,
`api_v1_fs_transfer.go`, `api_v1_transfer.go`, `filetransfer.go`,
`filetransfer_test.go`, `server_ws.go`, new `p43_02_engine_test.go`.
Record commit: `.workflow/coder/P43-02_ENGINE.md` (reported with the code sha).
No deploy; production OVH/radxa untouched.

## Open item

Full `./internal/server` suite / race detector were not run (targeted P43 +
legacy transfer cells PASS). Live substrate rows L1–L3 and UI rows G1–G3/W1–W3/
S1 belong to P43-03..P43-06. `TestP43_02_AgentDisconnectIsInterrupted` exercises
the existing 1 s × 2 retry backoff (≈2 s test time).
