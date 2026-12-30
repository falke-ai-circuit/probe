# P39-06 — CLOSE P39 (probe UI unification + radxa as a server)

unit: P39-06
owner: orchestrator
workflow: wf_probe1 / P39
measured: 2026-12-30T22:45Z (lane-run)
verdict: PASS
verdict_sha_of_head: 38daa7d

## Verification

| # | Check | Evidence | Verdict |
|---|-------|----------|---------|
| V1 | P39-01 spec on disk | /opt/data/tmp/probe123/P39/P39-01_RADXA_SERVER.md 21,407 B, commit 468ab39, verdict table A1-A4 MET | PASS |
| V2 | P39-02 implementation + suites | P39-02_RADXA_IMPL.md 10,310 B, commit 39e95d9 — `server_role` on relay registration (mux.go:164, relay.go:482, relay_ws.go:41), topology_identity.go:675-677 types a server-role relay as `type=server`, mergeProof widened :317/:351; go build 0, vet 0, relay 28.119s, server 549.176s, vitest 14 files/85 tests | PASS |
| V3 | P39-03 UI unification | P39-03_UI_UNIFY.md, commit 543e384 — ANCHOR M13-01 tokens, single `:root` font block (web/src/index.css:104-106), 16 native selects → StyledSelect, p39_03_ui_unify.test.ts U1 PASS, vitest 89 pass | PASS |
| V4 | P39-04 favicon + P39-05 gate | P39-04_FAVICON.md 5,494 B, commit 89942b6 — 6 ANCHOR assets, favicon.ico sha ea3ea9fa, /favicon.ico 200 image/vnd.microsoft.icon 8025 B, build 0 (1823 modules), vitest 15 files/89 tests; P39-05_GATE.md verdict PASS at 0d70c538 with 4 numbered user-journey steps on the built binary | PASS |
| V5 | P39-07 host cutover (radxa as server) | P39-07_CUTOVER.md 8,510 B, commit 5aa5235 — OVH amd64 sha 6d2f8762, radxa arm64 sha 4d002fcd, T2 systemctl stop/disable radxa-e54c-agent, T3 DELETE /api/v1/agents/radxa-e54c, peer PUT listen :7701 → type=server, A-P1..A-P4 PASS, dietpi-arr exec exit 0 | PASS |
| V6 | P39-08 host cutover (UI) | P39-08_CUTOVER_UI.md 4,564 B, commit 57e5afa — 0d70c53 binary on OVH (sha b441e82b) + radxa (sha 0f17aa25), live /favicon.ico 200 image/x-icon 8025 B (was text/html 445 B), assets index-C49pRtEk.js 371594 B, radxa type=server with dietpi-arr child, exec exit 0 | PASS |
| V7 | Every P39 unit closed on the board | STATE.json: P39-01,02,03,04,07,05,08 closed; P39-06 this close | PASS |
| V8 | Docs updated | CHANGELOG.md Unreleased — two Added bullets (radxa as server P39-01/02/07; UI unified + favicon P39-03/04/08) | PASS |

## DOCS:

- CHANGELOG.md — Unreleased ### Added: "Radxa runs as a server, not a client" (P39-01/02/07) and "UI unified on the ANCHOR M13-01 design tokens" (P39-03/04/08).

## LEGACY + STRUCTURE

- Legacy path retired: the `radxa-e54c` probe-relay client (systemd `radxa-e54c-agent.service`) stopped and disabled, agent record `DELETE /api/v1/agents/radxa-e54c` (P39-07 T2/T3). Rollback documented: `systemctl enable --now radxa-e54c-agent`.
- Remaining mentions of `radxa-e54c` in the tree: historical review records only (`reviews/P20-03_*.md`) — KEEP (audit record, not a live path).
- Structure: no new dead path introduced by P39; the relay server_role path is typed by `topology_identity.go` and folded by `mergeProof`, and the web layout keeps the non-root server peer plus the root `server` id. COHERENT.
- Carried forward, not P39 scope: live OVH previously served pre-P39-03/04 UI (P39-05 N1) — closed by P39-08 (deployed 0d70c53).

## Suites (quoted at the gate head 0d70c538, P39-05)

- vitest 15 files / 89 tests pass (43.69s)
- go test ./internal/server -run TestP39_01 ok 0.038s
- go build ./cmd/probe — exit 0

## Open items

- radxa restart needs peer re-arm `PUT /api/v1/peers/radxa {"listen":":7701"}` + dietpi probe-client restart to re-register the relayed child (P39-07/P39-08 note).
- radxa `:7701` peer-listener EADDRINUSE attempts (P39-07 note): peerManager retries a downstream listener after re-arm.

P39-06 PASS — /opt/data/tmp/probe123/P39/P39-06_CLOSE.md · head 38daa7d · suites vitest 15/89 (43.69s), go TestP39_01 ok 0.038s, build 0 · open: radxa restart needs peer re-arm + child re-register
