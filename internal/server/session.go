package server

import (
	"strings"
	"sync"
)

// SessionContext holds per-agent session data: memories, skills, context.
type SessionContext struct {
	AgentID  string
	Memories []Memory
	Skills   []Skill
	Context  string // arbitrary context string for the Hermes session
}

// Memory is a key-value memory entry.
type Memory struct {
	Key   string `json:"key"`
	Value string `json:"value"`
}

// Skill is a named capability the agent can invoke.
type Skill struct {
	Name        string `json:"name"`
	Description string `json:"description"`
	Enabled     bool   `json:"enabled"`
}

// SessionManager manages per-agent Hermes session contexts.
type SessionManager struct {
	mu       sync.RWMutex
	sessions map[string]*SessionContext
}

// NewSessionManager creates a new session manager.
func NewSessionManager() *SessionManager {
	return &SessionManager{
		sessions: make(map[string]*SessionContext),
	}
}

// CreateSession creates a new session context for an agent.
func (sm *SessionManager) CreateSession(agentID string) *SessionContext {
	sm.mu.Lock()
	defer sm.mu.Unlock()

	ctx := &SessionContext{
		AgentID:  agentID,
		Memories: make([]Memory, 0),
		Skills:   make([]Skill, 0),
		Context:  "",
	}
	sm.sessions[agentID] = ctx
	return ctx
}

// GetSession retrieves the session for an agent, or nil if not found.
func (sm *SessionManager) GetSession(agentID string) *SessionContext {
	sm.mu.RLock()
	defer sm.mu.RUnlock()
	return sm.sessions[agentID]
}

// RemoveSession deletes an agent's session.
func (sm *SessionManager) RemoveSession(agentID string) {
	sm.mu.Lock()
	defer sm.mu.Unlock()
	delete(sm.sessions, agentID)
}

// AddMemory adds a memory entry to an agent's session.
func (sm *SessionManager) AddMemory(agentID, key, value string) {
	sm.mu.Lock()
	defer sm.mu.Unlock()
	if ctx, ok := sm.sessions[agentID]; ok {
		ctx.Memories = append(ctx.Memories, Memory{Key: key, Value: value})
	}
}

// SetMemory sets a key-value memory entry, replacing any existing value for that key.
// Used for high-frequency updates like stream frames to avoid unbounded slice growth.
func (sm *SessionManager) SetMemory(agentID, key, value string) {
	sm.mu.Lock()
	defer sm.mu.Unlock()
	if ctx, ok := sm.sessions[agentID]; ok {
		for i, m := range ctx.Memories {
			if m.Key == key {
				ctx.Memories[i].Value = value
				return
			}
		}
		ctx.Memories = append(ctx.Memories, Memory{Key: key, Value: value})
	}
}

// GetMemory retrieves the last value for a key, or empty string if not found.
func (sm *SessionManager) GetMemory(agentID, key string) string {
	sm.mu.RLock()
	defer sm.mu.RUnlock()
	if ctx, ok := sm.sessions[agentID]; ok {
		for i := len(ctx.Memories) - 1; i >= 0; i-- {
			if ctx.Memories[i].Key == key {
				return ctx.Memories[i].Value
			}
		}
	}
	return ""
}

// DeleteMemory removes every entry for one key from an agent's session. It is
// how a value that has become untrue is retired — a stopped stream's frame
// (P31-167) — as opposed to overwritten, which would leave the old value
// readable until the next write. Returns whether anything was removed.
func (sm *SessionManager) DeleteMemory(agentID, key string) bool {
	sm.mu.Lock()
	defer sm.mu.Unlock()
	ctx, ok := sm.sessions[agentID]
	if !ok {
		return false
	}
	kept := ctx.Memories[:0]
	removed := false
	for _, m := range ctx.Memories {
		if m.Key == key {
			removed = true
			continue
		}
		kept = append(kept, m)
	}
	ctx.Memories = kept
	return removed
}

// MemoriesWithPrefix returns the keys of an agent's session memory that start
// with prefix, each mapped to its current (last-written) value. Callers use it
// to ask a question about a FAMILY of keys — "which streams does this agent
// hold a frame for" (P31-167) — under one lock, rather than reading keys one at
// a time and racing a writer in between.
func (sm *SessionManager) MemoriesWithPrefix(agentID, prefix string) map[string]string {
	sm.mu.RLock()
	defer sm.mu.RUnlock()
	out := map[string]string{}
	ctx, ok := sm.sessions[agentID]
	if !ok {
		return out
	}
	for _, m := range ctx.Memories {
		if strings.HasPrefix(m.Key, prefix) {
			out[m.Key] = m.Value
		}
	}
	return out
}

// AddSkill adds a skill to an agent's session.
func (sm *SessionManager) AddSkill(agentID, name, description string) {
	sm.mu.Lock()
	defer sm.mu.Unlock()
	if ctx, ok := sm.sessions[agentID]; ok {
		ctx.Skills = append(ctx.Skills, Skill{Name: name, Description: description, Enabled: true})
	}
}

// SetContext sets the context string for an agent's session.
func (sm *SessionManager) SetContext(agentID, context string) {
	sm.mu.Lock()
	defer sm.mu.Unlock()
	if ctx, ok := sm.sessions[agentID]; ok {
		ctx.Context = context
	}
}

// ListSessions returns a copy of all active session IDs.
func (sm *SessionManager) ListSessions() []string {
	sm.mu.RLock()
	defer sm.mu.RUnlock()
	ids := make([]string, 0, len(sm.sessions))
	for id := range sm.sessions {
		ids = append(ids, id)
	}
	return ids
}
