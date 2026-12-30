unit: P40-01
owner: operative
artefact: /opt/data/tmp/probe123/P40/P40-01_DIETPI.md
sha: 141adca81b18b7de1000fcc8e3ee95fbddfe6413
suite: child_close_verify --unit P40-01 --repo /opt/data/workspace-operative/probe → CLOSABLE (artefact 10046 B; default repo=hermes_router → NOT CLOSABLE, repo mismatch)
reviewed_by: (review leg follows)
verdict: NEEDS-REVIEW
verdict_sha_of_head: 141adca81b18b7de1000fcc8e3ee95fbddfe6413
open: build's embedded config (configB64) wins over probe-client.json → agent dials wss://139.99.209.235:7701/ws (same TLS listener as 443 via DNAT), not the 443 URL written to the file

# P40-01 — dietpi-arr moved onto the wss 1.20.18 build

## 1. Access

paramiko password auth, user `dietpi` @ 100.73.49.63 (`paramiko 4.x` in a scratch venv). sshpass not used.
- The password written in `/opt/data/profiles/operative/memories/USER.md` ("pass=dietpi") is STALE:
  `AuthenticationException: Authentication failed.` for both `dietpi@` and `root@` with it.
- Working credential recovered from session history (session 20261006_190818_d231fe5b: "login is dietpi pass …").
  Not printed here. Box banner: `SSH-2.0-dropbear_2025.89`; `hostname` = `DietPi-NAS`; `uname -m` = `aarch64`.
- Fix suggested: correct the USER.md line (done in this unit's memory patch).

## 2. How the probe agent ran on the box (before)

```
$ systemctl cat probe-client.service
[Unit] Description=PROBE client (dietpi-arr); After=network-online.target probe-server.service
[Service] User=dietpi, Group=dietpi, WorkingDirectory=/home/dietpi/probe
  ExecStart=/home/dietpi/probe/probe-client connect --config /home/dietpi/probe/probe-client.json
  Restart=always, RestartSec=5
```
Other unit present (untouched): `probe-server.service` — PROBE server v1.20.13 on 0.0.0.0:7702 (aarch64 peer), binary `/home/dietpi/probe/probe-server`.

Paths / state before:
```
/home/dietpi/probe/probe-client         11616323 B  sha256 6687120a8dfa50bfe5a4d79d8c74769be0c69774e84a5dfd6e0362617a4a74c9  "1.20.13"
/home/dietpi/probe/probe-client.json    195 B  {"server":"ws://139.99.209.235:7701/ws","token":"<16>","name":"dietpi-arr","mode":"silent","permissions":"standard","maxRetries":0,"backoffMin":"1s","backoffMax":"60s"}
/home/dietpi/probe/data/ca/ca.crt       631 B  (box-local server CA, sha not the OVH CA)
probe-client.service active since 2026-12-26 22:26:34 GMT, PID 237891; logs: dial 139.99.209.235:7701 → "connection reset by peer" (attempt 866 at 09:29:13) — plaintext dial to the TLS-only listener
```
`id -nG` for dietpi: `dietpi tty audio video input render davfs2 docker shadow-input shadow-users`; `sudo -n true` → rc 0. `df -h /` → 429G free.

## 3. Build staged and verified on the box

Source: OVH container `/data/files/build-e850b0c3-adca-4252-bd3b-57578cb5c0b1_dietpi-arr` (11,698,574 B) → copied out via `docker exec cat` → `/root/p40_build_arm64` on falke-ovh (sha256 `506c58e1…` verified there) → scp + paramiko SFTP to `/home/dietpi/probe/probe-client.new-12018`.

```
$ sha256sum /home/dietpi/probe/probe-client.new-12018
506c58e17682d91f4e3477966296df3c73053ddea8f90f43d9e50a213cdfd872  (matches build record; 11698574 B)
```
Build record (OVH /data/runtime/builds.json): id build-e850b0c3-adca-4252-bd3b-57578cb5c0b1, name dietpi-arr, linux/arm64, version 1.20.18, permissions full, token 16 chars, status complete, server_url wss://139.99.209.235:443/ws.

CA: `/data/runtime/ca/ca.crt` from the OVH container → 631 B, sha256 `bd3d3108b839951aa35f17c8a7b966066d2b6fe21f76fc33b79b6b2e958db9fa`, subject/issuer `O=PROBE, CN=PROBE-CA`, notAfter 2036-07-31. (This is the CA embedded in the radxa-e54c wss config, sha matched: p3310_radxa_cfg.json ca_pem sha256 = bd3d3108….) The server's own boot log line `[ca] ca.crt sha256=8e3083d4…` names a different value — recorded here, not used.

## 4. Installed

```
scp/sftp → probe-client.new-12018, probe-client.json.new (chmod 600)
sudo systemctl stop probe-client
cp -p probe-client probe-client.old-12013          (sha 6687120a…, 11616323 B — rollback binary, left in place)
cp -p probe-client.json probe-client.json.old-v12013
mv probe-client.new-12018 probe-client (0755)
mv probe-client.json.new probe-client.json
sudo systemctl start probe-client
```
New config on disk (probe-client.json, 847 B, mode 600):
```
{"server": "wss://139.99.209.235:443/ws", "token": "<16 chars, unchanged>", "name": "dietpi-arr",
 "mode": "silent", "permissions": "full", "ca_pem": "<OVH CA, 631 B, sha bd3d3108…>",
 "maxRetries": 0, "backoffMin": "1s", "backoffMax": "60s"}
```

Restart evidence (journalctl -u probe-client, 2026-12-30 09:32:54–09:33:00):
```
09:32:54 probe-client[237891]: PROBE Client shutting down...  (old 1.20.13)
09:32:59 systemd[1]: Started probe-client.service - PROBE client (dietpi-arr).
09:32:59 probe-client[649032]: config: /home/dietpi/probe/probe-client.json (explicit --config)
09:32:59 probe-client[649032]: PROBE Client v1.20.18
09:32:59 probe-client[649032]: Connecting to wss://139.99.209.235:7701/ws as 'dietpi-arr' (mode: silent)
09:32:59 probe-client[649032]: 2026/12/30 09:32:59.260452 agent.go:613: Connecting to wss://139.99.209.235:7701/ws (mode: outbound)
09:33:00 probe-client[649032]: 2026/12/30 09:33:00.031642 agent.go:681: Connected.
```
server (OVH docker logs):
```
09:33:09 [identity] minted id dietpi-arr for agent dietpi-arr recorded: path=/data/runtime/agent_identities.json
09:33:10 [server] agent connected: dietpi-arr (linux/arm64, mode=outbound, protocol=2)
```

### Note: which URL the binary actually dials
The built binary carries an embedded config (`configB64`, ldflags) and `cmd/probe-client/main.go:373` reads it BEFORE the JSON file → probe-client.json is parsed but not the source of the dial.
Embedded config from the builder (`internal/server/builder.go:434-469`): when a TLS endpoint is active it overrides the requested server_url with `wss://<tls-host>:<tls-port>/ws` = `wss://139.99.209.235:7701/ws` (tls-host 139.99.209.235, tls-addr 0.0.0.0:7701). The file's 443 URL is what the brief asked for and is on disk, but the live dial is 7701.
Both are the SAME TLS listener: OVH host `PREROUTING --dport 443 -> 10.10.10.100:7701` and `--dport 7701 -> 10.10.10.100:7701` (measured, P33-20). wss handshake verified by the successful connect + `wss://` scheme in the banner.

## 5. Verify (primary evidence)

A. `GET https://139.99.209.235:443/api/v1/agents` (Bearer = operator token, CA = OVH ca.crt) from the box, 2026-12-30 ~09:37Z:
```json
{"agent_id":"dietpi-arr","name":"dietpi-arr","version":"1.20.18","os":"linux","arch":"arm64","mode":"outbound",
 "capabilities":["exec","filesystem","process","tunnel","mitm","debug","capture","input","clipboard","exec.system","credential","update"],
 "connected_at":"2026-12-26T22:26:35Z","last_heartbeat":"2026-12-30T09:37:09Z","status":"active",
 "last_seen":"2026-12-30T09:37:09Z","last_seen_age_seconds":3,"stale":false,"stale_reason":"ok",
 "reconnects":8,"connection_started_at":"2026-12-30T09:33:09Z","connection_uptime_seconds":243,
 "dispatchable":true,"liveness_source":"ws","sec_state":"plaintext","payload_seal":"v0","pin_source":"none"}
```
- version 1.20.18 ✔ · status active ✔ · liveness_source ws ✔ · dispatchable true ✔
- connection_started_at 09:33:09Z (fresh, 3 min at query) ✔ ; the `connected_at` field is the 2026-12-26 first-registration stamp (not a fresh-connection field) — the fresh stamp is `connection_started_at`.
- Note: `sec_state: plaintext` in the agents row — the server reports p2p/agent-sec posture here; see the P33-17/20 record (only the transport path is TLS: posture path `tls require`, ws upgraded wss).

B. Exec round-trip:
```
POST /api/v1/agents/dietpi-arr/exec  {"command":"hostname"}
{"ok":true,"data":{"duration_ms":1,"exit_code":0,"principal":"dietpi","stdout":"DietPi-NAS\n","stderr":"","timed_out":false,
 "started_at_utc":"2026-12-30T09:37:05.048297146Z"}}
```
exit_code 0 ✔ — also proves permissions full (exec was denied under `standard` before).

C. `docker logs operator-op01-probe-1-v12014 | grep -c "[ws] plaintext upgrade"` → `0` ✔

## Verdict table

| # | acceptance | method | evidence from disk | verdict |
|---|---|---|---|---|
| A1 | inspect how the agent runs | systemctl cat, ls, json | probe-client.service (ExecStart …/probe-client connect --config …/probe-client.json, User=dietpi); probe-server.service on :7702 v1.20.13; probe-client 1.20.13 sha 6687120a…; cfg ws://…:7701, standard | PASS |
| A2 | stage arm64 build, verify sha, keep .old | sha256sum on box | 506c58e1… matches (11,698,574 B); probe-client.old-12013 = 6687120a… kept | PASS |
| A3 | config: wss 443, ca_pem, name, permissions full, token | probe-client.json | on disk as specified (ca_pem 631 B sha bd3d3108…, permissions full, name dietpi-arr, token 16); **but the binary's embedded configB64 overrides the file** → dials wss://…:7701/ws | PASS with deviation stated |
| A4 | restart unit; reconnect on wss | journalctl + docker logs | 09:32:59 v1.20.18 → 09:33:00 Connected; server 09:33:10 agent connected dietpi-arr | PASS |
| V1 | agents row active / 1.20.18 / liveness ws / dispatchable true / fresh | GET /api/v1/agents | 09:37:09Z row quoted above; connection_started_at 09:33:09Z | PASS |
| V2 | exec round-trip hostname exit 0 | POST /exec | exit_code 0, stdout DietPi-NAS | PASS |
| V3 | `[ws] plaintext upgrade` count 0 | docker logs grep -c | 0 | PASS |

## Restore path
`sudo systemctl stop probe-client; mv probe-client.old-12013 probe-client; mv probe-client.json.old-v12013 probe-client.json; sudo systemctl start probe-client` → back to v1.20.13 ws://…:7701.

## Open items
1. Embedded-config override: the live dial is wss://139.99.209.235:7701/ws (builder's wssURL), not the 443 URL in probe-client.json. Same listener (443 DNAT→7701). If the 443 URL must be the literal dial, the builder must emit it (builder.go:445 override) — not changed here.
2. probe-server.service on the box is still v1.20.13 (port 7702) — not in scope, untouched.
3. `/opt/data/profiles/operative/memories/USER.md` had a stale password ("pass=dietpi") — corrected in memory.
