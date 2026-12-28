# P36-12F — FIX the P36-12 gate F1 (sealed-client evidence + cell)

- unit: P36-12F (wf_probe1, milestone P36)
- owner: coder
- repo: /opt/data/workspace-operative/probe, main
- parent head: `9843560` (P36-12 gate, FIX-FIRST), product code `94783e7` (P36-11) unchanged
- commit: `02223bb` (test cell), record copies in the follow-up commit
- close header: reviewed_by: pending · verdict: pending · verdict_sha_of_head: 9843560

## 1. Corrected §4 of P36-11_READVERTISE.md

The `--e2e=false` note is replaced by the measured default-posture result (no product code change). Text now in
P36-11 §4:

```
**Corrected in P36-12F (gate F1):** the 0→1→0 sequence above holds ONLY under `--e2e=false`. Under the
default/deployed `--e2e=true` an agent's first frame is E2E ciphertext, the relay holds no key (P31-23A blind hop),
`clientNameFromFirstFrame` returns "" → `advertisedSnapshot()` is len 0 → the re-advertise frame carries NO named
child (0 from the start, not "1 then 0").
```

Measured probe (binaries built from `94783e7`; `probe serve` with default `--e2e=true`, `probe relay`, a sealed
python agent: AES-256-GCM, key = sha256(token), wire = nonce||ciphertext+tag):
```
sealed frame sent (186 bytes, first 2=a4af)
[relay] agent connected on channel 2 from 127.0.0.1
[relay] advertised 0 directly connected agents after client-set change
[relay] advertised 0 directly connected agents after client-set change
[relay] channel 2 closed (agent from 127.0.0.1)
TOPOLOGY-E2E p3612f-live advertises=True advertised_children=0 children=[]
```
The old sentence "the advertisement is sent before the channel refusal either way" was wrong for sealed clients and
is removed.

## 2. Permanent cell — internal/relay/p3612f_sealed_advertise_test.go

`TestP3612F_SealedFirstFrameIsNotNamedInAdvertisement` (next to the P36-11 cells): starts the real relay against
the p3122 upstream recorder, dials a client whose first frame is sealed with `crypto.NewManager(token, true)`
(the exact bytes a default agent writes — asserted non-JSON), then pins:
- a channel IS allocated (the relay admits and forwards the sealed client; `channels.Count() == 1`)
- `clientNameFromFirstFrame(ch.FirstFrame) == ""` (the relay holds no e2e key)
- `advertisedSnapshot()` is len 0
- the `advertised_children` frame that leaves the relay carries NO named child (`children` empty, `advertises: true`)

Runs green at head:
```
$ go test ./internal/relay -run 'TestP3612F|TestP3611' -count=1 -v
--- PASS: TestP3611_PostRegistrationClientIsAdvertised (0.05s)
--- PASS: TestP3611_RegistrationSnapshotStillEmptyWhenNoClient (0.00s)
--- PASS: TestP3612F_SealedFirstFrameIsNotNamedInAdvertisement (0.03s)
ok  github.com/falke-ai-circuit/probe/internal/relay  0.095s
```

What it catches: any change to the name-derivation contract that would either (a) start naming a sealed channel
from ciphertext (inventing an id/name the relay cannot know), or (b) drop the skip-what-you-cannot-name rule and put
placeholder children into the advertisement. It also pins that P36-11's send still fires for a sealed client.

## 3. Owner-downstream line (honest, default posture)

Under default `--e2e=true` the upstream dashboard can read a FORWARDED sealed client through the live channel child
(the server opens sealed frames at the endpoint); it cannot read that client through the `advertised_children`
advertisement, which carries no named child for a sealed client.

## 4. Design follow-up (not claimed by P36-11)

Sealed advertised-list naming: the relay is a blind hop (P31-23A) and holds no key, so it has no name source for a
sealed client's first frame. Giving `advertised_children` named sealed children needs a name source the relay does
not currently have (e.g. an authenticated name declaration the relay can read). `sendAdvertisement()` unchanged.

## 5. Suite

- `go build ./...` exit 0
- `go vet ./...` exit 0
- `gofmt -l internal/relay/p3612f_sealed_advertise_test.go` → 0
- product diff vs `94783e7`: none — `git diff 94783e7..02223bb -- internal cmd web` = new test file only
  (plus record copies under `.workflow/reviews/` in the following record commit)

## 6. Close

P36-12F PASS — /opt/data/tmp/probe123/P36/P36-12F_FIX.md · sha 02223bb · suite relay TestP3612F+TestP3611 3/3 green, build=0 vet=0 gofmt 0 · open: sealed clients need a name source the blind-hop relay does not have (design follow-up)
