# P33-15 — PEER RELAY wss CA GAP: peer record carries ca_pem, relay verifies wss:// without skip-verify

**Commit:** 767e6278dd9e45dc2dc07e0fa61c47b6a5378762
reviewed_by: reviewer
verdict: NEEDS-REVIEW
verdict_sha_of_head: 767e6278dd9e45dc2dc07e0fa61c47b6a5378762

- unit: P33-15 (wf_probe1, milestone P33)
- base: 6d059cd1349c01d10ceb6807316092de07900272 == origin/main at dispatch
- repo: /opt/data/workspace-operative/probe (main), pushed
- artefact: /opt/data/tmp/probe123/P33/P33_15_RELAYCA.md
- record: .workflow/coder/P33_15_RELAYCA.md (probe main)
- research_leg: NONE

## Gap measured (P33-10 §3)

`/opt/data/tmp/probe123/P33/P33-10_RADXA.md:64-69` — `PUT /api/v1/peers/radxa-e54c {"upstream":"wss://139.99.209.235:443/ws"}`
was accepted, then the relay refused to dial:

```
[relay] candidate 1/1 wss://139.99.209.235:443/ws skipped: wss upstream without CA: wss:// dial refused:
no CA certificate configured and verification cannot proceed — provide the server's CA cert (cert / --cert-file),
or opt out explicitly with PROBE_TLS_SKIP_VERIFY=true
```

Root cause: `peerManager.buildRelay` never set `relay.Config.UpstreamCAFile`; `defaultPeerRecord` had no CA
field; only `cmd/probe/relay.go --upstream-ca` set it.

## Chosen change (the smaller one, stated)

Per-peer `ca_pem` on the existing `default_peers` record, carried in memory as PEM bytes through a new
`relay.Config.UpstreamCAPEM` field and parsed by `protocol.TLSConfigForPEM` (the same parser/floors the
agent's builder `ca_pem` already uses). It is smaller than resolving the builder CA for every wss peer
(no new resolution path, no file writes) and it is per-peer, which A2 requires: a global builder-CA
fallback could not be given a wrong CA per peer.

## Changes (file:line)

- `internal/server/servers.go:375` — `defaultPeerRecord.CAPEM string json:"ca_pem,omitempty"`,
  persisted in `servers.json` under `default_peers[id].ca_pem`.
- `internal/server/peers.go:175-206` — `validatePeerCAPEM`: empty = valid (keeps P19-01 refusal);
  requires ≥1 parseable `CERTIFICATE` PEM block; refuses `PRIVATE KEY`/key material; accepts a self-signed
  leaf as its own anchor (matching the builder, P33-07F).
- `internal/server/peers.go:487-489` — `buildRelay` sets `relay.Config.UpstreamCAPEM: []byte(rec.CAPEM)`.
- `internal/server/peers.go:1002` — `peerConfigView.CAPEM json:"ca_pem,omitempty"` (GET/inspector view,
  `snapshot` fills it at `:959`); public material echoed like `identity_fp`; audit map untouched (no PEM
  in audit; never logged).
- `internal/server/peers.go:1018` — `equal()` compares `CAPEM`, so a PUT that only changes the CA rebuilds
  and reconnects the relay (trap: without this the PUT is treated as a no-op).
- `internal/server/peers_api.go:52,121-126,165,187,218-221,270-271,285` — `peerBody.CAPEM *string
  json:"ca_pem"`: POST accepts `ca_pem`; PUT with `ca_pem` set replaces it, omitted keeps the stored CA
  (routine PUT cannot drop verification), explicit `""` clears it; bad PEM or key material → `400
  PEER_CA_INVALID`; PUT response and POST view include `ca_pem`.
- `internal/relay/relay.go:141-144` — `Config.UpstreamCAPEM []byte`.
- `internal/relay/candidates.go:100-107` — wss candidates: non-empty `UpstreamCAPEM` → `TLSConfigForPEM`
  (hard error on bad PEM, no skip-verify arm); else the old `TLSConfigFor(UpstreamCAFile)` path
  (`wss upstream without CA` refusal unchanged).
- `CHANGELOG.md` — `[Unreleased]` Added entry for peer relay wss ca_pem.
- `internal/server/p3315_relay_ca_test.go` (NEW, 321 lines) — 4 cells:
  - `TestP3315_PeerCAPEMRoundTrip` — POST/PUT/GET round-trip, omit-keeps, `""`-clears, garbage/private-key/empty-block 400.
  - `TestP3315_RelayWSSWithCA` — real TLS upstream (`wss://127.0.0.1:<port>/ws`, self-signed cert for 127.0.0.1), real dialing server with `ca_pem`, `PROBE_TLS_SKIP_VERIFY=""` and `protocol.SetSkipVerify(false)`.
  - `TestP3315_RelayWSSWrongCA` — unrelated CA PEM: handshake fails `x509: certificate signed by unknown authority`, never connected.
  - `TestP3315_RelayWSSMissingCA` — no `ca_pem`: P19-01 loud refusal, never connected.

## Cell output

```
$ go test ./internal/server -run 'TestP3315_' -count=1 -v
=== RUN   TestP3315_PeerCAPEMRoundTrip
--- PASS: TestP3315_PeerCAPEMRoundTrip (0.51s)
=== RUN   TestP3315_RelayWSSWithCA
    p3315_relay_ca_test.go:244: positive cell: link_state=connected ca_pem=619 bytes redirect_to=<nil>; relay_register present; skip-verify off
--- PASS: TestP3315_RelayWSSWithCA (0.57s)
=== RUN   TestP3315_RelayWSSWrongCA
    p3315_relay_ca_test.go:277: negative wrong-CA log: 2026/12/29 19:51:21 [relay] candidate 1/1 wss://127.0.0.1:46273/ws skipped: tls: failed to verify certificate: x509: certificate signed by unknown authority
--- PASS: TestP3315_RelayWSSWrongCA (0.84s)
=== RUN   TestP3315_RelayWSSMissingCA
    p3315_relay_ca_test.go:312: negative missing-CA log: 2026/12/29 19:51:23 [relay] candidate 1/1 wss://127.0.0.1:46535/ws skipped: wss upstream without CA: wss:// dial refused: no CA certificate configured and verification cannot proceed — provide the server's CA cert (cert / --cert-file), or opt out explicitly with PROBE_TLS_SKIP_VERIFY=true
--- PASS: TestP3315_RelayWSSMissingCA (1.86s)
ok  github.com/falke-ai-circuit/probe/internal/server  3.782s
```

Evidence log: `/opt/data/tmp/probe123/P33/p3315_cells.log` (EXIT=0).

## Verdict table

| Item | Method | Evidence from disk | Verdict |
|------|--------|--------------------|---------|
| A1 peer-relay wss dial with CA succeeds without skip-verify | `go test ./internal/server -run TestP3315_RelayWSSWithCA -count=1 -v`; `PROBE_TLS_SKIP_VERIFY=""` + `protocol.SetSkipVerify(false)` in `p3315Server`; real TLS upstream; asserts `link_state=connected`, upstream `relay_register` row present, no refusal/skip line in captured log | `p3315_cells.log`: `positive cell: link_state=connected ca_pem=619 bytes ... relay_register present; skip-verify off`; old refusal quoted above from P33-10 and reproduced by the missing-CA cell (`wss upstream without CA: ... PROBE_TLS_SKIP_VERIFY=true`) | PASS |
| A2 wrong/missing CA still fails closed | `TestP3315_RelayWSSWrongCA`, `TestP3315_RelayWSSMissingCA` (never connected within 12s loop, asserts exact failure text, asserts no `verification SKIPPED`); PUT invalid PEM/key material → 400 `PEER_CA_INVALID` (`TestP3315_PeerCAPEMRoundTrip`) | `p3315_cells.log`: `[relay] candidate 1/1 wss://127.0.0.1:46273/ws skipped: tls: failed to verify certificate: x509: certificate signed by unknown authority`; `[relay] candidate 1/1 wss://127.0.0.1:46535/ws skipped: wss upstream without CA: ... PROBE_TLS_SKIP_VERIFY=true`; all 4 cells PASS | PASS |
| A3 suite counts | `go test ./internal/server -count=1 -timeout 1800s`; `go test ./internal/relay -count=1`; peer regression `-run 'TestP1702\|TestP1703\|TestP1901\|TestP2505R\|TestP3020'`; `go build ./...`; `go vet ./...`; `gofmt -l` on touched files | server package: `ok github.com/falke-ai-circuit/probe/internal/server 488.702s` `EXIT=0` (`/opt/data/tmp/probe123/P33/p3315_server.log`); relay package: `ok .../internal/relay` (P19-01 incl.); peer/regression selection: `ok ... 2.406s`; `go build ./...` exit 0; `go vet ./...` exit 0 (log 0 bytes, `/opt/data/tmp/probe123/P33/p3315_vet.log`); touched files gofmt-clean | PASS |

Full server package ran alone after the change and passed (no pre-existing failure surfaced in this run;
P3110A/P3113 were remediated in P33-08X at `f803b8f`; prior load-induced flakes not seen here).

## Open item

- An operator with only the builder-embedded CA must still paste that PEM into `ca_pem` on the peer PUT
  (or create the peer with it). Auto-defaulting a wss peer to the server's own builder CA was not added:
  it would mask a wrong-CA misconfiguration and is not needed for A1/A2. Follow-up if desired.
- `ca_pem` is echoed on GET (public certificate, brief requires inspector visibility); logs and audit
  entries do not carry it (validated: audit map untouched; cells assert no skip/refusal lines on success).
