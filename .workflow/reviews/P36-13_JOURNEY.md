``` 
unit: P36-13
workflow: wf_probe1
milestone: P36 — USER JOURNEY ON THE BUILT APP (G-USER-JOURNEY)
owner: conductor=P36 USER JOURNEY ON THE BUILT APP
reviewed_by: pending
verdict: PASS
verdict_sha_of_head: 3eb9de241e69150469e8b68886f3986366e19d87
artefact: /opt/data/tmp/probe123/P36/P36-13_JOURNEY.md
evidence: /opt/data/tmp/probe123/P36/journey/ (6 PNG, 1280x900, + walk.json)
repo: /opt/data/workspace-operative/probe (main)
measured: 2026-12-28
```

# P36-13 — USER JOURNEY (built app, real stack)

## Build walked

- Repo `/opt/data/workspace-operative/probe`, main head `3eb9de241e69150469e8b68886f3986366e19d87` (P36-12G), clean tree.
- Web built from that HEAD: `cd web && npm run build` → exit 0, `1822 modules transformed`, `dist/assets/index-BtwJUjoY.css 27.16 kB`, `dist/assets/index-ZGVjav2C.js 367.64 kB` — byte-identical to the committed dist (`git status --porcelain` empty after build).
- Go binaries built from the same HEAD: `probe --version` → `PROBE v1.20.14`, plus `probe-client`.
- **Built app walk** (no deploy): `probe serve --addr 0.0.0.0:7801 --e2e=false --admin-password … --allowed-cidr 0.0.0.0/0` with a fresh operator DB; server serves the embedded `web/dist`. Real stack, real `/api/v1` responses, no mocked API:
  - real `probe relay --upstream ws://127.0.0.1:7801/ws --relay-id radxa-e54c --listen 127.0.0.1:7811` with a real `probe-client` (`edge-1`) attached downstream;
  - real `probe-client` (`direct-1`) attached directly to the server;
  - real `probe-client` v1.20.13 (arm64, the P36-03I install) **on DietPi-NAS 100.73.49.63**, name `dietpi-arr`, connected to the built server through an SSH reverse tunnel (its existing client on OVH was left running and untouched; this is not a locally fabricated loopback agent).
- Browser: Chrome via browser-use, Desktop 1280x900, operator login `admin` through the real login form.
- NOTE: live OVH deployment v1.20.14 predates P36-08..P36-12 and was not used. The built server was run with `--e2e=false` because P36-12F established that under default `--e2e=true` a sealed client's `advertised_children` name is empty; the real relay cannot name a sealed child. That is a stated posture of this walk, not a mocked path.

## Walk log (F1..F8)

| # | flow | result | evidence |
|---|------|--------|----------|
| F1 | Dashboard renders clients as CIRCLES with live status | **PASS** — 3 `data-node-kind="client"` groups (`dietpi-arr v1.20.13`, `direct-1 v1.20.14`, `relay/radxa-e54c/edge-1 v1.20.14`), each 2 `<circle>` (outer r22 + core r7), 0 `<rect>`; graph server rect 68×44 (rx none) and relay rect 48×48 (`rx="4"`), 0 polygons; TOTAL AGENTS 3 / ACTIVE AGENTS 3 | journey/02_dashboard.png, journey/06_dashboard_final.png |
| F2 | Cross-server announced clients visible, origin label, live status badge, path, deduped, graph `via <origin>` | **PASS** — card title `Clients via other servers (1)`; row `relay/radxa-e54c/edge-1 // radxa-e54c // active // forwarded`; status badge `class="badge badge-green"` text `active`; graph carries `via radxa-e54c`; page text contains the edge id 2× total (1 graph label + 1 panel row = once per view, deduped) | journey/02_dashboard.png, journey/06_dashboard_final.png |
| F3 | Hover states use one token set; computed colours match index.css vars | **PASS** — real mouse hover: `.sidebar-nav a` bg `rgba(0, 255, 65, 0.04)` = `--hover-bg`, color `rgb(0, 255, 65)` = `--green`, border-left `rgb(0, 204, 51)` = `--green-dim`; `table tr:hover td` bg `rgba(0, 255, 65, 0.04)` = `--hover-bg`; `.card:hover` border `rgba(0, 255, 65, 0.15)` = `--border-glow`, box-shadow `rgba(0, 255, 65, 0.04) 0px 0px 12px 0px` = `--hover-shadow`; no white-native select/option (see F4). Irregularity 1 booked (sidebar-toggle) | journey/03_agents.png, journey/04_transfers.png |
| F4 | Dropdowns dark and consistent on ≥2 pages (Agents, Transfers) + option | **PASS** — Agents select: bg `rgb(6, 10, 6)` = `--field-bg #060a06`, fg `rgb(200, 230, 200)` = `--field-fg #c8e6c8`, border `rgb(26, 42, 26)` = `--field-border #1a2a1a`, 4 options, option bg `rgb(10, 15, 10)` = `--option-bg #0a0f0a`, option fg `rgb(200, 230, 200)` = `--option-fg #c8e6c8`; Transfers select identical tokens, 7 options (`All` / `In Progress` / `Completed` / `Failed` / `Paused` / `Pending` / `Cancelled`); both selects classless — one global `select` rule, no per-page divergence; option rule `select option` only (no hover override → stays `--option-bg`/`--option-fg`) | journey/03_agents.png, journey/04_transfers.png |
| F5 | Agents page shows dietpi-arr as a real peer with live status | **PASS** — row: `dietpi-arr // linux/arm64 // active (badge badge-green) // 83% // exec…update // direct // 12/28/2026, 12:25:07 PM`; `/api/v1/agents` row `dietpi-arr arch=arm64 version=1.20.13 status=active`; peer is the real arm64 probe-client on DietPi-NAS over SSH reverse tunnel (not loopback-invented), existing OVH client untouched | journey/03_agents.png |
| F6 | Dashboard still shows direct clients unchanged (peer node kept; direct client no origin) | **PASS** — `direct-1` group: 2 circles, 0 rects, no `via` text, not present in the cross-server panel (`panelContainsDirect=false`); peer node `radxa-e54c` kept as relay `rect 48×48 rx=4` with its child; `via` labels = `["via radxa-e54c"]` only | journey/06_dashboard_final.png |
| F7 | Plain landing / login screen | **PASS** — unauthenticated `/` renders PROBE login: `PROBE`, `PLATFORM FOR REMOTE OPERATIONS & BRIDGE ENVIRONMENT`, `host 81ceaa34591f`, `addr 81ceaa34591f:7801`, `version v1.20.14`, `LOCAL`, `DETAILS`, `USERNAME`, `PASSWORD`, `Sign In`; sign-in through the form lands on Dashboard | journey/01_login.png |
| F8 | One command/exec path | **PASS** — Agent detail `direct-1`, TERMINAL tab: `$ echo p3613-journey-7f3a9c` → stdout `p3613-journey-7f3a9c`; header `Agents > direct-1 > TERMINAL · active` | journey/05_exec_direct-1.png |

DOM/text facts quoted above were read from the live built page in the browser (`document.body.innerText`, computed styles, SVG DOM); PNGs are the real browser frames (1280×900, md5 distinct).

## Irregularities (non-blocking, to book as units)

1. **`.sidebar-toggle` renders as a UA-native white strip on every desktop page.** `web/src/index.css:904` styles `.sidebar-toggle` (background `var(--bg-card)`, border `var(--border-glow)`, 40×40) only inside `@media (max-width: 768px)`; at desktop widths there is no base rule, so the always-rendered `<button class="sidebar-toggle">` (Sidebar.tsx:27) computes `background rgb(239, 239, 239)`, `color rgb(0, 0, 0)`, `border rgb(0, 0, 0)`, 26×900 px at x=0 — the white strip visible in 02/03/04/05. Fix: base rule on the interaction tokens + hide above 768px (or show it consistently). Pre-existing, not introduced by P36-06 (its sweep covered hover/menu/select rules); out of that gate's scope.
2. **Cross-server panel Client cell shows the composed id** `relay/radxa-e54c/edge-1` while Agents shows the short name `edge-1`, because the relay advertises `Name = clientID(relayID, name)` (internal/relay/relay.go:38-75). Cosmetic only; ids consistent, link resolves. Optional unit: advertise short name separately or strip the prefix in the panel.

## Notes (measured, not defects)

- The cross-server row's PATH reads `forwarded` (not `announced`) because this child is a live relay channel (`forwarded: true` in `/api/v1/topology`); `forwarded` is the truthful value of the pair `forwarded|announced`.
- The dashboard graph labels the child by its full id `relay/radxa-e54c/edge-1` (same composed-id cause as irregularity 2).
- Live OVH `advertised_children=0` is not treated as a failure: that deployment predates P36-08..P36-12 and needs a release cut; this walk used the built HEAD locally. No deploy performed.

P36-13 PASS — /opt/data/tmp/probe123/P36/P36-13_JOURNEY.md · sha 3eb9de2 · flows 8/8 PASS · open: `.sidebar-toggle` renders a white UA-native strip on desktop (booked unit)
