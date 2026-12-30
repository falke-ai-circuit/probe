# P33-16 — BUILD THE home_sha_binding GUARD

unit: P33-16
owner: coder
workflow: wf_probe1 / P33
reviewed_by: reviewer
verdict: PASS
Commit: cb057861fa03cb7689c7a897f6ce132674f4235b
verdict_sha_of_head: cb057861fa03cb7689c7a897f6ce132674f4235b

Source: `/opt/data/tmp/probe123/P33/P33-14_GUARD.md` A3 (analyst).

## Guard

`/opt/data/profiles/orchestrator/scripts/close_gate.py` (copy in
`/opt/data/tmp/probe123/P33/p3316_cases/close_gate.py.p33-16`; scripts dir is not a git repo, so the
change is recorded here):

- `HOME_REPOS = {"wf_probe1": "/opt/data/workspace-operative/probe"}` at `close_gate.py:33`
- `--home` argument at `close_gate.py:59` (overrides the map; cwd is never consulted)
- home_sha_binding block at `close_gate.py:97-131`: reads `unit:` / `owner:` / `workflow:` fields
  (`UNIT_RE` :35, `OWNER_RE` :36, `WORKFLOW_RE` :37, title fallback `# Pxx-NN`), resolves the home
  from `--home` or the workflow map, then requires `git -C <home> cat-file -t <sha>` == `commit`
  **and** `git -C <home> show --name-only <sha>` to include `.workflow/<owner>/<UNIT>*`
  (`_` treated as `-`). The checked sha is `verdict_sha_of_head` (fallback `Commit:`).
- No home (unmapped workflow, no `--home`) → FAIL `home_sha_binding: no home repo for this close`.

## Verdict table

| Row | Claim | Method | Evidence from disk | Verdict |
|-----|-------|--------|--------------------|---------|
| A1 | guard implemented in close_gate.py and the map/argument that supplies the home repo | read source | `close_gate.py:33` `HOME_REPOS = {"wf_probe1": "/opt/data/workspace-operative/probe"}`; `:59` `--home`; `:97-131` block: `cat-file -t` == `commit` + `show --name-only` touching `.workflow/<owner>/<UNIT>*`; unmapped workflow with no `--home` → FAIL `no home repo for this close (… cwd is never used as the home)` (EXIT=1, `nomap.md`) | PASS |
| A2 | REFUSES the four hermes_router-only shas | close_gate on synthetic closes naming each sha, `--repo /opt/data/plugins/hermes_router --no-head-check` | `adae75b` FAIL EXIT=1 `home_sha_binding: adae75b is not a commit object in home repo /opt/data/workspace-operative/probe`; `71f8a23` FAIL EXIT=1 same; `b403655` FAIL EXIT=1 same; `1e00440` FAIL EXIT=1 same; log `/opt/data/tmp/probe123/P33/p3316_gate.log` | PASS |
| A3 | PASSES the four probe-main record shas | close_gate on synthetic closes naming each sha, `--repo /opt/data/workspace-operative/probe --no-head-check` | `70c5109` PASS EXIT=0; `417c6f3` PASS EXIT=0; `f8f3c0e` PASS EXIT=0; `3a478ee` PASS EXIT=0 (`p3316_gate.log`); each sha resolves in probe and touches `.workflow/operative/P33-*` | PASS |
| A4 | no regression: well-formed probe-main close exits 0 | `python3 close_gate.py /opt/data/tmp/probe123/P33/P33-10_RADXA.md --repo /opt/data/workspace-operative/probe --no-head-check`; plus head-bound case at `72bcaf3` | real P33-10 close → `PASS /opt/data/tmp/probe123/P33/P33-10_RADXA.md (repo HEAD 72bcaf3)` EXIT=0; head-bound negative control: a close naming HEAD `72bcaf3` for P33-16 FAIL EXIT=1 (`does not touch .workflow/coder/P33-16*`) because HEAD is P33-12's record, proving the path predicate bites; `--home /opt/data/plugins/hermes_router` on `adae75b` still FAIL EXIT=1 (`does not touch .workflow/operative/P33-08* (touched: ['P33_08.md'])`) | PASS |

## Notes

- `--repo` remains a caller argument for the pre-existing review/head checks; the new binding never
  takes the home from `--repo` or cwd. Explicit `--home` overriding the map is still qualified: the
  wrong sha fails the record-path predicate even when the home is hermes_router.
- Existing `AUTHORS_FIELD` regex was widened to accept the plain `Commit:` line and its sha is read
  from group 2 (`close_gate.py:72-73`).

## Open item

- None for the guard. A well-formed close whose `verdict_sha_of_head` names a code commit (not the
  record commit) is refused by design — the close header now has to name the commit that carries the
  `.workflow/` record. Other workflows need a `HOME_REPOS` row before the gate will pass them.
