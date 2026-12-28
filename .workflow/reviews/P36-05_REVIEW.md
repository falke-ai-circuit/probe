VERDICT PASS P36-04 (internal/server/p3604_realpeer_test.go) bacad43 build=0 vet=0 gate-on 2 PASS/0 FAIL gate-off 2 SKIP loopback 16 PASS/0 FAIL

# P36-05 — GATE of P36-04 (COMMS TESTS ON A REAL PEER — dietpi-arr)

```
unit: P36-05
workflow: wf_probe1
milestone: P36
owner: reviewer=COMMS-TESTS-REAL-PEER-GATE
reviewed_by: reviewer
verdict: PASS
verdict_sha_of_head: bacad43e0ce2efb939e99ac505f659fd7b53d613
graded sha: bacad43e0ce2efb939e99ac505f659fd7b53d613 (origin/main = bacad43, worktree clean)
child artefact: /opt/data/tmp/probe123/P36/P36-04_COMMS_TESTS_DIETPI.md (6997 B)
repo: /opt/data/workspace-operative/probe (branch main)
toolchain: GOROOT=/opt/data/sdk/go1.23.12 GOFLAGS=-mod=vendor GOTOOLCHAIN=local
measured: 2026-12-28
logs: /opt/data/tmp/probe123/P36/p3605_{build,vet,gateoff,gateon1,gateon2,neg_port,neg_tok,neg_loop,neg_agent,loop}.log
```

SHAPE: `SHAPE none` — test-only file `internal/server/p3604_realpeer_test.go` (+241, no product code): local helpers `p3604Settings`/`p3604Do`/`p3604EnvOr`, no existing symbol changed (`git show --numstat bacad43` → 1 file, 241/0).

## What the gate asked, and what I measured

Gate: the test log shows a real connection to dietpi-arr AND a refusal to pass when the peer is absent.

### 1. Gate ON — I ran the cells myself (`PROBE_REALPEER=1`, default endpoints, token from the default operator-token file; token never printed)

```
$ PROBE_REALPEER=1 go test ./internal/server -run 'TestP36_04_' -count=1 -v      EXIT=0
p3604_realpeer_test.go:146: client<->server peer=dietpi-arr host=http://139.99.209.235:7701 agent_id=dietpi-arr version=1.20.13 os=linux arch=arm64 mode=outbound status=active last_heartbeat=2026-12-28T03:00:39Z
p3604_realpeer_test.go:182: client<->server round-trip peer=dietpi-arr host=http://139.99.209.235:7701 http=200 exit_code=0 principal=dietpi elapsed=284ms stdout="p36-04-roundtrip-1798426845286066861"
--- PASS: TestP36_04_ClientServerRealPeerDietpi (0.30s)
p3604_realpeer_test.go:208: server<->server /health peer=dietpi-arr host=http://100.73.49.63:7702 http=200 status=ok server_version=v1.20.13 uptime_seconds=102898
p3604_realpeer_test.go:233: server<->server API round-trip peer=dietpi-arr host=http://100.73.49.63:7702 endpoint=/api/v1/agents http=200 ok=true rows=0
--- PASS: TestP36_04_ServerServerRealPeerDietpi (0.78s)
ok  github.com/falke-ai-circuit/probe/internal/server 1.087s
```

Against the child's quote (artefact §2): same peer row (`dietpi-arr`, `1.20.13`, `linux`, `arm64`, `outbound`, `active`), same shapes; heartbeat advanced `01:31:57Z → 03:00:39Z` and uptime `97577 → 102898` (+5321 s ≈ the 88 min between runs) — the peer is live and time moved, not a replayed capture.

### 2. Marker is per run, not a constant

- Source: `p3604_realpeer_test.go:159` `marker := fmt.Sprintf("p36-04-roundtrip-%d", time.Now().UnixNano())`, command `echo <marker>` posted to `/api/v1/agents/dietpi-arr/exec`, checked by `strings.Contains(stdout, marker)` (:187).
- My two runs gave `p36-04-roundtrip-1798426845286066861` and `p36-04-roundtrip-1798426848278858505`; the child's was `…1798421521476111042` — three distinct markers. A cached or stubbed reply cannot carry a value minted after the request; the marker is in `stdout` with `exit_code=0`, `http=200`, `principal=dietpi`.

### 3. Gate OFF — default build/test

```
$ go test ./internal/server -run 'TestP36_04_' -count=1 -v            EXIT=0
--- SKIP: TestP36_04_ClientServerRealPeerDietpi (0.00s)
--- SKIP: TestP36_04_ServerServerRealPeerDietpi (0.00s)
ok  github.com/falke-ai-circuit/probe/internal/server 0.004s           (2 SKIP, package green)
```

### 4. Gate ON refuses to pass when the peer is absent — I ran four negative cases

```
(a) bad port:   PROBE_REALPEER=1 PROBE_REALPEER_DIETPI=http://100.73.49.63:7999
    p3604_realpeer_test.go:198: GET http://100.73.49.63:7999/health: peer unreachable (real-peer leg fails, never skips once PROBE_REALPEER=1): Get "http://100.73.49.63:7999/health": dial tcp 100.73.49.63:7999: connect: connection refused
    --- FAIL: TestP36_04_ServerServerRealPeerDietpi        EXIT=1
(b) token gone: PROBE_REALPEER=1 PROBE_REALPEER_TOKEN_FILE=/nonexistent
    p3604_realpeer_test.go:115: real-peer leg: operator token unavailable (/nonexistent): open /nonexistent: no such file or directory — set PROBE_REALPEER_TOKEN or fix PROBE_REALPEER_TOKEN_FILE
    --- FAIL: TestP36_04_ClientServerRealPeerDietpi        EXIT=1
(c) loopback:   PROBE_REALPEER=1 PROBE_REALPEER_OVH=http://127.0.0.1:7701
    p3604_realpeer_test.go:115: real-peer leg: ovh endpoint http://127.0.0.1:7701 is loopback — the real-peer leg must name dietpi-arr
    --- FAIL: both legs                                   EXIT=1
(d) missing agent (my own addition — the child listed the branch but no live run):
    PROBE_REALPEER=1 PROBE_REALPEER_OVH=http://100.73.49.63:7702 (the real arm64 server, registry empty)
    p3604_realpeer_test.go:154: agent "dietpi-arr" not registered on http://100.73.49.63:7702 (agents: {"ok":true,"data":[]}
    --- FAIL: TestP36_04_ClientServerRealPeerDietpi       EXIT=1
```

Every gate-ON miss is `t.Fatalf`, none falls back to `t.Skip` (`p3604Settings` skips only when `os.Getenv("PROBE_REALPEER") == ""`, :50).

### 5. Loopback fast leg retained

- `git show --numstat bacad43` → `241 0 internal/server/p3604_realpeer_test.go` only; no existing test file touched.
- `go test ./internal/server -run 'TestP3121_|TestP3017_|TestP3140_' -count=1 -v` → `16 PASS / 0 FAIL`, `ok 12.388s` (matches the child's 16).
- `go build ./...` → 0; `go vet ./...` → 0; `gofmt -l internal/server/p3604_realpeer_test.go` → empty.
- Token hygiene: the test never formats the token (`token` appears only in the Authorization header, :94, and never in a log line); my logs carry no token bytes.

### 6. Code reading against the claim list

- `p3604Settings` (:48-81): gate skip; `PROBE_REALPEER_TOKEN` else `PROBE_REALPEER_TOKEN_FILE` (default `/opt/data/projects/ANCHOR/.secrets/probe_operator_token`); empty token fails; both endpoints URL-parsed and rejected if loopback (`127.0.0.1`/`localhost`/`::1`).
- Client<->server leg: `GET /api/v1/agents` with bearer token, requires 200 + `ok:true`; finds row by `agent_id` or `name`; `arch != "arm64"` is `t.Errorf`; missing row is `t.Fatalf` on the raw body; `POST /api/v1/agents/dietpi-arr/exec` with `{"command":"echo <marker>"}`, requires 200, `ok:true`, `exit_code==0`, marker in stdout.
- Server<->server leg: `GET /health` requires 200, `status=="ok"`, non-empty `server_version`, `uptime_seconds>0`; `GET /api/v1/agents` accepts 200 (`ok:true`, `data` array) or a typed 401/403 — documented in the artefact §1 and §6 (§6 calls the peer auth-optional, tokenless 200 observed: `rows=0`).

## Findings

None blocking. The gate holds on my own commands at bacad43: real connection to dietpi-arr (agent row from the live OVH server + per-run marker echoed by the arm64 agent; arm64 server /health with version and uptime that moved between runs) and refusal to pass when the peer is absent (four negative runs, all `FAIL`, exit 1, zero skips).

## Notes (non-blocking)

- N1 — two negative-case quotes in the child artefact are abridged, not verbatim: §4(a) drops the `Get "http://…": ` wrapper Go prints inside the client error, §4(b) drops `open ` and the repeated path. My runs reproduce the same test, same line, same message and same exit; only the quoted text is shortened. (Logs: `p3605_neg_port.log`, `p3605_neg_tok.log`.)
- N2 — the gate is presence-based, not value-based: `PROBE_REALPEER=0` still turns the gate ON (`os.Getenv(...) == ""` at :50). It fails loud rather than silently skipping, so not a defect; worth stating in the unit brief so an operator does not assume `=0` opts out.
- N3 — the missing-agent branch has no env knob for the agent name (`p3604DietpiAgent` const); I reached it through the real arm64 server's empty registry (case (d)). If P36-04 is ever meant to run against a differently named agent, the knob would be needed.
- N4 — the server<->server `/api/v1/agents` leg passes on a 401/403 as well as a 200; in my runs the arm64 peer returned `200 ok=true rows=0`, so the "authenticated variant" the child mentions in §6 is unexercised on the peer (its registry is empty and auth is off there). Not a gate item — only the shapes in the brief were asked.

## VERDICT

**PASS** — gate-ON 2 PASS / 0 FAIL on my run (live agent row `dietpi-arr` arm64 + per-run marker in exec stdout; arm64 server `/health` 200 with `server_version=v1.20.13`, `uptime_seconds=102898`); gate-OFF 2 SKIP, package ok; four gate-ON negative cases all FAIL (exit 1) — unreachable port, missing token file, loopback endpoint, missing agent; loopback legs 16 PASS / 0 FAIL; only the new test file changed (+241/0); build=0, vet=0, gofmt clean. Open: N1 quotes abridged (cosmetic); N2 `PROBE_REALPEER=0` counts as ON.

P36-05 PASS — /opt/data/tmp/probe123/P36/P36-05_REVIEW.md · sha bacad43 · suite build=0 vet=0, gate-on 2 PASS/0 FAIL, gate-off 2 SKIP, loopback 16 PASS/0 FAIL, negatives 4/4 FAIL exit 1, gofmt clean · open: N1 abridged negative-case quotes; N2 PROBE_REALPEER=0 == gate ON
