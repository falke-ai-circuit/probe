# P36-09F — FIX F1: after screenshot now shows the cross-server clients card

unit: P36-09F
workflow: wf_probe1
milestone: P36
owner: coder=P36-09F SCREENSHOT RECAPTURE + ARTEFACT s4 CORRECTION
repo: /opt/data/workspace-operative/probe (branch main, head 66bc56c, tree clean)
gate_addressed: /opt/data/tmp/probe123/P36/P36-09_REVIEW.md §4 F1
reviewed_by: pending
verdict: pending
verdict_sha_of_head: 66bc56c (product code unchanged; the record commit that adds this file touches .workflow/reviews/ only)

## 1. What was wrong (F1, from P36-09)

The old `p3608_Dashboard_after.png` was 780×380 — cropped at the bottom of the
graph card, so the "Clients via other servers (1)" card existed in the harness
HTML but not in the frame. P36-08 artefact §4 claimed the shot showed it.

## 2. What was done (no product code touched)

- Captured both harness pages with headless Chromium at one fixed frame:
  `--headless=new --no-sandbox --disable-gpu --hide-scrollbars
  --window-size=1000,700 --virtual-time-budget=3000 --screenshot=…`
  (`/opt/hermes/tools/chromium-1254/chrome-linux64/chrome`), over
  `http://127.0.0.1:8933/p3608_Dashboard_{before,after}.html`.
- Fixed the after harness's status cell to the real `StatusBadge` markup —
  `<span class="badge badge-green">active</span>` (`web/src/components/StatusBadge.tsx`;
  `.badge-active` does not exist in `index.css`, it rendered as bare text).
- Re-captured `p3608_Dashboard_after.png` after that fix; copied the full-height
  before capture to `p3608_Dashboard_before.png` (same 1000×700 frame).
- Vision-inspected both PNGs (stated below).
- Corrected `P36-08_CROSS_SERVER_CLIENTS.md` §4 (new sizes, md5, what each frame
  shows, harness note about the badge class).

## 3. Evidence

    p3608_Dashboard_before.png  1000x700  23516 B  md5 5d86c576f4dd113af8ec2a1c71ae20e3
    p3608_Dashboard_after.png   1000x700  39935 B  md5 8ed281f31d8c78c0c0db37a850be95a2

vision_analyze on before: header `Dashboard` / `PROBE server overview and quick
stats`, TOPOLOGY card with `radxa-e54c`, `operator`, `edge-1`, `v1.20.14`, the
solid relay line and the dashed line — no `via` line, no card/table below; the
rest of the frame is empty black.

vision_analyze on after: same header and graph, now with `via radxa-e54c` under
`edge-1`, then card `CLIENTS VIA OTHER SERVERS (1)` with headers `CLIENT |
ORIGIN SERVER / CONNECTION | STATUS | PATH` and row `edge-1 | radxa-e54c |
active (green badge pill) | announced`.

## 4. Scope check

- Product code, test cell, dist bundle: untouched. Base head was 66bc56c
  (P36-09 gate above 991e385).
- Committed ONE record commit in /opt/data/workspace-operative/probe: copies of
  P36-09F_FIX.md and the corrected P36-08_CROSS_SERVER_CLIENTS.md under
  `.workflow/reviews/` only (message begins `P36-09F: record F1 fix`). No source,
  no test, no dist changed; `git diff 991e385..origin/main -- web internal cmd`
  → empty. `991e385` itself is unchanged.
- Nothing deployed; no server/DNAT/compose change; no Go touched.

## 5. Files changed

- /opt/data/tmp/probe123/P36/shots/p3608_Dashboard_before.png (re-captured 1000×700)
- /opt/data/tmp/probe123/P36/shots/p3608_Dashboard_after.png (re-captured 1000×700)
- /opt/data/tmp/probe123/P36/shots/p3608_Dashboard_after.html (status cell class → real `badge badge-green`)
- /opt/data/tmp/probe123/P36/P36-08_CROSS_SERVER_CLIENTS.md (§4 rewritten)
- /opt/data/tmp/probe123/P36/P36-09F_FIX.md (this file)

P36-09F PASS — /opt/data/tmp/probe123/P36/P36-09F_FIX.md · sha 66bc56c (code) + record commit touching .workflow/reviews only · evidence 1000×700 before 23516 B md5 5d86c576 / after 39935 B md5 8ed281f3, after shows card + via radxa-e54c + green active badge · open: none for F1 (Go follow-up: live OVH peer advertises 0 children)
