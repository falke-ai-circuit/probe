# P36-15 — SIDEBAR-TOGGLE WHITE STRIP

- unit: P36-15 (wf_probe1, milestone P36, journey irregularity 1)
- owner: coder
- repo: /opt/data/workspace-operative/probe, main
- base: `f3ad4a9`, commit `fbf44b6`
- close header: reviewed_by: pending · verdict: pending · verdict_sha_of_head: fbf44b6

## 1. Cause (verified on disk)

`web/src/components/Sidebar.tsx:27` renders `<button class="sidebar-toggle">` unconditionally; `web/src/index.css`
had a `.sidebar-toggle` rule ONLY inside `@media (max-width: 768px)`. At desktop width the button fell back to
UA chrome — computed `background rgb(239, 239, 239)`, `color rgb(0, 0, 0)`, `border 2px rgb(0, 0, 0)`,
rect 15.95×900 at x=0 (browser measurement below). Pre-existing, not introduced by P36-06.

## 2. Fix — desktop hides the toggle

Chosen option: **hide above 768px**. Reason: the left sidebar is persistent at desktop width
(`--sidebar-width: 240px`, `.sidebar` is a flex column beside `.main-content`), so a hamburger there has nothing
to toggle; the mobile option made it a stray floating control next to the logo.

`web/src/index.css`
- new base rule `.sidebar-toggle` outside any media query, on the P36-06 tokens: `background: var(--bg-card)`,
  `border: 1px solid var(--border-glow)`, `color: var(--green)`, `border-radius: var(--radius)`,
  `width/height: 40px`, `position: fixed; top: 12px; left: 12px; z-index: 200; display: flex`.
- `.sidebar-toggle:hover` uses `var(--hover-bg-strong)`, `var(--hover-shadow)` (no raw colour literal).
- `@media (min-width: 769px) { .sidebar-toggle { display: none; } }`.
- the duplicate mobile `.sidebar-toggle` block inside `@media (max-width: 768px)` removed (base rule carries the
  identical declarations, so the mobile toggle below 768px is unchanged).

`web/src/style-tokens.test.ts` — new cell **T5 (P36-15)** inside the P36-06 describe:
- base `.sidebar-toggle` rule exists outside `@media`; contains `var(--bg-card)` and `var(--green)`; no raw
  colour literal (`COLOUR_LITERAL` regex);
- a `@media (min-width: 769px)` rule targets `.sidebar-toggle` with `display: none`;
- the mobile side keeps it visible (no `display: none` in the max-width: 768px block; base has `display: flex`).

## 3. Measurement (real browser, computed style)

Headless Chromium over the harness pages `/opt/data/tmp/probe123/P36/shots/p3615_{before,after}.html`
(stylesheet `p3615_{before,after}.css` = `git show f3ad4a9:web/src/index.css` and the new `web/src/index.css`),
same DOM (`app-layout` + `.sidebar` + `<button class="sidebar-toggle">`):

```
                       width 1440                            width 390
before  display=block, bg=rgb(239, 239, 239),        display=flex, bg=rgb(10, 15, 10),
        color=rgb(0, 0, 0), border=2px rgb(0,0,0),   color=rgb(0, 255, 65), border=1px rgba(0,255,65,.15),
        rect=[0, 0, 15.95, 900]                       rect=[12, 12, 40, 40]
after   display=none, bg=rgb(10, 15, 10),             display=flex, bg=rgb(10, 15, 10),
        color=rgb(0, 255, 65), border=1px rgba(0,255,65,.15),  color=rgb(0, 255, 65), border=1px rgba(0,255,65,.15),
        rect=[0, 0, 0, 0]                              rect=[12, 12, 40, 40]
```

Screenshots (Chromium `--headless=new --window-size=1200,300`):
- `shots/p3615_desktop_before.png` 20757 B md5 `db360470f59848096b6e5d024fbe4aa1` — vision: a solid white vertical
  strip along the extreme left edge full height (≈10–12 px in the 1200 px frame), black hamburger icon on it.
- `shots/p3615_desktop_after.png` 20207 B md5 `6b8eefdb4a3a8e0b3b6976a71a9cf7b0` — vision: no white strip, the left
  edge is dark; sidebar and Dashboard heading unchanged, no layout break.

## 4. Suite

- `cd web && CI=true npx vitest run` → Test Files 13 passed (13), Tests 80 passed (80) (was 79 + T5)
- `npm run build` → ✓ built in 5.41s; dist `index-D3cEj7hH.js`, `index-zQE7acMa.css`
- `go build ./...` exit 0 · `go vet ./...` exit 0 (no Go file touched)
- `git show --stat fbf44b6`: index.css 38 lines changed, style-tokens.test.ts +62, dist rebuilt

## 5. Open item

- Mobile toggle behaviour below 768px is kept by construction (base `display: flex`, 40×40 at 12,12) but was not
  re-run through the P36-13 journey harness in this unit; a screenshot at 390 px is owed if the journey is re-cut.

## 6. Close

P36-15 PASS — /opt/data/tmp/probe123/P36/P36-15_SIDEBAR_TOGGLE.md · sha fbf44b6 · suite web 13 files/80 passed, npm build exit 0, go build 0 vet 0 · open: mobile <768px toggle kept by CSS (display:flex 40x40) but not re-shot in the journey harness
