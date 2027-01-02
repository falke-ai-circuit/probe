```
unit: P43-05S
workflow: wf_probe1
milestone: P43 — TRANSFERS (resume preflight: part ahead of durable acked offset)
owner: architect=design
reviewed_by: reviewer
verdict: PASS
head_at_amend: 740f036 (P43-05G gate record; code head be9d101)
verdict_sha_of_head: PENDING-REBIND
rebind: PENDING-REBIND
**Commit:** PENDING-REBIND
open: none in this unit — the §3 rule now matches acceptance L2/L3; the truncate mechanism (FSParams.TruncateTo additive + file_remove fallback for pre-field agents) is coder work under the P43-05T fix, not this unit.
```

# P43-05S — P43-01_SPEC amendment: resume preflight (gate P43-05G F3, `740f036`)

Input: `/opt/data/tmp/probe123/P43/P43-05G_GATE.md` § F3 — FIX-FIRST, on the BUILT binary resume after an agent kill
(L2) or server kill (L3) lands terminal `failed PART_DIVERGED` at `internal/server/filetransfer.go:873-877`
("agent part holds N bytes, acked offset is M"). Cause: the agent part is ahead of the durable `acked_offset` (the
checkpoint is throttled; a chunk landed and was acked in memory but the durable offset did not advance — measured L3
run 3: durable 3145728, agent part 4194304). The spec contradicted its own acceptance table: §3 said `size > AckedOffset`
→ failed, L2/L3 require resume → done.

Amended artefact: `.workflow/architect/P43-01_SPEC.md` (= `/opt/data/tmp/probe123/P43/P43-01_SPEC.md`).
No code, no deploy.

## The invariant (one line, now §1)

> `AckedOffset` is the durable resume point; the part may legitimately run ahead of it by the in-flight chunk(s);
> resume starts at `AckedOffset`, never at part size.

## §1 — new block (inserted before `**Idempotent create:**` in §1)

**BEFORE:** no resume-preflight rule in §1 (the only preflight text lived in §3 and said `size > AckedOffset` → failed).

**AFTER:**

- §1 heading line: `**Resume-preflight invariant (P43-05S, gate P43-05G F3 at 740f036):**` … "resume starts at
  `AckedOffset`, **never** at the part size, and the preflight reconciles the part to `AckedOffset` before the first
  chunk is sent".
- §1 table, row 2 (the changed rule):
  - BEFORE: `size > AckedOffset` → failed `PART_DIVERGED` (the agent has bytes we never acked — do not guess)
  - AFTER: `part > AckedOffset` → **truncate the part to `AckedOffset`**, re-`fs_stat`, continue from `AckedOffset`;
    the excess is the uncheckpointed in-flight chunk(s), re-sent; the final hash is checked on assembly either way.
    Upload leg: `file_save` gains the additive optional `TruncateTo *int64` on `FSParams` (`messages.go:423-438`, same
    style as the P8-05 `ExpectedSize`/`ExpectedSHA256` fields); agent `f.Truncate(n)` before the chunk loop. Old agent
    ignores the field → the re-`fs_stat` catches it → fallback `file_remove` the part, `AckedOffset = 0`, log
    `[transfer] %s: part ahead by %d bytes, truncate unsupported — restarting from 0`. Download leg: the part is
    server-local → `os.Truncate(localPart, AckedOffset)`, no protocol.
- §1 table, row 4 (new, the terminal case): `part` missing/unreadable or not a regular file while `AckedOffset > 0`,
  or truncate + `file_remove` both fail → `failed PART_DIVERGED` — the only terminal case.

## §3 — failure-table rows

**Row "agent restarts mid-transfer" — BEFORE:**

> `size == AckedOffset` → continue from `AckedOffset`; `size < AckedOffset` → `AckedOffset = size`, continue;
> `size > AckedOffset` → `failed PART_DIVERGED` (the agent has bytes we never acked — do not guess)

**AFTER:**

> `size == AckedOffset` → continue from `AckedOffset`; `size < AckedOffset` → `AckedOffset = size`, continue;
> **`size > AckedOffset` → truncate the agent part to `AckedOffset` and continue from there (P43-05S; the excess is
> the uncheckpointed in-flight chunk(s), re-sent and hash-checked on assembly) — NOT terminal**; `PART_DIVERGED` only
> when the preflight cannot repair the part (§1 last row)

**Row "server restart" — BEFORE:** `load()` marks it `interrupted(server_restart)` (§2.3); `/resume` runs the same
3 checks.

**AFTER:** same, with the §1 preflight named — including the `part > AckedOffset` truncate (durable 3145728 vs part
4194304 at `740f036`); the row now resumes → `done`.

## §3 — new paragraph: `PART_DIVERGED` terminal only when unrepairable (exact list)

- (i) `fs_stat` on the part returns an error other than "does not exist" while `AckedOffset > 0`;
- (ii) the part path is not a regular file (directory, socket, dangling link);
- (iii) the truncate (or the `file_remove` fallback) reports success but a re-`fs_stat` still shows `size > AckedOffset`;
- (iv) the truncate and the remove both error.
- Assembly hash mismatch is **`SHA_MISMATCH`**, not `PART_DIVERGED`.

## §6 — acceptance rows L2 / L3: unchanged, stay PASS-required

> L2 and L3 stay PASS-required as written (P43-05S) — no relaxation: the resume must reach `done` after the §1
> preflight truncates the part to `AckedOffset`.

L2 and L3 are NOT weakened, not reworded to "done or interrupted". The fix lands in code (P43-05T) and the reviewer
re-runs L2/L3 on the built binary.

## §8 — decision added

- **D-8** (P43-05S, gate P43-05G F3) part may run ahead of the durable `AckedOffset`; resume truncates the part to
  `AckedOffset` and continues (`FSParams.TruncateTo` additive, `file_remove`+restart-from-0 fallback for old agents);
  `PART_DIVERGED` terminal only in the four §3 cases.

## Header

Spec header gains `amended_by: P43-05S (2027-01-02) — gate P43-05G F3 at 740f036: §1 resume-preflight invariant
added, §3 failure-table row for agent/server kill rewritten (truncate the agent part to AckedOffset instead of
terminal PART_DIVERGED); acceptance L2/L3 stay PASS-required as written`.

## What this unit does NOT touch

D1 (LocalPath persisted), D3-D4 (auto-resume knob), §2.3 checkpoint cadence, §4 UI, §5 inventory, §7 substrate — all
as written at `706417a` / content `db40d6d`.

P43-05S — spec amendment only · gate P43-05G F3 addressed · L2/L3 PASS-required unchanged
