# P41-15 — relayed Wayland capture: non-empty frame + all-black refusal

unit: P41-15
owner: coder=build
reviewed_by: pending-review
verdict: PASS
verdict_sha_of_head: 89d65c03c1082c9af694b1b0415631713e81207b
sha: 89d65c03c1082c9af694b1b0415631713e81207b

**Commit:** 89d65c03c1082c9af694b1b0415631713e81207b

Repo: `/opt/data/workspace-operative/probe`, branch `main`, pushed to
`https://github.com/falke-ai-circuit/probe.git` (`1ee1397..89d65c0`).

## Root cause and fix

P41-14 measured the relayed `dietpi-arr` capture as a 1920x1080 PNG with
2,073,600 pixels at `(0,0,0)` and `context_ref.resolved=framebuffer::/dev/fb0`.
The DietPi seat runs labwc on Wayland with rootless Xwayland (`DISPLAY=:0`,
`/run/user/1000/wayland-0`); X11 `GetImage` on Xwayland's root fails
`BadMatch`, and P41-11 then fell back to the legacy `/dev/fb0` (`vc4drmfb`)
console buffer, which carries no compositor-rendered pixels. The old path only
checked that `/dev/fb0` opened, not that it carried a frame.

Fix in `89d65c0`:
- `internal/agent/capture_wayland_linux.go` — Wayland screencopy seam using
  `grim -` (PNG stdout); discovers the compositor socket from
  `XDG_RUNTIME_DIR`/`WAYLAND_DISPLAY` or, when the service has neither (the
  DietPi seat), from `/run/user/<uid>/wayland-0`; passes the discovered env to
  the child. It handles screen and region; window remains on X11 geometry.
- `internal/agent/capture_display.go` — capability probe checks Wayland before
  X11/framebuffer, so a Wayland-only seat advertises `capture`; decoded PNGs
  share the stride-normalised RGBA8 decoder.
- `internal/agent/capture.go` — prefers the Wayland seam for default
  screen/region capture; after frame validation refuses any all-zero RGB frame
  with typed `PRIMITIVE_UNSUPPORTED` / `reason: NO_BACKEND` (P41-01 D2 defense).
- `CHANGELOG.md` — P41-15 entry.

## Acceptance

### 1. Relayed dietpi-arr capture: non-black PNG — PASS

Measured on the deployed binary at 2026-12-31 20:04Z via
`POST /api/v1/agents/relay%2Ffwd-srv-073dd2f8%2Fdietpi-arr/capture {}`
(response `/opt/data/tmp/probe123/P41/p4115_cap_relay_resp.json`, frame
`/opt/data/tmp/probe123/P41/p4115_capture_relay.png`):

```
HTTP 200 ok:true
size_bytes=611251
hash=sha256:326fd46042b1058fa97cc1c75eb8cc22f6bed6f03c6a9f10f398295b06793354
context_ref.resolved=wayland::wayland-0
decoded 1920x1080 RGB: non-black pixels 2,073,434 / 2,073,600 (166 black)
top colours: (16,19,34) x982925, (30,34,54) x319402, (61,62,63) x53229,
             (255,255,255) x7131, (91,92,93) x5920
```

The frame now carries the labwc seat's rendered desktop; no all-black 200.
`GET /api/v1/agents` still lists `capture` on the active relayed client
(`relay/fwd-srv-073dd2f8/dietpi-arr`, name `relay/radxa-e54c/dietpi-arr`).

### 2. gorproxmox direct capture regression — PASS

Same deployed server, `POST /api/v1/agents/gorproxmox/capture {}`:

```
HTTP 200 ok:true
size_bytes=5931
hash=sha256:0e20cd10131495352db5e009b7d54f27957d7a2fd9ae1c21a1eb7d85f7260146
context_ref.resolved=framebuffer::/dev/fb0
decoded 1024x768 RGB: non-black 4738 (Proxmox login text), rest black
```

Hash equals the P41-14 passing frame; the direct framebuffer leg is unchanged.

### 3. Test that catches the all-black 200 — PASS

`internal/agent/p4115_wayland_capture_test.go`:

- `TestP41_15_WaylandCapturePreferredOverEmptyFramebuffer` — fake
  `wayland-0` socket + fake `grim` PNG (6x4, all 24 pixels non-black) with a
  deliberately all-zero fake `/dev/fb0` and failing X11 open. Asserts
  `context_ref.resolved=wayland::wayland-0` and 24/24 non-black pixels. The old
  P41-11 fallback would choose the zero fb0 and return the forbidden empty 200.
- `TestP41_15_AllBlackFrameRefused` — drives the X11 seam with a 2x2 all-zero
  frame; asserts `PRIMITIVE_UNSUPPORTED` with `reason=NO_BACKEND`, rejecting the
  old 200-with-zero-pixels result.

Focused run:

```
$ go test ./internal/agent -run 'TestP41_15' -count=1 -v
--- PASS: TestP41_15_WaylandCapturePreferredOverEmptyFramebuffer (0.02s)
--- PASS: TestP41_15_AllBlackFrameRefused (0.00s)
ok  github.com/falke-ai-circuit/probe/internal/agent  0.068s
```

### 4. Tests with counts; commit AND PUSH; redeploy — PASS

```
go test ./internal/agent -run 'TestP41_15|TestP4111|TestP41_02_CaptureAvailability|TestP1403' -count=1 -v
18 PASS, 1 SKIP (Xvfb not installed on build host)
go test ./internal/agent -count=1
ok  github.com/falke-ai-circuit/probe/internal/agent  41.125s
go test ./internal/server -run 'TestP41_02_RelayedCaptureFrame' -count=1 -v
--- PASS: TestP41_02_RelayedCaptureFrame (0.79s)
go build ./...
BUILD_OK
```

Commit pushed: `89d65c03c1082c9af694b1b0415631713e81207b` (`## main...origin/main`).

Deployed:
- OVH CT100: built amd64 `probe-cli-amd64-89d65c0` (12,783,800 B) sha256
  `3046b03846d8a8d086bdad215fa8ee05b1a84b5a1891df4339f4673c3e7ab6ad`;
  `pct push` to `/docker/agent-core/data/workspace-operative/probe/bin/`;
  compose backup `docker-compose.yml.bak-p41-15`; bind
  `probe-cli-amd64-d733ca4` → `probe-cli-amd64-89d65c0`; `docker compose up -d`
  → Recreated/Started; container `Up (healthy)`; `/app/probe` sha256 equals
  `3046b038...`; `--version` → `PROBE v1.20.18`.
- DietPi-NAS (the relayed agent whose capture failed): arm64
  `probe-cli-arm64-89d65c0` sha256
  `c14e737ac03f79d9ce3ec336aabfdfcb664e5746f9f43bec843e35315a2cfa0d`, uploaded
  to `/home/dietpi/probe/probe-client.new` then swapped with backup
  `probe-client.p4115bak`; service restarted; live agent exec confirms
  `/home/dietpi/probe/probe-client` sha `c14e737a...`, `--version` `PROBE v1.20.18`.
- The radxa relay remained on the P41-13 binary; it forwards the capture frame
  unchanged (measured above), so no relay redeploy was required.

## Open item

Milestone close P41-09 / reviewer re-gate remains; no P41-15 acceptance item open.
