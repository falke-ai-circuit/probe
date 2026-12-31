# P41-03 — SCREENSHOTS ON ANY CLIENT

unit: P41-03
workflow: wf_probe1 / P41
owner: coder=build
reviewed_by: reviewer
verdict: PASS
**Commit:** 1fe88c7e54bc694b1bc1d4a876df9f10763afcf7
verdict_sha_of_head: 1fe88c7e54bc694b1bc1d4a876df9f10763afcf7

Repo: `/opt/data/workspace-operative/probe` (main).
Spec: `/opt/data/tmp/probe123/P41/P41-01_SPEC.md` D2.

## Root cause

- A headless Linux client has no display. `handleCapture` reaches `openContextDisplay`/X11 and answers a typed `PRIMITIVE_UNSUPPORTED` / `reason: noBackend` refusal, but `advertisedCapabilities()` still advertised `capture`, so the server gate dispatched the call and the Screen tab offered a button that could never work.
- `ScreenTab` displayed `(e as Error).message` (raw text), and its stream error path only recognized `AMBIGUOUS_STREAM`/`NO_FRAME`, so a capability or primitive refusal fell into capture polling.
- `web/src/api/client.ts` stream methods built `/api/v1/agents/...` while `apiFetch` already prepends `/api/v1`, doubling the prefix on every stream-start/stop/frame request.

## Changes

- `internal/agent/capture_display.go`: `captureAvailable()` probes the same display-open path `handleCapture` uses; display-capable platform hosts keep the capability, headless Linux drops it.
- `internal/agent/capabilities_elevation.go`: `advertisedCapabilities()` filters `"capture"` when `captureAvailable()` is false; the static/elevated capability list is untouched.
- `internal/server/api_v1_transfer.go`: `stream-start`/`stream-stop` map a `ForwardRefusal` `CAPABILITY_MISSING` to typed `409 CAPABILITY_MISSING` instead of `503 AGENT_UNREACHABLE`.
- `web/src/api/client.ts`: stream methods now call `/agents/...` through the v1 base (no doubled `/api/v1`).
- `web/src/components/agent/ScreenTab.tsx`: uses `errorText()`; shows `CAPABILITY_MISSING`/`PRIMITIVE_UNSUPPORTED` and stops the poll; keeps polling on `NO_FRAME`; disables capture/stream controls and states the reason when `capabilities` lacks `capture`.
- `web/src/pages/AgentDetail.tsx`: passes `agent.capabilities` to `ScreenTab`.
- New cells: `internal/agent/p4102_capture_availability_test.go` (`TestP41_02_CaptureAvailability`), `internal/server/p4102_relayed_capture_test.go` (`TestP41_02_RelayedCaptureFrame`), `web/src/components/agent/ScreenTab.test.ts`.
- `CHANGELOG.md` P41-03 fixed entry; `web/dist` rebuilt (`index-D9JSsrSy.js` 371.89 kB / gzip 103.78 kB, `index-yEFMwJM6.css` 30.02 kB / gzip 6.07 kB).

## Acceptance

```
go test ./internal/agent -run 'TestP41_02_CaptureAvailability' -count=1 -v
=== RUN   TestP41_02_CaptureAvailability
=== RUN   TestP41_02_CaptureAvailability/display_seam_available
=== RUN   TestP41_02_CaptureAvailability/display_seam_unavailable
=== RUN   TestP41_02_CaptureAvailability/display-capable_platform_keeps_capture
--- PASS: TestP41_02_CaptureAvailability (0.00s)
```

```
go test ./internal/server -run 'TestP41_02_RelayedCaptureFrame' -count=1 -v
--- PASS: TestP41_02_RelayedCaptureFrame (0.65s)
p4102_relayed_capture_test.go:112: relayed capture frame: request_id=capture-1798680774711-1 result_json=1048852 bytes relay_frame=1048923 bytes base64=1048576 bytes
```

```
go test ./internal/agent -count=1
ok  github.com/falke-ai-circuit/probe/internal/agent  33.479s

go test ./internal/server -run 'TestP41_02_|TestP31162_|TestP31167_|TestP31169_' -count=1
ok  github.com/falke-ai-circuit/probe/internal/server  3.945s
```

```
cd web && npx vitest run src/components/agent/ScreenTab.test.ts
Test Files  1 passed (1)
     Tests  4 passed (4)

cd web && npx vitest run
Test Files  17 passed (17)
     Tests  95 passed (95)

cd web && npm run build
✓ 1824 modules transformed.
dist/assets/index-D9JSsrSy.js   371.89 kB │ gzip: 103.78 kB
✓ built in 20.57s
```

Build/vet: `go build ./...` exit 0; `go vet ./internal/agent ./internal/server ./internal/protocol ./cmd/probe` exit 0. Binary `/opt/data/tmp/probe123/P41/probe-p4103` 17,939,988 B sha256 `a1d4d51cd8bd3883f004419a31dbcaf95e7797d1f527597b1630f711341d73c3`.

Live local probe server + headless agent (`/opt/data/tmp/probe123/P41/p4103_live.sh`, no `DISPLAY`; server `127.0.0.1:7844`, agent `p4103-local`):

```
login_ok=yes
{"ok":true,"data":{"agent_id":"p4103-local","capabilities":["exec","filesystem","process","tunnel","mitm","debug","input","clipboard","exec.system","credential","update"],"inventory":{"supported":{"capture":false,...},"absent":["capture"],...}}}
caps_has_capture=no
capture_http=409
{"ok":false,"error":{"code":"CAPABILITY_MISSING","message":"agent p4103-local lacks required capability \"capture\" for command \"capture\"","detail":{"agent_id":"p4103-local","exit_code":null,"ran":false}}}
```

## Verdict table

| row | method | evidence from disk | verdict |
|---|---|---|---|
| A1 capability truth | `TestP41_02_CaptureAvailability` + live local headless agent | seam available → capability present + 4x3 frame; seam unavailable → capability absent + `PRIMITIVE_UNSUPPORTED`/`noBackend`; live `caps_has_capture=no` | PASS |
| A2 typed refusal / one vocabulary | `TestP41_02_CaptureAvailability`, `ScreenTab.test.ts`, live capture | headless capture `409 CAPABILITY_MISSING`; UI shows `PRIMITIVE_UNSUPPORTED`/`CAPABILITY_MISSING` and stops poll; `NO_FRAME` continues polling; controls disabled when `capture` absent | PASS |
| A2.4 relayed frame size | `TestP41_02_RelayedCaptureFrame` | composed id `relay/p31162-fwd/p31162-win`; result JSON 1,048,852 B / relay frame 1,048,923 B / base64 1,048,576 B returned HTTP 200 | PASS |
| A3 stream client paths | `web/src/api/client.ts`; full vitest/build | stream-start/stop/frame now use `/agents/...` under the v1 base; 17 files / 95 tests pass; build exit 0 | PASS |
| A4 build/suite | Go build/vet + agent/server targeted suites + web suite | build/vet exit 0; agent ok 33.479s; server targeted ok 3.945s; web 17/95 | PASS |

Open item: existing fleet agents still run pre-P41-03 binaries, so a headless client keeps advertising `capture` until its binary is upgraded; the live local headless proof and both new Go cells cover the fixed binary. No code open item.
