# P32-01 — Multi-server client fallback: MEASURED FINDINGS + LANDING SITES

owner: analyst
title: Enumerate every consumer of the client server target and of the pin; measure reconnect on transport drop vs policy refusal; measure configB64 path resolution and servers[] survival.
repo: /opt/data/workspace-operative/probe
branch: main
commit: f2d9cf925b0de3e29648a1233f0bfcb84eb79309 ("P31-178: place relayed children on their parent's ray in topology layout", 2026-12-16T16:16:06Z)
measured_at: 2026-12-23 (UTC), binaries built from that commit
head_at_fix: a8b88a7990ae167a02abb3b03def68d2a015b784 (main) — F1 rows re-measured from disk at this head
amended_by: P32-01F (F1 fix-first from P32-01R_REVIEW.md § V5)
reviewed_by: pending-P32-01G
verdict: NEEDS-REVIEW

---

## A. Consumer list — the client server target

| # | site | role |
|---|------|------|
| A1 | cmd/probe/connect.go:31 | `ConfigFile.Server` `json:"server"` — `probe connect` schema |
| A2 | cmd/probe/connect.go:137 | validation: `Server == "" && Listen == ""` → exit 1 |
| A3 | cmd/probe/connect.go:192 | `agent.Config{URL: fcfg.Server}` assignment |
| A4 | cmd/probe/connect.go:234-236 | `/ws` suffix normalisation |
| A5 | cmd/probe/connect.go:106,112 | `agent.ResolveConfigPath` → `*configPath` |
| A6 | cmd/probe/main.go:67 | dispatch into `runConnect` (entrypoint wiring) |
| A7 | cmd/probe-client/main.go:138 | `ConfigFile.Server` `json:"server"` — `probe-client` schema |
| A8 | cmd/probe-client/main.go:361 | validation (same rule, second copy) |
| A9 | cmd/probe-client/main.go:417 | `agent.Config{URL: fcfg.Server}` assignment |
| A10 | cmd/probe-client/main.go:449-451 | `/ws` suffix normalisation |
| A11 | cmd/probe-client/main.go:329,433 | `ResolveConfigPath` → `ConfigPath` |
| A12 | internal/agent/agent.go:148 | `Config.URL` — the ONLY runtime target the agent holds |
| A13 | internal/agent/agent.go:541 | startup log naming the target |
| A14 | internal/agent/agent.go:543 | `protocol.Dial(a.cfg.URL, …)` — the single dial site |
| A15 | internal/agent/agent.go:2126 | `handleReconfigure` overwrites `a.cfg.URL` (server-pushed `server_url`) |
| A16 | internal/agent/agent.go:2101-2113 | reconfigure writes `cfgMap["server"]` back into the config file |
| A17 | internal/agent/config_path.go:58-120 | `ResolveConfigPath` — resolves the config FILE, not the target (order: explicit → probe-client.json → <exe>.json → only .json → embedded) |
| A18 | internal/server/builder.go:382 | `generateConfigB64` emits `"server": build.ServerURL` (and only this target field) |
| A19 | internal/server/builder.go:475 | `validate` requires `build.ServerURL` non-empty |
| A20 | internal/server/build_matrix.go:314-317 | `-ldflags "-X main.configB64=<b64>"` — the embedding site |
| A21 | cmd/probe/config.go:54 | `ClientConfig.Server` `json:"server"` — unified/structured schema (`"client":{…}`); NOT consumed by `probe connect` / `probe-client` (measured: clientD, exit 1, § D2) but IS consumed by `probe supervisor --config` (measured: connect mode started, dials ws://127.0.0.1:7799, § E1) |
| A22 | cmd/probe/config.go:242-243 | `/ws` normalisation for ClientConfig.Server |
| A23 | tests — 16 `URL:` literals across internal/agent/*_test.go (agent_p1904_test.go, p2803_backoff_test.go, p3110a_agent_sec_test.go, p2313_inbound_decrypt_test.go, p2207_tunnel_fireforget_test.go, p19r1_falsify_probe_test.go, and 10 more) | construct `agent.Config.URL` — each is a simulated client target |
| A24 | internal/relay/relay.go:370,378 + internal/relay/candidates.go:52 | relay upstream candidate walk — the existing multi-target pattern (field 3); separate config (`upstream`), not the client target |
| A25 | cmd/probe/main.go:141,148 | supervisor auto-start wrapper: `Server string json:"server"` struct tag at :141; `Server: uc.Client.Server` at :148 — the client target is copied into the connect-mode factory payload (wrapper struct = fields :141-146: server, token, name, mode, permissions, config_path) |
| A26 | cmd/probe/main.go:284,291 | second supervisor wrapper (`runSupervisorWithAutoStart`): tag at :284, `Server: uc.Client.Server` at :291 (same 6-field payload shape) |
| A27 | cmd/probe/main.go:383 | `Server string json:"server"` — the supervisor connect factory's own schema (4th schema copy; factory `RegisterFactory("connect", …)` opens at :381, fields :383-389) |
| A28 | cmd/probe/main.go:408-411 | `/ws` normalisation in the factory: `url := c.Server` at :408, `!strings.Contains(url, "/ws")` at :409, trim+suffix at :410-411 |
| A29 | cmd/probe/main.go:415 | `URL: url` — the factory's `agent.Config` target assignment (`agent.Config` built at :412-423) |
| A30 | cmd/probe/main.go:422 (comment :420-421) | E2E default in the factory: `E2EEnabled: resolveE2EEnabled(true, c.E2EEnabled)` — E2E ON unless the payload carries `e2e_enabled`. Measured: NEITHER wrapper struct (:141-146, :284-289) has an `e2e_enabled` field, so the two supervisor wrappers can never pass one through — the factory always sees nil and takes the default |
| A31 | cmd/probe/config.go:280 | `uc.Relay.Upstream = RelayUpstreams{uc.Client.Server}` — the client target also seeds the relay upstream list (gate at :279: `len(uc.Relay.Upstream) == 0 && uc.Client != nil`) |
| A32 | cmd/probe/config.go:295 | `AutoDetect`: `startConnect := uc.Client != nil && uc.Client.Server != ""` — presence gate that decides whether connect mode starts at all |
| A33 | cmd/probe/config.go:343 | `UnifiedConfig.ToAgentConfig` → `URL: c.Server` (`agent.Config` built at :340-…) |

Count corrections (measured at a8b88a7):
- `/ws` normalisation of the client target is **4 config sites**: cmd/probe/connect.go:234-236, cmd/probe-client/main.go:449-451, cmd/probe/config.go:242-243, cmd/probe/main.go:409-411. `grep -rn 'Contains(.*"/ws")' --include=*.go cmd internal | grep -v _test` → 5 hits; the 5th (internal/agent/agent.go:2064) is `handleReconfigure` normalising a server-pushed URL, not a config schema.
- `json:"server"` non-test struct tags are **6**: cmd/probe/connect.go:31, cmd/probe-client/main.go:138, cmd/probe/config.go:54, cmd/probe/main.go:141, cmd/probe/main.go:284, cmd/probe/main.go:383 (`grep -rn 'json:"server"' --include=*.go cmd internal | grep -v _test` → exactly these 6 lines, verified at head).
- The supervisor path would drop a `servers[]` TWICE before the factory: wrappers (main.go:140-154, 283-297) marshal a fixed 6-field struct, then the factory (main.go:382-390) unmarshals into its own fixed struct. Same silent-drop shape as § D2.

All F1 line numbers were re-read from disk at head a8b88a7 and matched the reviewer's list; the one delta: the reviewer wrote "main.go:421-422" for the E2E default — measured, the comment is :420-421 and the code expression is on :422.

No consumer of a `servers` array exists anywhere in the client tree: `grep -rn '"servers"' --include=*.go cmd internal` returns only internal/server (the server registry `servers.go:246`) and tests.

## B. Consumer list — the pin

| # | site | role |
|---|------|------|
| B1 | cmd/probe/connect.go:55 | `ConfigFile.AgentSecServerPin` `json:"agent_sec_server_pin"` — `probe connect` schema |
| B2 | cmd/probe/connect.go:222 | trimmed into `agent.Config.AgentSecServerPin` |
| B3 | cmd/probe-client/main.go:167 | `ConfigFile.AgentSecServerPin` — `probe-client` schema (second copy) |
| B4 | cmd/probe-client/main.go:444 | trimmed into `agent.Config.AgentSecServerPin` |
| B5 | cmd/probe-client/main.go:125 | `--agent-sec` help text names the pin as required material for a sealed offer |
| B6 | internal/agent/agent.go:250 | `Config.AgentSecServerPin string` — the only runtime pin the agent holds |
| B7 | internal/agent/agent_sec.go:278-295 | `serverPin()` — decodes hex or base64, requires exactly 32 bytes, refuses empty with a named error text |
| B8 | internal/agent/agent_sec.go:309 | `offerSealedHandshake` calls `serverPin()`; a decode failure becomes `SealedRefusal{Code: PEER_SEC_REQUIRED}` (agent_sec.go:310-312) |
| B9 | internal/agent/agent_sec.go:487-494 | the verification: `session.Verify(pin, t, sigS)` and a presented-key comparison against the same pin — the pin IS the trust anchor for the sealed session |
| B10 | tests — internal/server/p3113_enroll_k2_test.go:114,124,146; p3138_k2_failclosed_test.go:326,330; p3110a_agent_half_test.go:81,164; p3162_sealed_registration_test.go:169; p3151_relay_decrypt_test.go:362; p3164_relayed_handshake_transport_test.go:310 | test consumers that build `agent.Config{AgentSecServerPin: …}` |
| B11 | (absent) internal/server/builder.go:380-407 | `generateConfigB64` emits NO `agent_sec*` keys at all — a built/embedded agent cannot carry a pin; `grep -n "AgentSec\|agent_sec" internal/server/builder.go` = 0 hits |
| B12 | (absent) — | `grep -rn "agent_sec_server_pin" --include=*.go . | grep -v vendor` = 4 hits only: main.go:125, main.go:167, connect.go:55, agent_sec.go:281. No enrolment/builder writer exists. |
| B13 | (absent) cmd/probe/config.go:53-74 | `ClientConfig` has NO `agent_sec` field at all: `grep -n "AgentSec\|agent_sec" cmd/probe/config.go` → 0 hits. So no pin can ride the unified-config / supervisor path today — even though `probe supervisor` is the entrypoint that consumes `client:{server}` (A21/A32), there is no field for `agent_sec` or `agent_sec_server_pin` in that schema, and the supervisor wrappers/factory structs (main.go:140-146, 283-289, 382-390) have no field for them either. |

---

## C. MEASURED — current reconnect behaviour (live loopback, probe-server v1.20.13, no prod hosts)

Binary identity (sha256, first 16 hex): probe-client 7e5f86a48b22bfb7; probe-server b0052d0f61c1228e; pc-embed d8451871f7438456; pc-embed2 916f535984fdb9d8.
Binaries built from commit f2d9cf9 with go1.26.5 (`GOROOT=/opt/data/sdk/go1.26.5`, `GOFLAGS=-mod=vendor`), exit 0.

### C1. Transport drop → reconnect (measured)
Server: `probe-server --addr 127.0.0.1:7799 --token testtok --e2e=false --registry … --operator-db … --files-dir …` (PID 3035088).
Client: `probe-client --config clientA.json` (PID 3035208), config: single `server` ws://127.0.0.1:7799, backoffMin 1s, backoffMax 8s, maxRetries 0, e2e_enabled false.
Action: `kill -9 3035088` at 14:48:11.034.

log lines (clientA.log:8-15):
```
14:48:11 read error: websocket: close 1006 (abnormal closure): unexpected EOF
14:48:11 Disconnected, reconnecting...
14:48:11 Connection failed (attempt 1): dial tcp 127.0.0.1:7799: connect: connection refused, retrying in 1.381509386s
14:48:12 Connection failed (attempt 2): … retrying in 2.023523104s
14:48:14 Connection failed (attempt 3): … retrying in 5.918603314s
14:48:20 Connection failed (attempt 4): … retrying in 11.805875633s
14:48:32 Connection failed (attempt 5): … retrying in 11.459430003s
14:48:43 Connected.
```
Measured: (a) the FIRST redial after the drop is immediate — attempt 1 is logged in the same second as the 1006 (no delay between "Disconnected, reconnecting..." and the dial; agent.go:656-662 loops straight back into Dial); (b) the backoff applies only AFTER a failed dial (agent.go:563-576); (c) backoff is exponential with jitter: 1.38 → 2.02 → 5.92 → 11.81 → 11.46 s (cap 8s + jitter, computeBackoff agent.go:675); (d) after the server was restarted (14:48:39) the client reconnected at 14:48:43 (next backoff edge) and re-registered — server srv2.log: "agent connected: p32-agent"; (e) the target never changed: all retries dialled the same single URL, there is no candidate list.

### C2. Policy refusal (401 at dial) → measured, distinct path, no failover
Client B: same server, token "WRONGTOKEN" (`./probe-client --config clientB.json`), EXIT=1.
```
14:49:17 P19-04: auth refused (401); consecutive refusal 1/5   → retry in 1.248060677s
14:49:18 refusal 2/5 → 2.21311003s
14:49:21 refusal 3/5 → 4.815766414s
14:49:25 refusal 4/5 → 8.279530727s
14:49:34 refusal 5/5 → Connection error: P19-04: authentication refused 5 consecutive times (401) — token is dead and no rotated token exists at .probe-token; refusing to loop silently (agent exits)
```
Measured: a refusal is NOT treated as a transport fault — it consumes an auth-refusal budget (authRefusalMaxAttempts = 5, agent.go:41) and the process exits 1 instead of looping forever (agent.go:544-562). It also does not fail over to another target (there is none to fail over to).

### C3. Frame-level policy refusal (terminal, e2e posture) → measured via the repo's own test
`go test ./internal/agent -run 'P2803|P1904' -count=1 -v` → PASS, ok 3.025s, exit 0.
Measured output: `[policy] terminal refusal: E2E_KEY_REQUIRED …` then `retrying in 30s (terminal policy refusal — redialing cannot change the answer; fix this client's posture)`, `dials in 1.5s: 1 (0.7 dials/s)` (p2803_backoff_test.go:86,102).
This path is latched at agent.go:1011-1019 (`policyRefused` / `policyRefusalTerminal`) and consumed at agent.go:632-648 with the floor `terminalRefusalBackoffFloor = 30 * time.Second` (agent.go:671).

### C4. Distinction summary (measured, not read)
- Transport failure → retry forever (maxRetries 0), backoff with jitter, immediate first redial.
- Policy refusal → bounded (5× then exit 1) for 401; 30s floor, never a zero-delay loop, for the frame-level terminal refusal.
- Neither path has any notion of an alternative server: `Config.URL` (agent.go:148) is a single string, read only at agent.go:543 and rewritten only by reconfigure (agent.go:2126).

---

## D. MEASURED — configB64 embedding: path resolution + servers[] survival

### D1. Path resolution with an embedded config (measured)
Built `pc-embed` with `-X main.configB64=<b64>` where the embed carries: `server ws://127.0.0.1:7798` (dead), `servers:[{url ws://127.0.0.1:7799, pin …}]`, name p32-embed, token testtok.
Beside the binary: `pc-embed.json` with `server ws://127.0.0.1:7799` (live server running).
Run: `./pc-embed` (timeout 14s), EXIT=124.
```
14:50:03.808 main.go:335: config: /opt/…/pc-embed.json (<executable basename>.json beside the executable)
14:50:03 Connecting to ws://127.0.0.1:7798/ws as 'p32-embed'
14:50:03..14:50:17 Connection failed (attempt 1..5): dial tcp 127.0.0.1:7798: connect: connection refused
```
Measured: (a) `ResolveConfigPath` (config_path.go:58) resolved and LOGGED the sibling FILE — rules 2-4 are tried before the embedded branch (config_path.go:86-103); (b) the runtime settings came from the EMBED anyway, because the entrypoints short-circuit on `configB64 != ""` (cmd/probe-client/main.go:339, cmd/probe/connect.go:117) — so the config path reported at startup, `agent.Config.ConfigPath`, and the path the updater hands a canary (config_path.go:158-174) can name a file the process is not actually running; (c) the 7799 entry in `servers[]` was never dialled across 5 attempts (14:50:03→14:50:17).

### D2. Does a servers[] survive embedding? (measured — no)
- Embed with BOTH `server` and `servers[]` (pc-embed, D1): the client dialled only the embedded `server` (7798); `servers[]` was ignored with no error and no log line. EXIT=124 on timeout.
- Embed with ONLY `servers[]` (pc-embed2, sha 916f5359…): `./pc-embed2` → `Error: config file must contain a 'server' or 'listen' field.` EXIT=1.
- File config with ONLY `servers[]` (clientC.json): `./probe-client --config ./clientC.json` → same error, EXIT=1.
- File config with the structured `{"client":{"server":…}}` form (clientD.json): rejected with the same error, EXIT=1 (cmd/probe/config.go:53's `ClientConfig.Server` is not read by the `probe-client` entrypoint). This refusal is entrypoint-specific: `probe supervisor --config` does consume that schema — measured in § E1 (connect mode started, dials ws://127.0.0.1:7799).
So: `servers[]` does not survive embedding because no schema anywhere has the field; JSON decoding is non-strict, so the field is silently discarded where a `server` exists, and the process exits 1 where one does not.

---

## E1. MEASURED — the unified-config / supervisor path consumes `client:{server}` (F1)

Added by P32-01F; re-measured at head a8b88a7 with a build of `./cmd/probe` (`go build -o …/p32f/probe-bin ./cmd/probe`, exit 0; sha256 probe-bin `354015a235f3493f…`, probe-server `98a2d31bacbf468a…`, binaries in /opt/data/profiles/analyst/cache/scratch/p32f/).
Config: `{"name":"p32f-struct","client":{"server":"ws://127.0.0.1:7799","token":"testtok","name":"p32f-struct"}}` (clientD2.json).
Server: `probe-server --addr 127.0.0.1:7799 --token testtok --e2e=false …` (PID 3083479); `grep -c "agent connected" srv.log` → 0.
Run: `timeout 8 ./probe-bin supervisor --config clientD2.json` → EXIT=124.
```
sup.log:2:  ✓ connect mode started → ws://127.0.0.1:7799/ws as 'p32f-struct'
sup.log:13: 17:40:00 Connecting to ws://127.0.0.1:7799/ws (mode: outbound)
sup.log:14: 17:40:00 Connected.
sup.log:15: 17:40:00 read error: websocket: close 1006 (abnormal closure): unexpected EOF
```
Measured: the structured `client:{server}` schema — refused by `probe-client` (D2) — IS consumed by `probe supervisor`, which started connect mode and dialled 7799. This is the consumer path A1-A24 omitted; rows A25-A33 and B13 record its landing sites.

## OPEN ITEM (unproven — for P32-02, not a finding)

Supervisor connect path enters a 1006 reconnect storm. Reviewer measured `grep -c "Connected."` → 13627 in 8 s against a server run `--e2e=false`, config with no `e2e_enabled` (factory defaults E2E ON at cmd/probe/main.go:422). Analyst reproduced at a8b88a7 with its own build: `timeout 8 ./probe-bin supervisor --config clientD2.json` → `grep -c "Connected\." sup.log` = 14681 in 8 s, each `Connected.` followed in the same second by `read error: websocket: close 1006 … unexpected EOF` → `Disconnected, reconnecting...` with no delay between (agent.go:649-662 path, zero wait before redial). Server log carries no "agent connected" line; instead repeated `[server] expected relay registration on channel 0, got channel <nonzero>`.
CAUSE NOT VERIFIED: three candidate explanations remain open (E2E posture mismatch default-ON vs `--e2e=false`; the supervisor connect factory's registration frame not being the agent_info the server expects; the zero-delay redial loop KI-1). The P32-02 design leg must measure the cause; until then this is an observation, not a finding, and it must not be cited as a root cause.

---

## Five-field deliverable

### 1. pinned_version
Tree measured at internal/version.Semver = `1.20.13` → Display `v1.20.13` (internal/version/version.go:21,30,33); binary banner printed `PROBE Client v1.20.13` and server `Starting PROBE server v1.20.13`; both built from commit f2d9cf925b0de3e29648a1233f0bfcb84eb79309 (main, 2026-12-16T16:16:06Z). Read AT that version:
- cmd/probe/connect.go (whole file, 376 lines)
- cmd/probe-client/main.go:53-460 (config, resolution, agent.Config build)
- cmd/probe/config.go:20-99, 390-440 (structured schema, RelayUpstreams)
- internal/agent/agent.go:148, 230-360, 500-680, 720-850, 960-1030, 2040-2160
- internal/agent/agent_sec.go:230-410, 646-778
- internal/agent/config_path.go (whole file, 175 lines)
- internal/agent/agent.go:2153-2160 (isUnauthorizedDialErr)
- internal/relay/candidates.go (whole file, 217 lines), internal/relay/relay.go:360-511, 530-545, 769-807
- internal/server/builder.go:378-490, internal/server/build_matrix.go:302-360
- internal/protocol/websocket.go:86-122

### 2. known_issues (in the current reconnect path, with file:line)
- **KI-1 — zero-delay first redial after a transport drop.** agent.go:656-662: after `handleConnection` returns the loop re-enters `Dial` without any wait. Measured: 1006 at 14:48:11 and attempt 1 logged at 14:48:11 (clientA.log:8-10). A peer that accepts the upgrade and immediately drops therefore has no backoff at all until the first FAILED dial; the only bound is dial latency. (`backoffAttempt` was reset to 0 at agent.go:620 on connect.)
- **KI-2 — no candidate list is possible on the current Config.** agent.go:148 holds one `URL`; the only dial is agent.go:543; the reconnect loop never varies the target. The "disconnected → reconnect" branch (agent.go:649-662) and the "dial failed" branch (agent.go:563-577) both re-dial the same string. A `servers[]` needs the dial site and the loop rewritten, not wrapped.
- **KI-3 — refusal classification exists but is not attached to a target.** 401 uses `isUnauthorizedDialErr` (agent.go:2156) with its own counter (agent.go:544-562); frame-level refusals latch at agent.go:1011-1019 and are consumed at agent.go:632-648. Neither is (or can be) scoped per-server: with one URL, "refused" and "unreachable" both mean "retry this same URL". A servers[] must key any refusal state by index, or a refusal on candidate 1 will reset the walk — see the relay's rule at relay.go:389-396.
- **KI-4 — usage text advertises a `relays` failover array the schema does not have.** cmd/probe/connect.go:331 documents `relays array Relay endpoints for failover: [{"url":…,"token":…}]`, but `ConfigFile` (connect.go:30-57) has no `relays` field and no struct does — a documented failover that parses to nothing (non-strict `json.Unmarshal`, connect.go:122-134).
- **KI-5 — embedded config vs resolved config path disagree.** main.go:339 / connect.go:117 consume the embed regardless of what `ResolveConfigPath` returned, while the log (main.go:335) and `Config.ConfigPath` (a canary handoff input, config_path.go:158-174) name the sibling file. Measured in D1. If `servers[]` is ever embedded, the path a canary receives and the list the parent actually ran will be from different sources.
- **KI-6 — `handleReconfigure` rewrites the single `server` key only.** agent.go:2101-2113 sets `cfgMap["server"]` / `clientMap["server"]`, preserving other keys (map-based rewrite), then agent.go:2126 sets `a.cfg.URL`. A future `servers[]` in the same file would survive the rewrite untouched while the single `server` is overwritten — two sources of truth for the target with no precedence rule.
- **KI-7 — the pin is single-target by construction.** agent_sec.go:278-295 decodes ONE `cfg.AgentSecServerPin`; there is no per-server pin field, and the builder (builder.go:380-407) never emits `agent_sec*` at all, so an embedded agent cannot carry a pin (B11). Per-server `{url,pin}` cannot be expressed today.
- **KI-8 — `json.Unmarshal` is non-strict everywhere in the config load.** connect.go:122,132; main.go:345,356. Unknown keys (e.g. `servers`) are dropped silently — measured D2, no warning at any log level.

### 3. comparable_impl (existing ordering/failover pattern to reuse)
The relay's upstream candidate walk — the closest thing in this repo to servers[]:
- `resolveCandidates` internal/relay/candidates.go:52-68 — normalises both config forms into one ordered list (array wins; legacy single string = one-element list; blank + exact-duplicate dropped; order preserved). Same "single config keeps working unchanged" shape as P32.
- `connectUpstream` internal/relay/relay.go:366-409 — walks from the top; each failure records `recordCandidateFailure(i, err)` (candidates.go:136-146) and continues; the walk is re-entered from the TOP after a drop (comment relay.go:366-369).
- **The policy/transport split to copy verbatim:** relay.go:387-396 — if `adoptUpstream` returns `*ForwardRefusal`, `handleRefusal(ref)` and RETURN, ending the walk (never next candidate); only transport errors `continue` to the next candidate. relay.go:780-787 repeats the rule in the watcher: `if ref := r.refusalSnapshot(); ref != nil && !ref.Retryable() { continue }`.
- `markCandidateUp` (candidates.go:151-167) + `recordCandidateLinkLoss` (candidates.go:172-184) + `candidatesSnapshot` (candidates.go:188-208) — per-candidate `state`/`attempts`/`last_error` surfaced at `GET /api/v1/relay/status` (status.go:74-80). Retained state on link loss, "untried" for candidates a walk never reached. This is the "never silently" surface.
- `RelayUpstreams.UnmarshalJSON` — cmd/probe/config.go:89-99: accepts `"ws://a"` OR `["ws://a","ws://b"]` under the same key, so an existing single-server config is untouched. This is the config-shape precedent for `server` + `servers[]`.
- Per-candidate dial bound: candidates.go:29 `defaultDialTimeout = 5s` (relay.go:378-380) — a candidate that accepts TCP and never answers must not stall the walk. The client's dialer has its own fixed 10s `HandshakeTimeout` (protocol/websocket.go:93).
- Watcher backoff: relay.go:769-807 (5s tick, 1s→60s doubling, reset on success).

### 4. likely_pitfall (single most probable failure mode IN THIS REPO for servers[])
**Silent config drop.** The client config structs have no `servers` field, and every config load is a plain `json.Unmarshal` (connect.go:122,132; main.go:345,356) with no `DisallowUnknownFields` — so an operator's `servers:[{url,pin}]` is parsed to nothing with no error and no log, and the process either runs the old single `server` (looks fine, never fails over) or exits 1 with `config file must contain a 'server' or 'listen' field` (which the operator will read as a typo, not as "your list is unknown"). Measured, not inferred: pc-embed had `servers:[7799]` and a live server on 7799, and dialled 7798 only, 5 attempts, no mention of 7799 in any log line (D1/D2); clientC/pc-embed2 (servers-only) exit 1. The trap is reinforced by KI-4: the usage text already advertises a failover array that parses to nothing, so an operator who has read the help will believe the field works.

### 5. falsifier (command that would prove field 4 wrong, runnable in this repo)
```bash
# Falsifier A — does a servers[] entry ever get dialled?
cd /opt/data/profiles/analyst/cache/scratch/p32 && timeout 20 ./pc-embed 2>&1 | grep -E "7799|7798|Connected|servers"
#   field 4 wrong if ANY line names 7799 (the servers[] entry) or a dial to it appears.
#   measured: only 7798 lines, exit 124 on timeout → field 4 holds.

# Falsifier B — is a servers field parsed anywhere in the client tree?
cd /opt/data/workspace-operative/probe && grep -rn '"servers"' --include=*.go cmd internal | grep -v _test
#   field 4 wrong if any CLIENT (cmd/probe, cmd/probe-client, internal/agent) struct has a servers field.
#   measured: hits only in internal/server/servers.go:246 (registry) → field 4 holds.

# Falsifier C — is an unknown key warned about?
cd /opt/data/profiles/analyst/cache/scratch/p32 && ./probe-client --config ./clientC.json 2>&1 | grep -i "servers\|unknown"
#   field 4 wrong if the loader names the unknown key. measured: no such line, only the server/listen error, EXIT=1.
```
Also re-runnable evidence generators (kept in the scratch dir): clientA.log, clientB.log, pc-embed.log, clientC.log, srv.log, srv2.log; binaries probe-client / probe-server / pc-embed / pc-embed2.

---

## NOT CHECKED
NOT CHECKED: the frame-level policy-refusal path against a live server (only via go test p2803, which fakes the refusal) → leaves unsupported the claim that a live server-issued refusal reconnects exactly as the test shows; only the 30s-floor behaviour from the test output is evidenced.
NOT CHECKED: `probe connect` (cmd/probe) run live — only its code was read; the live runs used probe-client, the second entrypoint. (Correction to this item, per P32-01R § V6: the two entrypoints do NOT share one `agent.Config` build — they are three separate construction sites: cmd/probe/connect.go:189-236, cmd/probe-client/main.go:413-451, cmd/probe/main.go:408-423; plus the structured-schema route cmd/probe/config.go:340-…. The field sets agree today; the constructions do not share code.)
NOT CHECKED: Windows/service launch path (cmd/probe/service_windows.go) → any platform-specific config resolution for servers[].
NOT CHECKED: a real wss:// / mTLS / agent-sec sealed session against multiple servers (no per-server pin exists to test).

## Commands run (exit codes)
```
git rev-parse --abbrev-ref HEAD → main
git log -1 --oneline → f2d9cf9 P31-178 …
go build -o …/probe-server ./cmd/probe-server        → 0
go build -o …/probe-client  ./cmd/probe               → 0
go build -ldflags "-X main.configB64=…" -o …/pc-embed  → 0
go build -ldflags "-X main.configB64=…" -o …/pc-embed2 → 0
probe-server --addr 127.0.0.1:7799 --token testtok --e2e=false …    → started, PID 3035088
probe-client --config clientA.json (PID 3035208)                    → kill -9 server, 15 log lines
timeout 14 ./pc-embed                                               → 124
./probe-client --config ./clientB.json (wrong token)                → 1
./probe-client --config ./clientC.json (servers[] only)             → 1
./probe-client --config ./clientD.json (client:{server} structured) → 1
./pc-embed2 (servers[] only, embedded)                              → 1
go test ./internal/agent -run 'P2803|P1904' -count=1 -v             → 0 (ok 3.025s)
# P32-01F additions (head a8b88a7)
grep -rn 'json:"server"' --include=*.go cmd internal | grep -v _test  → 6 sites (verified)
grep -rn 'Contains(.*"/ws")' --include=*.go cmd internal | grep -v _test → 5 hits (4 config + agent.go:2064)
grep -n 'AgentSec\|agent_sec' cmd/probe/config.go                    → 0 hits
go build -o …/p32f/probe-bin ./cmd/probe                             → 0
timeout 8 ./probe-bin supervisor --config clientD2.json              → 124
grep -c "Connected\." sup.log                                        → 14681 (8 s)
```
