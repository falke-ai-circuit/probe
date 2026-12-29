# P38-01A — gorproxmox transport: connect, 45 s self-close, no route

```
unit: P38-01A
workflow: wf_probe1
milestone: P38 DIAGNOSIS (READ-ONLY, no code change)
owner: analyst=analyst
date: 2026-12-29
head: dd71a1eff571eee1874ab3eea19d118956d90fc4
repo: /opt/data/workspace-operative/probe (branch main)
reviewed_by: pending
verdict: NEEDS-REVIEW
verdict_sha_of_head: dd71a1e
```

Measured substrate: OVH host `falke-ovh`, CT100 `10.10.10.100`, docker container
`defdde83a1f2` = `operator-op01-probe-1-v12014` (v1.20.14, `--e2e=true`, started 2026-12-27
20:48:51Z, now `Exited (2)`), and `889fea1b1d9e` = `operator-op01-probe-1-v12014-e2eoff`
(v1.20.14, `--e2e=false`, started 2026-12-29 11:47:07Z, running, `0.0.0.0:7701->7701/tcp`).
All log lines below are quoted verbatim from `docker logs <id>` on CT100.

---

## 1. Root cause

**The agent wedges (answers no ping, no command step) and then closes its own socket on its
own ping-timeout — the server only ever sees the resulting `1006 unexpected EOF`.**

Proven chain, each link with its substrate:

**R1 — gorproxmox runs agent v1.20.11 against a v1.20.14 server, sealed, E2E on.**
`registry.json`: `version 1.20.11`, `connected_at 2026-12-04T12:19:54Z`,
`last_heartbeat 2026-12-29T11:46:01Z`, `ping_timeouts 768`, `reconnects 179`,
`dispatchable false`, `liveness_source registry-only`, `stale_reason no_transport`.
The server accepts its connect (E2E gate does not refuse it):

```
2026/12/29 09:11:08 [identity] minted id gorproxmox for agent gorproxmox recorded: path=/data/runtime/agent_identities.json
2026/12/29 09:11:08 [server] agent connected: gorproxmox (linux/amd64, mode=outbound, protocol=2)
2026/12/29 11:03:43 [server] agent connected: gorproxmox (linux/amd64, mode=outbound, protocol=2)
```

**R2 — it then dies with `close 1006` 28–135 s later; the two cleanest cases are exactly 45.0 s.**

```
2026/12/29 09:11:36 [server] read error from gorproxmox: websocket: close 1006 (abnormal closure): unexpected EOF
2026/12/29 09:11:36 [server] agent disconnected: gorproxmox
2026/12/29 11:04:39 [server] read error from gorproxmox: websocket: close 1006 (abnormal closure): unexpected EOF
2026/12/29 11:04:39 [server] agent disconnected: gorproxmox
```

Connect→disconnect durations over the container's life (34 connects, 33 disconnects,
12-27 20:49:02 → 12-29 11:03:43; parsed from the log by timestamp):
`28.0` (09:11:08), `56.0` (11:03:43), `46.0` (07:48:34), `80.0` (07:48:00), `45.0` (12-28
06:23:04), `45.0` (12-28 06:23:50), `133.0` (09:07:15), `390.0`, `404.0`, `465.0`, `1024.0`, …
— a tail of short failing sessions, not one steady connect.

**R3 — while "connected" the agent answers no ping and no flow step.**

```
2026/12/29 08:54:22 [ping-probe] gorproxmox: no pong: agent did not answer ping within 5s
2026/12/29 09:10:41 [ping-probe] gorproxmox: no pong: agent did not answer ping within 5s
2026/12/29 09:05:01 [registry] agent gorproxmox did not answer 33 consecutive pings — marked stale
2026/12/29 11:04:56 [flows] run aef135102bdf10f69e43085f9b027e96 failed: step stat: agent gorproxmox has no route: not in the direct conn-map and no relay channel carries it; registered (status=active), no live ws connection, last seen 9s ago
2026/12/29 09:11:26 [flows] run 43020cef65e3aa95ea3726786e4836bf failed: step stat: agent did not respond within 2m0s (timed out)
```

Counted in the e2e container log: `128` `[ping-probe] gorproxmox: no pong` lines (65 on
12-28, 63 on 12-29). A ping probe that DOES get its pong leaves no line — the 40 s gap
between 09:11:01 and 09:11:41 covers a probe at 09:11:21 that succeeded while the agent was
up (connect 09:11:08, drop 09:11:36) — so the wedge happens **inside** a connection, not at
its start.

**R4 — the 45.0 s is the agent's own liveness loop, in v1.20.11 code.**

`git show v1.20.11:internal/agent/agent.go`:
- `:28-29` `pingInterval = 15 * time.Second`, `missThreshold = 3`
- `:741` `pingTicker := time.NewTicker(pingInterval)`
- `:823-825` `a.pingMisses++; if a.pingMisses >= missThreshold { log.Printf("ping timeout (%d misses), closing", a.pingMisses) ... }` → the connection exits → the server's read loop logs `close 1006 … unexpected EOF`.

3 × 15 s = 45.0 s, the exact two durations measured at 12-28 06:23. Same constants at HEAD
(`internal/agent/agent.go:28-29`).

**R5 — the agent's read loop is single-threaded; a slow handler stops the pong.**

`git show v1.20.11:internal/agent/agent.go:812` → `a.handleCommand(conn, env)` is called
inline inside the read goroutine (no `go`, no queue). Same at HEAD:
`internal/agent/agent.go:962`. And `handleAgentUpdate` does a bare `http.Get` with no
timeout — `git show v1.20.11:internal/agent/agent_update.go:64`
(`resp, err := http.Get(params.DownloadURL)`), same at HEAD
(`internal/agent/agent_update.go:64`). Any handler that blocks longer than 3 ping ticks
(>45 s) closes the socket by R4.

**R6 — the in-window blocker is NOT the agent_update loop (that assumption is disproved).**

The server sent **zero** `agent_update` messages before 11:15:52. All 142 `[update]` lines in
the e2e container are 2026-12-29 and the first is:

```
2026/12/29 11:15:52 [update] sending agent_update to gorproxmox: version=, file=build-f4d3ea0e-d025-48cc-81d0-ca65300d9cd7_gorproxmox-1218, hash=ecabdb7f901e11f3, ws_path=""
```

The three drops above (09:09:28, 09:11:36, 11:04:39) all precede the first `[update]` by
≥11 min, and there were 0 `[update]` lines on 12-28 while the same wedging was already
happening. So the update loop is a **second, later** problem (see §3), not the cause of the
transports dying.

**R7 [INFERRED] — the in-window blocker is the 60 s flow, not measurable from the server side.**

`/data/runtime/flows.json` holds one flow: `0fcab13108ff3b5a3767a5f2820505ac`
`gorproxmox-usercommand-tracker`, enabled, `interval_seconds 60`, steps `fs_stat` + `fs_read`
of `/root/.bash_history` (limit 8192). `fsStatDeadline` / `fsReadDeadline` are 30 s in
v1.20.11 (`agent.go:60,63`), i.e. one blocked `fs_stat`/`fs_read` can hold the read loop for
30 s — enough for a third 15 s ping tick to fire and close the socket per R4.
That a flow step is what blocks is corroborated by the flow timeouts (R3), but the exact
blocked call is **not directly observable from the server side** — agent-side logs on the
Gorizia host were not read. This is the open item (§6).
`NOT CHECKED: gorproxmox agent process log (agent-side stdout) → the specific blocking call inside the agent`

---

## 2. Who produces the 37/30 s plaintext refusals — not gorproxmox

The e2e container's refusal stream is a **separate, revoked client** behind the same site Egress.

```
2026/12/29 11:03:59 [server] e2e: refusing plaintext agent hello (posture on) — E2E_KEY_REQUIRED remote=10.10.10.1:55204
2026/12/29 11:03:59 [server] e2e: refused 37 plaintext hello(s) since last report (throttled log only; every one was refused and closed, last remote=10.10.10.1:39346)
```

Refusal shape: `internal/server/refusal_log.go:169`, throttle window
`refusal_log.go:142-144` (30 s / 8 lines), called from `internal/server/server_ws.go:262`.

Source: all of it comes through the site SNAT (P33-01). `conntrack -L -p tcp | grep dport=7701`
on `falke-ovh` (two samples): `312`/`313` rows `src=94.250.181.36`, `58`/`59` rows
`src=128.140.61.103` (the Hetzner VPS), `5`/`6` rows `src=100.116.46.18` (tailnet).
`94.250.181.36` = `srv-94-250-181-36.static.a1.hr`, Delnice HR, AS12810 A1 Hrvatska — one
site egress IP, 368 `TIME_WAIT` rows; the shape is a fast reconnect loop from the site.

When the same server was restarted **with `--e2e=false` at 11:47:07Z** the same plaintext
attempts are named instead of refused by the gate:

```
2026/12/29 11:47:37 [server] server: revoked agent P15-02-linux-canary attempted to connect — rejecting (FORWARD_AGENT_REVOKED)
2026/12/29 11:47:32 [server] expected relay registration on channel 0, got channel 1122016636
```

Counts in the e2e-off container (11:47 → now, 55 min): `913` revoked-agent lines,
`6886` `expected relay registration on channel 0, got channel <N>` lines, **`0` `agent
connected` lines**. So:

- the plaintext flood is the **revoked canary agent `P15-02-linux-canary`** (plus a second
  binary-frame client) at the site — under `--e2e=true` the E2E gate refuses the text
  hello before the revoke check ever runs (0 revoked-agent lines in the e2e container; that
  is why the flood shows up only as a refusal count);
- a sealed agent (gorproxmox) connecting to the **current** `--e2e=false` container is
  treated as a relay registration and rejected (`expected relay registration on channel 0`),
  so the e2e-off state is **not a working fallback** for gorproxmox — the 11:47 posture
  switch turned a sealed accept into a sealed reject.

The flood does not kill gorproxmox's connection: the refusal path is pre-registration
(`server_ws.go:262`) and the sealed connect is accepted (R1).

---

## 3. The `version=` loop — caller omission, not the killer

```
2026/12/29 12:03:20 [update] sending agent_update to gorproxmox: version=, file=build-...
2026/12/29 12:03:20 [update] forward agent_update to gorproxmox failed: agent gorproxmox has no route: not in the direct conn-map and no relay channel carries it; registered (status=inactive), no live ws connection, last seen 18m ago
```

`version=` is `params.Version` (the request-body field, `internal/server/server_update.go:111`)
logged at `server_update.go:256`. `handleAgentUpdate` validates
`build_id|binary_path|ws_remote_path` (`server_update.go:118-121`) but never `version`, so an
API caller that posts `{"build_id": ...}` with no version gets `version=` in the log forever.
Log-only; no code path branches on it.

It would not fix transport even if delivered:
- the builder's agent config carries **no** E2E fields — `internal/server/builder.go`
  `generateConfigB64` emits `server, token, name, mode, permissions, capabilities[, ca_pem]`
  and never `agent_sec*`, so a builder-produced agent dials **plaintext** and is refused by
  `--e2e=true` with `E2E_KEY_REQUIRED` before registration (`server_ws.go:262`);
- the download URL is built from the request host — `server_update.go:41-52`
  `http://%s/download/%s?token=%s`, and the audit row and `[update]` lines show the
  `http://10.10.10.100:7701/download/...` form, unreachable from the site;
- `http.Get` has no timeout (`agent_update.go:64`) — even a reachable-but-hanging download
  would wedge the read loop the same way (R5).

The built artifact v1.20.14 already exists and is `status complete`:
`build-0eb17c94-a2bb-482b-82d1-cc55e250afdb`, name `gorproxmox-443`, sha256
`4f1a9b19199e7a3c20b999f7a1d93a4bd5f4ce2a5f3963f4aaff06d282db0f66`, 12135678 B, binary
`/data/runtime/builds/build-0eb17c94-a2bb-482b-82d1-cc55e250afdb_gorproxmox-443`.

---

## 4. Smallest correct fix (candidate(s), not applied)

**F1 — code, the root cause proper (agent, HEAD):**
`internal/agent/agent.go:962` — `a.handleCommand(conn, env)` runs inline in the read
goroutine; a handler that blocks longer than 3 ping ticks closes the socket (R4/R5).
Fix: do not let a slow command stop the liveness loop (dispatch handlers off the read
goroutine, or bound every handler with a deadline that is < `3 × pingInterval`).
Paired: `internal/agent/agent_update.go:64` `http.Get` needs a bounded client
(`&http.Client{Timeout: ...}`).
(At v1.20.11 the same lines are `internal/agent/agent.go:812` and
`agent_update.go:64`.)

**F2 — code, the wedging flow (server data):** the flow `0fcab131…` runs `fs_stat` +
`fs_read` of `/root/.bash_history` every 60 s with a 30 s per-call deadline
(`agent.go:60,63`) — larger than the agent's 45 s liveness budget when it lands at the
wrong phase. Bound the flow's per-call deadline below `3 × pingInterval`.

**F3 — operational, restores transport today without touching posture:** this needs the
Gorizia host — no server-side path exists because the agent is unreachable (`no route`).
On the Gorizia host (`172.16.120.51`) the agent must be restarted from the **v1.20.14
binary** with its **existing config** (the one that carries `agent_sec` and the server
pin — the only config that connects sealed):
- artifact source on CT100:
  `/data/runtime/builds/build-0eb17c94-a2bb-482b-82d1-cc55e250afdb_gorproxmox-443`
  (sha256 `4f1a9b19199e7a3c20b999f7a1d93a4bd5f4ce2a5f3963f4aaff06d282db0f66`, 12135678 B)
- it must be copied to the host out-of-band (the server's `/download` URL is on
  `10.10.10.100`, not reachable from the site) and installed over the running v1.20.11
  agent path, then the agent restarted with the same config file (keep `agent_sec`).
- **owner: operator** — this container cannot reach the Gorizia host; no tunnel, no host
  access, no code deploy is performed here.
- Do not run the builder-embedded config: `generateConfigB64` has no E2E fields (§3).

**F4 — stop the second problem:** the operator API caller that posts `agent_update` every
8–10 s should be stopped (it can never land while `no route`, and once a route returns it
would deliver a plaintext-config agent per §3). No server change required.

**Not done on purpose:** no e2e posture change, no per-agent plaintext exemption. Checked:
`docs/SECURITY.md:42,51,54,66` (`E2E_KEY_REQUIRED` typed refusal; answers the upgrade
before any inbound frame; keyless hop must name a channel it cannot read) — no exemption
text; `grep -in "exempt" docs/*.md` → 0 hits; `/opt/data/tmp/probe123/P33/P33_02.md` →
no per-agent plaintext exemption appears (only a per-AGENT cert note, line 44). The measured
`--e2e=false` state does not help gorproxmox either (§2).

---

## 5. Answers to the brief's four questions

| Q | Answer |
|---|---|
| 1. Why does it connect then drop 1006 after 30–60 s? | The agent wedges — no pong, no flow step — and its own v1.20.11 ping loop (`15 s × 3` misses) closes the socket; the server only logs the resulting 1006. Two drops measured at exactly 45.0 s (R4). The read loop is single-threaded, `handleCommand` inline at `agent.go:962`/v1.20.11:812 (R5). |
| 2. Does the update loop or the e2e gate kill the connection? | Neither. Zero `agent_update` was sent before 11:15:52 and all drops precede it (R6). The e2e gate is pre-registration and accepts the sealed connect; it is not on the connected path. |
| 3. Who produces the 37/30 s plaintext refusals? | Not gorproxmox: a revoked canary `P15-02-linux-canary` behind the site egress `94.250.181.36` (proved by name once the gate was switched off at 11:47:07; refused by E2E before the revoke check when it is on). |
| 4. Would fixing it deliver an e2e-capable v1.20.14 and restore transport? | No. `generateConfigB64` emits no `agent_sec*` fields (plaintext agent → `E2E_KEY_REQUIRED` refusal), the download URL points at `10.10.10.100`, and `http.Get` has no timeout. Transport needs F3 on the Gorizia host, not an agent_update. |

---

## 6. Open item

**Confirm the blocking call inside the v1.20.11 agent** — read the gorproxmox agent's own
log on the Gorizia host (`172.16.120.51`) around `2026-12-29 11:03:43–11:04:39` (and
`09:11:08–09:11:36`) to see which handler was executing when the pings stopped (CANDIDATE
by §1 R7: the 60 s `fs_stat`/`fs_read` of `/root/.bash_history`; could equally be a hung
`http.Get` from a prior update). Without that log, R7 stays INFERRED; R1–R6 stand on the
server log alone. `NOT CHECKED: gorproxmox agent process log → the specific blocking handler`

Suite: n/a (read-only unit, no code change, no test run).
