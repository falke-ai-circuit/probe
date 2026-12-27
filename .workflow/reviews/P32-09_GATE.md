# P32-09 — ADVERSARIAL GATE before canary: P32-04..08 at c2368bc

```
unit: P32-09
workflow: wf_probe1
milestone: P32 — ADVERSARIAL GATE
owner: reviewer=ADVERSARIAL-GATE
reviewed_by: reviewer
verdict: FIX-FIRST
verdict_sha_of_head: c2368bcd42d1577d8ed725c4a6ffd5ee3ce68861
graded: c2368bcd42d1577d8ed725c4a6ffd5ee3ce68861 (base 86fbd1a; 3 files, +403/-0, tests only)
repo: /opt/data/workspace-operative/probe (branch main)
worktree: /opt/data/tmp/probe123/wt-p32-09 @ c2368bc (clean), GOROOT=/opt/data/sdk/go1.23.12, GOFLAGS=-mod=vendor
design: .workflow/architect/P32-02_DESIGN.md at 5c03a8f (ratified; P32-03J PASS)
measured: 2026-12-27
```

SHAPE: no production code is added by the graded commit — 3 new test files only. The units under gate: `internal/agent/walker.go` (walk + classification + hopTo), `internal/agent/targets.go` (`ResolveTargets`, `ResolveFailoverRevocation`, `ValidateSealedPins`), `internal/agent/agent_sec.go` (per-candidate pin + `unsupportedFor`), `internal/agent/agent.go` (latch, hop sites). `SHAPE reuse internal/agent/walker.go:hopTo` (sole `candIdx` mover — grep: assignments at `walker.go:130` out-of-range clamp and `:291` inside `setActiveCandidate`, whose only caller is `hopTo:280`); `SHAPE parallel` (pre-existing, not this commit): `cmd/probe/main.go:148,294,397` three anonymous supervisor-payload structs, still no `connectModePayload` (design §1.4/A25–A27 never landed; see N3).

## Re-measured at c2368bc (my own commands)

```
$ go build ./...                                                BUILD=0
$ go vet ./...                                                  VET=0
$ gofmt -l <the 3 new test files>                               (empty)
$ git show --stat c2368bc → 3 files, +403/-0 (145 + 146 + 112), tests only — matches P32-08_TELEMETRY.md
$ go test ./cmd/probe ./cmd/probe-client ./internal/server -run TestP3208 -count=1 -v
    3 PASS / 0 FAIL   (ok cmd/probe 2.527s · cmd/probe-client 2.469s · internal/server 0.146s)
$ go test ./internal/agent ./cmd/probe ./cmd/probe-client ./internal/server -run 'TestP320[4567]' -count=1 -v
    35 PASS / 0 FAIL  (P3204 14, P3205 5, P3206 4, P3207 12)
$ go test -race ./internal/server -run TestP3208 -count=1
    ok internal/server 1.248s
```

Logs: `/opt/data/tmp/probe123/P32/p3209_{p3208,reg,race}.log`.
P32-08 cells: 3 PASS (embedded configB64 `servers[]` on both readers, server-side `agent_metrics` read). Regressions 35 PASS. P32-08 artefact's counts reproduce; the commit is exactly what the artefact describes.

## Claim 1 — REFUSAL IS TERMINAL: **FAILS** (F1, F2)

Code path read at c2368bc:
- `ClassifyDialFailure` (`internal/agent/walker.go:52-77`) — 401/handshake, `*SealedRefusal`, TLS verify error = `failurePolicy`; everything else = `failureTransport`. OK for dial-time refusals.
- `agent.go:1052` `policyRefusalLine`: two branches only — `IsTerminalRefusalCode` (`:1059`, E2E_* + AGENT_ROUTE_ID_MISMATCH) and `IsForwardRefusalCode` (`:1067`, FORWARD_*). Nothing else; `grep -rn "IsPeerRefusalCode\|CodePeerAdmittedDenied" --include=*.go internal/agent cmd` → 0 hits; `grep -rn '"PEER_"' internal/agent cmd` → 0.
- `agent.go:747` drop site: `advanceOnFailure(refused, errSessionDropped)`; `agent.go:644` dial site: `advanceOnFailure(false, err)`; `walker.go:317` `advanceOnFailure` returns false on `refused`, single target, strict, non-transport.

### F1 (blocking) — PEER_ADMITTED_DENIED is classified by nobody; a PEER_* refusal frame HOPS

Design §2.1 P1/P2 and §6 P-rows require `protocol.IsPeerRefusalCode` (prefix `PEER_`) in `internal/protocol/admission_refusal.go` and a branch in `policyRefusalLine` inserted before the `IsForwardRefusalCode` guard (`agent.go:1067`), so `PEER_ADMITTED_DENIED` latches `refused=true` with ordinary refusal backoff (D-10). **Neither exists at c2368bc** — the P32-03F/H design rows never landed in P32-04..08 (git log over `internal/protocol/admission_refusal.go` since 5c03a8f: 0 commits).

Measured (my probe, `internal/agent` test, removed after the run): candidate 0 sends `{"type":"error","error":{"code":"PEER_ADMITTED_DENIED",...}}` on an upgraded socket and closes; candidate 1 holds open.

```
PROBE-PEER: cand0 dials=1 cand1 dials=1 FailoverHops=1 RevocationState="unconfirmed" PolicyRefusal()="",false
PROBE-PEER-LINE: [failover] hop=1 agent=p3207-agent from_index=0 to_index=1 ... trigger=transport attempts=0 revocation_state=unconfirmed err="session dropped (transport)"
PROBE-PEER-RESULT: PEER_ADMITTED_DENIED frame did NOT stop the walk — candidate 1 dialled 1
PROBE-PEER2: cand0 dials=1 cand1 dials=1 Connected=true RevocationState="unconfirmed"
```

The refusal frame is dropped on the floor by `policyRefusalLine` (`("",false)`), `PolicyRefusal()` is empty, the subsequent close is classified `transport`, and the agent registers on candidate 1. This is the gate's own words — "peer refused / admission" — failing: the refusal is not terminal and the agent hops to admission. D-10's rule (ordinary refusal backoff, not the 30s terminal family) is moot because the code is in no family at all.
**Fix:** as design §2.1 P1/P2: add `IsPeerRefusalCode(code string) bool { return strings.HasPrefix(code, "PEER_") }` to `internal/protocol/admission_refusal.go`, and insert in `policyRefusalLine` before `agent.go:1067`:
```go
if protocol.IsPeerRefusalCode(env.Error.Code) {
    return fmt.Sprintf("[policy] refusal: %s — %s; refused by policy, not a handshake/auth/TLS failure", env.Error.Code, env.Error.Message), true
}
```
plus a cell that a `PEER_ADMITTED_DENIED` frame on candidate 0 does not dial candidate 1.

### F2 (blocking) — the refusal latch is momentary: refusal on cand0 + cand0 unreachable → hop

`takePolicyRefused()` clears `policyRefused` (`agent.go:1081-1090`); the drop site passes it (`:747`), but hop site 1 (`agent.go:644`) hard-codes `advanceOnFailure(false, err)`. So after a policy refusal the walk holds only until the next dial fails at transport. Measured (probe): cand0 sends `FORWARD_AGENT_REVOKED`, then its listener is shut:

```
PROBE: cand0 dials=2 cand1 dials=1 FailoverHops=1 RevocationState="unconfirmed"
[failover] hop=1 ... trigger=transport attempts=2 revocation_state=unconfirmed err="dial: dial tcp 127.0.0.1:40379: connect: connection refused"
PROBE-RESULT: refusal followed by a transport failure ADVANCED the walk to candidate 1
```

Design §2.3 (ratified) says "a policy refusal on candidate i ends the walk at candidate i: the candidate index does not advance; the loop stays on candidate i"; the pseudo-code in §2.4 has the same `advanceOnFailure(false, err)` at hop site 1, so the tree matches §2.4 and contradicts §2.3 and the gate sentence "no hop to the next candidate". Under `strict` this cannot happen (`advanceOnFailure` returns false for strict — measured at 3678993, unchanged); under the default `degraded` it can.
**Fix (code):** persist the latch — a field set when `policyRefusalLine` latches (e.g. `refusalEndsWalk bool`), never cleared by `takePolicyRefused`, read by `advanceOnFailure` regardless of the `refused` argument. **Or** the design owner amends §2.3 (and the gate statement) to say a refusal ends the walk only until the refusing candidate fails at transport; the gate cannot pass the claim as written.

### Cell-strength note (N1)

`TestP3205_PolicyRefusalStopsWalk` "post-upgrade refusal frame" subtest passes **vacuously**: the frame it uses is `E2E_KEY_REQUIRED` (terminal → 30 s floor, `agent.go:766` `terminalRefusalBackoffFloor = 30s`) and the cell stops at 1.2 s while the agent is in that sleep. My mutation removing the `if refused { return false }` guard in `advanceOnFailure` left the cell GREEN (go test ./internal/agent -run TestP3205_PolicyRefusalStopsWalk → ok 2.409s). The P32-07 cell (`FORWARD_AGENT_REVOKED`, non-terminal) is the one that bites: the same guard removal was proven red there in P32-07G (M3) and all 12 TestP3207 cells PASS at c2368bc.

## Claim 2 — NO PIN DOWNGRADE: pin mechanics hold; **F3** on the §14.4 ruling

Re-measured: `TestP3206_*` 4 PASS (SwappedPinsNoConnectOnEither, HopVerifiesWithCandidate1Pin, HopCandidate1PinMismatchRefused, DualRefusalDoesNotLeakAcrossCandidates). `ResolveTargets` (`targets.go:110-180`) refuses a mixed pinned/unpinned list (`TestP3204_ResolveTargetsRefusals` subtest "mixed pinned and unpinned" PASS) and a conflicting pin. `serverPin()` (`agent_sec.go:279-300`) reads `activeTarget().Pin`; in `require` a pin mismatch is `*SealedRefusal{PEER_SEC_REQUIRED}` → `ClassifyDialFailure` = policy → no advance → exit (`agent.go:695-700`). Held for every candidate.

### F3 (blocking) — dual posture: a PINNED candidate whose sealed handshake fails the pin check is then dialled PLAINTEXT

Measured with the package's own fixtures (`p3206Agent`, `p3206StartPeer`): pin = k1a, server answers with k1b, posture `dual`, one candidate:

```
PROBE-DUALPIN: SecState="plaintext" conns=2 sec_hellos=1
[agent-sec] server REFUSED the sealed handshake: PEER_SEC_REQUIRED — server signature does not verify against the pinned K1 ...
[agent-sec] reconnecting plaintext in 12.928474ms (posture=dual; this session will be labelled plaintext)
```

A server that fails the pin check gets a plaintext registration (2 connections, `SecState=plaintext`). `agent_sec.go:705-715`: the `posture == AgentSecRequire` guard returns the refusal; any other posture (`dual`) sets `unsupportedFor[candURL]=true` and returns `errFallbackPlaintext` — so subsequent reconnects skip the offer for that candidate entirely (`agent_sec.go:655-668`).

**Ruling on the §14.4 open item:** the claim "NO PIN DOWNGRADE — a pinned candidate never opens a session that fails pin verification" is **falsified as written** under `dual`, and this blocks PASS. It is not introduced by P32-04..08 (design §3.1 sentence 3 and §14.4 explicitly keep "record unsupported, reconnect plaintext" for a refused sealed handshake), which is exactly why it must be ruled, not waved through: a pin exists to bind the peer's K1; a mismatch followed by a plaintext session makes the pin advisory on the only posture that is not already fail-closed. The design itself names the one-guard change ("refuse when `activeTarget().Pin != \"\"`").
**Fix:** in `openSealed`, on a *named refusal* (the `*SealedRefusal` branch, `agent_sec.go:700-715`), do not fall back when the active candidate carries a pin:
```go
if posture == AgentSecRequire || strings.TrimSpace(a.activeTarget().Pin) != "" {
    return nil, refusal
}
```
Keep the no-answer (silent-peer) fallback for `dual` as is (that is the design's old-server compatibility case). Plus a cell: dual + pinned candidate + wrong key → `SecState` stays `plaintext` and the agent does NOT register (conns == 1).

## Claim 3 — REVOKED AGENT CANNOT HOP TO ADMISSION: **FAILS via F1/F2**

- Knob: `failover_revocation` resolves `""`/`degraded` → hop allowed + `revocation_state=unconfirmed`; `strict` → `advanceOnFailure` returns false at both hop sites (`walker.go:324-326`) — measured at 3678993 (M2 red) and cells still PASS at c2368bc.
- Unknown value: exit 1 naming the value on `connect --config`, `probe-client --config`, `supervisor --config` (measured at 3678993) and now at the mgmt-API factory (P32-07F, re-measured by P32-07H at d1775ec: HTTP 400 naming `strcit`, `ok:false`, no mode started; `TestP3207F_*` 3 PASS at c2368bc).
- `FORWARD_AGENT_REVOKED` on a refusing candidate that stays reachable: latch → no advance, state not laundered (`TestP3207_RevokedRefusalNoAdvanceNoLaunder` 2 subtests PASS at c2368bc).
- **But** the two paths in F1 and F2 mean the sentence "revoked agent cannot hop to admission" does not hold: a `PEER_ADMITTED_DENIED` frame is unclassified and the agent reconnects to candidate 1 and **registers** (`Connected=true`, measured); and after a `FORWARD_AGENT_REVOKED` refusal the agent hops to candidate 1 as soon as candidate 0 becomes unreachable (measured). Admission itself is decided server-side — hopping cannot forge it — but the refusal-terminal invariant that is supposed to keep a refused agent out of the walk is broken on both paths.

## Claim 4 — NO SILENT HOP: HOLDS

- Single index mover: `hopTo` (`walker.go:272-281`) sets state under `a.mu`, calls `emitHop`, `setActiveCandidate` (`:286-292`), `publishFailoverState`. `candIdx` assigned only at `walker.go:130` (out-of-range clamp in `initCandidateStateLocked`) and `:291`.
- Hop line (`walker.go:355-356`): `[failover] hop=%d agent=%s from_index=%d to_index=%d from=%s to=%s trigger=transport attempts=%d revocation_state=%s err=%q` — carries from/to AND reason (trigger + err), plus revocation_state. Observed verbatim in the server cell run:
  `[failover] hop=1 agent=p3208-telemetry from_index=0 to_index=1 from=ws://127.0.0.1:44593/ws to=ws://127.0.0.1:36303/ws trigger=transport attempts=1 revocation_state=unconfirmed err="dial: unexpected EOF"`
- Counter: `agentFailoverHops.Add(1)` (`walker.go:342`) → `agent_metrics` key `failover_hops` (`sensors_agent.go:38`); status record fields `revocation_state`/`active_server`/`failover_hops` (`lifecycle/status.go:88-90`, omitempty; no-hop record keeps none — `TestP3207_NoHopStatusKeepsOmitempty` PASS).
- Falsifiers re-run by me at c2368bc:
  - M1 (`agentFailoverHops.Add(1)` removed in `emitHop`) → `TestP3208_ServerSensorReadSeesFailoverHops` FAIL: `p3208_telemetry_test.go:109: server read agent_metrics failover_hops = 0, want >= 1`.
  - M2 (the `log.Printf("[failover] …")` in `emitHop` removed) → `TestP3208_ProbeClient_EmbeddedConfigServersHops` FAIL: `p3208_embedded_servers_test.go:137: embedded configB64 with servers[] did not hop to candidate 1`.
  Both restored with `git checkout`; `git status --porcelain` → 0 lines.

## P32-08 evidence chain

- Embedded `configB64` carrying `servers[]`: `cmd/probe/connect.go:127-140` decodes into `ConfigFile` (has `Servers []agent.ServerTarget` at `:35`), `resolveConnectTargets` → `agent.ResolveTargets`; `cmd/probe-client/main.go:370-395` likewise (`Servers` at `:142`). Both cells PASS at c2368bc: candidate list `Connect candidates: 2 [...]` and the hop line `from_index=0 to_index=1 from=<cand0> to=<cand1>`.
- Server-facing read: `Server.forwardToAgentWithTimeout(name, TypeSensorRead, {Name:"agent_metrics"})` returned `map[failover_hops:1 ...]` (`p3208_telemetry_test.go:111`), after the agent hopped and registered on candidate 1 (`ActiveServer()==cand1`, `FailoverHops()>=1`).
- **Ruling on "surfaced server-side":** `forwardToAgent(TypeSensorRead)` is a sufficient surface for design §5 *as named at this head* — it is the path the flow command step (`flows_dispatcher.go:201`) and the task executor (`tasks.go:267`) use, and no HTTP sensor-read route exists (`api_v1.go:459-462` registers only GET/PUT sensor assignment and enable/disable). Accepted with the limitation named: a server operator cannot read `failover_hops` over the HTTP API at this head; it is reachable only through the agent-command forwarder. Not blocking; recorded as N2.

## Untouched by design (acceptable for this gate, with a canary consequence)

- Builder-side multi-target + embedded pins (D-7/A18/B11): `generateConfigB64` still emits one `"server"`; `-X main.configB64` injects that single-target blob. Ruling: acceptable as the design's stated scope (§14.3), and not one of the four claims — **but** it means a builder-embedded canary binary carries ONE target and never exercises the walker; the P32-08 cells prove the readers, not the builder.
- N3 (design landing gap, pre-existing): `cmd/probe/config.go` `ClientConfig` (`:54`) and the three supervisor payload structs (`main.go:148,294,397`) have no `servers[]`; `grep -rn 'json:"servers' --include=*.go cmd internal | grep -v _test` → only `cmd/probe/connect.go:35` and `cmd/probe-client/main.go:142` (plus an unrelated `server/servers.go:246`). So `probe supervisor --config` cannot express `servers[]` at all, and `connectModePayload` (design §1.4/A25–A27) does not exist. Out of this gate's four claims, but a canary fed through the supervisor config file cannot use the walker via config.

## VERDICT

**FIX-FIRST** — claim 4 (no silent hop) and the pin/per-candidate mechanics hold on my own measurement at c2368bc; claim 1 fails on two measured paths (F1 `PEER_ADMITTED_DENIED` unclassified → hop + plaintext registration on candidate 1; F2 refusal latch momentary → hop when the refusing candidate becomes unreachable), claim 2 fails on the §14.4 ruling (F3 dual + pinned candidate + pin mismatch → plaintext session), and claim 3 falls with F1/F2. Minimal fixes are named per finding.

P32-09 FIX-FIRST — /opt/data/tmp/probe123/P32/P32-09_GATE.md · sha c2368bc · suite build 0 / vet 0 / P3208 3 PASS / P3204-07 35 PASS / race ok · open: F1 PEER_* refusal family unclassified (design P1/P2 never landed) → PEER_ADMITTED_DENIED hops to candidate 1 and registers
