VERDICT PASS P36-15 sidebar-toggle white strip fbf44b6 · web 13 files / 80 passed · build exit 0 · go build 0 vet 0 · T5 mutation red · open: mobile <768px toggle measured by CSS only (no re-shot in the P36-13 journey)

# P36-15G — GATE of P36-15 (SIDEBAR-TOGGLE WHITE STRIP)

```
unit: P36-15G
workflow: wf_probe1
milestone: P36
owner: reviewer=P36-15G GATE (P36-15)
reviewed_by: reviewer
verdict: PASS
verdict_sha_of_head: ca47b956b7d07abfb2bb8f687f66e51548930ad3
repo: /opt/data/workspace-operative/probe (main, clean, HEAD == origin)
head: ca47b95 (P36-15 record), parent fbf44b6 (P36-15 fix), parent f3ad4a9 (P36-14 record)
child artefact: /opt/data/tmp/probe123/P36/P36-15_SIDEBAR_TOGGLE.md (4550 B)
measured: 2026-12-28
```

SHAPE: `SHAPE reuse web/src/index.css:.sidebar-toggle` — base rule built on the existing P36-06 tokens (`--bg-card`, `--border-glow`, `--green`, `--radius`, `--hover-bg-strong`, `--hover-shadow`); no new helper/symbol and no parallel token set; the cell extends `web/src/style-tokens.test.ts`.

## 1. index.css — base rule, hover, desktop hide, mobile block

`web/src/index.css:841-866` (git show fbf44b6 — index.css +38/−15):

```css
/* === SIDEBAR TOGGLE (P36-15) — the hamburger is the MOBILE control. The
   button is always rendered (Sidebar.tsx), so without a base rule it painted
   UA-native chrome (white strip) on every desktop page. Base rule on the
   interaction tokens; hidden from 769px up, where the sidebar is persistent. === */
.sidebar-toggle {
  position: fixed;
  top: 12px; left: 12px;
  z-index: 200;
  display: flex; align-items: center; justify-content: center;
  width: 40px; height: 40px;
  background: var(--bg-card);
  border: 1px solid var(--border-glow);
  border-radius: var(--radius);
  color: var(--green);
  cursor: pointer;
}
.sidebar-toggle:hover {
  background: var(--hover-bg-strong);
  border-color: var(--green);
  box-shadow: var(--hover-shadow);
}

@media (min-width: 769px) {
  .sidebar-toggle { display: none; }
}
```

- Base rule is OUTSIDE any media query (`grep -n sidebar-toggle web/src/index.css` → 845 base, 857 hover, 864 inside `@media (min-width: 769px)` only). No raw colour literal in the base or hover body; all `var(--…)` tokens from the P36-06 set (`:root` in the same file).
- `@media (min-width: 769px) { .sidebar-toggle { display: none; } }` at :863-865.
- `@media (max-width: 768px)` no longer contains a `.sidebar-toggle` block: the diff removes the 12-declaration block `position: fixed; top:12px; left:12px; z-index:200; display:flex; … color: var(--green); cursor: pointer` — byte-for-byte the same declarations now in the base rule. Mobile is unchanged by construction (no declaration lost or changed; the mobile block only carried layout that is now global).
- The button is rendered unconditionally at `web/src/components/Sidebar.tsx:27`; its `onClick` toggles `open`, which is consumed only by the mobile CSS (`.sidebar { position: fixed; transform: translateX(-100%) }` inside `@media (max-width: 768px)`, .sidebar.open → translateX(0), index.css:871-882). Above 768px `.sidebar` is a persistent flex column (`index.css:76-84`, `width: var(--sidebar-width)`). Design judgment: hiding the toggle above 768px is SOUND — at desktop width it has nothing to toggle (the sidebar is already shown and has no collapsed state); the alternative (a consistently-shown toggle) would add a control with no effect. Mobile keeps the hamburger.

## 2. Screenshots and harness — my reads

- `shots/p3615_desktop_before.png` 20757 B md5 `db360470f59848096b6e5d024fbe4aa1` — vision: a full-height white/light vertical strip at x=0, ~10-12 px wide in the 1200 px frame, with a small black hamburger icon; dark sidebar starts right after it.
- `shots/p3615_desktop_after.png` 20207 B md5 `6b8eefdb4a3a8e0b3b6976a71a9cf7b0` — vision: no white strip; left edge dark, sidebar (PROBE header, Dashboard/Agents) fully visible, Dashboard heading and main area unchanged, no layout break.
- Harness provenance: `md5 p3615_before.css = fb6f2ad329709885d55b9ab323eb99c4 = md5(git show f3ad4a9:web/src/index.css)`; `md5 p3615_after.css = 79abeb258bc37cfd7f32145ddc56c70c = md5(git show ca47b95:web/src/index.css)`. Both harness pages carry the same DOM (`app-layout`, `aside.sidebar`, `button.sidebar-toggle`, `main.main-content`).
- Computed style (headless Chromium over the served harness, 1440×900 and 390×844):

```
before@1440  display=block bg=rgb(239, 239, 239) color=rgb(0, 0, 0) border=2px outset rgb(0, 0, 0) rect=[0,0,15.95,900]
before@390   display=flex  bg=rgb(10, 15, 10)    color=rgb(0, 255, 65) border=1px solid rgba(0, 255, 65, 0.15) rect=[12,12,40,40]
after@1440   display=none  bg=rgb(10, 15, 10)    color=rgb(0, 255, 65) border=1px solid rgba(0, 255, 65, 0.15) rect=[0,0,0,0]
after@390    display=flex  bg=rgb(10, 15, 10)    color=rgb(0, 255, 65) border=1px solid rgba(0, 255, 65, 0.15) rect=[12,12,40,40]
```

Matches the child §3 table (before desktop UA chrome `rgb(239,239,239)` / 2px black border / 15.95×900; after desktop `display:none`; both mobile `flex 40×40` at 12,12, `rgb(10,15,10)`).

## 3. Cell T5 — read, run, mutated

`web/src/style-tokens.test.ts:108-157` (T5, +62 lines at fbf44b6): strips comments, cuts out every `@media` block, finds base `.sidebar-toggle` rule(s) in the remaining CSS and asserts: base rule exists; body contains `var(--bg-card)` and `var(--green)`; `COLOUR_LITERAL.test(body) === false`; a `@media (min-width: 769px)` block targets `.sidebar-toggle` with `display: none`; the mobile side (768px block if present, else the base body) is not `display: none` and the base body has `display: flex`. Not vacuous — the desktop-hide removal mutation fails it:

```
$ (worktree at ca47b95, removed the @media (min-width: 769px) .sidebar-toggle block)
 × P36-06 interaction tokens > T5 P36-15 .sidebar-toggle has a tokenised base rule and is hidden on desktop
 Tests  1 failed | 4 passed (5)
```

Suite at head ca47b95 (`cd web && CI=true npx vitest run`): `Test Files 13 passed (13)`, `Tests 80 passed (80)`, 7.78s. `npm run build`: exit 0, `dist/index.html 0.44 kB`, `dist/assets/index-zQE7acMa.css 25.64 kB`, `dist/assets/index-D3cEj7hH.js 367.64 kB`, built 13.88s; `git status --porcelain | wc -l` after the build → 0 (dist matches committed bytes). Go: `go build ./...` + `go vet ./...` → exit 0 (`GO_BUILD_VET_OK`); no Go file in the diff.

## 4. Diff

`git show --stat fbf44b6`: 5 files, +91/−15 — `web/src/index.css` 38 lines, `web/src/style-tokens.test.ts` +62, `web/dist/index.html` 4, dist CSS/JS rebuild (`index-CG1Ml46L.css → index-zQE7acMa.css`, `index-CgsvPXcd.js → index-D3cEj7hH.js`). No Go files. ca47b95 is the record commit only.

## Notes (non-blocking)

- N1 — the harness is the child's minimal DOM (not the running app); the computed-style and PNG evidence is taken over that DOM with the exact before/after index.css (md5 matched). The real page renders the same three elements (`Sidebar.tsx:27`, `aside.sidebar`, `main.main-content`), and P36-13's journey capture is where the strip was first observed.
- N2 — mobile side: measured only as computed style on the harness (`flex`, 40×40, 12,12 at 390); the P36-13 journey was not re-cut. The declarations are identical to the removed mobile block, so behaviour is unchanged by construction.
- N3 — the base hide is a one-way rule (`display: none` above 768px); the button stays in the DOM but is out of layout and out of tab order.

## VERDICT

**PASS** — the cause (UA chrome on an always-rendered button with no base rule) is fixed at the CSS layer on the P36-06 tokens; the base rule is outside media queries with no raw colour literal; the desktop hide is present; the duplicate mobile block is removed with identical declarations; the harness stylesheets are byte-identical to f3ad4a9 and ca47b95; the before/after PNGs and my computed-style read both show UA chrome 15.95×900 → `display:none` at 1440 and flex 40×40 → flex 40×40 at 390 (mobile unchanged); T5 pins base rule, token use, desktop hide and mobile visibility (red when the desktop hide is removed: 1 failed | 4 passed); 13 files / 80 tests pass; build exit 0; go build/vet 0; dist matches. Design choice (hide above 768px because the desktop sidebar is persistent) is sound. Open item is the un-re-shot mobile toggle in the P36-13 journey (CSS-measured only), non-blocking.

P36-15G PASS — /opt/data/tmp/probe123/P36/P36-15G_REVIEW.md · sha ca47b95 · suite web 13 files / 80 passed; npm build exit 0; go build 0 vet 0; T5 mutation red (1 failed | 4 passed) · open: mobile <768px toggle kept by base rule (measured at 390: flex 40x40) but not re-shot in the P36-13 journey
