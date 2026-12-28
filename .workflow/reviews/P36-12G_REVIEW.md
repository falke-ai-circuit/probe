VERDICT PASS P36-11 F1 re-gate 02223bb · relay 3/3 (P3611 2 + P3612F 1) · pkg ok 28.085s · mutation EXIT=1 · build/vet 0 · gofmt 0 · product code 94783e7 unchanged · open: sealed advertised-list naming is a design follow-up (relay blind hop, no name source)

# P36-12G — RE-GATE of P36-12 F1 only (sealed client under default --e2e=true)

```
unit: P36-12G
workflow: wf_probe1
milestone: P36
owner: reviewer=P36-12G RE-GATE (P36-12 F1 only)
reviewed_by: reviewer
verdict: PASS
verdict_sha_of_head: c4b6e45bb76960c4e578b2ab8e91ed87a6b30799
repo: /opt/data/workspace-operative/probe (main, clean)
head: c4b6e45 (P36-12F record), parent 02223bb (P36-12F test cell), parent 9843560 (P36-12 gate), 94783e7 (P36-11)
prior gate: /opt/data/tmp/probe123/P36/P36-12_REVIEW.md (FIX-FIRST, F1)
measured: 2026-12-28
```

SHAPE: `SHAPE none` — P36-12F adds no product code; the only code file is the test cell `internal/relay/p3612f_sealed_advertise_test.go` (+125).

## 1. F1 closure — three items from the P36-12 fix list

**FIX-1 corrected P36-11 §4.** `/opt/data/tmp/probe123/P36/P36-11_READVERTISE.md:79-98` and the committed copy `git show HEAD:.workflow/reviews/P36-11_READVERTISE.md` are byte-identical (diff empty). Text at :79-84 now says: the 0→1→0 sequence holds ONLY under `--e2e=false`; under the default/deployed `--e2e=true` the agent's first frame is E2E ciphertext, the relay holds no key (P31-23A blind hop), `clientNameFromFirstFrame` returns `""` → `advertisedSnapshot()` len 0 → the re-advertise frame carries NO named child ("0 from the start, not 1 then 0"); the previous "sent before the channel refusal either way" sentence is marked wrong for sealed clients. :86-95 carries the measured default-posture run (sealed frame 186 bytes first 2=a4af; relay log `advertised 0 directly connected agents after client-set change` twice; `TOPOLOGY-E2E p3612f-live advertises=True advertised_children=0 children=[]`). :96-98: owner-downstream — under default e2e the dashboard can read a FORWARDED sealed client through the live channel child, not through the `advertised_children` advertisement; DESIGN FOLLOW-UP: a sealed advertised child needs a name source the relay does not have; P36-11 does not provide it. This matches the P36-12 finding, not softening it.

**FIX-2 the cell.** `internal/relay/p3612f_sealed_advertise_test.go` (125 lines, committed at 02223bb). Read:
- `p3612fDialSealedAgent` (:32-64) builds `crypto.NewManager(token, true)`, asserts `CipherError()==nil` and `IsActive()`, encrypts `p3006AgentFirstFrame(t, name)` (a real `protocol.Envelope`/`AgentInfo` JSON, `p3006_advertise_test.go:25-48`), asserts the ciphertext does NOT unmarshal as JSON (:46-49 — the whole point), dials `/ws` and writes it as a BinaryMessage.
- `TestP3612F_SealedFirstFrameIsNotNamedInAdvertisement` (:70-125): real relay (`New(Config{AllowAnyDownstream:true})`) against `p3122StartUpstream`; waits `p2203WaitChannels(t, rl, 1)`; asserts `len(channels.All())==1`; asserts `ch.FirstFrame` non-empty (:103-105); asserts `clientNameFromFirstFrame(ch.FirstFrame)==""` (:106-108); asserts `len(rl.advertisedSnapshot())==0` (:110-112); reads the `advertised_children` frame via `p3611WaitAdvertisement(t, up, "relay/p3612f-relay/sealed-client", false)`; asserts `len(children)==0` (:118-121) and `adv["advertises"]==true` (:122-124). Not vacuous: the name check, the snapshot check and the frame check are direct assertions on live relay state and on wire bytes.

Run (head, reviewed tree):
```
go test ./internal/relay -run 'TestP3612F|TestP3611' -count=1 -v
--- PASS: TestP3611_PostRegistrationClientIsAdvertised (0.05s)
--- PASS: TestP3611_RegistrationSnapshotStillEmptyWhenNoClient (0.00s)
--- PASS: TestP3612F_SealedFirstFrameIsNotNamedInAdvertisement (0.03s)
ok  github.com/falke-ai-circuit/probe/internal/relay  0.090s   EXIT=0
```

Mutation (worktree `/opt/data/tmp/probe123/wt-p36-12g` at c4b6e45; `advertisedSnapshot()` changed to synthesise `fmt.Sprintf("sealed-%d", ch.ID)` instead of skipping an unnamed channel — i.e. the contract "never name what you cannot read" broken; one hunk, restored after):
```
MUT_EXIT=1
--- FAIL: TestP3612F_SealedFirstFrameIsNotNamedInAdvertisement (0.04s)
    p3612f_sealed_advertise_test.go:111: advertisedSnapshot with a sealed client = [{relay/p3612f-relay/sealed-2 ...}], want len 0
FAIL github.com/falke-ai-circuit/probe/internal/relay 0.096s
```
So the cell bites: naming a sealed channel reddens it at :111; the separate `clientName` assertion (:106) covers the other direction (a name source appearing in `clientNameFromFirstFrame`).

**FIX-3 design follow-up named.** P36-11 §4 :96-98 and `/opt/data/tmp/probe123/P36/P36-12F_FIX.md` §4: sealed advertised-list naming needs a name source the relay does not have (blind hop, P31-23A); `sendAdvertisement()` unchanged. Stated as a design follow-up, not claimed as delivered.

## 2. Product code unchanged (94783e7)

```
git diff --stat 94783e7..HEAD -- internal/relay/relay.go internal/relay/mux.go   → empty (0 lines)
git diff --stat 94783e7..HEAD                                                    → 4 files, +423:
  .workflow/reviews/P36-11_READVERTISE.md        | 119
  .workflow/reviews/P36-12F_FIX.md               |  80
  .workflow/reviews/P36-12_REVIEW.md             |  99
  internal/relay/p3612f_sealed_advertise_test.go | 125
git diff --stat 94783e7..HEAD -- web/ | wc -l    → 0
git show --stat 02223bb                          → internal/relay/p3612f_sealed_advertise_test.go only (+125)
git show --stat c4b6e45                          → 2 record files only (+199)
```
No product change: `sendAdvertisement()` and the P36-11 diff are exactly as gated at 94783e7; the only new code is a test.

## 3. Build / vet / gofmt / package

```
go version go1.23.12 linux/amd64
go build ./...                       BUILD=0
go vet ./internal/relay ./internal/server   VET=0
gofmt -l internal/relay/p3612f_sealed_advertise_test.go internal/relay/relay.go internal/relay/mux.go | wc -l  → 0
go test ./internal/relay -count=1    ok 28.085s (full package, registration/P3006/P3122 cells included)
```

## Notes (non-blocking)

- N1 — the cell's `advertised_children` frame wait uses `wantPresent=false` (`p3611FindAdvertisement`, `p3611_readvertise_test.go:22-43`), which accepts any `advertised_children` frame without the id. Only `sendAdvertisement()` emits that type (registration is `relay_register` with an `advertised_children` field, `mux.go:152`/`relay.go:452`), so the frame read is a real re-advertise; the "freshly fired on client-set change" property itself remains pinned by `TestP3611_PostRegistrationClientIsAdvertised`.
- N2 — the "sealed" premise is the cell's own `crypto.NewManager(token, true)` encryption of an `AgentInfo` envelope, which is the same construction `internal/agent` uses for the wire (e2e manager keyed by the token). It is a faithful byte shape, not a live agent binary run; the P36-12F record additionally ran the real binaries with a sealed python agent (P36-11 §4 :86-95), which corroborates.
- N3 — the child's artefact header still carries `reviewed_by: pending · verdict: pending` (P36-12F_FIX.md:8); that is the coder's record, superseded by this gate.

## VERDICT

**PASS** — P36-12 F1 is closed on disk: (a) P36-11 §4 is corrected to the measured default-posture result (0 from the start for sealed clients; 0→1→0 only under `--e2e=false`; the wrong "either way" sentence removed; DESIGN FOLLOW-UP stated; owner-downstream line now via live channel child, not the advertisement); (b) a committed cell encrypts a real agent first frame with the e2e manager, asserts ciphertext is not JSON, a channel is allocated, `clientNameFromFirstFrame==""`, `advertisedSnapshot()` len 0 and the re-advertise frame carries zero children — green at head and red under a name-synthesis mutation (EXIT=1, `:111`); (c) product code at 94783e7 is byte-unchanged (diff empty on relay.go/mux.go; 94783e7..HEAD is test + records only). Suite: relay 3/3 targeted, full package ok 28.085s; build 0; vet 0; gofmt 0; worktree clean. Open item is the declared design follow-up, not a defect of P36-11.

P36-12G PASS — /opt/data/tmp/probe123/P36/P36-12G_REVIEW.md · sha c4b6e45 · suite relay 3/3 (P3611 2 + P3612F 1), pkg ok 28.085s, mutation EXIT=1, build/vet 0, gofmt 0 · open: sealed advertised-list naming needs a name source the relay does not have (design follow-up; P36-11 does not claim it)
