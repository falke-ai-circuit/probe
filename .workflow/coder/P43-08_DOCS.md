# P43-08 — DOCS + KNOWLEDGE close for P43 (G-KNOWLEDGE-CLOSE)

```
unit: P43-08
workflow: wf_probe1
milestone: P43 — TRANSFERS
owner: coder=docs
reviewed_by: pending-review
verdict: PASS
verdict_sha_of_head: 6332f69ac3018c420db226cd2089582f9b1b5028
sha: 6332f69ac3018c420db226cd2089582f9b1b5028
```

**Commit:** 6332f69ac3018c420db226cd2089582f9b1b5028

Repo `/opt/data/workspace-operative/probe` main, base HEAD `6332f69` (P43-06 deploy record). All P43 documentation
changes land in one docs commit on main (record `.workflow/coder/P43-08_DOCS.md` included); pushed to
`origin/main`; no code logic change beyond the version constants; no deploy.

## DOCS: lines — files changed

- `CHANGELOG.md` — added `## [1.21.0] - 2026-01-02` with the P43 Added/Changed entries: transfer engine
  (canonical state, durable `AckedOffset`, atomic throttled checkpoints, part-file assembly, `transfers.json`,
  idempotent create, retryable `AGENT_GONE` resume, resume preflight truncating a part ahead of `AckedOffset`,
  `PART_DIVERGED` only when unrepairable), Transfers page + sidebar blinking dot, all agent-detail copies
  through transfers, exact transfer API routes, v1.21.0 deploy line.
- `README.md` — `**Version:** v1.21.0`; Transfers page bullet updated to the canonical-state/durable model;
  new `## Transfers (v1.21.0+)` section (interrupt/resume, disconnect/restart = interrupted never failed,
  part-ahead truncate + old-agent fallback, `PART_DIVERGED` four cases, durability, auto-resume knob, API,
  copy paths, deploy line) linking `docs/TRANSFERS.md`.
- `docs/TRANSFERS.md` — new full reference: transfer model, state table, interrupt/resume preflight table
  (including the P43-05G F3 lesson), upload/download truncate mechanics, terminal `PART_DIVERGED` cases,
  all-copies-through-transfers rule + exclusions, HTTP API table (routes verified against
  `internal/server/api_v1.go:498-507` and `api_v1_transfer.go`), WebUI actions + blinking dot, deployed v1.21.0.
- `internal/version/version.go` — `Semver` `1.20.18` -> `1.21.0` (precedent: `dd71a1e` release bump).
- `Makefile` — `VERSION ?= 1.20.18` -> `1.21.0` (release-protocol single-source companion to `version.go`).
- `/opt/data/projects/PROBE_UPGRADE/KNOWLEDGE.md` — added current surfaces (v1.21.0) and a TRANSFERS section:
  what transfers are, interrupt/resume model, blinking dot, all-copies-through-transfers rule, the P43-05G F3
  lesson (durable `AckedOffset` resume point; part ahead is truncated, not fatal; old-agent fallback).
- `/opt/data/projects/PROBE_UPGRADE/PROJECT_STATE.md` — brought current: v1.21.0 deployed on OVH+radxa, P43
  delivered, P43 close pending (`P43-08` docs, `P43-07` close), P48 next, P44-P47 booked; added the P48 known
  bug (TLS-mode restart skips `default_peers`; peer `listen ":7701"` collides with server `--addr`) with the
  `PUT /api/v1/peers/radxa` workaround.
- `/opt/data/projects/PROBE_UPGRADE/HANDOVER.md` — current state + next section: deployed v1.21.0, P43 delivered,
  P43-08 docs, P43-07 close, P48 known bug + workaround, P44-P47 booked; historical entries retained.
- `.workflow/coder/P43-08_DOCS.md` — this record (committed in the docs commit).

## Commit

Single docs commit on `origin/main` containing the five repo files above plus `.workflow/coder/P43-08_DOCS.md`.
The record commit sha is bound as `verdict_sha_of_head` / `**Commit:**` on the on-disk copy (rebind note) — the
commit itself is the head that carries this artefact.

## Suites / build

- `go build ./...` -> `GO_BUILD_RC=0`
- `go test ./internal/version/... -count=1 -v` -> `TestNormalize PASS`, `TestWireAndDisplayAgree PASS`,
  `PASS`, `ok github.com/falke-ai-circuit/probe/internal/version 0.003s` (`VERSION_TEST_RC=0`)
- `go build -o /tmp/p4308_version_check ./cmd/probe && /tmp/p4308_version_check --version` -> `PROBE v1.21.0`
  (`VERSION_BIN_RC=0`)
- `go vet ./internal/version/...` -> `VET_RC=0`
- `git diff --check` -> `DIFF_CHECK_RC=0`
- Web build not run: zero `web/src` or `web/dist` changes in this unit.

## Open item

P43-07 orchestrator close, then P48 field bugfix (TLS-mode peer bootstrap + listen collision).
