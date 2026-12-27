# P32-05G — RE-GATE of P32-05F walker rework at a8d2cf0 (P32-05R F1/F2)

```
unit: P32-05G
workflow: wf_probe1
milestone: P32 — CANDIDATE WALKER IN THE CLIENT
owner: reviewer=RE-GATE-WALKER-REWORK
reviewed_by: reviewer
verdict: PASS
verdict_sha_of_head: a8d2cf0
under_review: /opt/data/tmp/probe123/P32/P32-05F_WALKER.md (6205 B, sha256 007c9abc102ecac0358a6f39c4134af6cc2cb10677c182bbb062c144cab6aeb5)
commit: a8d2cf057bda90c298c4f3322a6dfd4e13556152 (base 7b4ceb6; 3 files, 210 insertions(+), 35 deletions(-))
prior: /opt/data/tmp/probe123/P32/P32-05R_REVIEW.md (FIX-FIRST at 90b9a71: F1 silent all-down wrap, F2 single-target dial bound 10s→5s)
worktree: /opt/data/tmp/probe123/wt-p32-05g @ a8d2cf0 (clean), GOROOT=/opt/data/sdk/go1.23.12, GOFLAGS=-mod=vendor
measured: 2026-12-27
```

## Own measurements at a8d2cf0

```
$ go build ./...                                  BUILD_EXIT=0
$ go vet ./...                                    VET_EXIT=0
$ go test ./internal/agent/ -run TestP3205 -count=1 -v -timeout 180s
    p3205_walker_test.go:241: stall bounded: candidate 1 dialled after 409.63865ms (bound 400ms, stall accepts=1)
    p3205_walker_test.go:282: refusal held the walk: cand0 dials=5, cand1 dials=0 … (401)
    p3205_walker_test.go:282: refusal held the walk: cand0 dials=1, cand1 dials=0 … (refusal frame)
    p3205_walker_test.go:311: dead candidate suppressed: cand0 dials=1, cand1 dials=11 …
    p3205_walker_test.go:421: all-down wrap: dials=[0 1 0 1 0 1 0 1] changes=7 hops=8 [failover] lines=8
    --- PASS x 11 (5 top-level + 6 subtests) / 0 FAIL ; ok internal/agent 2.914s
$ go test -race ./internal/agent/ -run TestP3205 -count=1 -timeout 300s
    ok 3.956s  (no DATA RACE)
$ go test ./internal/agent/ -count=1 -timeout 240s
    ok 15.796s
```

Log: `/opt/data/tmp/probe123/P32/p3205g_tests.log`. Counts match the artefact (5 top-level + 6 subtests = 11 PASS / 0 FAIL).

## 1. F1 closed — hopTo is the only candIdx mover; wrap logs one line per change

Code (a8d2cf0):
- `walker.go:250-257` `startCandidate()` is read-only for a list (`return a.candIdx`); the `candIdx = j` / `= (candIdx+1)%n` mutations from 90b9a71 are gone.
- `walker.go:263-269` `hopTo(from,to,…)`: `from==to` no-op (and bounds-checked); otherwise `emitHop` (`walker.go:315-322`: `a.failoverHops++` + line) then `setActiveCandidate(to)` (`walker.go:273-278`, the only write to `candIdx` outside the init clamp at `:122-123`).
- Call sites: `agent.go:629` (dial failure) and `agent.go:732` (session drop) — both `hopTo`, no other caller of `setActiveCandidate` in the tree (grep over internal/ cmd/ non-test: only `walker.go:268`).
- `nextCandidate` (`walker.go:221-241`): pass 1 = first available `j != from`; if none and `from` is available → stay (`return from`, covers the single live candidate dropping); if every candidate is down → `(from+1)%n`, so the rotation reaches the `hopTo` call at `agent.go:629` instead of happening silently at the loop top.

Re-run of the P32-05R probe shape at a8d2cf0 (temporary test in the worktree, deleted after; two accept+close listeners recording dial order, 300ms dial bound, 100-120ms backoff, 900ms run):

```
dials=[0 1 0 1 0 1 0 1 0 1 0 1] changes=11 FailoverHops()=12 [failover] lines=12
```

At 90b9a71 the same shape gave `dials cand0=4 cand1=3 FailoverHops()=1 [failover] lines=1` with 6 index changes. Now lines == FailoverHops() == changes+1, every change is a logged hop, and the dial order alternates through the wrap.

New cell `TestP3205_AllDownWrapLogsEveryHop` (`p3205_walker_test.go:359-423`): dials from the listeners, asserts `changes >= 3`, `lines == hops`, `hops ∈ {changes, changes+1}`, and that the first `changes` hop lines name the dial-order transitions in order. PASS on my run (`changes=7 hops=8 lines=8`).

Mutation (F1 fix reverted — `startCandidate` restored to the 90b9a71 mutating body; `go test -run TestP3205_AllDownWrapLogsEveryHop`):
```
p3205_walker_test.go:399: only 1 index changes in 8 dials ([0 1 1 1 1 1 1 1]) — the all-down wrap did not rotate, the cell cannot prove the hop contract
--- FAIL: TestP3205_AllDownWrapLogsEveryHop
```
Red. Restored after (`git checkout -- internal/agent/walker.go`; worktree clean).

## 2. F2 closed — single-target dial bound 10s again

Code: `walker.go:130` `singleTargetDialTimeout = 10 * time.Second`; `walker.go:134-141` `dialBound()` → `len(Targets) <= 1` → 10s, list → `candidateTimeout()` (5s default or the seam); `agent.go:595` dials with `a.dialBound()`.

Measured, not just the seam: same single-target stall-listener probe as P32-05R (candidate accepts TCP and never answers, default Agent fields, no seam):
```
single-target first dial failure after 10.04534126s (dialBound()=10s, candidateTimeout()=5s)
```
At 90b9a71 the identical probe gave 5.01257881s. The bound is restored for the single-target path; the walk's 5s applies only to a list (cell `TestP3205_SingleTargetDialBoundUnchanged`, `p3205_walker_test.go:427-455`, PASS: single 10s with and without seam 120ms; list 5s default / 400ms seam; pins both constants).

Mutation (`dialBound` → `candidateTimeout()` unconditionally; `go test -run TestP3205_SingleTargetDialBoundUnchanged`):
```
p3205_walker_test.go:443: dialBound() = 5s, want 10s
p3205_walker_test.go:443: dialBound() = 120ms, want 10s
--- FAIL: single_target,_no_seam ; --- FAIL: single_target,_seam_set ; (list subtests PASS)
```
Red on exactly the single-target subtests. Restored after.

## 3. No regression

- The three original cells PASS on my run: bounded stall 409.6ms at 400ms bound; 401 refusal cand0=5 / cand1=0; refusal frame cand0=1 / cand1=0; health cell cand0=1 / cand1=11.
- Policy refusal still stops the walk: unchanged `ClassifyDialFailure` / `advanceOnFailure` / `refused` latch (diff touches only hop call sites and `dialBound`).
- Build exit 0, vet exit 0, TestP3205 11 PASS / 0 FAIL, `-race` ok, full `internal/agent` package ok 15.796s (matches the coder's 16.229s).
- `nextCandidate` change checked for the drop site: a live session drop leaves `i` in state `up`, so `candidateAvailableLocked(from)` is true → `return from` → no hop, no index change; `i == from` means `hopTo` is not called (`advanceOnFailure` path `next != i` at `agent.go:731-732`). Healthy.

## 4. New findings from the rework

None blocking.

- **hop count at loop stop (`hops ∈ {changes, changes+1}`) — accepted.** `emitHop` runs at the failure that decides the move, before the dial that would show the transition in the dial order; if the agent is stopped between them the extra hop is real (counted + logged) but has no follow-up dial to appear in `changes`. The cell's other clauses keep the slack to exactly one: `lines == hops` (no counted-but-unlogged hop), each of the first `changes` lines must equal the dial-order transition in order (a spurious hop that did not change the next dial breaks the order), `changes >= 3`. So the allowance for the +1 observed at a8d2cf0 in both the cell (`dial order 0..1 x4, hops=8`) and my probe (`changes=11, hops=12, lines=12`) does not mask a silent hop.
- N1: `initCandidateStateLocked` (`walker.go:122-123`) still assigns `candIdx = 0` if the index is out of range. Defensive clamp only — no path sets it out of range, and it is not a hop. Note only.
- N2: hop line still carries no `revocation_state=unconfirmed` (design §5 field table) and the `FailoverStrict` knob/sensor/lifecycle surfaces are absent — disclosed by the coder as out of scope (clause 4/5 units).
- N3: artefact text accurate on this rework: stat 3 files, 210 insertions(+), 35 deletions(-) (`git show --stat a8d2cf0`), test count 5 top-level + 6 subtests.

## VERDICT

**PASS** — F1 and F2 closed on my own re-measurement at a8d2cf0; both new cells bite under mutation; no regression in the three original cells, `-race` clean, build/vet exit 0. Hop-count allowance at loop stop is accepted with the reasoning above.

P32-05G PASS — /opt/data/tmp/probe123/P32/P32-05G_REVIEW.md · verdict PASS · sha a8d2cf0 · open: hop line lacks revocation_state=unconfirmed + FailoverStrict knob (clause 4/5 units, as disclosed)
