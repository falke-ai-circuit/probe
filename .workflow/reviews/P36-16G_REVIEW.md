VERDICT PASS P36-16 composed-id panel label 0944575 · web 13 files / 81 passed · build exit 0 · go untouched (diff f96bf2f..0944575 -- internal/ cmd/ empty) · call-site mutation red D1/D2/D5 · open: double-composed ids (relay/a/relay/b/x) stay whole

# P36-16G — GATE of P36-16 (COMPOSED-ID PANEL LABEL)

```
unit: P36-16G
workflow: wf_probe1
milestone: P36
owner: reviewer=P36-16G GATE (P36-16)
reviewed_by: reviewer
verdict: PASS
verdict_sha_of_head: f454dd2bfc7695356839a027ea2d7378b7725a29
repo: /opt/data/workspace-operative/probe (main, clean, HEAD==origin)
head: f454dd2 (P36-16 record), parent 0944575 (P36-16 fix), parent f96bf2f (P36-15G gate)
child artefact: /opt/data/tmp/probe123/P36/P36-16_COMPOSED_ID.md (4166 B)
measured: 2026-12-28
```

SHAPE: `SHAPE reuse web/src/components/topologyLayout.ts:clientDisplayName` — one exported display helper beside `dataFromRaw`/`uniqueAgents`; Dashboard and TopologyGraph both import it; no component-local formatter, no second copy, no Go symbol.

## 1. clientDisplayName — read from disk at f454dd2

`web/src/components/topologyLayout.ts:460-477`:

```ts
// P36-16 — display label for a client announced by another server/connection.
// The relay advertises Name = clientID(relayID, name) — "relay/<relayID>/<name>"
// (internal/relay/relay.go clientID), so on the wire the name IS the composed
// id. ... stripping the "<origin>/" prefix — but ONLY when the composed id's
// origin segment matches the row's origin field ...
export function clientDisplayName(node: { id?: string; name?: string; origin?: string }): string {
  const name = String(node.name || node.id || '')
  const origin = node.origin
  if (!origin) return name
  for (const p of [`relay/${origin}/`, `${origin}/`]) {
    if (name.startsWith(p) && name.length > p.length) return name.slice(p.length)
  }
  return name
}
```

- `name` is `name || id`; `origin` is the row's `origin` field, set from the payload `parent` at `topologyLayout.ts:435` (`origin: a.parent, originName: nameById[a.parent] || a.parent`). `origin` is a full node id (`radxa-e54c`), not a name — so an `originName` that differs from the id can never drive the strip.
- Strip conditions are exact-prefix + `origin` equality, case-sensitive `startsWith`. No regex, no `split('/')`, no `pop()`.
- No silent truncation path found: an origin that is a suffix of another (`origin='e54c'`, `name='relay/radxa-e54c/edge-1'`) fails `startsWith('relay/e54c/')` → full name returned; casing mismatch (`'Radxa-E54c'`) → full name; no origin → full name; `name.length > p.length` refuses an empty remainder; `relay/` prefixed names under a different origin (`origin='fwd-server-b'`, name `relay/radxa-e54c/edge-1`) → full name. A name with a second slash after the origin (`relay/radxa-e54c/a/b`) strips once to `a/b` — that is the client's own name, not an id.
- `node.id` is never written; `clientDisplayName` is pure (string in, string out) and the only consumer mutation is the rendered text.

## 2. Call sites

`web/src/pages/Dashboard.tsx:86-89`:

```tsx
                      <Link to={`/agents/${encodeURIComponent(c.id)}`}>{clientDisplayName(c)}</Link>
                    </td>
                    <td className="mono">{c.originName || c.origin}</td>
```

- link target still `encodeURIComponent(c.id)` → `/agents/relay%2Fradxa-e54c%2Fedge-1`; display text `clientDisplayName(c)`; origin cell unchanged.
- `web/src/components/TopologyGraph.tsx:37` — `const label = clientDisplayName(node)`; label painted at `:65/:82/:101`; the `via` line at `:106` is untouched: ``{`via ${node.originName || node.origin}`}``.
- Network uses the same TopologyGraph component (`Network.tsx` imports it) so its graph label gets the helper too; `Network.tsx:349` renders relays only (`r.name || r.id`), relays have no `origin` → untouched.
- Cross-server rows come from `uniqueAgents.filter(a => !!a.origin)` (`topologyLayout.ts:437`); the dedupe keeps the composed `id` as the key, so short-name display cannot merge two distinct clients.

## 3. Wire contract

```
$ git diff --stat f96bf2f..0944575 -- internal/ cmd/
(empty)
$ git show --name-only --format= 0944575 | grep -E '\.go$'
(no output, exit 1)
```

`internal/relay/relay.go:75-77` still `func clientID(relayID, name string) string { return "relay/" + relayID + "/" + name }`; `advertisedSnapshot` still sets `ID`/`Name` to the composed id (`relay.go:38-75`). No Go file in either P36-16 commit; `git show --stat 0944575` = 6 files, +150/−99: TopologyGraph.tsx 3, crossServerClients.test.ts 40, topologyLayout.ts 18, Dashboard.tsx 4, dist/index.html 2, dist JS rename (`index-D3cEj7hH.js → index-C9dvRMgr.js`, 182 lines of bundle churn). f454dd2 is the record commit only (`.workflow/reviews/P36-16_COMPOSED_ID.md`, +75).

## 4. Cell D5 — read, run, mutated

`web/src/components/crossServerClients.test.ts:131-157` (D5, +40 lines at 0944575). Fixture changed in the same commit to the real wire shape: child `name: 'relay/radxa-e54c/edge-1'` for both peers (was `'edge-1'`). D5 asserts:

- panel link text `edge-1`; `href === '/agents/' + encodeURIComponent('relay/radxa-e54c/edge-1')`; cells[1] `radxa-e54c`;
- graph `svg text` contains `edge-1` and `via radxa-e54c` and NOT `relay/radxa-e54c/edge-1`;
- helper: `relay/<origin>/` form → `edge-1`; `<origin>/` form → `edge-1`; mismatched origin `fwd-server-b` → full `relay/radxa-e54c/edge-1`; no origin `direct-1` → `direct-1`.

Not vacuous — reviewer mutation in a worktree at 0944575, both call sites reverted (`Dashboard` → `{c.name || c.id}`, `TopologyGraph` label → `node.name || node.id`):

```
 × D1: an announced client appears on the dashboard with its origin and live status
 × D2: the same client announced by two peers renders once (deduped)
 ✓ D3: the peer node stays on the graph and direct clients are unchanged
 ✓ D4: dataFromRaw marks the origin and dedupes by client id
 × D5: composed id -> short display name; link target unchanged; mismatch not truncated
 Tests  3 failed | 2 passed (5)
```

D1/D2/D5 red because the fixture now carries the composed wire name (the pre-fix UI shows it). At head: `cd web && CI=true npx vitest run` → `Test Files 13 passed (13)`, `Tests 81 passed (81)`, 6.27s. `npm run build` → exit 0, `dist/assets/index-C9dvRMgr.js 367.81 kB`, `dist/index.html 0.44 kB`, built 11.91s; `git status --porcelain | wc -l` after the build → 0 (dist byte-matches committed). Child claimed 12.62s build; 13 files/81 same.

## 5. Design judgment — display-only strip

SOUND. The advertisement Name is the announcement's identity: `relay.go` composes `ID = Name = clientID(relayID, name)`; the server's topology keys children by that id (`relay_ws.go` per-session advertisement, `topology_identity.go` cap), and two peers announcing the same client dedupe on the same id (D2/D4). Putting a short name on the wire would change the announcement protocol (an older server/relay would re-compose it, the dedupe key would diverge from the id, and the Agents-page name is a different record from the announced name). The brief scopes the fix to the two display surfaces; keeping `id`/`name`/wire untouched and formatting at paint time is the low-risk, reversible call. One residual surface still prints the composed id: the graph's node dialog title (`TopologyGraph.tsx:411` `{selectedNode.name}`, `ID: {selectedNode.id}` below) — outside the P36-13 irregularity and the brief's surfaces; noted, not blocking.

## Notes (non-blocking)

- N1 — graph node dialog title (`TopologyGraph.tsx:411`) still shows `selectedNode.name` (composed) when a client node is clicked; the fix covers the panel cell and the graph label only.
- N2 — `clientDisplayName`'s `<origin>/` (non-`relay/`) branch was pre-existing shape; if a client's own registered name literally begins with `<origin>/` it would be displayed without that prefix. The relay always sends `relay/<origin>/<name>`, so this needs an out-of-band payload to bite.
- N3 — double-composed ids (`relay/a/relay/b/x`) fall through both prefixes → shown whole. Acceptable: the helper's contract is explicit and tested; no current topology path produces it (single relay hop on OVH). A follow-up if nested relays ever advertise through each other.
- N4 — the child's no-screenshot choice is fine: D5 reads DOM text, and the child §4 quotes `PANEL_ROW_CELLS`/`GRAPH_LABELS`; I re-ran the cell and the mutation rather than trusting the quote.

## VERDICT

**PASS** — `clientDisplayName` strips `relay/<origin>/` and `<origin>/` only on an exact origin match with a non-empty remainder, and is pure (id never mutated); Dashboard:86 displays it with the link target still on `encodeURIComponent(c.id)`; TopologyGraph:37 uses it with the `via` line unchanged; `internal/`+`cmd/` diff empty and no `.go` touched at 0944575; D5 pins panel text, origin cell, href, graph labels and the mismatch/no-origin branches, and the two-call-site revert mutation turns D1/D2/D5 red (3 failed | 2 passed); suite 13 files / 81 passed; build exit 0 with dist matching. Display-not-wire is the right call. Open: double-composed ids stay whole (no current producer), plus the graph dialog title note.

P36-16G PASS — /opt/data/tmp/probe123/P36/P36-16G_REVIEW.md · sha f454dd2 · suite web 13 files / 81 passed; npm build exit 0; internal/+cmd/ diff empty, no .go; call-site mutation red (D1/D2/D5, 3 failed | 2 passed) · open: double-composed ids (relay/a/relay/b/x) stay whole; graph dialog title still prints selectedNode.name
