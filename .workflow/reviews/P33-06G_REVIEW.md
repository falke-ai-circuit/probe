# P33-06G — RE-GATE of P33-06 (ALLOWED-CIDR MUST SEE THE REAL SOURCE, §5.1 + §5.2 code side) at 7e22c3e

```
unit: P33-06G
workflow: wf_probe1
milestone: P33
owner: reviewer=REGATE-ADVERSARIAL-GATE
reviewed_by: reviewer
verdict: PASS
verdict_sha_of_head: 7e22c3e9cc072c3fdc91764e54c56cdd5a9241c9
graded base: dfc8784 (P32R-01); head 7e22c3e on main, pushed (origin/main = 7e22c3e)
design: P33_02.md at 504871a §5.1 / §5.2 / §6 T1, PASSed at P33-03T 537e901
repo: /opt/data/workspace-operative/probe (branch main)
worktree: /opt/data/tmp/probe123/wt-p33-06g @ 7e22c3e (clean), GOROOT=/opt/data/sdk/go1.23.12, GOFLAGS=-mod=vendor, GOTOOLCHAIN=local
measured: 2026-12-27
```

SHAPE: `SHAPE reuse internal/server/server.go:clientIP` — one `(s *Server) clientIP(r)` method (server.go:731-757) replaces the package function; all three call sites moved onto it (server.go:865 ipFilterMiddleware, security.go:105 blacklistMiddleware, api_v1.go:812 handleV1Login). `SHAPE reuse internal/server/server.go:SetAllowedCIDR` — `SetTrustedProxyCIDR` (server.go:760-790) copies its comma-list / invalid-entry-warn parse; `isTrustedProxy` (server.go:792-802) is the only consumer. No second walker / no duplicate rule.

## Re-measured at 7e22c3e (my own commands)

```
$ git rev-parse origin/main                7e22c3e9cc072c3fdc91764e54c56cdd5a9241c9
$ git show --numstat --format='' 7e22c3e
    3  1  cmd/probe-server/main.go
    3  1  cmd/probe/serve.go
    1  1  internal/server/api_v1.go
   10  6  internal/server/ipfilter_test.go
  172  0  internal/server/p3306_xff_test.go   (new)
    5  1  internal/server/security.go
  110 14  internal/server/server.go
     7 files changed, 304 insertions(+), 24 deletions(-)   — matches P33_06.md §5
$ go build ./...                            BUILD=0
$ go vet ./internal/server ./cmd/...        VET=0
$ go test ./internal/server -run 'TestP33_05_' -count=1 -v
    TestP33_05_XFFIgnored (2 sub-cases) PASS · TestP33_05_TrustedProxy PASS · TestP33_05_AllowlistTailnetOnly PASS
    3 funcs PASS / 0 FAIL, ok 0.015s
$ go test ./internal/server -run 'TestIPFilter|TestSecurity' -count=1 -v
    10 PASS / 0 FAIL (8 ipfilter incl. XForwardedFor + 2 security), ok 0.026s
```

Logs: `/opt/data/tmp/probe123/P33/p3306g_{a5,ip,build,vet,m1,m2,probe,parse}.log`.
Full `go test ./...` not run (server package 757-900s, load-flaky) — as the artefact states.

## 1 — §5.1: clientIP takes the peer ALWAYS; XFF only from a trusted proxy

- `server.go:731-757` `func (s *Server) clientIP(r *http.Request) string`: host = `net.SplitHostPort(r.RemoteAddr)` (fallback `r.RemoteAddr`); if the `X-Forwarded-For` header is empty → host; if `!s.isTrustedProxy(host)` → `warnIgnoredXFF(...)` then host; else first non-empty XFF entry. Default `trustedProxyCIDRs == nil` → `isTrustedProxy` false for every host (measured: `PROBE empty set trusts 127.0.0.1=false`).
- Callers: `grep -rn "clientIP(" --include=*.go internal cmd | grep -v _test.go` → server.go:865 `s.clientIP`, api_v1.go:812 `s.clientIP`, security.go:105 `s.clientIP`, plus `internal/relay/relay.go:1404`'s own package function in a different package (out of scope). No bare package-level `clientIP(r)` call left in internal/server. No other code path reads `X-Forwarded-For` (grep: only server.go:737 / 815 inside clientIP and withXFFWarnOnce).
- Log line: `server.go:829` `log.Printf("[server] IP filter: ignoring X-Forwarded-For %q from untrusted peer %s", xff, host)` — exact design text. At-most-once: `withXFFWarnOnce` (server.go:814-820) installed by `securityHeadersMiddleware` (security.go:122-128), the OUTERMOST layer in both chains (server.go:949-951 and :1047-1049: `handler = ipFilter(handler); handler = blacklist(handler); handler = securityHeaders(handler)`), and both `Start` (:955) and `StartTLS` (:1056) assign `Handler: handler`. My full-chain probe (wrap exactly as production, peer 127.0.0.1 + `X-Forwarded-For: 8.8.8.8`, route `/api/v1/login`):
  `PROBE chain withSecurityHeaders=true: code=200 ignoring_count=1`; with the securityHeaders wrapper omitted: `ignoring_count=2` — i.e. the once-per-request flag is what makes it 1, and production has it outermost.
- Refusal: `ipFilterMiddleware` still `http.Error(w, "forbidden", http.StatusForbidden)` + the `[server] IP filter: 403 %s for %s` line — diff touches only the `clientIP` line (server.go:865). `/ws` bypass (`if r.URL.Path == "/ws" || strings.HasPrefix(r.URL.Path, "/ws/")`) untouched by the diff.
- `blacklistMiddleware` (security.go:105) now also uses s.clientIP; a peer with an untrusted XFF header hitting any route (incl. /ws) logs the ignoring line once and the blacklist evaluates the peer, not the header.

## 2 — §5.2: flag defaults and the new flag on BOTH entrypoints

```
$ go run ./cmd/probe serve -h
  -allowed-cidr string ... (default "100.64.0.0/10")
  -trusted-proxy-cidr string   comma-separated CIDRs of peers whose X-Forwarded-For header is trusted (default empty: the header is NEVER read …)
$ go run ./cmd/probe-server -h
  -allowed-cidr string ... (default "100.64.0.0/10")
  -trusted-proxy-cidr string   (same text)
```
- Wired: cmd/probe/serve.go:301 `srv.SetTrustedProxyCIDR(*trustedProxyCIDR)` beside `:300 SetAllowedCIDR`; cmd/probe-server/main.go:325 `srv.SetTrustedProxyCIDR(*trustedProxyCIDR)` beside `:324`. Defaults "100.64.0.0/10" on both; help text no longer names the dropped ranges.
- `SetTrustedProxyCIDR` parse measured by probe: input `10.10.10.1, 2001:db8::1, not-a-cidr, 192.168.0.0/16` → `bare4=true bare6=true other=false bad=false cidr=true` and a WARNING naming the invalid entry (`[server] WARNING: invalid --trusted-proxy-cidr "not-a-cidr": invalid CIDR address: not-a-cidr — skipping`); bare IP → /32, bare IPv6 → /128; the summary line `[server] IP filter: trusting X-Forwarded-For from proxies in …` printed once.
- Live compose/DNAT/iptables/container: `git diff --name-only dfc8784 7e22c3e` = the 7 files only; docker-compose.yml and Dockerfile still list `--allowed-cidr 100.64.0.0/10,10.10.10.0/24,172.16.0.0/12` (unchanged, so the default change is inert live until T4, as §6 T1 says).

## 3 — Cells bite (mutations red, restored)

```
M1 isTrustedProxy returns true  → FAIL TestP33_05_XFFIgnored (2 sub-cases) + FAIL TestP33_05_TrustedProxy
   p3306_xff_test.go:86 127.0.0.1 + X-Forwarded-For: 8.8.8.8 → called=false code=403, want called=true code=200
   p3306_xff_test.go:145 handler was called for untrusted peer 10.10.10.2 because of X-Forwarded-For
M2 remove the !isTrustedProxy branch (XFF always trusted) → same two FAILs, same lines
```
Both restored with `cp` from a pre-mutation copy; `git status --porcelain` → 0.

## 4 — ipfilter_test change ruled LEGITIMATE

`internal/server/ipfilter_test.go` `TestIPFilter_XForwardedFor` changed from asserting 403 on 127.0.0.1 + `X-Forwarded-For: 8.8.8.8` to asserting 200. That is the behaviour §5.1/D-5 mandates verbatim ("`clientIP` returns the host part of `r.RemoteAddr` always, and consults `X-Forwarded-For` only when the peer itself is inside an explicitly configured proxy range"). Not a hidden change: the old assertion encoded the exact defect the design names (§5.1: a caller-chosen header is the evaluated source). The new `TestP33_05_XFFIgnored/outside_allowlist_header_cannot_admit` independently asserts the refusal side (peer 8.8.8.8 outside the allowlist + header 10.10.10.5 → 403), so the property is not weakened. `TestIPFilter|TestSecurity`: 10 PASS / 0 FAIL.

## 5 — Out-of-scope check

Files changed: 7, all source of this unit. No TLS posture/flags/leaf issuance (P33-04), no CA distribution (P33-05), no compose / Dockerfile / DNAT / iptables / container change (`git diff --name-only` gives only the 7 files).

## 6 — The artefact's flagged leftover (item 7): `cmd/probe/config.go:288`

Ruling: **NOT blocking for P33-06, but a real second default — separate unit, needed before T4.**

- Measured: `cmd/probe/config.go:287-288` inside `(uc *UnifiedConfig) applyDefaults()`, `if uc.Server.AllowedCIDR == "" { uc.Server.AllowedCIDR = "100.64.0.0/10,10.10.10.0/24,172.16.0.0/12" }`. It feeds `internal/modes/server_mode.go:106 s.srv.SetAllowedCIDR(s.opts.AllowedCIDR)`, i.e. the `probe supervisor --config` / unified-config server path, not the flag default.
- Not in the P33-06 brief or design §8 site map: the brief names the two entrypoint flag defaults (`serve.go:41` / probe-server main), and §8 names `serve.go:41` + the live Cmd; the design's D-6 default sweep never reaches config.go. So the unit did what was asked; P33-06G does not block on it.
- However it is a second code default for the same knob with the values §5.2 drops: a supervisor-launched server with `allowed_cidr` omitted would still admit 10.10.10.0/24 and 172.16.0.0/12, which contradicts D-6. Own unit (e.g. P33-06B): change the string to `100.64.0.0/10` and add a cell on `applyDefaults`. Live compose passes `--allowed-cidr` explicitly (`probe serve --allowed-cidr 100.64…`), so this does not affect the T1–T4 path.

## 7 — A5b / A5c

NOT claimed by P33-06; they are T4/T5 operator gates per design §6 (host + public legs `403`, `pct exec` port checks, compose Cmd `grep -c`). Remain owed — do not run at this unit.

## Notes (non-blocking)

- N1 — `cmd/probe/config.go:288` second default, as ruled above — needs its own unit before T4.
- N2 — the per-request once-flag only exists when `securityHeadersMiddleware` is outermost (it is, in both Start and StartTLS); any future chain rewrite that wraps differently would log twice — the flag lives in the request context, so it is easy to lose silently. Cell distance: the existing cells wrap `ipFilterMiddleware` alone, so they exercise the fallback (logs each call, still once because one caller); a cell on the full chain (like my probe) would pin the wiring.
- N3 — `internal/relay/relay.go:1404` keeps its own `clientIP` (trusts XFF unconditionally). Out of scope for the server design (§5.1 names the server), noted only so a later reader does not assume parity.

## VERDICT

**PASS** — §5.1 and §5.2 hold on my own commands at 7e22c3e: clientIP always returns the peer, XFF read only from a configured trusted proxy (empty default never), the exact log line once per request through the production chain (measured 1 vs 2 without the outer wrapper), all three callers on s.clientIP, both entrypoints carry `--allowed-cidr 100.64.0.0/10` and `--trusted-proxy-cidr ""`, trusted-proxy parse (bare IP / IPv6 / invalid warning) measured, cells PASS and redden under two mutations, ipfilter_test change is the mandated adaptation, no out-of-scope files. Open: N1 `cmd/probe/config.go:288` old default in the supervisor/unified path (separate unit before T4); A5b/A5c remain T4/T5 operator gates.

P33-06G PASS — /opt/data/tmp/probe123/P33/P33-06G_REVIEW.md · sha 7e22c3e · suite build 0 / vet 0 / P33_05 cells 3 PASS / ipfilter+security 10 PASS / M1,M2 red · open: N1 config.go:288 old allowed-cidr default in supervisor path; A5b/A5c = T4/T5 operator
