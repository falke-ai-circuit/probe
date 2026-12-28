package relay

// P36-11 — a client that connects AFTER registration is announced upstream.
//
// Measured defect (P36-08 open item / P36-09 gate): the registration frame
// carried advertisedSnapshot() once, at connect time (relay.go:480). A client
// that attached later was never announced, so the server's topology read
// advertised_children: 0 for a relay that had clients — the live OVH reading
// `radxa-e54c advertises=true advertised_children=0`. The receiver's read loop
// already accepted a later advertised_children frame (relay_ws.go:1755); no
// sender existed in internal/relay.
//
// These cells read the bytes the running relay puts on the wire.

import (
	"testing"
	"time"
)

// p3611FindAdvertisement scans the recorded control frames for an
// advertised_children frame whose children contain wantID (wantPresent=true)
// or do not contain it (wantPresent=false).
func p3611FindAdvertisement(u *p3122Upstream, wantID string, wantPresent bool) map[string]interface{} {
	u.mu.Lock()
	defer u.mu.Unlock()
	for _, ctrl := range u.got {
		if ctrl["type"] != "advertised_children" {
			continue
		}
		kids, _ := ctrl["children"].([]interface{})
		present := false
		for _, k := range kids {
			m, _ := k.(map[string]interface{})
			if m != nil && m["id"] == wantID {
				present = true
			}
		}
		if present == wantPresent {
			return ctrl
		}
	}
	return nil
}

func p3611WaitAdvertisement(t *testing.T, u *p3122Upstream, wantID string, wantPresent bool) map[string]interface{} {
	t.Helper()
	deadline := time.Now().Add(6 * time.Second)
	for time.Now().Before(deadline) {
		if f := p3611FindAdvertisement(u, wantID, wantPresent); f != nil {
			return f
		}
		time.Sleep(20 * time.Millisecond)
	}
	if wantPresent {
		t.Fatalf("no advertised_children frame carrying %s reached the upstream within 6s", wantID)
	}
	t.Fatalf("no advertised_children frame WITHOUT %s reached the upstream within 6s", wantID)
	return nil
}

// TestP3611_PostRegistrationClientIsAdvertised is the producer cell: a client
// that connects after the relay registered is announced upstream, then dropped
// from the advertisement when it disconnects.
//
// RED with the re-advertise send disabled: the only advertised_children the
// upstream ever sees is the registration-time snapshot (empty), so both waits
// time out.
func TestP3611_PostRegistrationClientIsAdvertised(t *testing.T) {
	const (
		relayID = "p3611-relay"
		client  = "late-client"
	)

	up := p3122StartUpstream(t)
	listen := p2103FreePort(t)
	rl := New(Config{
		UpstreamURLs:       []string{up.url()},
		ListenAddr:         listen,
		Token:              "relay-token",
		RelayID:            relayID,
		MaxAgents:          5,
		DialTimeout:        2 * time.Second,
		AllowAnyDownstream: true,
	})
	go func() { _ = rl.Run() }()
	t.Cleanup(rl.Stop)
	p2203WaitListening(t, listen)

	// The defect shape: at registration the relay has NO client yet.
	if n := rl.channels.Count(); n != 0 {
		t.Fatalf("channels before the client dials: got %d, want 0", n)
	}

	c := p2203DialAgent(t, listen, client)
	p2203WaitChannels(t, rl, 1)

	wantID := "relay/" + relayID + "/" + client
	adv := p3611WaitAdvertisement(t, up, wantID, true)

	if adv["server_id"] != relayID {
		t.Errorf("advertised_children server_id = %v, want %q", adv["server_id"], relayID)
	}
	if host, _ := adv["host_id"].(string); host == "" {
		t.Errorf("advertised_children carried no host_id: %v", adv)
	}
	if adv["advertises"] != true {
		t.Errorf("advertised_children advertises = %v, want true", adv["advertises"])
	}

	// Disconnect: the advertisement must drop the client again.
	c.Close()
	p3611WaitAdvertisement(t, up, wantID, false)
}

// TestP3611_RegistrationSnapshotStillEmptyWhenNoClient: the registration-time
// path is unchanged — a relay with no client still registers advertising zero,
// and that registration must NOT be turned into a non-empty claim.
func TestP3611_RegistrationSnapshotStillEmptyWhenNoClient(t *testing.T) {
	r := p3006RelayWithClients(t, "p3611-quiet")
	snap := r.advertisedSnapshot()
	if snap == nil || len(snap) != 0 {
		t.Fatalf("advertisedSnapshot = %v, want an empty non-nil set", snap)
	}
}
