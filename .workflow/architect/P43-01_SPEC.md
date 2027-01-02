```
unit: P43-01
workflow: wf_probe1
milestone: P43 — TRANSFERS (interruptible · resumable · activity indicator · every agent-detail copy routed)
owner: architect
reviewed_by: reviewer
verdict: PASS
review_status: pending-P43-05 (reviewer gate)
head_at_spec: 0abe7d2 (P42-06 close; deployed build b8849b0)
verdict_sha_of_head: 706417abaaabd8e063536cc0aad096d8806a40b7
content_commit: db40d6daaab950a11eb265c828c0d3a5f7e40d05
rebind: parent header repair — 706417a is the record commit for this spec (.workflow/architect/P43-01_SPEC.md, 1 insertion: header sha line). Byte-identity proven before rebind: sha256 33ee82b28160… of the artefact on disk equals git show 706417a:.workflow/architect/P43-01_SPEC.md. Spec content commit db40d6d unchanged.
**Commit:** 706417abaaabd8e063536cc0aad096d8806a40b7
amended_by: P43-05S (2027-01-02) — gate P43-05G F3 at 740f036: §1 resume-preflight invariant added, §3 failure-table row for agent/server kill rewritten (truncate the agent part to AckedOffset instead of terminal PART_DIVERGED); acceptance L2/L3 stay PASS-required as written
open: D1 resume needs LocalPath persisted (today it is never stored, so /resume requires the caller to re-send it — api_v1_transfer.go:150-165); D3-D4 auto-resume on agent reconnect is a knob, default off, so on_resume is operator action unless P43-02 enables it; test substrate is gorproxmox secondary container (production OVH/radxa untouched).
```

# P43-01 — TRANSFERS: interruptible, resumable, visible, and the only copy path

Owner 2027-01-01 (GR15) verbatim:

> "we need to test transfers they have to be interuptible and show activity when active by blinking dot on left side
> where probe shows all tabs, transfers need to be resumeable also, and whatever is copied to and from in agetn details
> goes through transfers"

> "anchor m15 can use secondary container on gorproxmox for all testing and then we will do remote container tests at
> later stage"

Spec only; no code. Measured at `0abe7d2`. Four build units: P43-02 (engine), P43-03 (Transfers UI + indicator),
P43-04 (route every agent-detail copy path), P43-05 (reviewer gate).

**What already exists (do not reinvent):**

| piece | location |
|---|---|
| `FileTransfer` record | `internal/server/filetransfer.go:24-40` |
| `TransferManager`, `transfers.json` | `filetransfer.go:46-63`, `:43` (`transferStatePath = "transfers.json"`) |
| create / pause / resume / cancel / verify / delete | `filetransfer.go:69,187,204,223,293,311` |
| upload (server→agent) chunk loop | `filetransfer.go:325-420` (`TypeFileSave`, 3 retries, `Offset` update per chunk `:399-400`) |
| download (agent→server) loop | `filetransfer.go:423-573` |
| raw chunk upload + track | `api_v1_fs_transfer.go:165 handleV1FSRawUpload`, `filetransfer.go:126 TrackRawUpload` |
| HTTP API | `api_v1.go:498-504` (create/list/get/pause/resume/cancel/verify), `:368-369` (fs/upload, fs/download), `:454` (files), `:508` (legacy file-download) |
| handlers | `api_v1_transfer.go:22,85,95,119,133,172,187` |
| UI list | `web/src/pages/Transfers.tsx` (181 lines, polls `api.listTransfers()` every 3 s `:24`) |
| UI client | `web/src/api/client.ts:254-268 createTransfer`, `:411-426 list/get/pause/resume/cancel/verify` |
| nav strip (the left tabs) | `web/src/components/Sidebar.tsx:6-17` (`navItems`, `/transfers` at `:13`), nav render `:37-45` |
| theme tokens | `web/src/index.css:19-55` (`--bg*`, `--border`, `--text-dim:36`, `--accent:37`, `--warning:44`, `--yellow:48`, `--yellow-glow:61`, `--warning-a40:95`, `--red`), status dot `:562-586`, `@keyframes pulse-green:573`, `pulse-red:577`, `spin:581` |
| agent-side copy surface | `internal/protocol/messages.go:18-25` (`fs_list, fs_stat, fs_read, fs_write, fs_move, fs_mkdir, fs_hash`) — **no new agent message type is introduced by this design** |

---

## 1. Transfer model

Extend `FileTransfer` (`filetransfer.go:24-40`) in place — same struct, same file, same `transfers.json`. New fields
marked **+**; existing names kept.

```go
type FileTransfer struct {
    ID                string    `json:"id"`                 // generateTransferID() filetransfer.go:622
    AgentID           string    `json:"agent_id"`           // may be a composed relay id relay/<link>/<name>
    Direction         string    `json:"direction"`          // "upload" = server->agent, "download" = agent->server
    RemotePath        string    `json:"remote_path"`        // final path on the agent
    LocalPath         string    `json:"local_path"`         // + server-side source (upload) or destination (download)
    PartPath          string    `json:"part_path,omitempty"`// agent-side working file, RemotePath+".probe-part"
    TotalSize         int64     `json:"total_size"`
    AckedOffset       int64     `json:"acked_offset"`       // + last chunk the peer CONFIRMED (was Offset)
    ChunkSize         int       `json:"chunk_size"`         // 64 KiB default, 512 KiB cap (filetransfer.go:79-84)
    SHA256            string    `json:"sha256,omitempty"`   // source hash, measured at create
    SHA256Done        string    `json:"sha256_done,omitempty"` // + hash of the assembled result
    State             string    `json:"state"`              // + canonical: queued|active|interrupted|done|failed|cancelled
    Status            string    `json:"status"`             // legacy mirror of State (old vocabulary), read-only
    Reason            string    `json:"reason,omitempty"`   // + interrupted: agent_disconnect|server_restart|operator|paused
    Error             string    `json:"error,omitempty"`
    ErrorCode         string    `json:"error_code,omitempty"` // + SOURCE_CHANGED|SHA_MISMATCH|PART_DIVERGED|AGENT_GONE|...
    SourceSize        int64     `json:"source_size,omitempty"`     // + upload source stat at create
    SourceMtimeUnix   int64     `json:"source_mtime,omitempty"`    // + upload source mtime at create
    IdemKey           string    `json:"idem_key,omitempty"`        // + Idempotency-Key of the create call
    Attempt           int       `json:"attempt"`                   // + resume count
    CreatedAt         time.Time `json:"created_at"`
    StartedAt         time.Time `json:"started_at,omitempty"`      // +
    UpdatedAt         time.Time `json:"updated_at"`
    CompletedAt       time.Time `json:"completed_at,omitempty"`    // +
}
```

**State machine** (canonical `state`; transitions are the only legal ones):

| from | verb | to | side effect |
|---|---|---|---|
| — | `POST /api/v1/agents/{id}/transfer` | `queued` | record written, source hashed |
| `queued` | goroutine starts | `active` | `StartedAt`, `Attempt++` |
| `active` | chunk acked | `active` | `AckedOffset += n`, checkpoint (§2) |
| `active` | `POST /transfers/{id}/interrupt` (alias `/pause`) | `interrupted` (`reason=operator`) | loop checks state per chunk (`filetransfer.go:351-360`) |
| `active` | agent transport lost / agent restart | `interrupted` (`reason=agent_disconnect`) | retry 3× (existing) then interrupted, NOT failed |
| `active` | server restart | `interrupted` (`reason=server_restart`) | set by `load()` for any record found `active` |
| `interrupted` | `POST /transfers/{id}/resume` | `active` | re-stat peer part, verify source (§3) |
| `active`/`queued` | `POST /transfers/{id}/cancel` | `cancelled` | loop exits at next chunk check |
| `active` | last chunk acked + assembled hash matches | `done` | `CompletedAt`, `SHA256Done` |
| `active` | hash mismatch / source changed / agent error | `failed` | `error_code` set |
| `interrupted` | `POST /transfers/{id}/cancel` | `cancelled` | — |
| `failed`/`cancelled`/`done` | `DELETE /api/v1/transfers/{id}` | (row removed) | terminal rows only |

Legacy `Status` mirrors: `queued→pending, active→transferring, interrupted→paused, done→completed`, `failed`, `cancelled` unchanged —
so `filetransfer_test.go:280-470` and `Transfers.tsx:51-57` (stats) keep reading a field that still exists. `Transfers.tsx` moves to `state`.

**Resume-preflight invariant (P43-05S, gate P43-05G F3 at `740f036`):** `AckedOffset` is the durable resume
point. The peer's part file may legitimately run ahead of it by the in-flight chunk(s) whose ack has not been
checkpointed yet (§2.3 checkpoint cadence). Resume starts at `AckedOffset`, **never** at the part size, and the
preflight reconciles the part to `AckedOffset` before the first chunk is sent:

| preflight observation (`fs_stat` part / local stat) | action |
|---|---|
| `part == AckedOffset` | continue from `AckedOffset` |
| `part > AckedOffset` | **truncate the part to `AckedOffset`**, re-`fs_stat` to confirm, continue from `AckedOffset`. The bytes past the ack are re-sent and the final hash is checked on assembly either way. Upload leg: `file_save` gains the additive optional `TruncateTo *int64` (`FSParams`, same style as the P8-05 `ExpectedSize`/`ExpectedSHA256` fields, `messages.go:423-438`); the agent `f.Truncate(n)` before the chunk loop. An agent that predates the field ignores it (JSON) — the re-`fs_stat` catches that, and the server falls back to `file_remove` the part + `AckedOffset = 0` + log `[transfer] %s: part ahead by %d bytes, truncate unsupported — restarting from 0`. Download leg: the part is server-local — `os.Truncate(localPart, AckedOffset)`, no protocol involved. |
| `part < AckedOffset` | `AckedOffset = part` (bytes acknowledged then lost on the peer are re-sent), persist, continue |
| `part` missing/unreadable or not a regular file while `AckedOffset > 0`, or truncate + `file_remove` both fail | **`failed PART_DIVERGED`** — terminal; this is the only case (see §3) |

**Idempotent create:** `POST /api/v1/agents/{id}/transfer` honours `Idempotency-Key: <opaque>` (header) or
`transfer_id` in the body. Server matches on `IdemKey` + `(AgentID, Direction, RemotePath, TotalSize, SHA256)`:
match → `200` with the existing record; new → `201`. Same key, different payload → `409 IDEMPOTENCY_CONFLICT`.

---

## 2. Server + agent API and wire messages; what is durable

### 2.1 HTTP (all under the authenticated `/api/v1` surface)

| method + path | handler | change |
|---|---|---|
| `POST /api/v1/agents/{id}/transfer` | `api_v1_transfer.go:22` | + `Idempotency-Key`; stores `LocalPath` (today it is resolved then **not** saved — `handleV1ResumeTransfer:150-165` has to ask for it again); `upload` source re-stat into `SourceSize/SourceMtimeUnix` |
| `GET /api/v1/transfers` | `api_v1_transfer.go:85` | + query `?state=active|interrupted|…`, `?agent_id=` |
| `GET /api/v1/transfers/{id}` | `api_v1_transfer.go:95` | unchanged (`percent` stays) |
| `POST /api/v1/transfers/{id}/interrupt` | **new**, alias of `pause` `:119` | sets `interrupted(reason=operator)`; returns `{"interrupted": id, "acked_offset": n}` |
| `POST /api/v1/transfers/{id}/resume` | `api_v1_transfer.go:133` | body `{}` accepted — `LocalPath` comes from the record; body `local_path` still honoured if given |
| `POST /api/v1/transfers/{id}/cancel` | `:172` | unchanged |
| `POST /api/v1/transfers/{id}/verify` | `:187` | defaults `verify_path` to the final path for the direction; on mismatch → `failed` `SHA_MISMATCH` |
| `DELETE /api/v1/transfers/{id}` | **new** | terminal rows only; `409` while `active` |
| `GET /api/v1/transfers/activity` | **new** | `{"active":N,"interrupted":M,"failed":F,"updated_at":"…"}` — the indicator's poll, no list scan in the browser |
| `POST /api/v1/agents/{id}/fs/upload` | `api_v1_fs_transfer.go:165` | + `Idempotency-Key`; already registers a record via `TrackRawUpload` |
| `GET /api/v1/agents/{id}/fs/download` | `api_v1_fs_transfer.go:336` | unchanged, **not** an agent-detail copy path (§5 row 6) |

### 2.2 Wire — no new agent message types

Every byte still moves through `protocol.TypeFileSave` (`fs_write`) with `FSParams{Path, Offset, Data, Mode}`
(`filetransfer.go:369-376`) and `fs_read` / `fs_stat` / `fs_hash` / `fs_move` (`messages.go:18-25`).

Change 1 — **write into a part file, move on completion** (server-side only):
`Path = RemotePath + ".probe-part"` for every chunk (`Mode:"create"` on first, `Offset = AckedOffset`), and after the
last ack the server sends `fs_move` part → `RemotePath`. On hash mismatch the part is left in place for inspection.
`PartPath` is stored on the record.

Change 2 — **offset is authoritative, not append**: the agent's `fs_write` at `Offset` is a write at that offset
(partial file check). If the offset is past the agent's part size the agent answers `OFFSET_CONFLICT` with its actual
size; the server sets `AckedOffset = min(reported, AckedOffset)` and re-sends from there (never silently truncates
toward zero without logging).

### 2.3 Durable record

One JSON document: `transfers.json` (path = `NewTransferManager(savePath)` argument, `filetransfer.go:54`,
`transferStatePath:43`). Additions:
- **atomic write**: `saveLocked()` (`filetransfer.go:585`) writes `transfers.json.tmp`, `fsync`, `rename` — today
  `save()` is a plain write and a crash mid-write loses all transfer records.
- **checkpoint cadence**: a state write per chunk (today `UpdateOffset` → `saveLocked()` per 64 KiB chunk,
  `filetransfer.go:399-400`) is throttled to `max(1 MiB, 500 ms)` and forced on every transition (interrupt, resume,
  error, done). `AckedOffset` in memory updates per chunk; the durable file lags by at most one checkpoint.
- **`load()`** (`filetransfer.go:599`): a record loaded with `State=="active"` → `interrupted(reason=server_restart)`;
  `UpdatedAt` unchanged so the UI can date it.
- **agent disconnect**: `forwardToAgent` error → 3 retries (existing `:377-386`) → classify: transport/`AGENT_UNREACHABLE`
  → `interrupted(reason=agent_disconnect)`; anything else → `failed` with the agent's code. **A transfer survives an
  agent disconnect as an interrupted record and an agent reconnect adds nothing until the operator resumes (D5 knob).**

---

## 3. Resume semantics

**Resume point = `AckedOffset`** — the offset of the last chunk the peer confirmed (`UpdateOffset` after a clean
`fs_write`, `filetransfer.go:399-400`).

| failure | what happened | resume behaviour |
|---|---|---|
| **agent restarts mid-transfer** | the relay/agent socket dies; `fs_write` fails | state `interrupted(agent_disconnect)`; on `/resume` the server runs the §1 preflight — `size == AckedOffset` → continue from `AckedOffset`; `size < AckedOffset` → `AckedOffset = size`, continue; **`size > AckedOffset` → truncate the agent part to `AckedOffset` and continue from there (P43-05S; the excess is the uncheckpointed in-flight chunk(s), re-sent and hash-checked on assembly) — NOT terminal**; `PART_DIVERGED` only when the preflight cannot repair the part (§1 last row) |
| **client reconnects** | browser/API session ends | nothing to resume: the goroutine is server-side; the browser re-`GET`s `/transfers` and sees the live `state`. A retried create with the same `Idempotency-Key` returns the same record (§1). |
| **source file changed** | upload source edited, or download source edited on the agent | `upload`: on resume re-stat + re-hash `LocalPath`; `size != SourceSize` or `sha256 != SHA256` → `failed SOURCE_CHANGED`. `download`: `fs_hash(RemotePath)` on the agent vs stored `SHA256` → mismatch → `failed SOURCE_CHANGED`. Never resumes a different file into an old part. |
| **server restart** | goroutine gone | `load()` marks it `interrupted(server_restart)` (§2.3); `/resume` runs the same §1 preflight — including the `part > AckedOffset` truncate (the durable offset is behind the agent part by the last uncheckpointed chunk(s), measured at `740f036`: durable 3145728 vs part 4194304). **This is the row the P43-05G gate failed on (`740f036`); it now resumes → `done`.** |

**`PART_DIVERGED` is terminal only when the preflight cannot repair the part** — exact list: (i) `fs_stat` on the
part returns an error other than "does not exist" while `AckedOffset > 0`; (ii) the part path is not a regular file
(directory, socket, dangling link); (iii) the truncate (or the `file_remove` fallback) reports success but a re-`fs_stat`
still shows `size > AckedOffset`; (iv) the truncate and the remove both error. Everything else the preflight repairs.
An assembly hash mismatch is **`SHA_MISMATCH`**, not `PART_DIVERGED` (§ below).

**Assembly verification (both directions):** last chunk ack → `fs_move part → RemotePath` (upload) / rename the local
part (download) → hash the result and compare to `SHA256` (upload: the source hash; download: the agent's
`fs_hash(RemotePath)` captured at create) → `SHA256Done` stored → equal → `done`; not equal → `failed SHA_MISMATCH`,
the target is left in place and the part is kept.

**Auto-resume is a knob, default off:** `PROBE_TRANSFER_AUTO_RESUME=0|1` (config field `AutoResumeTransfers bool`). Off
= resume is an operator verb (matches "resumeable" as an action). On = on agent reconnect the server resumes
`interrupted(agent_disconnect)` rows, at most `MaxAttempts` (default 3).

---

## 4. UI

### 4.1 Transfers list (`web/src/pages/Transfers.tsx`, extend)

- columns: Direction · Agent · Remote path · **State** · Progress (`acked_offset/total_size`, % bar — existing `:113-126`)
  · Bytes (`formatSize`) · Source SHA256 · Updated · **Actions**.
- per-row actions by state: `active` → **Interrupt** (`POST /interrupt`), **Cancel**; `interrupted` → **Resume**
  (`POST /resume` body `{}`), **Cancel**; `failed` → **Resume** (when `error_code` is retryable: `AGENT_GONE`,
  `PART_DIVERGED` no), **Dismiss** (`DELETE`); `done` → **Verify**, **Dismiss**; `cancelled` → **Dismiss**.
- filter dropdown (`:86-93`) gains `interrupted`, drops nothing (values come from `state`).
- poll: 2 s while any row is `active` or `queued`, 10 s otherwise, paused when `document.hidden`.
- the "Actions" cell reuses `web/src/components/StyledSelect.tsx`-themed buttons (no native `<select>`, P39-03 rule).

### 4.2 The activity indicator — the left tab strip

**Where:** `web/src/components/Sidebar.tsx` — the `<nav className="sidebar-nav">` (`:37-45`, styled `index.css:199`). The dot is the **first
child of the `/transfers` `<NavLink>`** (the `navItems` entry at `:13`), i.e. leftmost inside that row, so it sits in the
same column the probe tabs use and is visible on every page.

```tsx
// Sidebar.tsx, inside navItems.map, before <span className="nav-icon">:
{item.to === '/transfers' && activity.state !== 'idle' &&
  <span className={`nav-activity-dot is-${activity.state}`} aria-label={`transfers ${activity.state}`}
        title={`${activity.active} active, ${activity.failed} failed`} />}
```

**States (exact):**

| state | condition | rendering |
|---|---|---|
| `idle` | `active == 0 && failed == 0` | element not rendered (no placeholder — the row does not shift) |
| `active` (blink) | `active > 0` (queued counts as active) | 6 px circle, `background: var(--activity-dot)` (= `var(--yellow)`), `box-shadow: var(--yellow-glow)` (index.css:61); `animation: transfer-blink 1.2s ease-in-out infinite` |
| `error` | `active == 0 && failed > 0` | 6 px circle, `background: var(--red)`, `animation: pulse-red 1s infinite` (reuse `index.css:577`), no blink-off |

**Token-level styling** (`web/src/index.css`, beside `/* === STATUS DOT === */` at `:562-586`; **no raw literals** — the
P39-03 / P42-02 rule):

```css
:root {
  --activity-dot: var(--yellow);              /* --warning:44 · --yellow:48 */
  --activity-dot-size: 6px;                    /* box-shadow: var(--yellow-glow) — index.css:61 */
}
.nav-activity-dot {
  display: inline-block; width: var(--activity-dot-size); height: var(--activity-dot-size);
  border-radius: 50%; flex-shrink: 0; margin-right: 6px;
  background: var(--activity-dot); box-shadow: var(--yellow-glow);
}
.nav-activity-dot.is-active { animation: transfer-blink 1.2s ease-in-out infinite; }
.nav-activity-dot.is-error  { background: var(--red); animation: pulse-red 1s infinite; }
@keyframes transfer-blink { 0%, 100% { opacity: 1; } 50% { opacity: 0.15; } }
@media (prefers-reduced-motion: reduce) { .nav-activity-dot.is-active, .nav-activity-dot.is-error { animation: none; } }
```

**Where the state comes from:** new `web/src/transfers/activity.tsx` exporting `TransfersActivityProvider` (mounted in
`App.tsx` inside the router) + `useTransfersActivity()`; it polls `GET /api/v1/transfers/activity` every **2 s** (10 s
when `document.hidden`), and maps the answer to `{state:'idle'|'active'|'error', active, failed}`. One poller for the
whole app — the Transfers page reuses the same context and does not start a second timer.

---

## 5. Routing rule — every copy to/from in AGENT DETAILS goes through transfers

**R1 (checkable):** any operator-initiated copy of file bytes **to or from an agent** creates a `FileTransfer`
record and is driven by the transfer manager. Excluded, each by a named decision: (X1) inline text edits within
`fsReadMaxBytes` (`api_v1_fs_transfer.go:35`), (X2) read-only viewer fetches, (X3) binary rollouts (agent update),
(X4) server-local artefact staging / builder downloads (no agent leg).

**Measured inventory at `0abe7d2`** — one line per path:

| # | path in agent detail | file:symbol that performs the copy | verdict |
|---|---|---|---|
| 1 | Files tab → per-file **Download** | `web/src/components/agent/FilesTab.tsx:111 downloadFile` → `api.createTransfer(agentId,'download',remotePath)` (`client.ts:254`) → `POST /api/v1/agents/{id}/transfer` → `filetransfer.go:423 ExecuteDownload` | **through transfers** (already) |
| 2 | Files tab → per-file **Upload** to agent | `FilesTab.tsx:123 uploadFile` → `api.createTransfer(agentId,'upload',…)` → `filetransfer.go:325 ExecuteUpload` | **through transfers**, gap: no file picker — uploads read a file staged by `POST /api/v1/files` (`artifacts.go:396 handleV1FileUpload`); P43-04 adds the picker → `POST /api/v1/files` → `createTransfer('upload')` |
| 3 | Files tab → **viewer read** (click a file, `readFile`) | `FilesTab.tsx:99-107 readFile` → `api.fsRead` → `POST /api/v1/agents/{id}/fs-read` (`api_v1.go:355`, `api_v1_fs_transfer.go:35 fsReadMaxBytes` bound) | **excluded X2** — read, not a copy; byte-bounded |
| 4 | Files tab → **text save** from an editor | `web/src/api/client.ts:128 fsWrite` → `POST /api/v1/agents/{id}/fs-write` (`api_v1.go:357`) | **excluded X1** — an edit of ≤ `fsReadMaxBytes`; P43-04 must keep any `fsWrite` call site bounded by that constant (grep cell) |
| 5 | Files tab / browser raw chunk upload | `POST /api/v1/agents/{id}/fs/upload` → `api_v1_fs_transfer.go:165 handleV1FSRawUpload` → `filetransfer.go:126 TrackRawUpload` | **through transfers** (a record exists) — add `Idempotency-Key`; this is the resumable browser leg |
| 6 | `GET /api/v1/agents/{id}/fs/download` (Range) | `api_v1.go:369` → `api_v1_fs_transfer.go:336 handleV1FSDownload` | **excluded from the UI** — the Files tab must not call it for a copy (its download button is #1). Checked by: no `fs/download` in `web/src` |
| 7 | Screen tab screenshots (live capture) | `web/src/components/agent/ScreenTab.tsx` → `POST /api/v1/agents/{id}/capture` / `stream-start` (`api_v1_transfer.go:278`) | **excluded X2-analogue** — frames are a live stream, not a stored copy; if P43-04 adds "save frame to agent" it must create a transfer |
| 8 | Agent update / binary deploy | `internal/agent/agent_update.go:166` (self-verifying transfer inside the update channel) | **excluded X3** — rollout semantics, own verification; the Transfers page must not list it |
| 9 | Builder → artefact **upload** to the server | `web/src/pages/Builder.tsx` → `POST /api/v1/files` → `artifacts.go:396 handleV1FileUpload` | **excluded X4** — server-local staging, no agent leg |
| 10 | Builder → artefact **download** | `web/src/api/client.ts:279 downloadBuild` → `GET /api/v1/builds/{id}/download` | **excluded X4** |
| 11 | legacy server-side fetch | `POST /api/v1/agents/{id}/file-download` (`api_v1.go:508`, `api_v1_transfer.go:248`) | **deprecated, no UI caller** — grep cell: no `file-download` in `web/src`; kept for old clients |
| 12 | Transfers page own actions (interrupt/resume/cancel/verify/dismiss) | `Transfers.tsx` → `client.ts:411-426` | **through transfers** (the record itself) |

**P43-04 must leave the UI with exactly one strategy:** the per-file buttons in `FilesTab.tsx:181-182` keep calling
`createTransfer`, and every new copy affordance in agent details calls the same two functions.

---

## 6. Acceptance table

Row ids `A1..A12`; `G1..G3` are grep cells; `W1..W3` web cells; `L1..L3` live cells on the substrate (§7).

| row | claim | machine-checkable evidence |
|---|---|---|
| A1 | `FileTransfer` carries the §1 fields; legacy `status` mirrors `state` | `go test ./internal/server -run 'TestP43_01_ModelFields' -count=1` ok; `grep -n 'AckedOffset\|IdemKey\|ErrorCode\|SHA256Done' internal/server/filetransfer.go` ≥ 4 hits |
| A2 | state machine: only the §1 transitions are legal; illegal → error | `TestP43_02_StateMachine` ok (each transition row + 4 illegal) |
| A3 | interrupt while `active` stops the loop at the next chunk and persists `AckedOffset` | `TestP43_02_InterruptMidTransfer` ok (fake forwardFn, assert ≤1 chunk after interrupt, record reloads `interrupted`) |
| A4 | resume continues from `AckedOffset`, not 0 | `TestP43_02_ResumeFromAcked` ok (assert first `fs_write` Offset == acked) |
| A5 | agent restart: transport error → `interrupted(agent_disconnect)`, not `failed` | `TestP43_02_AgentDisconnectIsInterrupted` ok |
| A6 | server restart: `load()` turns `active` → `interrupted(server_restart)` | `TestP43_02_ServerRestartMarksInterrupted` ok |
| A7 | source changed → `failed SOURCE_CHANGED` (both directions) | `TestP43_02_SourceChangedUpload` + `TestP43_02_SourceChangedDownload` ok |
| A8 | assembly: `fs_move` part→final then hash compare; mismatch → `failed SHA_MISMATCH` | `TestP43_02_AssembleVerify` ok (both directions) |
| A9 | idempotent create: same key → 200 + same id; different payload → 409 | `TestV1_P43_CreateIdempotent` ok |
| A10 | `GET /api/v1/transfers/activity` returns the three counts; no list scan | `TestV1_P43_Activity` ok |
| A11 | `POST /transfers/{id}/resume` works with an empty body (LocalPath from the record) | `TestV1_P43_ResumeNoBody` ok |
| A12 | durable write is atomic (tmp+rename) and throttled | `TestP43_02_CheckpointCadence` ok (≤ N writes for M chunks) |
| G1 | indicator element exists only for `/transfers`, first child of the NavLink | `grep -n 'nav-activity-dot' web/src/components/Sidebar.tsx` ≥ 1 |
| G2 | no raw colour literals in the indicator CSS | `grep -nE '#[0-9a-fA-F]{3,8}\\b' web/src/index.css` shows no new hit in the dot block; test `web/src/components/Sidebar.activity.test.tsx` asserts class names only |
| G3 | no agent-detail path bypasses transfers | `grep -rn 'fs/download\\|file-download' web/src --include=*.ts --include=*.tsx` → 0; `grep -rn 'fsWrite(' web/src --include=*.tsx` only the bounded editor |
| W1 | Sidebar dot: idle→absent, active→`is-active`, error→`is-error` | `web/src/components/Sidebar.activity.test.tsx` (3 cases) ok; `npx vitest run` suite count reported |
| W2 | Transfers list shows state/progress/bytes and the per-state action set | `web/src/pages/Transfers.actions.test.tsx` ok (5 states) |
| W3 | one poller for the app, 2 s active / 10 s hidden | `web/src/transfers/activity.test.tsx` ok (fake timers, assert single `fetch` per tick) |
| L1 | interrupt + resume on a live agent (substrate) | curl: create → wait 2 s → `/interrupt` → `GET` shows `interrupted` + `acked_offset>0` → `/resume` → `done`, `sha256_done == sha256`; log quoted |
| L2 | kill the agent container mid-transfer → `interrupted(agent_disconnect)`; restart, resume → `done` | same as L1 with `docker restart probe-p43-agent` between steps; `GET /transfers/activity` `active:0 interrupted:1` |
| L3 | kill the SERVER mid-transfer → after restart `interrupted(server_restart)`, resume → `done` | `docker restart probe-p43-server`; `GET /transfers/{id}` shows reason; resume completes. **L2 and L3 stay PASS-required as written (P43-05S)** — no relaxation: the resume must reach `done` after the §1 preflight truncates the part to `AckedOffset` |
| S1 | indicator proof | screenshot of the sidebar with an active transfer (`p4305_sidebar_blink.png`), one row per state |

---

## 7. Build-unit note — substrate, TLS, deploy

**Server is TLS-only since P42-04** (`P42-04_CUTOVER.md`: OVH peer/agent links are `wss://139.99.209.235:443/ws`;
radxa runs `-e PROBE_TLS_SKIP_VERIFY=true -e SSL_CERT_FILE=/data/ca/ovh-ca.pem`). Nothing in P43 adds a plaintext
listener. All test HTTP is `https://…` with `--cacert` (or `-k` **only** inside the isolated test network).

**Substrate — secondary container on gorproxmox, OVH/radxa production untouched:**

```
probe-p43-server   # probe server, TLS cert+key from the container's own CA dir, --cert-file/--key-file,
                   #   listen 0.0.0.0:17701 (never 7701), data dir /p43data (transfers.json lives here)
probe-p43-agent    # probe-client --server wss://probe-p43-server:17701/ws --name p43-agent
certs             # openssl req -x509 -newkey rsa:2048 -nodes -subj "/CN=probe-p43-server"
                  #   -addext "subjectAltName=DNS:probe-p43-server,IP:127.0.0.1"  → server.pem/key.pem; the CA is
                  #   the same self-signed cert (SSL_CERT_FILE=/certs/server.pem on the agent)
```

- one docker network `probe-p43`; `docker run --rm --name probe-p43-agent --network probe-p43 …` (ephemeral, `--rm`).
- unit tests that need no docker: `GOROOT=/opt/data/sdk/go1.25.0-stock GOPATH=/opt/data/gopath GOFLAGS=-mod=vendor go
  test ./internal/server -run 'TestP43_|TestV1_P43_' -count=1` (rows A1-A12).
- the substrate's port **17701** and container prefix **probe-p43-** are reserved: assert in the live cells that
  `docker ps --format '{{.Names}}' | grep probe-p43` never includes anything bound on 7701/443.
- teardown: `docker rm -f probe-p43-agent probe-p43-server; docker network rm probe-p43` — no file on OVH or radxa is
  touched; the live cells quote `docker inspect` of the container to show the scratch data dir.
- **P43-03 (UI)** needs the server only (`Transfers.tsx` + Sidebar) and proves W1-W3 in vitest; S1 is a screenshot of the
  built UI served by `probe-p43-server`.
- **P43-04 (routing)** is code-only against `FilesTab.tsx` / `client.ts` + the G3 greps; no substrate needed beyond A3/A4.
- **P43-05 (reviewer gate)** cites A1-A12, G1-G3, W1-W3, L1-L3, S1 and re-runs G3 + `npx vitest run` + the Go cells.

---

## 8. Decisions the gate can check

- **D-1** legacy `status` stays as a read-only mirror; `state` is canonical. (test A1/A2)
- **D-2** part file `<RemotePath>.probe-part` + `fs_move` on completion; no new agent message type. (A8)
- **D-3** an agent disconnect is `interrupted`, never `failed`. (A5)
- **D-4** auto-resume is a knob, default off. (knob named, no test)
- **D-5** exclusions X1-X4 are the only ones; each has an inventory row (§5). (G3)
- **D-6** the indicator lives in the sidebar nav row for `/transfers`, tokens only. (G1/G2/W1)
- **D-7** all testing on the gorproxmox secondary container, reserved port 17701, prefix `probe-p43-`. (§7)
- **D-8** (P43-05S, gate P43-05G F3) the part may run ahead of the durable `AckedOffset`; resume truncates the part to
  `AckedOffset` and continues (`FSParams.TruncateTo` additive, `file_remove`+restart-from-0 fallback for old agents);
  `PART_DIVERGED` is terminal only in the four §3 cases. (§1 preflight, §3)

P43-01 — design only · reviewed_by reviewer · gate P43-05 pending
