# P39-03 — PROBE UI UNIFICATION (fonts, colours, dropdowns, highlighting)

unit: P39-03
workflow: wf_probe1 / P39
owner: coder=coder
reviewed_by: reviewer
verdict: PASS
**Commit:** 543e3849886f08f8674486cbec73adc8746658d1
verdict_sha_of_head: 543e3849886f08f8674486cbec73adc8746658d1

Repo: /opt/data/workspace-operative/probe (main, web/). Code commit `543e384`.
Visual contract reused: **ANCHOR M13-01** `/opt/data/projects/ANCHOR/mockup/pages/theme.css:2-10`
(`--bg-primary #0a0a0f`, `--bg-card #161622`, `--text-primary #e0e0e0`,
`--accent #008a00`, `--success #10b981`, `--warning #fbbf24`, `--error #ef4444`,
`--info #3b82f6`, `--font-mono JetBrains Mono/Fira Code`, `--font-sans Inter/system-ui`).

## A1 — ONE font stack

Token source: `web/src/index.css:104-106` (single `:root` block):

```
--font-sans: 'Inter', system-ui, -apple-system, sans-serif;
--font-mono: 'JetBrains Mono', 'Fira Code', monospace;
--font-ui: var(--font-sans);
```

- `@import` at `web/src/index.css:1` loads only Inter + JetBrains Mono; `Share Tech Mono` removed.
- Applied globally at `web/src/index.css:975-984` to `body, button, input, textarea, table, th, td, label, h1..h6, .modal, .toast, .sidebar, .topbar, .card`; code/pre/kbd/samp/mono/dropdown use `var(--font-mono)`.
- No literal `font-family` outside `:root`; no literal `fontFamily` in `src/**/*.{ts,tsx}` (`grep ... | grep -v "var(--font"` = 0). `index.html` carries no competing font declaration.
- Enforced by `web/src/p39_03_ui_unify.test.ts` U1 (PASS).

## A2 — ONE colour token set

Single block `web/src/index.css:3-106` (`:root`). Quoted head:

```
--bg-primary: #0a0a0f; --bg: var(--bg-primary); --bg-card: #161622;
--bg-hover: #1a1a28; --bg-input: var(--bg-secondary);
--border: #1e1e2e; --border-light: #2a2a3a;
--text: #e0e0e0; --text-muted: #a0a0b0; --text-dim: #6a6a7a;
--accent: #008a00; --accent-hover: #005700; --accent-dim: #0b771a;
--success: #10b981; --warning: #fbbf24; --danger: #ef4444; --info: #3b82f6;
--focus-ring: 0 0 0 2px rgba(16,185,129,0.55), 0 0 14px rgba(0,138,0,0.28);
--selection-bg: rgba(0,138,0,0.45);
```

Raw colour literals:
- CSS before: 91 total (55 outside `:root`); after: **68 total, all inside the single `:root` block, 0 outside**.
- `src/**/*.{ts,tsx}` inline before: **46** (e.g. `#00ff41`, `rgba(0,0,0,0.7)`); after: **0**.
- Enforced by U2 (no raw literal after `:root`) and U1/U4.

## A3 — ONE dropdown/select/menu component

Component: `web/src/components/StyledSelect.tsx` (exported `StyledSelect`, default export).
- ARIA roles: trigger `role="combobox"` :143, `aria-haspopup="listbox"` :146, menu `role="listbox"` :157, options `role="option"` :162, `aria-selected` :163, `aria-activedescendant` :148.
- Keyboard: `onKeyDown` :105 handles ArrowUp/ArrowDown/Home/End/Enter/Space/Escape/Tab (open, move, choose, close, focus return).
- One visual surface: `.p39-select*` rules `web/src/index.css:1004-1038`, consuming `--field-*`, `--menu-*`, `--accent-*` tokens only.

Native `<select>` usage: **before 16 elements across 9 files** (Builder 4, Agents 1, Credentials 2, Flows 2, Settings 1, Tasks 2, Sensors 1, Transfers 1, ScreenTab 2) → **after 0** (`grep -rn "<select" src --include=*.tsx | wc -l` = 0).

Converted call sites (9 files, all `import { StyledSelect as Select }`):
- `web/src/pages/Builder.tsx:6`
- `web/src/pages/Agents.tsx:12`
- `web/src/pages/Credentials.tsx:5`
- `web/src/pages/Flows.tsx:5`
- `web/src/pages/Settings.tsx:5`
- `web/src/pages/Tasks.tsx:5`
- `web/src/pages/Sensors.tsx:5`
- `web/src/pages/Transfers.tsx:5`
- `web/src/components/agent/ScreenTab.tsx:4`

Enforced by U3 (0 native usages; >=8 call-site imports).

## A4 — unified highlight / glow states

All from tokens, in one family `web/src/index.css:986-1038`:
- selection: `::selection { background: var(--selection-bg); color: var(--selection-fg); }` (:986)
- focus-visible: `:where(a, button, input, textarea, summary, [tabindex], [role="option"], [role="menuitem"]):focus-visible { outline:none; box-shadow: var(--focus-ring); border-color: var(--accent); }` (:988-992)
- hover: `:where(.btn, .icon-btn, .sidebar-nav a, .p39-select-trigger, .p39-select-option):hover { background: var(--hover-bg); border-color: var(--accent-a50); box-shadow: var(--hover-shadow); }` (:993-997)
- active: `:where(.btn, .icon-btn, .p39-select-trigger, .sidebar-nav a):active { background: var(--hover-bg-strong); box-shadow: var(--green-glow-dim); }` (:998-1001)
- dropdown open/active/selected: `.p39-select-trigger:hover, [aria-expanded="true"]` (:1012), `.p39-select-option.is-active, .p39-select-option:hover` (:1030), `.p39-select-option.is-selected` (:1034, `inset 2px 0 0 var(--accent)`).

Enforced by U4.

## A5 — coverage list (named surfaces → file)

| surface | file(s) carrying it |
|---|---|
| pages / cards / lists | `web/src/pages/Dashboard.tsx`, `Agents.tsx`, `Network.tsx`, `Flows.tsx`, `Sensors.tsx`, `Tasks.tsx`, `Transfers.tsx`, `Credentials.tsx`, `Builder.tsx`, `Settings.tsx`, `AgentDetail.tsx`; `.card`/`.card-title`/table rules in `index.css` |
| sidebar | `web/src/components/Sidebar.tsx`; `.sidebar`, `.sidebar-nav a` tokenised in `index.css:115-177` |
| topbar / host badge | `web/src/components/HostBadge.tsx` + `web/src/App.tsx`; `.host-badge` `index.css:560-588` |
| modals | `web/src/pages/Agents.tsx` (detail/delete/purge overlays), `web/src/pages/Sensors.tsx`; global `.modal*` font rule `index.css:1037` |
| forms / inputs | `Builder.tsx`, `Credentials.tsx`, `Settings.tsx`, `Tasks.tsx`, `Sensors.tsx`; `.toolbar-input`, field/input rules `index.css:590-620`; token fields `--field-*` |
| toasts / banners | `web/src/pages/Sensors.tsx` toast/state banner; global `.toast*` font rule `index.css:1038` |
| dropdowns / menus | `web/src/components/StyledSelect.tsx` + `.p39-select*` `index.css:1004-1038`; kebab `ActionMenu.tsx` uses `--menu-*`/`.kebab-*` tokens |

## A6 — suites + visual/structural evidence

- `npm run build` → **BUILD_EXIT=0**, `1823 modules transformed`, `dist/assets/index-yEFMwJM6.css 30.02 kB`, `dist/assets/index-C49pRtEk.js 371.28 kB`, built in `1m 17s` (log `/opt/data/tmp/probe123/P39/p3903_web_build.log`).
- `npx vitest run` → **VITEST_EXIT=0**, `Test Files 15 passed (15)`, `Tests 89 passed (89)`, 29.93s (log `/opt/data/tmp/probe123/P39/p3903_vitest.log`). Includes new `src/p39_03_ui_unify.test.ts` 4/4 PASS and existing `style-tokens.test.ts` 5/5 PASS.
- Live built-bundle proof on scratch probe server (`127.0.0.1:7821`, binary built with new `web/dist`):
  - dashboard DOM probe: `bodyFont: Inter, system-ui, -apple-system, sans-serif`, `bg: rgb(10, 10, 15)`, `color: rgb(224, 224, 224)`, `accent: #008a00`, `nativeSelects: 0`.
  - Agents page dropdown DOM probe: `nativeSelects: 0`, `customSelects: 1`, opened trigger role `combobox`, `aria-expanded true`, `listbox: 1`, `options: 4` (`All Status`/`Active`/`Stale`/`Disconnected`, `aria-selected` on All Status); ArrowDown moved `aria-activedescendant` to option index 1; Escape closed listbox (`expanded false`).
- Evidence paths:
  - `/opt/data/tmp/probe123/P39/p3903_dashboard.png` (after dashboard)
  - `/opt/data/tmp/probe123/P39/p3903_dropdown.png` (after Agents dropdown open)
  - structural before: `grep` counts above (16 native selects, 91 CSS raw colours / 46 TSX raw colours, Share Tech Mono + neon `#00ff41` tokens); after counts 0 / 68 all in `:root` / 0 / single Inter+JetBrains stack.

## Verdict table

| row | method | evidence from disk | verdict |
|---|---|---|---|
| A1 | grep tokens + literal font-family scan; browser computed style | `index.css:104-106` Inter/JetBrains stack; 0 literal font-family outside root; body computed `Inter, system-ui, -apple-system, sans-serif` | PASS |
| A2 | grep raw literals before/after | single `:root` `index.css:3-106`; CSS 91→68 (all token-block, 0 outside); TSX 46→0 | PASS |
| A3 | grep native select before/after; component file:line | before 16/9 files → after 0; `StyledSelect.tsx:105,143-163`; 9 call sites imported | PASS |
| A4 | quote focus/hover/active/selection rules | `index.css:986,988,993,998,1012,1030,1034` all token-driven | PASS |
| A5 | surface inventory table | pages, sidebar, topbar, modals, forms, toasts, dropdowns mapped to files above | PASS |
| A6 | build + vitest + live DOM/screenshots | build exit 0 (1823 modules); vitest 15 files / 89 tests pass; DOM probe + 2 screenshots | PASS |

Open item: `web/dist` was rebuilt and committed; the running OVH/radxa deployments still serve the prior bundle until the next release cut. Only `web/` changed (no Go code).
