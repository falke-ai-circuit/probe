# P41-16 — RE-GATE (2): relayed `dietpi-arr` capture now returns a non-black Wayland frame on the deployed probe

unit: P41-16
workflow: wf_probe1 / P41
owner: reviewer=acceptance
reviewed_by: reviewer
verdict: PASS
verdict_sha_of_head: f9fff909a471d0063813da699f0c3b1e7f7b8791
**Commit:** f9fff909a471d0063813da699f0c3b1e7f7b8791

## Head measured and deployed binaries

- Head measured: `f9fff909a471d0063813da699f0c3b1e7f7b8791` — `/opt/data/workspace-operative/probe`, branch `main`,
  `git status --porcelain` empty (0 lines).
- `git diff --stat 89d65c0 f9fff90` → `.workflow/coder/P41-15_CAPTURE_RELAY.md` only (132 insertions, 0 deletions).
  Content commit `89d65c03c1082c9af694b1b0415631713e81207b`; head differs by the record file only.
- OVH container `operator-op01-probe-1-v12014` on CT100: `Up 51 minutes (healthy)`, image `ghcr.io/…/probe@sha256:7edb1a24a39f…`,
  bind source `/docker/agent-core/data/workspace-operative/probe/bin/probe-cli-amd64-89d65c0` → `/app/probe` (ro).
  - `/app/probe` sha256 `3046b03846d8a8d086bdad215fa8ee05b1a84b5a1891df4339f4673c3e7ab6ad`
  - embedded `vcs.revision=89d65c03c1082c9af694b1b0415631713e81207b`, `vcs.time=2026-12-31T19:55:49Z`
  - `--version` → `PROBE v1.20.18`
- DietPi-NAS relayed client `/home/dietpi/probe/probe-client` (aarch64), measured through the relayed agent's own
  `exec` endpoint on the live route:
  - sha256 `c14e737ac03f79d9ce3ec336aabfdfcb664e5746f9f43bec843e35315a2cfa0d`, mtime `2026-12-31 20:03:45`, size 11 927 736
  - embedded `vcs.revision=89d65c03c1082c9af694b1b0415631713e81207b`, `vcs.time=2026-12-31T19:55:49Z`
  - `--version` → `PROBE v1.20.18`
- Match to committed build: both binaries embed `vcs.revision=89d65c03…` and the same `vcs.time` as the content commit
  behind the measured head; the measured head `f9fff90` adds only the P41-15 record file.
- Seat: 139.99.209.235 is IP-filtered from this seat; every call below went `ssh → pct exec 100 → container netns →
  https://127.0.0.1:7701` against the deployed server. No local build, no mocked API.

## Verdict table

| # | acceptance | measured | evidence | verdict |
|---|---|---|---|---|
| 1 | relayed dietpi-arr capture: decoded PNG non-black count, frame size, hash | HTTP 200 `ok:true`, 1920×1080, PNG 611 432 B, `hash=sha256:577956d1…`, PNG sha256 `e7e7768a…`, `context_ref.resolved=wayland::wayland-0`, **non-black 2 073 434 / 2 073 600 (99.992 %)**, 123 110 distinct colours | `p4116_capture_relay.json`, `p4116_capture_relay_dietpi.png` | **PASS** |
| 2 | gorproxmox direct capture regression | HTTP 200 `ok:true`, 1024×768, PNG 5 931 B, `hash=sha256:0e20cd10…` (= P41-14 frame), `framebuffer::/dev/fb0`, non-black 4 738 / 786 432 | `p4116_capture_gp.json`, `p4116_capture_gorproxmox.png` | **PASS** |
| 3 | head + both deployed shas match the committed build | OVH `3046b038…` (vcs.revision `89d65c03…`), DietPi client `c14e737a…` (vcs.revision `89d65c03…`), head `f9fff90` = 89d65c0 + record file | table above | **PASS** |
| — | (3) graph legibility and (4) relay alias — P41-14 PASS items, re-checked cheaply | topology node `relay/radxa-e54c/dietpi-arr` (id `relay/fwd-srv-073dd2f8/dietpi-arr` unchanged) under `radxa` (name `radxa-e54c`); `declares server_id` in the server log over the last 10 min = 0 (18 lines total) | `p4116_topology.json`, `p4116_agents.json`, log count | unchanged |

## 1 — relayed capture: non-black frame, Wayland source

- Request: `POST /api/v1/agents/relay%2Ffwd-srv-073dd2f8%2Fdietpi-arr/capture {}` → `200`, 815 673 B JSON,
  `time_total 2.813 s`. `data.width=1920`, `data.height=1080`, `data.size_bytes=611432`,
  `data.hash=sha256:577956d182afa3a18b87b66eb73d0632ea1a5d9790b0cc8f7732da47c4d792e5`,
  `context_ref.resolved=wayland::wayland-0` (`kind=display`, `source=agent_default`).
- Decoded locally with PIL (`p4116_capture_relay_dietpi.png`): mode RGB, size (1920, 1080), PNG sha256
  `e7e7768a6a60132cbc01335273c6050d6175861c81dade59a4f45cd554fa541a`, non-black pixels **2 073 434 of 2 073 600
  (99.992 %)**, 166 black, 123 110 distinct colours. P41-14 baseline on the same call was 2 073 600 / 2 073 600 black
  (`framebuffer::/dev/fb0`).
- Frame content inspected: the labwc desktop with a Shadow PC client window, top panel icons, clock `20:53`, text
  legible — a live screen, not a synthetic fill.
- Capability advertisement: the relayed client still advertises `capture`
  (`p4116_cap_relay.json`, `inventory.supported.capture=true`), which is now true of the returned frame, so the
  typed-refusal branch of the acceptance cell does not apply.
- All-black defence, re-run on this seat: `go test ./internal/agent -run 'TestP41_15' -count=1 -v` →
  `TestP41_15_WaylandCapturePreferredOverEmptyFramebuffer` PASS, `TestP41_15_AllBlackFrameRefused` PASS; 2 PASS, 0 FAIL
  (E2). Coder's wider run cited in `P41-15_CAPTURE_RELAY.md`: 18 PASS, 1 SKIP (Xvfb), `./internal/agent` 41.125 s.

## 2 — gorproxmox direct capture: no regression

- `POST /api/v1/agents/gorproxmox/capture {}` → `200`, 8 337 B JSON, `time_total 0.505 s`.
  `width=1024`, `height=768`, `size_bytes=5931`, `hash=sha256:0e20cd10131495352db5e009b7d54f27957d7a2fd9ae1c21a1eb7d85f7260146`
  — byte-identical to the P41-14 passing frame; `context_ref.resolved=framebuffer::/dev/fb0` unchanged.
- Decoded: 1 024×768 RGB, non-black 4 738 px (0.602 %), 2 colours — the Proxmox login text frame as before.

## 3 — deployed shas vs committed build

- Built amd64 on OVH: `/app/probe` sha256 `3046b038…` (equals P41-15's claimed `3046b03846d8a8d086bdad215fa8ee05b1a84b5a1891df4339f4673c3e7ab6ad`),
  `vcs.revision=89d65c03c1082c9af694b1b0415631713e81207b`, `vcs.time=2026-12-31T19:55:49Z`.
- Built arm64 on DietPi client: `c14e737ac03f79d9ce3ec336aabfdfcb664e5746f9f43bec843e35315a2cfa0d`, same `vcs.revision` and
  `vcs.time`. Both match the committed content commit `89d65c0` under the measured head `f9fff90`.
- The radxa relay stays on the P41-13 binary and forwarded this capture unchanged (frame arrived at 1920×1080 with the
  Wayland context), so no relay redeploy was needed.

## Files

- `/opt/data/tmp/probe123/P41/p4116_capture_relay.json` (815 673 B), `p4116_capture_relay_dietpi.png` (611 432 B)
- `/opt/data/tmp/probe123/P41/p4116_capture_gp.json`, `p4116_capture_gorproxmox.png` (5 931 B)
- `/opt/data/tmp/probe123/P41/p4116_cap_relay.json`, `p4116_cap_gp.json`, `p4116_topology.json`, `p4116_agents.json`, `p4116_index.html`
