# P41-14 — RE-GATE of P41-08 items (2), (3), (4) after P41-11 / P41-12 / P41-13

unit: P41-14
workflow: wf_probe1 / P41
owner: reviewer=acceptance
reviewed_by: reviewer
verdict: FIX-FIRST
**Commit:** 685aa1749d59ebbeae8468020712d153a8d35984
verdict_sha_of_head: 685aa1749d59ebbeae8468020712d153a8d35984

## Head measured vs deployed build

- Head measured: `685aa1749d59ebbeae8468020712d153a8d35984` — `/opt/data/workspace-operative/probe` branch `main`, `git status --porcelain` empty.
- Deployed container `operator-op01-probe-1-v12014` (CT100, proxmox CT 100, pid 2314562, `running`), image
  `ghcr.io/falke-ai-circuit/probe@sha256:7edb1a24a39fbc96e775160bd0ce1ec52879157a1e18f5bfd9ba06043129c628`.
- Bind: `/docker/agent-core/data/workspace-operative/probe/bin/probe-cli-amd64-d733ca4` → `/app/probe` (ro).
  `/app/probe` sha256 `fb7af6b743d15c4de1771e169e86b4e153f1c748284e61a025bc2c127934000a`;
  embedded `vcs.revision=d733ca4be40b2037430ecdeadef37699100d2198`, `vcs.time=2026-12-31T17:27:31Z`;
  `--version` → `PROBE v1.20.18`.
- Match: deployed binary IS the committed build of `d733ca4` (P41-13 content commit). `git merge-base --is-ancestor`
  confirms `88fd319` (P41-11) and `85f930b` (P41-12) are ancestors of `d733ca4`; the only commit between `d733ca4`
  and HEAD `685aa17` is the P41-13 record (`git diff --stat d733ca4..HEAD` → 1 file, 89 insertions, `.workflow/coder/P41-13_RELAY_NAME.md`).
  So the measured head and the deployed build hold identical code; the difference is a record file only.
- Live index assets `assets/index-DzoAcC7G.js` + `assets/index-BP4srehx.css` == `git show 685aa17:web/dist/index.html`.
- Seat: 139.99.209.235 is IP-filtered from this seat. Deployed container driven through the CT100 nsenter + TLS
  reverse-proxy route (`https://127.0.0.1:18445`) used in P41-08; no mocked API — every number below came from the
  deployed binary. API calls via `pct exec 100 → container netns → https://127.0.0.1:7701`.

## Verdict table

| # | acceptance cell | measured | evidence | verdict |
|---|---|---|---|---|
| 2a | capture returns on the direct client `gorproxmox` | HTTP 200 `ok:true`, 1024×768, 5931 B PNG, `hash sha256:0e20cd10…`, `context_ref.resolved=framebuffer::/dev/fb0`; decoded frame = 4738 px at (170,170,170) on black → Proxmox console login text | `p4114_cap_gp_resp.json`, `p4114_capture_gorproxmox.png` | **PASS** |
| 2b | capture returns on the relayed client `relay/…/dietpi-arr` | HTTP 200 `ok:true`, 1920×1080, 8470 B PNG, `hash sha256:d7489c5f…`, `framebuffer::/dev/fb0`; decoded frame = **2 073 600 px, all (0,0,0)**, stddev 0.0 — an empty image | `p4114_cap_relay_resp.json`, `p4114_capture_relay_dietpi.png` | **FAIL** |
| 2c | agent without a backend refuses typed, advertises nothing dead | `radxa` capabilities have no `capture` (`absent:["capture"]`); `POST …/radxa/capture` → **409 CAPABILITY_MISSING** `agent radxa lacks required capability "capture" for command "capture"`, `detail.ran=false`; agent page CAPS line lists no capture | `p4114_cap_radxa.json`, `p4114_cap_radxa_resp.json` | **PASS** |
| 3 | dashboard legibility at default zoom on the live fleet payload | CTM `0.75`, 6/6 payload nodes rendered, main label 13 px font rendered 13.0 px tall (bbox 17.33 × 0.75), cluster 402.4×228.5 px in 1128×338 panel; zoom readout 100 %, `probe_topology_zoom=1` | `shots/p4114_dashboard_default.png`, DOM measurement below | **PASS** (claim correction below) |
| 4 | relayed alias `relay/radxa-e54c/dietpi-arr`, id unchanged, zero `declares server_id` lines | topology node name `relay/radxa-e54c/dietpi-arr` under `radxa` (name `radxa-e54c`), child id `relay/fwd-srv-073dd2f8/dietpi-arr`; agents row id `relay/fwd-srv-073dd2f8/dietpi-arr` → name `relay/radxa-e54c/dietpi-arr`; log window 18:36:02Z→18:46:23Z = 0 lines | `p4114_topology.json`, `p4114_agents.json`, `p4114_logwindow_t0.txt`, log window below | **PASS** |

## 2 — capture: gorproxmox PASS, relayed dietpi-arr FAIL (empty frame)

- `POST /api/v1/agents/gorproxmox/capture {}` → `ok:true`, `data.width=1024`, `data.height=768`, `data.size_bytes=5931`,
  `data.hash=sha256:0e20cd10131495352db5e009b7d54f27957d7a2fd9ae1c21a1eb7d85f7260146`,
  `context_ref.resolved=framebuffer::/dev/fb0`. Decoded: 1024×768 RGB, 4738 px at (170,170,170), remaining black —
  the Proxmox VE login console is legible in the frame.
- `POST /api/v1/agents/relay%2Ffwd-srv-073dd2f8%2Fdietpi-arr/capture {}` → `ok:true`, `width=1920`, `height=1080`,
  `size_bytes=8470`, `hash=sha256:d7489c5f92e95426f405806b89a221d798c8dd31992b20de26caf7a97789fc99`,
  `context_ref.resolved=framebuffer::/dev/fb0`. Decoded frame: `Image.getcolors()` → `[(2073600, (0,0,0))]`,
  stddev 0.0 — an all-black image. The capture returns bytes and dimensions, but no capture content.
- P41-01 D2 acceptance is explicit: the call answers `ok true` for a display client and `CAPABILITY_MISSING` /
  `PRIMITIVE_UNSUPPORTED` for a headless one — **“never a 200 with empty pixels”**. The relayed leg is that forbidden case:
  a 200 with a frame of zeros.
- P41-11 recorded the same `hash sha256:d7489c5f…` and did not decode the frame, so the empty frame passed as green.
  The host is the DietPi seat with `DISPLAY=:0` (Xwayland; `GetImage` → `BadMatch` → framebuffer fallback per P41-11),
  so the capture path lands on `/dev/fb0` which holds no rendered content.
- 2c: `radxa` is the no-backend case and is correct on both sides — capabilities drop `capture` and the server gate
  refuses with 409 `CAPABILITY_MISSING` in milliseconds; the agent page CAPS line
  `exec, filesystem, process, tunnel, mitm, debug, input, clipboard, exec.system, credential, update` carries no capture,
  so no dead Screen button is advertised there.

## 3 — dashboard legibility at default zoom: PASS

Measured live at 1440×900 viewport, dashboard panel 1128×338, live payload `/api/v1/topology` = 6 nodes.

| metric | P41-08 (FAIL) | P41-14 measured |
|---|---|---|
| default transform | `translate(564,169) scale(0.5752)` | `translate(564,169) scale(0.75)` |
| rendered CTM | 0.5752 | **0.75** (`a=d=0.75`, `e=837`, `f=324`) |
| main label font / rendered height | 11 px / 8 px | 13 px / **13.0 px** (getBBox 17.33 × 0.75) |
| node groups rendered | 6 | **6** = payload 6 |
| graph cluster bbox | 218 × 168 px | **402.4 × 228.5 px** (35.7 % w, 67.6 % h of panel) |
| zoom readout / localStorage | 100 % / 1 | 100 % / 1 |

- Node list rendered: `server 0.0.0.0:7701`, `radxa-e54c`, `relay/radxa-e54c/dietpi-arr` (`via radxa-e54c`),
  `gorproxmox`, `gorproxmox-443` INACTIVE, `dietpi-arr` INACTIVE — no dropped node.
- I recomputed the fit from the rendered node extents: maxAbsX 124.7, maxAbsY 124.4 → raw
  `min((1128−48)/401.4, (338−48)/400.8) = 0.7236`, clamped up to `SMALL_GRAPH_FIT_FLOOR = 0.75`
  (`web/src/components/topologyLayout.ts:121,136-137`). The 6-node default therefore sits exactly on the floor.
- Claim correction (M2): P41-12's table reports **live CTM 0.9859 / 17 px label / node groups rendered 6**, and a
  “6-node fixture fit = 0.9190”. That does not reproduce on the live 6-node payload (0.75 / 13.0 px). The 0.9859 is a
  5-node snapshot (the relayed child was inactive at P41-12 measure time); the 0.9190 was computed from `outerRadius`,
  not from the live node extents. The item still meets the spec: D3 floor is ≥0.75 at ≤12 nodes (held, by the clamp) and
  the rendered label is 13.0 px, 1.6× the 8 px baseline.

## 4 — relayed alias and silent self-claim: PASS

- `/api/v1/topology`: `radxa` node `name:"radxa-e54c"`, child `{id:"relay/fwd-srv-073dd2f8/dietpi-arr",
  name:"relay/radxa-e54c/dietpi-arr", relayed:true, via:"radxa", active:true, forwarded:true}`.
  The composed `id` is unchanged; only `name` is aliased.
- `/api/v1/agents`: row `agent_id=relay/fwd-srv-073dd2f8/dietpi-arr`, `name=relay/radxa-e54c/dietpi-arr`,
  `status=active`, `version=1.20.18`, `last_seen=2026-12-31T18:32:11Z`.
- UI dashboard graph label `relay/radxa-e54c/dietpi-arr` + `via radxa-e54c`, and the CLIENTS VIA OTHER SERVERS table
  row `relay/radxa-e54c/dietpi-arr | radxa-e54c | active | forwarded` (`shots/p4114_dashboard_default.png`).
- Log window: t0 `2026-12-31T18:36:02Z` → 18:46:23Z (10 min 21 s):
  `docker logs --since 2026-12-31T18:36:02Z operator-op01-probe-1-v12014 | grep -c "declares server_id"` → **0**
  (51 lines in the window, of which 6 `[flows] run … completed` — the server was live and working; P41-08 baseline was
  ~76 lines/min of the warning, ≈780 expected in this window).

## Fix list (item 2, relayed leg)

1. Rework brief points at `/opt/data/tmp/probe123/P41/P41-11_CAPTURE.md`. The relayed DietPi capture must not return
   a 200 with an all-zero frame: either resolve a source that carries the seat's rendered display, or answer the typed
   refusal (`PRIMITIVE_UNSUPPORTED` / no backend) so the capability list drops `capture` for that host — P41-01 D2
   forbids the 200-with-empty-pixels answer. Re-measure: decode the returned PNG and quote its non-black pixel count,
   not only `hash`.

## Files

- `/opt/data/tmp/probe123/P41/p4114_cap_gp_resp.json`, `p4114_cap_relay_resp.json`, `p4114_cap_radxa_resp.json`
- `/opt/data/tmp/probe123/P41/p4114_cap_gp.json`, `p4114_cap_relay.json`, `p4114_cap_radxa.json`
- `/opt/data/tmp/probe123/P41/p4114_capture_gorproxmox.png`, `p4114_capture_relay_dietpi.png`
- `/opt/data/tmp/probe123/P41/p4114_topology.json`, `p4114_agents.json`, `p4114_index.html`
- `/opt/data/tmp/probe123/P41/shots/p4114_dashboard_default.png`
- `/opt/data/tmp/probe123/P41/p4114_logwindow_t0.txt`
