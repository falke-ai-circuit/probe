# P32-09G — RE-GATE of P32-09F (F1/F2/F3 rework) at d7c2d1b

```
unit: P32-09G
workflow: wf_probe1
milestone: P32 — ADVERSARIAL GATE re-gate
owner: reviewer=REGATE-ADVERSARIAL-GATE
reviewed_by: reviewer
verdict: FIX-FIRST
verdict_sha_of_head: d7c2d1b (base dbc3df5; 7 files, +310/-7)
graded: d7c2d1b · prior gate P32-09 head dbc3df5 (code c2368bc)
repo: /opt/data/workspace-operative/probe (branch main)
worktree: /opt/data/tmp/probe123/wt-p32-09g @ d7c2d1b (clean), GOROOT=/opt/data/sdk/go1.23.12, GOFLAGS=-mod=vendor
measured: 2026-12-27
```

SHAPE: the commit touches `internal/protocol/admission_refusal.go` (+9: `IsPeerRefusalCode`, prefix `PEER_`, no combinator), `internal/agent/agent.go` (+25: `refusalEndsWalk` field, `clearRefusalEndsWalk()` call in the non-refusal branch, PEER_ branch in `policyRefusalLine`, latch set in `handleCommand`), `internal/agent/walker.go` (+25/-1: `advanceOnFailure` reads `refusalEndsWalkActive()`, cleared in `setActiveCandidate`), `internal/agent/agent_sec.go` (+6/-1: pin guard on the named sealed refusal), `internal/agent/p3206_pins_test.go` (+31/-5: `silentOnce` rig), `internal/agent/p3209f_rework_test.go` (+204: three cells), `README.md` (+10). `SHAPE reuse internal/agent/walker.go:advanceOnFailure` — one predicate, both hop sites (`agent.go:652`, `:761`); `SHAPE reuse internal/protocol/admission_refusal.go:IsPeerRefusalCode` (prefix classifier, per design P1: no `IsRefusalCode` combinator). No parallel helper added.

## Re-measured at d7c2d1b (my own commands)

```
$ go build ./...        BUILD=0
$ go vet ./...          VET=0
$ gofmt -l <6 touched .go files>   (empty)
$ git show --stat d7c2d1b → 7 files, +310/-7   (README +10, agent.go +25, agent_sec.go +6/-1,
    p3206_pins_test.go +31/-5, p3209f_rework_test.go +204, walker.go +25/-1, admission_refusal.go +9)
    → matches P32-09F_REWORK.md's stated 7 files +310/-7
$ go test ./internal/agent -run TestP3209F -count=1 -v
    3 PASS / 0 FAIL  (F1 1.20s · F2 1.21s · F3 5.08s)
$ go test ./internal/agent ./cmd/probe ./cmd/probe-client ./internal/server -run 'TestP320[456789]' -count=1 -v
    41 PASS / 0 FAIL   (internal/agent 23 [P3204 6, P3205 5, P3206 4, P3207 5, P3209F 3],
                        cmd/probe 10, cmd/probe-client 7, internal/server 1)
$ go test -race ./internal/agent -run 'TestP3209F|TestP3206|TestP3205' -count=1
    ok internal/agent 11.736s
```

Logs: `/opt/data/tmp/probe123/P32/p3209g_{build,vet,f,m*.log,race}.log`.
Full `go test ./...` was NOT run (server package 757-900s, load-flaky) — as the brief allows.

## F1 closed at d7c2d1b

- `internal/protocol/admission_refusal.go:99` `IsPeerRefusalCode(code) { return strings.HasPrefix(code, "PEER_") }`; `IsTerminalRefusalCode` (`:119`) unchanged — still `strings.HasPrefix(code, "E2E_") || code == CodeAgentRouteIDMismatch` → D-10 respected, no widening.
- `internal/agent/agent.go:1085` PEER_ branch inserted AFTER the terminal branch (`:1073`) and BEFORE the `!IsForwardRefusalCode` guard (`:1089`) — placement as design P1/P2 specifies; the FORWARD_* branch keeps its limit/current line.
- `TestP3209F_F1_PeerRefusalFrameDoesNotHop` PASS at d7c2d1b (cand0 dials 1, cand1 dials 0, hops 0, `PolicyRefusal()==PEER_ADMITTED_DENIED`, `[policy] refusal: PEER_ADMITTED_DENIED` in the log).
- Mutation M-F1 (delete the PEER_ branch, `agent.go:1085-1088`) → `--- FAIL: TestP3209F_F1_PeerRefusalFrameDoesNotHop` at `p3209f_rework_test.go:52: PEER_ADMITTED_DENIED on candidate 0 advanced the walk: candidate 1 dialled 1 times, want 0`. Cell bites; restored with `cp`.

## F2 closed at d7c2d1b (the reported path)

- Latch: set in `handleCommand` at `agent.go:1137` on a classified refusal frame; read by `advanceOnFailure` at `walker.go:321` via `refusalEndsWalkActive()`; cleared at `walker.go:298` (`setActiveCandidate`, index change) and at `agent.go:731` (the `!refused` branch, comment "the peer admitted it").
- `TestP3209F_F2_RefusalLatchPersistsOverLaterTransportFailure` PASS (cand0 refusal, then listener closed → cand1 dials 0, hops 0).
- Mutation M-F2 (`advanceOnFailure` back to `if refused {`) → `--- FAIL: TestP3209F_F2_...` at `p3209f_rework_test.go:135: after FORWARD_AGENT_REVOKED + candidate 0 unreachable, candidate 1 dialled 1 times, want 0 (the refusal latch did not persist)`. Cell bites; restored.
- **Residual path — see F1 (this review), blocking.**

## F3 closed at d7c2d1b

- `internal/agent/agent_sec.go:710` guard `if posture == AgentSecRequire || strings.TrimSpace(a.activeTarget().Pin) != ""` on the NAMED-sealed-refusal branch only; the silent-peer (no answer) branch above (`:693-698`, fallback at `:720`) still returns `errFallbackPlaintext` for `dual` → old-server compatibility intact.
- `TestP3209F_F3_DualPinnedRefusalFailsClosed` PASS: dual, cand0 pinned to k1a, peer answers k1b → typed `*SealedRefusal{PEER_SEC_REQUIRED}`, cand0 conns 1 (no plaintext re-dial), cand1 conns 0.
- Mutation M-F3 (guard back to `if posture == AgentSecRequire`) → `--- FAIL: TestP3209F_F3_...` at `p3209f_rework_test.go:177: ... cand0 conns=2 cand1 conns=1`. Cell bites; restored.
- Silent-peer per-candidate fallback measured intact (see N2 probe): dual + pinned, peer silent → plaintext fallback, map `unsupportedFor[urlA]=true` only, peer B seals with its own pin.

## Claim 4 non-regression at d7c2d1b

`TestP3208_*` 3 PASS (server read `agent_metrics`, embedded configB64 hops on both readers), `TestP3207*` 12 PASS, `TestP3204/05/06` 15 PASS (agent+cmd), hop line unchanged (still `[failover] hop=%d … trigger=transport … revocation_state=%s err=%q`), failover_hops counter and sensor read intact; `-race` ok. No silent hop regression in the measured cells. Complete `go test ./internal/server ./cmd/probe ./cmd/probe-client` was not run — only the `TestP320[456789]` selection, per the brief.

## Ruling on the p3206 rig change (item 5)

`DualRefusalDoesNotLeakAcrossCandidates` now drives the SILENT-peer path (`silentOnce`) instead of `refuseOnce`. Legitimate adaptation, not a hidden regression:
- The per-candidate `unsupportedFor` map still works: my probe (dual, cand0 pinned+silent, cand1 pinned+healthy) read `a.agentSec().unsupportedFor` after 1.5s → `entries=1 urlA=true urlB=false; peerA conns=2, peerB conns=1, peerB hellos=1` — the exception stays with the candidate and peer B still does its own sealed handshake against its own pin (the property the cell exists to test).
- On a NAMED refusal the guard returns BEFORE `st.unsupportedFor[candURL] = true` (`agent_sec.go:714-717`), so a pinned candidate that refuses is re-offered on the next reconnect rather than being marked unsupported and skipped — consistent with F3 (fail closed, keep the pin binding).

## FINDING (blocking)

### F1 — the walk-ending latch is lifted by ANY session that ends without a refusal frame, including one the peer never admitted; a refusal on candidate 0 is followed by a hop to candidate 1

`internal/agent/agent.go:726-732`:
```go
refused, terminal := a.takePolicyRefused()
if !refused {
    // P32-09F F2: this session carried no policy refusal — the peer
    // admitted it, so a walk-ending latch from an earlier refusal is
    // lifted (design §2.3).
    a.clearRefusalEndsWalk()
}
```
`handleConnection` returning without a latched refusal does NOT mean the peer admitted the session: it also returns when `writeRegistration` fails or the read loop dies at transport (`unexpected EOF`, a peer that accepts the upgrade and closes at once). In that case `clearRefusalEndsWalk()` runs on the drop path and the next `advanceOnFailure(false, errSessionDropped)` sees `ClassifyDialFailure = failureTransport` → the walk advances, one iteration after the refusal.

Measured (probe in `internal/agent`, not committed; cand0 = server that answers the FIRST hello with `FORWARD_AGENT_REVOKED` and then accepts every later connection and closes it at once with no frame; cand1 = hold-open peer):

```
PROBE-HALFOPEN: cand0 dials=2 cand1 dials=1 FailoverHops=2
[policy] admission refused: FORWARD_AGENT_REVOKED — agent revoked (p3209g) ... refused by policy, not a handshake/auth/TLS failure
[failover] hop=1 agent=p3205-agent from_index=0 to_index=1 from=ws://127.0.0.1:45685/ws to=ws://127.0.0.1:40867/ws trigger=transport attempts=0 revocation_state=unconfirmed err="session dropped (transport)"
```

So a revoked agent whose refusing candidate then half-fails (accepts the socket, closes without a frame — not an admission) hops to candidate 1 and registers there. This is the same invariant P32-09 F2 named ("a refusal on candidate i ends the walk at candidate i") failing after one extra loop; the rework's own comment says "the peer admitted it", which the measurement contradicts.

Also unpinned by any cell: mutation M_CLEAR (delete the `if !refused { clearRefusalEndsWalk() }` block at `agent.go:727-732`) leaves all three `TestP3209F_*` cells GREEN (`ok internal/agent 8.257s`) — the clear path has no falsifier.

README.md (+10) states: "A `PEER_*` refusal frame (`PEER_ADMITTED_DENIED`, `PEER_SEC_REQUIRED`) is a policy refusal: the walk ends at that candidate, it never advances to the next server." False while F1 holds.

**Minimal fix:** lift the latch only on evidence of admission — e.g. a bool set inside `handleConnection` when the first server frame is read after registration (or after `writeRegistration` succeeds and the read loop stays alive), and clear from there; do not clear on the generic "returned without refusal" path. Keep `setActiveCandidate`'s clear as is. Needs a cell: cand0 refusal → cand0 answers the next dial with an immediate close (no frame) → cand1 dialled 0, hops 0, `[failover] hop=` absent. Update the README sentence once F1 holds.

## Notes (non-blocking)

- N1 — F3's fail-closed path makes `runOutbound` return the `*SealedRefusal` (the agent process exits) rather than retrying the candidate with backoff; that is the pre-existing `require` failure mode (`agent.go:700-709` FAIL CLOSED), now shared by `dual` + pin. Consistent with the gate's F3 ruling; worth one line in the operator docs (a pin mismatch under dual now stops the agent instead of falling back).
- N2 — `handleCommand` sets the latch only on frames it parses as refusals via `policyRefusalLine`; a `PEER_*` code arriving while E2E is on (`IsTerminalRefusalCode` → E2E_ only) is classified through the PEER_ branch — order terminal → peer → forward is correct.
- N3 — `TestP3205_PolicyRefusalStopsWalk` frame subtest remains vacuous (terminal 30s floor vs 1.2s sleep) — carried from P32-09 N1, not newly introduced; the P3209F F1 cell now covers the frame path with the non-terminal family.
- N4 — `docs/` README wording "and that per-candidate exception stays with that candidate" is accurate (measured, N2 map probe); the pin-refusal sentence "never falls back to plaintext" is accurate at d7c2d1b.

## VERDICT

**FIX-FIRST** — F1 and F3 are genuinely closed at d7c2d1b (placement, D-10 non-widening, silent-peer fallback intact, mutations M-F1/M-F2/M-F3 all red, rig change legitimate and per-candidate map measured). The F2 fix closes the "listener gone" path only: the latch is cleared on any session that returns without a refusal frame — including a non-admitted, immediately-closed session — and the walk then hops after a refusal (measured). One blocking finding, F1, with a minimal fix and a missing cell.

P32-09G FIX-FIRST — /opt/data/tmp/probe123/P32/P32-09G_REVIEW.md · sha d7c2d1b · suite build 0 / vet 0 / P3209F 3 PASS / regressions 41 PASS / -race ok / M-F1,M-F2,M-F3 red · open: F1 refusal latch cleared on a non-admitted session → hop after FORWARD_AGENT_REVOKED when candidate 0 half-closes (agent.go:727-732)
