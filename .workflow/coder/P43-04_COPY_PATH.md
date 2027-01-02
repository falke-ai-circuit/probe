# P43-04 — every copy to/from in agent details goes through transfers

unit: P43-04
workflow: wf_probe1
owner: coder=build
reviewed_by: pending-review
verdict: PASS
verdict_sha_of_head: a517197a9f7471338c8ef0f5ff6de91ec6bd042f
sha: c63151fbfbe5c6b15ffdee8ac4cf5984bebc6c50

**Commit:** a517197a9f7471338c8ef0f5ff6de91ec6bd042f
code_commit: c63151fbfbe5c6b15ffdee8ac4cf5984bebc6c50

rebind2: head binding advanced to the sync-record commit a517197a9f7471338c8ef0f5ff6de91ec6bd042f; code_commit c63151f unchanged; only verdict_sha_of_head/Commit lines changed.
record sync: repo copy re-synced to /opt/data/tmp/probe123/P43/P43-04_COPY_PATH.md after the rebound head binding; the record commit that first shipped this file is 8d09feb (code_commit c63151f); later sync commits carry the same body.
rebind: parent (orch lane) rebound the head binding to the record commit 8d09feb089346d2a31e798567a490a169586ee23 (P43-04: record P43-04_COPY_PATH.md, .workflow/coder/P43-04_COPY_PATH.md); code_commit c63151f unchanged; the artefact on disk was byte-identical to `git show 8d09feb:.workflow/coder/P43-04_COPY_PATH.md` before this edit; only verdict_sha_of_head/Commit and this note changed.

Repo: `/opt/data/workspace-operative/probe`, branch `main`, pushed
`52d6fc7..c63151f` (code), `c63151f..8d09feb` (record). Started at `52d6fc7` (P43-03R record). Deployed build
stays `b8849b0`; no deploy in this unit (P43-06).

## Re-measure vs `0abe7d2` (the §5 inventory baseline)

Current tree re-grepped after P43-02 (`a2e9a24`), P43-03 (`0babd95`/`10c8aea`),
P43-03R (`4e61773`/`52d6fc7`) and P43-04 working changes.

- **Row 5 moved:** `TrackRawUpload` moved `filetransfer.go:126` → `:331`
  (P43-02 engine rewrite); the raw-upload handler moved `api_v1_fs_transfer.go:165`
  → `:166` (P43-04 comment); header `Idempotency-Key` is already read at
  `api_v1_fs_transfer.go:243`; **P43-04 adds key-first dedupe at
  `filetransfer.go:338-365`** (same key → same record; later offset advances).
- **Rows 1/2 server pointers moved:** `ExecuteDownload` `filetransfer.go:423`
  → `:986`; `ExecuteUpload` `:325` → `:788` (P43-02). `FilesTab.tsx` itself was
  **unchanged** `0abe7d2..52d6fc7` (`git diff --stat` empty); P43-04 moved its
  lines (`downloadFile` 111 → 114; upload helper replaced at 127-145; buttons
  196-197; toolbar/filter 211-213). `client.ts createTransfer` `:254` → `:260`
  (P43-03 additions); new `uploadArtifact` `:269`.
- **Row 12 moved:** P43-03 rebuilt `Transfers.tsx` (actions now 85-90 and
  buttons 192-217) and client transfer actions now `client.ts:439-455`; the
  UI list landed in `0babd95`/`10c8aea` and was not redesigned here.
- **Rows 3/4/6/7/8/9/10/11 re-grepped:** `fsReadMaxBytes` still
  `api_v1_fs_transfer.go:35` with the `server_api.go:535` check; `fsWrite`
  definition `client.ts:131` with **0 call sites**; `GET fs/download`
  `api_v1.go:369` / handler `api_v1_fs_transfer.go:337` with 0 `web/src` callers;
  Screen capture route `api_v1.go:385-386` and stream-start
  `api_v1_transfer.go:368`/`api_v1.go:514`; agent update unchanged
  (`internal/agent/agent_update.go:164-186`); Builder download
  `client.ts:295` / `Builder.tsx:132,435,473`; legacy `file-download`
  `api_v1.go:511` / handler `api_v1_transfer.go:338` with 0 `web/src` callers.
  Row 9's `POST /api/v1/files` route is still `api_v1.go:454` /
  `artifacts.go:414` (server-local staging, X4); current `web/src` has no
  Builder upload caller (only the new FilesTab client method added here).

## Copy-path table (current tree)

| # | path (tab → affordance, file:line) | route | proof | verdict |
|---|---|---|---|---|
| 1 | Files → per-file **Download** `FilesTab.tsx:196` → `downloadFile :114` → `api.createTransfer :119` (`client.ts:260`) | `createTransfer(agentId,'download',remotePath)` → `POST /api/v1/agents/{id}/transfer` → `ExecuteDownload` | `FilesTab.copy.test.tsx` "per-file download button…" asserts `createTransfer('agent-1','download','/work/remote.txt')`; `Transfers.actions.test.tsx` routed-row test renders download row with path/direction | PASS |
| 2 | Files → per-file **Upload replacement** `FilesTab.tsx:197` → `openUploadPicker :127` → `onPickUpload :133` → `api.uploadArtifact :140` → `api.createTransfer :143` | `POST /api/v1/files` (staged under target entry name) → `createTransfer(agentId,'upload',remotePath,staged.path)` | `FilesTab.copy.test.tsx` replacement test asserts `uploadArtifact(file,'remote.txt')` then `createTransfer('agent-1','upload','/work/remote.txt','/data/files/remote.txt')`; `client.test.ts` asserts POST `/api/v1/files` multipart; Transfers routed-row test | PASS |
| 13 | Files → **toolbar Upload picker** (new affordance; hidden input `FilesTab.tsx:211`, button `:213`) → same `onPickUpload :133` | `POST /api/v1/files` (browser File) → `createTransfer(agentId,'upload', joinPath(activeDir, staged.name), staged.path)` | `FilesTab.copy.test.tsx` picker test asserts `uploadArtifact(file)` then `createTransfer('agent-1','upload','/work/picked.txt','/data/files/picked.txt')`; Transfers routed-row test | PASS (new row) |
| 3 | Files → **viewer read** (click file) `FilesTab.tsx:99` → `readFile :102` → `api.fsRead :106` | `POST /api/v1/agents/{id}/fs-read` | excluded X2 (read-only viewer, no copy); bound `fsReadMaxBytes` `api_v1_fs_transfer.go:35`, check `server_api.go:535` (`if maxBytes := fsReadMaxBytes(); maxBytes > 0`) | PASS excluded |
| 4 | Files → **text save from editor** — no call site in current tree; definition only `client.ts:131 fsWrite` | `POST /api/v1/agents/{id}/fs-write` (unused from UI) | excluded X1 (inline edits within `fsReadMaxBytes`); grep cell `fsWrite(` in `web/src` = 0; cap constant/check as row 3 | PASS excluded |
| 5 | Files/browser → **raw chunk upload** `POST /api/v1/agents/{id}/fs/upload` (`api_v1.go:368`) → `handleV1FSRawUpload` `api_v1_fs_transfer.go:166` → `TrackRawUpload` `filetransfer.go:331` | Idempotency-Key at `api_v1_fs_transfer.go:243`; key-first dedupe `filetransfer.go:338-365`; one `FileTransfer` row per key | `go test ./internal/server -run TestP43_04_RawUploadIdempotencyKey` PASS: two chunks same key → same `upload_id`, `List()` len 1, direction `upload`, remote `/remote/raw.bin`, acked_offset 6 | PASS |
| 6 | `GET /api/v1/agents/{id}/fs/download` (`api_v1.go:369`, handler `api_v1_fs_transfer.go:337`) | excluded from UI; grep cell `fs/download` in `web/src` = 0 | grep command below (exit 1, no output) | PASS excluded |
| 7 | Screen → screenshots/stream `ScreenTab.tsx:47` capture, `:75` stream-start, buttons `:216-217` | `POST /capture` (`api_v1.go:385-386`) / `POST /stream-start` (`api_v1.go:514`, handler `api_v1_transfer.go:368`) | excluded X2-analogue — live frames, not stored copy; no "save frame to agent" affordance added | PASS excluded |
| 8 | Agent update / binary deploy `internal/agent/agent_update.go:164-186` | update channel pre-staged binary, own SHA256 verify | excluded X3 — rollout semantics, not Transfers | PASS excluded |
| 9 | Builder → artefact upload to server `POST /api/v1/files` (`api_v1.go:454`, `artifacts.go:414`) | server-local staged file; no agent leg | excluded X4; no Builder upload UI caller in current `web/src` (new FilesTab uploadArtifact is the only `/files` caller) | PASS excluded |
| 10 | Builder → artefact download `Builder.tsx:132,435,473` → `api.downloadBuild` (`client.ts:295`) | `GET /api/v1/builds/{id}/download` | excluded X4 — server-local build artefact, no agent leg | PASS excluded |
| 11 | Legacy server-side fetch `POST /api/v1/agents/{id}/file-download` (`api_v1.go:511`, handler `api_v1_transfer.go:338`) | deprecated route; no UI caller | grep cell `file-download` in `web/src` = 0 | PASS excluded |
| 12 | Transfers page own actions `Transfers.tsx:85-90,192-217` → `client.ts:439-455` | record itself (interrupt/resume/cancel/verify/dismiss) | through transfers (P43-03/P43-03R tests; `Transfers.actions.test.tsx` 4 tests) | PASS |

### Other agent-detail tabs walked (no byte-copy affordance)

`web/src/components/agent/{DebugTab,MITMTab,ModesTab,ProcessesTab,SurveyTab,TunnelsTab,TerminalTab}.tsx`
— grepped for `clipboard|copy|download|upload|save|export|fsWrite|createTransfer|type="file"`:
no file-byte copy affordance (Debug's `WRITECOPY` is a memory-protection label; the
rest are read-only views or process/mode/tunnel controls). No unclassified row.

## Grep cells (acceptance 3)

```
$ grep -rn 'fs/download' web/src --include='*.ts' --include='*.tsx'
(no output; exit 1)
$ grep -rn 'file-download' web/src --include='*.ts' --include='*.tsx'
(no output; exit 1)
$ grep -rn 'fsWrite(' web/src --include='*.ts' --include='*.tsx'
(no output; exit 1)   # 0 call sites
$ grep -rn 'fsWrite' web/src --include='*.ts' --include='*.tsx'
web/src/api/client.ts:131:  fsWrite: (id: string, path: string, content: string) =>
$ grep -n 'func fsReadMaxBytes\|if maxBytes := fsReadMaxBytes' \
    internal/server/api_v1_fs_transfer.go internal/server/server_api.go
internal/server/api_v1_fs_transfer.go:35:func fsReadMaxBytes() int64 {
internal/server/server_api.go:535:	if maxBytes := fsReadMaxBytes(); maxBytes > 0 {
```

No `fsWrite` call site exists; any future editor save must stay bounded by
`fsReadMaxBytes` (server-side cap check at `server_api.go:535`; `fsRead` request
window is capped at `api_v1_fs_transfer.go:361`).

## Suite counts and builds

- Go: `go test ./internal/server -run 'TestP43|TestV1_.*Transfer|TestTransferManager|TestP43_04' -count=1 -v`
  → all listed P43/transfer cells PASS, including `TestP43_04_RawUploadIdempotencyKey`,
  `TestP43_03R_RetryResume` (2 subtests), `TestP43_02_*`; package
  `ok github.com/falke-ai-circuit/probe/internal/server 2.278s`.
  (`TestV1_CreateTransfer` is a pre-existing SKIP: background goroutine race.)
- Web: `npx vitest run` → **24 files / 126 tests passed** (was 23 files / 121
  tests after P43-03R; +5: `FilesTab.copy.test.tsx` 3, `client.test.ts` +1,
  `Transfers.actions.test.tsx` +1). Targeted `FilesTab.copy.test.tsx` 3/3.
- `npm run build` → `tsc && vite build` exit 0; `dist/assets/index-ZPms5nNL.js`
  (383.45 kB), `index-C-S9r7x-.css`; `go build ./...` → `BUILD=0`;
  `go vet ./internal/server ./cmd/probe` → `VET=0`.

## Committed files (code commit `c63151fbfbe5c6b15ffdee8ac4cf5984bebc6c50`)

- `internal/server/filetransfer.go` — `TrackRawUpload` Idempotency-Key lookup/dedupe.
- `internal/server/api_v1_fs_transfer.go` — raw upload idempotency comment.
- `internal/server/p43_04_raw_upload_test.go` — new Go idempotent raw-upload test.
- `web/src/api/client.ts` — FormData Content-Type handling + `uploadArtifact` (`POST /files`).
- `web/src/api/client.test.ts` — multipart `/api/v1/files` client cell.
- `web/src/components/agent/FilesTab.tsx` — toolbar picker + per-file replacement picker.
- `web/src/components/agent/FilesTab.copy.test.tsx` — picker/upload/download routing cells.
- `web/src/pages/Transfers.actions.test.tsx` — routed-row list proof.
- `web/dist/index.html`, `web/dist/assets/index-ZPms5nNL.js` (old `index-B1aJD7XA.js` removed).

## Open items

None for P43-04. Deploy is out of scope (P43-06; deployed build remains `b8849b0`).
