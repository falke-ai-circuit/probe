package server

// P30-16 — a dialling server must be reachable as an agent from the upstream.
//
// The measured defect: from the upstream (OVH) side, `exec` on the peer id the
// dialling server registered under (`radxa-e54c`) answered AGENT_UNAVAILABLE
// "not in the direct conn-map and no relay channel carries it". The id is real
// — the upstream holds a live relay session under it — but a relay registration
// carries a LINK, not a commandable endpoint: the resolver only reaches a direct
// connection or a relay channel that carries an agent, and a server that merely
// dialled in is neither.
//
// The fix is not a fourth wire role (A3 keeps `server|relay|agent`). A dialling
// server reaches its upstream the same way every host in the fleet does, and
// then the id the upstream already lists for that host IS the commandable agent:
//
//   - on adoption (peer_hello consumed — the same moment the peer backend calls
//     `connected`), the dialling server starts ONE in-process agent that dials
//     its upstream's /ws with the peer's own token, under the peer's own id;
//   - that agent is the ordinary agent stack (exec, fs, permissions), so the
//     command semantics on the far side are the real ones, not a second
//     implementation of exec living in the server;
//   - the upstream registers it exactly as it registers any direct agent
//     (server_ws.go arrival path → registry.Register + conns), so
//     resolveAgentTransport reaches it with no new resolver branch and no
//     weakening of the absence answer: an id with no connection and no channel
//     still refuses AGENT_UNAVAILABLE by name (A2).
//
// Because the agent's id and the peer's id are the same value, the peer node in
// topology resolves to the commandable agent with no new field on the wire and
// no new node type. api_v1_phase4.go drops the duplicate agent node that same-id
// registration would otherwise emit.
//
// Ownership: one host agent per peer runtime, started on adoption and stopped by
// the same teardown that stops the relay (disable/delete/replace), so a peer
// that is gone cannot leave a live agent behind. The agent's own Run loop owns
// reconnection (the standard backoff), which is why this is started once rather
// than per uplink reconnect.

import (
	"log"
	"os"
	"path/filepath"
	"time"

	"github.com/falke-ai-circuit/probe/internal/agent"
)

// hostAgentConfig builds the agent a dialling server runs for one peer. ok=false
// means the peer cannot host an agent (no dialable upstream, or no unsealed
// credential to present) — an honest skip, never a half-configured dial.
//
// E2E posture follows THIS server's own posture: the two ends of a fleet link
// are configured alike (both `--e2e` by default), and the agent must speak the
// same shape as the rest of the deployment's agents. A mismatch is not silent —
// an E2E-active upstream refuses a plaintext hello with E2E_KEY_REQUIRED on the
// wire, and an E2E-active agent's sealed hello is refused by a plaintext
// upstream's relay classifier — so the failure is named by the existing code
// paths rather than invented here.
func (s *Server) hostAgentConfig(peerID, upstreamURL, token string) (agent.Config, bool) {
	url := normalizeUpstreamURL(upstreamURL)
	if url == "" || token == "" || peerID == "" {
		return agent.Config{}, false
	}
	active := s.e2eMgr != nil && s.e2eMgr.IsActive()
	return agent.Config{
		Mode:       "outbound",
		URL:        url,
		Token:      token,
		Name:       peerID,
		MaxRetries: 0, // the upstream comes back; the agent waits rather than exiting
		BackoffMin: time.Second,
		BackoffMax: 30 * time.Second,
		// The agent runs as this server's principal, which is the same principal
		// the operator already trusts for the server itself. Permissions are the
		// full tier because "commandable" is the entire point of the unit; a
		// sandbox here would answer exec with permission_denied and look like the
		// defect returning.
		Permissions: "full",
		E2EEnabled:  active,
		// The run-state record is the agent's own publication. Left to the
		// default resolver it would land on the shared status path and overwrite
		// the record of a probe agent actually installed on this host, so it is
		// pinned per peer: the host agent's liveness is separate from the
		// installed agent's.
		StatusPath: filepath.Join(os.TempDir(), "probe-host-agent-"+peerID+".status.json"),
	}, true
}

// startHostAgent starts one host agent for peerID if it is not already running.
// Called on every adoption; idempotent by construction — the runtime holds the
// agent, and a second adoption of the same peer finds it and returns.
//
// It never dials under pm.mu: the agent is constructed first (no I/O), installed
// under the lock only when the runtime is still the live one, and Run is handed
// to a goroutine.
func (pm *peerManager) startHostAgent(id string) {
	pm.mu.Lock()
	rt := pm.peers[id]
	if rt == nil || rt.stopped {
		pm.mu.Unlock()
		return
	}
	if rt.hostAgent != nil {
		pm.mu.Unlock()
		return
	}
	rec := rt.cfg
	storeRef := pm.credStore
	pm.mu.Unlock()

	store := storeRef
	if store == nil {
		var err error
		store, err = pm.srv.peerCredentials()
		if err != nil {
			log.Printf("[peers] %s: host agent skipped, credential store unavailable: %v", id, err)
			return
		}
	}
	raw, err := unsealPeerToken(store, rec.TokenSealed)
	if err != nil {
		log.Printf("[peers] %s: host agent skipped, token unsealable: %v", id, err)
		return
	}
	cfg, ok := pm.srv.hostAgentConfig(rec.ID, rec.Upstream, raw)
	if !ok {
		log.Printf("[peers] %s: host agent skipped, no dialable upstream or credential", id)
		return
	}

	a := agent.New(cfg)

	pm.mu.Lock()
	rt = pm.peers[id]
	if rt == nil || rt.stopped || rt.hostAgent != nil {
		// The runtime went away (or another adoption won) while we unsealed.
		pm.mu.Unlock()
		a.Stop()
		return
	}
	rt.hostAgent = a
	pm.mu.Unlock()

	log.Printf("[peers] %s: host agent dialling upstream %s as agent id %s (the peer node is now commandable from upstream)", id, cfg.URL, id)
	go func() {
		if err := a.Run(); err != nil {
			log.Printf("[peers] %s: host agent exited: %v", id, err)
		}
	}()
}

// stopHostAgent stops the host agent owned by peerID, if any. Called from the
// teardown paths that already stop the peer's relay so a removed peer cannot
// leave a live agent registered upstream.
func (pm *peerManager) stopHostAgent(id string) {
	pm.mu.Lock()
	rt := pm.peers[id]
	var a *agent.Agent
	if rt != nil {
		a = rt.hostAgent
		rt.hostAgent = nil
	}
	pm.mu.Unlock()
	if a != nil {
		a.Stop()
		log.Printf("[peers] %s: host agent stopped", id)
	}
}
