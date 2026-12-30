# P34-04 — CHAIN VIEW: relay-fallback clause (transport + WAN observe bound)

unit: P34-04
owner: coder=coder
workflow: wf_probe1 / P34
reviewed_by: reviewer
verdict: PASS
sha: 6111faa
verdict_sha_of_head: 9b5f04d

Repo: /opt/data/workspace-operative/probe (main). All commands 2026-12-30
07:50–09:05Z.

## A1 — chainHop carries transport

- `internal/server/linkcounters.go:341` — `chainHop` gains:
  `Transport string `json:"transport,omitempty"` // P34-04: the hop's own reported upstream transport (relay status upstream.transport; e.g. "443")`
- Source field: `internal/server/linkcounters.go:391` — `relayStatusDoc.Upstream.Transport string `json:"transport"`` mirrors the relay's own `internal/relay/status.go:47` (`UpstreamStatus.Transport`, P21-09: the port the winning candidate actually dialled).
- Populated in `observeChains` at `internal/server/linkcounters.go:554`: `relayHop.Transport = doc.Upstream.Transport` (only when the hop's status read succeeded; a down hop has no claimed transport).
- JSON shape (live, see A3):
  `{"id":"relay-slow-live","role":"relay","state":"up","transport":"443","link":{...},"observed":true}`

## A2 — observe bound change

- `internal/server/linkcounters.go:60` — `chainObserveTimeout` **300ms → 2s**
  (`300 * time.Millisecond` → `2 * time.Second`), comment cites the reason:
  300ms was a loopback measurement; the Hetzner relay status read
  (P23-06) measured **0.78–0.84s RTT** and therefore read `state=down` with
  `context deadline exceeded`. 2s covers that round trip with ~2.4x headroom
  while a black-holed hop still costs at most 2s.
- Both the `context.WithTimeout` (`:699`) and the `http.Client{Timeout}`
  (`:706`) use `chainObserveTimeout`; `observe_bound_ms` in the response now
  reports `2000`.
- `internal/server/p2108_chain_test.go:594` — black-hole elapsed check raised
  from a hard-coded `time.Second` to `chainObserveTimeout+time.Second` so the
  bound test remains a bound test after the intentional increase.
- New cell `internal/server/p3404_chain_transport_test.go` stages a 400ms
  status hop (old 300ms bound would time it out) and asserts chain state
  `up`, hop state `up`, and `transport == "443"`.

## A3 — live proof (>300 ms hop reads state up with transport)

`tc`/`ip` are absent in this container (`tc: command not found`, uid 10000),
so netem could not be used; the Hetzner relay was not touched. Instead the
slow hop was staged for real against the built binary: a Python HTTP responder
on `127.0.0.1:7814` sleeping **400ms** before returning the relay status doc
(`upstream.transport="443"`), and a real WebSocket `relay_register` to a
scratch `probe serve` (`127.0.0.1:7815`, binary built from this commit's
tree) declaring `listen_addr=127.0.0.1:7814`.

Request: `GET /api/v1/chain` → **0.542s** wall, `probe_latency_ms: 401`.
Response (quoted):

```
{"data":{"chains":[{"id":"chain:server-\\u003erelay-slow-live","state":"up","path":["server","relay-slow-live"],"hops":[{"id":"server","role":"server","state":"up","observed":true},{"id":"relay-slow-live","role":"relay","state":"up","transport":"443","link":{"agents_carried":0,"agents_current":0,"bytes_relayed":0,"bytes_from_relay":0,"bytes_to_relay":0,"reconnects":0,"upstream_latency_ms":-1,"probe_latency_ms":401},"observed":true}],"observed_at":"2026-12-30T08:54:53.051019101Z","observe_bound_ms":2000}],"count":1,"observe_bound_ms":2000},"ok":true}
```

`state:"up"` with `transport:"443"` on a 401ms hop; under the old 300ms
bound that read was `context deadline exceeded` (the P23-06 Hetzner error).
The test-harness variant of the same path (real mux + real WS registration +
400ms status responder) also passed:
`CHAIN WITH 400ms HOP: ... "id":"relay-slow","state":"up","transport":"443", ... "probe_latency_ms":400 ... "observe_bound_ms":2000 ... "state":"up"`.

## A4 — suites

- `go test ./internal/server -count=1` → `ok github.com/falke-ai-circuit/probe/internal/server 559.289s`, `TEST_EXIT=0` (log `/opt/data/tmp/probe123/P34/p3404_server_suite.log`).
- Targeted `go test ./internal/server -run 'TestP2108_|TestP3404_' -count=1` → `ok ... 4.561s`; both new/updated cells PASS (`TestP3404_ChainHopCarriesTransportAndToleratesSlowHop` 0.76s; `TestP2108_BlackHoledHopBounded` 2.41s, answers in 2.001s against a 2s bound).
- `go build ./...` → BUILD=0; `go vet ./...` → VET=0.
- Commit `6111faa` pushed to probe main; touches `internal/server/linkcounters.go`, `p2108_chain_test.go`, new `p3404_chain_transport_test.go`.

## Verdict table

| row | method | evidence from disk | verdict |
|---|---|---|---|
| A1 | read linkcounters.go; live JSON | `linkcounters.go:341` chainHop.Transport `json:"transport,omitempty"`, populated `:554` from `doc.Upstream.Transport` (`:391`, relay status `upstream.transport`); JSON `{"id":"relay-slow-live",...,"transport":"443"}` | PASS |
| A2 | read constant + comment; p2108 bound cell | `linkcounters.go:60` 300ms → 2s (Hetzner RTT 0.78–0.84s, 2.4x headroom); `observe_bound_ms:2000`; black-hole cell answers in 2.001s | PASS |
| A3 | scratch binary + 400ms responder + WS relay_register; GET /api/v1/chain | ELAPSED_S=0.542; `"state":"up"`, `"transport":"443"`, `probe_latency_ms:401`; unit-boundary cell 400ms PASS | PASS |
| A4 | go test/build/vet | server suite ok 559.289s TEST_EXIT=0; targeted 4.561s PASS; BUILD=0; VET=0 | PASS |

Open item: nested (second-hop) relays still do not carry their own transport
in the relay's `downstream.nested` status document — only the direct relay
hop reports `transport` from its own upstream status. Live hosts still run the
prior published binary; the fix ships in the next release cut.
