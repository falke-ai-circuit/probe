# P40-02 — CLOSE P40 (dietpi-arr re-onboard)

unit: P40-02
owner: orchestrator
workflow: wf_probe1 / P40
measured: 2026-12-30T11:44–11:50Z (lane-run)

## Verification

| # | Check | Evidence (lane-run) | Verdict |
|---|-------|---------------------|---------|
| V1 | P40-01 artefact on disk | /opt/data/tmp/probe123/P40/P40-01_DIETPI.md 19,109 B, sha d0e41eafb01b; verdict rows A1-A4, V1-V3 all PASS at 09:37 and 11:10Z | PASS |
| V2 | dietpi-arr on the new build | OVH registry: `relay/fwd-srv-073dd2f8/dietpi-arr` version 1.20.18, status active, last_heartbeat 2026-12-30T11:46:02Z, stale false, health_score 1, arch arm64; direct `dietpi-arr` row inactive (expected — old direct path) | PASS |
| V3 | route | P40-01 amendment: dietpi client rebuilt to wss://radxa-e54c:7701/ws (sha 56b733d1); radxa peer uplink radxa->OVH wss 443 connected 11:04:06Z; forward policy relay_all | PASS |
| V4 | commits in probe main | f9ad970, fc4ef74, 39cb970 (record sha in header) | PASS |
| V5 | plaintext upgrades | P40-01 quoted `docker logs grep -c "plaintext upgrade"` = 0 | PASS |
| V6 | dispatchable field | on-disk registry snapshot reads dispatchable=false and liveness_source="" for both dietpi rows; the API path computes it on read (`decorateAgentLiveness`, internal/server/agent_visibility.go:381) and the artefact's API row at 11:10:38Z read dispatchable=true liveness=relay — the persisted snapshot's zero value is not the API truth, but it was not re-confirmed via API in this turn (operator API token not available to the lane; CT100 is 403 by allowed-cidr since P33-20, loopback token probe returned 401) | OPEN (low) |

## Disposition

P40's owner ask (dietpi-arr reachable again on a wss build) is met: the agent is active on 1.20.18 via the radxa relay with fresh heartbeats.
One open item to confirm on the next operator API call: `GET /api/v1/agents` should show `dietpi-arr` / the relayed id with dispatchable=true, liveness_source=relay.
Open items carried from P40-01 §6.8: radxa hop runs with two env opts because 1.20.18 has no peer ca_pem; StartTLS does not bootstrap peers (re-arm via PUT /api/v1/peers/radxa after restart); relayed child id is prefixed `relay/fwd-srv-073dd2f8/dietpi-arr`.

## Milestone

P40 closes: P40-01 PASS, P40-02 (this) PASS. Pointer next: P39 (PROBE UI UNIFICATION + RADXA AS A SERVER, 6 units planned, P39-01 architect not yet dispatched).

**Commit:** 874cf27
verdict_sha_of_head: 874cf27
