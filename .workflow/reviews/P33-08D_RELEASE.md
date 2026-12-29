# P33-08D — DOCS + two release cuts on main (v1.20.15 P36, v1.20.16 P33)

- unit: P33-08D (wf_probe1, milestone P33, G-DELIVERY-ORDER steps 2-3)
- owner: coder; base b4d43cc == origin/main at dispatch
- close header: reviewed_by: pending (re-gate booked on close) · verdict: pending · verdict_sha_of_head: 019f135

## CUT 1 — v1.20.15 (P36, commit 9144faf, tag v1.20.15)

- CHANGELOG.md:5 — heading `## [Unreleased] — P36 milestone (after v1.20.14)` renamed to `## [1.20.15] — 2026-12-29`; items kept verbatim; the two-line "not released yet" intro replaced by `The P36 dashboard/topology/relay changes merged after v1.20.14.`
- Makefile:50 — `VERSION ?= 1.20.14` → `VERSION ?= 1.20.15`
- commit `9144faf release: v1.20.15 — P36 dashboard/topology fixes`; annotated tag `v1.20.15` (`git rev-parse v1.20.15^{commit}` = `9144faf670b107bff9cb9d1a67cc621154e75d68`); pushed main + tag.

## CUT 2 — v1.20.16 (P33, commit 019f135, tag v1.20.16)

- CHANGELOG.md:5-50 — new `## [1.20.16] — 2026-12-29` (Added/Changed/Removed):
  - Added: TLS posture & flags (`--tls-posture`, `--tls-addr`, `--ca-dir`, `--tls-dir`, `--tls-host`, `--tls-transition`, one `ValidateTLSPosture`/`ResolveTLS` rule, leaf issuance, `[ca]`/`[tls]` logs, `tls.state`) sourced 266eb17, f97db87; CA distribution (`ca_pem`, `TLSConfigForPEM`, `agent.Config.CAPEM`) sourced e09beea; builder wss endpoint + embedded anchor + refusals + supervisor payload sourced a1771f7, ed5bcc4, b40febd, c3b1650; `--trusted-proxy-cidr` sourced 7e22c3e.
  - Changed: `--allowed-cidr` default `100.64.0.0/10` (7e22c3e, 4e1fc67, b40febd); client source IP = `RemoteAddr` unless trusted proxy; require builds emit wss + embedded CA or refuse.
  - Removed: legacy `100.64.0.0/10,10.10.10.0/24,172.16.0.0/12` defaults, unified-config `10.10.10.0/24`+`172.16.0.0/12`, supervisor `0.0.0.0/0` default (7e22c3e, 4e1fc67, b40febd); unconditional `X-Forwarded-For` trust (7e22c3e); per-entrypoint `useTLS := certFile != "" && keyFile != ""` listener gate (266eb17).
- Makefile:50 — `VERSION ?= 1.20.15` → `VERSION ?= 1.20.16`
- README.md:5 — `**Version:** v1.20.14` → `**Version:** v1.20.16`
- README.md:189-191 — config field `ca_pem` documented after `cert` (precedence over `cert`, built require agents carry `wss://` + `ca_pem`).
- README.md:127-152 — new short section `## TLS posture and CA distribution` with the serve flags + defaults copied from `cmd/probe/serve.go:32-49` (`--tls-posture` default `off`; `--tls-addr` default `--addr`; `--tls-dir` default `<--ca-dir>/tls`; `--tls-host` IP→`IPAddresses` / hostname→`DNSNames`, default `--addr`'s host when not `0.0.0.0` else advertised host, wildcards refused; `--tls-transition` requires `--tls-addr`; `--allowed-cidr` default `100.64.0.0/10`; `--trusted-proxy-cidr` default empty) and the wss+`ca_pem` agent statement. No `probe connect` flag was added by P33 — only the `ca_pem` config field (cmd/probe/connect.go:45-47), documented as such.
- docs/SECURITY.md:104-119 — new section `## 5. Access model — IP allowlist and the TLS doorway (P33-04/05/06/07)`: `--allowed-cidr` default `100.64.0.0/10` on both entrypoints and supervisor/unified config, `0.0.0.0/0` explicit opt-out only, `RemoteAddr` + `--trusted-proxy-cidr` default empty, `/ws` outside the allowlist, and under `require` the TLS listener is the only public entry (no plaintext unless `--tls-transition`, cert must resolve before bind, wildcard SANs refused, built agents carry `wss://` + `ca_pem`).
- docs/RELEASE-PROTOCOL.md — NOT edited: `grep -n '1\.20\.' docs/RELEASE-PROTOCOL.md` hits only historical R1 1.20.0 rows (:16, :84, :128); no `7701`/DNAT/compose topology and no current-version string in the file.
- commit `019f135 release: v1.20.16 — P33 TLS/wss + CA distribution`; annotated tag `v1.20.16` (`019f135b8a8b64c328d901639044a340538b66f0`); pushed main + tag. Docs are IN the v1.20.16 tag tree.
- No stale `[Unreleased]` left: `grep -n Unreleased CHANGELOG.md` → no hits.

## Claim dropped (cannot be sourced to the tree)

- The brief names the `[ws] plaintext upgrade from %s` log line. It does NOT exist at b4d43cc: `git grep -n '\[ws\]' b4d43cc -- '*.go'` → 0 hits; no `TestP33_06_PlaintextUpgradeLine` exists; the string appears only in the design artefact `.workflow/architect/P33-02_TLS_DESIGN.md:415,421,440` (A6a / D-7). CHANGELOG does not claim it. Open item for the rollout gate: A6a's `grep -c` would read 0 because the line was never implemented.

## Note on cut order / tag content

- Both tags are on main as instructed (no branch/fork). Because P33 code was merged to main before this unit, the v1.20.15 tag's tree (9144faf) already contains the P33 code; its CHANGELOG names only the P36 work and Makefile says 1.20.15. The P33 release notes and version land in v1.20.16 (019f135). Stated here because it is a consequence of the prescribed two-cuts-on-main order, not hidden.

## Mechanical checks

```
$ git log --oneline -3 origin/main
019f135 release: v1.20.16 — P33 TLS/wss + CA distribution
9144faf release: v1.20.15 — P36 dashboard/topology fixes
b4d43cc P33-07RG: final re-gate of F2 at d4ad784 — PASS; ...

$ git rev-parse v1.20.15^{commit} v1.20.16^{commit}
9144faf670b107bff9cb9d1a67cc621154e75d68
019f135b8a8b64c328d901639044a340538b66f0

$ git merge-base --is-ancestor v1.20.15 origin/main   → exit 0
$ git merge-base --is-ancestor v1.20.16 origin/main   → exit 0

$ git ls-remote origin refs/tags/v1.20.15 refs/tags/v1.20.16
6aaf0947714e6beaa7264600a2e76dc6aaa8e07b	refs/tags/v1.20.15
5df5e7209bb182d53159d4198618ee2ccbecc7f5	refs/tags/v1.20.16

$ grep -n 'VERSION ?=' Makefile
50:VERSION ?= 1.20.16

$ grep -n Unreleased CHANGELOG.md → no hits
$ sed -n '1,20p' CHANGELOG.md → ## [1.20.16] — 2026-12-29 (first heading after the header)

$ go build ./... && go vet ./...   (working tree == 019f135)
BUILD=0
VET=0

$ git status --porcelain → empty (before the record commit)
```

## `git show --stat` per cut

```
$ git show --stat 9144faf
 CHANGELOG.md | 5 ++---
 Makefile     | 2 +-
 2 files changed, 3 insertions(+), 4 deletions(-)
```

```
$ git show --stat 019f135
 CHANGELOG.md     | 46 ++++++++++++++++++++++++++++++++++++++++++++++
 Makefile         |  2 +-
 README.md        | 25 ++++++++++++++++++++++++-
 docs/SECURITY.md | 14 ++++++++++++++
 4 files changed, 85 insertions(+), 2 deletions(-)
```

## Open items

- `[ws] plaintext upgrade from %s` (design P33-02 §5/A6a) is absent from the tree at b4d43cc and remains unimplemented — the rollout T4 gate `grep -c '\[ws\] plaintext upgrade'` will read 0; separate unit needed if A6a is still required.
- v1.20.15's tree contains the already-merged P33 code (consequence of the prescribed order above).
- P3110A/P3113 remain pre-existing at d089b91 (no product code touched in this unit; `go build ./...` + `go vet ./...` 0).

P33-08D PASS — /opt/data/tmp/probe123/P33/P33-08D_RELEASE.md · sha 019f135 · tags v1.20.15=9144faf v1.20.16=019f135 · suite build/vet 0 · open: `[ws] plaintext upgrade from %s` (P33-02 A6a) not implemented in tree
