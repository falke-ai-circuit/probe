# P36-14 — KNOWLEDGE + DOCS + ALIENATION (G-LEGACY-SWEEP + G-KNOWLEDGE-CLOSE)

- unit: P36-14 (wf_probe1, milestone P36 close)
- owner: coder
- repo: /opt/data/workspace-operative/probe, main
- base: `4112c6c` (P36-13 journey record), commits `a08077f` (REMOVE), `49b0ff0` (docs)
- close header: reviewed_by: pending · verdict: pending · verdict_sha_of_head: 49b0ff0

## LEGACY + STRUCTURE

Scope = what P36 touched: `web/src/index.css`, `web/src/pages/Dashboard.tsx`, `web/src/components/TopologyGraph.tsx`,
`web/src/components/topologyLayout.ts`, `internal/server/p3604_realpeer_test.go`, `internal/relay/*` (re-advertise),
and the docs the repo carries.

| Path | Verdict | Evidence |
|------|---------|----------|
| `web/src/index.css` `.kebab-wrap`, `.kebab-item`(+`:hover`/`.danger`/`:disabled`), `.kebab-menu`, `.collapsible-header`, `.collapsible-header .chevron`, `.empty-state .empty-icon`, `.actions-cell`, `.debug-panel`, `.flex-1`, `.gap-16`, `.text-right`, `.text-center` | **REMOVE** (`a08077f`) | zero references in `web/src` before removal: `grep -rn "kebab-wrap\|kebab-item\|collapsible-header\|empty-icon\|actions-cell\|debug-panel\|flex-1\|gap-16\|text-right\|text-center" web/src \| wc -l` → `0`; after removal `grep -rn ...` → only `kebab-menu-fixed` (ActionMenu.tsx:96) and that class stays. 51 lines out of `index.css`; dist rebuilt; vitest 13 files / 79 passed; `npm run build` exit 0 |
| `web/src/index.css` `.kebab-btn`, `.kebab-menu-fixed` | KEEP | used: `web/src/components/ActionMenu.tsx:85` and `:96` |
| `web/src/index.css` the P36-06 token block (`--hover-bg*`, `--menu-*`, `--field-*`, `--option-*`, `--danger-hover-bg`, `--icon-hover-glow`) | KEEP | each token referenced inside `index.css` rules (select/option/`.kebab-menu-fixed`/`.card:hover`/`.btn-danger:hover`), asserted by `style-tokens.test.ts` 4/4 |
| `web/src/components/TopologyGraph.tsx` self-fetch branch (`externalData !== undefined` guard + 5 s `fetchTopology` interval) | KEEP (reason: documented component contract, pre-P36 `a60d02a`) | both callers pass `data` (`Dashboard.tsx:58`, `Network.tsx:258`), so the branch is unreachable in the app; it predates P36 and is the component's public fallback — no removal in this unit |
| `web/src/components/topologyLayout.ts` `forwarded` field | KEEP | read by `Dashboard.tsx` card (`announced`/`forwarded` path column); graph dashed-edge rule stays `relayed` (comment in place) |
| `internal/relay` `ControlMessage.ServerID` / `Advertises` (P36-11) | KEEP | sender sets them; receiver (`relay_ws.go:1755`) ignores `server_id` and reads `children`/`host_id` — wire-schema parity, not a dead path |
| sealed-client advertised naming (relay blind hop has no name source) | BOOK | design follow-up already named by P36-12F; no P36 code claims it |
| `web/src/index.css` duplicate `.empty-state` rule (defined twice, second overrides the first) | BOOK (DEBT NAMED) | `grep -n "^\.empty-state" web/src/index.css` → 2 blocks; not a P36-introduced duplicate, flagged for a later style unit |

Structure vs the repo's own docs: README.md §WebUI lists the pages; there is **no** `ARCHITECTURE.md`, `KNOWLEDGE.md`
or `HANDOVER.md` in this repo (`ls *.md docs` → AGENTS, AUDIT, BLUEPRINT, CHANGELOG, CLAUDE, CONTRIBUTING, DESIGN,
DESIGN_PHASE4, README, ROADMAP + docs/AGENT-UPDATE, ELEVATION, RELEASE-PROTOCOL, SECURITY, TUNNEL-OPERATIONS +
docs/contracts/*). DESIGN.md is the structure doc (it carries the topology/relay section) and was already accurate for
the P36 additions. **Verdict: COHERENT** — the P36 changes follow the existing shape (layout module `topologyLayout.ts`
+ render component + vitest cells; relay helper reuses `advertisedSnapshot()`), no parallel path introduced; one DEBT
named above (duplicate `.empty-state`) and one DESIGN FOLLOW-UP (sealed advertised naming).

`make kg`: **N/A** — Makefile has no `kg` target (`grep -n "kg:" Makefile` → none; targets: build, vet, test, cross,
clean, windows, check-version-artifact, check-build-matrix).

## DOCS

- DOCS: `README.md` — Dashboard bullet now states clients paint as circles (server rect / relay square), the
  "Clients via other servers" card (origin, live status, announced/forwarded, dedupe) and the P36-06 CSS token set.
- DOCS: `CHANGELOG.md` — new `## [Unreleased] — P36 milestone (after v1.20.14)` section: P36-06 token set, P36-08
  cross-server clients, P36-11 relay re-advertise + sealed-client caveat. Version bump NOT made (release cut owns
  the version entry; the existing v1.20.14 entry already lists P36-01 and P36-03B).
- DOCS: `web/src/index.css` — stale comment referencing removed `.kebab-menu` now names `.kebab-menu-fixed`.
- DOCS: `ARCHITECTURE.md` / `KNOWLEDGE.md` / `HANDOVER.md` — not present in this repo; no file invented.
- DOCS: `.workflow/reviews/P36-14_DOCS_ALIENATION.md` — record copy of this artefact (record commit).

## Suite (at `49b0ff0`)

```
web:  cd web && CI=true npx vitest run   → Test Files 13 passed (13), Tests 79 passed (79)
      npm run build                       → ✓ built in 3.05s (dist rebuilt, index-CG1Ml46L.css / index-CgsvPXcd.js)
go:   go build ./...                      → exit 0
      go vet ./...                        → exit 0
removal grep proof: grep -rn "kebab-wrap|kebab-item|collapsible-header|empty-icon|actions-cell|debug-panel|flex-1|gap-16|text-right|text-center" web/src → 0 matches
diff 4112c6c..49b0ff0: CHANGELOG.md +22, README.md 1 line, web/src/index.css −51, web/dist rebuilt; no Go file touched
```

## Close

P36-14 PASS — /opt/data/tmp/probe123/P36/P36-14_DOCS_ALIENATION.md · sha 49b0ff0 · suite web 13 files/79 passed, npm build exit 0, go build 0 vet 0 · open: sealed advertised-list naming (relay blind hop) + duplicate .empty-state rule booked
