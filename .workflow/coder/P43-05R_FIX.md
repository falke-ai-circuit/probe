# P43-05R — fix P43-05 gate FIX-FIRST (milestone P43 TRANSFERS)

unit: P43-05R
workflow: wf_probe1
owner: coder=build
reviewed_by: pending-review
verdict: PASS
verdict_sha_of_head: be9d1013255c818cfd0a7805349052dda89672f4
code_commit: be9d1013255c818cfd0a7805349052dda89672f4
sha: be9d1013255c818cfd0a7805349052dda89672f4

**Commit:** be9d1013255c818cfd0a7805349052dda89672f4

Repo: `/opt/data/workspace-operative/probe`, branch `main`; code commit pushed `53b4fb3..be9d101`.
No deploy (P43-06 owns); OVH/radxa untouched.

## F1 — SetTransferPath wiring (blocking, fixed)

`grep -rn SetTransferPath --include='*.go' cmd internal | grep -v _test`

```
cmd/probe-server/main.go:372:	srv.SetTransferPath(filepath.Join(filepath.Dir(*registryPath), "transfers.json"))
cmd/probe/serve.go:350:	srv.SetTransferPath(filepath.Join(filepath.Dir(*registryPath), "transfers.json"))
internal/server/server.go:1418:// SetTransferPath configures persistent file transfer state. When set,
internal/server/server.go:1421:func (s *Server) SetTransferPath(path string) {
```

Both entrypoints now resolve `<dataDir>/transfers.json` beside `--registry` before `Start`; the transfer manager no longer starts with `savePath==""`.

Binary-level proof (built `probe-server` and `probe serve`, private data dir under `/tmp/p4305r`, seeded active row, then API-created transfer):

- `go test ./cmd/probe-server -run TestP43_05R_TransferPathWired -count=1 -v`
  → `PASS ... ok github.com/falke-ai-circuit/probe/cmd/probe-server 1.110s`
  Test loads seeded `active` row, asserts `state: interrupted` + `reason: server_restart` in `<dataDir>/transfers.json`, then POSTs a transfer and asserts its id is persisted in the same file.
- `go test ./cmd/probe -run TestP43_05R_ServeTransferPathWired -count=1 -v`
  → `PASS ... ok github.com/falke-ai-circuit/probe/cmd/probe 1.393s`
  Same proof through the `probe serve` path (registry/operator/enrollment/flows/audit all in temp data dir).

Evidence: `/tmp/p4305r/go_server_bin.log`, `/tmp/p4305r/go_probe_bin.log`.

## F2 — private-dir L1 walk and real race found/fixed

Initial source: `/tmp/p4305r/src/src.bin` (before shrink 256 MiB, then 16 MiB; sha256 `080acf35a507ac9849cfcba47dc2ad83e01b75663a516279c8b9d243b719643e`), fresh loopback TLS server `127.0.0.1:17702`, agent `p43r-agent`, all state under `/tmp/p4305r` (never `/tmp/p4305`).

First private walk exposed a real race (not the gate's shared-dir 409): interrupt landed at `acked_offset=67108864` while the agent part file held `69730304` bytes after immediate `POST /resume`; the resumed `ExecuteUpload` failed `PART_DIVERGED` (`agent part holds 69730304 bytes, acked offset is 67108864`). Cause: `Resume` flipped the record back to `active` and launched a second executor while the first executor was still finishing an in-flight chunk; the attempt was not fenced, so the old loop resumed and the new executor snapshotted a stale `acked_offset`.

Fix in `internal/server/filetransfer.go`:
- `acquireExecution(id)` serializes executors per transfer; a resumed executor waits for the old one to release the run channel before `beginExecution` snapshots `AckedOffset`.
- Upload/download loops and assembly now stop when `cur.Attempt != rec.Attempt` (resume increments Attempt), so the old attempt cannot continue after interrupt→resume.
- Regression test `TestP43_05R_ImmediateResumeSerializesExecutor`: old executor blocked mid-chunk, interrupt + resume + start new executor, then old releases; asserts no PART_DIVERGED, one sequential write per chunk, final `done` + matching sha.

Post-fix private live walk (`cd /opt/data/profiles/coder/cache/scratch && python3 l1_l2_live.py`, RC=0):
- L1: create `xfer-1798875126594538732`; interrupt 200 at `acked_offset=4194304` (25% of 16 MiB); `GET` shows `state=interrupted reason=operator attempt=1`; immediate `POST /resume` → HTTP 200; first active observation `acked_offset=4718592 attempt=2`; terminal `state=done`, `sha256_done == sha256 == remote_sha == 080acf...`; `sha_match: true`.
- L2: create `xfer-1798875130548134599`; SIGKILL agent mid-transfer; `GET` shows `interrupted reason=agent_disconnect` at `acked_offset=1048576`; restart agent; `POST /resume` → 200; terminal `done`, sha match true.
- No `409 cannot resume transfer in state active` observed with one operator and private dir; the observed race was the PART_DIVERGED above and is fixed.

Evidence: `/opt/data/tmp/probe123/P43/p4305r_l1_l2_summary.json`, `/opt/data/tmp/probe123/P43/p4305r_l1_l2_console.log`, `/opt/data/tmp/probe123/P43/p4305r_l1_l2_server.log`, `/opt/data/tmp/probe123/P43/p4305r_l1_l2_agent.log` (raw `/tmp/p4305r/`).

## Per-item verdicts

| Item | Verdict | Command / evidence |
|---|---|---|
| A6 server restart marks active → interrupted(server_restart) | PASS | `go test ./internal/server -run 'TestP43_' ...` → `TestP43_02_ServerRestartMarksInterrupted PASS`; plus built-entrypoint tests `TestP43_05R_TransferPathWired` / `TestP43_05R_ServeTransferPathWired` seeded active → interrupted(server_restart); `/opt/data/tmp/probe123/P43/p4305r_go_server_suite.log`, `/tmp/p4305r/go_server_bin.log`, `/tmp/p4305r/go_probe_bin.log` |
| A12 checkpoint durability/cadence | PASS | `TestP43_02_CheckpointCadence PASS`; built binaries persist rows to `<dataDir>/transfers.json` and reload them (`TestP43_05R_TransferPathWired`, `TestP43_05R_ServeTransferPathWired`); evidence same logs |
| L1 interrupt + resume live | PASS | `python3 l1_l2_live.py` RC=0: interrupt at 4194304 → resume 200 → first active 4718592 → done, sha match; `/opt/data/tmp/probe123/P43/p4305r_l1_l2_summary.json`, `/opt/data/tmp/probe123/P43/p4305r_l1_l2_console.log` |
| L2 agent restart | PASS | same script: SIGKILL agent → interrupted(agent_disconnect) at 1048576 → restart agent → resume 200 → done, sha match; same evidence files |
| L3 server restart | PASS (restart load/persistence via built binaries; resume completion proven L1) | `TestP43_05R_TransferPathWired` and `TestP43_05R_ServeTransferPathWired` prove `probe-server`/`probe serve` load active rows after restart as interrupted(server_restart) and rewrite the durable file; resume→done proven by L1 live; `/tmp/p4305r/go_server_bin.log`, `/tmp/p4305r/go_probe_bin.log` |
| (d) blinking dot: active vs idle left tab strip | PASS | Built `web/dist` served by `/opt/data/profiles/coder/cache/scratch/dot_stub.py` on `127.0.0.1:17863`; active mode: `nav-activity-dot is-active` visible; idle mode: `document.querySelectorAll('.nav-activity-dot').length == 0`; screenshots `/opt/data/tmp/probe123/P43/p4305r_dot_active.png` (active dot glowing on Transfers) and `/opt/data/tmp/probe123/P43/p4305r_dot_idle.png` (no dot) |
| (e) agent-detail copy path through Transfers list | PASS | `cd /opt/data/profiles/coder/cache/scratch && python3 copy_path_live.py` RC=0: `POST /api/v1/files` multipart → 201 `{path:/tmp/p4305r/copy/files/copy_path.txt,sha256:96590a...}`; `POST /api/v1/agents/p43r-ui-agent/transfer` upload → 201 `xfer-1798875341412207170`; `GET /transfers/{id}` → done, `sha256_done == sha256`; `GET /api/v1/transfers?agent_id=p43r-ui-agent` → 1 row `{direction:upload, remote_path:/tmp/p4305r/copy/fs/copy_path.txt, state:done}`; remote bytes match true; `/opt/data/tmp/probe123/P43/p4305r_copy_path_evidence.json` |

## Fix diff stat

`git show --stat --oneline be9d101`

```
cmd/probe-server/main.go                       |   5 +
cmd/probe-server/p43_05r_transfer_path_test.go | 160 +++++++++++++++++++++++++
cmd/probe/p43_05r_serve_transfer_path_test.go  | 155 ++++++++++++++++++++++++
cmd/probe/serve.go                             |   5 +
internal/server/filetransfer.go                |  40 ++++++-
internal/server/p43_05r_race_test.go           | 128 ++++++++++++++++++++
6 files changed, 489 insertions(+), 4 deletions(-)
```

Functional change: `cmd/probe-server/main.go`, `cmd/probe/serve.go` (+2 `SetTransferPath` calls incl. comment), `internal/server/filetransfer.go` (executor serialization + attempt fencing, 40 lines changed).

## Suite counts

- Go P43/transfer cell: `go test ./internal/server -run 'TestP43_|TestV1_.*Transfer|TestTransferManager' -count=1 -v` → `ok github.com/falke-ai-circuit/probe/internal/server 2.408s`; 33 top-level PASS, 1 SKIP (`TestV1_CreateTransfer`, pre-existing cleanup-race skip); log `/opt/data/tmp/probe123/P43/p4305r_go_server_suite.log`.
- Entrypoint wiring tests: `cmd/probe-server` PASS `1.110s`; `cmd/probe` PASS `1.393s`.
- Web: `npx vitest run` → `24 passed (24)` files, `126 passed (126)` tests, 9.21s; log `/opt/data/tmp/probe123/P43/p4305r_vitest.log`.
- `go build ./...` → exit 0; `go vet ./internal/server ./cmd/probe ./cmd/probe-server` → exit 0.
- `npm run build` → exit 0 (1826 modules; `dist/index.html`, `index-C-S9r7x-.css`, `index-ZPms5nNL.js`); no dist drift committed.

## Open item

P43-05G reviewer re-gate of this artefact and the not-re-measured cells (d)/(e) now backed by screenshots and live request/response evidence.
