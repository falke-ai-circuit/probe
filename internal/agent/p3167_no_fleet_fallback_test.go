package agent

// P31-67 — THE FLEET-KEY WINDOW IS THE HANDSHAKE, AND IT CLOSES.
//
// The fix in agent_sec.go teaches the handshake reader to open a fleet-sealed
// frame, because a relayed channel under an ACTIVE E2E posture writes every
// handshake frame that way and no L3 record exists yet. The obvious wrong fix
// is to make the fleet key a SECOND CHANCE everywhere: on a session that has a
// live L3 record, a frame that fails under k_s2c_agent would be retried under
// sha256(token) — the key every hop holds. That is the silent downgrade the
// whole P31 chain exists to prevent, and it is exactly what P31-65's rule
// forbids.
//
// THIS CELL IS THE TRIP WIRE. It drives the post-handshake inbound dispatch
// with a live record and a frame sealed under the FLEET key. Honest code
// refuses it; a fleet-key retry after the failed L3 open admits it.
//
// Named mutation (run, measured RED, then reverted):
//
//	in openInboundFrame, after a failed L3 open:
//	    if plain, ferr := a.e2eMgr.Decrypt(msg); ferr == nil { return plain, nil }

import (
	"testing"
	"time"

	"github.com/falke-ai-circuit/probe/internal/crypto"
	"github.com/falke-ai-circuit/probe/internal/session"
)

const p3167AgentName = "p3167-agent"

func p3167Fill(b byte) []byte {
	out := make([]byte, 32)
	for i := range out {
		out[i] = b
	}
	return out
}

func p3167Transcript(t *testing.T) session.Transcript {
	t.Helper()
	tr, err := session.BuildTranscript(session.TranscriptInput{
		MinterID: "p3167-minter",
		AgentID:  p3167AgentName,
		ServerID: "p3167-server",
		EphA:     p3167Fill(0x11),
		EphS:     p3167Fill(0x22),
		CNonce:   p3167Fill(0x33),
		SNonce:   p3167Fill(0x44),
	})
	if err != nil {
		t.Fatalf("build transcript: %v", err)
	}
	return tr
}

// p3167LiveAgent returns an E2E-enabled agent holding a LIVE L3 record for one
// connection — the state openHandshakeFrame's guard and openInboundFrame's L3
// branch both ask about.
func p3167LiveAgent(t *testing.T) *Agent {
	t.Helper()
	a := New(Config{
		Token:      "p3167-token",
		Name:       p3167AgentName,
		StateDir:   t.TempDir(),
		E2EEnabled: true,
	})
	keys, err := session.DeriveRoleKeys(session.DefaultKDF(), p3167Fill(0x55), p3167Fill(0x66), p3167Transcript(t))
	if err != nil {
		t.Fatalf("derive L3 role keys: %v", err)
	}
	st := a.agentSec()
	st.live = &sealedClientSession{
		serverID: "p3167-server",
		at:       time.Now().UTC(),
		l3:       &l3Payload{keys: keys, in: session.NewL3Ledger(p3167AgentName, 0)},
	}
	return a
}

func TestP3167_NoFleetFallbackAfterRecord(t *testing.T) {
	a := p3167LiveAgent(t)
	if rec, _, _ := a.liveL3(); rec == nil {
		t.Fatalf("FIXTURE: the agent holds no live L3 record, so this cell would measure nothing")
	}

	fleet := crypto.NewManager("p3167-token", true)
	if !fleet.IsActive() {
		t.Fatalf("FIXTURE: fleet key is not active")
	}
	// (a) THE MUTANT ARM. A frame the fleet key opens — the shape a hop that
	// holds sha256(token) can inject — on a session with a live record. It
	// must be refused, and the refusal must be an error, not a plaintext.
	sealed, err := fleet.Encrypt([]byte(`{"type":"ping","id":"p3167-fleet-injected"}`))
	if err != nil {
		t.Fatalf("seal fleet frame: %v", err)
	}
	if plain, oerr := a.openInboundFrame(sealed); oerr == nil {
		t.Fatalf("POSTURE HOLE: a fleet-sealed frame was ADMITTED on a session with a live L3 record (opened into %d bytes) — "+
			"the fleet key became a second chance after the L3 open failed", len(plain))
	}

	// (b) An L3-SHAPED frame that does not authenticate (sealed under a
	// different key). Refused for the same reason, and no fallback path exists
	// that could open it, since it is not fleet-sealed either.
	wrong, err := session.DeriveRoleKeys(session.DefaultKDF(), p3167Fill(0xAA), p3167Fill(0xBB), p3167Transcript(t))
	if err != nil {
		t.Fatalf("derive wrong keys: %v", err)
	}
	foreign, err := session.SealL3(wrong.ServerKey(), p3167AgentName, 0, 1,
		session.DirS2C, session.L3OriginServer, []byte(`{"type":"ping","id":"p3167-foreign"}`))
	if err != nil {
		t.Fatalf("seal foreign L3 frame: %v", err)
	}
	if plain, oerr := a.openInboundFrame(foreign); oerr == nil {
		t.Fatalf("POSTURE HOLE: an L3 frame that did not authenticate was ADMITTED (%d bytes)", len(plain))
	}

	// (c) THE WINDOW ITSELF. Once a record exists, the handshake reader's
	// fleet-key branch must be closed too — the same frame that the drain
	// window would have opened before the record is now an unanswered offer.
	if _, _, herr := a.openHandshakeFrame(sealed); herr == nil {
		t.Fatalf("POSTURE HOLE: openHandshakeFrame still opened the fleet key after an L3 record existed")
	}

	// The honest path is unchanged: a frame sealed under the record's own key
	// opens. Without this the cell could pass by refusing everything.
	good, err := session.SealL3(a.sec.live.l3.keys.ServerKey(), p3167AgentName, 0, 1,
		session.DirS2C, session.L3OriginServer, []byte(`{"type":"ping","id":"p3167-honest"}`))
	if err != nil {
		t.Fatalf("seal honest L3 frame: %v", err)
	}
	plain, oerr := a.openInboundFrame(good)
	if oerr != nil {
		t.Fatalf("honest L3 frame refused: %v", oerr)
	}
	if string(plain) != `{"type":"ping","id":"p3167-honest"}` {
		t.Fatalf("honest L3 frame opened into %q", string(plain))
	}
}
