VERDICT FIX-FIRST P36-11 relay re-advertise 94783e7 · relay pkg ok 28.018s · server P3611/P3001/P3006 ok 2.063s · mutation EXIT=1 · BLOCKING F1: with the default --e2e=true posture the relay cannot name a sealed client — advertisedSnapshot is 0, the re-advertise carries no child

# P36-12 — GATE of P36-11 (RELAY RE-ADVERTISE ANNOUNCED CLIENTS)

```
unit: P36-12
workflow: wf_probe1
milestone: P36
owner: reviewer=RELAY-READVERTISE-GATE
reviewed_by: reviewer
verdict: FIX-FIRST
verdict_sha_of_head: 94783e70a0e45ae66cccebe50dcac04c9bd38921
repo: /opt/data/workspace-operative/probe (main)
head: 94783e70a0e4 (P36-11), parent ee4310e; worktree clean
child artefact: /opt/data/tmp/probe123/P36/P36-11_READVERTISE.md (5672 B)
measured: 2026-12-28
```

SHAPE: `SHAPE reuse internal/relay/relay.go:advertisedSnapshot` — the re-advertise frame is built from the same `advertisedSnapshot()` the registration frame uses (relay.go:38-64, relay.go:480); no second list, no new helper; the receiver (`internal/server/relay_ws.go:1755`) is the existing one.

## 1. Diff (git show 94783e7) — verified from the hunks

4 files, +377/−24: `internal/relay/mux.go` (+24), `internal/relay/relay.go` (+91), `internal/relay/p3611_readvertise_test.go` (+124), `internal/server/p3611_readvertise_test.go` (+162). No web change.

- `internal/relay/relay.go:1332-1372` — `sendAdvertisement()` takes `children := r.advertisedSnapshot()` (same source), builds `ControlMessage{Type:"advertised_children", ServerID: cfg.RelayID, HostID: hostID, Children: children, Advertises:true}`, frames it via `MakeControlFrame(r.magic, ctrl)`, writes under `r.upstreamMu` only if `r.upstream != nil && r.upstreamOK.Load()`, logs `advertised N directly connected agents after client-set change`. No new goroutine; one write per call.
- `internal/relay/relay.go:978-980` — call in `handleDownstream` after the already-read first frame is written upstream (the first frame was read at `:932`, stored in `ch.FirstFrame` at `:960`, so the name the snapshot composes from is on record). Call is OUTSIDE the `upstreamMu` section that ends at `:979` (no lock held on entry).
- `internal/relay/relay.go:1266-1268` — call in `pipeAgentToServer`'s defer after `r.channels.Close(ch.ID)` and `r.sendChannelClose(ch)`; `sendChannelClose` takes and releases `upstreamMu` internally, `sendAdvertisement` takes it again — no nested hold.
- Registration path untouched: `relay.go:480` still `Advertised: r.advertisedSnapshot()` inside the `relay_register` frame.
- `internal/relay/mux.go:68-84` — `ControlMessage` gains `ServerID`/`HostID`/`Children`/`Advertises`, all `omitempty`; the message's own comment says every other control frame is byte-identical. `AdvertisedChild` JSON shape unchanged (`mux.go:134` `advertised_children` field for the registration frame is separate and untouched).
- Receiver: `relay_ws.go:1755-1784` reads `children` into `[]AdvertisedChild` and calls `session.setAdvertisement(adv.Children, adv.HostID)` (`topology_identity.go:612-620`), which replaces the stored list and sets `advSeen=true` even for an empty list → the empty re-advertise clears the child (as the server cell asserts). `server_id` is decoded but unused by the receiver (log names the session's relay id); `advertises` is not decoded — the receiver sets `advSeen` on frame arrival, so the sender's flag is inert. Sender's JSON keys (`type`, `server_id`, `host_id`, `children`, `advertises`) are the names the receiver reads.
- Lock/ordinal: `advertisedSnapshot()` calls `channels.All()` which takes `ChannelMap.mu.RLock` (`mux.go:293-301`); `channels.Close` takes `mu.Lock` (`mux.go:280-286`). `sendAdvertisement` takes `upstreamMu` after the snapshot and never holds both in reverse order; `sendChannelOpen`/`sendChannelClose`/frame write sites all use `upstreamMu` (16 sites). No deadlock path found; no unbounded goroutine per client.

## 2. Suite and mutation — my runs

```
go version go1.23.12 linux/amd64
go test ./internal/relay -count=1                         ok github.com/falke-ai-circuit/probe/internal/relay 28.018s
go test ./internal/server -run 'TestP3611|TestP3001|TestP3006' -count=1
                                                           ok github.com/falke-ai-circuit/probe/internal/server 2.063s
go build ./... && go vet ./...                             BUILD_VET_OK
gofmt -l <4 touched files> | wc -l                         0
```
Mutation (worktree `/opt/data/tmp/probe123/wt-p36-12` at 94783e7; removed the `:980` `sendAdvertisement()` call, one line; restored afterwards; tree clean):
```
--- FAIL: TestP3611_PostRegistrationClientIsAdvertised (6.04s)
    p3611_readvertise_test.go:98: no advertised_children frame carrying relay/p3611-relay/late-client reached the upstream within 6s
FAIL github.com/falke-ai-circuit/probe/internal/relay 6.052s
MUT_EXIT=1
```
Producer cell 2/2 and receiver cell 2/2 pass at head. Red under the disabled send as quoted. Regression: the full `internal/relay` package (registration/p3006/p3122 included) is ok in 28.018 s; P3001/P3006/P3611 ok.

## 3. The `--e2e=false` caveat — BLOCKING finding F1

The child ran the local pair with `--e2e=false` because the plaintext test agent is refused under the server default. The child's §4 note says "the relay's advertisement is sent before the channel refusal either way (log above), the refusal only closes the channel, which then re-advertices 0." That is NOT what happens for a *sealed* client — the case the default posture produces.

Facts read from disk:
- Server default: `cmd/probe/serve.go:26` `--e2e` default true ("P19-01: default ON"). Agent default: `cmd/probe/connect.go:81` `--e2e` default true. The deployed OVH server ran with `--e2e=true` (`.workflow/reviews/P33-01R_REVIEW.md:56`, container argv).
- With e2e active, an agent's `agent_info` goes out via `writeMessage` → `e2eMgr.Encrypt(plaintext)` (`internal/agent/agent.go:469-481`) → the first frame the relay reads is ciphertext, not a JSON envelope. `writeRegistration` (`internal/agent/agent_sec.go:770-786`) does not bypass this without a live L3 record.
- `advertisedSnapshot()` (`relay.go:38-64`) names a channel ONLY via `clientNameFromFirstFrame(ch.FirstFrame)` (`relay.go:51`), which json.Unmarshals the first frame as a plaintext `protocol.Envelope` and reads `Result.name` (`relay.go:85-101`). A sealed first frame yields `""` → the channel is skipped (`relay.go:52-56`). `ch.FirstFrame` is the raw first message stored at `relay.go:960`; the relay holds no e2e key (no `crypto`/e2e use in `internal/relay` non-test; the hop is blind, P31-23A).
- Consequence: under `--e2e=true`, `sendAdvertisement()` fires on every client-set change but publishes `children: []` — it cannot name the client. The advertisement is 0 from the start, not "1 then 0". The plaintext `--e2e=false` posture that produced the 0→1→0 measurement is precisely the posture the default server refuses with `E2E_KEY_REQUIRED` (as the child itself saw).

E1 probe (my scratch test, `/opt/data/tmp/probe123/wt-p36-12/internal/relay/zprobe_e2e_test.go`, NOT committed; a relay + fake upstream recorder + a first frame encrypted with `crypto.NewManager(token, true)`, the exact bytes a default agent writes):
```
[relay] agent connected on channel 2 from 127.0.0.1
[relay] advertised 0 directly connected agents after client-set change
    advertisedSnapshot() with a sealed client connected: len=0 []
    advertised_children control frames seen upstream: 1 (carrying any child: 0)
--- PASS: TestZProbe_E2ESealedClientIsNotAdvertised (0.73s)
```

Why it blocks:
- Item 3 asks whether the `--e2e=false` caveat hides a path where the advertisement never reaches upstream in default e2e mode. It does: with the default/deployed `--e2e=true`, no named child is ever put in `advertised_children`; the unit's 0→1 promotion is unreachable for a real (sealed) client.
- The class this advertised list exists for — clients the peer keeps local and never forwards on a channel (relay_ws.go:1755-1760, P30-01) — stays invisible upstream in the default posture. (A sealed client that IS forwarded can still appear in /api/v1/topology as a live channel child once the server opens the sealed frame at the endpoint — relay_ws.go ~1140-1145 "opened at this ENDPOINT ... fleet key as the v0 floor" — so the dashboard card may read it through the channel path, not through this advertisement. The advertisement this unit changes carries nothing for it.)
- The child artefact's note describes the default-e2e behaviour incorrectly ("sent before the refusal either way … re-advertices 0"), which is an unverified claim sitting in the record.

## 4. Owner's words — downstream statement (per brief)

Item 4 says: with a client connected to the peer AFTER registration, the upstream server's /api/v1/topology advertises that child (so the Dashboard card reads it). Verified in this gate: TRUE for a plaintext-visible client (the child's local-pair 0→1→0, and the receiver cell). NOT true for a sealed client under the deployed default `--e2e=true` via advertised_children (F1); a forwarded sealed client can still be read through the live channel child. Live OVH `advertised_children > 0` is NOT required here: the deployed binary is v1.20.14, which predates this fix, and no client is attached to the radxa peer (live topology read: radxa-e54c `advertises: true`, `advertised_children: 0`); a release cut + a real client on radxa-e54c are owed.

## Notes (non-blocking)

- N1 — an advertisement is written in `handleDownstream` before the server admits the channel, and the server renders an advertised child `Active: true` (`topology_identity.go:749`). In the plaintext-refused case the child therefore appears briefly in /api/v1/topology and is then cleared by the channel-close re-advertise; a short-lived "active" row for a refused client. Not new to this unit's logic (the shape is the existing advertised-child render) but the new trigger makes it reachable on every post-registration attach.
- N2 — `Advertises` is set by the sender and decoded by nobody on the receiver (`relay_ws.go:1765-1770` struct has no `advertises`), so `advSeen` comes from frame arrival alone; the registration frame's `advertised_children: []` and the re-advertise agree on this. Harmless today, but the flag is a claim the wire carries and the receiver ignores.
- N3 — gofmt-only alignment churn in `mux.go`/`relay.go` is whitespace; the diff is +377/−24 per `git show --stat`.
- N4 — `control` frames other than `advertised_children` remain byte-identical (all new fields `omitempty`; `Children` omitted when empty, which decodes as nil → len 0 at the receiver).

## Minimal fix list (blocking F1)

1. Correct the P36-11 artefact §4 note: with the default `--e2e=true`, a sealed client's first frame carries no plaintext name, `clientNameFromFirstFrame` returns "", and the re-advertise frame carries zero children (not "1 then 0"). State that the 0→1→0 measurement holds only under `--e2e=false`.
2. Add a cell pinning the sealed-first-frame behaviour — a first frame encrypted with the e2e manager yields `advertisedSnapshot()` len 0 and an advertisement frame with no named child — so the limit is owned; and re-state owner's downstream: under default e2e the dashboard can read a *forwarded* sealed client through the live channel child, not through the advertisement.
3. If the advertised list must cover sealed clients (local-kept clients), that needs a name source the relay does not have in default e2e; specify it as a design follow-up rather than claiming P36-11 provides it (relay holds no key, P31-23A blind hop).

No change to the working plaintext path is requested; the re-advertise logic itself is sound (same snapshot source, existing receiver shape, registration untouched, mutation red).

## VERDICT

**FIX-FIRST** — the re-advertise logic is correct for plaintext-visible clients and every mechanical claim checks out (diff hunks, lock/ordinal, receiver shape, registration intact, cells 4/4, mutations red, relay package 28.018 s ok, server subset 2.063 s ok, build/vet 0, gofmt 0, no web change). Blocking F1: the local-pair measurement ran with `--e2e=false`, and with the default/deployed `--e2e=true` the relay's snapshot cannot name a sealed client, so the new trigger publishes zero children (E1 probe: `len=0`, `advertised_children` frame with no child) — the advertised list stays 0 and the class it exists for (local-kept clients) stays invisible; the child's note claiming the advertisement is sent "either way" is wrong for sealed clients. Fix list above; live OVH `advertised_children > 0` is not required here (deployed v1.20.14 predates the fix, no client on radxa-e54c; release cut + real client owed).

P36-12 FIX-FIRST — /opt/data/tmp/probe123/P36/P36-12_REVIEW.md · sha 94783e7 · suite relay pkg ok 28.018s; server P3611/P3001/P3006 ok 2.063s; mutation EXIT=1; build/vet 0; gofmt 0 · open: F1 — under default --e2e=true a sealed client is unnamed by the relay, advertisedSnapshot=0, re-advertise carries no child (0→1 only with --e2e=false; child note says "either way" — wrong)
