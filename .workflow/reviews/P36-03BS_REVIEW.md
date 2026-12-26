# P36-03BS — RE-GATE of P36-03B arm64 probe-server build rework r1 at d63574a

```
unit: P36-03BS
workflow: wf_probe1
milestone: P36
owner: reviewer=RE-GATE-ARM64-BUILD-R1
reviewed_by: reviewer
verdict: PASS
verdict_sha_of_head: d63574a
head_at_fix: a225d93
under_review: /opt/data/tmp/probe123/P36/P36-03B_ARM64_SERVER_BUILD.md (9087 B, 195 lines, sha256 050f7ec3ab2717cd58d9eb9c430b557b53cf9c61b9c83ea31ab8b5d56238fb4b = .workflow/coder/P36-03B_ARM64_SERVER_BUILD.md at 79c8eb7, diff-identical)
prior_gate: /opt/data/tmp/probe123/P36/P36-03BR_REVIEW.md (7577e4c, FIX-FIRST: F1 pin not reproducible, F2 outputs abridged)
rework_commits: d63574a (artefact +195/-0) · 79c8eb7 (artefact 2 insertions 2 deletions: verdict_sha_of_head line, close-line pin)
```

All measurements below are mine, in a worktree I created this turn (`/opt/data/tmp/probe123/wt-p36-03bs`,
detached at a225d9307eb3e0e5f1f1d00f2073c5f3eed6e2f8, `git status --short` empty).

## 1. F1 — pin reproduces from a clean a225d93 worktree — HOLDS

```
$ make server-arm64
CGO_ENABLED=0 GOOS=linux GOARCH=arm64 /opt/data/sdk/go1.23.12/bin/go build -trimpath -o ./build/probe-server-linux-arm64 ./cmd/probe-server/
$ stat -c '%s' build/probe-server-linux-arm64
16011155
$ sha256sum build/probe-server-linux-arm64
40502274e3a5705a2ebdd2c2325e5caa9071a4699a5f5424e813044fbad13696
```

- Matches the recorded pin (`16011155 B` / `40502274e3a5705a2ebdd2c2325e5caa9071a4699a5f5424e813044fbad13696`) exactly.
- Reproduced 3× by me from the same clean worktree: default cache (5.5 s), fresh `GOCACHE`, fresh
  `GOCACHE` + `GOFLAGS=-mod=vendor` → all three `16011155` / `40502274…`. The build line printed by
  `make server-arm64` is the Makefile target verbatim.
- Record-only copy in the main tree (`/opt/data/workspace-operative/probe/build/probe-server-linux-arm64`,
  git-ignored) = same `40502274…`.
- Old pin withdrawn in the text, not merely replaced: `grep -n 5fcf7f11` on the artefact → one hit,
  line 77, `- WITHDRAWN pin: 5fcf7f11… / 16011123 B`; the retraction sentence is line 96 ("The old pin
  is withdrawn; the pin is the clean a225d93 build above"). Repo-wide `grep -rn 5fcf7f11 .workflow`
  → the artefact line 77 and the prior review P36-03BR (history); no current pin uses it.

## 2. F2 — quoted outputs are complete verbatim — HOLDS

Compared my own outputs byte-for-byte against the artefact's fenced blocks:

| block (artefact lines) | diff vs mine | result |
|---|---|---|
| `go version -m` (137-150) | empty | identical — 13 output lines, full `build` lines incl. `DefaultGODEBUG=…`, `GOARM64=v8.0` |
| `readelf -h` (104-123) | empty | identical (20 lines) |
| `readelf -l … \| grep -c INTERP` (127-128) | `0` | identical |
| `strings -a … \| grep -c '1\.20\.13'` (130-131) | `1` | identical |
| `make check-build-matrix` (161-167) | empty | identical, `MATRIX_EXIT=0`; line 160 command line matches |
| `make vet` (156-158) | `/opt/data/sdk/go1.23.12/bin/go vet ./...` + `VET_EXIT=0` | matches |

- The two elisions in the artefact are marked: `…  (updating-files progress lines elided)` (line 25) and
  `GOCACHE=<fresh dir>` / `GOFLAGS=-mod=vendor` placeholders. No unmarked truncation in any quoted
  output block.
- "bare `go` is not on PATH here" (line 134): measured `command -v go` → none. Accurate.

## 3. Rework touches no code — HOLDS

- `git show --stat d63574a` → `.workflow/coder/P36-03B_ARM64_SERVER_BUILD.md | 195 +++` (1 file,
  195 insertions, 0 deletions). Parent `537e901`.
- `git show --stat 79c8eb7` → same file, 2 insertions 2 deletions (the `verdict_sha_of_head` line and
  the close-line pin `<<MAINSHA>>` → `d63574a`). No `.go`, no `Makefile`.
- `git diff a225d93 d63574a --stat` is NOT isolating: it spans 9 intervening commits (79e368d,
  7577e4c, 869b21f, 6fce53c, 650b2af, 44826cb, 504871a, 3a688e6, 537e901) and reports 16 files / +1683 / −105.
  The only code-bearing commit in that range is `44826cb` (P32-04, already gated at P32-04R / 3a688e6)
  — `git log --oneline a225d93..d63574a -- '*.go'` lists exactly that one commit. Isolating checks for
  the rework itself are the two `git show --stat` above: artefact only.
- a225d93 itself is Makefile-only: `git show --stat a225d93` → `Makefile | 18 +++…` (+15/−3);
  `git diff 2716e66 a225d93 -- '*.go' | wc -l` → `0`.

## 4. Gates and open items — HOLDS

- P36-03I stays gated: artefact lines 187-188 (N4) and 190-193 name P36-03I as the owner of the
  deploy/run leg and state nothing executed the arm64 binary on a target host. That is the accepted
  open item, not a blocker here.
- Honesty on tests: line 10 `suite: … go test ./... NOT re-run in this rework`, lines 174-179 repeat
  it and cite the standing log `P36-03B_go_test.log` (12 ok, 0 FAIL) as the prior record, not claimed
  green by this rework.

## Notes (non-blocking)

- N1 The pin is a225d93's binary. Main at 79c8eb7 carries P32-04's code; measured `make server-arm64`
  from a clean 79c8eb7 worktree → `16000660 B` / `1cdc1ee6…`, not the pin. Any later unit that builds
  at main must re-record; the pin is valid for a225d93 only (as the artefact states, line 9/72).
- N2 `git diff a225d93 d63574a --stat` (the brief's item-3 command) mixes in 44826cb for the reason
  above; the rework's own commits are artefact-only.
- N3 The excluded untrimmed variant is worktree-path dependent (no `-trimpath`): rebuilt at
  `/opt/data/tmp/probe123/wt-p36-03b` → `16015573 B` / `7933f3cc73e8171e168af5f770021e1efe2bef274e767364aa4077c770be1621`
  (exactly the artefact's numbers); rebuilt at `/opt/data/tmp/probe123/wt-p36-03bs` → `16015589 B` /
  `513f40a4…`. The artefact's numbers are honest for the path it names; the `-trimpath` pin is the
  path-independent one (same `40502274…` from both worktree names).
- N4 Artefact R5 line 88 cites the dirty-tree build `16,000,644 B` from P36-03BR — prior measurement,
  not re-derived here (that tree no longer exists). Not load-bearing for the pin.

## Verdict

PASS. Items 1-3 hold on my own measurement: the recorded pin `16011155 B` / `40502274…` reproduces
from a clean a225d93 worktree (3/3 identical builds), every quoted output block is byte-identical to
the tool output (with the two elisions marked), and the rework commits are artefact-only (no code, no
Makefile). Open item: P36-03I — arm64 binary not yet executed on dietpi-arr.

P36-03BS PASS — /opt/data/tmp/probe123/P36/P36-03BS_REVIEW.md · verdict PASS · sha d63574a · open: arm64 binary not yet executed on dietpi-arr (P36-03I)
