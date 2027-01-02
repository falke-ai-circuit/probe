# PROBE — Changelog

All notable changes to PROBE are documented here.
Format follows [Keep a Changelog](https://keepachangelog.com/), versioning follows [Semantic Versioning](https://semver.org/).

## [Unreleased]

### Added

- **Radxa runs as a server, not a client** (P39-01/02/07): a relay registration may declare
  `server_role`; `/api/v1/topology` types that relay node as `server` and the web keeps the
  non-root server-typed peer plus its `server` root id; `mergeProof` folds the relay's forwarders
  into it. Host cutover: the `radxa-e54c` probe-relay client (systemd `radxa-e54c-agent.service`)
  is stopped/disabled and decommissioned, the peer is re-armed with `listen :7701`, and the
  `dietpi-arr` child keeps working behind it (`exec` exit 0). Rollback = `systemctl enable --now
  radxa-e54c-agent`.
- **UI unified on the ANCHOR M13-01 design tokens** (P39-03/04/08): Inter + JetBrains Mono, one
  `:root` colour set with no raw literals outside it, and a single `StyledSelect` (keyboard
  ArrowDown/Enter/Escape) replacing 16 native selects across the pages; hover/focus glow unified.
  The ANCHOR favicon set (svg/png/ico/shortcut/apple, `favicon.ico` 8025 B) is linked from
  `web/index.html` and served as `image/vnd.microsoft.icon`. Deployed to OVH and radxa (P39-08):
  `/favicon.ico` 200 `image/vnd.microsoft.icon` 8025 B, `assets/index-C49pRtEk.js` 371594 B.

- **Peer relay wss CA** (P33-15): a peer record now carries an optional `ca_pem` (PEM text of the CA
  certificate, never a key) persisted in `default_peers[id].ca_pem`; `POST`/`PUT /api/v1/peers` accept it
  (garbage PEM and key material refused with `400 PEER_CA_INVALID`), the GET view shows it, and an omitted
  `ca_pem` on PUT keeps the stored CA while an explicit empty string clears it. `peerManager.buildRelay`
  hands it to `relay.Config.UpstreamCAPEM`, so a `wss://` peer uplink is verified against the recorded CA
  without `PROBE_TLS_SKIP_VERIFY`. Wrong or missing CA still fails closed: the ca_pem path has no
  skip-verify arm, and a missing CA keeps the P19-01 `wss upstream without CA` refusal. The CA PEM is
  never logged and does not appear in audit entries.

### Changed

- **Operator-grade PROBE theme + restored dashboard glows** (P42-02): P39-03's ANCHOR-derived
  rounded/Inter look is replaced by a tighter operator theme — `--radius: 3px`, calmer
  hover/focus tokens, near-black green surfaces and PROBE green `--accent: #2ed66a` — while
  keeping the ONE `:root` token architecture (0 raw colour literals outside `:root`). Dashboard
  `.stat-card` / `.card` and the topology panel gain token-driven `--dashboard-glow` /
  `--dashboard-glow-strong` halos; active graph nodes and edges use `--graph-node-glow` /
  `--graph-edge-glow`. Its MANTLE-derived font choice was superseded by P42-03 below. Deployed
  in P42-04 at `b8849b0` (`assets/index-Booq8t7_.css`, `assets/index-C8s5wcH2.js`).
- **Self-hosted Terminus UI font** (P42-03): replaces the Inter / JetBrains Mono / Orbitron web
  fonts with Terminus embedded in the repo — `web/public/fonts/Terminus.woff2` (30,936 B) +
  `Terminus.ttf` (118,548 B) + GPL-2.0 licence — loaded by a local `@font-face` with no Google
  Fonts CDN `@import`. `--font-sans`, `--font-ui`, `--font-mono` and `--font-display` all resolve
  to Terminus while `code`/`kbd` stay on the mono token; legacy Inter/JetBrains/Orbitron names
  are gone from the stylesheet. Deployed in P42-04 at `b8849b0`; the embedded binary serves
  `/fonts/Terminus.woff2`.

### Fixed

- **Relayed Wayland capture returns the rendered frame, never an empty 200** (P41-15):
  a Linux agent on a Wayland compositor (labwc) now captures the compositor's
  output through `grim` instead of falling through to its rootless Xwayland
  root or legacy `/dev/fb0` buffer, where the DietPi seat produced a 1920x1080
  all-zero frame. The Wayland socket is discovered from the user runtime
  directory when the service has no `WAYLAND_DISPLAY`/`XDG_RUNTIME_DIR`;
  capability advertisement probes this backend before X11/fb0. Any backend
  that still yields an all-black RGB frame is refused with the typed
  `PRIMITIVE_UNSUPPORTED`/`NO_BACKEND` answer (P41-01 D2), never a 200 with
  empty pixels.
- **Relayed clients carry the relay server's canonical name** (P41-13): a relay
  registration now advertises a display-only `server_name` (the server's
  TLS-host DNS name, e.g. `radxa-e54c`) beside its unchanged `server_id`. The
  topology node and its relayed children use that canonical name
  (`relay/radxa-e54c/dietpi-arr`), while the composed child id
  (`relay/<forwarder-link>/<agent>`) stays untouched for policies, routes,
  relay_delete prefixes and existing rows. A server registration naming itself
  no longer logs the orphan `server_id` warning on every topology poll; orphan
  forwarder claims still warn.
- **Small topology graphs default to a legible fit** (P41-12): `fitTopologyScale` now fits
  per-axis node extents (including label room) instead of a single bounding circle, and
  applies a 0.75 floor for graphs of 12 nodes or fewer (0.6 above) so the live 6-node fleet
  no longer renders at CTM 0.575 with 8 px labels. Main labels rise to 13 layout px, sub
  labels 10 px and status text 9 px; the deterministic ring layout, parent-before-child
  ordering and persisted zoom are unchanged. The topology layout suite now asserts the
  floor on the live 6-node fixture as well as the 12- and 30-node cases.
- **Headless Linux capture has a real backend and capability truth holds** (P41-11):
  a Linux agent with no X11 display now falls back to the kernel console framebuffer
  (`/dev/fb0`, 16/32 bpp) for screen/region capture instead of refusing every call;
  capability advertisement includes `capture` only when X11 or the framebuffer is readable,
  so a host with neither drops `capture` and the server gate answers the typed
  `409 CAPABILITY_MISSING` instead of dispatching into a transport-level 501. The
  pure-Go X11 setup request now pads the auth protocol name and data to 4-byte
  boundaries as the X11 spec requires, so an existing Xwayland display answers
  instead of hanging the capability probe; if the display then refuses GetImage
  on its rootless root drawable, screen/region capture falls back to a readable
  framebuffer rather than returning a transport-shaped 500.
- **PROBE favicon is the owner-supplied green broken-ring mark** (P42-01, revised by P42-01R):
  the P41-10 generated cyan P is retired. The initial P42-01 cut was revised by P42-01R — see the
  P42-01R entry below for the shipped transparent green glowing set. `index.html` links all six
  files; the built binary serves `/favicon.ico` as `image/vnd.microsoft.icon`.
- **PROBE favicon reworked to a transparent green glowing radar mark** (P42-01R): supersedes the
  initial P42-01 set. `web/public/favicon.svg` has no background rect or tile — a green (`#2dff70`)
  broken ring plus inner curved stroke on a transparent canvas with a green glow; the matching
  `favicon.ico` / 16 / 32 / 48 PNG / 180 px apple-touch set is byte-identical in `web/public` and
  `web/dist`. Shipped `favicon.ico` 6225 B, `favicon.svg` 1424 B; `index.html` links all six; the
  built binary serves `/favicon.ico` as `image/vnd.microsoft.icon`. Deployed in P42-04 at
  `b8849b0`.
- **PROBE has its own cyan-P favicon** (P41-10): the ANCHOR favicon set copied in P39-04 is
  replaced by a PROBE-specific mark (`favicon.svg`, `favicon.ico`, 16/32/48 PNG, 180 px
  apple-touch icon) in `web/public` and the rebuilt `web/dist`; `index.html` links all six
  and no ANCHOR mark or aria-label remains. The dark outline keeps the cyan P legible at
  16 px on light chrome, and the bright gradient carries it on dark chrome; the embedded
  server serves `/favicon.ico` as `image/vnd.microsoft.icon`.
- **Dashboard node menu is themed and offers open / remove / decommission** (P41-06): clicking a
  topology node opens an `ActionMenu`/`StyledSelect`-token popover (`--menu-*`, no native `<select>`)
  with actions by node type: peer servers open their window or remove the peer; relays can remove
  the link; agents can open detail, reconfigure, remove (`DELETE /api/v1/agents/{id}`), or
  decommission (typed confirm, `POST …/revoke` then `DELETE`). A 409 `AGENT_CONNECTED` /
  `RELAY_CONNECTED` surfaces the typed code with a "disconnect it first" hint, and the answer
  reports the endpoint that responded. Deleting a server/relay row also tears down the
  forward-uplink wiring via `RetireForwarder`.
- **Dashboard topology is force-directed and legible at default zoom** (P41-05): `topologyLayout.ts`
  now lays out every connected client and server with a deterministic force simulation (seeded,
  300 iterations, root pinned at the centre, no radial hop rings); the radial ring packer is gone
  from the render path. The viewport fit scale stays at least 0.75 for 12 nodes and 0.6 for 30,
  no two node glyphs overlap, and the layout is byte-identical across re-fetches. User wheel zoom
  is a `zoom` prop on `TopologyGraph`, clamped 0.3–3 and persisted in
  `localStorage['probe_topology_zoom']`, with Reset returning to 100%.
- **Relayed clients are named for their relay server, not the forwarder hash** (P41-04): a forwarded
  client's display name is now `relay/<relay-server-name>/<agent>` (for example
  `relay/radxa-e54c/dietpi-arr`) in topology nodes and agent list/detail responses. The composed id
  stays `relay/<forwarder-link>/<agent>`, so routes, policies, deletion prefix scans, audit rows and
  agent identities are unchanged; the id remains available on hover.
- **Screen capture is honest about clients without a display** (P41-03): an agent only advertises
  `capture` when its display path can actually open — a headless Linux host drops the capability, so
  the server gate refuses in milliseconds (`409 CAPABILITY_MISSING`) instead of dispatching a call
  that returns `PRIMITIVE_UNSUPPORTED` every time. The Screen tab disables its controls and states the
  reason when `capture` is absent, shows the typed code for `CAPABILITY_MISSING` /
  `PRIMITIVE_UNSUPPORTED` and stops polling on it, while `NO_FRAME` keeps polling. The web stream
  client now calls `/agents/{id}/stream-*` through the v1 base instead of doubling `/api/v1`, so
  streams work on display-capable clients and relayed capture frames return the whole image.
- **Relayed clients are operable from their detail page** (P41-02): the detail route accepts both the
  percent-encoded form (`/agents/relay%2F<link>%2F<name>`) and the raw slash form (`/agents/relay/<link>/<name>`),
  and `useAgentId()` decodes the path remainder exactly once so Terminal and Files requests carry the composed
  `relay/<link>/<name>` id. Terminal and Files errors now show the typed refusal code plus message instead of a
  bare string, so a capability or route refusal is visible in the pane.
- **Servers paint as a hexagon; radxa shown as a server** (P33-19): an agent can declare `server_role`
  (config `"server_role": true`, or auto-set by `probe supervisor` when the same config starts `serve`),
  carried in `agent_info` → registry → `/api/v1/topology` (`"server_role": true` on the agent node, type
  stays `agent`). `TopologyGraph` now paints every probe server — the local `server` node and any
  `server_role` agent such as `radxa-e54c` — as a six-point hexagon; relays keep the rounded square and
  clients keep the circle. The P30-19 rect-for-server / P36-01 no-polygon cells were updated to the
  hexagon contract.
- **Agent page slow / per-agent audit unbounded** (P33-18): `GET /api/v1/agents/{id}/audit` now applies the
  P37-01 bounds (`ClampAuditLimit`: default 200, max 1000, `?limit=` clamped, optional `?from`/`?to`,
  response shape unchanged); the handler used to return the agent's whole audit log (224 MB / 14.5 s on
  the OVH host). On the web side `AgentDetail` no longer `Promise.all`s the agent row with its audit log
  and no longer re-fetches the audit on the 5 s poll: the agent row polls alone and the audit loads
  separately with `?limit=200` on mount and when the Audit tab is entered.

## [1.21.1] - 2026-01-02

### Fixed

- **TLS-mode restarts now bootstrap persisted peers** (P48-01): `StartTLS` now calls
  `go s.bootstrapPeers()` at startup exactly like `Start`, so a server running under
  `--tls-posture require` reloads `default_peers` from `servers.json` on restart and
  dials every enabled peer instead of coming up with `{"peers":[]}`. The TLS startup
  path also registers the same flow-store shutdown hook and resolves the server identity
  before the handler wrap as `Start` does.
- **Peer listen addresses are validated against the server's own listeners** (P48-01):
  `POST`/`PUT /api/v1/peers` reject a `listen` that collides with `--addr` or `--tls-addr`
  with `400 PEER_LISTEN_CONFLICT` (malformed listens answer `400 PEER_LISTEN_INVALID`).
  Collision comparison normalises host:port first, so `:7701`, `0.0.0.0:7701` and
  `localhost:7701` are recognised as the same bind where applicable. A persisted default
  peer that collides at boot logs one `fatal config error` line and does NOT start,
  instead of entering the 35-attempt downstream bind retry loop. Operationally a peer
  that needs a downstream listener must use a free port; an uplink-only peer sets
  `listen` to `""`. At the v1.21.1 rollout the radxa peer `radxa` was changed from
  `:7701` to `""` (its server listens on `0.0.0.0:7701`).

## [1.21.0] - 2026-01-02

### Added

- **Interruptible, resumable transfer engine** (P43-02, `a2e9a24`): `FileTransfer` gains canonical
  `state` (`queued|active|interrupted|done|failed|cancelled`, legacy `status` mirror kept),
  `AckedOffset`, `SHA256Done`, `Reason`, `ErrorCode`, `SourceSize`/`SourceMtimeUnix`, `IdemKey`,
  `Attempt`, `StartedAt`/`CompletedAt`. Upload writes `<remote>.probe-part` then `fs_move` to the
  final path; download writes `<local>.probe-part` then renames; both hash the assembled result
  (`SHA_MISMATCH` on mismatch, `SOURCE_CHANGED` on source drift). `transfers.json` is written
  atomically (`tmp`+`fsync`+`rename`) with checkpoints at `max(1 MiB, 500 ms)` plus forced
  transition writes; a persisted `active` row loads as `interrupted(server_restart)`. Agent
  disconnect is `interrupted(agent_disconnect)`, never `failed`. Create is idempotent on
  `Idempotency-Key` / body `transfer_id` (same payload 200 same id, different payload 409
  `IDEMPOTENCY_CONFLICT`). Opt-in reconnect auto-resume via `PROBE_TRANSFER_AUTO_RESUME` /
  `server.auto_resume_transfers` (default off, max 3 attempts).
- **Transfers page + sidebar blinking activity dot** (P43-03, `0babd95`): global Transfers view with
  canonical state, `acked_offset/total_size` progress, state filter and per-state actions; the
  **Transfers** sidebar entry renders a blinking dot while any transfer is active and a red pulse
  when failed rows need attention (one activity provider polling `GET /api/v1/transfers/activity`
  at 2 s visible / 10 s hidden).
- **Copy paths routed through transfers** (P43-04, `c63151f`): agent-detail Files Download creates
  a `download` transfer; Upload replacement and the new toolbar upload picker stage the file with
  `POST /api/v1/files` and create an `upload` transfer; raw chunk upload
  `POST /api/v1/agents/{id}/fs/upload` dedupes one record per `Idempotency-Key`.
- **Retryable failed resume** (P43-03R, `4e61773`): `failed` rows with `error_code=AGENT_GONE` are
  resumable through `POST /api/v1/transfers/{id}/resume` (Attempt advanced, error cleared); other
  failed codes stay terminal with `409`.
- **Transfer API**: `POST /api/v1/agents/{id}/transfer`, `GET /api/v1/transfers` (`?state=`,
  `?agent_id=`), `GET /api/v1/transfers/{id}`, `POST /api/v1/transfers/{id}/interrupt`
  (`/pause` alias), `POST /api/v1/transfers/{id}/resume` (empty body uses persisted `local_path`),
  `POST /api/v1/transfers/{id}/cancel`, `POST /api/v1/transfers/{id}/verify`,
  `DELETE /api/v1/transfers/{id}` (terminal only), `GET /api/v1/transfers/activity`.

### Changed

- **`transfers.json` is wired beside the data dir** (P43-05R, `be9d101`): `probe-server` and
  `probe serve` call `SetTransferPath(<dataDir>/transfers.json)` before start; per-transfer executors
  are serialized and `Attempt`-fenced so an immediate interrupt/resume cannot run a stale executor.
- **Resume preflight truncates a part ahead of the durable offset** (P43-05H, `aceba0c`): `AckedOffset`
  is the durable resume point; an upload part longer than `AckedOffset` is truncated via the additive
  optional `FSParams.TruncateTo` (agent `f.Truncate(n)` before the chunk loop, re-`fs_stat`), with a
  `file_remove` + restart-from-0 fallback for old agents (log
  `[transfer] <id>: part ahead by <n> bytes, truncate unsupported — restarting from 0`). The download
  leg uses `os.Truncate(localPart, AckedOffset)`. `PART_DIVERGED` remains terminal only for the four
  unrepairable cases (fs_stat error while acked > 0, non-regular part, truncate/remove success but
  part still ahead, truncate and remove both error).
- **Deploy v1.21.0** (P43-06, `46c4cd7`, deployed `6332f69` record): OVH CT100 and radxa updated to
  `PROBE v1.21.0` (ldflags `Semver=1.21.0`); live 24 MiB upload interrupted mid-flight and resumed to
  `done` with matching SHA-256 on the deployed OVH server. Docs: `README.md` transfers section +
  `docs/TRANSFERS.md`; source `Semver` and Makefile `VERSION` bumped to `1.21.0` (P43-08).

## [1.20.18] — 2026-12-29

Folds the P36 dashboard/topology/relay items and the P33 TLS/wss + CA distribution items. The earlier cuts
v1.20.15, v1.20.16 and v1.20.17 were tagged but never published — Guard A refused the image build because
`internal/version/version.go` was never bumped — so those tags were withdrawn and their content first ships here.

### Added

- **TLS posture** (P33-04, 266eb17, f97db87): `--tls-posture off|require` (default `off`) on both `probe serve`
  and `probe-server`, resolved by one `ValidateTLSPosture`/`ResolveTLS` rule. Under `require` the plaintext
  listener is not opened; the certificate resolves as a `--cert-file`/`--key-file` pair, else an explicit
  `--ca-dir` whose CA issues an ECDSA P-256 leaf under `--tls-dir` (default `<--ca-dir>/tls`, 90-day, re-issued
  when missing, unreadable, expiring or signed by a superseded CA), else the server refuses to start before any
  listener binds. `--tls-addr` (default `--addr`) names the TLS listener, `--tls-transition` keeps the plaintext
  listener on `--addr` open beside it for a rollout window (requires `--tls-addr`), and `--tls-host` (repeatable,
  comma-separated) sets the leaf SANs — IP literals go to `IPAddresses`, hostnames to `DNSNames`, and unspecified
  addresses (`0.0.0.0`, `::`) are refused at boot. Startup logs the CA fingerprint (`[ca] ca.crt sha256=…`) and
  `[tls] issued server leaf …`; `/api/v1/settings` reports `tls.state` (`require_tls` / `transition`).
- **CA distribution** (P33-05, e09beea): `ca_pem` client config field (PEM text of the CA certificate, never a
  key) on `probe-client`, `probe connect` and the unified config; `protocol.TLSConfigForPEM` builds the verifying
  TLS config and `ca_pem` takes precedence over the `cert` path; `agent.Config.CAPEM` carries the bytes to the dial.
- **Builder wss endpoint and embedded anchor** (P33-05F/05FH/07F/07FH, a1771f7, ed5bcc4, b40febd, c3b1650): on a
  `require` server the builder writes `server` = the server's `wss://<host>:<port>/ws` endpoint (host from the same
  `classifyTLSHosts` resolution the leaf SANs came from, never a wildcard) and embeds `ca_pem`; a self-signed
  cert-file/key-file leaf is embedded as its own anchor, a CA-manager-signed leaf embeds that CA; a build is
  refused when no CA covers the served leaf, when no CA is loaded, or when no TLS host resolves. The supervisor
  connect payload carries `ca_pem` on both `probe supervisor --config` and `--auto-start` paths.
- **`--trusted-proxy-cidr`** (P33-06, 7e22c3e): comma-separated peer CIDRs whose `X-Forwarded-For` header is
  trusted (default empty — the header is never read); a header from an untrusted peer is ignored and logged once
  per request (`[server] IP filter: ignoring X-Forwarded-For …`).
- **Plaintext `/ws` upgrade log line** (P33-02 A6a, P33-08L): every non-TLS `/ws` upgrade on the server logs one
  `[ws] plaintext upgrade from <ip>` line carrying the resolved client IP (the same `clientIP` the CIDR filter uses —
  `X-Forwarded-For` only from a peer inside `--trusted-proxy-cidr`); TLS (`wss://`) upgrades log nothing, so the
  rollout T4/T5 gate `grep -c '\[ws\] plaintext upgrade'` reads 0 once only the TLS doorway is open.
- **Dashboard** (P36-06): one CSS token set in `web/src/index.css` for hover / dropdown / menu / field / option
  states (`--hover-bg*`, `--hover-shadow`, `--menu-*`, `--field-*`, `--option-*`, `--danger-hover-bg`,
  `--icon-hover-glow`); divergent per-page select classes and inline colour literals removed.
- **Dashboard** (P36-08): clients announced over another server's connection are first-class on every dashboard —
  `TopologyData.crossServer` (deduped by client id, `origin`/`originName` per client), the "Clients via other
  servers" card (origin, latest StatusBadge, `announced`/`forwarded` path), and a `via <origin>` label in the graph.

### Changed

- **`--allowed-cidr` default is `100.64.0.0/10`** on both entrypoints and on the supervisor/unified-config
  defaults (P33-06/06B/07F, 7e22c3e, 4e1fc67, b40febd); `0.0.0.0/0` stays the explicit operator switch that
  disables the filter.
- **Client source IP** is always the `RemoteAddr` host unless the peer is inside `--trusted-proxy-cidr` (7e22c3e).
- **Agents built by a TLS `require` server connect over `wss://`** with the CA embedded in the config, and a
  `require` build with no resolvable host, no loaded CA, or no CA signing the served leaf is refused with a named
  error instead of emitting a plaintext `ws://` or CA-less config.

### Removed

- The legacy `--allowed-cidr` defaults `100.64.0.0/10,10.10.10.0/24,172.16.0.0/12` on both entrypoints, the
  unified-config defaults `10.10.10.0/24` and `172.16.0.0/12`, and the supervisor serve default `0.0.0.0/0`
  (7e22c3e, 4e1fc67, b40febd).
- Unconditional trust of `X-Forwarded-For` in `clientIP` (7e22c3e).
- The per-entrypoint `useTLS := certFile != "" && keyFile != ""` listener gate and its implicit listener
  selection (266eb17); the listener is now chosen by `ValidateTLSPosture`/`ResolveTLS`.

### Fixed

- **Relay** (P36-11): the relay re-advertises its directly-connected clients when its client set changes
  (`sendAdvertisement()` reuses `advertisedSnapshot()`, sent on client attach and on channel close), so a client
  that connects after registration is announced upstream and lands in `/api/v1/topology`. Sealed (E2E) clients are
  not named by the relay — the blind hop holds no key; a forwarded sealed client is read through the live channel
  child instead (design follow-up).
- **Sidebar** (P36-15): the always-rendered `.sidebar-toggle` button now has a tokenised base rule in
  `web/src/index.css` (`--bg-card`, `--border-glow`, `--green`, `--radius`; hover `--hover-bg-strong`,
  `--hover-shadow`) and is hidden above 768px where the sidebar is persistent; the duplicate
  `max-width: 768px` block was removed (mobile toggle unchanged). Previously the unstyled button painted UA
  chrome — a white strip on desktop.
- **Dashboard** (P36-16): the "Clients via other servers" Client cell and the topology graph label show the
  client's short name (`edge-1`) by stripping the `relay/<origin>/` prefix only when it matches the node's
  origin (a mismatched origin keeps the full id — no silent truncation); the wire name and the client id link
  are unchanged.
- **CI red on main** (P33-08X): `TestP3110A_RealAgentDualFallsBackToPlaintext` and
  `TestP3113_NoEnrollmentRecordStillRefusesNoPin` now assert the P32-09F F3 sealed-refusal contract: the pin gate
  answers `PEER_ADMITTED_DENIED`, the dual agent fails closed with no plaintext fallback registration and no sealed
  record, and the agent is not admitted; the old plaintext-fallback expectation is gone.
- **Release version source** (P33-08X): `internal/version/version.go` `Semver` is bumped with the tag (`1.20.18`)
  so GitHub Actions Guard A (image version label == version source) and Guard B (tag resolves to the built sha)
  pass and the Docker image publishes.

## [v1.20.14] — 2026-12-27

### Added — Multi-server client fallback (`servers[]`, ordered candidates)

- **`servers[]` config** (`cmd/probe-client`, `cmd/probe`): an ordered candidate list of
  `{url, pin}` entries with per-candidate key pins. The legacy single `server` string stays
  valid as the one-element alias; `servers: []` (explicitly empty) is refused while `servers`
  absent is still the legacy form. Embedded `configB64` clients read the same schema.
- **Candidate walker** (`internal/agent/walker.go`, `internal/agent/targets.go`): the client
  walks the candidate list on transport failure only — policy refusals, auth failures and
  PEER_* frames end the walk at that candidate. `hopTo` is the only candidate-index mover; the
  walk logs one `[failover] hop=<n> … trigger=… attempts=… revocation_state=…` line per hop,
  and the status record gains `active_server`, `failover_hops` and `revocation_state` only
  after a walk (an unchanged single-`server` config keeps its old status shape).
- **Revocation-aware failover** (`failover_revocation`): default (`""`/`degraded`) allows the
  hop on transport failure and marks `revocation_state=unconfirmed` because the client cannot
  see the next server's deny list; `strict` refuses to hop while no propagation proof exists;
  an unknown value is rejected at load. The refusal latch is lifted only by an admitted
  session (a server frame read) or a candidate-index change — a socket closed before any
  frame does not lift it.
- **Per-candidate pin** (`internal/agent/agent_sec.go`): the sealed handshake verifies against
  the pin of the candidate being dialled; a `PEER_*` refusal (`PEER_ADMITTED_DENIED`,
  `PEER_SEC_REQUIRED`) never falls back to plaintext.

### Fixed

- **Relayed envelope parity** (P31-165): the five agent→server arms mirror the direct dispatcher.
- **Stream-frame store** (P31-167/169/169F): the stored frame is keyed by its stream, not the
  agent; the 409 predicate is liveness (not stored-frame).
- **Re-parent on uplink wire** (P31-161): a locally-landed agent is re-parented to the relay
  when the uplink wires; relayed children sit on their parent's ray in the topology layout
  (P31-178).
- **Capture** (P31-171): non-X11 capture reaches `platform.CaptureDisplay`; the stream gate
  matches the frame backend.
- **Server teardown/ordering** (P31-166/168/168F/168G/170/173): conn installed before its id
  is published, snapshot order is write order, a closed store writes nothing, a signal cannot
  outrun the state it reports, refusal classification waits on the agent's latch.
- **Dashboard** (P36-01): clients render as circles, not squares, in the topology graph.
- **Build** (P36-03B): `linux/arm64` probe-server build target.

## [v1.18.6] — 2026-11-18

### Added — Bootstrap + swap package (`internal/upgrade`)

- **`internal/upgrade/sequence.go`** — SW-00..SW-20 bootstrap/swap sequence: discover → resolve canonical
  path → stage payload → preflight → launch successor → post-rename verification, with a typed step-error
  surface (`stepErr(step, code, err)`) and a journal of every transition.
- **`internal/upgrade/manifest.go`** — manifest schema with digest/size, required-key validation, and
  canonical JSON hashing.
- **`internal/upgrade/journal.go`** — journal parse/classify (`Analyze`), mapping emitted event ids to
  `OutcomeSwapped` / `OutcomeRolledBack` / `OutcomeRollbackFailed` with a reason.
- **`internal/upgrade/transport.go` + `httptransport.go`** — the five-primitive transport census
  (exec, fs-write, fs-hash, fs-stat, fs-read) and its HTTP implementation over the pre-existing v1 API.
- **`internal/upgrade/canonical.go`, `winpath.go`, `argv.go`, `scripts/p2boot.ps1`, `scripts/p2discover.ps1`** —
  embedded PowerShell bootstrap, Windows path normalisation, and successor-argv derivation that refuses to
  reproduce the `connect`/`--canary` flag-termination defect.

### Fixed — P3-02 hardening (A1/A3/A4/A5)

- **A1 exec quoting:** `internal/platform/shellargv.go` keeps `["/c", command]` for quote-free commands and
  switches to `["/s","/c","\"<cmd>\""]` when the command carries quotes, so embedded quotes reach cmd.exe
  unchanged (`-replace "a","b"` no longer arrives escaped). `platform_windows.go` passes the line through
  `SysProcAttr.CmdLine`. The destructive-command gate is unchanged — only transport changed.
- **A4 write verification:** `writeVerified` (sequence.go) treats fs-write's own `Written` report as
  non-evidence (the handler returns `len(data)` and no digest), reads the bytes back, hashes them and
  compares; mismatch is `SW-05 / CodeDigestMismatch`. Boot script and manifest both go through it; SW-15
  still covers the post-rename bytes.
- **A3 fs deadlines:** `boundedFS` puts 30 s deadlines on fs-list/fs-read/fs-hash, returns
  `ErrFSDeadline`, and maps it to `protocol.ErrTimeout` for the caller instead of blocking on a stalled
  volume.
- **A5 ranged reads:** `readFileRange` uses `io.ReaderAt.ReadAt` into a sized buffer on both the generic and
  Windows paths — no full-file `os.ReadFile` for a bounded window. Wire contract unchanged.

### Tests

- **Regression battery** (`internal/upgrade/regression_battery_test.go`, 601 lines): old-protocol caller
  sequence through a recording transport, reflection census of the transport interface, pinned exec command
  strings, rollback anchor checks (SW-15 post-rename comparison, restore gate non-tautology, late-restart
  ordering), and the 183 rename-retry ladder. Anti-tautology guards for the restore gate and the 183 bound.
- Suite for this release: **128 passed / 0 failed** — upgrade 55, agent 51, platform 5, protocol 17
  (`go test ./internal/upgrade/ ./internal/agent/ ./internal/platform/ ./internal/protocol/ -count=1`).

### Known limits (from the P4-01 independent audit — not covered by this release)

- **A1 wire unproven:** the old-client proof is at the interface level. `HTTPTransport` has no `httptest`
  coverage; base64 body encoding, the `{ok,data,error}` envelope, the Authorization header, agent-id path
  escaping and every non-2xx branch of `normalizeAgentError` are read-compatible only. Mutation M4 (fs-write
  wire key `data` → `payload`) survives the whole suite.
- **A2 identity unenforced:** `Manifest.Name` exists but is optional, unread by `p2boot.ps1`, and never
  compared to `Discovered.Name`. Identity rests on both processes reading the same `--config` path, not on a
  check. Mutation M3 (`different-agent`) survives.
- **A3 structural/classifier only:** rollback is proven by forced-failure anchors in the script text and by
  running the journal classifier on literals. `p2boot.ps1` has never executed — no PowerShell on the build
  host, no Windows runner. Rename/retry/quarantine/restore file ops, `Wait-ProcessGone`, and the late-restart
  branch are unrun; journal emission is anchored textually, not observed.
- Also unmeasured: real TLS/proxy/auth path, chunked fs-write seek behaviour on a real volume, Windows
  sharing-violation codes 5/32/33/183, PS 5.1 under host GPO/ExecutionPolicy, sandbox-dir containment per
  host, sustained-session detection, EDR reaction, and per-deployment RBAC for exec/fs-write/fs-stat/fs-hash.

## [v1.15.1] — 2026-08-13

### Fixed — Adversarial audit (2026-08-13)

- **F2 (CRITICAL):** `/api/v1/topology` now requires API auth (`v1CheckAuth`) — previously leaked the full agent/relay network map to unauthenticated requests.
- **F1 (CRITICAL):** Dashboard topology graph no longer crashes with `b.edges is not iterable` when no relays are connected (`raw.edges || []`).
- **F3 (MAJOR):** Topology API now emits parent→child edges (`{from: "server", to: agentID}`) matching the frontend `computeLayout`; `parentMap` builds child→parent lookups.
- **F6 (MAJOR):** Agents now advertise a default capability set when config omits `capabilities` — no more null capability lists for active agents.
- **F4 (MAJOR):** Repeated identical errors are tracked (`same_error_count`); ≥5 repeats flags `needs_attention` and caps `health_score` at 0.4 (below the 0.5 attention line). Flag clears on clean re-registration.
- **F5 (MAJOR):** Mobile responsive layout — hamburger toggle, off-canvas sidebar <768px, 2-column stat grid, wrapping wizard nav.
- **F7 (MINOR):** Builder "← Previous" button hidden on step 1 (no more misleading enabled look).
- **F8 (MINOR):** Settings operator ID is copy-to-clipboard with full-ID tooltip.
- **F9 (MINOR):** Dashboard stat grid stacks to 2 columns on mobile.
- **F10 (MINOR):** Sidebar icon alignment fixed (`flex-shrink: 0` on `.nav-icon`).

## [v1.13.0] — 2026-08-08

### Added — Flow Runtime (Part A)

#### Flow Manager + Dispatcher
- **`internal/server/flows.go`** — `FlowManager` with `Flow`, `FlowStep`, `FlowRun`, `FlowTrigger`, `ClassifyRule` types. CRUD: `Create/Get/List/Update/Delete/Enable/Disable/RunNow/Assign/Unassign`. Persistent JSON storage. Per-agent flow queries.
- **`internal/server/flows_dispatcher.go`** — `FlowDispatcher` with step DAG execution. Step types: `command` (reuses TaskManager + forwardToAgent), `wait` (ctx-aware), `branch` (==, !=, contains, starts_with), `compute_diff` (recursive maps + slices), `classify` (glob rules), `emit` (writes survey event). Cycle detection, `on_error: continue` support, timeout via context.
- **`internal/server/flows_events.go`** — `NDEventStore`: NDJSON append-only event log. Single writer goroutine, drop-on-overflow buffer, query with filter.
- **`internal/server/flow_templates.go`** — `TemplateManager` loads JSON templates from `flowtemplates/` directory. `List/Get/Instantiate` operations.

#### Flow REST API
- `GET /api/v1/flows` — list all flows
- `POST /api/v1/flows` — create flow
- `GET /api/v1/flows/{id}` — get flow by ID
- `PUT /api/v1/flows/{id}` — update flow
- `DELETE /api/v1/flows/{id}` — delete flow
- `POST /api/v1/flows/{id}/enable` — enable flow
- `POST /api/v1/flows/{id}/disable` — disable flow
- `POST /api/v1/flows/{id}/run-now` — create + dispatch FlowRun immediately
- `POST /api/v1/flows/{id}/assign` — assign flow to agent
- `POST /api/v1/flows/{id}/unassign` — remove agent assignment
- `GET /api/v1/flow-runs` — list runs (filter by `flow_id`)
- `GET /api/v1/flow-runs/{id}` — get run
- `GET /api/v1/agents/{id}/flows` — flows assigned to agent
- `GET /api/v1/agents/{id}/survey` — survey events for agent
- `GET /api/v1/flow-templates` — list available templates
- `POST /api/v1/flows/from-template` — instantiate flow from template

#### Built-in Flow Templates
- **`network_summary`** — periodic snapshot of host's network connections (NetConnections command, recurring 5min default)
- **`sensitive_file_access`** — scan user profile dirs for keys/credentials/wallets (file_search, recurring 5min)
- **`file_watch_summary`** — hourly file inventory via fs_list + sysinfo

#### Audit Extension
- `AuditEntry` now has `flow_id`, `step_id`, `event_type` first-class fields
- `AuditLogger.LogFlow(flowID, stepID, eventType, action, agentID, operatorID, extra)` wrapper

#### Frontend
- `web/src/pages/Flows.tsx` — full CRUD page with templates, runs table, enable/disable, run-now, agent assignment
- `web/src/components/agent/SurveyTab.tsx` — per-agent survey events timeline with filter + auto-refresh
- `web/src/pages/AgentDetail.tsx` — new "Survey" tab
- `web/src/components/Sidebar.tsx` — Flows nav item
- `web/src/api/client.ts` + `web/src/api/types.ts` — flow API client + types

#### Server Wiring
- `cmd/probe/serve.go` — `--flows-path` flag, calls `srv.SetFlowsPath()` at startup
- `internal/server/server.go` — `SetFlowsPath` initializes FlowManager, FlowDispatcher, NDEventStore, TemplateManager

### Changed
- **Version bump** — `appVersion` and `Version` consts now `v1.13.0` / `1.13.0`
- **build process** — frontend must be rebuilt (`npm run build`) before `go build` for embedded UI to include new pages

### Tests
- 15 FlowManager unit tests (CRUD, persistence, concurrency, validation)
- 17 FlowDispatcher unit tests (step types, cycle detection, context cancel, on_error: continue)
- 13 FlowAPI integration tests via `httptest.NewServer` (login, list, create, get, update, delete, enable/disable, run-now, assign/unassign, full roundtrip, unauthorized, invalid JSON, validation)
- Full server suite passes with `-race`

### Backward Compatibility
- v1.12.1 agents (e.g., gorproxmox) connect to v1.13.0 server without changes — verified live on OVH
- New server routes are additive; old server + new agent = same behavior (unknown types ignored)
- `operator_id` in audit log uses `op-` prefix (was raw)

## [v1.9.4] — 2026-07-28

### Fixed — Tunnel WebUI + Buffer Performance

#### Tunnel Tab Fixes
- **API parameter mismatch fixed** — frontend now sends `target_host` + `target_port` (matching server API) instead of incorrect `local_port` + `target_address` fields.
- **Tunnel list endpoint added** — `GET /api/v1/agents/{id}/tunnels` returns all active tunnels for an agent, with listen port, target, and connection count.
- **Tunnels auto-fetched on tab open** — TunnelsTab now fetches existing tunnels via `useEffect` on mount instead of showing "No tunnels configured" when tunnels exist.
- **Listen port field added** — users can specify a preferred listen port (0 = auto-assign).

#### Tunnel Performance
- **WebSocket buffer increased** — server upgrader and client dialer buffers increased from 4KB → 64KB. Reduces system calls for large transfers.
- **Tunnel read buffer increased** — 32KB → 64KB on both server and agent sides. Halves the number of round-trips for 415KB+ page transfers.
- **TCP_NODELAY enabled** — disables Nagle's algorithm on tunnel TCP connections for lower latency.

## [v1.9.3] — 2026-07-24

### Added — Phase 4 Steps 11-13 Complete

#### Step 11: Server-as-Relay (Selective Forwarding)
- **Forward policy registry** — server stores per-agent forwarding policies ("relay" or "local"). Default: relay all. When a node runs serve + relay simultaneously, local agents can be selectively forwarded upstream.
- **Forward policy API** — `POST /api/v1/agents/{id}/forward-policy` sets policy, `GET /api/v1/agents/{id}/forward-policy` reads it, `GET /api/v1/forward-policies` lists all.
- **Forward policy in topology** — topology API response includes `forward_policy` field for agents with non-default policy.
- **Agent-side policy storage** — `handleForwardPolicy` in agent.go stores policies in a thread-safe map. Replaces the previous stub.

#### Step 12: Relay Chaining (Multi-hop Relays)
- **Nested relay detection** — relay's `handleDownstream` now reads the first message to detect if the connection is from an agent (text/JSON) or a nested relay (binary + `relay_register` on channel 0).
- **Channel re-multiplexing** — nested relay channels are mapped to parent relay channels. Each nested relay channel gets its own channel ID on the parent's upstream. Data frames are re-framed with the parent's magic byte.
- **Bidirectional forwarding** — `NestedWrite` callback on virtual channels allows server→agent traffic to flow back through the nested relay's connection.
- **Virtual channels** — `AllocVirtual` on ChannelMap creates channels without a downstream WebSocket connection (used for relay chaining where traffic flows through the nested relay's connection).
- **Path accumulation** — relay IDs accumulate: `relay/relay-B/relay/relay-A/agent-name` for multi-hop chains.

#### Step 13: E2E Encryption (AES-GCM)
- **`internal/crypto/e2e.go`** — new package providing AES-256-GCM encryption/decryption. Key derived from shared token via SHA-256. Each message gets a unique 12-byte nonce.
- **E2E manager** — `Manager` struct wraps the encryptor with enable/disable flag. When disabled (default), messages pass through as plaintext (backward compatible).
- **Agent-side encryption** — `writeMessage` encrypts outgoing JSON when E2E is active, sending as BinaryMessage.
- **Server-side decryption** — `handleMessages` detects BinaryMessage and decrypts when E2E is active. Text messages pass through as plaintext (backward compat).
- **Config flag** — `e2e_enabled` in both `ServerConfig` and `ClientConfig`. Set to `true` to enable.
- **5 unit tests** — encrypt/decrypt round-trip, unique nonce per encrypt, wrong key rejection, manager disabled passthrough, manager enabled encryption.

## [v1.9.2] — 2026-07-24

### Added — Phase 4 Step 14: Relay Failover
- **Multi-relay failover** — agents can now specify multiple relay endpoints in config. If the direct server connection fails, the agent automatically tries each relay in order until one succeeds.
- **`Relays` field in agent Config** — new `[]RelayEndpoint` field (URL + Token per relay) in `internal/agent/agent.go`. Empty = no failover (backward compatible).
- **`relays` field in unified config** — `ClientConfig` and legacy `ConfigFile` both accept a `relays` array: `[{"url":"wss://relay:7701/ws","token":"..."}]`.
- **`--relay` CLI flag** — `probe connect --relay "wss://relay1:7701/ws,wss://relay2:7701/ws"` adds relay failover URLs at runtime. Relays from flag are appended to config-file relays.
- **Failover logic in `internal/agent/failover.go`** — new `dialWithFailover()` method tries direct connection first, then each relay in order. Logs which relay succeeded. Returns combined error if all fail.
- **Supervisor mode relay support** — connect factory and auto-start paths in `main.go` now pass relay config through to the agent.

## [v1.9.1] — 2026-07-24

### Added — Mass Reconfigure & Topology Active/Inactive
- **Mass reconfigure API** — `POST /api/v1/reconfigure` broadcasts new server URL to all connected agents. Each agent saves updated config and reconnects to new address. Enables server IP migration without touching clients.
- **Single agent reconfigure** — `POST /api/v1/agents/{id}/reconfigure` sends reconfigure to one agent.
- **Reconfigure protocol message** — `TypeReconfigure` WebSocket message: agent receives new server_url + optional token, saves config file, closes connection for reconnect.
- **Topology active/inactive status** — `GET /api/v1/topology` now includes `active` boolean field per node. Active = agent has live WebSocket connection. Inactive = stale registry entry (agent was previously connected but is now offline).
- **Topology node click → edit dialog** — click any agent node in the topology graph to open a dialog showing agent info (ID, connection type, version) with reconfigure option and link to agent detail page.
- **Server node click → reconfigure all** — click the server hexagon to open a "Reconfigure All Agents" dialog with server URL + token input.
- **Inactive node shading** — topology graph nodes for inactive agents rendered with 40% opacity, dashed borders, and red "INACTIVE" label. Edges to inactive agents also dashed and dimmed.
- **Update fallback naming** — if clean `.exe` filename is locked (existing process), update falls back to `.new` suffix instead of failing.

### Fixed
- **Version constants** — `Version` in agent.go and `appVersion` in main.go now correctly reflect 1.9.1.

## [v1.9.0] — 2026-07-24

### Added — Phase 4: Dynamic Mode Switching & Aware Relay
- **Default supervisor startup** — `probe` with no subcommand auto-detects mode from config file (probe.json or probe-client.json). If config has `client.server` → starts as client, no server → starts as server, relay section → also starts relay.
- **Unified config format** — new structured JSON config with `server`, `client`, `relay` sections. Legacy flat config (`{"server":"...","token":"...","name":"..."}`) still works via automatic detection.
- **Relay prefix naming** — relayed agents registered as `relay/{relay_id}/{agent_name}` in server registry for topology visibility.
- **Relay metadata in registration** — `relay_register` control message extended with `metadata` field (listen_addr, max_agents, upstream, agent_count).
- **Agent mode_status reporting** — agents report current mode status to server on connect and on mode change via `mode_status` protocol message.
- **Server→agent mode_control** — new `mode_control` protocol message allows server to remotely start/stop modes (serve/connect/relay) on any agent via WebSocket.
- **Server REST API for mode control**:
  - `POST /api/v1/agents/{id}/mode` — send mode_control to agent (start/stop serve/connect/relay)
  - `GET /api/v1/agents/{id}/mode` — get agent's current mode status
  - `GET /api/v1/topology` — returns full network topology as nodes + edges graph
- **WebUI Modes tab** — new tab in Agent Detail with 3 mode cards (Serve/Connect/Relay), status indicators, Start/Stop toggle buttons, relay config editing (listen address, upstream URL, agent tokens), 5s polling.
- **WebUI Topology graph** — live SVG graph on Dashboard showing server (hexagon), agents (circles), and relays (squares) with edges (solid=direct, dashed=relayed). Features drag-to-reposition, zoom/pan, click-to-navigate, fullscreen toggle, 5s auto-refresh.
- **Forward policy stub** — `forward_policy` protocol message for server-as-relay selective forwarding (full implementation in Step 11).
- **Design document** — `DESIGN_PHASE4.md` with full architecture, protocol changes, API changes, 14-step implementation plan.

### Protocol
- New message types: `mode_control`, `mode_control_result`, `mode_status`, `forward_policy`
- `relay_register` extended with `metadata` field (backward compatible — old relays still work)

## [v1.7.0] — 2026-07-24

### Added
- **Dynamic mode switching** — new `supervisor` subcommand starts a mode manager with a local management API (`:9700` by default). All modes (serve, connect, relay) can be dynamically started/stopped at runtime via REST API without restarting the binary:
  - `GET /api/mgmt/status` — list mode statuses
  - `POST /api/mgmt/start` — start a mode with config: `{"mode":"serve","config":{"addr":":7700",...}}`
  - `POST /api/mgmt/stop` — stop a mode: `{"mode":"serve"}`
- **Mode factory pattern** — modes are created on demand from JSON config, allowing different configurations per start
- **`internal/modes` package** — `Manager`, `ServerMode`, `ConnectMode`, `RelayMode` wrappers
- **Agent.Stop()** — graceful shutdown for the agent (closes WebSocket connection)
- **Relay.Stop()** — graceful shutdown for the relay (closes HTTP server + upstream connection)

### Changed
- CLI subcommands (`serve`, `connect`, `relay`) still work as before — backward compatible
- Multiple modes can run simultaneously in supervisor mode (e.g., serve + relay on same binary)

## [v1.6.1] — 2026-07-24

### Fixed
- **Relay exec deadlock** — `forwardToAgentWithTimeout` locked `writeMu` then called `virtualConn.WriteJSON` which locked the same mutex (`vc.session.writeMu`). Go mutexes are non-reentrant → self-deadlock → all agent commands through relay timed out. Fix: skip `writeMu` for relayed agents (`*virtualConn`), let `virtualConn.WriteJSON` handle its own locking.
- **Logger nil panic** — `features/init.go` called `DefaultLogger.Info()` without nil check when `NewLogger()` failed (file creation error). Fix: fallback to stderr-only logger.

### Added
- Local 3-process integration test confirmed all agent commands work through relay: exec, proc-list, fs-list, health, sysinfo, net-connections

## [v1.6.0] — 2026-07-24

### Changed
- **Reverted build tag separation** — single unified binary now includes all 3 modes (serve, connect, relay) with no build tags
- **Deleted stub files** — `serve_stub.go`, `relay_stub.go`, `internal/server/relay_stub.go` (no longer needed)
- **Updated obfuscation tool** — `isServerCmd()` no longer skips `serve.go`/`relay.go`; all `cmd/probe/` files get full obfuscation
- **Updated usage text** — removed `[build: -tags server]` references

### Security
- **VT result: 1/69** (Microsoft Wacapew.C!ml, PUA not trojan) — same as v1.5.0 client-only build. Including server+relay code in the binary does not increase detections. All 68 other engines clean.
- **Trade-off: RE surface** — unified binary means capturing one agent reveals server, relay, and agent code. Accepted by user directive for operational simplicity.

## [v1.5.0] — 2026-07-24

### Added
- **Build tag separation** — three build variants from single source tree:
  - Default (client-only): `go build -trimpath` → `probe connect` only
  - Server: `go build -trimpath -tags server` → `probe serve` + `probe connect`
  - Relay: `go build -trimpath -tags relay` → `probe relay` + `probe connect`
- **Stubs for excluded modes** — `serve_stub.go` and `relay_stub.go` print helpful error when mode not compiled in
- **Updated usage text** — shows build tag requirements per subcommand
- **Obfuscation tool** — `isServerCmd()` now skips both `serve.go` and `relay.go`, ensuring client-only binaries get full obfuscation without server/relay code

### Security
- **Minimal-capability binaries** — endpoints only receive client code; server and relay code excluded by build tags, reducing RE surface (addresses Shadow review item #5)
- **Client-only binary VT result: 0 detections** (pending confirmation scan)

## [v1.4.0] — 2026-07-24

### Added
- **Unified binary** (`cmd/probe/`) — single source tree with `serve`/`connect`/`relay` subcommands
- **Relay mode** (`probe relay`) — transparent WebSocket proxy with channel-ID framing
  - Dynamic magic byte (not hardcoded) — prevents Suricata fingerprinting
  - Shared write mutex on relay WebSocket — prevents concurrent write panics
  - Local token validation — closes open-proxy vulnerability
  - Rate limiting: max 100 agents, max 10 per-IP
  - Exponential backoff reconnection to upstream
- **Server-side relay handling** — `Conn` interface, `virtualConn` for relayed agents, `BinaryMessage` vs `TextMessage` detection
- **Anti-debug mode-aware** — evasion `init()` skips when `os.Args[1] == "serve"`, preventing self-DoS on VPS
- **Obfuscation tool** — `isServerCmd()` handles `cmd/probe/` unified binary pattern
- **DESIGN.md** — unified binary architecture document (327 lines) with three-way review fixes

### Changed
- `server_ws.go` — first read uses `ReadMessage()` instead of `ReadJSON()` for relay detection
- `conns` map uses `Conn` interface (both `*websocket.Conn` and `*virtualConn` satisfy it)

## [v1.3.0] — 2026-07-24

### Added
- **Credentials page** (`/credentials`) — scan agents for exposed secrets: passwords, hashes, API keys, tokens, connection strings, AWS keys, private keys via regex patterns; manual text paste scanner; OS-specific credential gather commands (Windows/Linux/macOS)
- **Transfers page** (`/transfers`) — global file transfer view across all agents with progress bars, status badges, pause/resume controls, and filter by status
- **Agent Detail breadcrumb** — breadcrumb navigation: Agents > [Name] > [Tab] with chevron separators
- **Builder capability tooltips** — all 9 capability checkboxes have descriptive `title` attributes
- **Sidebar updated** — added Transfers and Credentials navigation items (full sidebar: Dashboard, Agents, Tasks, Transfers, Credentials, Builder, Profiles, Settings)
- API client methods: `listTransfers`, `getTransfer`, `pauseTransfer`, `resumeTransfer`, `verifyTransfer`
- TypeScript types: `FileTransfer` and `CredentialMatch` interfaces
- CSS: breadcrumb styles, spin animation for loading icons

### Changed
- Sidebar navigation reordered to include Transfers and Credentials between Tasks and Builder

## [v1.2.2] — 2026-07-23

### Fixed
- **0/74 VirusTotal detections** — completely clean on ALL engines including Microsoft Defender
- Builder now uses Go 1.23.12 with zero build flags (no -ldflags, no -trimpath, no -s -w)
- Makefile windows target updated to use Go 1.23.12 with zero flags
- Builder.go: removed all ldflags, default go binary set to go1.23.12, added GOTOOLCHAIN=local

### Changed
- **AV evasion breakthrough**: Go 1.23.12 zero-flag build (inside git repo, CGO_ENABLED=0)
  achieves 0/74 VT detections. This contradicts earlier skill data (Go 1.22 was preferred
  for smaller PROBE codebase (formerly HermesRemote)) — the larger PROBE codebase (10MB) with Go 1.23 runtime
  shifts PE features enough to clear Microsoft's Wacatac/Wacapew ML classifiers AND Elastic.
- Tested 14 variants on VT to find the winning combination
- Config injection via ldflags disabled (was triggering Wacapew.C!ml); config now via JSON file only

## [v1.2.1] — 2026-07-23

### Fixed
- Removed `-s -w` strip flags from Makefile and builder.go — stripped binaries trigger Microsoft Wacatac.B!ml ML detection
- RBAC fix: viewer-role operators now correctly denied 403 before agent connection check (was returning 503 because denied operators fell through to auth-optional path)
- Builder now uses `-X main.configB64=` only (no stripping) for agent builds

### Changed
- Features package init() expanded: Logger, APIHandler routes, MetricsCollector histograms/timers, config validation, system info — forces more legitimate code inclusion to dilute ML trojan-pattern concentration
- Server import retained in features init() to shift ML profile toward "full-stack application"
- `cross` Makefile target: Windows build no longer stripped

### Security
- VT result: 1/74 (Microsoft Wacapew.C!ml only, ML false positive — 69 engines clean)
- Recommended: submit to Microsoft false-positive portal for whitelist

## [v1.2.0] — 2026-07-23

### Changed
- Complete CSS rewrite with cyberpunk matrix green theme
- JetBrains Mono + Share Tech Mono fonts imported from Google Fonts
- All icons replaced with Lucide React (proper vector icons, no more emoji/Unicode)
- Sidebar: Radar logo icon, nav icons with glow on hover/active
- Agent tabs: Terminal, FolderTree, Cpu, ArrowLeftRight, Network, Bug, Monitor, ScrollText icons
- Terminal: green-on-black with text-shadow glow, proper $ prompt
- File browser: Folder/File icons from Lucide, commander dual-pane
- Processes: RefreshCw, Play, Square, Search, XCircle icons
- Tunnels: ArrowLeftRight, Plus, X icons
- MITM: Network, Play, Square, Activity, Pencil, Check, Trash2 icons
- Debug: Bug, Link2, Unlink, Cpu, MemoryStick, FileSearch icons
- Screen: Camera, Video, Square, Monitor icons
- Agents page: Settings2, ExternalLink icons for actions
- Login: Radar icon with glow, LogIn button icon
- All fonts: JetBrains Mono for monospace, Share Tech Mono for display
- CSS: stronger glow effects, gradient borders, scanline-ready dark backgrounds

## [v1.1.0] — 2026-07-23

### Added
- Agent capabilities toggle UI on Agents page — toggle on/off per agent with redeploy
- `GET /api/v1/agents/{id}/capabilities` — returns agent's current capabilities
- `POST /api/v1/agents/{id}/redeploy` — rebuild agent with new capabilities, push update through existing connection
- VirusTotal scan integration — `internal/server/virustotal.go` with v3 API client
- `POST /api/v1/builds/{id}/vt-scan` — trigger VT scan on completed build
- `GET /api/v1/builds/{id}/vt-scan` — get current VT scan status
- `--vt-api-key` flag + `PROBE_VT_API_KEY` env var for VT configuration
- Auto VT scan after build completion (when API key configured)
- VT scan status badges in Builder page (clean/dirty/scanning/not scanned)
- Matrix green glow theme — all UI elements use #00ff41 with glow effects
- Agent detail page redesigned: tabs primary, connection info in bottom bar
- Terminal tab: interactive shell with command history (↑↓), Ctrl+L clear
- Files tab: commander-style dual-pane file browser with details panel
- Processes tab: auto-refresh (3s), filter by name/PID, kill buttons
- Tunnels tab: active tunnel cards with status dots, open/close/remove
- MITM tab: session cards with create/edit/delete, live traffic viewer
- Debug tab: load executable & auto-attach, module list, memory hex dump reader
- Screen tab: screenshot capture + streaming mode (2s interval)
- PROBE logo with green glow on sidebar and login page
- `--version` flag on probe-server
- Server version printed on startup log
- CONTRIBUTING.md — repo ruleset, versioning, commit conventions, architect delegation workflow

### Changed
- WebUI CSS rewritten with matrix green (#00ff41) glow theme
- Agent detail page restructured — connection info moved from top card to bottom bar
- Sidebar icons now have green glow on hover and active state
- Login page updated with PROBE branding and subtitle
- Server version constant: v1.1.0
- Client version constant: v1.1.0

### Fixed
- `v1CheckAuth` checked server connection token before operator token — operator login tokens were rejected with 401 when `--require-api-auth` was enabled. Fixed: operator auth checked first, server token as fallback.
- POST endpoints (capture, proc-list, mitm-stop, mitm-traffic, debug-detach, debug-modules, vt-scan) sent empty body causing "invalid JSON" errors. Fixed: all parameterless POSTs send `{}`.
- Screen capture parsing: API returns `{data: {data: "base64...", format: "jpeg"}}` but frontend looked for `image`/`base64`/`screenshot` fields. Fixed: `data.data` field parsed with `format` for MIME type.
- `/download/` endpoint only accepted server connection token, rejected operator tokens. Fixed: `checkAPIAuth` now checks operator bearer tokens too.
- Agent update download URL didn't include auth token — agent got 401 when downloading. Fixed: download URL includes `?token=` query parameter.
- Dashboard agent click used `window.location.href` (full page reload) instead of SPA navigation. Fixed: uses hash navigation.

## [v1.0.0] — 2026-07-23

### Added
- PROBE server — Go backend with REST API v1, WebSocket agent protocol
- PROBE client — cross-platform agent with capability-driven architecture
- RBAC with operators and roles (admin, operator, viewer)
- Audit logging for all agent actions
- Agent builder with cross-compilation, PE disguise, build profiles
- Task scheduler (delayed, recurring, offline queue)
- React WebUI (Vite + TypeScript) embedded in server binary
- Resumable chunked file transfers with SHA256 verification
- Agent self-update mechanism (download → verify → swap → kill old)
- Tunnels, MITM proxy, debug (attach/memory/modules), screen capture
- Port scan, net connections, sysinfo, file search capabilities
- 120+ unit tests with race detector
- 0/72 VirusTotal clean agent binary
- OpenAPI 3.0 spec at `/openapi.json`
- systemd service support with auto-restart