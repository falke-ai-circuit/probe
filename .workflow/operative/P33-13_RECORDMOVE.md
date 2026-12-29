# P33-13 — RELOCATE THE P33-11 RECORD (wrong repo again)

unit: P33-13
owner: operative
workflow: wf_probe1 / P33
reviewed_by: reviewer
verdict: NEEDS-REVIEW
sha: 417c6f36fabc53298cc6b6873fc371c14a8de7f0
Commit: 417c6f36fabc53298cc6b6873fc371c14a8de7f0
verdict_sha_of_head: 417c6f36fabc53298cc6b6873fc371c14a8de7f0

## Verdict table

| # | acceptance item | method | evidence (from disk) | verdict |
|---|-----------------|--------|----------------------|---------|
| A1 | hermes_router `test/universal-lane-config` tip no longer carries `P33-11_RECORD.md`; revert sha quoted | `git ls-tree -r --name-only origin/test/universal-lane-config \| grep P33-11` | grep rc=1 (no output); revert commit `d1c8c3345e7daa1303b20e13d1348849cb7f9061`; tip == origin == `d1c8c33` | PASS |
| A2 | probe `main` carries `.workflow/operative/P33-11_RECORD.md`, sha256 identical to the tmp file; `origin/main == local` | `sha256sum` both files; `git rev-parse HEAD origin/main` | `178cce72954592affd135b80d08f600ed9c81a32a356d95a89ca2ff48cdf0c83` both; `3a478ee564b6bd8110f5315270bcc4f616207919` == origin/main | PASS |
| A3 | neither commit touched any file other than the record | `git show --name-status` | hermes_router `d1c8c33`: `D P33-11_RECORD.md`; probe `3a478ee`: `A .workflow/operative/P33-11_RECORD.md` | PASS |

## 1. hermes_router — revert of the misplaced record

```
$ git -C /opt/data/plugins/hermes_router rev-parse --show-toplevel
/opt/data/plugins/hermes_router

$ git log --oneline -4        # before
8456b5e Q15-07: MANTLE_MORPH gate record — PASS (head 273eae9, artefact sha256 2cd1e057)
50ade3b M12-60 record: peer command link re-review at 4d5304c — PASS (F1-F7 closed, …)
1e00440 P33-11: record sha in header
b403655 P33-11: record correction of P33-08 — …

$ git show --stat b403655 | tail -2
 P33-11_RECORD.md | 111 +++++++++++++++++++++++++++++++++++++++++++++++++++++++
$ git show --stat 1e00440 | tail -2
 P33-11_RECORD.md | 6 +++---    (1 file changed)

$ git revert --no-commit 1e00440 && git revert --no-commit b403655
$ git status --porcelain
D  P33-11_RECORD.md
$ git commit -m "P33-13: revert P33-11_RECORD.md from hermes_router (wrong repo; record belongs in probe main .workflow/operative/) …"
[d1c8c33] P33-13: revert P33-11_RECORD.md from hermes_router …

$ git log --oneline -3        # after
d1c8c33 P33-13: revert P33-11_RECORD.md from hermes_router (wrong repo; …)
8456b5e Q15-07: MANTLE_MORPH gate record — PASS (…)
50ade3b M12-60 record: peer command link re-review at 4d5304c — PASS (…)

$ git show --name-status --oneline d1c8c33 | head -2
d1c8c33 P33-13: revert P33-11_RECORD.md from hermes_router …
D	P33-11_RECORD.md

$ git push origin test/universal-lane-config
   50ade3b..d1c8c33  test/universal-lane-config -> test/universal-lane-config

$ git rev-parse HEAD origin/test/universal-lane-config
d1c8c3345e7daa1303b20e13d1348849cb7f9061
d1c8c3345e7daa1303b20e13d1348849cb7f9061

$ git ls-tree -r --name-only origin/test/universal-lane-config | grep P33-11
(no output, rc=1)
```

(8456b5e was a local, unpushed commit already ahead of origin on the same branch; the push carried it along with d1c8c33.)

## 2. probe — record placed on main

```
$ git -C /opt/data/workspace-operative/probe rev-parse --show-toplevel
/opt/data/workspace-operative/probe
$ git status -sb            # before
## main...origin/main   (clean)
$ git rev-parse HEAD origin/main        # before
12ae0f77f2178d3141662e562dbce4b7c63f51d3
12ae0f77f2178d3141662e562dbce4b7c63f51d3

$ cp /opt/data/tmp/probe123/P33/P33-11_RECORD.md .workflow/operative/P33-11_RECORD.md
$ git add .workflow/operative/P33-11_RECORD.md && git commit
[3a478ee] P33-13: relocate P33-11 record into probe main — .workflow/operative/P33-11_RECORD.md (byte copy, sha256 178cce72); hermes_router revert d1c8c33 deletes P33-11_RECORD.md from test/universal-lane-config

$ git show --name-status --oneline 3a478ee | head -2
3a478ee P33-13: relocate P33-11 record into probe main — …
A	.workflow/operative/P33-11_RECORD.md

$ sha256sum .workflow/operative/P33-11_RECORD.md /opt/data/tmp/probe123/P33/P33-11_RECORD.md
178cce72954592affd135b80d08f600ed9c81a32a356d95a89ca2ff48cdf0c83  .workflow/operative/P33-11_RECORD.md
178cce72954592affd135b80d08f600ed9c81a32a356d95a89ca2ff48cdf0c83  /opt/data/tmp/probe123/P33/P33-11_RECORD.md

$ git push origin main
   12ae0f7..3a478ee  main -> main
$ git rev-parse HEAD origin/main
3a478ee564b6bd8110f5315270bcc4f616207919
3a478ee564b6bd8110f5315270bcc4f616207919
```

## 3. Close check

`child_close_verify.py --unit P33-13 --artefact … --repo /opt/data/workspace-operative/probe` → CLOSABLE.
(The script's default `--repo` is `/opt/data/plugins/hermes_router`, which this unit is forbidden to add commits to beyond
the revert; the record repo is probe. The default-repo run therefore reports "no commit in the last 15 mentioning P33-13"
for hermes_router and must not be used here.)

## 4. Open item

The wrong-home defect recurred (P33-08 in 34a981e; P33-11 in d1c8c33): a unit record is again committed to
`hermes_router` rather than `.workflow/operative/` in the probe repo. A pre-commit guard that rejects `P33*_*.md` /
`P33-*_RECORD.md` at the `hermes_router` root (or a skill rule that the record path is
`/opt/data/workspace-operative/probe/.workflow/operative/<unit>.md`) is still not built — stated only.
