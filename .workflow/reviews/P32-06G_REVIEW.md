# P32-06G — GATE of P32-06 per-candidate pin at 27513b7

```
unit: P32-06G
workflow: wf_probe1
milestone: P32 — PER-CANDIDATE PIN
owner: reviewer=GATE-PER-CANDIDATE-PIN
reviewed_by: reviewer
verdict: PASS
verdict_sha_of_head: 27513b7
under_review: /opt/data/tmp/probe123/P32/P32-06_PINS.md (7347 B, sha256 7a272575b7211d68a5196f3fed16f3b71f3baa3d773137c8897de387fbf233d7)
commit: 27513b7c7a6ce0189474c701fe97b7c247c053a5 (base 794fcc5; 3 files, 442 insertions(+), 10 deletions(-))
design: .workflow/architect/P32-02_DESIGN.md §2.2 (refusal table), §3.1–§3.3
worktree: /opt/data/tmp/probe123/wt-p32-06g @ 27513b7 (clean), GOROOT=/opt/data/sdk/go1.23.12, GOFLAGS=-mod=vendor
measured: 2026-12-27
note: the coder artefact's last line self-claims "P32-06 PASS" while its header reads verdict NEEDS-REVIEW — not taken as evidence; this gate's verdict is below.
```

## Own measurements at 27513b7

```
$ go build ./...                              BUILD_EXIT=0
$ go vet ./...                                VET_EXIT=0
$ go test ./internal/agent/ -run TestP3206 -count=1 -v -timeout 180s
    p3206_pins_test.go:308: swapped pins: refusal PEER_SEC_REQUIRED (agent-sec: PEER_SEC_REQUIRED: server signature does not verify against the pinned K1: …)
    p3206_pins_test.go:339: hop pin: cand1 sealed, hellos=1 hops=1 states=[0 … down attempts=1 … 1 … up attempts=1 …]
    p3206_pins_test.go:374: hop pin mismatch: PEER_SEC_REQUIRED agent-sec: PEER_SEC_REQUIRED: server signature does not verify against the pinned K1: …
    p3206_pins_test.go:412: dual per-candidate: cand0 hellos=1, cand1 hellos=1, SecState=sealed, hops=1
    4 PASS / 0 FAIL ; ok internal/agent 0.801s
$ go test ./internal/agent/ -run TestP3205 -count=1 -v -timeout 180s
    11 PASS / 0 FAIL ; ok 2.901s
$ go test -race ./internal/agent/ -run 'TestP3206|TestP3205' -count=1 -timeout 300s
    ok 4.179s  (no DATA RACE)
$ go test ./internal/agent/ -run TestP3204 -count=1 -v
    --- PASS: TestP3204_ResolveTargetsRefusals/mixed_pinned_and_unpinned    (12 PASS total)
$ go test ./internal/agent/ -count=1 -timeout 300s
    ok 17.380s
```

Log: `/opt/data/tmp/probe123/P32/p3206g_own.log`.

## 1. serverPin reads the active candidate's pin — HOLDS

- `agent_sec.go:284` `raw := strings.TrimSpace(a.activeTarget().Pin)` (unchanged from P32-04's 44826cb; this commit does not touch it — no second pin source added).
- `targets.go:165-175` `activeTarget()`: n>1 → `Targets[a.activeCandidateIndex()].Pin`; n==1 → `{URL: cfg.URL, Pin: Targets[0].Pin}`; only `len(Targets)==0` falls to `cfg.AgentSecServerPin` (`targets.go:174`) — not reachable through `New()` (fold below).
- `agent.go:522` `if len(cfg.Targets) == 0 { cfg.Targets = []ServerTarget{{URL: cfg.URL, Pin: cfg.AgentSecServerPin}} }` — the single fold, one place; grep of non-test assignments to `Targets` outside `internal/server` shows only this line.
- No reader of `cfg.AgentSecServerPin` on a dial path for a list (grep: agent.go:246/:250 comments, :522 fold; targets.go:174 n==0 only).

## 2. Swapped pins: no connect on either; refusal is policy; neighbour's pin never tried — HOLDS (cell bites under 3 mutations)

Cell `TestP3206_SwappedPinsNoConnectOnEither` (`p3206_pins_test.go:267-309`), my run: require-posture agent, cand0 pinned to K1B / cand1 pinned to K1A, server 0 signs with K1A. Returned error is a typed `*SealedRefusal` with `CodePeerSecRequired` naming "does not verify against the pinned K1"; `peerB.conns == 0`; `peerA.hellos == 1`; `SecState == plaintext`. PASS.

Mutations applied in the clean worktree (each restored with `git checkout -- internal/agent/agent_sec.go`; tree clean afterwards):
- M1a — `serverPin` → `Targets[len(Targets)-1].Pin` (borrow the neighbour; the swap makes this succeed):
  `p3206_pins_test.go:284: require-posture agent did not exit after a pin verification failure on candidate 0` → `--- FAIL: TestP3206_SwappedPinsNoConnectOnEither (6.03s)`.
- M1b — `serverPin` → `cfg.AgentSecServerPin` (the process-wide revert asked for):
  `refusal does not name the pin verification failure: … no server K1 pin configured for candidate 1/2 …` → FAIL (0.42s).
- M2 — `serverPin` → `Targets[0].Pin` for every candidate:
  `--- FAIL: TestP3206_HopVerifiesWithCandidate1Pin` (SecState "plaintext", want sealed) and `--- FAIL: TestP3206_DualRefusalDoesNotLeakAcrossCandidates` (SecState "plaintext").

Policy stop mechanics verified in code: a pin mismatch is `*SealedRefusal{PEER_SEC_REQUIRED}` out of `offerSealedHandshake` → `openSealed` under `require` returns it (`agent_sec.go:705-706`) → `runOutbound` logs FAIL CLOSED and `return serr` (no hop call); under `dual` it returns `errFallbackPlaintext` → reconnect plaintext on THAT candidate only (`:709-715`), the walk does not advance.

## 3. Hop to candidate 1 verifies with candidate 1's pin — HOLDS

- `TestP3206_HopVerifiesWithCandidate1Pin` (`:313-340`): dead cand0 → transport hop; cand1 keys K1B, pin[1]=K1B → `SecState == sealed`, `hellos=1`, `hops=1`. PASS.
- `TestP3206_HopCandidate1PinMismatchRefused` (`:345-375`): pin[1]=K1A, cand1 signs K1B → typed `PEER_SEC_REQUIRED` "does not verify against the pinned K1", `SecState == plaintext`, agent exits under require. PASS.
- Mutation M2 above makes cell 2 red, so the cell pins the per-candidate pin rather than passing with any pin.

## 4. unsupportedFor is per candidate — HOLDS (cell bites under mutation)

- `agent_sec.go:205-212` `unsupportedFor map[string]bool`; read `:657/659` keyed `candURL := a.activeTarget().URL`; set `:690` (no answer) and `:712` (named refusal); `refusals` stays process-wide.
- `TestP3206_DualRefusalDoesNotLeakAcrossCandidates` (`:381-414`): dual, cand0 refuses the offer then drops, cand1 must get its own sec_hello and seal: my run `cand0 hellos=1, cand1 hellos=1, SecState=sealed, hops=1` PASS.
- Mutation M3 — `candURL := "process-wide"` (one key for all candidates):
  `p3206_pins_test.go:404: candidate 1 received 0 sec_hello offers: a dual refusal on candidate 0 suppressed the sealed offer on candidate 1 (process-wide unsupported instead of per-candidate)` → `--- FAIL` (8.00s).

## 5. No regression — HOLDS

- `TestP3204_ResolveTargetsRefusals/mixed_pinned_and_unpinned` PASS (12 TestP3204 PASS, 0 FAIL); `resolveTargets` untouched in this commit.
- `walker.go:59-66` adds `*SealedRefusal → failurePolicy` in `ClassifyDialFailure`; the P32-05 cells still all pass (11 PASS, 0 FAIL) and the policy/health/bound behaviour is unchanged.
- Nothing else in the diff touches the walker: `walker.go` +7 lines only (the classification branch).

## 6. Suite + st.live lock change — HOLDS

- build exit 0, vet exit 0, TestP3206 4 PASS / 0 FAIL, TestP3205 11 PASS / 0 FAIL, `-race` on both ok 4.179s, full `internal/agent` ok 17.380s (matches coder's 21.722s order).
- `st.live` (`agent_sec.go:677`) now written under `a.secMu`; every reader is under the same lock: `SecState` (`:214-216`), `liveL3` (`agent.go:458-464`), `writeRegistration` (`:762-767`), `clearSealedSession` (`:778-782`). No path takes both `secMu` and `st.mu` while holding the other: `openSealed` takes `st.mu` (:658-660, :686-691, :701-703, :708-713) and `secMu` (:676-678) in separate critical sections; `agentSec()`/`K2Identity` take `secMu` then `st.mu` after releasing it. No lock-order inversion; `-race` clean.

## Notes (non-blocking)

- N1: the new `*SealedRefusal → failurePolicy` branch (`walker.go:59-66`) is not reached by any current caller — `ClassifyDialFailure` is called only at `agent.go:624` (dial error) and `walker.go:316` via `advanceOnFailure` with `errSessionDropped`; the pin-mismatch stop comes from `openSealed`'s return (`require`) or `errFallbackPlaintext` (`dual`). Mutating the branch out leaves all 4 P3206 cells green (measured, tree restored). Design §2.2-consistent and harmless; a cell that drives a `*SealedRefusal` through `ClassifyDialFailure` would make it load-bearing, not required here.
- N2: `targets.go:174` still returns `cfg.AgentSecServerPin` when `len(Targets) == 0` (a bare `&Agent{}`); unreachable through `New()` (`agent.go:522` always produces ≥1 entry), so not a global fallback on any dial path.
- N3: coder artefact closing line self-claims "P32-06 PASS" under a NEEDS-REVIEW header; counts it reports (4 PASS / 0 FAIL; own log) match my run.
- N4: dual + pin mismatch on a candidate falls back plaintext on that candidate and marks it in `unsupportedFor` (design §3.2 allows); no cell covers that branch; noted for the clause-4/§3 review, not a gate item.

## VERDICT

**PASS** — items 1–6 hold on my own measurement at 27513b7: pin source is the active candidate (`agent_sec.go:284` / `targets.go:165-175`), the swapped-pin cell and the per-candidate unsupported map both bite under mutation (M1a, M1b, M2, M3 red), hop pin verification with candidate 1's own pin passes and fails correctly on mismatch, no regression in `TestP3204` mixed-pin refusal or the 11 P32-05 cells, build/vet/race clean, and the `st.live` lock change is `secMu`-consistent with no lock-order risk.

P32-06G PASS — /opt/data/tmp/probe123/P32/P32-06G_REVIEW.md · verdict PASS · sha 27513b7 · open: full-repo `go test ./...` not re-run (internal/server ~12-15 min, known relay flake); clause-4/5 surfaces remain for their units
