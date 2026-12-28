VERDICT PASS P36-09G re-gate of P36-09 F1 (screenshots) ee4310e · cell 4/4 green (re-run) · before 1000×700 23516 B md5 5d86c576 / after 1000×700 39935 B md5 8ed281f3 · product code unchanged 991e385..HEAD

# P36-09G — RE-GATE of P36-09 F1 only (screenshots + child §4)

```
unit: P36-09G
workflow: wf_probe1
milestone: P36
owner: reviewer=P36-09G RE-GATE (F1 evidence only)
reviewed_by: reviewer
verdict: PASS
verdict_sha_of_head: ee4310ef8103ca3fb77aa6cb127af3386a2c96a6
repo: /opt/data/workspace-operative/probe (main)
head: ee4310ef8103 (P36-09F), parent 66bc56c (P36-09), 991e385 (P36-08) untouched
worktree: clean (git status --porcelain → 0)
prior gate: /opt/data/tmp/probe123/P36/P36-09_REVIEW.md (FIX-FIRST, one blocking finding F1)
measured: 2026-12-28
```

## 1. F1 re-check — PNGs opened and measured from disk

```
ls -l: before 23516 B, after 39935 B (both mtime 06:53)
md5sum: before 5d86c576f4dd113af8ec2a1c71ae20e3 · after 8ed281f31d8c78c0c0db37a850be95a2
PIL sizes: before (1000, 700) · after (1000, 700)
```
Claimed (1000×700 each; after 39935 B md5 8ed281f3; before 23516 B md5 5d86c576) — match exactly.

Vision, after PNG (E1): header `Dashboard`, TOPOLOGY card with nodes `radxa-e54c` (relay, solid line to operator), `operator`, and circle `edge-1` / `v1.20.14` / `via radxa-e54c`; below it the card `CLIENTS VIA OTHER SERVERS (1)` with columns `CLIENT | ORIGIN SERVER / CONNECTION | STATUS | PATH` and one row `edge-1 | radxa-e54c | active | announced`; the status cell renders as a green badge pill (`class="badge badge-green"` in the harness HTML). Footer note quotes the dedupe/one-row and via-label claim. The previous crop point (bottom of the Topology card) is no longer the frame edge: the frame continues past the card.

Vision, before PNG (E1): same header and TOPOLOGY card with `radxa-e54c`, `operator`, `edge-1`, `v1.20.14`, solid and dashed edges; NO `via` line under edge-1; NO card/table below the topology card — the remainder of the 1000×700 frame is empty background; footer note states "no origin label, no cross-server panel". Same frame height as the after shot.

F1 (after shot did not show the new card) is CLOSED on the evidence.

## 2. Child artefact §4 vs disk

`/opt/data/tmp/probe123/P36/P36-08_CROSS_SERVER_CLIENTS.md` md5 ff84b4522a67fbc3fa732a34eaef77b7 == committed `.workflow/reviews/P36-08_CROSS_SERVER_CLIENTS.md` md5 (same bytes). §4 lines 90–91: `before — 1000×700, 23516 B, md5 5d86c576f4dd113af8ec2a1c71ae20e3`; `after — 1000×700, 39935 B, md5 8ed281f31d8c78c0c0db37a850be95a2` — both match disk (§1). §4 states the frame is full page at `--window-size=1000,700`, that the earlier 780×380 pair was F1, that the harness is a hand-built DOM page using the repo's real index.css (P36-01/P36-06 precedent; no-deploy unit), that the status cell now uses the real `StatusBadge` markup `badge badge-green` (prior `badge badge-active`), and describes before/after exactly as the vision reads in §1.

## 3. Product untouched

```
git diff --stat 991e385..HEAD -- web/src internal cmd → 0 lines (empty)
git diff 66bc56c..ee4310e --stat → .workflow/reviews/P36-08_CROSS_SERVER_CLIENTS.md (+140) · .workflow/reviews/P36-09F_FIX.md (+69) — docs only
git show --stat ee4310e → same 2 files, 209 insertions, no .go/.ts/.tsx/.css
```
Cell re-run at HEAD (`cd web && CI=true npx vitest run src/components/crossServerClients.test.ts`): `4 passed (4)` in 111ms, `Test Files 1 passed (1)` — with web/src identical to 991e385, this is the 991e385 cell result: 4/4 green. No re-run of the full suite or build needed beyond P36-09's measurements (product bytes unchanged).

## 4. Harness status-cell change is harness HTML only

`grep -o 'class="badge[^"]*">[^<]*' shots/p3608_Dashboard_after.html` → `class="badge badge-green">active`. `badge-green` exists in product `web/src/index.css:296` and is what `web/src/components/StatusBadge.tsx:2` emits for `active`; `badge-active` is absent from `web/src/index.css` (grep count 0). The change is in `/opt/data/tmp/probe123/P36/shots/p3608_Dashboard_after.html` only (not in the repo); `git diff 991e385..HEAD -- web/src internal cmd` is empty, so no product change. The harness HTML itself is illustrative (hand-built), as P36-09 noted; the probative DOM proof remains the cell (§3).

## Notes (non-blocking)

- N1 — the harness's `<span class="badge badge-green">active</span>` now matches the product class, but the harness remains a hand-built DOM page, not the live deployed dashboard; unchanged from P36-09 position (cell is the DOM proof; shots are illustrative of the layout).
- N2 — before/after PNG footers ("before: …" / "after: …") are harness prose; they are consistent with what is rendered.
- N3 — live OVH peer advertises 0 children today → the real dashboard shows the empty state until the peer announces; booked Go follow-up, not a web-unit failure (unchanged).

## VERDICT

**PASS** — F1 closed from disk: both PNGs are 1000×700 with the claimed sizes and md5s; the after frame shows the `CLIENTS VIA OTHER SERVERS (1)` card (row `edge-1 | radxa-e54c | active badge | announced`) and the graph `via radxa-e54c` label with `radxa-e54c` kept as a node; the before frame at the same height shows no card and no `via` label; child §4 quotes the sizes/md5s that match disk and describes the frames accurately; product code untouched by ee4310e (docs-only 2 files, 209 insertions; `git diff 991e385..HEAD -- web/src internal cmd` empty); cell 4/4 green re-run at HEAD (web/src == 991e385); harness badge class corrected to the real `badge-green` in harness HTML only.

P36-09G PASS — /opt/data/tmp/probe123/P36/P36-09G_REVIEW.md · sha ee4310e · evidence before 1000x700 23516 B md5 5d86c576 / after 1000x700 39935 B md5 8ed281f3 (card + row edge-1|radxa-e54c|active|announced shown), cell 4/4 green re-run, product diff 991e385..HEAD empty · open: live OVH peer advertises 0 children (Go follow-up, outside this unit)
