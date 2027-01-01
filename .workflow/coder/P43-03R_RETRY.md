# P43-03R — retryable failed transfers resume; Retry only on transient code

unit: P43-03R
workflow: wf_probe1
owner: coder=build
reviewed_by: pending-review
verdict: PASS
verdict_sha_of_head: 4e61773be180600e03430cdd345368ab9ffed2a1
sha: 4e61773be180600e03430cdd345368ab9ffed2a1

**Commit:** 4e61773be180600e03430cdd345368ab9ffed2a1
code_commit: 4e61773be180600e03430cdd345368ab9ffed2a1

Repo: `/opt/data/workspace-operative/probe`, branch `main`, pushed
`10c8aea..4e61773`. Record commit for `.workflow/coder/P43-03R_RETRY.md`
is the next commit on main and is reported in the close line.

## §1 state-machine delta (against P43-01 §1; spec file not edited)

One transition is added to the P43-01 §1 table:

| from | verb | to | side effect |
|---|---|---|---|
| `failed` with `error_code=AGENT_GONE` (retryable) | `POST /api/v1/transfers/{id}/resume` | `active` | `Attempt++`, clears `error`/`error_code`/`reason`; same §3 execution checks run in the worker (re-stat peer part, verify source) |

No new state value. `failed` with `PART_DIVERGED` / `SHA_MISMATCH` / `SOURCE_CHANGED`
remains terminal and `/resume` returns `409` with the standard `{ok:false,error:{code,message}}`
envelope (`INVALID_PARAMS`). `queued` / `active` / `done` / `cancelled` stay
non-resumable (`409`, `404` for an unknown id).

## Delivered

- `internal/server/filetransfer.go` — `TransferErrAgentGone = "AGENT_GONE"`,
  `isRetryableTransferError(code)` (AGENT_GONE only), `Resume` accepts
  `interrupted` or retryable `failed`; retry clears the error fields and
  advances `Attempt` via the existing path.
- `internal/server/api_v1_transfer.go` — `/resume` invalid-state errors now
  return HTTP `409 INVALID_PARAMS` (same envelope) instead of `400`.
- `internal/server/p43_03r_retry_test.go` — engine/API cell for retryable and
  non-retryable failed rows.
- `web/src/pages/Transfers.actions.test.tsx` — added the negative render case
  for `PART_DIVERGED`; production Transfers UI unchanged (Retry already gated
  by `retryableFailed`).

## Acceptance table

| check | command / test | verdict | quoted output |
|---|---|---|---|
| Engine: failed+AGENT_GONE → 200, active, Attempt++ | `go test ./internal/server -run 'TestP43\|TestV1_.*Transfer\|TestTransferManager' -count=1 -v` | PASS | `--- PASS: TestP43_03R_RetryResume/AGENT_GONE_resumes`; asserts `state=active`, `attempt=before+1`, error/code cleared |
| Engine: failed non-retryable → 409, still failed | same command | PASS | `--- PASS: TestP43_03R_RetryResume/non-retryable_failed_codes_stay_failed_with_409`; `409` for `PART_DIVERGED`, `SHA_MISMATCH`, `SOURCE_CHANGED`, state still `failed`, Attempt unchanged |
| Existing P43/transfer cells | same command | PASS | `--- PASS: TestP43_02_StateMachine` (all 5 subtests), `TestV1_ResumeTransfer`, `TestP43_02_ResumeFromAcked`, `TestV1_P43_ResumeNoBody`; `ok github.com/falke-ai-circuit/probe/internal/server 5.493s` |
| Web: AGENT_GONE failed row renders Retry + Dismiss | `npx vitest run src/pages/Transfers.actions.test.tsx` | PASS | `✓ src/pages/Transfers.actions.test.tsx (3 tests)`; `failed` actions `['resume','dismiss']` |
| Web: PART_DIVERGED failed row renders Dismiss only | same command | PASS | `✓ … (3 tests)`; `non-retryable failed (PART_DIVERGED) renders Dismiss only`; actions `['dismiss']` |
| Full web suite unchanged-or-higher | `cd web && npx vitest run` | PASS | `Test Files 23 passed (23)`, `Tests 121 passed (121)` (was 120; +1 negative case) |
| Go build / vet | `go build ./...`; `go vet ./internal/server ./cmd/probe` | PASS | `BUILD=0`, `VET=0` |
| Scope: no §5 agent-detail copy-path change | `git show --stat --oneline 4e61773` | PASS | 4 files: `internal/server/api_v1_transfer.go`, `internal/server/filetransfer.go`, `internal/server/p43_03r_retry_test.go`, `web/src/pages/Transfers.actions.test.tsx` |

```
$ go test ./internal/server -run 'TestP43|TestV1_.*Transfer|TestTransferManager' -count=1 -v
--- PASS: TestP43_03R_RetryResume (0.00s)
    --- PASS: TestP43_03R_RetryResume/AGENT_GONE_resumes (0.00s)
    --- PASS: TestP43_03R_RetryResume/non-retryable_failed_codes_stay_failed_with_409 (0.00s)
PASS
ok github.com/falke-ai-circuit/probe/internal/server 5.493s
```

```
$ cd web && npx vitest run
Test Files  23 passed (23)
     Tests  121 passed (121)
```

## Committed files

- `internal/server/filetransfer.go`
- `internal/server/api_v1_transfer.go`
- `internal/server/p43_03r_retry_test.go`
- `web/src/pages/Transfers.actions.test.tsx`

## Open item

None for this unit. The only HTTP behaviour normalization beyond the ruling's
named `failed` 409 is that resume on `queued`/`active`/`done`/`cancelled`
now also uses `409` (previously `400`), matching the ruling's `409/404`
wording; the error code/message shape is unchanged.
