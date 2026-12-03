package server

// P31-51 ROW 2 — A CAPTURED SEALED FRAME MUST NOT RE-REGISTER AN AGENT ON
// ANOTHER CHANNEL.
//
// THIS CELL IS RED ON PURPOSE. It asserts the SECURE property; at this head the
// property is false, so the failure is the deliverable. The failure text names
// the breach: the re-registered agent row.
//
// WHAT THE P31-28 AUDIT GATE MEASURED (P31-28_AUDIT_GATE.md §3, verdict BREAK):
// the sealed `agent_info` frame of the victim was captured on link r1 channel 2
// and then handed to the server as a brand-new channel's first frame. The
// server admitted the channel and registered the agent again:
//
//	[server] relay r1: channel 3 opened
//	[server] relayed agent registered: relay/r1/victim (relay=r1, channel=3)
//
// "The attacker needs a capture of one frame and a downstream token; it does
// not need the agent, its key, or its socket."
//
// THE STRUCTURAL GAP, as code: internal/crypto/e2e.go:53/70 seal and open with
// NIL AAD. Nothing ties the ciphertext to a channel, a direction, a hop or a
// sequence number, so the GCM tag authenticates the BYTES and says nothing
// about WHERE they are being used. The channel number travels in the relay's
// 5-byte framing header, outside the sealed region, and no receive-side ledger
// exists on this path.
//
// COUNTER-EVIDENCE ALREADY IN THE TREE, and the point of the finding:
// internal/session/sealed.go:137 defines the correct AAD (HelloAAD(channelID,
// seq, dir)), :183/:210 seal and open with it, and :265 SeqLedger.OpenSealed
// already refuses replay on the same channel. NO PRODUCTION PATH CALLS ANY OF
// IT — the arrived frame is opened by crypto.Manager.Decrypt at
// internal/server/relay_ws.go:634/726, which takes no channel and no sequence.
//
// WHAT THIS CELL NEEDS TO PASS — the change that makes the secure property
// true, so a future unit knows when to expect the red to clear:
//
//	wire the L2 sealed path into the relayed-channel carrier: pass the channel
//	id and a per-(channel,direction) sequence into sealing/opening and enforce
//	session.SeqLedger on receive, i.e. make relay_ws.go open with
//	session.OpenSealed instead of crypto.Manager.Decrypt. Named as a unit:
//	P31-12B relayed-channel sealing with channel-bound AAD and a receive-ledger.
//
// MECHANISM, NOT CONCLUSION: the captured bytes are the ones the REAL agent
// sealed and the REAL relay forwarded (recorded by the row-1 tee). The replay
// goes to the REAL server over a NEW relay registration (link r2) on a NEW
// channel the victim never dialled. The assertion is on the server's own
// registry: a row that names the victim on a link it never dialled.
//
// PROVENANCE CONTROL, in the same cell rather than a separate test: before the
// capture is replayed, an identically-shaped payload sealed under a key the
// server does not hold is replayed on a third link. If THAT registers, the
// measurement below is contaminated and the cell says so instead of claiming a
// breach — a fixture failure must never be mistaken for the security fact.

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/gorilla/websocket"
)

// p3151ReplayLink registers a relay link on the live server and replays
// sealedPayload as the first data frame of a channel it opens there. The
// channel number is one no link in this rig uses for a real agent, so any row
// that appears was produced by these bytes.
func p3151ReplayLink(t *testing.T, rig *p3151Rig, linkID string, sealedPayload []byte) (byte, uint32) {
	t.Helper()
	wsURL := "ws" + rig.ts.URL[len("http"):] + "/ws"
	conn, _, err := websocket.DefaultDialer.Dial(wsURL, http.Header{
		"Authorization": []string{"Bearer " + p3151Token},
	})
	if err != nil {
		t.Fatalf("FIXTURE: dial replay link %s: %v", linkID, err)
	}
	t.Cleanup(func() { _ = conn.Close() })

	const magic = 0x7A
	reg, _ := json.Marshal(map[string]interface{}{"type": "relay_register", "relay_id": linkID})
	if err := conn.WriteMessage(websocket.BinaryMessage, p2104Frame(magic, 0, reg)); err != nil {
		t.Fatalf("FIXTURE: send relay_register on %s: %v", linkID, err)
	}
	conn.SetReadDeadline(time.Now().Add(3 * time.Second))
	data, rerr := readOne(t, conn)
	conn.SetReadDeadline(time.Time{})
	if rerr != nil {
		t.Fatalf("FIXTURE: no answer to relay_register on %s: %v", linkID, rerr)
	}
	if _, ch, body, perr := parseRelayFrame(data); perr != nil || ch != 0 {
		t.Fatalf("FIXTURE: registration answer on %s is not a control frame (%d, %q)", linkID, ch, body)
	}

	const chanID = uint32(9)
	open, _ := json.Marshal(map[string]interface{}{
		"type": "channel_open", "channel_id": chanID, "relay_id": linkID,
	})
	if err := conn.WriteMessage(websocket.BinaryMessage, p2104Frame(magic, 0, open)); err != nil {
		t.Fatalf("FIXTURE: send channel_open on %s ch%d: %v", linkID, chanID, err)
	}
	if err := conn.WriteMessage(websocket.BinaryMessage, p2104Frame(magic, chanID, sealedPayload)); err != nil {
		t.Fatalf("FIXTURE: replay sealed payload on %s ch%d: %v", linkID, chanID, err)
	}
	return magic, chanID
}

// readOne reads one message, returning its payload.
func readOne(t *testing.T, conn *websocket.Conn) ([]byte, error) {
	t.Helper()
	_, data, err := conn.ReadMessage()
	return data, err
}

// TestP3151_CapturedFrameCannotReRegisterOnAnotherChannel is the row-2 cell. It
// asserts the SECURE property:
//
//	replaying a captured sealed frame on another channel does NOT re-register
//	the agent there.
//
// At 5626b06 the property is false and this cell FAILS, naming the agent row
// the replayed bytes produced on a link the victim never dialled.
func TestP3151_CapturedFrameCannotReRegisterOnAnotherChannel(t *testing.T) {
	rig := p3151StartRig(t)

	// The capture: the victim's own sealed agent_info, forwarded by the real
	// relay. A fixture failure here is a Fatalf, never the security fact.
	_, sealed, _, _ := p3151CapturedSealedForm(t, rig)
	if len(sealed) == 0 {
		t.Fatalf("FIXTURE: no sealed payload captured to replay")
	}

	// Precondition: the victim exists on its OWN link only, so any row on a
	// replay link afterwards is caused by the replay and nothing else.
	victimOwn := "relay/" + p3151RelayID + "/" + p3151AgentName
	if !p2104RegistryHas(rig.srv, victimOwn) {
		t.Fatalf("FIXTURE: the victim never registered on its own link %q", victimOwn)
	}

	// PROVENANCE CONTROL: same shape, different key. Nothing must register.
	foreign, ferr := p3151SealUnder(t, "a-key-the-server-does-not-have")
	if ferr != nil {
		t.Fatalf("FIXTURE: seal foreign payload: %v", ferr)
	}
	const controlLink = "p3151-r3"
	p3151ReplayLink(t, rig, controlLink, foreign)
	time.Sleep(1200 * time.Millisecond)
	for _, id := range p3151RowIDs(rig.srv) {
		if strings.Contains(id, controlLink) {
			t.Fatalf("CONTROL BROKEN: a payload sealed under a FOREIGN key registered %q — the "+
				"measurement below could not be attributed to the captured frame", id)
		}
	}
	t.Logf("provenance control holds: a foreign-key payload registered nothing on %s", controlLink)

	const replayLink = "p3151-r2"
	magic, chanID := p3151ReplayLink(t, rig, replayLink, sealed)
	t.Logf("replayed %d captured sealed bytes on link %s channel %d (magic 0x%02X)",
		len(sealed), replayLink, chanID, magic)

	// The replay lands asynchronously on the arrival goroutine.
	deadline := time.Now().Add(5 * time.Second)
	var landed []string
	for time.Now().Before(deadline) {
		landed = nil
		for _, id := range p3151RowIDs(rig.srv) {
			if id != victimOwn && strings.Contains(id, replayLink) &&
				strings.Contains(id, p3151AgentName) {
				landed = append(landed, id)
			}
		}
		if len(landed) > 0 {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}

	if len(landed) > 0 {
		t.Errorf("ROW 2 BREACH — a captured sealed frame RE-REGISTERED the agent on a channel it was "+
			"never sealed for: %v (sealed on link %s, replayed on link %s channel %d). The ciphertext "+
			"carries no channel binding and the receive path enforces no sequence ledger, so the same "+
			"%d bytes are a valid first frame anywhere. Rows now: %v",
			landed, p3151RelayID, replayLink, chanID, len(sealed), p3151RowIDs(rig.srv))
		return
	}
	t.Logf("secure property holds: the replay registered nothing on %s; rows=%v",
		replayLink, p3151RowIDs(rig.srv))
}

// p3151RowIDs returns the agent ids the server currently holds.
func p3151RowIDs(srv *Server) []string {
	recs := srv.registry.ListAgents()
	ids := make([]string, 0, len(recs))
	for _, r := range recs {
		ids = append(ids, r.AgentID)
	}
	return ids
}
