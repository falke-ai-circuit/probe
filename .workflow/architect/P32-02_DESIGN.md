```
unit: P32-02
owner: architect
sha: a342b9a2ec2d1852529b45020506886074ff8177
reviewed_by: pending-P32-03
verdict: NEEDS-REVIEW
verdict_sha_of_head: a342b9a2ec2d1852529b45020506886074ff8177
open: P32-03 gate; supervisor 1006 storm stays UNPROVEN (measurement plan section 8, no cause asserted); no agent-facing revocation fence exists at this sha, so clause 4 chooses the explicit degraded state
```

# P32-02 — Multi-server client fallback: DESIGN

owner: architect
repo: /opt/data/workspace-operative/probe (main, HEAD a342b9a2ec2d1852529b45020506886074ff8177, tree clean)
inputs: P32-01_FINDINGS.md (29561 B, sha256 ac674c19…, amended at a342b9a, P32-01G verdict PASS), P32-01R_REVIEW.md, P32-01G_REVIEW.md
scope: design only. No product code, no commit of code, no deploy.
reading order for the implementer: section 1 (config) → section 2 (walk rule) → section 3 (pin) → section 4 (revocation) → section 6 (landing sites) → section 11 (decisions). Sections 7-9 are the reviewer's cells.

---

## 0. Shape of the change in one paragraph

One new file `internal/agent/targets.go` owns the whole failover contract: the `ServerTarget` type,
`ResolveTargets` (one normaliser for all four config paths), the failure classification predicate, the
walk-advance rule, and the hop log line. `internal/agent/agent.go`'s `runOutbound` (agent.go:540-663)
stops dialling `a.cfg.URL` and dials `a.targets[i].URL` instead, advancing `i` on a transport failure
and never on a refusal. `agent.Config` keeps `URL` as the ACTIVE target (so A13/A14/A15 keep working)
and gains `Targets []ServerTarget` plus `FailoverRevocation string`. The pin stops being one global
string read at agent_sec.go:279 and becomes "the active candidate's pin". The six `json:"server"`
schema copies (A1/A7/A21/A25/A26/A27) each gain `servers`, and the three supervisor struct copies
collapse into ONE named payload type so `servers[]` cannot be dropped by a struct copy again.

---

## 1. Clause 1 — ordered `servers:[{url,pin}]` and the single-`server` alias

### 1.1 The type (one definition, used by all six schemas)

`internal/agent/targets.go` (new file):

```go
// ServerTarget is one candidate the client may connect to, in priority order.
// Pin is the K1 public key of THIS server (hex or base64, 32 bytes), the same
// spelling agent_sec_server_pin takes (agent_sec.go:278-295).
type ServerTarget struct {
    URL string `json:"url"`
    Pin string `json:"pin,omitempty"`
}
```

Every config schema embeds this type; no schema defines its own copy of the field:

| schema struct | file:line | new tags |
|---|---|---|
| `connect.ConfigFile` | cmd/probe/connect.go:30-57 | `Servers []agent.ServerTarget \`json:"servers,omitempty"\`` |
| `probe-client ConfigFile` | cmd/probe-client/main.go:137-169 | same |
| `config.ClientConfig` | cmd/probe/config.go:53-74 | same + `AgentSec`, `AgentSecMinter`, `FailoverRevocation` |
| supervisor wrappers ×2 | cmd/probe/main.go:140-146, 283-289 | collapse into `connectModePayload` (§1.4) |
| supervisor factory | cmd/probe/main.go:382-390 | decode `connectModePayload` |

Config shape on disk:

```json
{
  "server": "ws://10.0.0.1:7700",
  "servers": [
    {"url": "ws://10.0.0.1:7700", "pin": "<hex|base64 32B>"},
    {"url": "ws://10.0.0.2:7700", "pin": "<hex|base64 32B>"}
  ],
  "token": "…", "name": "…"
}
```

### 1.2 `ResolveTargets` — the single normaliser

Signature (internal/agent/targets.go):

```go
func ResolveTargets(legacyURL, legacyPin string, servers []ServerTarget) ([]ServerTarget, error)
```

Rules, in order (all errors are returned to the entrypoint, which prints `Error: <err>` and exits 1 —
the same shape as the existing validation at cmd/probe/connect.go:137-140):

1. If `len(servers) == 0`: return `[]ServerTarget{{URL: NormalizeWSURL(legacyURL), Pin: strings.TrimSpace(legacyPin)}}`.
   This is the legacy branch and it has NO other rules — one element, old pin, old URL rule.
2. `servers` present:
   a. trim every `url` and `pin`; an entry with empty `url` is dropped;
   b. `NormalizeWSURL` on every url: `if !strings.Contains(u, "/ws") { u = strings.TrimRight(u, "/") + "/ws" }`
      — character-identical to the rule at connect.go:234-236 (and the other three sites);
   c. zero entries left after (a) → error `servers[] is present but contains no usable url`;
   d. duplicate `url` with a DIFFERENT `pin` → error `servers[i] and servers[j] both name <url> with different pins`;
      exact `(url,pin)` duplicates collapse to the first (order preserved) — the relay's
      candidates.go:52-68 dedup rule, extended with the pin;
   e. `legacyPin != ""` → error `agent_sec_server_pin is the single-server field; with servers[] set, put the pin on each entry as servers[i].pin`
      (a top-level pin would be a second source of truth, and clause 3 forbids borrowing);
   f. `legacyURL != ""` and `NormalizeWSURL(legacyURL) != servers[0].url` → error
      `both "server" and "servers" are set and disagree (server=<x>, servers[0]=<y>); remove one`;
      if they agree, `servers` wins and one log line names the ignored alias;
   g. pin homogeneity: either EVERY surviving entry has a pin, or NONE does. Mixed → error
      `servers[] mixes pinned and unpinned entries (index <i> has no pin); a pinless candidate would be a downgrade path`.
3. Order is preserved. The list is never sorted, never re-ordered, never re-entered from a different
   index than §2.4 says.

`NormalizeWSURL` is exported from internal/agent so the four legacy sites keep their own single-line
`if` (unchanged, §6) while `servers[]` gets the same rule from one place.

### 1.3 The exact code path that keeps a single-`server` config unchanged

Name it precisely, because P32-03 will look for it:

1. **Load**: `ConfigFile` / `ClientConfig` decode `server` exactly as today (`json:"server"` tags untouched;
   no `DisallowUnknownFields`; no new required key).
2. **Resolve**: `agent.ResolveTargets(fcfg.Server, fcfg.AgentSecServerPin, fcfg.Servers)` with
   `fcfg.Servers == nil` returns rule 1 — a one-element slice equal to today's single target, with
   `NormalizeWSURL` a no-op on a URL that already carries `/ws` (the legacy `if` at connect.go:234-236 /
   probe-client main.go:449-451 / config.go:242-243 / main.go:409-411 still runs first, unchanged).
3. **`agent.New` (agent.go:460)**: `if len(cfg.Targets) == 0 { cfg.Targets = []ServerTarget{{URL: cfg.URL, Pin: cfg.AgentSecServerPin}} }`
   — so every existing `agent.Config{URL: …}` literal (A23, B10) resolves to the same one-element list.
4. **`runOutbound`**: `len(a.targets) == 1` ⇒ `advance` is never taken (§2.4 guard 1), the backoff
   cycle is one candidate long (`failStreak % 1 == 0` ⇒ backoff on every failure, as today), the
   refusal branches (agent.go:544-562, agent.go:632-648, agent_sec.go:647-702) are untouched, and the
   only new log line (`Connect candidates:`) is emitted only when `len(a.targets) > 1`.

Net effect on a single-`server` config: **zero new log lines, zero changed log lines, zero changed
timings, zero changed exit codes.** That claim is the cell in §7.1 and §9.

### 1.4 How `servers[]` survives the three supervisor struct copies

Today the supervisor path drops it twice (main.go:140-146 marshals a fixed 6-field struct;
main.go:382-390 unmarshals into another fixed struct; findings A25-A27, "Count corrections"). The
design removes the copies structurally instead of patching three of them:

```go
// cmd/probe/main.go, ONE type, used by BOTH wrappers and the factory:
type connectModePayload struct {
    Server          string               `json:"server"`
    Servers         []agent.ServerTarget `json:"servers,omitempty"`
    Token           string               `json:"token"`
    Name            string               `json:"name"`
    Mode            string               `json:"mode"`
    Permissions     string               `json:"permissions"`
    ConfigPath      string               `json:"config_path"`
    AgentSec        string               `json:"agent_sec,omitempty"`
    AgentSecMinter  string               `json:"agent_sec_minter,omitempty"`
    FailoverRevocation string            `json:"failover_revocation,omitempty"`
    E2EEnabled      *bool                `json:"e2e_enabled,omitempty"` // carried, NOT defaulted here (A30 unchanged)
}
```

- wrapper 1 (main.go:140-154): builds `connectModePayload{Server: uc.Client.Server, Servers: uc.Client.Servers, …}`
- wrapper 2 (main.go:283-297): same type, same fields
- factory (main.go:382-390): `var c connectModePayload`; then `targets, err := agent.ResolveTargets(c.Server, "", c.Servers)`
- acceptance: `TestP32_06_SupervisorPayloadRoundTrip` (internal/agent/p32_failover_test.go) marshals a
  payload with 2 servers + pins, decodes it back through the same type, and asserts
  `len(Servers)==2 && Servers[1].Pin == original` — a future second struct copy fails that test.
  Non-Go appendix: `grep -c 'json:"server"' --include=*.go cmd internal | grep -v _test` stays 6
  (same count as today) while `json:"servers"` becomes 1 in the client tree (0 today, §7.1).

---

## 2. Clause 2 — failover on TRANSPORT failure only

### 2.1 Where a refusal is decided TODAY (the sites the predicate must reuse, from P32-01 A/B + KI-3)

| decision point | file:line at a342b9a | what it decides | today's consequence |
|---|---|---|---|
| dial-time refusal | `internal/agent/agent.go:2156` `isUnauthorizedDialErr` (any `websocket.ErrBadHandshake`), consumed at `agent.go:544-562` | token refused at handshake | 5 consecutive refusals → `return` + exit 1 (`authRefusalMaxAttempts = 5`, agent.go:41) |
| frame-level refusal | `internal/agent/agent.go:957-979` `policyRefusalLine` (`IsTerminalRefusalCode` at :964 → `E2E_*`, `AGENT_ROUTE_ID_MISMATCH`; `IsForwardRefusalCode` at :972 → `FORWARD_*`, incl. `FORWARD_AGENT_REVOKED`); latched `agent.go:1011-1019`, consumed `agent.go:632-648` | policy answer on an upgraded socket | refusal branch + backoff (30s floor when terminal, `terminalRefusalBackoffFloor` agent.go:671) |
| sealed-handshake refusal | `internal/agent/agent_sec.go:647-702` `openSealed`; refusal codes built at `:309-312` (no/invalid pin → `PEER_SEC_REQUIRED`), `:487-494` (signature does not verify against the pinned K1 → `PEER_SEC_REQUIRED`) | posture/trust refusal | `require`: `return serr` — process exits (agent.go:613-614); `dual`: plaintext fallback |
| (mirror, relay) | `internal/relay/relay.go:393-396` — `*ForwardRefusal` ⇒ `handleRefusal` + `return`; only other errors `continue` (the walk rule this design copies) | relay upstream refusal | walk ends, never next candidate |

### 2.2 The classification predicate (new, one function, `internal/agent/targets.go`)

```go
type failureClass int
const (
    failureTransport failureClass = iota // candidate unreachable — the walk MAY advance
    failurePolicy                        // candidate answered a refusal/trust verdict — the walk MUST NOT advance
)

// ClassifyDialFailure is THE predicate for a failed dial. It reuses
// isUnauthorizedDialErr (agent.go:2156) so the 401 path is not re-decided.
func ClassifyDialFailure(err error) failureClass
```

Closed table — nothing is classified by string matching:

| failure at the dial | class | source |
|---|---|---|
| `connection refused`, DNS failure, dial timeout, EOF/reset before any HTTP answer | transport | net/websocket error, not a refusal |
| HTTP non-101 (`websocket.ErrBadHandshake`, incl. 401) | policy | `isUnauthorizedDialErr` agent.go:2156 |
| TLS certificate verification failure (`x509.UnknownAuthorityError`, `tls.CertificateVerificationError`, name mismatch) | policy | trust failure — hopping away from a cert you cannot verify is the same class of error as a pin downgrade |
| refusal frame (`policyRefusalLine` ok) | policy | agent.go:957-979 |
| `*SealedRefusal` from `openSealed` | policy | agent_sec.go:309-312, 487-494 |
| abnormal close (1006) after a LIVE session | transport | C1 measured: `agent.go:656-662` |

The walk-advance predicate, one function, called at exactly two places in `runOutbound`:

```go
// advanceOnFailure reports whether the walk may move to the next candidate.
// false when a refusal was latched (takePolicyRefused, agent.go:986) or the
// error classified as policy, or when there is only one candidate.
func (a *Agent) advanceOnFailure(refused bool, err error) bool
```

### 2.3 Terminal means "the walk ends here", not "silent retry elsewhere"

Mirroring relay.go:393-396, a policy refusal on candidate *i* **ends the walk at candidate i**:
the candidate index does not advance; the loop stays on candidate i and runs the EXISTING refusal
path unchanged (401 counter → exit 1 after 5; frame refusal → backoff, 30s floor when terminal;
`require` seal refusal → `return serr` ⇒ exit). What changes is only that the agent no longer has
"nowhere else to go" as its implicit reason for not hopping — the rule is now explicit.

### 2.4 The walk, over-specified (replaces the loop head at agent.go:541-577)

```
order := a.targets                    // resolved once in New(); len >= 1
i := 0                                // index of the active candidate
for {
    t := order[i]
    conn, err := protocol.Dial(t.URL, a.cfg.CertPath, a.cfg.ClientCertFile, a.cfg.ClientKeyFile, a.cfg.Token)
    if err != nil {
        if isUnauthorizedDialErr(err) { /* agent.go:544-562 UNCHANGED; never advances */ ... continue }
        a.backoffAttempt++; agentReconnects.Add(1)          // agent.go:564-565 unchanged
        if a.cfg.MaxRetries > 0 && a.backoffAttempt > a.cfg.MaxRetries { /* unchanged :566-568 */ }
        a.failStreak++
        if len(order) > 1 && ClassifyDialFailure(err) == failureTransport &&
           a.cfg.FailoverRevocation != FailoverStrict {     // guard 2 (clause 4)
            next := (i + 1) % len(order)
            a.emitHop(i, next, err)                        // clause 5
            i = next
            a.setActiveURL(order[i].URL)
            if a.failStreak % len(order) != 0 { continue }  // one pass through the list per backoff step
        }
        backoff := a.computeBackoff()                       // unchanged :569
        log.Printf("Connection failed (attempt %d): %v, retrying in %v", a.backoffAttempt, err, backoff)
        select { case <-a.stopped: return nil; case <-time.After(backoff): }
        continue
    }
    ...
    // after handleConnection returns (agent.go:623-662) — a drop of a LIVE session:
    if refused, terminal := a.takePolicyRefused(); refused { /* :632-648 UNCHANGED, never advances */ }
    if a.cfg.CanaryMode { /* unchanged :652-655 */ }
    log.Printf("Disconnected, reconnecting...")              // unchanged :656
    if len(order) > 1 && a.cfg.FailoverRevocation != FailoverStrict {
        next := (i + 1) % len(order)
        a.emitHop(i, next, errors.New("session dropped (transport)"))
        i = next
        a.setActiveURL(order[i].URL)
    }
}
```

Guards that keep the single-target path identical (§1.3): `len(order) > 1` on both hop sites, and
`failStreak % len(order) == 0` with `len==1` is 0 on every failure ⇒ backoff on every failure,
exactly today. `MaxRetries` keeps counting failed dials; for `len(order) > 1` it counts failed
candidate dials across the walk (a documented widening, D-4).

The walk advances by ONE on every transport failure and wraps from the last candidate to index 0 —
the relay's "re-entered from the top after a drop" (relay.go:366-369) expressed as one arithmetic
rule instead of a second code path. A hop BACK to a recovered primary is a hop and is logged
(clause 5): never silent.

---

## 3. Clause 3 — per-candidate pin

### 3.1 The binding rule

- **N servers = N pins**: `servers[i].pin` is the K1 of `servers[i].url` and of nothing else.
  `ResolveTargets` rule 2g (§1.2) makes the set all-pinned or all-unpinned, so there is no
  sequence in which a hop lands on a pinless candidate behind a pinned one.
- **No borrowing**: `serverPin()` (agent_sec.go:278-295) reads `a.activeTarget().Pin` — the active
  candidate's field — never `a.cfg.AgentSecServerPin` when a list is in force. `AgentSecServerPin`
  survives ONLY as the legacy single-target input folded in `New()` (§1.3 step 3), and entrypoints
  stop writing it (§6 B2/B4), so it cannot act as a global fallback.
- **No downgrade**: a candidate that carries a pin is verified against that pin
  (agent_sec.go:487-494 unchanged — signature over the transcript, then presented-key equality).
  A verification failure is a `*SealedRefusal{Code: PEER_SEC_REQUIRED}` — class policy (§2.2) —
  so `advanceOnFailure` is false and the walk ends at candidate i. In `dual` the existing
  "record unsupported, reconnect plaintext" behaviour (agent_sec.go:690-702) applies to that
  candidate only; the next candidate is never dialled from that branch.

### 3.2 The exact refusal-vs-transport rule for a pin failure

| event | class | consequence |
|---|---|---|
| `servers[i].pin` missing while posture is `require` | policy (`PEER_SEC_REQUIRED`, agent_sec.go:279-283 + 309-312) | walk does not advance; `require` returns `serr` ⇒ exit (agent.go:614) |
| pin decodes to ≠ 32 bytes | policy (`PEER_SEC_REQUIRED`) | same |
| server's `sec_sealed` signature does not verify against `servers[i].pin` | policy (`PEER_SEC_REQUIRED`, agent_sec.go:487-490) | same — the neighbour's pin is never tried |
| candidate unreachable (no answer at all to the dial) | transport | advance, with the state rule of clause 4 |
| mixed pinned/unpinned list | load error, exit 1 before any dial | §1.2 2g |

---

## 4. Clause 4 — revocation precondition: explicit degraded state

**Choice, stated plainly: the explicit degraded state, not a hop gate.** Reason (substrate, not
preference): at a342b9a there is no agent-facing revocation watermark to gate on. The deny list is
server-side (`internal/server/enrollment.go:377` `RevokedAgents`; `revoke_enforcement.go:113`
`denyDecision`); propagation is server↔server frames `revocation`/`revocation_sync`
(`internal/server/revoke_propagation.go:38-40`); the ONLY revocation fact an agent ever receives is
the post-arrival refusal frame `FORWARD_AGENT_REVOKED` (`server_ws.go:475-490`,
code at `forward_policy.go:75`). `grep -rn -i 'revoke' internal/agent` → 0 hits. A gate would need a
new server→agent field, which is not in this milestone; claiming one would be a design that cannot
ship. So the design makes the hazard VISIBLE instead of pretending to close it (D-6).

### 4.1 The rule the walk enforces today (both halves exist)

1. **A revocation refusal ends the walk.** `FORWARD_AGENT_REVOKED` is a `FORWARD_*` code ⇒
   `policyRefusalLine` (agent.go:972-978) latches `policyRefused = true` (agent.go:1011-1019), and
   `advanceOnFailure(refused=true, …)` is false. A revoked agent that lands on a server which holds
   the revocation is refused and never hops again. (It also already stops propagating: the refusal
   is a fall of the walk, not a transport error.)
2. **A hop makes the session explicitly degraded.** The hazard case is the one the refusal code
   covers: revocation applied on server A tears down the live session (`closeSessionsFor`,
   revoke_enforcement.go header) so the client sees a 1006 — a transport drop — and may hop to B
   before B has applied the propagated revocation. The client cannot see B's deny list, so on the
   first hop the session is marked and says so.

### 4.2 The state field (named, three surfaces)

- Runtime field on the agent: `a.revocationState` (string, guarded by `a.mu`), constants in
  `internal/agent/targets.go`:
  `revocationPropagated = "propagated"` (initial, never hopped — today's behaviour),
  `revocationUnconfirmed = "unconfirmed"` (set on every hop; never cleared in-process).
- Accessor `func (a *Agent) RevocationState() string` (mirrors `PolicyRefusal()` agent.go:1002).
- Published record: `internal/lifecycle/status.go:67-82` `State` gains
  `RevocationState string \`json:"revocation_state,omitempty"\`` — empty for a no-hop run, so an
  unchanged old client's status file is byte-identical; `unconfirmed` after a hop.
  Also `ActiveServer string \`json:"active_server,omitempty"\`` and
  `FailoverHops int \`json:"failover_hops,omitempty"\`` (clause 5).
- Log: the hop line carries `revocation_state=unconfirmed` (clause 5) — a hop is never silent.

### 4.3 The knob (config surface, G-TRACEABLE-CONTROLLABLE)

`failover_revocation` (string; config key on all schemas + supervisor payload; `agent.Config.FailoverRevocation`):

| value | behaviour |
|---|---|
| `""` / `"degraded"` (default) | hop allowed on transport failure; session marked `revocation_state=unconfirmed` (§4.2). Default because it is the only value under which the milestone's live-failover gate can pass at this sha. |
| `"strict"` | hop REFUSED while no propagation proof exists: the walk stays on the current candidate and retries it (single-target behaviour). Fail-closed by construction — at a342b9a `strict` means "never hop". Validated at load (`ResolveFailoverRevocation`); an unknown value exits 1 with the value named. |

---

## 5. Clause 5 — failover telemetry

**Event name: `failover_hop` (log prefix `[failover] hop=`), one line per hop, emitted ONLY when
`len(a.targets) > 1` and the index actually changed.**

Line (single line, greppable, key=value; field order fixed — a test asserts the prefix and the keys):

```
[failover] hop=1 agent=p32-a from_index=0 to_index=1 from=ws://127.0.0.1:7799/ws to=ws://127.0.0.1:7800/ws trigger=transport attempts=3 revocation_state=unconfirmed err="dial tcp 127.0.0.1:7799: connect: connection refused"
```

| field | value |
|---|---|
| `hop` | 1-based hop counter for this process (`a.failoverHops`) |
| `agent` | `a.cfg.Name` — the SAME identity across hops (name is never rewritten by the walk; only `handleReconfigure` rewrites anything, agent.go:2048, and it does not touch `cfg.Name`) |
| `from_index` / `to_index` | 0-based indices into the resolved list |
| `from` / `to` | candidate URLs (`targets[i].URL`, already `/ws`-normalised) |
| `trigger` | always `transport`; `transport_drop` is NOT a second value — a live-session drop logs `trigger=transport` with `err="session dropped (transport)"` |
| `attempts` | `a.backoffAttempt` at the moment of the hop |
| `revocation_state` | `unconfirmed` (clause 4) |
| `err` | `%q` of the classified transport error |

Counters/surfaces (three, all read back by the same test):

1. `agentFailoverHops atomic.Int64` beside `agentReconnects` (`internal/agent/sensors_agent.go:22`),
   exposed in the sensor map at `sensors_agent.go:31-36` as `"failover_hops"`.
2. `lifecycle.State` fields `failover_hops` / `active_server` / `revocation_state` (§4.2) written
   through the existing `statusPublisher` (`internal/agent/statusfile.go:17`, `New` at agent.go:460).
3. The log line above.

**Where asserted in tests** (new file `internal/agent/p32_failover_test.go`, package `agent` so it can
drive `runOutbound` like `p2803RunLoop` at `internal/agent/p2803_backoff_test.go:54`):

- `TestP32_05_HopTelemetryEmitted` — two `httptest` websocket servers, candidate 0 closed after the
  first session; assert exactly ONE line matching `^\[failover\] hop=1 .*from_index=0 to_index=1 .*trigger=transport .*revocation_state=unconfirmed`,
  `agentFailoverHops.Load()==1`, and `RevocationState()=="unconfirmed"`.
- `TestP32_05_NoHopLineForSingleTarget` — one candidate: assert the buffer contains no `[failover]`.
- `TestP32_05_SameIdentityAcrossHop` — assert the agent_info `Name` sent on candidate 1 equals the
  one sent on candidate 0 (`a.cfg.Name` unchanged; assert on the second server's captured frame).

---

## 6. Clause 6 — landing sites (every P32-01 row, with the change)

Line numbers are at a342b9a. "unchanged" rows are listed so the reviewer can see they were not
skipped; each names why.

### A — client server target

| row | file:line | change |
|---|---|---|
| A1 | cmd/probe/connect.go:31 | + `Servers []agent.ServerTarget \`json:"servers,omitempty"\`` and `FailoverRevocation string` beside `Server`; tag on :31 itself unchanged |
| A2 | cmd/probe/connect.go:137 | validation becomes `fcfg.Server == "" && len(fcfg.Servers) == 0 && fcfg.Listen == ""`; then `targets, err := agent.ResolveTargets(...)`; err → `fmt.Fprintf(os.Stderr, "Error: %v\n", err); os.Exit(1)` |
| A3 | cmd/probe/connect.go:192 | `URL: targets[0].URL, Targets: targets` (replaces `URL: fcfg.Server`); `AgentSecServerPin` no longer set (B2) |
| A4 | cmd/probe/connect.go:234-236 | unchanged for `cfg.URL`; `servers[]` normalised inside `ResolveTargets` |
| A5 | cmd/probe/connect.go:106,112 | unchanged (`ResolveConfigPath` resolves a FILE, not a target) |
| A6 | cmd/probe/main.go:67 | unchanged (dispatch) |
| A7 | cmd/probe-client/main.go:138 | + `Servers` + `FailoverRevocation` (same shape as A1) |
| A8 | cmd/probe-client/main.go:361 | same as A2 |
| A9 | cmd/probe-client/main.go:417 | same as A3 |
| A10 | cmd/probe-client/main.go:449-451 | unchanged (legacy url) |
| A11 | cmd/probe-client/main.go:329,433 | unchanged |
| A12 | internal/agent/agent.go:148 | `URL` kept (comment: "ACTIVE target; the walk writes it on every hop"); + `Targets []ServerTarget` + `FailoverRevocation string` beside it (agent.go:148-155) |
| A13 | internal/agent/agent.go:541 | startup log unchanged for 1 target; when `len(a.targets) > 1` add ONE line: `log.Printf("Connect candidates: %d [%s]", len(a.targets), strings.Join(urls, ", "))` |
| A14 | internal/agent/agent.go:543 | `protocol.Dial(order[i].URL, …)` — the walk index; `a.cfg.URL` remains the active URL (set on every advance) |
| A15 | internal/agent/agent.go:2126 | `a.cfg.URL = newURL` plus: when `len(a.targets) > 1` collapse `a.targets = []ServerTarget{{URL: newURL}}` and clear the pin (D-5); when `len(a.targets) == 1` behaviour byte-identical to today |
| A16 | internal/agent/agent.go:2101-2113 | when the written config carries `servers` (flat `cfgMap["servers"]` or structured `clientMap["servers"]`), DELETE that key on reconfigure (KI-6: one source of truth), and only in the multi-target case also delete `agent_sec_server_pin`/per-entry pins; single-target rewrite untouched |
| A17 | internal/agent/config_path.go:58-120 | unchanged (resolves the config FILE; KI-5 untouched — out of scope, see §14) |
| A18 | internal/server/builder.go:382 | unchanged: `BuildConfig` has one `ServerURL` (builder.go:380-407); a builder-side multi-target build needs a new BuildConfig field + validate + UI — separate unit. Client-side embedding still parses `servers` because the same struct decodes both (D-7) |
| A19 | internal/server/builder.go:475 | unchanged (`ServerURL` still required; a build with only servers[] is not expressible — see A18) |
| A20 | internal/server/build_matrix.go:314-317 | unchanged |
| A21 | cmd/probe/config.go:54 | + `Servers []agent.ServerTarget \`json:"servers,omitempty"\`` + `AgentSec string \`json:"agent_sec,omitempty"\`` + `AgentSecMinter string \`json:"agent_sec_minter,omitempty"\`` + `FailoverRevocation string \`json:"failover_revocation,omitempty"\``; `server` tag unchanged. (This is the schema `probe supervisor --config` consumes — §E1 — and the one `probe-client` refuses, §D2: unchanged, entrypoint behaviour is not altered) |
| A22 | cmd/probe/config.go:242-243 | unchanged for `uc.Client.Server`; candidates normalised in `ResolveTargets` (called from ToAgentConfig, A33) |
| A23 | 16 `URL:` literals in internal/agent/*_test.go | unchanged — `New()` folds `URL` into a one-element `Targets` (§1.3 step 3); `go test ./internal/agent` must stay green with zero edits to these tests |
| A24 | internal/relay/relay.go:370,378 + candidates.go:52 | unchanged — this is the pattern being copied (resolveCandidates :52-68, connectUpstream :370-409, refusal rule :393-396, watcher :785-787, recordCandidateFailure :136-146, candidatesSnapshot :188-208) |
| A25 | cmd/probe/main.go:141,148 | wrapper 1 → `connectModePayload{Server: uc.Client.Server, Servers: uc.Client.Servers, AgentSec: …, AgentSecMinter: …, FailoverRevocation: …, …}` (§1.4) |
| A26 | cmd/probe/main.go:284,291 | wrapper 2 → same payload type, same fields |
| A27 | cmd/probe/main.go:383 | factory schema → `var c connectModePayload`; adds `servers`, `agent_sec`, `agent_sec_minter`, `failover_revocation` |
| A28 | cmd/probe/main.go:408-411 | replaced by `agent.ResolveTargets(c.Server, "", c.Servers)` (same `/ws` rule, now one copy) |
| A29 | cmd/probe/main.go:415 | `URL: targets[0].URL, Targets: targets, AgentSec: c.AgentSec, AgentSecMinter: c.AgentSecMinter, FailoverRevocation: c.FailoverRevocation` |
| A30 | cmd/probe/main.go:422 | unchanged — the E2E default stays `resolveE2EEnabled(true, c.E2EEnabled)`. The supervisor 1006 storm is UNPROVEN; this design does not touch the posture default (clause 8 measures it). The payload type carries `e2e_enabled` (already on the factory struct at :389) but the wrappers still do not populate it — unchanged |
| A31 | cmd/probe/config.go:280 | `uc.Relay.Upstream = RelayUpstreams(all candidate URLs in order)`; identical one-element value for a legacy single-`server` config; pins do not transfer (relay has no pin concept) |
| A32 | cmd/probe/config.go:295 | `startConnect := uc.Client != nil && (uc.Client.Server != "" || len(uc.Client.Servers) > 0)` |
| A33 | cmd/probe/config.go:343 | `URL: targets[0].URL, Targets: targets, AgentSec: c.AgentSec, AgentSecMinter: c.AgentSecMinter, FailoverRevocation: c.FailoverRevocation`; `ResolveTargets` called at :340-362 and its error propagated (signature `ToAgentConfig() (agent.Config, error)` — 1 call site at main.go:284 — or validate in `applyDefaults`; implementer picks, but a bad list MUST exit 1 before a dial) |

### B — the pin

| row | file:line | change |
|---|---|---|
| B1 | cmd/probe/connect.go:55 | unchanged field; folded into `targets[0].Pin` by `ResolveTargets` rule 1; rejected when `servers[]` is set (§1.2 2e) |
| B2 | cmd/probe/connect.go:222 | `Targets: targets`; the `AgentSecServerPin:` assignment is REMOVED (the pin now lives in the candidate) |
| B3 | cmd/probe-client/main.go:167 | unchanged field; same folding |
| B4 | cmd/probe-client/main.go:444 | `Targets: targets`; `AgentSecServerPin:` assignment removed |
| B5 | cmd/probe-client/main.go:125 | help text: add `servers  array  Ordered failover candidates: [{"url":"…","pin":"…"}]` and note the pin is per entry; also state that `agent_sec_server_pin` applies to the single-`server` form only |
| B6 | internal/agent/agent.go:250 | field kept (legacy input, read only by the `New()` folding at agent.go:460); comment says exactly that |
| B7 | internal/agent/agent_sec.go:278-295 | `pin` source becomes `a.activeTarget().Pin`; empty-pin error text keeps its meaning and gains the candidate: `no server K1 pin configured for candidate 2/2 (ws://127.0.0.1:7800/ws): …`; hex/base64 decode rules and the 32-byte check unchanged |
| B8 | internal/agent/agent_sec.go:309-312 | unchanged code; the refusal stays `PEER_SEC_REQUIRED` |
| B9 | internal/agent/agent_sec.go:487-494 | unchanged — verifies against the `pin` handed in (which is now the active candidate's); a mismatch is a `SealedRefusal` ⇒ policy ⇒ no advance |
| B10 | test pin literals (p3113_enroll_k2_test.go:114,124,146; p3138:326,330; p3110a_agent_half_test.go:81,164; p3162:169; p3151:362; p3164:310) | unchanged — legacy folding makes them a one-candidate list |
| B11 | internal/server/builder.go:380-407 | unchanged (still emits no `agent_sec*`; a built agent still cannot carry a pin — unchanged fact, out of scope) |
| B12 | — (no enrolment/builder writer) | unchanged |
| B13 | cmd/probe/config.go:53-74 | `ClientConfig` has no pin contract today; adds `servers[{url,pin}]` + `agent_sec` + `agent_sec_minter` + `failover_revocation`, and the supervisor payload type (§1.4) carries the same four so the pin can finally ride this path — without which clause 3 would be dead on `probe supervisor` |

### Files touched (summary)

new: `internal/agent/targets.go`, `internal/agent/p32_failover_test.go`
edited: `internal/agent/agent.go`, `internal/agent/agent_sec.go`, `internal/agent/sensors_agent.go`,
`internal/agent/statusfile.go`, `internal/lifecycle/status.go`, `cmd/probe/connect.go`,
`cmd/probe-client/main.go`, `cmd/probe/config.go`, `cmd/probe/main.go`
not touched: `internal/server/*`, `internal/relay/*`, `internal/protocol/*`, `internal/agent/config_path.go`

---

## 7. Clause 7 — a falsifying cell per clause

Each cell is runnable in `/opt/data/workspace-operative/probe` at a342b9a. "PREMISE" cells fail
today (they falsify a statement about what exists); "ACCEPTANCE" cells are the assertions P32-03
runs against the implementation (or reads from the test file when only the design exists).
Exit codes and counts below are the ones measured while writing this document.

### 7.1 Clause 1 — cells

```bash
cd /opt/data/workspace-operative/probe
# PREMISE: the client tree has NO servers field and 6 server tags today
grep -rn 'json:"servers"' --include=*.go cmd internal | grep -v _test | wc -l      # → 1 (internal/server/servers.go:246 only)
grep -rn 'json:"server"'  --include=*.go cmd internal | grep -v _test | wc -l      # → 6
# PREMISE: no client schema decodes servers
grep -rn '"servers"' --include=*.go cmd internal | grep -v _test                   # → 3 hits, none in cmd/probe* or internal/agent
```
**Design is WRONG if** any client (cmd/probe, cmd/probe-client, internal/agent) already has a `servers` field,
or if the `json:"server"` count is not 6 (the six schemas §1.1 lists), or if `internal/server/servers.go`
is not the only pre-existing owner of the tag.

ACCEPTANCE (after P32-04..07):
```bash
grep -c 'json:"servers"' cmd/probe/connect.go cmd/probe-client/main.go internal/agent/targets.go   # → 1 each (plus payload in main.go)
grep -rn 'type ServerTarget' --include=*.go internal/agent | wc -l                                  # → 1 (one definition, §1.1)
go test ./internal/agent -run 'TestP32_01' -count=1 -v                                              # TestP32_01_LegacySingleServerUnchanged PASS
go test ./internal/agent -run 'TestP32_06_SupervisorPayloadRoundTrip' -count=1 -v                   # PASS: len(Servers)==2, pins preserved
```
**Design is WRONG if** `ServerTarget` is defined more than once, or the supervisor round-trip loses a
server or a pin, or a `servers`-only config is still rejected with
`config file must contain a 'server' or 'listen' field.`

### 7.2 Clause 2 — cells

```bash
cd /opt/data/workspace-operative/probe
# PREMISE: deny/allow classification exists only at these sites
grep -n 'func isUnauthorizedDialErr' internal/agent/agent.go                        # → 2156
grep -n 'func policyRefusalLine' internal/agent/agent.go                            # → 957
grep -n 'func (a \*Agent) takePolicyRefused' internal/agent/agent.go                # → 986
grep -n 'if ref, ok := err.(\*ForwardRefusal)' internal/relay/relay.go              # → 393
go test ./internal/agent -run 'P2803|P1904' -count=1                               # → ok (the refusal paths this design must not break)
```
**Design is WRONG if** any of these four lines is not at the cited line, or the relay's refusal rule
is not `return`-not-`continue` at relay.go:393-396.

ACCEPTANCE:
```bash
go test ./internal/agent -run 'TestP32_02_PolicyRefusalDoesNotFailover' -count=1 -v    # refusal frame on cand 0 → cand 1 dials == 0
go test ./internal/agent -run 'TestP32_02_Auth401DoesNotFailover' -count=1 -v          # ErrBadHandshake on cand 0 → cand 1 dials == 0
go test ./internal/agent -run 'TestP32_02_TransportFailureFailsOver' -count=1 -v      # closed port on cand 0 → cand 1 dials == 1, connected
```
**Design is WRONG if** a candidate-1 dial counter is non-zero on a refusal, or the agent hops away
from an HTTP-answer refusal, or a transport failure does not advance.

### 7.3 Clause 3 — cells

```bash
cd /opt/data/workspace-operative/probe
# PREMISE: the pin has exactly two config tags and 0 hits in the unified schema
grep -rn 'json:"agent_sec_server_pin"' --include=*.go . | grep -v vendor | wc -l    # → 2
grep -c 'AgentSec' cmd/probe/config.go                                             # → 0
grep -n 'func (a \*Agent) serverPin' internal/agent/agent_sec.go                    # → 278
grep -n 'session.Verify(pin' internal/agent/agent_sec.go                            # → 487
```
**Design is WRONG if** the pin already has a per-candidate field, or the unified schema already
carries one, or verification is not at agent_sec.go:487.

ACCEPTANCE:
```bash
go test ./internal/agent -run 'TestP32_03' -count=1 -v
#  TestP32_03_PinMismatchDoesNotFallThrough : cand0 pinned to key A, server0 signs with key B,
#      cand1 unpinned/pinned → cand1 dials == 0, returned error is *SealedRefusal PEER_SEC_REQUIRED
#  TestP32_03_PinIsPerCandidate            : cand0 pin=A, cand1 pin=B, server1 signs with B → connect succeeds on cand1
#  TestP32_03_MixedPinListRefusedAtLoad    : ResolveTargets(… mixed …) → error, exit 1 before any dial
#  TestP32_03_PinAbsentUnderRequireRefused : require + pinless candidate → PEER_SEC_REQUIRED, no advance
```
**Design is WRONG if** a pin mismatch on candidate i reaches candidate i+1, or a candidate without a
pin is dialled behind a pinned one, or a mismatched pin verifies against the neighbour's key.

### 7.4 Clause 4 — cells

```bash
cd /opt/data/workspace-operative/probe
# PREMISE: no agent-facing revocation fact exists; the only signal is the post-arrival refusal
grep -rn -i 'revoke' internal/agent --include=*.go | grep -v _test | wc -l          # → 0
grep -n 'RefusalAgentRevoked' internal/server/server_ws.go | head -2                # → 481, 483
grep -n 'RefusalAgentRevoked =' internal/server/forward_policy.go                   # → 75 (FORWARD_ prefix)
grep -n 'frameRevocation ' internal/server/revoke_propagation.go                    # → 104-ish (server↔server frame)
```
**Design is WRONG if** an agent-facing revocation epoch/digest already exists (then a gate would be
cheap and this design's choice of degraded state is the lazy branch).

ACCEPTANCE:
```bash
go test ./internal/agent -run 'TestP32_04' -count=1 -v
#  TestP32_04_RevocationRefusalEndsWalk   : FORWARD_AGENT_REVOKED frame on cand0 → cand1 dials == 0, no hop line
#  TestP32_04_HopMarksSessionUnconfirmed  : hop → RevocationState()=="unconfirmed",
#      lifecycle.State.RevocationState=="unconfirmed", hop line carries revocation_state=unconfirmed
#  TestP32_04_StrictKnobRefusesHop        : failover_revocation=strict → cand1 dials == 0
#  TestP32_04_NoHopNoField                : single target → RevocationState()=="propagated", JSON omits the key
```
**Design is WRONG if** a hop is taken after a revocation refusal, or the degraded state is not
observable in the status record and the hop line, or `strict` still hops.

### 7.5 Clause 5 — cells

```bash
cd /opt/data/workspace-operative/probe
# PREMISE: today there is no failover counter or event
grep -rn 'agentFailoverHops\|failover_hop\|\[failover\]' --include=*.go internal cmd | wc -l   # → 0
grep -n 'agentReconnects' internal/agent/sensors_agent.go                                       # → 22 (beside which the counter lands)
```
**Design is WRONG if** a failover counter/event already exists, or the sensor map is not at
sensors_agent.go:31-36.

ACCEPTANCE:
```bash
go test ./internal/agent -run 'TestP32_05' -count=1 -v
#  exact line asserted: ^\[failover\] hop=1 agent=\S+ from_index=0 to_index=1 from=\S+ to=\S+ trigger=transport attempts=\d+ revocation_state=unconfirmed err=".*"$
#  agentFailoverHops.Load()==1 ; state file JSON has "failover_hops":1 and "active_server":"ws://…7800/ws"
go test ./internal/agent -run 'TestP32_05_NoHopLineForSingleTarget' -count=1 -v
```
**Design is WRONG if** the hop line is emitted more than once per hop, or omits
`revocation_state`/`from_index`/`to_index`, or is emitted for a single-target config.

### 7.6 Clause 6 — cells

```bash
cd /opt/data/workspace-operative/probe
# PREMISE: the six server tags, four /ws config sites, and the two supervisor wrapper copies are where §6 says
grep -rn 'json:"server"' --include=*.go cmd internal | grep -v _test | wc -l         # → 6
grep -rn 'Contains(.*"/ws")' --include=*.go cmd internal | grep -v _test | wc -l     # → 5
sed -n '141p;284p;383p' cmd/probe/main.go                                           # → three Server tags in main.go
sed -n '140,146p' cmd/probe/main.go | grep -c Server                                 # → 1 (wrapper 1 has no Servers field)
grep -n 'Server: *uc.Client.Server' cmd/probe/main.go                               # → 148, 291
```
**Design is WRONG if** any count differs or a wrapper already carries `Servers`/`AgentSec`.

ACCEPTANCE:
```bash
grep -rn 'json:"server"' --include=*.go cmd internal | grep -v _test | wc -l         # → 6 after (no seventh schema invented)
grep -c 'connectModePayload' cmd/probe/main.go                                       # ≥ 4 (type + 2 wrappers + factory decode)
grep -rn 'json:"servers"' --include=*.go cmd internal | grep -v _test | wc -l        # → 4 (connect.go, probe-client, config.go, main.go payload)
go test ./internal/agent -run 'TestP32_06' -count=1 -v
go build ./... && go test ./internal/agent ./internal/modes -count=1
```
**Design is WRONG if** the config load still silently drops `servers` (re-run P32-01 D2's cell:
`./probe-client --config clientC-like.json` must now dial, not exit 1), or a supervisor start
loses the array.

### 7.7 Clause 8 + 9 — cells in §8 and §9.

---

## 8. Clause 8 — measurement plan for the OPEN ITEM (supervisor 1006 reconnect storm)

The storm (`grep -c "Connected\."` 14681 in 8 s, `grep -c "agent connected" srv.log` 0, server log
`expected relay registration on channel 0, got channel <nonzero>`) is **UNPROVEN**. This plan names
no cause and fixes nothing; it is a differential experiment whose outcome is a decision table.

**Setup**: build from the P32-04 head as the analyst did (`go build -o …/probe-bin ./cmd/probe`,
`probe-server --addr 127.0.0.1:7799 --token testtok --e2e=false`), one config per cell, 8 s runs,
and count these four numbers per run:

```bash
timeout 8 ./probe-bin supervisor --config <cfg.json> > sup.log 2>&1
grep -c "Connected\."                       sup.log    # M1 dials
grep -c "agent connected"                   srv.log    # M2 registrations accepted
grep -c "expected relay registration"        srv.log    # M3 server-side frame classification
grep -o 'read error: websocket: close [0-9]*' sup.log | sort | uniq -c   # M4 close codes
```

**Cells (each varies ONE knob family, keeping the others fixed)**:

| cell | config | server | isolates |
|---|---|---|---|
| B0 | `{"client":{"server":"ws://127.0.0.1:7799"}}` (the § E1 repro) | `--e2e=false` | baseline: must reproduce M1 ≫ 1 |
| B1 | B0 + `"e2e_enabled": false` | `--e2e=false` | E2E posture mismatch (posture default-ON at main.go:422 vs server `--e2e=false`) |
| B2 | B0 | `--e2e=true` (with key material configured, as the operator would run it) | the same posture axis from the other side |
| B3 | B0 but started via `probe-client --config` (same JSON, flat `server`) instead of supervisor | `--e2e=false` | entrypoint-only difference: if B3 settles (expected — C1 measured a stable loop for probe-client), the difference is in the supervisor→factory payload, not the network |
| B4 | B0 with `name` set (not empty) | `--e2e=false` | whether the registration identity/name path is involved |
| B5 | B0 with `permissions: "full"` | `--e2e=false` | whether the factory's permission default changes the registration answer |

**Timing measurement for the zero-delay-redial axis** (no conclusion, just the distribution):
for each `Connected.` line, compute the gap to the next `read error`/`Disconnected` line with
`awk` on the timestamps; report p50/p95 and the max dials/s in 1 s buckets. Compare B0 against a
`probe-client` run. KI-1 (agent.go:656-662, zero delay before the first redial) predicts a bimodal
gap; a registration refusal predicts a fixed handshake-length gap. **Report the numbers, not the
label.**

**Instrumentation (read-only, in a test, not shipped)**: a `wsproxy` that logs the first 4 frames in
each direction (type and length only) between the supervisor's connect mode and the server; run for
1 s. Output answers "is an `agent_info` frame ever sent, and does the server answer with an error
frame or a bare close?" without touching product code.

**Decision table** (which cell moves M1 by >100× decides the next unit's target; none is asserted now):

| if | then the next unit's scope is |
|---|---|
| B1 ≪ B0 (M1 drops when the payload pins `e2e_enabled:false`) | the supervisor factory's E2E default + the two wrappers' missing `e2e_enabled` passthrough (A30) |
| B3 ≪ B0 with identical frames | the payload→`agent.Config` construction in the factory (main.go:382-424) |
| B4 or B5 moves M1 | the registration frame identity/permissions path |
| no cell moves M1 | the storm is server-side (M3 is the same in every cell) or KI-1; measure the dial timing distribution next |

This cell list is the design's deliverable for the open item; P32-03 verifies only that it names no
cause and covers the three candidate explanations the findings left open (E2E posture; factory
registration frame; zero-delay redial KI-1).

---

## 9. Clause 9 — back-compat proof cell (one unchanged old config)

Config (byte-identical to the one C1 measured, reconstructed from P32-01 §C1):

```json
{"server":"ws://127.0.0.1:7799","token":"testtok","name":"p32-agent",
 "backoffMin":"1s","backoffMax":"8s","maxRetries":0,"e2e_enabled":false}
```

Cell (run after P32-04..07; the same script is the milestone's back-compat cell):

```bash
cd /opt/data/workspace-operative/probe
go build -o /tmp/p32/probe-server ./cmd/probe-server && go build -o /tmp/p32/probe-client ./cmd/probe
/tmp/p32/probe-server --addr 127.0.0.1:7799 --token testtok --e2e=false --registry /tmp/p32/reg.json \
  --operator-db /tmp/p32/op.json --files-dir /tmp/p32/files > /tmp/p32/srv.log 2>&1 &
SRV=$!; sleep 1
/tmp/p32/probe-client --config /tmp/p32/clientA.json > /tmp/p32/clientA.log 2>&1 &
CLI=$!; sleep 3
kill -9 $SRV; sleep 12
/tmp/p32/probe-server --addr 127.0.0.1:7799 --token testtok --e2e=false --registry /tmp/p32/reg.json \
  --operator-db /tmp/p32/op.json --files-dir /tmp/p32/files >> /tmp/p32/srv.log 2>&1 &
sleep 12; kill $CLI
```

Assertions (each an `exit 0` grep, and the design is WRONG if any fails):

```bash
grep -q "Connected\." /tmp/p32/clientA.log                              # connected at start
grep -q "read error: websocket: close 1006" /tmp/p32/clientA.log        # drop observed
grep -q "Disconnected, reconnecting\.\.\." /tmp/p32/clientA.log         # existing reconnect path
grep -q "Connection failed (attempt 1)" /tmp/p32/clientA.log            # existing backoff path
grep -q "Connected\." /tmp/p32/clientA.log                              # reconnected after restart
grep -c "Connect candidates:" /tmp/p32/clientA.log                      # → 0
grep -c "\[failover\]" /tmp/p32/clientA.log                             # → 0
grep -c "agent connected" /tmp/p32/srv.log                              # ≥ 2 (initial + reconnect), same name
grep -q '"revocation_state"' /tmp/p32/status.json                       # → ABSENT (omitempty, no hop)
```

Plus the in-repo gate that the legacy path did not change shape:

```bash
go test ./internal/agent -run 'P2803|P1904|P19R1' -count=1        # exit 0
go test ./internal/agent -count=1                                  # the 16 URL-literal tests compile and pass, unedited
```

**Design is WRONG if** a single-`server` config emits any `[failover]`/`Connect candidates:` line,
if its reconnect timing changes (first redial immediate, backoff after a failed dial — C1 measured
1.38 → 2.02 → 5.92 s with `backoffMax 8s`), or if the existing refusal tests need editing to pass.

---

## 10. Failure paths (designed before the success path — per component)

| component | failure | what happens |
|---|---|---|
| `ResolveTargets` | malformed `servers[]` (empty url, conflicting pin, mixed pins, ambiguous alias) | entrypoint prints `Error: <named cause>` and exits 1 **before any dial**; the factory returns the error so `probe connect` start fails loudly in the supervisor log |
| walk advance | transport failure on candidate i | immediate dial of candidate i+1; one `[failover]` line; after a full pass with no success → backoff (existing `computeBackoff`) — no spin (KI-1 on the hop path is bounded by one pass per backoff step) |
| refusal (dial 401, frame `FORWARD_*`/`E2E_*`, sealed) | policy | walk does NOT advance; existing path runs unchanged (401: 5 → exit 1; frame: backoff, 30s floor when terminal; `require` seal: exit) |
| pin | missing/invalid/mismatch | `SealedRefusal{PEER_SEC_REQUIRED}` → policy → no advance; `require` exits; `dual` may fall back plaintext **on that candidate only** |
| hop after revocation | unconfirmed propagation | session marked `revocation_state=unconfirmed` in log + status record; `strict` knob refuses the hop |
| supervisor payload | a future struct copy drops `servers` | structurally prevented (one `connectModePayload`); `TestP32_06_SupervisorPayloadRoundTrip` fails if it regresses |
| status file | write failure | logged, agent keeps running (unchanged, statusfile.go:71-75) |
| `handleReconfigure` (multi-target) | new URL arrives while a list is in force | list collapses to that one URL, `servers` key and pins deleted from the file (D-5), visible log line; sealed `require` then fails closed rather than verifying a foreign pin |

---

## 11. Decision log

- **D-1** One `ServerTarget` type in `internal/agent/targets.go`; all six schemas embed it.
  *Why*: six copies of `json:"server"` is the measured drift surface (findings "Count corrections").
  *Cost*: `cmd/probe*` now imports `internal/agent` for a config type — already imported.
- **D-2** `ResolveTargets` is the only normaliser; legacy branch is rule 1 and has no other rules.
  *Why*: clause 1's "exactly as today" needs a single readable path. *Cost*: `/ws` rule exists in
  five places (four legacy + `NormalizeWSURL`); the four legacy ones are untouched so their diff is zero.
- **D-3** Classification is by error type/wire code, never by string matching; TLS verify failure is
  policy, not transport. *Why*: a cert you cannot verify is a trust verdict; hopping would make a
  misconfigured CA look like an outage. *Cost*: an operator with one bad-CA candidate gets a refusal
  rather than a silent failover — intended.
- **D-4** `MaxRetries` counts failed candidate dials (so with N>1 a config can exhaust N retries
  faster in wall-clock); attempt counter/backoff unchanged. *Why*: one counter, no new knob. *Cost*:
  documented widening, only visible with N>1.
- **D-5** Reconfigure collapses a multi-target list to the new URL and clears the pins/servers key;
  single-target reconfigure is untouched. *Why*: KI-6 (two sources of truth) and clause 3 (a pin names
  one server's K1). *Cost*: a sealed agent moved by reconfigure must be re-pinned by the operator.
- **D-6** Clause 4 ships the degraded state, not a gate. *Why*: no agent-facing revocation fence at
  a342b9a (`grep -i revoke internal/agent` → 0). *Cost*: an agent that hopped can be served by a peer
  that has not yet applied a propagated revocation; it says so rather than hiding it. `strict` is the
  knob for operators who want no-hop instead.
- **D-7** Builder (`generateConfigB64`, builder.go:380-407) is not extended. *Why*: `BuildConfig` has
  one `ServerURL`; a multi-target build needs a schema+validate+UI change, and B11 already records
  that the builder cannot emit a pin at all. *Cost*: embedded agents still carry one target in P32.
- **D-8** E2E default at main.go:422 unchanged; the storm is measured, not fixed. *Why*: brief +
  findings; a posture change is a behaviour change under an unproven observation.
- **D-9** Re-entry after a drop is index `(i+1) % len` — the next candidate, not index 0. *Why*: one
  arithmetic rule, and with two candidates next-from-1 is 0 anyway; the relay's "from the top"
  (relay.go:366-369) is the wrap case. *Cost*: with 3+ candidates a drop walks forward through the
  list before returning to 0 — logged each time, never silent.

---

## 12. Future projections (1 month / 6 months / 1 year)

**1 month.** Two servers, `servers[]` in `probe-client` and `probe connect` configs, pins per entry.
The hop line is in the pilot's logs; the status file shows `active_server`/`failover_hops`. The
supervisor storm has a measured cause from §8 and (separately) a fix. The builder is still
single-target (D-7), so embedded binaries are the one surface without failover — expect the first
operator question to be "why does my built agent not fail over?"

**6 months.** The revocation fence lands server-side (a deny-list digest/epoch on the agent's
admission answer); `failover_revocation` gains `"fenced"` — a candidate whose fence is behind the
agent's floor is refused, and the degraded state becomes a transient instead of a terminal label.
`AgentSecMinter` and per-candidate pins are used by real multi-server sealed deployments, which
means `Builder` needs per-candidate material (B11/A18) or the embedded path stays the weak one.
With 3+ candidates, the re-entry rule (D-9) will produce hops back onto a recovering primary; if
operators dislike it, a `failover_order` knob (`cyclic` | `sticky`) is the seam — the walk's index
arithmetic is the only thing that changes.

**1 year.** Multi-server is the default shape; single `server` is a deprecated alias with an
unchanged code path (rule 1 of `ResolveTargets`) and can be removed only with a breaking change —
so it stays. The natural next pressure is per-candidate *token* material (today one token for all
servers) and per-candidate posture, both of which fit the same `ServerTarget` struct without a new
schema. If the revocation fence lands, the degraded state's consumers (status readers, operator UI)
must not treat `unconfirmed` as permanent — the state field survives, its values grow.

---

## 13. Knobs and config surface (what an operator can set without code)

| key | location | default | effect |
|---|---|---|---|
| `server` | all six schemas | — | legacy single target; unchanged semantics |
| `servers` | all six schemas (+ supervisor payload) | absent | ordered `[{url,pin}]`; `servers` wins only when it agrees with `server` |
| `servers[i].pin` | per candidate | absent (all-or-none per list) | K1 for that candidate only |
| `agent_sec_server_pin` | connect.go:55, probe-client:167 | — | single-`server` form only; rejected when `servers[]` is set |
| `agent_sec` / `agent_sec_minter` | unified schema config.go:53-74 + supervisor payload (new) | "" (off) | posture; the pin is inert without it |
| `failover_revocation` | all schemas + payload | `degraded` | `strict` = never hop without a propagation proof (no hop at this sha) |
| `backoffMin` / `backoffMax` | unchanged | 1s / 60s | one pass through the candidate list per backoff step |

---

## 14. Open items (explicitly NOT decided here)

1. The supervisor 1006 storm — UNPROVEN; §8 measures, this design asserts no cause, and D-8 keeps
   the E2E default untouched.
2. `config_path.go` / embedded config disagreement (KI-5) — the config path a canary receives can
   name a file the process is not running (findings §D1). Untouched: it is orthogonal to targets and
   fixing it changes the canary handoff.
3. Builder-side multi-target + embedded pins (A18/B11) — out of scope (D-7).
4. `dual` posture's plaintext fallback on a **pinned** candidate: this design keeps today's
   per-candidate fallback (agent_sec.go:690-702) and forbids only the *cross-candidate* borrow. If
   the reviewer reads clause 3's "must not downgrade" as "a pinned candidate must never go plaintext
   in dual either", the change is one guard in `openSealed` (refuse when `activeTarget().Pin != ""`)
   — flagged here rather than silently chosen.

---

## 15. Commands run while writing this document (exit codes)

```
git rev-parse HEAD                                  → a342b9a2ec2d1852529b45020506886074ff8177 (main, clean)
grep -n 'json:"server"' (cmd, internal, non-test)  → 6 sites (connect.go:31, probe-client:138, config.go:54, main.go:141,284,383)
grep -c 'json:"servers"' non-test                  → 1 (internal/server/servers.go:246)
grep -c '"servers"' non-test                       → 3 (servers.go:246, openapi.go:541, …)
grep -n 'json:"agent_sec_server_pin"'              → 2 (connect.go:55, probe-client:167)
grep -c 'AgentSec' cmd/probe/config.go             → 0
grep -n 'func isUnauthorizedDialErr'               → agent.go:2156
grep -n 'protocol.Dial(a.cfg.URL'                  → agent.go:543
grep -n 'func policyRefusalLine'                   → agent.go:957
grep -n 'func (a *Agent) takePolicyRefused'        → agent.go:986
grep -n 'func (a *Agent) serverPin'                → agent_sec.go:278
grep -n 'session.Verify(pin'                       → agent_sec.go:487
grep -n 'if ref, ok := err.(\*ForwardRefusal)'     → relay.go:393
grep -rn -i 'revoke' internal/agent --include=*.go → 0 non-test hits
grep -n 'RefusalAgentRevoked' internal/server/server_ws.go → 481, 483
sed -n '140,146p' cmd/probe/main.go                → wrapper 1: 6 fields, no Servers/AgentSec
```
