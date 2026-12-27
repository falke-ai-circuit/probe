# P32-05R — GATE of P32-05 candidate walker at 90b9a71

```
unit: P32-05R
workflow: wf_probe1
milestone: P32 — CANDIDATE WALKER IN THE CLIENT
owner: reviewer=GATE-CANDIDATE-WALKER
reviewed_by: reviewer
verdict: FIX-FIRST
verdict_sha_of_head: 90b9a71
under_review: /opt/data/tmp/probe123/P32/P32-05_WALKER.md (7491 B, sha256 b9d6b7f3043c3568b3249afd0173d7f44783feb82bb1d070e4a19552cf25ff70)
commit: 90b9a71bd60bf6bdb6b3a8bfd372b08ee2268edf (5 files, 764 insertions(+), 5 deletions(-))
worktree: /opt/data/tmp/probe123/wt-p32-05r @ 90b9a71 (clean), GOROOT=/opt/data/sdk/go1.23.12, GOFLAGS=-mod=vendor
design: .workflow/architect/P32-02_DESIGN.md §2.2 table, §2.4 (walk), §5 (hop line), §10
measured: 2026-12-27
```

## Own measurements at 90b9a71

```
$ go build ./...                                    BUILD_EXIT=0
$ go vet ./...                                      VET_EXIT=0
$ go test ./internal/agent/ -run TestP3205 -count=1 -v -timeout 180s
    p3205_walker_test.go:238: stall bounded: candidate 1 dialled after 410.636918ms (bound 400ms, stall accepts=1)
    p3205_walker_test.go:279: refusal held the walk: cand0 dials=5, cand1 dials=0, states=[0 … untried attempts=4 lastErr="dial: websocket: bad handshake" 1 … untried attempts=0 …]
    p3205_walker_test.go:279: refusal held the walk: cand0 dials=1, cand1 dials=0, states=[0 … up attempts=1 … 1 … untried attempts=0 …]
    p3205_walker_test.go:308: dead candidate suppressed: cand0 dials=1, cand1 dials=11, states=[0 … down attempts=1 … 1 … up attempts=11 …]
    5 --- PASS / 0 --- FAIL ; ok github.com/falke-ai-circuit/probe/internal/agent 2.834s (TEST_EXIT=0)
$ go test -race ./internal/agent/ -run TestP3205 -count=1 -timeout 180s
    ok 3.892s  (no race on the new candMu/hopMu state)
```

Log: `/opt/data/tmp/probe123/P32/p3205r_tests.log`. Counts match the artefact's 5 PASS / 0 FAIL.

## Item 1 — walk on transport failure only + bounded per-candidate timeout: HOLDS

- `protocol/websocket.go:96-110` `DialWithTimeout` sets gorilla `Dialer.HandshakeTimeout = timeout`; gorilla v1.5.3 (`vendor/github.com/gorilla/websocket/client.go:242-244`, `:285-297`) turns it into `context.WithTimeout` + `net.Dialer.DialContext(ctx, …)` and `conn.SetDeadline(deadline)` on the dialled conn — the bound covers TCP connect, TLS handshake and the HTTP upgrade.
- `walker.go:82` default `candidateDialTimeoutDefault = 5s`; `walker.go:128-133` `candidateTimeout()` honours the Agent seam; `agent.go:595` dials with it.
- Cell `p3205_walker_test.go:213-239`: bound 400ms, stall listener accepts TCP and never writes; measured 410.6ms to candidate 1 (my run). The cell also asserts `accepts >= 1`, so it is measuring the stall candidate.
- Transport classification: `walker.go:52-72` — nil / any non-refusal error → `failureTransport`; `agent.go:625-637` records the failure and, when `advanceOnFailure` is true, `nextCandidate` + `emitHop` + `continue` (one pass per backoff step, `failStreak%len` at `:632`).

## Item 2 — stop on policy refusal: HOLDS

- `walker.go:52-72` `ClassifyDialFailure`: `isUnauthorizedDialErr` (`agent.go:2236-2250`, `errors.Is(err, websocket.ErrBadHandshake)` — only produced when an HTTP answer arrived, so a non-HTTP transport failure cannot be mistaken for it) → policy; `*tls.CertificateVerificationError`, `x509.UnknownAuthorityError`, `x509.HostnameError` → policy; everything else → transport. Matches the design §2.2 closed table rows 1-3 (non-101 = policy, cert trust failure = policy).
- Post-upgrade refusal frame: `agent.go:702` `refused, terminal := a.takePolicyRefused()`; `agent.go:731` `advanceOnFailure(refused, errSessionDropped)` is false when `refused` → no hop. `advanceOnFailure` (`walker.go:286-294`) also returns false for `len(Targets) <= 1`.
- Cell `p3205_walker_test.go:243-282`, both shapes PASS on my run: 401 → cand0 dials=5, cand1 dials=0; `E2E_KEY_REQUIRED` frame → cand0 dials=1, cand1 dials=0.

## Item 3 — per-candidate health: cell HOLDS; walker index bookkeeping FAILS (F1)

- Health record: `walker.go:94-99` (`state|attempts|lastErr|downUntil`), `recordCandidateFailure` (`:149-163`) sets `down` + `downUntil = now + cooldown` only when `down==true` (transport); `candidateAvailableLocked` (`:190-199`) skips down candidates until `downUntil`; `nextCandidate` (`:206-227`) skips down candidates and wraps.
- Cell `p3205_walker_test.go:286-309`: cand0 accept+close, cand1 drops after hello; my run: cand0 dials=1, cand1 dials=11 → the dead first candidate is not re-dialled on reconnect. Holds.
- **F1 (blocking)** — `startCandidate` mutates `a.candIdx` at `walker.go:247` (`a.candIdx = j`) and `walker.go:251` (`a.candIdx = (a.candIdx + 1) % n`) **without `emitHop` / without counting the hop**. Reachable whenever every candidate is down: after a full pass `nextCandidate(i)` returns `from` (walker.go:217-226) so no hop is emitted at `agent.go:627-637`, then after the backoff sleep the loop top calls `startCandidate()` (agent.go:586), which takes the `:251` branch and dials a DIFFERENT candidate with no `[failover]` line and no `FailoverHops()` increment.
  This contradicts the unit's own claims and the design: `walker.go:283-285` "There is no third place that changes the candidate index", `walker.go:296-298` "A hop is never silent"; design §5 (`P32-02_DESIGN.md:470-471`) "one line per hop, emitted ONLY when … the index actually changed" and §2.4 (`:353-355`) "A hop BACK to a recovered primary is a hop and is logged (clause 5): never silent".
  My probe (temporary test in the worktree, deleted after; two accept+close candidates, 300ms dial bound, 100-120ms backoff, 900ms run): `dials cand0=4 cand1=3 FailoverHops()=1 [failover] lines=1` — 6 index changes (7 dials alternating 0,1,0,1,0,1,0), 1 hop line. The states line shows both candidates `down attempts=4/3`. Log excerpt: only `hop=1 from_index=0 to_index=1`, then `Connection failed (attempt 2..7)` with no further `[failover]` lines.
  Fix direction: make the index change in `startCandidate` go through the same hop path (emitHop + failoverHops) or forbid `startCandidate` from changing `candIdx` so `nextCandidate`/`emitHop` remain the only mover; add a cell for the all-down wrap asserting `FailoverHops()` equals the number of index changes and one line per change.

## Item 4 — single-target path unchanged: PARTIAL → F2

- Holds: `agent.go:586` `startCandidate()` returns 0 for `n <= 1` (`walker.go:236-239`); `agent.go:590-593` `targetURL := a.cfg.URL` and only a list (`len(Targets) > 1`) calls `setActiveCandidate`; `advanceOnFailure` false for `len <= 1`; `activeTarget()` (`targets.go:165-174`) returns `cfg.URL` for a one-element list. No `[failover]` line on single-target (emitHop is only reached with `next != i`, and advanceOnFailure is false).
- **F2 (blocking)** — the single-target dial bound changed from 10s to 5s. Before this commit `runOutbound` called `protocol.Dial` whose `HandshakeTimeout` is `10*time.Second` (`protocol/websocket.go:86-87`); after it, `agent.go:595` calls `DialWithTimeout(..., a.candidateTimeout())` unconditionally, and `candidateTimeout()` (`walker.go:128-133`) returns `candidateDialTimeoutDefault = 5s` (`walker.go:82`) whenever the Agent field is unset — which is every real config (no JSON key sets it). Measured: single-target config, default fields, a candidate that accepts TCP and never answers → first `Connection failed` after **5.01257881s** (`candidateTimeout()=5s`). Text contradicts the artefact's "Single-target config: … dial still uses cfg.URL — unchanged" and the in-code claim at `agent.go:579-581` ("every branch below behaves exactly as it did before the walk existed"). The design nowhere specifies a 5s bound or a single-target change (grep for `timeout` in `P32-02_DESIGN.md` only matches the §2.2 table row and a supervisor probe command).
  Fix direction: keep the 10s bound for `len(Targets) <= 1` (e.g. call `protocol.Dial` on the single-target path, or make the default 10s and let the walk pass its own bound only when a list is in force). A cell that measures the single-target dial bound would pin it.

## Item 5 — build/vet/TestP3205: HOLDS

BUILD_EXIT=0; VET_EXIT=0; TestP3205 5 PASS / 0 FAIL (3 top-level + 2 sub-tests, ok 2.834s); -race clean (ok 3.892s). Log at `/opt/data/tmp/probe123/P32/p3205r_tests.log`.

## Notes (non-blocking)

- N1: artefact header says "5 files, +196/-5"; `git show --stat 90b9a71` = 5 files, **764 insertions(+), 5 deletions(-)** (walker.go 362 lines, p3205_walker_test.go 309 lines are new files).
- N2: hop line carries no `revocation_state=unconfirmed` (design §5 field table) and there is no sensor/lifecycle surface yet; the coder discloses this (clause 4/5 deferred). The line emitted is `[failover] hop=… trigger=transport attempts=… err="…"`.
- N3: `recordCandidateUp` (`walker.go:174-175`) increments `attempts`, so `attempts` counts successes as well as failures (cell 3 log: cand1 `up attempts=11`); label is cosmetic.
- N4: design §2.2 lists `*SealedRefusal` and `advanceOnFailure`'s `FailoverStrict` gate; neither exists in this unit (no knob in tree yet, disclosed by coder).

## VERDICT

**FIX-FIRST** — items 1, 2, 5 hold on my measurement; item 3's health cell holds but the all-down wrap breaks the hop contract (F1); item 4's three named checks hold but the single-target dial bound was halved 10s → 5s (F2). No test cell covers either; both are measured, not inferred.

Fix list:
1. F1 — `walker.go:247` / `walker.go:251`: index changes in `startCandidate` bypass `emitHop` (and `failoverHops`); make them hop-logged or make `startCandidate` never move the index; add an all-down wrap cell asserting `FailoverHops()` == index changes.
2. F2 — `agent.go:595` + `walker.go:82`: keep the pre-existing 10s dial bound for the single-target path (list walk may keep 5s); add a cell pinning the single-target bound.

P32-05R FIX-FIRST — /opt/data/tmp/probe123/P32/P32-05R_REVIEW.md · verdict FIX-FIRST · sha 90b9a71 · open: F1 silent index change on all-down wrap + F2 single-target dial bound 10s→5s
