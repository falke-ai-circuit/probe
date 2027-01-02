# Transfers (v1.21.0+)

PROBE's resumable file-transfer subsystem (milestone P43). A transfer is one durable record that
moves bytes between a server-local path and an agent path, in either direction, and survives an
operator interrupt, an agent disconnect, or a server restart.

## Model

- **Direction**: `upload` = server → agent; `download` = agent → server.
- **Durable record**: `FileTransfer` lives in `transfers.json` beside the server data dir
  (`<dataDir>/transfers.json`, wired by `SetTransferPath` in `cmd/probe-server/main.go` and
  `cmd/probe/serve.go`). Writes are atomic (`tmp` + `fsync` + `rename`).
- **States**: `queued`, `active`, `interrupted`, `done`, `failed`, `cancelled`. `status` is a
  read-only legacy mirror (`queued→pending`, `active→transferring`, `interrupted→paused`,
  `done→completed`).
- **Interrupted reasons**: `operator`, `agent_disconnect`, `server_restart`. A disconnect or a
  server restart is always `interrupted`, **never** `failed`; a persisted `active` row is loaded as
  `interrupted(server_restart)`.
- **`AckedOffset`**: the last chunk the peer confirmed. In memory it advances per chunk; the
  durable file checkpoints at `max(1 MiB, 500 ms)` and forced transition writes (interrupt, resume,
  error, done). `offset` remains a legacy mirror.
- **Attempts**: `Attempt` increments on each resume; per-transfer executors are serialized and the
  upload/download loops stop when `Attempt` changes, so an old executor cannot write after a resume.
- **Part files**: upload writes `<remote_path>.probe-part` then `fs_move`s it to the final remote
  path; download writes `<local_path>.probe-part` then renames it. The assembled result is hashed and
  stored as `sha256_done`; a mismatch is `failed` with `error_code=SHA_MISMATCH`. Upload source size
  and mtime are captured at create; a changed source is `failed SOURCE_CHANGED`.
- **Error codes** (terminal unless noted): `SOURCE_CHANGED`, `SHA_MISMATCH`, `PART_DIVERGED`,
  `AGENT_GONE`. Only `AGENT_GONE` is retryable: `POST /api/v1/transfers/{id}/resume` accepts a
  `failed` row with that code (Attempt advances, error fields clear); other failed codes return
  `409 INVALID_PARAMS` and stay terminal.
- **Auto-resume** is opt-in: `PROBE_TRANSFER_AUTO_RESUME=1` or config
  `server.auto_resume_transfers: true` resumes `interrupted(agent_disconnect)` rows when that agent
  reconnects, capped at 3 attempts. Default off — the operator clicks Resume.

## Interrupt and resume

- `POST /api/v1/transfers/{id}/interrupt` (alias `/pause`) marks the row
  `interrupted(operator)`; the chunk loop exits at the next check. The response reports the
  durable `acked_offset`.
- `POST /api/v1/transfers/{id}/resume` starts from the durable `AckedOffset`, **never** from the
  part file's size. An empty body uses the persisted `local_path`; a body `{"local_path":"..."}`
  overrides it.
- **Resume preflight** reconciles the part with `AckedOffset` before the first chunk:

  | observation | action |
  |---|---|
  | `part == AckedOffset` | continue from `AckedOffset` |
  | `part > AckedOffset` | truncate the part to `AckedOffset`, re-stat to confirm, continue from `AckedOffset` |
  | `part < AckedOffset` | lower `AckedOffset` to the part size, checkpoint, continue |
  | part missing / not a regular file while `AckedOffset > 0`, or reconciliation fails | `failed PART_DIVERGED` (terminal) |

- **Upload leg truncate**: the server sends `file_save` with the additive optional
  `FSParams.TruncateTo *int64` (`json:"truncate_to,omitempty"`), `ExpectedSize = AckedOffset`, and
  empty data. The agent does `f.Truncate(n)` before the chunk loop and verifies the resulting size.
  An old agent that does not know the field ignores it; the re-`fs_stat` sees the part still ahead,
  so the server removes the part, sets `AckedOffset = 0`, restarts from 0, and logs:
  `[transfer] <id>: part ahead by <n> bytes, truncate unsupported — restarting from 0`.
- **Download leg truncate**: the part is server-local; `os.Truncate(localPart, AckedOffset)` and
  re-stat, no protocol change.
- **`PART_DIVERGED` is terminal only for the four unrepairable cases**:
  1. `fs_stat` returns an error other than not-exist while `AckedOffset > 0`;
  2. the part is not a regular file;
  3. truncate or remove reports success but a re-`fs_stat` still shows size > `AckedOffset`;
  4. truncate and `file_remove` both error.
  Assembly hash mismatch is `SHA_MISMATCH`, not `PART_DIVERGED`.
- **Why the part can run ahead (P43-05G F3 lesson)**: `AckedOffset` in `transfers.json` is a
  throttled durable checkpoint; the agent part can contain chunks that landed after the last
  checkpoint. The durable `AckedOffset` is the resume point — a longer part is normal after a kill
  and is truncated back to the acked point rather than treated as fatal. Bytes past `AckedOffset`
  are re-read from the source and the final assembly hash is checked either way.

## Copy paths — all agent-detail copies go through transfers

- Agent detail → Files → **Download** creates a `download` transfer from the remote path.
- Agent detail → Files → **Upload replacement** (per-file) and the toolbar **Upload** picker stage
  the chosen file with `POST /api/v1/files`, then create an `upload` transfer to the target remote
  path.
- The **Transfers** page lists every row across agents and exposes the per-state actions.
- Raw chunk upload `POST /api/v1/agents/{id}/fs/upload` registers/advances one transfer record per
  `Idempotency-Key` via `TrackRawUpload`.
- Not copy paths (excluded): read-only file viewer (`fs-read`), screen capture/live streams, agent
  self-update, and server-local Builder artifacts (`POST /api/v1/files` staging alone, or
  `GET /api/v1/builds/{id}/download`). Legacy `GET /api/v1/agents/{id}/fs/download` and
  `file-download` have no WebUI callers.

## HTTP API

All routes are under the authenticated `/api/v1` surface.

| Method + path | Purpose / notes |
|---|---|
| `POST /api/v1/agents/{id}/transfer` | Create. Body `{"direction":"upload\|download","remote_path":"...","local_path":"...","chunk_size":65536}` plus optional `transfer_id`. `Idempotency-Key` header (or body `transfer_id`) matches on key + `(agent,direction,remote_path,total_size,sha256)`: new `201`, same payload `200` with the existing record, different payload `409 IDEMPOTENCY_CONFLICT`. An omitted `local_path` resolves in the managed artifacts directory. Chunk size defaults 64 KiB, capped 512 KiB. |
| `GET /api/v1/transfers` | List, filter `?state=` and `?agent_id=`. |
| `GET /api/v1/transfers/{id}` | One record plus computed `percent`. |
| `POST /api/v1/transfers/{id}/interrupt` | `interrupted(operator)`; returns `{interrupted, acked_offset}`. |
| `POST /api/v1/transfers/{id}/pause` | Alias of interrupt; returns `{paused, interrupted, acked_offset}`. |
| `POST /api/v1/transfers/{id}/resume` | Resume from durable `AckedOffset`; body `{}` uses persisted `local_path`; `409` on a non-resumable state, `404` unknown id; `failed AGENT_GONE` is accepted. |
| `POST /api/v1/transfers/{id}/cancel` | `cancelled`; the loop exits at the next chunk check. |
| `POST /api/v1/transfers/{id}/verify` | Body `{"verify_path":"..."}` (defaults to the final path). On mismatch marks `failed SHA_MISMATCH`. |
| `DELETE /api/v1/transfers/{id}` | Removes a terminal row; `409 TRANSFER_ACTIVE` while active. |
| `GET /api/v1/transfers/activity` | `{"active":N,"interrupted":M,"failed":F,"updated_at":"..."}` — the sidebar dot poll. |

## WebUI

- **Transfers page**: canonical state, progress (`acked_offset/total_size` and percent), bytes,
  source SHA-256, updated time, state filter, and actions — active/queued: interrupt/cancel;
  interrupted: resume/cancel; failed: retry only for `AGENT_GONE` otherwise dismiss; done:
  verify/dismiss; cancelled: dismiss. Polls 2 s while any row is queued/active, 10 s otherwise, and
  pauses while the document is hidden.
- **Sidebar blinking dot**: the **Transfers** nav item shows a dot only when the activity poll
  reports active or failed work — a 1.2 s blink while active and a red pulse when failed rows
  exist; no dot when idle. Reduced-motion preference disables the animation.

## Deployed

v1.21.0 on OVH CT100 and radxa (build `46c4cd7`, `Semver=1.21.0` override; source default and
Makefile `VERSION` bumped to `1.21.0` in P43-08). Live deploy proof: a 24 MiB upload interrupted
mid-flight and resumed to `done` with `sha256_done == source == remote` on the deployed OVH server.
