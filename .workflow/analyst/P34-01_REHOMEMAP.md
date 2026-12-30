# P34-01 — RE-HOME MAP: five host-bound units, disposition each

unit: P34-01
owner: analyst=analyst
workflow: wf_probe1 / P34
reviewed_by: reviewer
verdict: NEEDS-REVIEW
sha: 4c11c0bf4123af17c26d1931038f395688274b52
verdict_sha_of_head: 4c11c0bf4123af17c26d1931038f395688274b52

Read-only measurement. No code change, no host change: only ssh reads + local
curl/grep. Every fact below is a command output from 2026-12-30 ~05:20–05:45Z.

## 0. Infrastructure measured

**OVH falke-ovh / CT100 10.10.10.100**
- container `5de5e4d6632c`, image `ghcr.io/falke-ai-circuit/probe@sha256:7edb1a24a39fbc96e775160bd0ce1ec52879157a1e18f5bfd9ba06043129c628`
  (tag `1.20.18`), `StartedAt 2026-12-30T04:38:36.804599796Z`, published `0.0.0.0:7701->7701/tcp`.
- Cmd (token masked): `serve --addr 0.0.0.0:7701 --allowed-cidr 100.64.0.0/10,94.250.181.36/32
  --require-api-auth --e2e=true … --tls-posture require --tls-addr 0.0.0.0:7701
  --tls-host 139.99.209.235,10.10.10.100`
- falke-ovh `iptables -t nat -S` PREROUTING:
  `-A PREROUTING -i vmbr0 -p tcp -m tcp --dport 443 -j DNAT --to-destination 10.10.10.100:7701`
  `-A PREROUTING -i vmbr0 -p tcp -m tcp --dport 7701 -j DNAT --to-destination 10.10.10.100:7701`
  `-A PREROUTING -i vmbr0 -p tcp -m tcp --dport 7703 -j DNAT --to-destination 10.10.10.100:7703`
  (no 80 rule)
- From Hetzner 128.140.61.103: `https://139.99.209.235:443/health` → **403**,
  `:7701/health` → **403**, `:80` → 000, `:443/ws` → **401**, `:7701/ws` → **401**
  (/ws is IP-filter-exempt; the 403 is `--allowed-cidr`).
- registry `/docker/agent-core/data/workspace-operative/probe/runtime/registry.json`:
  `dietpi-arr linux arm64 inactive 1.20.13`; `gorproxmox linux amd64 active 1.20.18`;
  `gorproxmox-443 linux amd64 inactive 1.20.14` — **no radxa-e54c row**.

**Hetzner 128.140.61.103** (x86_64, Debian 12)
- 30 running containers; lab pairs on docker network `c123net` (172.19.0.0/16):
  c2 (srv 7744 / relay 7745), c3 (7754/7755), r6 (7764/7765).
- `r6-srv` /health → `server_version v1.20.11`, active_agents 1.
  `r6-relay` Cmd: `relay -listen 0.0.0.0:7701 -relay-id r6relay -upstream ws://r6-srv:7701/ws
  -token *** -agent-tokens *** -max-agents 4`.
- disk `/dev/sda1 38G 36G 181M 100% /`; `docker system df` → Images 23, 10.75GB,
  **6.101GB reclaimable (56%)**. Newest local probe tag `v1.20.10` (no 1.20.18 image).
- playwright chromium present: `/root/.cache/ms-playwright/chromium-1259/chrome-linux64/chrome`
  (pid 1207985, since Dec 20); headless: no Xorg/Xvfb/weston/wayland process,
  `command -v Xvfb` empty, `ls /usr/lib/x86_64-linux-gnu | grep -c libQt` → 0;
  `/usr/bin/apt-get` + `/usr/bin/python3` present.
- served UI bundle at r6-srv: `/assets/index-DYte6oX7.js` → `grep -c LOCAL` **0**.

**radxa 100.71.4.28** — not usable: ssh from analyst and from falke-ovh → `Permission denied
(publickey,password)`; `curl http://100.71.4.28:7701/health` from falke-ovh → no response;
absent from the OVH registry.

**site 94.250.181.36 / gorproxmox** — in OVH allowed-cidr (`94.250.181.36/32`);
registry `gorproxmox linux amd64 active 1.20.18` (dispatchable False).

## A1 — five disposition rows

| unit | acceptance requires (quoted) | disposition | host | prerequisite |
|---|---|---|---|---|
| P23-05 | "Force a forward loop … and exceed per-link max_agents. … the loop is refused by hop counter + traversed-relay set, the limit refusal reaches the agent as a typed FORWARD_MAX_AGENTS frame (not a silent drop, not a generic 500), and a non-allowlisted relay is refused with its specific code. EVIDENCE: the exact refusal frame/code per case. FAIL if any refusal is silent or untyped." | **RE-RUN now** | Hetzner 128.140.61.103 (c123net) | none in code (codes at `internal/server/forward_policy.go:65-69`); needs a server started with `--relay-allowlist` (`cmd/probe-server/main.go:61`) — running c2/c3/r6 servers do not pass it — and disk: `/ 181M free (100%)`, `docker system df` 6.101GB reclaimable |
| P23-06 | "Block 7701 toward OVH, leave 443 open … the relay walks its ordered candidate list, re-forms over 443 unaided, reports transport=443 in /api/v1/relay/status and in the chain view; then restore 7701 and prove it re-walks on the next drop. … FAIL if it needs a manual restart or reports the wrong transport." | **RE-RUN after prerequisite** | Hetzner relay → OVH 139.99.209.235:443 | 7701 is NOT blocked today — `-A PREROUTING -i vmbr0 … --dport 7701 -j DNAT --to-destination 10.10.10.100:7701` is live alongside the 443 rule, so the host rule must be deleted for the window and restored; Hetzner holds no OVH CA (`-upstream-ca` required for wss: `cmd/probe/relay.go:21`); Hetzner disk 181M free |
| P23-08 | "The same UI pointed at OVH and at the Radxa must not lie … EVIDENCE: paired screenshots of the same page against both hosts plus the raw JSON each was rendering. FAIL on any view that cannot be reconciled with the API it claims to show." | **RE-RUN after prerequisite** | screenshot host Hetzner (playwright chromium) → OVH 443 + Hetzner 7764; OVH half blocked by allowed-cidr | OVH `--allowed-cidr 100.64.0.0/10,94.250.181.36/32` → measured 403 for 128.140.61.103 on `/health`; the OVH half needs 128.140.61.103 added or a tailnet-side browser. Second "Radxa" server is replaced by Hetzner r6-srv 7764 (v1.20.11 vs OVH v1.20.18) |
| P8-09 | "screenshot{window|region} -> PNG delivered via download (not base64), input{click|keys|focus} with state readback. Acceptance: capture a Qt window and drive one click, both through the stable API, no hand-built PrintWindow/RFB code." | **RE-RUN after prerequisite** (not supersede: the acceptance needs a Qt window, not Windows) | Hetzner (amd64) with Xvfb + a Qt app | no desktop anywhere: `ps aux | grep -iE "Xorg|Xvfb|weston|wayland"` → 0 lines, `command -v Xvfb` → empty, libQt count 0; apt-get present so installable; EAS1 Windows host gone. API exists: `internal/server/api_v1.go:385` capture, `:520` pointer-click |
| P25-15 | "on both OVH and Radxa, an operator opening the page sees the probe version and a name that identifies the machine; with two servers open side by side the labels differ and match reality; the container-id fallback is never shown as the primary identity." + defect: "the served 1.20.0 bundle … contains **0** occurrences of 'LOCAL'" | **RE-RUN now** (P34-03, coder) — not host-bound | OVH 443 + Hetzner 7764 (browser prerequisite as P23-08) | none for the server; the served bundle is still broken: r6-srv `/assets/index-DYte6oX7.js` → `grep -c LOCAL` 0 while `web/src/components/HostBadge.tsx:47-49` carries LOCAL (source only, `da15850` P18-06) |

### Per-unit detail

**P23-05 — loop + max_agents + allowlist refusals.** Requirement needs a relay whose uplink
chain already contains the server (loop), a link whose `max_agents` is exceeded, and a relay not
in the server allowlist. All three codes exist at `internal/server/forward_policy.go:65-69`
(`FORWARD_POLICY_DENIED`, `FORWARD_MAX_AGENTS`, `FORWARD_LOOP`, `FORWARD_ALLOWLIST_DENIED`).
Nothing in the requirement is Radxa-specific; "Radxa forwarding" was only the example path.
Hetzner already runs 3 relay/server pairs with `-max-agents 4`.

One command a re-run needs (server side, first move):
`docker run -d --name p3405-srv --network c123net -p 7864:7701 ghcr.io/falke-ai-circuit/probe:v1.20.10 serve --addr 0.0.0.0:7701 --token <T> --e2e=false --relay-allowlist "p3405-relay"`
then `docker run -d --name p3405-relay --network c123net -p 7865:7701 ghcr.io/falke-ai-circuit/probe:v1.20.10 relay -listen 0.0.0.0:7701 -relay-id p3405-relay -upstreams "ws://p3405-srv:7701/ws" -token <T> -agent-tokens <A> -max-agents 1`

**P23-06 — transport fallback on the real path.** The OVH 443 and 7701 DNAT rules both currently
land on `10.10.10.100:7701` (TLS require), so the test today cannot distinguish them: the 7701
rule must be removed for the window. `/ws` is exempt from the IP filter (401, not 403, from
Hetzner), so the relay reaches the server; only the CA matters. CA source: OVH
`/data/runtime/ca/ca.crt` (sha256 `8e3083d4…` per P33-08).

One command a re-run needs:
`docker run -d --name p34relay --network c123net -p 7766:7701 -v /root/p34-ca:/ca:ro ghcr.io/falke-ai-circuit/probe:v1.20.10 relay -listen 0.0.0.0:7701 -relay-id p34relay -upstreams "wss://139.99.209.235:7701/ws,wss://139.99.209.235:443/ws" -upstream-ca /ca/ca.crt -token <T> -agent-tokens <A> -max-agents 4`

**P23-08 — frontend against two servers.** Two UI-serving servers exist (OVH 1.20.18; Hetzner
r6-srv 1.20.11 at 7764), raw JSON exists (`/api/v1/topology`), and a headless browser exists on
Hetzner (playwright chromium 1259). The blocker is the OVH allow-cidr: from Hetzner
`https://139.99.209.235:443/health` → 403 and the same filter answers `/api/v1/*`. Radxa does
not exist; the second server in the pair is Hetzner.

One command a re-run needs (prerequisite check, must print 200):
`ssh hetzner 'curl -sk -o /dev/null -w "%{http_code}\n" https://139.99.209.235:443/health'`

**P8-09 — visual proof primitives.** The API surface exists (`api_v1.go:385` capture,
`api_v1.go:520` pointer-click; agent backends `internal/agent/capture.go`,
`capture_display.go`, `capture_linux.go`, last touched `7eb4cb6` P31-171 non-X11 capture).
What is missing is any display: Hetzner is headless (0 Xorg/Xvfb/wayland processes, 0 libQt),
OVH is a headless container, EAS1 is gone. Re-home is possible on Hetzner after installing an
X11 + Qt pair; not possible as "Windows Qt".

One command a re-run needs:
`ssh hetzner 'apt-get install -y xvfb libqt5widgets5 python3-pyqt5'` then
`Xvfb :99 & DISPLAY=:99 python3 -c "import sys;from PyQt5 import QtWidgets;app=QtWidgets.QApplication(sys.argv);w=QtWidgets.QWidget();w.setWindowTitle(\"p3409\");w.show();app.exec_()"`
with the agent answering `POST /api/v1/agents/<id>/capture {"window":"p3409"}`.

**P25-15 — UI header / identity.** Still open on the served bundle: r6-srv (v1.20.11) serves
`/assets/index-DYte6oX7.js` with `LOCAL` count 0; the source component `HostBadge.tsx` carries
LOCAL but is not what the server ships. Not host-bound → P34-03 (coder) is the re-run, with
OVH 443 + Hetzner 7764 as the two-server proof (same browser/allowed-cidr prerequisite as
P23-08 for the OVH half).

One command a re-run needs:
`curl -s http://127.0.0.1:7764/assets/index-DYte6oX7.js | grep -c LOCAL` — 0 today, must be > 0.

## A2 — every named prerequisite is quoted from disk

| prerequisite | quoted from |
|---|---|
| relay allowlist flag | `cmd/probe-server/main.go:61` "comma-separated relay identities admitted to forward downstream clients: id, id:token_fp8, or *:token_fp8. Omitted = allow all; given empty = deny all." (`cmd/probe/serve.go:75` same) |
| relay ordered candidates | `cmd/probe/relay.go:16` "ordered upstream candidates, comma-separated (overrides --upstream)" |
| relay CA flag | `cmd/probe/relay.go:21` "CA certificate PEM to verify the upstream server on wss:// candidates (P19-01: wss without CA fails unless PROBE_TLS_SKIP_VERIFY=true)" |
| refusal codes | `internal/server/forward_policy.go:65-69` `RefusalPolicyDenied/FORWARD_MAX_AGENTS/FORWARD_LOOP/FORWARD_ALLOWLIST_DENIED` |
| capture + click API | `internal/server/api_v1.go:385` `POST /api/v1/agents/{id}/capture`; `:520` `POST /api/v1/agents/{id}/pointer-click` |
| OVH allow-cidr / 403 | container Cmd `--allowed-cidr 100.64.0.0/10,94.250.181.36/32`; Hetzner curl `:443/health` → 403, `:443/ws` → 401 |
| OVH DNAT 7701 live | `iptables -t nat -S` → `-A PREROUTING -i vmbr0 -p tcp -m tcp --dport 7701 -j DNAT --to-destination 10.10.10.100:7701` |
| OVH DNAT 443 live | `… --dport 443 -j DNAT --to-destination 10.10.10.100:7701` |
| Hetzner disk 100% | `df -h /` → `38G 36G 181M 100% /`; `docker system df` → `6.101GB reclaimable (56%)` |
| Hetzner disk room (amber) | 6.1GB reclaimable; 181M free |
| Hetzner no display | `ps aux | grep -iE "Xorg|Xvfb|weston|wayland"` → 0 lines; `command -v Xvfb` → empty; `grep -c libQt` → 0; `/usr/bin/apt-get` present |
| Hetzner browser | `ps aux` → `/root/.cache/ms-playwright/chromium-1259/chrome-linux64/chrome` pid 1207985; `ls /root/.cache/ms-playwright` → chromium-1259 |
| radxa unreachable | ssh → `Permission denied (publickey,password)`; `curl 100.71.4.28:7701/health` → empty; registry has no radxa-e54c row |
| served bundle LOCAL 0 | `curl -s http://127.0.0.1:7764/assets/index-DYte6oX7.js | grep -c LOCAL` → `0` |
| source carries LOCAL | `web/src/components/HostBadge.tsx:47-49` (commit `da15850` P18-06) |

## Verdict

A1 PASS (5/5 rows: requirement quoted, disposition, host, prerequisite per unit).
A2 PASS (every prerequisite quoted from a measured command or file:line above).

No unit in this set needs a Windows host or the Radxa as a *substrate*: the three that name
Radxa (P23-05/06/08) are satisfiable on Hetzner (P23-05), Hetzner→OVH (P23-06), Hetzner+OVH
(P23-08). Only P8-09 depends on hardware that no longer exists (a desktop) and is re-homeable
with Xvfb+Qt on Hetzner rather than superseded.

NOT CHECKED: P8-09's Qt/Xvfb install was not executed (read-only unit) → the claim "re-run
possible after apt install" rests on `apt-get` + Debian 12 only, not on a completed install.
