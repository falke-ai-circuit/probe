# P39-05 — GATE: user-journey walk on the built UI + radxa as a server in /api/v1/topology

unit: P39-05
workflow: wf_probe1 / P39
owner: reviewer=acceptance
reviewed_by: reviewer
verdict: PASS
**Commit:** 0d70c538eff01e6cfd7a5437a6cacfa1e405bcae
verdict_sha_of_head: 0d70c538eff01e6cfd7a5437a6cacfa1e405bcae

Repo: /opt/data/workspace-operative/probe, main, HEAD 0d70c538 (== origin/main at measurement), `git status --porcelain` = 0.
Seat: agent container; 139.99.209.235:443 is unreachable directly and the browser seat gets `403 forbidden` from the OVH IP filter (`--allowed-cidr 100.64.0.0/10`); the live OVH API was read over the CT100 nsenter route (`pct exec 100` -> container netns -> `https://127.0.0.1:7701`, src 127.0.0.1, the container's own allowlisted loopback). The UI walk was done on a locally built binary at the gate head — built binary, not dev server — because (a) the OVH deployment is not reachable from the browser seat and (b) the deployed OVH binary (39e95d9, sha 6d2f8762 per P39-07) predates P39-03 UI unify and P39-04 favicon (see N1).
Local binary: `/opt/data/tmp/probe123/P39/p3905_bin`, `PROBE v1.20.18`, sha256 `feea43a523a0d480e8c861a17ce322f4a289a445ea0b17fe00976753eb23a842`, built at 0d70c538 with `GOFLAGS=-mod=vendor` (GOROOT /opt/data/sdk/go1.25.0-stock). Served embedded `web/dist` at `http://127.0.0.1:19705`, `--allowed-cidr 127.0.0.1/32`, no mock API.

## Verdict table

| gate | method | evidence | verdict |
|---|---|---|---|
| G1 user-journey walk on the built UI | browser walk on the locally built binary at 0d70c538; 4 numbered steps below with computed styles + screenshots | `/opt/data/tmp/probe123/P39/p3905_dashboard.png`, `p3905_dropdown_settings.png`, `local_favicon.ico`, `local_favicon_hdr.txt`, `p3905_serve.log`; steps 1-4 below | **PASS** |
| G2 topology: radxa `type=server` with relayed children, no radxa-e54c, A-P1..A-P4 re-run | live GET /api/v1/topology on OVH (nsenter route) + A-P1..A-P4 commands | `/opt/data/tmp/probe123/P39/g_topology.json`, `g_exec_dietpi-arr_hostname.json`, `g_exec_radxa_hostname.json`, `g_agents.json` | **PASS** |
| G3 no client break: dietpi-arr exec exit 0 | live POST /api/v1/agents/dietpi-arr/exec `{"command":"hostname"}` | `g_exec_dietpi-arr_hostname.json` | **PASS** |
| G4 suites quoted at the gate head | `web: CI=true npx vitest run`; `go test ./internal/server -run TestP39_01`; `go build ./cmd/probe` | `p3905_vitest.log`; counts below | **PASS** |

## G1 — numbered user-journey walk (built binary, head 0d70c538)

Setup: `p3905_bin serve --addr 127.0.0.1:19705 --allowed-cidr 127.0.0.1/32 --token <operator token> --operator-db .../p3905_ops.json --admin-password <local>`; login page -> admin login -> 48-char operator token in localStorage. Dashboard shows `/health` identity `host 81ceaa34591f`, `addr 81ceaa34591f:19705`, `version v1.20.18` and its local registry (3 stale agents from earlier local runs — local scratch state, not the production fleet).

1. **Dashboard fonts/colours — PASS.** Computed styles (Chromium, 780x380 viewport):
   - `body` font `Inter, system-ui, -apple-system, sans-serif`, size 14px, colour `rgb(224, 224, 224)`, background `rgb(10, 10, 15)`.
   - page heading (`Dashboard`) font `"JetBrains Mono", "Fira Code", monospace`.
   - tokens resolve: `--bg=#0a0a0f`, `--bg-card=#161622`, `--bg-input=#12121a`, `--green=#008a00`, `--text=#e0e0e0`, `--text-dim=#6a6a7a`, `--font-sans="Inter", system-ui, -apple-system, sans-serif`, `--font-mono="JetBrains Mono", "Fira Code", monospace`.
   - `document.fonts`: Inter 400/500/600/700 `loaded`, JetBrains Mono 400/600/700 `loaded` (the faces are embedded and loaded, not fallback-only).
   - Screenshot: `p3905_dashboard.png` (sha256 prefix `4fa036ab7b358fbc`).

2. **Dropdown with the styled component on two pages, keyboard arrow/enter/escape — PASS.**
   - Native `<select>` count = **0** on all 8 pages checked (`/settings`, `/tasks`, `/transfers`, `/sensors`, `/flows`, `/agents`, `/credentials`, `/builds`); StyledSelect `[role=combobox]` triggers found on Settings (1), Transfers (1), Sensors (1), Agents (1), Credentials (1), Builder (3).
   - Settings `operator` role select: options `admin, operator, viewer`. Focus -> `ArrowDown`: `aria-expanded=true`, `aria-activedescendant=:r0:-1`, option list rendered. Second `ArrowDown`: active highlight moved to `viewer` (`background rgba(0, 138, 0, 0.2)`, `color rgb(0, 138, 0)`). `Enter`: `aria-expanded=false`, `[role=listbox]` removed, trigger text `viewer ▾`. Reopen -> `Escape`: closed, listbox gone, trigger text unchanged (`viewer ▾`).
   - Builder page (2nd page): `windows` select, options `windows, linux, darwin, android`; focus + `ArrowDown` opened (`aria-expanded=true`, 4 options), `ArrowDown` + `Enter` -> trigger text `linux ▾`, closed.
   - Screenshot of the open menu: `p3905_dropdown_settings.png`.

3. **Highlighting/glow on hover + focus — PASS.** Measured after disabling CSS transitions (`*{transition:none}`) because the headless harness tab reports `visibilityState: hidden` and CSS transitions do not advance — instrumentation note N3, not a product defect; hover matched via CDP `CSS.forcePseudoState`.
   - Sidebar nav link (Agents) `:hover`: `background rgba(0, 138, 0, 0.1)`, `color rgb(0, 138, 0)`, `border-left rgb(11, 119, 26)`, `box-shadow rgba(0, 138, 0, 0.04) 0px 0px 12px 0px`, `.nav-icon opacity 1`, `.nav-icon filter drop-shadow(rgba(0, 138, 0, 0.6) 0px 0px 4px)`.
   - StyledSelect trigger `:hover`: `background rgb(26, 26, 40)`, `border rgba(0, 138, 0, 0.6)`, `box-shadow rgba(0, 138, 0, 0.5) 0px 0px 0px 1px, rgba(0, 138, 0, 0.2) 0px 0px 10px 0px`.
   - StyledSelect trigger `:focus-visible`: `outline none`, `box-shadow rgba(16, 185, 129, 0.55) 0px 0px 0px 2px, rgba(0, 138, 0, 0.28) 0px 0px 14px 0px`, `border rgb(42, 42, 58)`.
   - Open menu (trigger `aria-expanded=true`): trigger hover look (green border + glow); menu `background rgb(22, 22, 34)`, `border rgb(42, 42, 58)`, `box-shadow rgba(0, 0, 0, 0.6) 0px 4px 16px 0px, rgba(0, 138, 0, 0.06) 0px 0px 12px 0px`; selected+active option `background rgba(0, 138, 0, 0.2)`, `color rgb(0, 138, 0)`, `border rgba(0, 138, 0, 0.5)`.

4. **Favicon requested from the server — PASS (with capture limit).** Local build: `/` has 7 `link[rel*=icon]` entries (`/favicon.svg`, `/favicon-48x48.png`, `/favicon-32x32.png`, `/favicon-16x16.png`, `/favicon.ico`, shortcut `/favicon.ico`, `/apple-touch-icon.png`). `GET /favicon.ico` -> `HTTP/1.1 200 OK`, `Content-Length: 8025`, `Content-Type: image/vnd.microsoft.icon`, sha256 `ea3ea9fa587964bb01b72985410670be16ad30050a591c765e644fc93e7a825a` == `web/dist/favicon.ico`; `GET /favicon.svg` -> `200`, `Content-Type: image/svg+xml`, 2618 B. The headless viewport screenshot does not include browser chrome, so the tab-strip pixels themselves are not captured; the tab icon is the browser's use of these `rel=icon` links plus the 200 image response.

## G2 — live topology on OVH (measured 20:53Z, 2026-12-30)

`GET /api/v1/topology` node `radxa` (full JSON, `g_topology.json`):
```json
{"id":"radxa","type":"server","name":"radxa","version":"1.20.18","modes":"listen=:7701","active":true,
 "children":[{"id":"relay/fwd-srv-073dd2f8/dietpi-arr","type":"agent","name":"relay/fwd-srv-073dd2f8/dietpi-arr",
   "version":"1.20.18","relayed":true,"via":"radxa","active":true,"forwarded":true}],
 "aliases":["fwd-srv-073dd2f8"],"identity_confidence":"explicit","host_id":"b4807ccae71c",
 "advertises":true,"advertised_children":0}
```
Edges: `server -> radxa (relay)`, `radxa -> relay/fwd-srv-073dd2f8/dietpi-arr (relayed)`, `server -> dietpi-arr (direct)`, `server -> gorproxmox (direct)`, `server -> gorproxmox-443 (direct)`.
Nodes: `server(server)`, `radxa(server)`, `dietpi-arr(agent)`, `gorproxmox(agent)`, `gorproxmox-443(agent)`.

A-P1..A-P4:
- **A-P1** `.nodes[] | select(.id=="radxa") | .type` -> `server` — **PASS**.
- **A-P2** children -> `["relay/fwd-srv-073dd2f8/dietpi-arr"]`; aliases -> `["fwd-srv-073dd2f8"]` — **PASS**.
- **A-P3** nodes id `radxa-e54c` -> `0`; nodes `type=="agent" and id in (radxa, radxa-e54c)` -> `0` — **PASS**. `GET /api/v1/agents` ids: `gorproxmox`, `gorproxmox-443`, `radxa`, `relay/fwd-srv-073dd2f8/balrog-win`, `relay/fwd-srv-073dd2f8/dietpi-arr`, `dietpi-arr` (no `radxa-e54c`) — `g_agents.json`.
- **A-P4** `POST /api/v1/agents/dietpi-arr/exec {"command":"hostname"}` -> `{"ok":true,"data":{"duration_ms":1,"exit_code":0,"principal":"dietpi",...,"stdout":"DietPi-NAS\n"}}`; `POST /api/v1/agents/radxa/exec` -> `{"ok":true,"data":{"duration_ms":10,"exit_code":0,"principal":"root",...,"stdout":"b4807ccae71c\n"}}` — **PASS** (`g_exec_dietpi-arr_hostname.json`, `g_exec_radxa_hostname.json`).
- **A-P5/A-P6/A-P7** (not in this brief's A-P1..A-P4 row set; P39-02 measured them): A-P5 rerun here — `go test ./internal/server -run TestP39_01` ok 0.038s, `TestP39_01_TopologyServerType` 3 sub-cases PASS and `TestP39_01_OldRelayUnchanged` PASS; A-P6 covered by vitest 89 pass incl. `src/p39_03_ui_unify.test.ts`; A-P7 `grep -n server_role internal/relay/mux.go internal/relay/relay.go` in tree at 0d70c538: `mux.go` field and `relay.go` `ServerRole: strings.TrimSpace(r.cfg.ListenAddr) != ""`.

## G3 — no client break

`dietpi-arr` exec through the radxa server path: `exit_code 0`, `stdout "DietPi-NAS\n"`, principal `dietpi` (20:54:15Z). Agent row `relay/fwd-srv-073dd2f8/dietpi-arr` status `active`. **PASS.**

## G4 — suites at the gate head 0d70c538

```
web: CI=true npx vitest run
  Test Files  15 passed (15)
       Tests  89 passed (89)
   Duration  43.69s
go test ./internal/server -run TestP39_01 -count=1
  --- PASS: TestP39_01_TopologyServerType (3 sub-cases) 0.02s
  --- PASS: TestP39_01_OldRelayUnchanged 0.00s
  ok  github.com/falke-ai-circuit/probe/internal/server  0.038s
go build ./cmd/probe -> exit 0 (PROBE v1.20.18, sha256 feea43a5...)
```
`git status --porcelain` = 0 before this record commit.

## Findings / notes

- **N1 (material, outside the gate rows, open item): the live OVH deployment still serves the pre-P39-03/04 UI.** `GET /` on OVH returns the 445-byte index with `/assets/index-UsDgK_Um.js` + `/assets/index-zQE7acMa.css` (the 39e95d9 build) and **no** favicon links; `GET /favicon.ico` returns `HTTP/2 200`, `content-type: text/html; charset=utf-8`, 445 bytes (SPA fallback, not the 8025-byte icon). The deployed binary sha 6d2f8762 was built at 39e95d9, which precedes P39-03 (543e384) and P39-04 (89942b6). The owner-visible live site therefore does **not** yet show the unified fonts/colours, StyledSelect dropdowns, hover/focus glow, or the P39-04 favicon; those were verified here on the built binary at 0d70c538 (`p3905_dashboard.png`, `p3905_dropdown_settings.png`). A release cut + redeploy of the 0d70c538 (or later) binary is needed to put them on 139.99.209.235. Evidence: `g_ovh_index.html`, `g_ovh_favicon_ico.bin`, `g_ovh_favicon_hdr.txt`.
- N2: OVH access route — direct `https://139.99.209.235` from this seat: connect failure; browser seat: `403 forbidden` (IP filter). Live reads used `pct exec 100` -> `nsenter -t <container pid> -n curl https://127.0.0.1:7701` (container loopback 127.0.0.1 is allowlisted). That is the container's own listener; results match P39-07's A3 (same node JSON, same exec outputs).
- N3: the harness Chromium reports `matches('(hover: hover)') = false` and `document.visibilityState = hidden`; hover/focus computed styles were read with CDP `CSS.forcePseudoState` and transitions disabled (`*{transition:none}`). Keyboard dropdown behaviour and open/selected menu styles were measured without forced state.
- N4 (pre-existing, carried from P39-07): the radxa peer record carries `listen:":7701"` (required for `server_role`, `relay.go:482`) and the peer manager then attempts its own downstream listener on `:7701` (`bind: address already in use`, gave up after 35 attempts in 15s); the child was restored after a dietpi restart and is present/active in this measurement. The radxa node's `advertised_children` is `0` (pre-existing, P36-12G sealed-advertise note).
- N5: `dietpi-arr` appears in three forms on OVH: relayed child `relay/fwd-srv-073dd2f8/dietpi-arr` (active), an inactive registry row `dietpi-arr`, and a `server -> dietpi-arr (direct)` edge — pre-existing topology shape, not touched by P39.
- N6: local scratch server shows 3 stale local agents (`p3307`, `p3307r`, `supcapem`, v1.20.14) from earlier local test runs in `/tmp`; local scratch state only, unrelated to the live fleet.

P39-05 PASS — /opt/data/tmp/probe123/P39/P39-05_GATE.md · sha 0d70c538eff01e6cfd7a5437a6cacfa1e405bcae · suite vitest 15 files/89 tests pass (43.69s), go TestP39_01 ok 0.038s (3 sub + 1), build 0 · open: live OVH still serves the pre-P39-03/04 UI (index-UsDgK_Um.js, /favicon.ico 200 text/html) — needs release cut + redeploy; radxa `:7701` peer-listener EADDRINUSE attempts (P39-07 note)
