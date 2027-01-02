```
unit: P43-07
workflow: wf_probe1
milestone: P43 — TRANSFERS (owner 2027-01-01)
owner: orchestrator
reviewed_by: reviewer
verdict: PASS
verdict_sha_of_head: PENDING
content_commit: ec41b3e52195946c2697c6f82f223bcaa07cfee1
sha: ec41b3e52195946c2697c6f82f223bcaa07cfee1
```

**Commit:** PENDING

# P43-07 — CLOSE P43 (TRANSFERS: interruptible/resumable engine, blinking activity dot, all copies through transfers)

owner verbatim (2027-01-01, GR15): transfers must be interruptible and resumable; a blinking dot on the left
tab strip while any transfer is active; every copy in agent details is a transfer — no agent-detail copy path
bypasses transfers.

## Verification

| # | Check | Evidence (from disk) | Verdict |
|---|-------|----------------------|---------|
| V1 | every P43 unit closed with an artefact on disk | 14 units closed: P43-01_SPEC.md 31,841 B (spec, content db40d6d / record 706417a); P43-02_ENGINE.md 8,098 B (a2e9a24 / 8a4ae4f); P43-03_UI.md 5,738 B (0babd95 / 10c8aea); P43-03R_RETRY.md 5,210 B (4e61773 / 52d6fc7); P43-04_COPY_PATH.md 11,671 B (c63151f / c1367ca); P43-05_GATE.md 10,505 B (53b4fb3); P43-05R_FIX.md 9,437 B (be9d101 / 2fb41f6); P43-05G_GATE.md 10,670 B (740f036); P43-05S_SPEC_AMEND.md 6,399 B (086bdf8); P43-05H_FIX.md 8,532 B (aceba0c / d5581ff); P43-05J_GATE.md 10,111 B (46c4cd7); P43-06_DEPLOY.md 8,884 B (6332f69); P43-08_DOCS.md 4,592 B (ec41b3e); P43-07 this close | PASS |
| V2 | owner ask (1) transfers interruptible + resumable | P43-02 engine; P43-03R retryable AGENT_GONE resume; P43-05R F1/F2; P43-05S spec amendment + P43-05H truncate-to-AckedOffset preflight; P43-05J gate PASS at 46c4cd7: built-binary L1 PASS, L2 3/3, L3 2/2 killed mid-flight with the part ahead of the durable acked offset -> interrupted -> resume -> done, sha256_done == source == remote; old-agent be9d101 fallback live | PASS |
| V3 | owner ask (2) blinking dot on the left tab strip while a transfer is active | P43-03 UI (Transfers page state/actions + sidebar blinking activity dot, tokens, one poller); P43-05 gate carried S1 PASS (amber dot active / none idle screenshots); served bundle at P43-06 carries `nav-activity-dot` and `transfer-blink` keyframes; /api/v1/transfers/activity registered | PASS |
| V4 | owner ask (3) no agent-detail copy path bypasses transfers | P43-04 copy path: FilesTab upload picker -> createTransfer, raw upload Idempotency-Key dedupe, 126 vitest PASS; P43-05J carried copy-path cell PASS (files 201 -> transfer -> done, sha match); P43-01 spec copy-path inventory X1-X4 exclusions unchanged | PASS |
| V5 | reviewer gate on the built head | P43-05J PASS (reviewed_by reviewer, record 46c4cd7, code aceba0c): A/G/W/L/S per-item table, L1/L2/L3 re-measured on the built binary, carry-forward rows citing 740f036; suites 52 PASS/0 FAIL/1 SKIP server + 2 cmd + 4+4+2 P43_05H + vitest 24 files/126 tests; build/vet/npm build 0 | PASS |
| V6 | deployed on both hosts | P43-06 (record 6332f69, build 46c4cd7, Semver 1.21.0): OVH CT100 operator-op01-probe-1-v12014 /app/probe sha effcc377… PROBE v1.21.0 (compose backup bak-p43-06); radxa probe-radxa-v12014 sha ae2cb286… PROBE v1.21.0 (old renamed probe-radxa-v12014-p4306pre); rollback recorded | PASS |
| V7 | live proof on the deployed server | P43-06: 24 MiB upload to radxa via deployed OVH, `xfer-1798889184702439498` interrupted at acked 262,144 -> state interrupted -> /resume 200 -> done attempt 2, sha256_done == source == remote `306b3bce…`; second run `xfer-1798889017041321772` same; activity 0/0/0 at rest | PASS |
| V8 | docs + knowledge (G-KNOWLEDGE-CLOSE) | P43-08 at ec41b3e: CHANGELOG [1.21.0] - 2026-01-02 (P43 entries + deploy line), README Transfers section, new docs/TRANSFERS.md, internal/version/version.go Semver 1.20.18 -> 1.21.0, Makefile VERSION 1.21.0; PROBE_UPGRADE KNOWLEDGE.md / PROJECT_STATE.md / HANDOVER.md brought current incl. the P48 known bug + workaround; go build 0; version tests PASS; built `--version` PROBE v1.21.0 | PASS |
| V9 | head and what ships | head ec41b3e (P43-08 record, pushed, UNPUSHED=0, worktree clean == origin/main); deployed build 46c4cd7 built with ldflags Semver=1.21.0 | PASS |

## LEGACY + STRUCTURE

- Deleted paths in the milestone window: `git log --diff-filter=D --name-only 0abe7d2..HEAD` lists `web/dist/assets/index-B1aJD7XA.js`, `web/dist/assets/index-Booq8t7_.css`, `web/dist/assets/index-C8s5wcH2.js` — hashed build outputs superseded by the re-hashed dist bundles of P43-03/P43-04; no source, test or config path was removed.
- Structure: the repo documents the new subsystem in `docs/TRANSFERS.md` (P43-08) beside README.md, DESIGN.md, docs/RELEASE-PROTOCOL.md, docs/SECURITY.md, docs/TUNNEL-OPERATIONS.md — coherent with the existing docs layout. Debt named (carried from P41/P42, not booked): no ARCHITECTURE.md in the repo covering the server/agent layers.
- Kept on purpose: the pre-P43 transfer helper paths the engine superseded (spec X1-X4 exclusions) stay as written in P43-01; the P43-05S amendment text refers to the fix as "P43-05T" — the board id is P43-05H, noted in the P43-05H record.

## DOCS:

- CHANGELOG.md — `## [1.21.0] - 2026-01-02` with the P43 Added/Changed entries and the v1.21.0 deploy line (P43-08, ec41b3e).
- README.md — Version v1.21.0, `## Transfers (v1.21.0+)` section linking docs/TRANSFERS.md.
- docs/TRANSFERS.md — new reference: model, state table, resume preflight (incl. the P43-05G F3 lesson), API table, WebUI actions + dot.
- internal/version/version.go + Makefile — Semver / VERSION 1.21.0.
- /opt/data/projects/PROBE_UPGRADE/KNOWLEDGE.md, PROJECT_STATE.md, HANDOVER.md — brought current incl. P48 known bug.

## Open items

- P48 known bug (next milestone): TLS-mode restart does not dial default_peers, and peer listen ":7701" collides with the server --addr -> EADDRINUSE loop. After the P43-06 radxa restart the peer was re-armed with PUT /api/v1/peers/radxa (link_state connected). Fix booked as P48 (now read as v1.21.1, P48-01 bumps version.go).
- No agent-kill variant was run on the deployed host: the radxa transfer agent is the radxa server process (a kill = restart + re-arm); the agent-kill path is covered on the built binary by the P43-05J L2 3/3 runs.
- Download-leg truncate is unit-tested only (P43-05J note).
- Field state observed at P43-06 and not caused by P43: dietpi-arr has dialled OVH directly since 2027-01-01T18:45Z (relayed child relay/fwd-srv-073dd2f8/dietpi-arr inactive); gorproxmox-443 absent from the registry.
- L1-L3 use SIGKILL/SIGSTOP on host processes, not docker restart (P43-05J limit note).

## Review basis

The close record was composed by the orchestrator lane. The acceptance rests on the reviewer's own gate
P43-05J (`/opt/data/tmp/probe123/P43/P43-05J_GATE.md`, reviewed_by reviewer, verdict PASS at 46c4cd7,
code aceba0c) on the built head, the deployed proof P43-06 (record 6332f69) and the docs P43-08 (ec41b3e).

## Milestone

P43 closes: 14 units closed (P43-01, P43-02, P43-03, P43-03R, P43-04, P43-05, P43-05R, P43-05G, P43-05S,
P43-05H, P43-05J, P43-06, P43-08, P43-07).
