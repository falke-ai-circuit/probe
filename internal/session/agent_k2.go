package session

// P31-10A — K2 at rest: the AGENT half of the §4.1 key material.
//
// P31-07 gave the SERVER a persisted K1 (LoadOrCreateIdentity →
// <store>/server_identity.key). This file is the same primitive for the other
// principal: an agent's K2, minted once per agent at enrollment and reloaded on
// every later start.
//
// Why the reload is the whole point, stated as the failure it prevents: if an
// agent minted a fresh K2 on each start, then every session would be a first
// contact, every pin an operator recorded would mismatch (ErrPinnedKeyMismatch,
// §11 E6), and the pin table would be decorative — which is exactly the property
// P31-06 refuses to give up. A key that does not survive a restart is not an
// identity, it is a nonce.
//
// The file is a SEPARATE name in the SAME rule as K1 (32-byte seed, 0600 in a
// 0700 directory, tmp+fsync+rename, corrupt file refused rather than repaired).
// The difference is only which directory and which basename: an agent has no
// servers.json, so its store directory is the agent's own state directory
// (Config.StateDir → PROBE_STATE_DIR → <config dir>/state), the same directory
// P8-04 already keeps durable state in.
//
// FAIL CLOSED ON WRITE ERROR (the P31-07 precedent, followed here): mintIdentity
// returns an error when the seed did not reach disk, and it now also READS THE
// SEED BACK before returning it. A caller therefore cannot hold an identity that
// exists only in memory — "persisted" is a measurement (the bytes on disk), not
// an intention (the write call returned nil).

const (
	// AgentIdentityFileName is the per-agent K2 basename. Distinct from
	// ServerIdentityFileName so a host that runs both a server and an agent
	// out of one directory cannot have the two principals share a key.
	AgentIdentityFileName = "agent_identity.key"
)

// LoadOrCreateAgentIdentity returns the K2 identity for an agent whose durable
// state lives in storeDir, minting and persisting it on first use and reloading
// it thereafter.
//
// id is the agent id this key belongs to — the same id the agent will declare in
// its sec_hello and register under. It is not persisted beside the seed for the
// reason P31-07 gives for K1: the id belongs to the record that owns the
// principal (the install's config name / the mint registry), and a second copy
// would be a second source of truth for the same fact.
//
// Every failure is returned, never repaired: an unreadable, truncated or
// oversized key file is ErrIdentityStore, and a seed that cannot be written or
// read back is ErrIdentityStore. Minting over material that could not be read is
// the one outcome that must not happen silently — it would rotate an agent's
// identity at the moment an operator is already having a bad day.
func LoadOrCreateAgentIdentity(storeDir, id string) (Identity, error) {
	return loadOrCreateIdentityIn(storeDir, AgentIdentityFileName, id)
}
