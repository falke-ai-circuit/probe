# PROBE Architecture — startup and peer-listener invariants

This document records invariants that are easy to break because the server has
two startup entry points and two sources of listener configuration. Code
references are to `internal/server/server.go` and `internal/server/peers.go`.

## Server startup: `Start` and `StartTLS` are one contract

**Invariant:** any startup step added to `(*Server).Start` must also be added
to `(*Server).StartTLS`. The two functions are two writers to the same startup
sequence; drift between them is a defect, not a refactor. (v1.21.0 shipped with
TLS mode missing peer bootstrap; v1.21.1 restored parity.)

The shared startup spine, in order, is:

1. Load failure gates: forward records, revocations, identities and K2
   enrollment.
2. Build the mux and call `registerRoutes`.
3. Call `ensureServerIdentity` — before the handler wrap in both paths.
4. Wrap the mux: UI handler (if embedded), then `securityHeaders`, then
   `blacklist`, then `ipFilter`.
5. Construct the `http.Server`.
6. Start token rotation, the task scheduler and the agent ping probe.
7. `go s.bootstrapPeers()` — load `servers.json` and dial every enabled
   persisted peer.
8. Register the `OnShutdown` hook that stops `s.flowEvents` and `s.flows`.

`StartTLS` has four TLS-only differences and no others: certificate/key
override, the `tls.Config` (including the optional client CA), the
`tlsSniffListener`-wrapped `net.Listen` + `ServeTLS`, and the optional
transition-mode plaintext listener. TLS-only blocks must not touch the mux,
peer manager or identity before the shared spine runs.

Regression cell: `TestP48_01_TLSRestartBootstrapsDefaultPeer` in
`internal/server/p4801_tls_peer_fix_test.go` restarts a TLS-mode server from a
persisted `default_peer` and requires `link_state` to reach `connected` without
an API write.

## Peer listener validation

A peer's optional `listen` address is a downstream listener on the same
process as the server, so it must not collide with the server's own `--addr` or
`--tls-addr`.

- **Normalisation** (`normalizePeerListen`): parse `host:port`; require a
  decimal port in `0..65535`; lowercase the host and drop a trailing dot.
  Wildcard spellings (`:port`, `0.0.0.0`, `[::]`) compare as `*`; loopback
  spellings (`localhost`, `127.0.0.0/8`, `::1`) compare as `loopback`; other
  IPs use their canonical form. A bare `hostname` without a port is invalid.
- **Collision** (`peerListenCollides`): same port AND either side is `*` or
  both sides land in the same canonical host bucket. Port `0` is ephemeral and
  is exempt. An empty `listen` means "no downstream listener" and is always
  valid.
- **Server check** (`validatePeerListen`): compare the normalised peer listen
  against both `s.addr` (`--addr`) and `s.tlsAddr` (`--tls-addr`).

Error contract at `POST /api/v1/peers` and `PUT /api/v1/peers/{id}`:

| Condition | HTTP | Error code |
|---|---|---|
| Malformed listener | 400 | `PEER_LISTEN_INVALID` |
| Same bind as `--addr` or `--tls-addr` | 400 | `PEER_LISTEN_CONFLICT` |

At boot, a persisted enabled peer whose listener collides is validated before
spawn: it logs exactly one `[peers] <id>: fatal config error: … — peer not
started` line and is not started, so no downstream bind-retry loop runs.

Operationally, a peer that needs a downstream listener must be given a free
port; an uplink-only peer sets `listen` to `""`. The server's own addresses are
never valid peer listeners.
