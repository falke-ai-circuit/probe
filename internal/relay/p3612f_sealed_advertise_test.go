package relay

// P36-12F — the SEALED-client contract of the advertised snapshot.
//
// P36-12 gate finding F1: under the default posture (--e2e=true on serve and
// connect), an agent encrypts its first frame with the shared-token E2E cipher.
// The relay holds no key for that hop (P31-23A blind hop), so the bytes it
// stores as Channel.FirstFrame are ciphertext, not an agent_info envelope.
// advertisedSnapshot() names a channel ONLY through
// clientNameFromFirstFrame(ch.FirstFrame); ciphertext yields "" and the channel
// is skipped — so sendAdvertisement() (P36-11) fires on every client-set change
// but publishes ZERO named children for a sealed client.
//
// This cell pins that behaviour so a future change to the name-derivation
// contract cannot silently break the "skip what you cannot name" rule, and so
// nobody reads the P36-11 plaintext measurement (--e2e=false) as the default
// posture.

import (
	"encoding/json"
	"testing"
	"time"

	"github.com/gorilla/websocket"

	"github.com/falke-ai-circuit/probe/internal/crypto"
)

// p3612fDialSealedAgent dials the relay and sends its first frame exactly as a
// default (--e2e=true) agent does: the agent_info envelope encrypted with
// crypto.NewManager(token, true).
func p3612fDialSealedAgent(t *testing.T, listen, token, name string) *websocket.Conn {
	t.Helper()
	mgr := crypto.NewManager(token, true)
	if err := mgr.CipherError(); err != nil {
		t.Fatalf("e2e manager (token=%q): %v", token, err)
	}
	if !mgr.IsActive() {
		t.Fatalf("e2e manager with enabled=true is not active — cannot produce the sealed bytes")
	}
	ct, err := mgr.Encrypt(p3006AgentFirstFrame(t, name))
	if err != nil {
		t.Fatalf("encrypt first frame: %v", err)
	}
	// The sealed frame is ciphertext, not an envelope: this is the whole point.
	var env map[string]interface{}
	if json.Unmarshal(ct, &env) == nil {
		t.Fatalf("sealed first frame parsed as JSON — not what a default agent writes")
	}

	c, resp, err := websocket.DefaultDialer.Dial("ws://"+listen+"/ws", nil)
	if err != nil {
		st := 0
		if resp != nil {
			st = resp.StatusCode
		}
		t.Fatalf("sealed agent %q dial failed: %v (status=%d)", name, err, st)
	}
	if err := c.WriteMessage(websocket.BinaryMessage, ct); err != nil {
		c.Close()
		t.Fatalf("sealed agent %q first frame: %v", name, err)
	}
	return c
}

// TestP3612F_SealedFirstFrameIsNotNamedInAdvertisement pins the contract:
// a sealed client gets a channel (the relay admits and forwards it) but
// advertisedSnapshot() is EMPTY and the advertised_children frame the relay
// sends on the client-set change carries NO named child.
func TestP3612F_SealedFirstFrameIsNotNamedInAdvertisement(t *testing.T) {
	const (
		relayID = "p3612f-relay"
		token   = "relay-token"
		client  = "sealed-client"
	)

	up := p3122StartUpstream(t)
	listen := p2103FreePort(t)
	rl := New(Config{
		UpstreamURLs:       []string{up.url()},
		ListenAddr:         listen,
		Token:              token,
		RelayID:            relayID,
		MaxAgents:          5,
		DialTimeout:        2 * time.Second,
		AllowAnyDownstream: true,
	})
	go func() { _ = rl.Run() }()
	t.Cleanup(rl.Stop)
	p2203WaitListening(t, listen)

	c := p3612fDialSealedAgent(t, listen, token, client)
	t.Cleanup(func() { c.Close() })

	// The channel IS allocated: the relay admits the sealed client, it just
	// cannot name it.
	p2203WaitChannels(t, rl, 1)

	all := rl.channels.All()
	if len(all) != 1 {
		t.Fatalf("channels after the sealed client: got %d, want 1", len(all))
	}
	if all[0].FirstFrame == nil || len(all[0].FirstFrame) == 0 {
		t.Fatalf("sealed channel carries no FirstFrame — the premise of this cell is gone")
	}
	if name := clientNameFromFirstFrame(all[0].FirstFrame); name != "" {
		t.Fatalf("clientNameFromFirstFrame on a sealed first frame = %q, want \"\" (the relay holds no e2e key)", name)
	}

	if snap := rl.advertisedSnapshot(); len(snap) != 0 {
		t.Fatalf("advertisedSnapshot with a sealed client = %v, want len 0", snap)
	}

	// The re-advertise frame still leaves the relay (P36-11), and it carries
	// no named child for the sealed client.
	wantID := "relay/" + relayID + "/" + client
	adv := p3611WaitAdvertisement(t, up, wantID, false)
	kids, _ := adv["children"].([]interface{})
	if len(kids) != 0 {
		t.Fatalf("advertised_children frame carried %v, want no children for a sealed client", kids)
	}
	if adv["advertises"] != true {
		t.Errorf("advertised_children advertises = %v, want true", adv["advertises"])
	}
}
