package server

// P31-62 §2.1/§2.2 — COMPOSING A RELAYED CHANNEL'S L3 RECORD KEY.
//
// THE PROBLEM, in one sentence: a relayed channel has two names that are not
// interchangeable, and only one of them can be the AAD.
//
//	name                  relay/<link>/<name>        who can build it
//	------------------    ----------------------    ---------------------------------
//	bare (agent_id)       —                         the AGENT, from cfg.Name
//	composed              the record key            the SERVER, from the link it rode
//
// The agent seals its own frames against L3AAD(cfg.Name, …) — agent.go:419
// hardcodes it, and nothing on the wire tells the agent the id the server
// composes for its channel. So the record must be keyed by the composed id
// (unique per link: two links each carrying a "victim" are two principals) and
// must carry the BARE id as its AAD value. One field for both is the failure
// mode: the server builds L3AAD("relay/<link>/<name>") while the agent built
// L3AAD("<name>"), every relayed frame fails its GCM tag, and the symptom is
// "L3 does not work on relays" with no refusal that names the cause.
//
// WHY COMPOSE AT HANDSHAKE rather than write under the bare name and rename at
// registration (P31-40 Step 6's shape): the offer arrives on a concrete
// *relaySession, so session.relayID is in scope the moment the hello is
// consumed. The composed id is therefore known BEFORE registration, which
// removes the rename window entirely and leaves recordSealedState a no-op.
//
// WHAT THIS FILE DOES NOT DO: it derives nothing, holds no key, reads no bytes.
// The keys it records are the ones negotiateSealedHandshake derived — this is
// the naming decision applied to a completed exchange, nothing more.

import (
	"fmt"

	"github.com/falke-ai-circuit/probe/internal/session"
)

// RefusalRelayChannelAlreadySealed is the answer a SECOND handshake for an
// already-recorded composed id gets (P31-62 §2.5).
//
// Why refuse instead of overwrite: two channels claiming one name on one link
// are two sessions for one principal. The second install would reset the
// first's keys and ledger, and the first channel's very next frame — sealed
// under the keys IT negotiated — would fail its tag and read as a forgery. The
// first channel keeps its record and its ledger; the second is answered by name
// and its channel released.
//
// The code is its own name, not a FORWARD_* member: those describe admission
// policy decisions, and this one is a crypto-state collision on a channel that
// may already be admitted.
const RefusalRelayChannelAlreadySealed = "RELAY_CHANNEL_ALREADY_SEALED"

// relayedL3ID composes the record key for a relayed channel: relay/<link>/<name>.
//
// It is the SAME composition relay_ws.go:829 performs at registration and
// internal/relay/relay.go:74-76 performs for the relay's own client id, so the
// record, the registry row and the topology view cannot disagree about what a
// channel is called.
func relayedL3ID(relayID, bareName string) string {
	return relayIDPrefix + relayID + "/" + bareName
}

// recordRelayedL3Session installs the L3 record for a relayed channel at the
// point its handshake completed — after sec_finish verified, before the
// registration is read. It is the relayed path's ONLY writer of an L3 record;
// the direct path keeps agent_sec.go:509.
//
// Called with the facts the handshake produced: the link the offer rode, the
// hello it verified, and the role keys derived from the same ECDH secret. The
// returned id is the composed map key, which is also what dropL3Session and the
// relayed teardown must use.
//
// AAD id, channel id: the AAD carries the BARE name the agent sealed against
// (hello.AgentID), and channel_id 0 (§2.3 / M6) — the agent cannot learn its
// relay channel number, and a number the relay supplies is a value the
// adversary chooses, not a binding. What binds the frame is the KEY: one
// channel runs one handshake, so channel A's frames cannot open under channel
// B's record, and the exactly-next ledger covers replay inside a channel.
func (s *Server) recordRelayedL3Session(relayID string, hello secHelloFrame, keys *session.L3RoleKeys) (string, error) {
	if relayID == "" || hello.AgentID == "" || keys == nil {
		return "", fmt.Errorf("relayed L3 record for link %q agent %q: incomplete handshake facts", relayID, hello.AgentID)
	}
	composed := relayedL3ID(relayID, hello.AgentID)
	if !s.recordL3SessionIfAbsent(composed, keys, 0, hello.AgentID) {
		return composed, &ForwardRefusalError{
			Code:    RefusalRelayChannelAlreadySealed,
			AgentID: composed,
			Reason: fmt.Sprintf("link %s already holds an L3 record for %q: a second channel claiming the same name is a second session for one principal, and installing it would reset the first channel's keys and ledger — the first channel keeps them",
				relayID, hello.AgentID),
		}
	}
	return composed, nil
}
