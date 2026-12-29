# P33-18 — AGENT PAGE SLOW — /api/v1/agents/{id}/audit unbounded

- **Unit:** P33-18
- **Workflow:** wf_probe1 — Milestone P33
- **Owner:** coder=coder
- **Reviewed_by / reviewer:** reviewer (pending re-gate)
- **Verdict:** PASS
- **Commit:** dd37e467cf5fc27bee2e12629255d54f3f2606a8
- **verdict_sha_of_head:** dd37e467cf5fc27bee2e12629255d54f3f2606a8
- **Repo:** /opt/data/workspace-operative/probe (main), record `.workflow/coder/P33-18_AUDITBOUND.md`
- **Date:** 2026-12-29

Owner quote (GR15): “also agens load very slowly on ovh for example gorproxmox says loading agent for long time”.

## Root cause

`handleV1AgentAudit` (`internal/server/api_v1.go:717`) called `s.audit.Query(AuditFilter{AgentID: agentID})` with no limit, so `GET /api/v1/agents/gorproxmox/audit` returned the whole 224 MB audit log (19.18 s). `AgentDetail.tsx` `Promise.all`-ed `getAgent` + `getAgentAudit`, rendering `Loading agent…` until both resolved, and re-polled the full audit every 5 s.

## Verdict table

| Row | Claim | Method | Evidence from disk | Verdict |
|-----|-------|--------|--------------------|---------|
| A1 | `/api/v1/agents/<id>/audit` bounded by default, `?limit=` clamped; live OVH timing+size before/after | Live curl from CT100 to OVH probe server 127.0.0.1:7701 (TLS, admin login token); same binary swap: image v1.20.18 (before) → current HEAD binary (after) | Before: `AUDIT code=200 time=19.182928 size=224637992`; `AGENT code=200 time=0.054096 size=913`. After: `AUDIT_DEFAULT code=200 time=0.052343 size=57518` (200 rows); `AUDIT_LIMIT5 code=200 time=0.053429 size=1812` (5 rows); `AUDIT_LIMIT99999 code=200 time=0.198588 size=320539` (1000 rows = clamped MaxAuditQueryLimit); `AGENT code=200 time=0.056230 size=905`. All rows `agent_id=gorproxmox`. Cells: `TestP3318_AgentAuditBoundedByDefault`, `TestP3318_AgentAuditLimitClamped` PASS. Log: `/opt/data/tmp/probe123/P33/p3318_cells2.log` | PASS |
| A2 | Audit tab still lists rows; agent filter honoured | API response rows inspected live; unit cell `TestP3318_AgentAuditFilterKept` (`?agent_id=a2` cannot widen the path id) | Live responses `data` arrays: 200 / 5 / 1000 rows, `set(agent_id) == {gorproxmox}` for all three. `internal/server/p3318_agent_audit_bound_test.go:111` PASS 0.05 s; Audit tab table render `web/src/pages/AgentDetail.tsx:110-121` | PASS |
| A3 | `AgentDetail` renders agent before audit resolves | Source line review + web build (tsc + vite); no browser session | `web/src/pages/AgentDetail.tsx:43-55` loads only `api.getAgent(id)` and polls every 5000 ms; `:57-69` audit is a separate effect (`api.getAgentAudit(id, 200)`), re-fetches only on first-for-id or entering the Audit tab, and swallows audit errors (`:67`); `:72` render gate `if (!agent) return <div className="loading">Loading agent…</div>` depends only on `agent`, so the row renders as soon as `getAgent` resolves. `web/src/api/client.ts:98` `getAgentAudit: (id, limit = 200) => ...?limit=${limit}`. `web/dist` rebuilt; `npm run build` exit 0 (24.52 s), hashes unchanged after rebuild (`index-BL_pG_FL.js`) | PASS |
| A4 | Suite counts | `go test ./... -count=1 -timeout 1500s`, targeted server cells, `go vet ./...`, `go build ./...`, web build on dd37e46 | `internal/server` **ok 383.729 s**; all other packages ok except `internal/agent` FAIL `TestP1402DoubleClickIsOneGesture` (timing: measured gap 220.6 ms exceeds half the 400 ms double-click interval, under load) — isolated rerun `-count=3` all PASS (0.15/0.12/0.12 s), unrelated flake. `go vet ./...` EXIT=0; `go build ./...` EXIT=0; targeted cells 11/11 PASS (`ok .../internal/server 1.313s`); web `npm run build` exit 0. Logs: `/opt/data/tmp/probe123/P33/p3318_fulltest.log` (959 lines, EXIT=1 only the agent timing flake), `p3318_cells2.log`, `p3318_vet.log`, `p3318_webbuild2.log` | PASS |

## Change summary (commit dd37e46)

- `internal/server/api_v1.go`: added `applyAuditQueryBounds(r, &filter)` shared by `handleV1AuditQuery` and `handleV1AgentAudit`; sets `filter.Limit = ClampAuditLimit(requested)` (default 200, max 1000), optional RFC3339 `?from`/`?to`; agent path id cannot be widened by `?agent_id`; response shape unchanged (`{"ok":true,"data":[...]}`).
- `internal/server/p3318_agent_audit_bound_test.go`: `TestP3318_AgentAuditBoundedByDefault`, `TestP3318_AgentAuditLimitClamped`, `TestP3318_AgentAuditFilterKept`.
- `web/src/api/client.ts`: `getAgentAudit(id, limit = 200)` appends `?limit=`.
- `web/src/pages/AgentDetail.tsx`: agent row and audit load independently; agent row polls 5 s alone; audit fetched once per id and on Audit tab entry only, failures non-blocking.
- `web/dist`: rebuilt (`index.html`, `assets/index-BL_pG_FL.js`).
- `CHANGELOG.md`: Unreleased Fixed entry (P33-18).

## Live OVH verification detail

- Before (image `ghcr.io/falke-ai-circuit/probe@sha256:7edb1a24…`, container `operator-op01-probe-1-v12014`): `AUDIT 19.182928 s / 224,637,992 B`; `AGENT 0.054096 s / 913 B`.
- After: binary built from dd37e46 (`CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go build -trimpath -ldflags "-s -w"`, sha256 `e7f79aa9372224f5a8bca2ae34a8370953236b40df889973ab7a732d761e34f3`) installed at `/app/probe` in the same container; backup of the image binary at `/tmp/probe.p3318bak` on CT100. Health: `{"active_agents":2,"server_version":"v1.20.18","status":"ok","total_agents":5}` after reconnect; agents resumed (2 active, 3 stale at check).
- Deploy note: first `docker cp` landed the binary mode 0644 and the container failed to start (`exec /app/probe: permission denied`); fixed by `chmod 755` on the source and re-copy, container started, health 200. No data loss; /data mounts untouched.

## Open items

- `internal/agent` `TestP1402DoubleClickIsOneGesture` timing flake under full-suite load (isolated -count=3 PASS); not caused by P33-18.
- The live OVH container runs the dd37e46 build on the existing v1.20.18 image (image digest not yet rebuilt); next release cut should carry P33-18.
