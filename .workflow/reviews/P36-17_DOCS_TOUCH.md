# P36-17 — DOCS TOUCH (CHANGELOG [Unreleased] + README Dashboard cover P36-15/P36-16)

- unit: P36-17 (wf_probe1, milestone P36, G-KNOWLEDGE-CLOSE)
- owner: coder
- repo: /opt/data/workspace-operative/probe, main
- base: `0810c47` (P36-16G gate), commit `d249e92` (docs), record `<this artefact>`
- close header: reviewed_by: pending · verdict: pending · verdict_sha_of_head: d249e92

## 1. CHANGELOG.md — `## [Unreleased] — P36 milestone (after v1.20.14)` → `### Fixed` (quoted)

```
- **Sidebar** (P36-15): the always-rendered `.sidebar-toggle` button now has a tokenised base rule in
  `web/src/index.css` (`--bg-card`, `--border-glow`, `--green`, `--radius`; hover `--hover-bg-strong`,
  `--hover-shadow`) and is hidden above 768px where the sidebar is persistent; the duplicate
  `max-width: 768px` block was removed (mobile toggle unchanged). Previously the unstyled button painted UA
  chrome — a white strip on desktop.
- **Dashboard** (P36-16): the "Clients via other servers" Client cell and the topology graph label show the
  client's short name (`edge-1`) by stripping the `relay/<origin>/` prefix only when it matches the node's
  origin (a mismatched origin keeps the full id — no silent truncation); the wire name and the client id link
  are unchanged.
```

## 2. README.md Dashboard line (~:202) — clause added (quoted)

```
...; cross-server clients show their short name (`edge-1`) in the card's Client cell and the graph label — the
`relay/<origin>/` prefix is stripped only when it matches the node's origin, while the client id link and the
wire name stay composed; the sidebar toggle is mobile-only (`display: none` above 768px) on the same
interaction token set
```

## 3. DOCS lines

- DOCS: `CHANGELOG.md` — [Unreleased] P36 Fixed section gained P36-15 (sidebar toggle tokenised base + desktop hide)
  and P36-16 (cross-server short-name display, prefix stripped only on exact origin match).
- DOCS: `README.md` — Dashboard bullet gained the cross-server short-name clause and the mobile-only sidebar
  toggle clause.

## 4. Proof

```
$ git diff --stat 0810c47..d249e92
 CHANGELOG.md | 9 +++++++++
 README.md    | 2 +-
 2 files changed, 10 insertions(+), 1 deletion(-)
$ git show --stat --oneline d249e92
d249e92 P36-17: docs touch — CHANGELOG [Unreleased] + README Dashboard cover P36-15/P36-16
 CHANGELOG.md | 9 +++++++++
 README.md    | 2 +-
 2 files changed, 10 insertions(+), 1 deletion(-)
$ make kg
make: *** No rule to make target 'kg'.  Stop.     → n/a (no kg target in Makefile; grep -n '^kg:' rc=1)
```
Docs-only: no `.ts`/`.tsx`/`.go` file and no `web/dist` change in the commit.

## 5. Close

P36-17 DONE — /opt/data/tmp/probe123/P36/P36-17_DOCS_TOUCH.md · sha d249e92 · suite docs-only, make kg n/a · open: none (docs now match the shipped tree for P36-15/P36-16)
