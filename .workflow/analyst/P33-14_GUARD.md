# P33-14 — WRONG-HOME RECORD COMMITS — measure the cause, name the one guard

unit: P33-14
owner: analyst=analyst
workflow: wf_probe1 / P33
reviewed_by: reviewer
verdict: NEEDS-REVIEW
sha: 89e2bb18f5598b78695d903ed75d0b89fdd39ca2
Commit: 89e2bb18f5598b78695d903ed75d0b89fdd39ca2
verdict_sha_of_head: 89e2bb18f5598b78695d903ed75d0b89fdd39ca2

Read-only measurement. No code change, no guard built, nothing committed to
`/opt/data/plugins/hermes_router`.

## A1 — where the operative's shell cwd is when it writes records

Substrate: `/opt/data/profiles/operative/state.db`, table `messages` (id · role · tool ·
timestamp UTC · `cwd` field of the tool result).

P33-08 (wrong home, commit `adae75b` at 15:38:06):

- msg 153859, assistant, 15:37:53 — `write_file` → `/opt/data/tmp/probe123/P33/P33_08.md`
  (absolute path: the WRITE is cwd-independent and lands on the correct artefact path).
- msg 153862, assistant, 15:38:04 — terminal command:
  `cd /opt/data/plugins/hermes_router && git status --porcelain | head -5; cp /opt/data/tmp/probe123/P33/P33_08.md ./P33_08.md && git add P33_08.md && git commit -q -m "P33-08: ..."`
- msg 153863, tool terminal, 15:38:11 — **`"cwd": "/opt/data/plugins/hermes_router"`**, exit_code 0,
  output `adae75b P33-08: ROLL OUT wss + CLOSE PLAINTEXT DOORS …`.
- msg 153866, assistant, 15:38:23 — `cd /opt/data/plugins/hermes_router && S=$(git rev-parse HEAD) …`
  → rewrites the header shas from that repo's HEAD and commits `71f8a23`;
  then `python3 /opt/data/profiles/orchestrator/scripts/child_close_verify.py --unit P33-08 --artefact /opt/data/tmp/probe123/P33/P33_08.md`
  → msg 153868, 15:38:26: `verdict : CLOSABLE` (default `--repo` = hermes_router).

P33-11 (wrong home again, commit `b403655` at 17:00:00):

- msg 154058, assistant, 16:58:5x — terminal:
  `cp /opt/data/tmp/probe123/P33/P33-11_RECORD.md /opt/data/plugins/hermes_router/P33-11_RECORD.md` then
  `cd /opt/data/plugins/hermes_router && git add P33-11_RECORD.md && git commit -q -m "P33-11: …"`
- msg 154059, tool terminal, 17:00:00 — `b403655 …` (`cwd` `/opt/data/plugins/hermes_router`).
- msg 154060/154061, 17:00:06/17:00:09 — same `cd /opt/data/plugins/hermes_router && … git push origin test/universal-lane-config`
  → `1e00440`, header `Commit: b403655…`, `child_close_verify` again on the default repo.

Repo / branch the cwd commits on (measured now):

- `git -C /opt/data/plugins/hermes_router rev-parse --abbrev-ref HEAD` → `test/universal-lane-config`
- `git -C /opt/data/plugins/hermes_router config --get remote.origin.url` → `https://github.com/falke-ai-circuit/hermes-router.git`
- msg 154045, 16:55:18 — `## test/universal-lane-config...origin/test/universal-lane-config`

Verdict A1: **PASS.** The operative's cwd at both record commits was
`/opt/data/plugins/hermes_router` — the hermes-router work tree, checked out on branch
`test/universal-lane-config`. Probe main `/opt/data/workspace-operative/probe` was reached
in the same session only for reads (msg 154053, `cwd` `/opt/data/workspace-operative/probe`)
and by the later, correct records. The artefacts themselves were written to the right path
(`/opt/data/tmp/probe123/P33/P33_08.md`, `P33-11_RECORD.md`); the commit was made with an
explicit `cd`, i.e. the home was chosen by the operative's shell, not derived from the unit.

## A2 — existing-gate inventory

| gate | file | what it reads | verdict |
|---|---|---|---|
| `close_gate.py` | `/opt/data/profiles/orchestrator/scripts/close_gate.py` | regexes at `:27` (`**Commit:**`), `:31-33` (`reviewed_by:` / `verdict:` / `verdict_sha_of_head:`); `head = git(a.repo, rev-parse --short=7 HEAD)` `:60`; sha must equal unit head or repo HEAD `:82-89`; placeholder reviewer refused `:72-75` | **DOES NOT REFUSE** — `--repo` is a caller argument (`:48`); it binds `verdict_sha_of_head` to the HEAD of *whatever repo it is pointed at* (`:82-89`) and never checks the repo owns the unit. Pointed at hermes_router it passes `adae75b`/`b403655` by construction. It was also not invoked on either unit (no close_gate row in the operative session for P33-08/P33-11). |
| `child_close_verify.py` | `/opt/data/profiles/orchestrator/scripts/child_close_verify.py` | artefact size ≥400 B `:59-61`; `git -C repo status --porcelain` clean `:37`; `any(a.unit in c for c in unit_commits)` over last 15 one-line log `:69`; `--repo` default **`/opt/data/plugins/hermes_router`** `:54` | **DOES NOT REFUSE** — with the default repo the wrong-home commits ARE the evidence: msg 153868 (15:38:26) `UNIT P33-08 … head 71f8a23 … verdict : CLOSABLE` and P33-11 likewise. It checks "a commit mentions the unit in this repo", never "this repo is the unit's home". |
| `unit_record.py` | `/opt/data/profiles/orchestrator/scripts/unit_record.py` | `repo = primary_repo or parsed.get("repo")` `:212`; `head_full = resolve(repo, short)` `:237`; unresolved sha writes `head_sha_resolved: false` and returns 1 but still writes the record `:247-263`, `:394-402` | **DOES NOT REFUSE** — the repo is a CLI arg (`--repo`, `:346`); ownership is never checked; an unresolvable sha is recorded as `head_sha_resolved:false` in the record of whatever repo was handed in. |
| fleet pre-commit hooks | `.git/hooks/` in `/opt/data/plugins/hermes_router` and `/opt/data/workspace-operative/probe`; `git config --global --get core.hooksPath` | none — `ls .git/hooks | grep -v sample` → 0 files in both repos; `core.hooksPath` unset (rc=1) | **DOES NOT REFUSE** — no hook runs at commit time anywhere in this fleet. |

Verdict A2: **PASS.** Four gate surfaces exist (close_gate, child_close_verify,
unit_record, hooks); none of them tests repo ownership of the unit, and the one the
operative actually ran (`child_close_verify`) defaults to the wrong repo and reported
CLOSABLE on the wrong-home commit.

## A3 — the one guard

**Gate: `home_sha_binding` — the close's sha must resolve in the unit's home repo.**

- **Where it lives:** a new check inside `/opt/data/profiles/orchestrator/scripts/close_gate.py`
  (next to the existing sha binding at `:82-89`), run at close time by the orchestrator with
  the home repo taken from the unit's brief (`repo:` / "Correct home" line, e.g. wf_probe1 →
  `/opt/data/workspace-operative/probe`), never from the operative's cwd.
- **What it reads:**
  1. the close artefact's `Commit:` / `verdict_sha_of_head:` sha (`close_gate.py:27,33,66`);
  2. the unit's home repo path (unit brief / workflow record);
  3. `git -C <home> cat-file -t <sha>` must be `commit`;
  4. `git -C <home> show --name-only <sha>` must include `.workflow/<owner>/<UNIT>` (the
     record path of the unit, e.g. `.workflow/operative/P33-10_RADXA.md`).
- **Which sha it requires:** the `verdict_sha_of_head` sha recorded in the close header —
  it must be a commit object **of the home repo** and that commit must touch the unit's
  `.workflow/<owner>/<UNIT>` path there. One sha, two predicates, no cwd involved.
- **Would have caught, with the real shas:**
  - `adae75b6958f1a9d09541b45a2e3f171e438277b` (P33-08 close artefact `P33_08.md`,
    `Commit:`/`verdict_sha_of_head:` = this sha) → `git -C /opt/data/workspace-operative/probe cat-file -t adae75b`
    → absent; the sha exists only in hermes_router, where the commit adds root-level
    `P33_08.md` (not `.workflow/operative/`) → **REFUSED**.
  - `b403655348ffefb5b2d9b7a402d22c305293da81` (P33-11 close artefact `P33-11_RECORD.md`)
    → absent in probe; hermes_router tree adds root-level `P33-11_RECORD.md` → **REFUSED**.
  - the two "record sha in header" commits of the same units, `71f8a23` and `1e00440`, are
    also hermes_router-only → **REFUSED** (the four wrong-home commits are all caught).
  - **passes** the correct closes: P33-10 close `P33-10_RADXA.md` names
    `70c51096f50ef81e073a07e0e6d951731f88593a` → resolves in probe, touches
    `.workflow/operative/P33-10_RADXA.md`; P33-13 close `P33-13_RECORDMOVE.md` names
    `417c6f36fabc53298cc6b6873fc371c14a8de7f0` → resolves in probe, touches
    `.workflow/operative/P33-13_RECORDMOVE.md`; also `f8f3c0e` and `3a478ee` (the corrected
    P33-08 / P33-11 records) resolve in probe and touch `.workflow/operative/P33_08.md` /
    `.workflow/operative/P33-11_RECORD.md`.

Verdict A3: **PASS** (guard named, located, described; not built — as instructed).

## Cross-checks (measured now)

```
git -C /opt/data/workspace-operative/probe cat-file -t adae75b   -> absent   (hermes_router: commit)
git -C /opt/data/workspace-operative/probe cat-file -t b403655   -> absent   (hermes_router: commit)
git -C /opt/data/workspace-operative/probe cat-file -t 70c5109   -> commit   .workflow/operative/P33-10_RADXA.md
git -C /opt/data/workspace-operative/probe cat-file -t 417c6f3   -> commit   .workflow/operative/P33-13_RECORDMOVE.md
git -C /opt/data/workspace-operative/probe cat-file -t f8f3c0e   -> commit   .workflow/operative/P33_08.md
git -C /opt/data/workspace-operative/probe cat-file -t 3a478ee   -> commit   .workflow/operative/P33-11_RECORD.md
git -C /opt/data/plugins/hermes_router show --name-only adae75b  -> P33_08.md
git -C /opt/data/plugins/hermes_router show --name-only b403655  -> P33-11_RECORD.md
```

NOT CHECKED: no scan of the rest of the fleet's unit records for other wrong-home commits
(this unit measured P33-08/P33-11 and their gates only).
