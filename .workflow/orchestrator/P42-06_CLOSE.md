```
unit: P42-06
workflow: wf_probe1
milestone: P42 — PROBE LOOK ROUND 2 (owner-reported look fixes, 2026-12-31)
owner: orchestrator
reviewed_by: reviewer
verdict: PASS
verdict_sha_of_head: ad815e23c12a85015deb82134e4a13f28962c654
sha: ad815e23c12a85015deb82134e4a13f28962c654
```

**Commit:** ad815e23c12a85015deb82134e4a13f28962c654

# P42-06 — CLOSE P42 (favicon, theme + glows, font, deploy, gate)

owner verbatim (2026-12-31): favicon = the supplied image; "theme is too cartoonish also and we lost
glows on dashboard"; "font is shitty i think we used something more computer system like terminus";
"mantle is example of very sexy style and fonts etc, however we have a different colouring".

## Verification

| # | Check | Evidence (from disk) | Verdict |
|---|-------|----------------------|---------|
| V1 | every P42 unit closed with an artefact on disk | 8 units, all closed: P42-01_FAVICON.md 8,583 B (01d59ec), P42-01R_FAVICON.md 6,515 B (content 0cc9930, record 60276e7), P42-02_THEME_GLOWS.md 6,413 B (5001dc3 / ba02bfc), P42-03_FONT.md 7,241 B (2d4765b / b8849b0), P42-04_CUTOVER.md 6,654 B (d62b84e / 3819207), P42-05_GATE.md 9,070 B (3819207 / 594afbb), P42-07_DOCS.md 6,181 B (d3d7177 / ad815e2), P42-06 this close | PASS |
| V2 | owner ask (1) favicon = the supplied mark | P42-01 then P42-01R: transparent green stroke `#2dff70` with glow, no tile, six assets byte-identical public/dist; deployed P42-04 (favicon.ico 6225 B, favicon.svg 1424 B); P42-05 gate item 1 PASS with corner RGBA alpha and checkerboard proofs | PASS |
| V3 | owner ask (2) theme not cartoonish + dashboard glows back | P42-02 (radius 3px, calmer hover, `--accent: #2ed66a`) then served-CSS measurement at P42-04/P42-05: glow 73, dashboard-glow 6, border-glow 24 with `--dashboard-glow`/`--graph-node-glow` present | PASS |
| V4 | owner ask (3) computer-system UI font | P42-03: self-hosted Terminus (woff2 30,936 B + ttf 118,548 B + licence, local @font-face, no CDN); P42-05 gate item 3 PASS: document.fonts Terminus loaded, computed body font-family Terminus-first | PASS |
| V5 | deployed on both hosts | P42-04: OVH CT100 operator-op01-probe-1-v12014 and radxa probe-radxa-v12014 on build b8849b0; served assets index-Booq8t7_.css + index-C8s5wcH2.js equal the repo dist hashes; topology 5 nodes; relayed exec 200 (`hostname` → DietPi-NAS) after the DietPi client restart; rollback path recorded | PASS |
| V6 | reviewer gate on the DEPLOYED probe | P42-05 PASS, reviewed_by reviewer, screenshots p4205_dash_default.png / p4205_agent_theme.png / p4205_favicon_checker_served.png; carried P42-04 items re-measured (EADDRINUSE 0 in 30m, relayed child active via radxa) | PASS |
| V7 | docs | CHANGELOG.md at d3d7177 (29+/7-): entries for P42-02 (theme + glows), P42-03 (Terminus), P42-01R (transparent set) and the P42-01 entry revised to point at P42-01R; README.md left unchanged — grep finds no UI-asset/font section to update (P42-07 artefact, Acceptance 3) | PASS |
| V8 | head and what ships | head ad815e2 (P42-07 record, pushed, worktree clean, == origin/main); docs commit d3d7177; deployed build b8849b0 | PASS |

## LEGACY + STRUCTURE

- Deleted paths in the milestone window: `git log --diff-filter=D --name-only 319f577..HEAD` lists
  `web/dist/assets/index-BP4srehx.css` and `web/dist/assets/index-hqYLtLGI.css` — hashed build
  outputs superseded by the re-hashed dist bundles; no source, test or config path was removed.
- Structure: the probe repo has README.md and DESIGN.md but no ARCHITECTURE.md; the P42 changes are
  additive to the web token layer (`web/src/index.css` single `:root` token block, zero raw colour
  literals outside `:root`) plus `web/public/fonts/` (Terminus woff2/ttf + licence). Debt named: no
  ARCHITECTURE doc covering the web token/font layer — carried as the same P41 note, not booked.
- Kept on purpose: the P39-03 / P41-10 CHANGELOG lines (Inter + JetBrains Mono, cyan-P favicon) stay
  as history; they are superseded by the P42 entries (stated in P42-07).

## DOCS:

- CHANGELOG.md — P42-02, P42-03, P42-01R entries added and the P42-01 entry revised (commit d3d7177).
- README.md — unchanged: no UI-asset/font section exists (grep quoted in P42-07_DOCS.md).

## Open items

- Single Terminus weight ships, so bold is synthetic (P42-03) — follow-up only if a true bold face is wanted.
- `/favicon.ico` content-type is `image/x-icon`, not `image/vnd.microsoft.icon` — browsers accept it, not owner-visible (P42-04/P42-05).
- peer listen `:7701` EADDRINUSE retries were logged during cutover; 0 in the 30-minute window measured at P42-05.
- a relayed child re-registers only after the DietPi probe-client restart (P42-04; same as P41-07) — operational note.
- P41 residual unchanged: window-scoped capture on the relayed host was never re-measured (carried from P41-09).

## Review basis

The close record was composed by the orchestrator lane. The acceptance the milestone rests on is the
reviewer's own gate at P42-05 (`/opt/data/tmp/probe123/P42/P42-05_GATE.md`, reviewed_by reviewer,
verdict PASS) walked on the DEPLOYED probe at build b8849b0, record 594afbb.

## Milestone

P42 closes: 8 units closed (P42-01, P42-01R, P42-02, P42-03, P42-04, P42-05, P42-07, P42-06).
