# PROBE

Remote agent for the Hermes ecosystem. Run Hermes natively on any remote machine using the main server's LLM infrastructure.

**Version:** v1.21.1
**Repo:** `github.com/falke-ai-circuit/probe`
**Go:** 1.22 (Go 1.23/1.25 crash on Valmet VM — pinned to 1.22)
**Dependencies:** `gorilla/websocket` only (zero other external deps)

## Flow Runtime (v1.13.0+)

PROBE includes a server-side **flow runtime** for orchestrating scheduled or triggered surveys. A flow is a DAG of steps that call existing agent commands, branch, transform data, and emit survey events.

### What flows are for

- **Surveys** — periodic snapshots of host state (processes, network connections, file inventory)
- **Sensors** — continuous monitoring of specific conditions (sensitive file access, logins, config changes)
- **Audit enrichment** — pre-process command output before the existing audit log records it
- **Cross-host correlation** — same flow definition can run on multiple agents; events are centralized

### Quick example

```bash
# List built-in templates
curl -H "Authorization: Bearer $TOKEN" http://server:7701/api/v1/flow-templates

# Instantiate one
curl -X POST -H "Authorization: Bearer $TOKEN" -H "Content-Type: application/json" \
  -d '{"template_name":"network_summary"}' \
  http://server:7701/api/v1/flows/from-template

# Assign to an agent
curl -X POST -H "Authorization: Bearer $TOKEN" -H "Content-Type: application/json" \
  -d '{"agent_id":"vegas-c2022"}' \
  http://server:7701/api/v1/flows/{flow_id}/assign
```

### Built-in flow templates

| Template | Trigger | What it does |
|---|---|---|
| `network_summary` | recurring 5min | Snapshots `NetConnections`, emits event with connection list |
| `sensitive_file_access` | recurring 5min | Scans user profile dirs for SSH keys, AWS creds, wallet files |
| `file_watch_summary` | recurring 1h | File inventory of user profile dirs with size totals |

Templates are JSON files in `internal/server/flowtemplates/`. Add a new template by dropping a `.json` file in that directory; the server picks it up on restart.

### Flow step types

- `command` — forward an existing agent command (NetConnections, FileSearch, Sysinfo, …) and store the result in flow state
- `wait` — pause for N seconds (cancellable via flow context)
- `branch` — conditional next-step routing on a state value
- `compute_diff` — diff two prior step results (added/removed/changed)
- `classify` — apply glob rules to label a state value
- `emit` — write a survey event to the NDJSON event log

### Storage layout

```
/data/runtime/flows.json           # flow definitions (persisted)
/data/runtime/flowtemplates/      # template .json files
/data/logs/flows.json.events.ndjson  # survey events (append-only)
```

All three paths are configurable via `--flows-path` (single arg; the other two are derived).

### WebUI

The `Flows` sidebar entry shows a CRUD page with templates, runs, and enable/disable. The per-agent `Survey` tab shows a timeline of survey events for that host with filtering and auto-refresh.

See [CHANGELOG.md](CHANGELOG.md) for the full v1.13.0 release notes.

## Quick Start

```bash
# Build
make build

# Start server (on main Hermes host)
./cmd/server/server --addr :7700 --token "hermes.circuit.remote.2026"

# Create a config file on the remote machine (probe-client.json):
cat > probe-client.json << 'EOF'
{
  "server": "ws://your-server:7700",
  "token": "your-auth-token",
  "name": "my-computer",
  "mode": "silent",
  "maxRetries": 0,
  "backoffMin": "1s",
  "backoffMax": "60s"
}
EOF

# A config may name an ordered failover list instead of a single server, with a
# per-entry pin (the server's K1 public key, hex or base64). `server` stays valid
# as the one-element alias, and `agent_sec_server_pin` applies to that form only.
# {
#   "servers": [
#     {"url": "wss://server-a:7700", "pin": "<32-byte hex|base64>"},
#     {"url": "wss://server-b:7700", "pin": "<32-byte hex|base64>"}
#   ],
#   "token": "your-auth-token"
# }
#
# Sealed sessions (`agent_sec` = `dual` | `require`): a `servers[]` entry with no
# pin is rejected before any dial — a sealed session is verified against the
# PINNED key, never against the key the peer presents. Under `dual`, a pinned
# candidate whose sealed handshake is REFUSED (pin mismatch, peer error) never
# falls back to plaintext: the agent fails closed. Only a peer that does not
# answer the offer at all (a pre-seal server) is dialled in the clear, and that
# per-candidate exception stays with that candidate. A `PEER_*` refusal frame
# (`PEER_ADMITTED_DENIED`, `PEER_SEC_REQUIRED`) is a policy refusal: the walk
# ends at that candidate and does not advance to the next server, even if that
# candidate then becomes unreachable — a socket that closes before the peer
# sends any frame is not an admission and does not lift the latch. The latch is
# lifted only by a session the peer admitted (a server frame read) or by the
# candidate index changing.

# Run the agent with the config file
./cmd/probe-client/probe-client --config probe-client.json

# Or use the default config path (probe-client.json in the current directory)
./cmd/probe-client/probe-client
```

## TLS posture and CA distribution

The server can require TLS for agents and the API. Both entrypoints (`probe serve`, `probe-server`) share one rule:

- `--tls-posture off|require` — default `off` (today's plaintext surface). `require` makes TLS mandatory.
- `--tls-addr` — TLS listener address under `require` (default: `--addr`). It never binds a plaintext listener.
- `--ca-dir` — CA directory. Under `require` the certificate resolves as a `--cert-file`/`--key-file` pair, else
  an explicit `--ca-dir` whose CA issues the leaf, else the server refuses to start (`/tmp` paths are refused).
- `--tls-dir` — directory for the CA-issued server leaf (default: `<--ca-dir>/tls`).
- `--tls-host` — leaf SANs, repeatable/comma-separated; an IP literal lands in `IPAddresses`, a hostname in
  `DNSNames` (default: `--addr`'s host when it is not `0.0.0.0`, else the advertised host). Wildcard addresses
  (`0.0.0.0`, `::`) are refused at boot.
- `--tls-transition` — with `require`, keep the plaintext listener on `--addr` open beside TLS on `--tls-addr`
  for a rollout window (requires `--tls-addr`); `/api/v1/settings` reports `tls.state=transition`.
- `--allowed-cidr` — API/WebUI allowlist; default `100.64.0.0/10` (set `0.0.0.0/0` to disable the filter).
- `--trusted-proxy-cidr` — peers whose `X-Forwarded-For` is trusted (default empty: the header is never read).

Agents built on a `require` server get `server` set to the server's `wss://<host>:<port>/ws` endpoint and the CA
embedded as `ca_pem` (a build is refused when no host, no CA, or no CA signing the served leaf is available).
`probe connect` and `probe-client` read `ca_pem` from their config; it takes precedence over the `cert` path.

## Container deployment

The server image is pinned in `docker-compose.yml` by commit tag and manifest
digest — never a floating tag:

```yaml
image: ghcr.io/falke-ai-circuit/probe:e46023f1cd074ce524f30d82eba54d95775cb350@sha256:1051de24cb6e0c8a7c4414ca1b97e38628af05de1c8dbf1c2d3c54a42a509373
```

That digest is the multiarch index for commit `e46023f` (built by
`.github/workflows/docker.yml` as one manifest list): its real members are
`linux/amd64` and `linux/arm64`, so both host architectures pull a native image
from this one pin. An `amd64`-only index such as the earlier
`@sha256:466b2fc2…` would hand an arm64 host an amd64 image under emulation, so
it is no longer referenced here. The amd64 member has been run and reports
`v1.19.1` on `/health`; the arm64 member resolves and pulls but has not been run
on arm64 hardware yet.

The host pulls, it does not build; `docker-compose.yml` carries no `build:` key so
the runtime `/src` cannot drift from the pinned commit. Persistent state is bind
mounted, so a container recreation keeps the agent registry, the enrollment DB
and the builder's artifacts:

| in-container path | holds | host mount (default) |
|---|---|---|
| `/data/runtime` | registry.json, enrollment.json, operators.json, builds.json, `builds/` artifacts, ca/, flows.json | `/docker/agent-core/data/workspace-operative/probe/runtime` |
| `/data/logs` | audit.jsonl | `/docker/agent-core/data/logs/falke/probe` |

Override the host side with `PROBE_RUNTIME_DIR` / `PROBE_LOG_DIR`.

Bring-up reports what it is — the server version, the agent counts and whether
the running image is the pinned digest — instead of just "it started":

```bash
./scripts/bringup.sh            # compose up -d, wait for health, report
./scripts/bringup.sh --no-up    # report on an already-running server
```

## Usage

```
PROBE Client v1.9.4
A remote assistant tool for the Hermes AI ecosystem

Usage:
  ProbeClient.exe [--config probe-client.json]
```

All connection settings are read from a JSON config file. Run with `--help` to see
all available config fields and an example config.

### Config File Fields

- **server** — WebSocket server URL (`ws://` or `wss://`)
- **token** — Authentication token
- **name** — Display name for this agent (default: `probe-client`)
- **mode** — `silent` (daemon) or `interactive` (CLI prompt) (default: `silent`)
- **listen** — Address for inbound connections (e.g. `:7700`)
- **maxRetries** — Max reconnect attempts; `0` = infinite (default: `0`)
- **backoffMin** — Min reconnect backoff (default: `1s`)
- **backoffMax** — Max reconnect backoff (default: `60s`)
- **tokenFile** — Path to persist rotated token (default: `.probe-token`)
- **cert** — CA certificate (PEM) for verifying server TLS on `wss://`
- **ca_pem** — CA certificate (PEM text) embedded in the config; takes precedence over `cert`. Agents built by
  a TLS `require` server carry this together with a `wss://` `server` URL.
- **clientCert** — Client certificate (PEM) for mTLS
- **clientKey** — Client key (PEM) for mTLS
- **certFile** — TLS certificate (PEM) for inbound server mode
- **keyFile** — TLS key (PEM) for inbound server mode

## WebUI

The embedded React WebUI (Vite + TypeScript) provides a full management interface:

**Sidebar navigation:** Dashboard, Agents, Tasks, Transfers, Credentials, Builder, Profiles, Settings

**Pages:**
- **Dashboard** — agent overview, health status, quick actions; topology graph paints every client (direct or relay-carried) as a circle with a filled core (server = wide rect, relay = rounded square) and labels a client announced over another server's connection `via <origin>`; below the graph a **Clients via other servers** card lists those announced clients (client, origin server/connection, live status badge, `announced`/`forwarded` path), deduped by client id; hover/dropdown/menu states use one CSS token set in `web/src/index.css` (`--hover-bg*`, `--menu-*`, `--field-*`, `--option-*`, `--danger-hover-bg`, `--icon-hover-glow`); cross-server clients show their short name (`edge-1`) in the card's Client cell and the graph label — the `relay/<origin>/` prefix is stripped only when it matches the node's origin, while the client id link and the wire name stay composed; the sidebar toggle is mobile-only (`display: none` above 768px) on the same interaction token set
- **Agents** — agent list with search, capabilities toggle, redeploy; Agent Detail with breadcrumb navigation (Agents > [Name] > [Tab]) and tabs: Terminal, Files, Processes, Tunnels, MITM, Debug, Screen, Audit
- **Tasks** — scheduled task management (delayed, recurring, offline queue)
- **Transfers** — durable, interruptible and resumable file transfers across all agents: canonical state (`queued`, `active`, `interrupted`, `done`, `failed`, `cancelled`), progress from `acked_offset/total_size`, state-filtered list, and per-state actions (interrupt/cancel, resume/cancel, retry only for retryable `AGENT_GONE`, verify/dismiss). A blinking dot on the **Transfers** sidebar entry shows while any transfer is active (red pulse when failed rows need attention); see [Transfers](docs/TRANSFERS.md)
- **Credentials** — scan agents for passwords, hashes, API keys, tokens, connection strings, AWS keys, private keys via regex; manual text paste scanner; OS-specific gather commands (Windows/Linux/macOS)
- **Builder** — 5-step agent build wizard with capability checkboxes (tooltips on all 9 capabilities), cross-compilation, VirusTotal scan integration
- **Profiles** — build profile management
- **Settings** — server configuration

**Builder capability tooltips:** all 9 capability checkboxes have descriptive `title` attributes explaining what each capability does.

## Transfers (v1.21.0+)

Every file copy to or from an agent in the WebUI goes through the transfer engine; the **Transfers** page is the global view. Full behaviour and API reference: [docs/TRANSFERS.md](docs/TRANSFERS.md).

- **Interruptible, resumable**: `POST /api/v1/transfers/{id}/interrupt` (alias `/pause`) stops at the next chunk boundary; `POST /api/v1/transfers/{id}/resume` continues from the durable `AckedOffset` (last chunk the agent confirmed), not from the part-file size.
- **Disconnect or restart is never a failure**: an agent disconnect (`reason=agent_disconnect`) or a server restart (`reason=server_restart`, persisted `active` rows are loaded as `interrupted`) leaves the row `interrupted`; only `failed` rows carry `error_code`.
- **Part file ahead of the checkpoint is repaired, not fatal**: on resume a part longer than `AckedOffset` is truncated to `AckedOffset` (upload: additive optional `FSParams.TruncateTo`, agent `f.Truncate(n)`; download: `os.Truncate`) and the transfer continues. An old agent that ignores the field falls back to `file_remove` + restart from 0 with the log line `[transfer] <id>: part ahead by <n> bytes, truncate unsupported — restarting from 0`. `PART_DIVERGED` is terminal only when the part cannot be reconciled (fs_stat error while acked > 0, non-regular part, truncate/remove reports success but the part is still ahead, or truncate and remove both error).
- **Durability and safety**: `transfers.json` beside the server registry is written atomically (`tmp` + `fsync` + `rename`) with checkpoints at `max(1 MiB, 500 ms)` plus forced transition writes; per-transfer executors are serialized and `Attempt`-fenced; part files (`<path>.probe-part`) are assembled with `fs_move`/rename and the result hash is checked (`SHA256Done`; mismatch is `SHA_MISMATCH`). `SOURCE_CHANGED` catches a modified source. `AGENT_GONE` is the only retryable failed code.
- **Auto-resume is opt-in**: `PROBE_TRANSFER_AUTO_RESUME=1` or `server.auto_resume_transfers: true` resumes `interrupted(agent_disconnect)` rows on agent reconnect, capped at 3 attempts (default off; operator clicks Resume).
- **API**: `POST /api/v1/agents/{id}/transfer` (create, `Idempotency-Key` or body `transfer_id`; 201 new / 200 same id / 409 `IDEMPOTENCY_CONFLICT`), `GET /api/v1/transfers?state=&agent_id=`, `GET /api/v1/transfers/{id}`, `POST /api/v1/transfers/{id}/{interrupt|pause|resume|cancel|verify}`, `DELETE /api/v1/transfers/{id}` (terminal only), `GET /api/v1/transfers/activity` (`{active,interrupted,failed,updated_at}` for the sidebar dot).
- **Copy path**: agent-detail Files Download creates a `download` transfer; Upload replacement and the toolbar picker stage the file with `POST /api/v1/files` then create an `upload` transfer. Read-only file viewer, screen streams, agent self-update and server-local Builder artifacts are not copy paths.
- **Deployed**: v1.21.1 on OVH CT100 and radxa (build `5894f27`; OVH binary sha256 `5e0fdeb6…`, radxa binary sha256 `ea038520…`, both `--version` PROBE v1.21.1). Live proof: a radxa container restart under `--tls-posture require` re-dialled its persisted default peers (`ovh`, `radxa` → `link_state connected`) with no PUT; the v1.21.0 transfer proof (a 24 MiB upload interrupted mid-flight and resumed to `done` with `sha256_done == source == remote`) remains in [docs/TRANSFERS.md](docs/TRANSFERS.md).

## Two Modes

- **Silent** — `--mode silent` in config. Daemon controlled from the main server via operative profile tools.
- **Interactive** — `--mode interactive` in config. Full Hermes CLI session. LLM runs on server, tools run on remote.

## Operative Tools

Once the plugin is installed, the operative profile gets 5 new tools:

- **`remote_agent_list`** — List all connected agents with health
- **`remote_shell`** — Execute shell command on agent
- **`remote_fs_read`** — Read file from agent filesystem
- **`remote_fs_write`** — Write file to agent filesystem
- **`remote_screenshot`** — Capture screen from agent

## Architecture

```
Server (LLM proxy + session manager + relay + builder) ← WebSocket → Agent (runs on remote)
```

Remote machines never get API keys. LLM inference happens on the server. Tools (terminal, file, screen, input, tunnel, MITM, debug) execute locally on the remote machine.

Startup parity and peer-listener validation invariants: [docs/ARCHITECTURE.md](docs/ARCHITECTURE.md).

### Packages

- `cmd/probe` — Unified binary (serve + connect + relay, always available, no build tags)
- `cmd/probe-client` — Legacy standalone client binary
- `cmd/probe-server` — Legacy standalone server binary
- `internal/agent` — Agent loop, 68-case command dispatch, MITM, tunnel, process control, debugger, failover, self-update, platform-specific disk/sysproc (19 files)
- `internal/crypto` — E2E encryption (ChaCha20-Poly1305)
- `internal/modes` — Connection mode manager (connect, relay, server, dual)
- `internal/platform` — 18-method platform interface, 3 OS implementations (Linux, Windows, macOS)
- `internal/protocol` — 108 message type constants, binary framing, WebSocket transport
- `internal/relay` — Relay multiplexer and relay handler (723+211 LOC)
- `internal/server` — REST API server (42 files, 87 routes), agent registry, LLM proxy, session manager, tunnel, MITM, builder, VirusTotal, enrollment, audit, tasks, file transfers, operator auth, profiles, capabilities
- `internal/testutil` — Test utilities (mock server, mock platform, mock agent)

### API Surface

- **v1 API:** 79 routes under `/api/v1/` — agents, operators, builds, tasks, transfers, profiles, topology, enrollment, health, audit
- **Legacy API:** 8 routes — `/ws`, `/health`, `/api/agents`, `/api/agent/`, `/download/`, `/logreport/`, `/openapi.json`
- **Agent commands:** 68 dispatch cases — shell exec, filesystem ops, screen capture, input simulation, tunnel, MITM, process control, debug, clipboard, health, tasks, streaming, auth refresh, port forwarding, port scan, SOCKS5, key press/combo, notifications
- **Protocol:** 108 message type constants, ProtocolVersion field (v1/v2 backward compatible)

## Build

```bash
make build          # Build both binaries
make cross          # All platforms (linux/amd64, linux/arm64, windows/amd64, darwin/amd64, darwin/arm64)
make windows        # Windows exe only (with version info, stripped symbols)
make vet            # Run go vet
make test           # Run tests
```

### Unified Binary (v1.6.0+)

The single `cmd/probe` source tree compiles into one binary with all three modes always available. No build tags are needed.

```bash
# Build (Linux/macOS)
go build -trimpath -o probe ./cmd/probe/

# Cross-compile for Windows
GOOS=windows GOARCH=amd64 go build -trimpath -o probe.exe ./cmd/probe/
```

All subcommands are always available: `probe serve`, `probe connect`, `probe relay`.

**Trade-off**: The unified binary includes server and relay code in every build, increasing the reverse-engineering surface compared to the v1.5.0 build-tag approach. This trade-off is accepted for operational simplicity — a single binary for all deployments. Obfuscation/evasion code was removed (commit 87fecdf) — MANTLE handles deployment-time obfuscation now.

## Lifecycle: running as a service

An agent that dies with the shell that started it is not deployed. Both
platforms have a service path, and both answer the same status question from
live process state.

### Linux (systemd)

Unit: `packaging/systemd/probe-agent.service` · installer: `packaging/systemd/install.sh`

```bash
sudo packaging/systemd/install.sh          # installs binary, account, unit; enables + starts
journalctl -u probe-agent -f               # logs go to the journal
/opt/probe/probe --service-status          # live state: running, version, uptime
```

Key directives (full file in `packaging/systemd/`): `ExecStart=/opt/probe/probe
connect --config /etc/probe/agent.json --status-file /var/lib/probe/status.json`,
`User=probe`, `WorkingDirectory=/opt/probe`, `Restart=on-failure`,
`RestartSec=5s`, `StartLimitIntervalSec=0`, `StateDirectory=probe`,
`StandardOutput=journal`. `StateDirectory` is what makes the state path
survive a reboot and stay writable by the service account.

`Restart=` only sees process exit. A live process whose event loop is wedged is
reported by `--service-status` as `wedged=true`; `systemctl is-active` cannot
see that, which is why the status command exists.

### Windows (Service Control Manager)

```powershell
probe.exe --install-service                 # admin, once: automatic start + recovery 5s/10s/30s
probe.exe --service-status                  # SCM state + live PID/version/uptime
probe.exe --uninstall-service
```

The service runs under SCM in session 0, so nothing depends on the interactive
session: logging off does not stop it and there is no console window on the
user's desktop. The service entrypoint additionally calls `kernel32!FreeConsole`
so a console control event cannot terminate the agent through the console path.

### Status surface (both platforms)

`--service-status` reads the record the running agent rewrites every 15 s
(`status.json`: PID, process creation time, version, start time) and verifies it
against the live process table — a recycled PID is rejected by comparing the
process creation time, so the answer is "which build is running", not "which
build is on disk". Exit codes: `0` running, `3` not running, `1` unknown.

```
state=running pid=4112 version=v1.19.1 uptime=1h2m3s heartbeat_age=4s status_file=/var/lib/probe/status.json source=/var/lib/probe (shared)
state=not_running last_pid=4112 reason="pid 4112 is not alive (record left by a killed or exited process)" ...
```

## License

MIT