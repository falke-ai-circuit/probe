# P32-04R — GATE of P32-04 (config schema `servers[]` of {url,pin})

```
unit: P32-04R
workflow: wf_probe1
milestone: P32 — multi-server failover
owner: reviewer=GATE-P32-04-SCHEMA
reviewed_by: reviewer
verdict: FIX-FIRST
verdict_sha_of_head: 44826cb
graded: commit 44826cb486e66cde478e97e82f477c709f2875aa (9 files, +696/-22)
artefact_under_review: /opt/data/tmp/probe123/P32/P32-04_SCHEMA.md (11011 B)
design: P32-03J PASS at 5c03a8f (P32-02_DESIGN.md, sha256 64f0bbb6)
```

Re-measured at 44826cb on this host: `GOROOT=/opt/data/sdk/go1.23.12`. Code between 44826cb and the
current HEAD (504871a) is unchanged (`git diff --stat 44826cb HEAD -- '*.go'` → empty).

## Gate items

**1. One normaliser, both entrypoints — HOLDS.**
`cmd/probe/connect.go:407` and `cmd/probe-client/main.go:195` call `agent.ResolveTargets`; both call
`agent.ValidateSealedPins` at `connect.go:412` / `main.go:200`. No private copy of the rules: grep for
`ResolveTargets|ValidateSealedPins` finds only these call sites plus `internal/agent/targets.go:54,136`.
The old one-line `/ws` guard survives at `connect.go:250-251` and `main.go:494-495` but is idempotent on
an already-normalised `cfg.URL` (N1).

**2. Back-compat — HOLDS.**
Cells: `TestP3204_ProbeConnect_LegacySingleServerUnchanged` (cmd/probe), `TestP3204_ProbeClient_LegacySingleServerUnchanged`,
`TestP3204_ResolveTargetsLegacySingleIsOneElement`, `TestP3204_NewFoldsLegacyConfigToSameTargetList`
(internal/agent). They assert resolved output (`URL` `/ws`-completed, `Pin` = `agent_sec_server_pin`,
`Targets` = one-element list, `serverPin()` equal to the servers[] form), not a restatement of the code.
Pass lines quoted in §4 below. Legacy path is `ResolveTargets` rule 1 (`targets.go:55-57`), which does no
list validation.

**3. Sealed-pin and list refusals — PARTIAL.**
| check | code | tested |
|---|---|---|
| pinless entry under sealed refused by name, before any dial | `targets.go:136-150`; called at `connect.go:407-413` / `main.go:195-201`, both before `agent.New` | YES: `TestP3204_ValidateSealedPins` (dual + require), `TestP3204_ProbeConnect_PinlessUnderSealedFailsLoud`, `TestP3204_ProbeClient_PinlessUnderSealedFailsLoud` (both also assert `off` accepts); message `has no pin but agent_sec=require requires a sealed session` |
| never falls back to a presented key | `agent_sec.go:278` `serverPin()` reads `activeTarget().Pin`, returns error on empty | YES (existing seal tests; `TestP3204_NewFoldsLegacyConfigToSameTargetList` compares `serverPin()`) |
| conflicting pin (same url, different pin) | `targets.go:80-84` | YES subtest `same url different pins` |
| legacy pin alongside `servers[]` | `targets.go:92-94` | YES subtest `legacy pin alongside servers[]` |
| disagreeing `server` alias | `targets.go:98-104` | YES subtest `server alias disagrees` |
| mixed pinned/unpinned | `targets.go:109-121` | YES subtest `mixed pinned and unpinned` |
| **duplicates collapsed** | `targets.go:77-88` (exact duplicates `continue`) | **NO cell** |
| **empty list refused** | `targets.go:70-73` (`servers[] is present but contains no usable url`) | only via a blank-url entry (`no usable url`); no cell for an explicit `"servers": []` (that config is rejected earlier by `connect.go:141` / `main.go:386` "must contain a 'server' or 'listen' field") |

**4. Cells re-run — HOLDS.**
`/opt/data/sdk/go1.23.12/bin/go test ./internal/agent/ ./cmd/probe/ ./cmd/probe-client/ -run TestP3204 -count=1 -v`
→ `ok internal/agent 0.024s` (5 top-level PASS, 5 subtests PASS), `ok cmd/probe 0.006s` (3),
`ok cmd/probe-client 0.004s` (3); **11 PASS / 0 FAIL**, exit 0. Matches the artefact.
`go build ./...` exit 0; `go vet ./...` exit 0.

**5. Full-suite FAIL attribution — CONFIRMED as load flake, not a 44826cb regression.**
- `TestP3109_ComposedRevokeDeniesBareArrival` alone at the 44826cb tree: `-count=5` → `ok
  internal/server 7.542s` (5/5 PASS).
- Same test alone at the pre-44826cb head (`650b2af`, code-identical to e57d52e lineage:
  `git diff --stat e57d52e 650b2af -- '*.go'` → empty): `-count=5` → `ok internal/server 6.638s` (5/5 PASS).
- The failure is a 2 s read deadline in the test helper: `internal/server/p2104_forwardpolicy_test.go:259`
  (`SetReadDeadline(time.Now().Add(2 * time.Second))`), message at `:262`
  `no answer to relay_register: %v`; the same 2 s deadlines are at `p3120_relayed_deny_test.go:213,233,358`.
  Under the 17-package concurrent run (`internal/server` 842.690s) a 2 s read can expire.
- No P32-04 file is on that path: the diff touches `internal/agent` and `cmd/probe*` only; the P3109 cell
  builds no `agent.Config` (`p2104Server` → `newV1TestServer`), and the two agent-side changes reachable
  from `internal/server` (`agent.go:495-500` fold, `agent_sec.go:278-287` pin read) are not executed by it.
- I did not re-run the full 17-package suite (it costs ~14 min on this host); the claim "load flake,
  pre-existing" rests on the two 5/5-alone runs at both heads plus the 2 s deadline.

## FINDING (blocking)

**F1 — rule-2 behaviours implemented but untested (gate item 3: "check each is actually tested").**
`ResolveTargets` collapses exact duplicates (`internal/agent/targets.go:77-88`) and refuses a `servers[]`
with no usable url (`:70-73`), but the refusal table in `internal/agent/p3204_targets_test.go:61-114`
has no subtest for either: the five subtests are `no usable url`, `same url different pins`,
`legacy pin alongside servers[]`, `server alias disagrees`, `mixed pinned and unpinned`. No cell anywhere
covers a duplicate pair (`[{a,pin1},{a,pin1}]` → one entry, order kept) or an explicit `"servers": []`.
Fix: add `duplicates collapse (first kept, order preserved)` and `empty servers[] refused` subtests to
`TestP3204_ResolveTargetsRefusals` (or a sibling) in `internal/agent/p3204_targets_test.go`, and if the
explicit-empty case is meant to be refused by the entrypoint, assert that error in
`cmd/probe/p3204_servers_config_test.go` / `cmd/probe-client/p3204_servers_config_test.go`.

## NOTES (non-blocking)

- N1 `connect.go:250-251` / `main.go:494-495` keep the pre-existing `/ws` guard; harmless (idempotent after
  `ResolveTargets`), but it is a second place the suffix rule lives.
- N2 Design §7.1's acceptance `grep -c 'json:"servers"' …` returns 0 because the tag is
  `json:"servers,omitempty"` (`connect.go:35`, `probe-client/main.go:142`, `targets.go:17`); the artefact
  flags it — the design's acceptance line should be corrected, tag is right per design §1.1.
- N3 Supervisor half (cmd/probe/main.go payload, cmd/probe/config.go) not in this unit — called out by the
  artefact, design §1.4 / A25-A28 belongs to P32-06.
- N4 legacy single-server path still defers its pin check to seal time (unchanged); only `servers[]` is
  validated at config load. Matches the design's "unchanged behaviour" claim.

## Verdict

FIX-FIRST — items 1, 2, 4, 5 hold on my own commands; item 3 holds for four of six named checks, with
duplicates-collapse and explicit-empty-list implemented but untested. One small test addition; re-gate.

P32-04R FIX-FIRST — /opt/data/tmp/probe123/P32/P32-04R_REVIEW.md · graded 44826cb · cells 11 PASS/0 FAIL · open: F1 duplicates-collapse and explicit-empty servers[] have no test cell (targets.go:70-88 untested)
