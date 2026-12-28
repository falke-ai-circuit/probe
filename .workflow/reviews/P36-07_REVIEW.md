VERDICT PASS P36-06 (UI style consistency) 2e0dfc6 vitest 12 files/75 passed/0 failed · build exit 0 · cell 4/4 (3/4 red at 665c315) · state-literal 0 at head / 12 at base

# P36-07 — GATE of P36-06 (UI STYLE CONSISTENCY — hover / dropdown / menu)

```
unit: P36-07
workflow: wf_probe1
milestone: P36
owner: reviewer=UI-STYLE-CONSISTENCY-GATE
reviewed_by: reviewer
verdict: PASS
verdict_sha_of_head: 2e0dfc6db85d9a8d0a84863826e08698732bf47e
graded sha: 2e0dfc6db85d9a8d0a84863826e08698732bf47e (base 665c315; worktree clean; 13 files +172/–39)
child artefact: /opt/data/tmp/probe123/P36/P36-06_UI_STYLE_AUDIT.md (11958 B)
repo: /opt/data/workspace-operative/probe (main)
toolchain: node + vitest from web/node_modules; built in a scratch worktree at 2e0dfc6
measured: 2026-12-28
scratch worktree: /opt/data/tmp/probe123/wt-p36-07 (removed after measuring)
```

SHAPE: `SHAPE none` — no product symbol added twice; the diff is token declarations in `web/src/index.css:28-46`, one global `select`/`select option` rule (`:556-565`), literal→`var()` rewrites in existing rules, and one new test file `web/src/style-tokens.test.ts`. No parallel helper.

## 1. Inventory (my own sweep, git 665c315)

Every `<select>` in `web/src/**/*.tsx` at the base (16 elements; enumerated by my script, not the child's table):

| page / component | file:line @665c315 | class before | divergence | after |
|---|---|---|---|---|
| Agents status filter | pages/Agents.tsx:114-115 | `className="input"` | no `.input` rule exists in index.css (`grep -n '^\.input' web/src/index.css` at 665c315 → 0) → native select | class dropped; global `select` rule (`--field-bg/--field-fg/--field-border`, focus `--green-glow-dim`, option `--option-bg/--option-fg`) |
| Credentials All Types | pages/Credentials.tsx:177 | none | bare select, no ancestor `.form-group` → native | global `select` rule |
| Credentials Select Agent | pages/Credentials.tsx:141 | (inside `.form-group`) | `.form-group select` 9px 14px | unchanged markup; `.form-group select` tokens `--border/--bg-input/--text`, focus `--field-focus-ring`; global rule also applies |
| Transfers status | pages/Transfers.tsx:85 | `className="form-group"` (wrapper class on the select itself) | `.form-group select` selector never matches | class dropped → global `select` rule |
| Sensors agent picker | pages/Sensors.tsx:166-167 | `className="toolbar-input"` | `.toolbar-input` 7px 12px vs `.form-group select` 9px 14px | class dropped → global `select` rule |
| Flows trigger type | pages/Flows.tsx:245 | `className="toolbar-input"` | same | class dropped (`style={{width:120}}` kept) → global |
| Flows step type | pages/Flows.tsx:314 | `className="toolbar-input"` | same | class dropped → global |
| AgentDetail/ScreenTab FPS, Q | components/agent/ScreenTab.tsx:203, 214 | inline `background:var(--bg-input); color:var(--green); border:1px solid var(--border-glow); padding:2px 6px; font-size:11` | inline override (green text on a field) | inline colours removed; only `padding/fontSize` kept → global `select` rule |
| Builder preset/OS/arch/permissions | pages/Builder.tsx:273, 306, 312, 366 | none (inside `.form-group`) | second select identity (`.form-group select`) | unchanged markup; `.form-group select` on tokens |
| Settings role | pages/Settings.tsx:138 | none (inside `.form-group`) | same | same |
| Tasks command/schedule | pages/Tasks.tsx:96, 102 | none (inside `.form-group`) | same | same |
| every option list | — | no `option` rule anywhere | browser white popup | `select option { background: var(--option-bg); color: var(--option-fg) }` at index.css:564 |

Hover / menu rules (index.css) rewritten to tokens: 12 state rules carried a raw literal at 665c315 (my parser: `.sidebar-nav a:hover`, `.sidebar-nav a:hover .nav-icon, .sidebar-nav a.active .nav-icon`, `.card:hover`, `.stat-card:hover`, `table tr:hover td`, `.btn-danger:hover`, `.form-group …:focus`, `.kebab-menu`, `.kebab-menu-fixed`, `.kebab-item:hover`, `.kebab-item.danger:hover`, `.file-item:hover`); at 2e0dfc6 the same parse reports 0. Page-level: Network.tsx:306 `rgba(0,255,65,0.03)` → `var(--hover-bg)` (diff line 306); TopologyGraph.tsx:401/447 (`<` see diff: `'#0d130d'`, `'1px solid #00ff41'`, `'0 0 20px rgba(0,255,65,0.15)'` → `var(--menu-bg)`, `var(--menu-border)`, `var(--menu-shadow)`; both hunks read).

Named pages the brief lists and what is in them: Dashboard, Login — my grep `grep -n "<select\|:hover\|menu\|dropdown" pages/Dashboard.tsx pages/Login.tsx` → 0 hits (nothing to list; not a gap). AgentDetail — its selects live in ScreenTab (covered). Builder / Network / Credentials / Settings / Transfers / Tasks / Sensors / Flows — all above. Network graph = TopologyGraph panels (covered, 2 hunks).

Inventory gaps I name (non-blocking, §Notes): the child's table omits Credentials.tsx:141 (inside `.form-group`, covered by the existing rule) and does not mention Dashboard/Login as "no state"; it also does not mention FilesTab.tsx:153 (`isActive` pane glow, inline literal) as remaining non-state.

## 2. Unification holds — my grep and diff

- Diff: `git show --stat 2e0dfc6` → 13 files, +172/–39; Go untouched (no `.go` path in the list). Source files: index.css +72/–, 7 tsx, style-tokens.test.ts +103, plus `web/dist/*` rebuild.
- My parser on index.css (JSX-free: comment-stripped, rule blocks, state-selector regex `:hover|\bmenu\b|dropdown|(^|[\s,>])select\b|\boption\b|kebab`, body excludes `--*` declarations), raw colour literal regex `#[0-9a-fA-F]{3,8}\b|rgba?\s*\(`:
  - 665c315 → 12 offending rules (list above)
  - 2e0dfc6 → 0
  (This is not vacuous: the same code and regex find the 12 before the edit.)
- The token block at `web/src/index.css:28-46` matches the child's §1 line for line (16 declarations: `--hover-bg`, `--hover-bg-strong`, `--hover-shadow`, `--danger-hover-bg`, `--menu-bg`, `--menu-border`, `--menu-shadow`, `--menu-item-hover-bg`, `--menu-item-hover-fg`, `--field-bg`, `--field-fg`, `--field-border`, `--option-bg`, `--option-fg`, `--field-focus-ring`, `--icon-hover-glow`).
- Global rule at index.css:556-565 (read): `select { background: var(--field-bg); color: var(--field-fg); border: 1px solid var(--field-border); … }`, `select:focus, select:hover { … --green-glow-dim }`, `select option { --option-bg/--option-fg }`.
- The three divergent classes removed from `<select>`: `git show 2e0dfc6 -- web/src/pages/{Agents,Transfers,Sensors,Flows}.tsx` — each hunk drops exactly one class/attr; `grep -n "className=\"input\"" web/src --include=*.tsx` at head still has 4 `<input>` hits in Network.tsx (form fields, not selects) and 1 `className="input"` at Agents.tsx:107 (the search `<input>`, not the select) — the select hits are gone.

## 3. Evidence — shots and cell

Screenshots (`/opt/data/tmp/probe123/P36/shots/`): 12 PNGs, md5 all distinct (12 unique):
```
5370f1f80a8469272ce2a43fadd484be  p3606_AgentDetail_after.png     3bcd18a27ebfc276568da9903b538c71  p3606_AgentDetail_before.png
82fb6eb7a74049ac9d2ab57752a2f2d9  p3606_Agents_after.png          d001f64c03408b31c735982b77e3df1f  p3606_Agents_before.png
9994a8bd76438013a6ea9f7c85a8a287  p3606_Credentials_after.png     3e1f165b7b7bd394c200a49886bc4016  p3606_Credentials_before.png
964915ea8e37deeb2e2dfd3fb1aba50d  p3606_Flows_after.png           25e2ddae399a3a8060521158b0a6e42b  p3606_Flows_before.png
5e5ac27a5c06acaa74f04af2d766d3b5  p3606_Sensors_after.png         53c6f3f0fda1fc8cdeb2b52c50663642  p3606_Sensors_before.png
a0b43d561a24576ce6d68d0e3a827977  p3606_Transfers_after.png       5984a909a23c8e3d82c60fed80b843bc  p3606_Transfers_before.png
```
- Harnesses: 12 `p3606_<page>_<state>.html`, each links exactly one CSS copy (`p3606_before.css` in every `_before.html`, `p3606_after.css` in every `_after.html`; 6 pages × 2 states).
- CSS copies are the real commits: `md5(p3606_before.css)=7411207fa8ab2dffb873abc876aecd01 = md5(git show 665c315:web/src/index.css)`; `md5(p3606_after.css)=17fa800705bb2630ed35363a9f9945c5 = md5(git show 2e0dfc6:web/src/index.css)`.
- I opened `p3606_Agents_before.png` and `_after.png` (vision): before shows two **white native `<select>` boxes** on the dark page (closed "All Status" and open "All"), after shows both selects dark with light text and the kebab menu "Hovered item" in green on a lighter green row; no white select remains in the after frame. The states named in the shot titles are the states rendered.

Cell falsification (`web/src/style-tokens.test.ts`, run in a worktree at 2e0dfc6 with the seven edited source files + index.css restored to 665c315, node_modules symlinked):
```
× T1 defines the hover/dropdown/menu token set in :root  → missing token --hover-bg
× T2 no hover/menu/dropdown/select rule uses a raw colour literal
      → offenders: .sidebar-nav a:hover | .sidebar-nav a:hover .nav-icon, .sidebar-nav a.active .nav-icon | .card:hover | .stat-card:hover | table tr:hover td | .btn-danger:hover | .form-group …:focus | .kebab-menu | .kebab-menu-fixed | .kebab-item:hover | …
× T4 no <select> uses a divergent per-page class → pages/Agents.tsx: <select … expected [ …(4) ] to deeply equal []
✓ T3 no <select> element carries an inline colour literal
Test Files 1 failed (1) · Tests 3 failed | 1 passed (4)
```
So the cell is not decoration: 3 of 4 cells red on the pre-edit tree. T3 is green on the base as well — the ScreenTab inline overrides used `var(--bg-input)/var(--green)/var(--border-glow)`, not raw literals, so T3 never bites the ScreenTab change (it guards against reintroducing a literal). Recorded as N1.

## 4. Suite (my runs)

```
cd web && CI=true npx vitest run
  Test Files  12 passed (12)
       Tests  75 passed (75)
  ✓ src/style-tokens.test.ts (4 tests) 15ms
  Duration 5.81s
cd <scratch worktree at 2e0dfc6>/web && npm run build
  ✓ 1822 modules transformed.
  dist/assets/index-BtwJUjoY.css   27.16 kB │ gzip: 5.36 kB
  dist/assets/index-BwIbHciS.js   365.87 kB │ gzip: 102.03 kB
  ✓ built in 6.39s → BUILD_EXIT=0
  git status -- web/dist → clean (rebuilt bundles byte-match what 2e0dfc6 commits)
```

## Notes (non-blocking)

- N1 — T3 (`no <select> carries an inline colour literal`) passes on the base tree too: the ScreenTab change removed `var()` overrides, not literals, so T3 is a regression guard with no pre-edit bite. T1, T2, T4 are the cells that go red at 665c315 (3 failed / 1 passed, measured).
- N2 — the child's inventory table omits `pages/Credentials.tsx:141` (a `<select>` inside `.form-group`; covered by `.form-group select` and the new global rule) and does not state that Dashboard/Login contain no selects/hover/menu (`grep` → 0). Not a divergence gap; the enumeration I ran accounts for all 16 `<select>` elements.
- N3 — the harness shots simulate `:hover` with inline `style="background:var(--hover-bg)"` on the hovered row/item (after) rather than letting the `:hover` pseudo-class fire; the pixels show the token values, not the rule firing. The rule wiring is evidenced by the diff and the 12→0 grep, not by the shot.
- N4 — remaining raw literals beyond the child's open item: `components/agent/FilesTab.tsx:153` active-pane glow `rgba(0,255,65,0.1)` and TopologyGraph panel text colours (`#00ff41`, `#5a7a5a`:405/408/416, 435, 451, 454, 475) — pane/panel text, no hover/menu state. SurveyTab 13 lines as the child says.
- N5 — the child's one-line grep pipeline (§4, line 109) and the "was 71 in P36-01" count were not re-run (the grep was re-derived independently with 0/12 above; the prior count is not a gate item).

## VERDICT

**PASS** — one interaction token set in `web/src/index.css:28-46`; global `select`/`select option` rule at `:556-565`; all 16 `<select>` elements accounted for (3 divergent classes dropped, ScreenTab inline colours dropped, TopologyGraph panel hunks read); raw colour literal in hover/menu/select/option rules 12 → 0 by my own parse; screenshots 12/12 present, all md5-distinct, harness CSS copies byte-equal to 665c315 and 2e0dfc6, Agents before/after visually verified white-native → dark; cell 4/4 green at head and 3/4 red on the 665c315 files (T1/T2/T4 fail, T3 passes — N1); vitest 12 files / 75 passed / 0 failed; npm run build exit 0 with bundles matching the committed dist; Go untouched. Open: N1 T3 has no pre-edit bite (regression guard only).

P36-07 PASS — /opt/data/tmp/probe123/P36/P36-07_REVIEW.md · sha 2e0dfc6 · suite vitest 12 files/75 passed/0 failed, cell 4/4 at head and 3/4 red at 665c315, state-literal 0 at head/12 at base, build exit 0, 12 distinct PNGs (before/after css md5 = 665c315/2e0dfc6 index.css) · open: N1 T3 green pre-edit (ScreenTab inline colours were var() not literals)
