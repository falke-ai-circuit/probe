# P32-09J — RE-GATE of P32-09H (rework closing the P32-09G residual F1) at 27a513c

```
unit: P32-09J
workflow: wf_probe1
milestone: P32 — ADVERSARIAL GATE re-gate (residual F1)
owner: reviewer=REGATE-RESIDUAL-F1
reviewed_by: reviewer
verdict: PASS
verdict_sha_of_head: 27a513c (base 179e02a; 3 files, +182/-7)
graded: 27a513c85e66ce2d876b8d1f086570094dc8db86
prior gate: P32-09G FIX-FIRST, F1 = refusal latch cleared on a non-admitted session (agent.go:727-732 at d7c2d1b)
repo: /opt/data/workspace-operative/probe (branch main)
worktree: /opt/data/tmp/probe123/wt-p32-09j @ 27a513c (clean), GOROOT=/opt/data/sdk/go1.23.12, GOFLAGS=-mod=vendor
measured: 2026-12-27
```

SHAPE: `SHAPE reuse internal/agent/agent.go:policyRefusalLine` — the latch is still set only by the refusal classifier (`agent.go:1172`) and read only by `advanceOnFailure`; the change adds an admission-evidence bool (`policyAdmitted`, `agent.go:324`) set once per socket in the existing read loop (`agent.go:905`), reset at dial (`agent.go:725`), consumed by `takePolicyAdmitted` (`agent.go:1140-1146`), gating the existing `clearRefusalEndsWalk` (`agent.go:743-746`). No new helper function besides the 4-line consumer; no parallel walker.

## Re-measured at 27a513c (my own commands)

```
$ git show --stat 27a513c → README.md +6/-2 · internal/agent/agent.go +47/-5 · internal/agent/p3209h_rework_test.go +136
    3 files changed, 182 insertions(+), 7 deletions(-)   — matches P32-09H_REWORK.md (sha f6a63301c356…) exactly
    p3206_pins_test.go NOT touched (git show --stat lists 3 files only)
$ go build ./...        BUILD=0
$ go vet ./...          VET=0
$ gofmt -l internal/agent/agent.go internal/agent/p3209h_rework_test.go internal/agent/p3209f_rework_test.go
          internal/agent/p3206_pins_test.go internal/agent/agent_sec.go internal/agent/walker.go
          internal/protocol/admission_refusal.go      → empty
$ go test ./internal/agent -run 'TestP3209[FH]' -count=1 -v
    5 PASS / 0 FAIL   (P3209F 3 + P3209H 2), ok internal/agent 10.668s
$ go test ./internal/agent ./cmd/probe ./cmd/probe-client ./internal/server -run 'TestP320[456789]' -count=1 -v
    43 PASS / 0 FAIL
      P3204 14, P3205 5, P3206 4, P3207 9, P3207F 3, P3208 3, P3209F 3, P3209H 2
      ok internal/agent 18.684s · cmd/probe 4.998s · cmd/probe-client 4.996s · internal/server 2.068s
$ go test -race ./internal/agent -run 'TestP3209[FH]|TestP3206|TestP3205' -count=1
    ok internal/agent 13.750s
```

Logs: `/opt/data/tmp/probe123/P32/p3209j_{build,vet,cells,reg,race,probe,mclear,mold,mset}.log`.
Full `go test ./...` was NOT run (server package 757-900s, load-flaky; P3109/P3176 timeouts under full-suite load — recorded in 09H artefact) — as the brief allows.

## 1 — Residual F1 closed (independent probe, not the coder's cell)

Probe written in `internal/agent`, run, removed (tree clean afterwards). cand0 = first connection answers `FORWARD_AGENT_REVOKED`, later connections either close at once with NO frame (mode "") or send one benign `{"type":"ping"}` frame then close (mode "frame"); cand1 = hold-open peer.

```
PROBE mode="":      cand0 dials=1808 cand1 dials=0 hops=0
  only line: [policy] admission refused: FORWARD_AGENT_REVOKED — agent revoked (p3209j) …; refused by policy, not a handshake/auth/TLS failure
  NO [failover] hop= line
PROBE mode="frame": cand0 dials=2 cand1 dials=1 hops=2
  [failover] hop=1 … from_index=0 to_index=1 … trigger=transport … revocation_state=unconfirmed err="session dropped (transport)"
  [failover] hop=2 … from_index=1 to_index=0 … trigger=transport … err="session dropped (transport)"
```

At d7c2d1b the same probe (mode "") gave cand0 dials=2, cand1 dials=1, FailoverHops=2, hop=1 0→1. At 27a513c the non-admitted half-close no longer lifts the latch; an admitted session (server frame read) still lifts it, and the following transport drop hops — both directions measure as designed.

Code path verified in source:
- `agent.go:324` `policyAdmitted bool` (a.mu-guarded).
- `agent.go:723-725` reset to false per connection inside the `a.mu` block before `handleConnection` — no carry-over between loops.
- `agent.go:893-907` `sawFrame` set on the FIRST `ReadMessage` success on the registered socket; `a.policyAdmitted = true` under `a.mu`. A socket that closes before any frame returns at `:896-899` with the bool still false.
- `agent.go:743-746` `if admitted := a.takePolicyAdmitted(); admitted && !refused { a.clearRefusalEndsWalk() }` — the old unconditional `if !refused { clear }` is gone (`git diff 179e02a 27a513c` shows it removed at the same site).
- `agent.go:1140-1146` `takePolicyAdmitted()` locks, reads, zeroes — consumed exactly once per loop.
- `walker.go:298` index change (`setActiveCandidate`) still clears; `walker.go:350` `clearRefusalEndsWalk`.
- latch set: `agent.go:1172` (`refusalEndsWalk = true` under `a.mu` when `policyRefusalLine` matches).
- refusal beats admission: a refusal frame also sets `sawFrame`→`policyAdmitted=true`, but `refused` is true on that loop, so the clear is skipped (`!refused` guard). No path clears a fresh refusal.

## 2 — Clear path is pinned (M_CLEAR, M_OLD, M_SET — all red, all restored)

```
M_CLEAR  (delete the `if admitted := a.takePolicyAdmitted(); admitted && !refused { a.clearRefusalEndsWalk() }` block)
  → FAIL TestP3209H_AdmittedSessionLiftsLatch (4.01s)
    p3209h_rework_test.go:129: after an ADMITTED session on candidate 0 dropped, the walk never advanced to candidate 1 (hops=0)
M_OLD    (restore the old `if !refused { a.clearRefusalEndsWalk() }`)
  → FAIL TestP3209H_F1_NonAdmittedSessionDoesNotLiftLatch (1.50s)
    p3209h_rework_test.go:89: a non-admitted (no-frame) session on candidate 0 lifted the refusal latch: candidate 1 dialled 1 times, want 0
M_SET    (delete `a.refusalEndsWalk = true` at agent.go:1172)
  → FAIL TestP3209H_F1_NonAdmittedSessionDoesNotLiftLatch (1.50s)
    p3209h_rework_test.go:89: … candidate 1 dialled 1 times, want 0
```

Each restored with `cp` from a pre-mutation copy; `git status --porcelain` → 0 after.

## 3 — F1/F2/F3 from P32-09F still hold

`TestP3209F_*` 3 PASS at 27a513c (F1 1.20s, F2 1.21s, F3 6.56s). `internal/agent/agent_sec.go` and `internal/agent/p3206_pins_test.go` are NOT in `git show --stat 27a513c` → the F3 pin guard (`agent_sec.go:710`) and the silent-peer dual fallback (`agent_sec.go:698/:720`) are byte-identical to d7c2d1b; the `silentOnce` rig is untouched.

## 4 — Claim 4 non-regression

Hop line text unchanged (8 `[failover] hop=` lines in the regression log; e.g. `… hop=1 agent=p3205-agent from_index=0 to_index=1 from=… to=… trigger=transport attempts=1 revocation_state=unconfirmed err="dial: read tcp …: i/o timeout"`); `TestP3208_ServerSensorReadSeesFailoverHops` PASS → `server read agent_metrics payload: map[failover_hops:1 messages_received:1 messages_sent:1 reconnects:1 uptime_seconds:2]`; `TestP3208_ProbeConnect/ProbeClient_EmbeddedConfigServersHops`, `TestP3207*` 12 PASS, `TestP3206` 4 PASS, `TestP3204` 14 PASS, `TestP3205` 5 PASS.

## 5 — README sentence (+6/-2, README.md:111-120) is now true

Read against the code: "the walk ends at that candidate and does not advance to the next server, even if that candidate then becomes unreachable — a socket that closes before the peer sends any frame is not an admission and does not lift the latch. The latch is lifted only by a session the peer admitted (a server frame read) or by the candidate index changing." → matches `agent.go:893-907` (first frame read = admission), `agent.go:743-746` (`admitted && !refused`), `walker.go:298` (index change), and my probe (no-frame close → hops 0; frame then drop → hop). The "unreachable" case is the F2 cell.

## Notes (non-blocking)

- N1 — `TestP3209F_F1` / `TestP3209H_F1` logs show the refusal retry rate: cand0 dials=1832 and 1808 in 1.5s (~1,200/s). Pre-existing (`P28-03` comment: the terminal floor covers `E2E_*`/`AGENT_ROUTE_ID_MISMATCH` only; `FORWARD_AGENT_REVOKED` is non-terminal → near-zero backoff). Not introduced here; if a refused candidate should not be hammered this is its own unit.
- N2 — "Admission = first frame read": a non-refusal error envelope (a code outside `policyRefusalLine`'s families: `E2E_*`, `AGENT_ROUTE_ID_MISMATCH`, `FORWARD_*`, `PEER_*`) sets `policyAdmitted`; since the clear also needs `!refused`, a non-refusal envelope therefore lifts the latch. Consistent with D-10's family definition; no code family observed outside it in the tree.
- N3 — P32-09 N1 (vacuous `TestP3205_PolicyRefusalStopsWalk` frame subtest: 30s terminal floor vs 1.2s sleep) remains; the P3209F_F1 cell covers the frame path.

## VERDICT

**PASS** — P32-09G residual F1 is closed by measurement: the latch is lifted only on admission evidence (a server frame read on the registered socket), the unconditional clear is gone, the field resets per dial, an admitted session still lifts it (hop after the following transport drop, by design), and a non-admitted half-close no longer hops (probe: cand1 dials 0, hops 0, no hop line). M_CLEAR, M_OLD and M_SET each redden a cell. P3209F 3 PASS, P3209H 2 PASS, TestP320[456789] 43 PASS / 0 FAIL, -race ok, build/vet 0, gofmt clean, `git show --stat` matches the 09H artefact (3 files +182/-7). Open: N1 refusal redial rate for non-terminal refusals (~1,200/s, pre-existing, own unit).

P32-09J PASS — /opt/data/tmp/probe123/P32/P32-09J_REVIEW.md · sha 27a513c · suite build 0 / vet 0 / P3209F+P3209H 5 PASS / regressions 43 PASS / -race ok / M_CLEAR,M_OLD,M_SET red · open: N1 non-terminal refusal redial rate ~1,200/s (pre-existing)
