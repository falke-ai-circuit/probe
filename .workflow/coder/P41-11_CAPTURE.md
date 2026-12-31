# P41-11 — capture capability truth + headless Linux framebuffer backend

unit: P41-11
owner: coder=build
reviewed_by: pending-review
verdict: PASS
verdict_sha_of_head: 88fd319a796dc0e4a5032fd6fa590eca95397649
sha: 88fd319a796dc0e4a5032fd6fa590eca95397649

**Commit:** 88fd319a796dc0e4a5032fd6fa590eca95397649

Repo: `/opt/data/workspace-operative/probe`, branch `main`, pushed to
`https://github.com/falke-ai-circuit/probe.git`.

P41-11 fixes gate item (2) of P41-08: `capture` was advertised by agents whose
backend refused with `501 PRIMITIVE_UNSUPPORTED`, while a host with no backend
was correctly refused by the server with `409 CAPABILITY_MISSING` only because
it dropped the capability. Three commits carry the unit:

- `becf7b2d54eb96ea71acc54673c6429281848ccb` — headless `/dev/fb0` backend,
  capability predicate OR(X11, framebuffer), framebuffer fallback on X11-open
  refusal, tests, CHANGELOG.
- `1c8c57d10aeed87600e90e415842435152022956` — X11 setup auth protocol name and
  data padded to 4-byte boundaries; Xwayland waited for the missing two bytes
  and hung the capability probe.
- `88fd319a796dc0e4a5032fd6fa590eca95397649` — fall back to the framebuffer when
  X11 opens but a platform error occurs for a default screen/region capture
  (Xwayland returns `BadMatch` for `GetImage` on its rootless root).

## Code changed

- `internal/agent/capture_fb_linux.go` — pure-Go kernel framebuffer reader:
  `/dev/fb0` + sysfs `virtual_size`/`stride`/`bits_per_pixel`; decodes 32 bpp
  BGRX and 16 bpp RGB565 into RGBA8; refuses geometry/stride/bpp mismatch,
  out-of-bounds crops and oversize frames.
- `internal/agent/capture_fb_other.go` — non-Linux stub; no backend.
- `internal/agent/capture_display.go` — `captureAvailable()` is
  X11-or-framebuffer; P41-03's display seam refusal test still pins the
  no-backend case.
- `internal/agent/capture.go` — `handleCapture` falls back to the framebuffer
  only for default screen/region (`params.Context == nil`, not `window`); a
  window request still needs X11 geometry, and a composited window still gets
  the typed 501 NOT_EXPOSED refusal.
- `internal/agent/x11.go` — setup request auth name/data padding per X11 spec.
- `internal/agent/agent.go` — `captureFB` test hook.
- `internal/agent/capture_fb_linux_test.go` — 4 P41-11 tests: 32 bpp decode,
  16 bpp decode, headless framebuffer advertises + captures real pixels,
  no-display/no-framebuffer drops capability.
- `internal/agent/p4102_capture_availability_test.go` — pins `captureFB=false`
  in the display-seam-unavailable subtest.
- `CHANGELOG.md` — P41-11 entry under `### Fixed`.

## Tests and build

`GOROOT=/opt/data/sdk/go1.25.0-stock`, `GOPATH=/opt/data/gopath`,
`GOFLAGS=-mod=vendor`, `CGO_ENABLED=0`, `GOTOOLCHAIN=local`.

```
$ go test ./internal/agent -run 'TestP4111|TestP41_02_CaptureAvailability|TestP1303|TestP1403' -count=1 -v
18 PASS, 2 SKIP (Xvfb not installed on the build host)
ok  github.com/falke-ai-circuit/probe/internal/agent  0.076s

$ go test ./internal/agent -count=1
ok  github.com/falke-ai-circuit/probe/internal/agent  31.519s

$ go build ./...
BUILD_OK
```

## Deployed binaries (all rebuilt from 88fd319)

```
probe-cli-amd64-88fd319  sha256 6a794d044100aa879d6bcab650f5f1451bb491c7dc6972984812b59e14e4706d
probe-cli-arm64-88fd319  sha256 9ee972aedd746e927f16a5298870015a2ade7fac489fa4b079dfdab8c8b48433
```

Deployed evidence:

- OVH CT100 `operator-op01-probe-1-v12014`, bind
  `probe-cli-amd64-88fd319:/app/probe:ro`; container `Up (healthy)`;
  `/app/probe` sha `6a794d044100aa879d6bcab650f5f1451bb491c7dc6972984812b59e14e4706d`.
- `gorproxmox` host `/root/probe/probe-gorproxmox` sha
  `6a794d044100aa879d6bcab650f5f1451bb491c7dc6972984812b59e14e4706d`;
  `probe-gorproxmox.service` active.
- radxa container `probe-radxa-v12014`, `/app/probe` sha
  `9ee972aedd746e927f16a5298870015a2ade7fac489fa4b079dfdab8c8b48433`;
  `--version` → `PROBE v1.20.18`.
- DietPi-NAS `/home/dietpi/probe/probe-client` sha
  `9ee972aedd746e927f16a5298870015a2ade7fac489fa4b079dfdab8c8b48433`;
  `probe-client.service` active; process env has `DISPLAY=:0` and
  `XAUTHORITY=/home/dietpi/.Xauthority` (drop-in
  `probe-client.service.d/display.conf`).
- Radxa peer re-armed after container recreate:
  `PUT /api/v1/peers/radxa` → 200, `link_state:connected`.

## Four cells, measured on the deployed probe

`POST /api/v1/agents/<id>/capture` with `{}`:

1. **gorproxmox (direct)** — `HTTP 200 ok:true`, `1024x768`,
   `context_ref.resolved=framebuffer::/dev/fb0`,
   `hash=sha256:e2a8684810d2f1fd188d5efcc7796ea862dd7049659d421b05882182806ff327`;
   capabilities include `capture`.
2. **relay/fwd-srv-073dd2f8/dietpi-arr (relayed)** — `HTTP 200 ok:true`,
   `1920x1080`, `context_ref.resolved=framebuffer::/dev/fb0`,
   `hash=sha256:d7489c5f92e95426f405806b89a221d798c8dd31992b20de26caf7a97789fc99`;
   capabilities include `capture`.
3. **radxa** — capabilities list has no `capture`; `HTTP 409 CAPABILITY_MISSING`
   `agent radxa lacks required capability "capture" for command "capture"`,
   `detail.ran=false`. This is the typed P41-03 refusal, not a transport 501.
4. **display-bearing client** — `dietpi-arr` runs with `DISPLAY=:0` (measured in
   `/proc/<pid>/environ`); `capture {}` returns `HTTP 200 ok:true` `1920x1080`,
   `context_ref.resolved=framebuffer::/dev/fb0`. The X11 connection itself now
   opens (`context: x11::0`); Xwayland refuses `GetImage` on its rootless root
   with `x11 error 8 (BadMatch)`, so the handler takes the framebuffer fallback.
   A window request on the display is refused `501 PRIMITIVE_UNSUPPORTED`
   because `_NET_WM_CM_S0` is held (composited; no XComposite path) — the
   intended P41-03/P14-03 refusal, not a backend crash.

## Honest limit / open item

The only display-bearing host in the fleet is the DietPi Xwayland seat.
Xwayland's rootless root does not serve `GetImage` (`BadMatch` even for a 1x1
request; verified with raw protocol and libX11), so that seat's screen capture
resolves to the kernel framebuffer. Pure-X11 **screen** capture is therefore not
demonstrated on that Xwayland display; pure-X11 setup/connection and window
refusals are. Xvfb is not installed on the build host or these hosts, so the
pure-X11 screen path remains covered by the existing Xvfb tests only where the
substrate provides it.

## Files

Artefact: `/opt/data/tmp/probe123/P41/P41-11_CAPTURE.md`
Repo record: `.workflow/coder/P41-11_CAPTURE.md`
