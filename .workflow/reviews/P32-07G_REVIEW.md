# P32-07G — gate of P32-07 revocation-aware failover at 3678993

```
unit: P32-07G
workflow: wf_probe1
milestone: P32 — REVOCATION-AWARE FAILOVER
owner: reviewer=GATE-REVOCATION-FAILOVER
reviewed_by: reviewer
verdict: FIX-FIRST
verdict_sha_of_head: 3678993
under_review: /opt/data/tmp/probe123/P32/P32-07_REVOCATION.md (11864 B, sha256 8674c79cc753)
commit: 3678993962340a80a6ed3e1104e0448fdce47c12 (base 383a6c8; 13 files, +962/-261)
design: .workflow/architect/P32-02_DESIGN.md §4.2, §4.3, §5, §7.4 (ratified 5c03a8f)
worktree: /opt/data/tmp/probe123/wt-p32-07g @ 3678993 (clean), GOROOT=/opt/data/sdk/go1.23.12, GOFLAGS=-mod=vendor
measured: 2026-12-27
note: the coder artefact's last line self-claims "P32-07 PASS" under a NEEDS-REVIEW header — not taken as evidence; the verdict below is the gate's.
```

SHAPE: the unit adds no new index mover — it reuses `internal/agent/walker.go:hopTo` (the sole post-dial candidate mover) to mark state and `emitHop` to count/log; the new state lives on the existing `Agent` struct under the existing `mu`. Parallel (pre-existing, extended here): `cmd/probe/main.go:148`, `:294`, `:397` are three anonymous supervisor-payload structs — design §1.4/A25–A27 mandate ONE `connectModePayload`, which does not exist in the tree (`grep -rn connectModePayload cmd internal` → 0); this unit added `failover_revocation` to all three copies rather than collapsing them. Non-blocking (design landing item predating this unit), noted N1.

## Own measurements at 3678993

```
$ go build ./...                                   BUILD=0
$ go vet ./...                                     VET=0
$ gofmt -l <13 touched files>                      (empty)
$ go test ./internal/agent ./cmd/probe ./cmd/probe-client -run TestP3207 -count=1 -v -timeout 400s
    9 top-level PASS / 0 FAIL (P3207_RevokedRefusalNoAdvanceNoLaunder: 2 subtests PASS)
    ok internal/agent 3.774s · ok cmd/probe 1.635s · ok cmd/probe-client 1.524s ; T=0
$ go test ./internal/agent ./cmd/probe ./cmd/probe-client -run 'TestP3204|TestP3205|TestP3206' -count=1 -v
    23 PASS / 0 FAIL (P3204 14, P3205 5, P3206 4) ; T=0
$ go test -race ./internal/agent -run TestP3207 -count=1
    ok 4.662s (no race report)
```

Logs: `/opt/data/tmp/probe123/P32/p3207g_{build,vet,t3207,reg,race}.log`.

## 1. revocation state — HOLDS

- Constants `targets.go:20-21` (`revocationPropagated = "propagated"`, `revocationUnconfirmed = "unconfirmed"`); field `agent.go:417` (`revocationState string`, guarded by `mu`), initialised `agent.go:547` in `New()`.
- Accessor `walker.go:364-371` `RevocationState()` under `a.mu.Lock()`; returns `propagated` when the field is empty.
- Set only in `hopTo` `walker.go:275-277` (before `emitHop`, so the line sees `unconfirmed`); `hopTo` is the only post-dial mover of `candIdx` (grep: `a.candIdx =` appears at `walker.go:130` — a defensive out-of-range clamp inside `initCandidateStateLocked`, not a hop — and `walker.go:291` inside `setActiveCandidate`, whose only caller is `hopTo:280`).
- Never cleared in-process: grep over `internal cmd` shows assignments to the field only at `agent.go:547` (init) and `walker.go:277` (set); no reset in the refusal path, on reconnect, or in `handleReconfigure` (untouched by this commit).
- Status JSON: `lifecycle.State` gains three `omitempty` fields at the END of the struct (`status.go:88-90`), written only by `statusPublisher.failover` (`statusfile.go:50-61`) from `publishFailoverState` (`walker.go:377-385`), called only from `hopTo`. A no-hop run never calls it → the new fields stay zero and are omitted; cell `TestP3207_NoHopStatusKeepsOmitempty` (my run PASS) asserts the record contains none of `revocation_state`/`active_server`/`failover_hops` and still has `pid`. Existing key order untouched (fields appended).

## 2. hop line carries revocation_state — HOLDS (cell bites)

`walker.go:355-356` format string; the value is `a.RevocationState()` (set at `:277` before `emitHop`). Cell `TestP3207_HopMarksUnconfirmed` asserts the regex `... trigger=transport attempts=\d+ revocation_state=unconfirmed err=".*"$` and PASSes. Mutation M4 (drop `revocation_state=%s` from the format) → `--- FAIL: TestP3207_HopMarksUnconfirmed` (`hop line does not match the design shape with revocation_state=unconfirmed`). Closes P32-05G N2.

## 3. the knob — HOLDS on all four load paths; one entrypoint diverges (F1)

Resolution: `targets.go:41-53` `ResolveFailoverRevocation` (trim + case-fold; `""`/`degraded`, `strict`; default error names the value and both spellings); `targets.go:56-63` `resolveFailoverRevocation` (constructor fallback to degraded + log).
Strict arm: `walker.go:324-326` inside `advanceOnFailure` — the single predicate called at both hop sites (`agent.go:644` dial-failure, `:747` session drop); returning false leaves the walk on the current candidate (backoff retry), no separate exit path.
Surfaces: `cmd/probe/connect.go:66,168-172,262`; `cmd/probe-client/main.go:178,413-417,505`; `cmd/probe/config.go:78,157-162,183-187,194-199,229,387` (unified + legacy-flat + `ToAgentConfig`); supervisor payloads `cmd/probe/main.go:148,294,397` (+ `:433` factory assignment).

Measured:
- `probe connect --config` with `"failover_revocation":"strcit"` → `Error: failover_revocation "strcit" is not a known value: use "degraded" … or "strict" …`, `CONNECT_EXIT=1`.
- `probe supervisor --config` with `"strcit"` → `Error loading config …: failover_revocation "strcit" is not a known value …`, `SUP_EXIT=1`.
- cell `TestP3207_UnknownFailoverRevocationNamed` PASS ("" / degraded / "  Degraded " / strict / " STRICT " normalise; `loose` error names `"loose"`).
- cell `TestP3207_StrictKnobRefusesHop` PASS: cand0 dialled ≥2 under strict, cand1 dialled 0, `FailoverHops()==0`, `RevocationState()=="propagated"`, no `[failover]` line. Mutation M2 (strict arm removed) → `--- FAIL: TestP3207_StrictKnobRefusesHop` (`candidate 0 dialled 1 times under strict, want >= 2`).

Strict is fail-closed at this sha: with no watermark, `advanceOnFailure` refuses every hop (design §4.3).

## 4. a revoked agent that fails over is still revoked — HOLDS (cell bites)

Cells `TestP3207_RevokedRefusalNoAdvanceNoLaunder` (subtests PASS; `FORWARD_AGENT_REVOKED` refusal frame):
- (a) refusal on candidate 0 → cand1 dialled 0, no `[failover]` line, `RevocationState()=="propagated"`, hops 0.
- (b) transport hop to candidate 1 (state `unconfirmed`) then revocation refusal on candidate 1 → cand2 dialled 0, hops stays 1, `RevocationState()=="unconfirmed"`, exactly one `[failover] hop=` line.
Mutation M3 (`if refused { return false }` neutralised) → both subtests FAIL with `revocation refusal advanced the walk: candidate 1 dialled 1 times, want 0`. Refusal → policy latch (`policyRefused`) → `advanceOnFailure(refused=true)` false; state untouched.

## 5. JUDGMENT: the mgmt-API factory path — F1, blocking

Measured on the built tree (`pp3207`, supervisor on `127.0.0.1:19734`, log `p3207g_sup.log`):

```
$ curl -s -X POST http://127.0.0.1:19734/api/mgmt/start \
    -d '{"mode":"connect","config":{"server":"ws://127.0.0.1:1/ws","token":"t","name":"p3207-mgmt","failover_revocation":"strcit"}}'
{"data":{"connect":true},"ok":true}
$ grep -c "unusable failover_revocation" p3207g_sup.log
1
   unusable failover_revocation; using degraded: failover_revocation
```

**F1 (blocking)** — `cmd/probe/main.go:433` passes `c.FailoverRevocation` raw into `agent.Config`; `agent.New` (`agent.go:541`) resolves it through `resolveFailoverRevocation` (`targets.go:56-63`), which on an unknown value logs `[failover] unusable failover_revocation; using degraded: …` and returns `degraded`. `POST /api/mgmt/start` answered `{"ok":true}` and the connect mode started. Design §4.3 is explicit: "Validated at load (`ResolveFailoverRevocation`); an unknown value exits 1 with the value named", and acceptance item 3 names the supervisor payload among the surfaces. This is not a cosmetic inconsistency: the only typo-able values are `strict` and `degraded`, and the typo of `strict` flips the operator's fail-closed choice to hop-allowed + `revocation_state=unconfirmed` — the fail-open direction — on the one entrypoint that accepts operator JSON directly (the mgmt API is documented to take mode config per request, `main.go:96`, default `:9700`). The three config-file entrypoints refuse with exit 1 (measured above); only this path degrades.

Minimal fix: in `registerFactories`' connect factory, before building `agent.Config`:
```go
failoverRev, err := agent.ResolveFailoverRevocation(c.FailoverRevocation)
if err != nil { return nil, err }
```
and assign `failoverRev` to `agent.Config.FailoverRevocation` (`main.go:433`). `StartMode` propagates the error → HTTP 400 with the named value (manager.go:199-207). Same treatment applies to the wrapper payloads only by construction (they are built from a config already validated by `ParseConfig` — measured: `supervisor --config` exits 1).

## 6. suite + the re-alignment diff — HOLDS

- build 0, vet 0; TestP3207 9 PASS / 0 FAIL; regressions 23 PASS / 0 FAIL (P3204 14, P3205 5, P3206 4); `-race` on TestP3207 clean (4.662s); gofmt clean on all 13 touched files.
- `git diff -w 383a6c8 3678993 --stat` = 711 insertions / 10 deletions vs 962 / 261 raw → 251 lines are whitespace-only. I read the full `-w` diff of every non-test file: `agent.go` (import order, Config field, Agent field, New init, one blank line), `sensors_agent.go` (+counter, +map entry, Description wrapped), `walker.go`, `targets.go`, `statusfile.go`, `lifecycle/status.go`, `cmd/probe/{config,connect,main}.go`, `cmd/probe-client/main.go`. No behaviour hides in the re-aligned blocks (they are struct-tag/const columns whose width the new fields changed).

Mutations that bit (each restored, tree clean at end):
| # | mutation | red cell |
|---|---|---|
| M1 | `hopTo` no longer sets `revocationUnconfirmed` | `TestP3207_HopMarksUnconfirmed`: `RevocationState() = "propagated" after a hop, want "unconfirmed"` |
| M2 | strict arm removed (`walker.go:324-326`) | `TestP3207_StrictKnobRefusesHop`: `candidate 0 dialled 1 times under strict, want >= 2` |
| M3 | refusal latch no longer blocks a hop | `TestP3207_RevokedRefusalNoAdvanceNoLaunder` both subtests FAIL: `revocation refusal advanced the walk: candidate 1 dialled 1 times, want 0` |
| M4 | `revocation_state=` dropped from the hop line | `TestP3207_HopMarksUnconfirmed`: hop line does not match the design shape |
| M5 | `agentFailoverHops.Add(1)` removed | `TestP3207_HopMarksUnconfirmed`: `agentFailoverHops delta = 0, agent.FailoverHops() = 1` |
| M6 | unknown knob resolved to degraded,nil | `TestP3207_UnknownFailoverRevocationNamed`: `ResolveFailoverRevocation("loose") = nil error` |

## Notes (non-blocking)

- N1: three anonymous supervisor payload structs (`main.go:148,294,397`) instead of the design §1.4/A25–A27 single `connectModePayload` (absent from the tree; grep 0) — pre-existing, this unit added the knob to all three copies. Flagged for the §1 landing-site unit.
- N2: `agentMetricsSensor.Description` (`sensors_agent.go:29-31`) still says "(msgs, reconnects, uptime)"; the map now also carries `failover_hops`. Cosmetic.
- N3: `initCandidateStateLocked` clamps `candIdx` to 0 when the candidate list changes size (`walker.go:129-131`) — a reconfigure, not a hop; `RevocationState()` is not reset there (never cleared, design §4.2). Consistent with "never cleared in-process".
- N4: `strict` + a live-session drop also refuses the hop (shared predicate) — design §4.3 says hop REFUSED, not only on dial failure; the cell covers the dial-failure site only. Not a gap, noted.

## VERDICT

**FIX-FIRST** — items 1, 2, 3 (config-file paths), 4 and 6 hold on my own measurement at 3678993, with six mutations proving the cells bite. Item 3/5 on the mgmt-API factory path does not: an unknown `failover_revocation` yields `{"ok":true}` and a hop-allowed (`degraded`) agent with only a log line, against design §4.3's "an unknown value exits 1 with the value named" — F1 above, with the one-line fix named.

P32-07G FIX-FIRST — /opt/data/tmp/probe123/P32/P32-07G_REVIEW.md · verdict FIX-FIRST · sha 3678993 · open: F1 — mgmt-API factory path degrades an unknown failover_revocation to `degraded` (hop-allowed) instead of refusing; `--config` paths exit 1
