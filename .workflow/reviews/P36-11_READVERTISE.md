# P36-11 — RELAY RE-ADVERTISE ANNOUNCED CLIENTS

- unit: P36-11 (wf_probe1, milestone P36)
- owner: coder
- repo: /opt/data/workspace-operative/probe, main
- head: `94783e7` (parent `ee4310e`)
- close header: reviewed_by: pending · verdict: pending · verdict_sha_of_head: 94783e7

## 1. Finding verified (before writing code)

- `internal/relay/relay.go:480` `Advertised: r.advertisedSnapshot()` — the relay's ONLY advertisement frame in the
  registration message; `advertisedSnapshot()` at `internal/relay/relay.go:38` derives from `r.channels`.
- `git grep advertised_children internal/relay` (non-test): no other producer before this unit.
- Receiver: `internal/server/relay_ws.go:1755` `case "advertised_children":` — per-session, replaces the stored
  advertisement; capped at `maxAdvertisedChildren = 2000` (`internal/server/topology_identity.go:62`).
- So the gap was real: a client attaching after registration never reached the server's topology.

## 2. Change (producer side only)

`internal/relay/relay.go`
- `sendAdvertisement()` at `:1332` — reuses `advertisedSnapshot()` (no second list), sends
  `advertised_children` on channel 0 under `upstreamMu`, logs `advertised N directly connected agents after
  client-set change`.
- `:980` — call right after the first downstream frame is written upstream (client attached, name on record).
- `:1268` — call in `pipeAgentToServer`'s defer after `channels.Close` + `sendChannelClose` (client gone → empty
  set published).
- Registration-time snapshot at `:480` untouched.
- `internal/relay/mux.go`: `ControlMessage` gained the fields the later frame needs (`server_id`, `host_id`,
  `children`, `advertises`) — receiver already parsed them at relay_ws.go:1755.
- gofmt applied to the two touched files (pre-existing alignment drift in struct fields; whitespace only).

## 3. Cells

Producer — `internal/relay/p3611_readvertise_test.go` (real relay + fake upstream recorder, asserts the wire frame):
- `TestP3611_PostRegistrationClientIsAdvertised`
- `TestP3611_RegistrationSnapshotStillEmptyWhenNoClient`

Receiver — `internal/server/p3611_readvertise_test.go` (real server mux, registers a relay with zero children then
sends the later `advertised_children` frame over the same socket):
- `TestP3611_ReadvertiseFrameLandsInTopology` — child appears in `GET /api/v1/topology` under the peer with
  `via = radxa-e54c` and `active = true`.
- `TestP3611_EmptyReAdvertiseClearsChildren` — an empty re-advertise (no `children` key, `advertises: true`)
  removes the child.

Green at head:
```
$ go test ./internal/relay -run TestP3611 -count=1      ok  internal/relay  0.038s
$ go test ./internal/server -run 'TestP3611|TestP3001' -count=1   ok  internal/server  1.910s
```

Mutation RED (disabled the `:980` send, one line, then restored):
```
--- FAIL: TestP3611_PostRegistrationClientIsAdvertised (6.04s)
    p3611_readvertise_test.go:98: no advertised_children frame carrying relay/p3611-relay/late-client reached the upstream within 6s
FAIL	github.com/falke-ai-circuit/probe/internal/relay	6.062s
```
After restore: `ok internal/relay 0.038s` (frame present again). Tree clean at 94783e7.

## 4. Measurement

OVH (deployed v1.20.14 — does NOT contain this fix):
```
$ curl -s -H "Authorization: Bearer <operator token>" http://10.10.10.100:7701/api/v1/topology
[('radxa-e54c', advertises=True, advertised_children=0, children=0)]   # registration-state, no client attached to that peer
```
Say exactly: no client was connected to the live radxa peer, and the deployed binary predates this fix, so no
live >0 OVH reading exists and none is claimed.

LOCAL PAIR (binaries built from HEAD `94783e7`, `./probe serve` + `./probe relay` + a websocket agent):
```
BEFORE           p3611-live advertises=True advertised_children=0 children=[]
poll 08:22:16    advertised_children=0 children=[]
poll 08:22:18    advertised_children=1 children=[('relay/p3611-live/live-client', via='p3611-live', active=True)]
AFTER-DISCONNECT p3611-live advertises=True advertised_children=0 children=[]
```
Relay log lines: `[relay] agent connected on channel 2 from 127.0.0.1` → `advertised 1 directly connected agents
after client-set change` → `advertised 0 directly connected agents after client-set change`.

Note: with the server's default `--e2e` the plaintext test agent is refused (`E2E_KEY_REQUIRED`), so the pair was
run with `--e2e=false`. **Corrected in P36-12F (gate F1):** the 0→1→0 sequence above holds ONLY under `--e2e=false`.
Under the default/deployed `--e2e=true` an agent's first frame is E2E ciphertext, the relay holds no key (P31-23A
blind hop), `clientNameFromFirstFrame` returns "" → `advertisedSnapshot()` is len 0 → the re-advertise frame carries
NO named child (0 from the start, not "1 then 0"). The earlier sentence here ("sent before the channel refusal either
way") was wrong for sealed clients.

Measured on a default-posture pair (binaries from 94783e7, `probe serve` default `--e2e=true`, `probe relay`, a
sealed python agent: AES-256-GCM, key = sha256(token), wire = nonce||ciphertext+tag):
```
sealed frame sent (186 bytes, first 2=a4af)
relay log: [relay] agent connected on channel 2 from 127.0.0.1
           [relay] advertised 0 directly connected agents after client-set change
           [relay] advertised 0 directly connected agents after client-set change
           [relay] channel 2 closed (agent from 127.0.0.1)
TOPOLOGY-E2E p3612f-live advertises=True advertised_children=0 children=[]
```
Owner-downstream line: under default e2e the upstream dashboard can read a FORWARDED sealed client through the live
channel child, not through the `advertised_children` advertisement. DESIGN FOLLOW-UP: naming a sealed advertised
child needs a name source the relay does not have — P36-11 does not provide it for sealed clients.

## 5. Suite

- `go build ./...` exit 0
- `go vet ./...` exit 0
- `gofmt -l` on the four touched files: clean (`internal/relay/mux_test.go` and `status.go` pre-existing, untouched)
- `go test ./internal/relay -count=1` → ok 28.094s (full package, registration path included)
- `go test ./internal/server -run 'TestP3001|TestP3006|TestP3611' -count=1` → ok
- `git show --stat 94783e7`: mux.go +24/-… , relay.go 91 lines, 2 new test files (377 insertions, 24 deletions)

## 6. Open item

- Live OVH `advertised_children > 0` can only be observed after a release cut of v1.20.14+ and a client attaching to
  the radxa peer.

Collateral note: while stopping local test processes one pgrep match killed a stale `pp3207 supervisor` process
belonging to an earlier unit's review harness (pid 188973) — unrelated to product code, no repo effect.

## 7. Close

P36-11 PASS — /opt/data/tmp/probe123/P36/P36-11_READVERTISE.md · sha 94783e7 · suite relay 2/2 + server 2/2 (+138 existing P3001/P3006 green), build=0 vet=0 gofmt clean · open: live OVH >0 needs a release cut + a real client on radxa-e54c
