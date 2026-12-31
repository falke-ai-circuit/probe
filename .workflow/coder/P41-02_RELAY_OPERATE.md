# P41-02 — RELAYED CLIENT OPERABLE

unit: P41-02
workflow: wf_probe1 / P41
owner: coder=build
reviewed_by: reviewer
verdict: PASS
**Commit:** 2befbc5b99235b0b62ce774e0d89cd9ec14c2e88
verdict_sha_of_head: 2befbc5b99235b0b62ce774e0d89cd9ec14c2e88

Repo: `/opt/data/workspace-operative/probe` (main).
Spec: `/opt/data/tmp/probe123/P41/P41-01_SPEC.md` D1.

## A1.0 — candidate (d) excluded, live API half works

Pre-code A1.0 on the deployed operator returned `503 AGENT_UNAVAILABLE ... has no route ... registered (status=inactive), last seen 3m ago` — the relayed child was down after the cutover, not `CAPABILITY_MISSING`; the capability gate (candidate (d)) was not the live cause. After the relayed child re-registered, the same live endpoint returned:

`POST /api/v1/agents/relay%2Ffwd-srv-073dd2f8%2Fdietpi-arr/exec` with `{"command":"hostname"}`:

```
HTTP 200
{"ok":true,"data":{"duration_ms":1,"exit_code":0,"principal":"dietpi","stdout":"DietPi-NAS\n","stderr":"","timed_out":false}}
```

`GET .../capabilities`:

```
HTTP 200
{"ok":true,"data":{"agent_id":"relay/fwd-srv-073dd2f8/dietpi-arr","capabilities":["exec","filesystem","process","tunnel","mitm","debug","capture","input","clipboard","exec.system","credential","update"],"protocol_version":"2","version":"1.20.18"}}
```

`POST .../fs-list` `{"path":"/home"}`:

```
HTTP 200
{"ok":true,"data":{"count":1,"entries":[{"is_dir":true,"name":"dietpi","size":4096}]}}
```

`POST .../fs-read` `{"path":"/etc/hostname"}`:

```
HTTP 200
{"ok":true,"data":{"data":"RGlldFBpLU5BUwo=","encoding":"base64","size":11,"total_size":11,"sha256":"eed6157e019d40f30486a768f54bd8b34266cab1e5fc48e46617705f525d66df","truncated":false}}
```

Evidence file: `/opt/data/tmp/probe123/P41/p4102_live_checks.txt`.

## Changes — root cause fixed in the UI layer

- **C-1a route accepts both spellings:** `web/src/App.tsx` keeps `/agents/:id` and adds `/agents/*` rendering the same `AgentDetail`. New `web/src/api/agentId.ts` (`useAgentId`) decodes the raw remainder exactly once, so percent-encoded and un-encoded composed ids both reach the page. The un-encoded form previously fell through to `*` (`App.tsx:48` `<Navigate to="/" replace/>`) — the operator saw an opened page with no tabs.
- **C-1b no silent empty body:** new `errorText()` in `web/src/api/client.ts` formats the typed API error (`code + message`); `AgentDetail.tsx`, `components/agent/TerminalTab.tsx`, and `components/agent/FilesTab.tsx` use it for first-request failures. A refusal is now visible instead of an empty pane.
- **C-1c acceptance cell:** new `web/src/pages/AgentDetail.relayed.test.tsx` (vitest + testing-library, mocked fetch) mounts `AgentDetail` at both `/agents/relay%2F...` and the un-encoded form, asserts the encoded `/exec` and `/fs-list` calls, Terminal input, and Files pane.
- **Bundle:** `web/vitest.config.ts` include widened to `src/**/*.test.tsx`; `web/dist` rebuilt; `CHANGELOG.md` new `### Fixed` P41-02 entry. No Go/server source change: the server route already resolved the composed id.

## Acceptance (re-runnable)

```
cd web && npx vitest run src/pages/AgentDetail.relayed.test.tsx
Test Files  1 passed (1)
     Tests  2 passed (2)
```

```
cd web && npx vitest run
Test Files  16 passed (16)
     Tests  91 passed (91)
```

```
cd web && npm run build
✓ 1824 modules transformed.
dist/assets/index-yEFMwJM6.css   30.02 kB │ gzip:   6.07 kB
dist/assets/index-BBnbOPiv.js   371.45 kB │ gzip: 103.62 kB
✓ built in 21.80s
```

Live deploy: `/app/probe` is the `2befbc5` build — operator container `/app/probe` sha256 = `1049bdc6f99f24175c881ebb5541e37cdef029fef9ec9a9203bc5b97a3eccb1f`; OVH serves the rebuilt bundle `index-BBnbOPiv.js` and `index-yEFMwJM6.css`. Container backup: `/docker/operator-op01/docker-compose.yml.bak-p41-02`.

## Operational note

The relayed child is re-registered after an OVH container restart by restarting the DietPi client (`sudo -n systemctl restart probe-client` on 100.73.49.63 via the radxa local API). This is the existing P39-08 relay-rearm behaviour, not a P41-02 code path; the current child is `active` with `via: fwd-srv-073dd2f8`, `liveness_source: relay`.

## Verdict table

| row | method | evidence from disk | verdict |
|---|---|---|---|
| A1 | live API A1.0 + capabilities | `exec` HTTP 200 `stdout:"DietPi-NAS\n"`; 12 capabilities incl. `exec`,`filesystem`; fs-list/fs-read 200 | PASS |
| A2 | UI cell both URL spellings | `npx vitest run src/pages/AgentDetail.relayed.test.tsx` → 2 passed; encoded `/exec` + `/fs-list` captured | PASS |
| A3 | typed error visibility | `errorText()` wired in AgentDetail/TerminalTab/FilesTab; build exit 0 | PASS |
| A4 | full suite + live bundle deploy | vitest 16 files / 91 tests pass; `npm run build` exit 0; live `/app/probe` sha `1049bdc6…`; bundle `index-BBnbOPiv.js` served | PASS |

Open item: none.
