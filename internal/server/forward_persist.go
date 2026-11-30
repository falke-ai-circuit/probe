package server

// P28-35 — forward policy is DURABLE, and the log says so only when it is.
//
// Measured defect (probe-radxa, v1.20.4): POST forward-policy relay_all
// answered {"applied":true,...} and the client was forwarded live, then the
// container restarted and GET /api/v1/forward-policies returned
// {"count":0,"policies":{}} with the agent reading `local`. The toggle was
// real; the durability was not. This file is the durability.
//
// One mechanism, deliberately:
//   - the per-agent map lives in <store dir>/forward_policies.json beside
//     registry.json / operators.json / servers.json, written atomically
//     (temp file + rename) so a reader sees the old document or the new one,
//     never a truncated one;
//   - it is loaded at construction and Start/StartTLS refuse to serve if the
//     document is malformed — a corrupt policy file that silently reverts to
//     `local` is the same class of bug as having no file at all;
//   - the API setter persists BEFORE applying. A failed write is an error and
//     leaves the in-memory row untouched: never report success for a setting
//     that will vanish at the next restart.
//
// There is no second source of truth: --forward-all (cmd/probe-server only,
// not the shipped cmd/probe entrypoint) remains the untagged default, and an
// explicit per-agent row still wins over it. A durable row is the setting.

import (
	"encoding/json"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"strings"
	"time"
)

// forwardPolicyDocVersion is the schema version of forward_policies.json.
// Bumped only when a reader of the previous version could misread the file.
const forwardPolicyDocVersion = 1

// forwardPolicyDoc is the on-disk document. One map, one meaning: agent id →
// policy exactly as accepted by IsValidForwardAction.
type forwardPolicyDoc struct {
	Version   int               `json:"version"`
	UpdatedAt string            `json:"updated_at,omitempty"`
	Policies  map[string]string `json:"policies"`
}

// forwardPoliciesPath resolves the document beside the registry actually in
// use — the same rule serversPath applies — so "beside registry.json" is true
// in production and in a t.TempDir() test without a second path knob.
//
// An empty registry path means no store dir was configured (a Server literal
// in a test, or a dev run): persistence is DISABLED rather than silently
// pointed at a shared temp file, and every log line says "in memory only"
// instead of claiming a write. PROBE_FORWARD_POLICY_DB overrides.
func (s *Server) forwardPoliciesPath() string {
	if p := strings.TrimSpace(os.Getenv("PROBE_FORWARD_POLICY_DB")); p != "" {
		return p
	}
	reg := ""
	if s.registry != nil {
		reg = s.registry.savePath
	}
	if reg == "" {
		return ""
	}
	return filepath.Join(filepath.Dir(reg), "forward_policies.json")
}

// loadForwardPolicies reads the document into the in-memory map. A missing
// file is not an error: a fresh deployment starts with no rows and the
// documented defaults (local, or relay_all under --forward-all).
//
// A malformed document IS an error and it names the path: serving an empty
// map after a parse failure would silently revert every policy to `local`,
// which is the defect this unit exists to remove. The caller (NewServer →
// Start) refuses to listen rather than come up wrong.
func (s *Server) loadForwardPolicies() error {
	path := s.forwardPoliciesPath()
	s.forwardMu.Lock()
	defer s.forwardMu.Unlock()
	if s.forwardPolicies == nil {
		s.forwardPolicies = make(map[string]string)
	}
	if path == "" {
		return nil
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		if os.IsNotExist(err) {
			return nil
		}
		return fmt.Errorf("forward policies %s: unreadable: %w", path, err)
	}
	var doc forwardPolicyDoc
	if err := json.Unmarshal(raw, &doc); err != nil {
		return fmt.Errorf("forward policies %s: malformed document: %w", path, err)
	}
	// Validate every row before adopting any: a file carrying an action this
	// build cannot enforce must be reported, not partially loaded.
	for id, action := range doc.Policies {
		if !IsValidForwardAction(action) {
			return fmt.Errorf("forward policies %s: agent %q carries unknown action %q (want local|relay|relay_all)", path, id, action)
		}
	}
	for id, action := range doc.Policies {
		s.forwardPolicies[id] = action
	}
	log.Printf("[forward] loaded %d persisted policies from %s", len(doc.Policies), path)
	return nil
}

// saveForwardPoliciesLocked writes policies atomically to path. Caller holds
// forwardMu (the source map is read under it, and every writer is a setter)
// and passes the exact document to publish, so the caller can present a
// candidate map and publish it only if the write succeeds.
//
// writeFileAtomic is the same discipline the registry and servers stores use:
// temp file in the same directory, fsync, rename, directory fsync. Never an
// in-place truncate — a crash mid-write would otherwise leave a zero-length
// policy file, i.e. every policy silently `local`.
func (s *Server) saveForwardPoliciesLocked(path string, policies map[string]string) error {
	doc := forwardPolicyDoc{
		Version:   forwardPolicyDocVersion,
		UpdatedAt: time.Now().UTC().Format(time.RFC3339),
		Policies:  make(map[string]string, len(policies)),
	}
	for id, action := range policies {
		doc.Policies[id] = action
	}
	raw, err := json.MarshalIndent(doc, "", "  ")
	if err != nil {
		return fmt.Errorf("marshal: %w", err)
	}
	if err := writeFileAtomic(path, raw, 0o600); err != nil {
		return err
	}
	return nil
}

// PersistForwardPolicies writes the current map to <store dir>/forward_policies.json.
// Exported for the acceptance run and for an operator-triggered flush; the
// setter uses the same path so there is one author of the document.
// Returns an empty path and a nil error when persistence is not configured.
func (s *Server) PersistForwardPolicies() (string, error) {
	path := s.forwardPoliciesPath()
	if path == "" {
		return "", nil
	}
	s.forwardMu.Lock()
	defer s.forwardMu.Unlock()
	if err := s.saveForwardPoliciesLocked(path, s.forwardPolicies); err != nil {
		return path, err
	}
	return path, nil
}

// ForwardPoliciesPath reports where policies are persisted, for logs and for
// the acceptance run that has to name the file it corrupted. Empty means
// persistence is not configured.
func (s *Server) ForwardPoliciesPath() string { return s.forwardPoliciesPath() }
// forwardPolicyKeysForDelete names every policy key that belongs to the agent
// being deleted. Two keys can: the exact registry id, and — for a relayed
// client, whose registry id is relay/<link>/<name> — no second form. The
// trailing-name fallback forwardPolicyFor uses is deliberately NOT applied
// here: a bare name may be a different agent's row, and a delete must never
// drop a policy that still governs a live neighbour. So one key, named.
func (s *Server) forwardPolicyKeysForDelete(agentID string) []string {
	if agentID == "" {
		return nil
	}
	s.forwardMu.RLock()
	defer s.forwardMu.RUnlock()
	if _, ok := s.forwardPolicies[agentID]; !ok {
		return nil
	}
	return []string{agentID}
}

// ForgetForwardPolicy drops one agent's durable policy row — the delete path's
// cleanup, so a removed agent leaves nothing behind.
//
// Measured defect (probe-radxa, P30-03): two agents were deleted from the
// roster and GET /api/v1/forward-policies still answered {"count":2,...} for
// ids nothing else could name. Registry.Remove touches the agent map only, by
// design; the policy document is a second store and needs its own removal.
//
// One mechanism, same as the setter: build the candidate document, write it
// atomically, and only then drop the in-memory row. A failed write returns an
// error and leaves the row in place, so the caller (the delete handler) can
// refuse the whole delete instead of producing a half-removed agent. Absent
// key is not an error — deleting an agent that never had a policy is normal.
//
// Only the exact key is dropped. forwardPolicyFor also resolves a relayed
// client's trailing name, but that segment can belong to a different live
// agent, and deleting one row must never silently re-policy another.
func (s *Server) ForgetForwardPolicy(agentID string) error {
	if agentID == "" {
		return nil
	}
	path := s.forwardPoliciesPath()
	s.forwardMu.Lock()
	defer s.forwardMu.Unlock()
	if _, ok := s.forwardPolicies[agentID]; !ok {
		return nil
	}
	if path != "" {
		candidate := make(map[string]string, len(s.forwardPolicies))
		for id, pol := range s.forwardPolicies {
			if id == agentID {
				continue
			}
			candidate[id] = pol
		}
		if err := s.saveForwardPoliciesLocked(path, candidate); err != nil {
			return fmt.Errorf("forward policy for %s NOT dropped (agent kept): %w", agentID, err)
		}
	}
	delete(s.forwardPolicies, agentID)
	if path != "" {
		log.Printf("[forward] policy row dropped with agent=%s path=%s", agentID, path)
	} else {
		log.Printf("[forward] policy row dropped with agent=%s (in memory only: no store dir configured)", agentID)
	}
	return nil
}

