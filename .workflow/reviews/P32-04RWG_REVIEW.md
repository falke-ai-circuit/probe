# P32-04RWG — RE-GATE of P32-04 config-schema rework P32-04RW at 33079ee

```
unit: P32-04RWG
workflow: wf_probe1
milestone: P32 — CONFIG SCHEMA
owner: reviewer=RE-GATE-CONFIG-SCHEMA-REWORK
reviewed_by: reviewer
verdict: PASS
verdict_sha_of_head: 33079ee
under_review: /opt/data/tmp/probe123/P32/P32-04RW.md (7045 B, 143 lines, sha256 68a77353b0312fc3ebc542c1f5898f722246c4c7e4ed6e31291f15ec9c2e5a5b)
prior_gate: /opt/data/tmp/probe123/P32/P32-04R_REVIEW.md (3a688e6 → FIX-FIRST, only F1 open: duplicates-collapse + explicit-empty servers[] untested at targets.go:70-88)
rework: 33079ee (4 files: internal/agent/targets.go +9/-1; internal/agent/p3204_targets_test.go +37; cmd/probe/p3204_servers_config_test.go +22; cmd/probe-client/p3204_servers_config_test.go +22)
measured_at: 2026-12-26, clean worktree /opt/data/tmp/probe123/wt-p32-04rwg at 33079ee, GOROOT=/opt/data/sdk/go1.23.12, GOFLAGS=-mod=vendor
```

## 1. Explicit `"servers": []` refused on both entrypoints, no legacy fallback — HOLDS

Ran the built binaries (mine, from the clean 33079ee worktree) with three configs:

| config | `probe connect` (pp) | `probe-client` (pc) |
|---|---|---|
| `{"server":"ws://127.0.0.1:1","servers":[],"token":"t"}` | `Error: servers[] is present but empty: remove servers[] to use the single "server" alias, or list at least one {url,pin} entry`, EXIT=1 | same error, EXIT=1 |
| `{"servers":[],"token":"t"}` | `Error: config file must contain a 'server' or 'listen' field.`, EXIT=1 | same, EXIT=1 |
| `{"server":"ws://127.0.0.1:1","servers":null,"token":"t"}` | legacy branch: `Connecting to ws://127.0.0.1:1/ws` (dial attempts) | same |

- The named empty-list error is reachable at both entrypoints through their one `agent.ResolveTargets`
  call; `servers:[]` **with** a legacy `server` set is refused, not silently resolved to the alias.
- Absent key → legacy alias: `servers == nil` branch (`internal/agent/targets.go:59-61`); cells
  `TestP3204_ProbeConnect_LegacySingleServerUnchanged`, `TestP3204_ProbeClient_LegacySingleServerUnchanged`
  PASS; the CLI's legacy path still dials the single `server` URL (row 3).
- N1 (non-blocking): with `servers:[]` and NO legacy `server`/`listen`, the pre-existing guard fires
  first (`cmd/probe/connect.go:141`, `cmd/probe-client/main.go:386`) → exit 1 but the message
  "must contain a 'server' or 'listen' field" misnames the cause. Refusal is correct; wording only.
- N2 (non-blocking): `"servers": null` decodes to a nil slice → legacy branch (row 3). Go `encoding/json`
  semantics; F1 named `[]`, not `null`.

## 2. Duplicates collapse has a real test cell — HOLDS

- `internal/agent/p3204_targets_test.go:129-151` `TestP3204_ResolveTargetsDuplicatesCollapse`:
  `[first, first/ws, second]` (first two identical after `/ws` normalisation) → asserts
  `len(got) == 2` and `got[0] == {wss://first…/ws, pin1}`, `got[1] == {wss://second…/ws, pin2}`
  (first occurrence kept, order preserved).
- Mutation probe (mine): with the dedupe branch disabled (`seen && false` at targets.go:87) the cell
  FAILS: `resolved 3 targets, want 2`. Not decoration.
- `TestP3204_ResolveTargetsRefusals/explicit_empty_servers[]` (`p3204_targets_test.go:106-110`) +
  the two entrypoint cells `TestP3204_ProbeConnect_ExplicitEmptyServersRefused` /
  `TestP3204_ProbeClient_ExplicitEmptyServersRefused` (both assert the decode is a non-nil empty
  slice, then the named error). Mutation probe: with `servers == nil` reverted to `len(servers) == 0`,
  all three FAIL (`expected an error containing "servers[] is present but empty", got nil`).

## 3. Re-measured suite at 33079ee — HOLDS

```
$ go build ./...                                  BUILD_EXIT=0
$ go vet ./internal/agent/ ./cmd/probe/ ./cmd/probe-client/   VET_EXIT=0
$ go test ./internal/agent/ ./cmd/probe/ ./cmd/probe-client/ -run 'TestP3204' -count=1 -v
20  --- PASS lines, 0 --- FAIL, TEST_EXIT=0
ok  github.com/falke-ai-circuit/probe/internal/agent     0.006s
ok  github.com/falke-ai-circuit/probe/cmd/probe          0.011s
ok  github.com/falke-ai-circuit/probe/cmd/probe-client   0.006s
$ gofmt -l <the 4 changed files>                  (no output)
```

Log: `/opt/data/tmp/probe123/P32/p3204rwg_tests.log`. Counts match the artefact's 20 PASS / 0 FAIL /
3 packages ok.

## 4. P32-04R items 1/2/4/5 not regressed — HOLDS

- Single `agent.ResolveTargets` on both entrypoints: `cmd/probe/connect.go:407` and
  `cmd/probe-client/main.go:195` — one call each, same signature; no private copy (`grep '\.Servers'`
  non-test: connect.go:141,407,411 · main.go:195,199,386). Unchanged by the rework.
- Legacy single-`server` form and sealed-pin validation untouched: the rework's only code hunk is the
  nil/empty split at `targets.go:59-65`; `ValidateSealedPins` not modified; sealed-pin cells PASS.
- 33079ee changes no `internal/server`, no `internal/protocol`; the P3109 load-flake attribution and
  the P32-04R cells are unaffected. Full `go test ./...` not re-run here (not required; rework is
  internal/agent + tests only).

## VERDICT

PASS. Item 1 holds end-to-end on the built binaries (named refusal on both entrypoints, exit 1, no
legacy fallback; absent key → legacy); item 2 has real cells that fail under mutation; item 3
build/vet/tests re-measured 20 PASS / 0 FAIL; item 4 no regression. Two non-blocking notes (N1
misleading pre-check wording for `servers:[]` alone; N2 `servers:null` → legacy).

P32-04RWG PASS — /opt/data/tmp/probe123/P32/P32-04RWG_REVIEW.md · verdict PASS · sha 33079ee · open: P32-05 unblocks (no code item open)
