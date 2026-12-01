package server

// P31-21 (F5) — the uplink credential leaves the relay_register BODY.
//
// The defect, confirmed at bb53217: the relay put its uplink credential in the
// registration body, in plaintext over ws://, once per connection, at two
// sites (internal/relay/relay.go adoptUpstream and
// internal/server/forward_uplink.go connect). The Bearer header on the same
// socket already carries that value and is what actually authenticates it, so
// the body copy was redundant AND exposed: anything reading the socket, or any
// log capturing the frame, kept a live credential.
//
// These cells are the acceptance, in the brief's order:
//
//  1. TestP3121_RegistrationCarriesNoBodyToken — the frame a real relay
//     produces has no token in its body (asserted on the marshalled BYTES, not
//     on intent), while the credential is still on the header. RED at bb53217.
//  2. TestP3121_ForwarderRegistrationCarriesNoBodyToken — the same property
//     for the server-side forwarder, the other producer.
//  3. TestP3121_OldShapedRegistrationWithBodyTokenAccepted — backward compat:
//     an old-shaped registration that still carries a body token registers
//     normally, and the body value is IGNORED (the header's fingerprint binds,
//     not the body's). This is the cell that stops the upgrade breaking the
//     fleet.
//  4. TestP3121_BearerHeaderAloneAuthenticates — the removal did not remove
//     authentication: no body token + a valid header registers (including a
//     per-node credential, not just the shared token); no body token + a bad
//     or absent header is refused and leaves no session.
//
// Every cell drives the production code on loopback: relay.New/Run for the
// producers, the real /ws upgrade + handleRelayConnection for the receiver.
// No host claim is made or implied.

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/gorilla/websocket"

	"github.com/falke-ai-circuit/probe/internal/relay"
)

var p3121Upgrader = &websocket.Upgrader{
	ReadBufferSize:  65536,
	WriteBufferSize: 65536,
	CheckOrigin:     func(*http.Request) bool { return true },
}

// p3121Capture is one fake upstream that records the exact bytes of every
// registration frame plus the Authorization header of the socket that carried
// it, and answers peer_hello so the producer's registration completes.
type p3121Capture struct {
	mu     sync.Mutex
	frames [][]byte
	auth   []string
	srv    *httptest.Server
}

// p3121StartCapture starts the recording upstream.
func p3121StartCapture(t *testing.T) *p3121Capture {
	t.Helper()
	c := &p3121Capture{}
	mux := http.NewServeMux()
	mux.HandleFunc("/ws", func(w http.ResponseWriter, r *http.Request) {
		conn, err := p3121Upgrader.Upgrade(w, r, nil)
		if err != nil {
			return
		}
		defer conn.Close()
		_, data, err := conn.ReadMessage()
		if err != nil {
			return
		}
		c.mu.Lock()
		c.frames = append(c.frames, append([]byte(nil), data...))
		c.auth = append(c.auth, r.Header.Get("Authorization"))
		c.mu.Unlock()
		// peer_hello: the registration answer both producers wait for.
		answ, _ := json.Marshal(relay.ControlMessage{
			Type: "peer_hello",
			Peer: &relay.PeerHello{ID: "srv-p3121", Name: "capture upstream", Version: "test"},
		})
		_ = conn.WriteMessage(websocket.BinaryMessage, relay.MakeFrame(data[0], 0, answ))
		// Hold the socket so the producer does not treat the close as a loss
		// and re-register while the capture is being read.
		time.Sleep(2 * time.Second)
	})
	c.srv = httptest.NewServer(mux)
	t.Cleanup(c.srv.Close)
	return c
}

// wsURL is the ws:// form of the capture's URL.
func (c *p3121Capture) wsURL() string {
	return "ws" + strings.TrimPrefix(c.srv.URL, "http") + "/ws"
}

// first waits for one captured registration and returns its raw frame and the
// Authorization header of the socket that sent it.
func (c *p3121Capture) first(t *testing.T, what string) (frame []byte, auth string) {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		c.mu.Lock()
		if len(c.frames) > 0 {
			frame, auth = c.frames[0], c.auth[0]
			c.mu.Unlock()
			return frame, auth
		}
		c.mu.Unlock()
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatalf("timed out waiting for %s's registration frame", what)
	return nil, ""
}

// p3121Body splits a framed control message into magic, channel and payload.
func p3121Body(t *testing.T, frame []byte) (byte, uint32, []byte) {
	t.Helper()
	if len(frame) < 5 {
		t.Fatalf("registration frame is %d bytes, want at least the 5-byte header", len(frame))
	}
	magic := frame[0]
	chanID := uint32(frame[1])<<24 | uint32(frame[2])<<16 | uint32(frame[3])<<8 | uint32(frame[4])
	return magic, chanID, frame[5:]
}

// p3121AssertNoToken is the shared assertion for both producers: the frame
// carries no credential VALUE and no token KEY, while the credential is still
// on the header of the same socket.
func p3121AssertNoToken(t *testing.T, producer string, frame []byte, auth, secret string) {
	t.Helper()
	magic, chanID, payload := p3121Body(t, frame)
	if chanID != 0 {
		t.Fatalf("%s: registration frame is on channel %d, want control channel 0", producer, chanID)
	}
	_ = magic

	// BYTES, not intent: the secret must not appear anywhere in the frame.
	if strings.Contains(string(frame), secret) {
		t.Fatalf("%s: registration frame CARRIES THE CREDENTIAL IN PLAIN BYTES (secret %q found in payload %q)",
			producer, secret, string(payload))
	}
	var wire map[string]json.RawMessage
	if err := json.Unmarshal(payload, &wire); err != nil {
		t.Fatalf("%s: registration payload is not JSON: %v (%s)", producer, err, string(payload))
	}
	if raw, ok := wire["token"]; ok {
		t.Fatalf("%s: registration body still has a \"token\" key = %s (want the key ABSENT)", producer, string(raw))
	}
	if typ := string(wire["type"]); typ != `"relay_register"` {
		t.Fatalf("%s: frame type = %s, want \"relay_register\"", producer, typ)
	}

	// The credential still travels where it authenticates.
	if auth != "Bearer "+secret {
		t.Fatalf("%s: Authorization header = %q, want the Bearer credential to still be presented (%q is what the upstream admits on)",
			producer, auth, "Bearer "+secret)
	}
}

// TestP3121_RegistrationCarriesNoBodyToken is acceptance 1 for the relay
// producer. RED at bb53217: the body carried `"token":"<secret>"`.
func TestP3121_RegistrationCarriesNoBodyToken(t *testing.T) {
	const secret = "p3121-uplink-credential-9f2c"
	cap := p3121StartCapture(t)

	rl := relay.New(relay.Config{
		UpstreamURLs:       []string{cap.wsURL()},
		ListenAddr:         p2108FreeAddr(t),
		Token:              secret,
		RelayID:            "p3121-relay",
		DialTimeout:        2 * time.Second,
		AllowAnyDownstream: true,
	})
	go func() { _ = rl.Run() }()
	t.Cleanup(rl.Stop)

	frame, auth := cap.first(t, "relay")
	p3121AssertNoToken(t, "relay adoptUpstream", frame, auth, secret)
}

// TestP3121_ForwarderRegistrationCarriesNoBodyToken is acceptance 1 for the
// second producer: the server's own uplink forwarder.
func TestP3121_ForwarderRegistrationCarriesNoBodyToken(t *testing.T) {
	const secret = "p3121-forwarder-credential-4a71"
	cap := p3121StartCapture(t)

	f := NewUplinkForwarder(cap.wsURL(), secret, "p3121-fwd-link")
	f.SetHostID("p3121-host")
	if err := f.connect(Chain{}); err != nil {
		t.Fatalf("forwarder connect: %v", err)
	}
	t.Cleanup(f.Close)

	frame, auth := cap.first(t, "forwarder")
	p3121AssertNoToken(t, "forwarder connect", frame, auth, secret)
}

// p3121DialRegister opens a real /ws socket with the given Authorization
// header (empty = none), sends the given registration body, and returns the
// socket plus the control answer. A nil conn means the upgrade was refused and
// status carries the HTTP code.
func p3121DialRegister(t *testing.T, ts *httptest.Server, auth string, body string) (*websocket.Conn, map[string]interface{}, int) {
	t.Helper()
	wsURL := "ws" + strings.TrimPrefix(ts.URL, "http") + "/ws"
	header := http.Header{}
	if auth != "" {
		header.Set("Authorization", auth)
	}
	conn, resp, err := websocket.DefaultDialer.Dial(wsURL, header)
	if err != nil {
		code := 0
		if resp != nil {
			code = resp.StatusCode
		}
		return nil, nil, code
	}
	conn.SetReadDeadline(time.Now().Add(3 * time.Second))
	if err := conn.WriteMessage(websocket.BinaryMessage, makeRelayFrame(0x42, 0, []byte(body))); err != nil {
		conn.Close()
		t.Fatalf("send registration: %v", err)
	}
	_, data, err := conn.ReadMessage()
	conn.SetReadDeadline(time.Time{})
	if err != nil {
		conn.Close()
		t.Fatalf("no answer to registration: %v", err)
	}
	_, chanID, payload, perr := parseRelayFrame(data)
	if perr != nil || chanID != 0 {
		conn.Close()
		t.Fatalf("registration answer is not a control frame on channel 0")
	}
	var ctrl map[string]interface{}
	if err := json.Unmarshal(payload, &ctrl); err != nil {
		conn.Close()
		t.Fatalf("registration answer is not JSON: %s", payload)
	}
	return conn, ctrl, 0
}

// p3121Session returns the server's live session for a relay id, or nil.
func p3121Session(srv *Server, relayID string) *relaySession {
	srv.relayMu.RLock()
	defer srv.relayMu.RUnlock()
	return srv.relays[relayID]
}

// p3121BoundFP returns the fingerprint the server bound to a relay id, and
// whether an identity record exists at all.
func p3121BoundFP(srv *Server, relayID string) (string, bool) {
	srv.relayIdentityMu.Lock()
	defer srv.relayIdentityMu.Unlock()
	rec := srv.relayIdentities[relayID]
	if rec == nil {
		return "", false
	}
	return rec.TokenFP, true
}

// TestP3121_OldShapedRegistrationWithBodyTokenAccepted is acceptance 2 — the
// mixed-version cell. An OLD relay still sends its credential in the body; the
// new server must register it, not fail it. And because the body is now
// IGNORED, the identity binds to the credential the socket was admitted with
// (the header), which is asserted by making the two values differ: a server
// that still read the body would bind the body's fingerprint.
func TestP3121_OldShapedRegistrationWithBodyTokenAccepted(t *testing.T) {
	srv, ts, cleanup := p2104Server(t)
	defer cleanup()

	const (
		relayID = "p3121-old-relay"
		header  = "test-token"                  // what admits the socket
		bodyTok = "stale-body-value-not-header"  // what an old peer puts in the body
	)
	body := fmt.Sprintf(`{"type":"relay_register","relay_id":%q,"token":%q,"fingerprint":"fp-old"}`, relayID, bodyTok)

	conn, ctrl, status := p3121DialRegister(t, ts, "Bearer "+header, body)
	if conn == nil {
		t.Fatalf("old-shaped registration was REFUSED at upgrade: HTTP %d (want acceptance — this breaks every old relay on upgrade)", status)
	}
	defer conn.Close()

	if ctrl["type"] != "peer_hello" {
		t.Fatalf("old-shaped registration answer = %v (%v), want peer_hello", ctrl["type"], ctrl)
	}
	if p3121Session(srv, relayID) == nil {
		t.Fatalf("old-shaped registration produced NO session for %s — the server accepted the frame but never registered the relay", relayID)
	}

	gotFP, ok := p3121BoundFP(srv, relayID)
	if !ok {
		t.Fatalf("no identity bound for %s", relayID)
	}
	if want := tokenFingerprint(header); gotFP != want {
		t.Fatalf("bound token_fp = %q, want %q (the HEADER credential) — a fp of %q would mean the body token is still being read",
			gotFP, want, tokenFingerprint(bodyTok))
	}
	if gotFP == tokenFingerprint(bodyTok) {
		t.Fatalf("bound token_fp %q is the BODY value — the removed field is still load-bearing", gotFP)
	}
}

// TestP3121_BearerHeaderAloneAuthenticates is acceptance 3 — the cell that
// proves the removal did not remove authentication.
func TestP3121_BearerHeaderAloneAuthenticates(t *testing.T) {
	t.Run("shared credential, no body token", func(t *testing.T) {
		srv, ts, cleanup := p2104Server(t)
		defer cleanup()

		const relayID = "p3121-header-only"
		body := fmt.Sprintf(`{"type":"relay_register","relay_id":%q,"fingerprint":"fp-h"}`, relayID)
		conn, ctrl, status := p3121DialRegister(t, ts, "Bearer test-token", body)
		if conn == nil {
			t.Fatalf("registration with a valid header and NO body token was refused: HTTP %d", status)
		}
		defer conn.Close()
		if ctrl["type"] != "peer_hello" {
			t.Fatalf("answer = %v (%v), want peer_hello", ctrl["type"], ctrl)
		}
		if p3121Session(srv, relayID) == nil {
			t.Fatalf("no session after a header-only registration")
		}
		if fp, ok := p3121BoundFP(srv, relayID); !ok || fp != tokenFingerprint("test-token") {
			t.Fatalf("bound fp = %q (record %v), want the header's fingerprint %q", fp, ok, tokenFingerprint("test-token"))
		}
	})

	t.Run("per-node credential, no body token", func(t *testing.T) {
		srv, ts, cleanup := p2104Server(t)
		defer cleanup()

		const (
			relayID = "p3121-pernode"
			cred    = "p3121-per-node-credential-7b3d"
		)
		// A rotated per-node credential in force: exactly the state
		// rotateRelayCredential leaves behind (relaySecrets holds it, so the
		// /ws gate accepts it through isValidRelayCredential). The point of the
		// cell is that authentication rides the header alone — the body is
		// empty of any credential and the registration still binds verified.
		srv.relayIdentityMu.Lock()
		srv.relaySecrets[relayID] = []string{cred}
		srv.relayIdentityMu.Unlock()

		body := fmt.Sprintf(`{"type":"relay_register","relay_id":%q}`, relayID)
		conn, ctrl, status := p3121DialRegister(t, ts, "Bearer "+cred, body)
		if conn == nil {
			t.Fatalf("per-node credential with NO body token was refused: HTTP %d", status)
		}
		defer conn.Close()
		if ctrl["type"] != "peer_hello" {
			t.Fatalf("answer = %v (%v), want peer_hello", ctrl["type"], ctrl)
		}
		if p3121Session(srv, relayID) == nil {
			t.Fatalf("no session after a header-only per-node registration")
		}
		if fp, ok := p3121BoundFP(srv, relayID); !ok || fp != tokenFingerprint(cred) {
			t.Fatalf("bound fp = %q (record %v), want %q — a credential that never appeared in the body must still bind",
				fp, ok, tokenFingerprint(cred))
		}
	})

	t.Run("no body token, bad header refused", func(t *testing.T) {
		srv, ts, cleanup := p2104Server(t)
		defer cleanup()

		const relayID = "p3121-bad-header"
		body := fmt.Sprintf(`{"type":"relay_register","relay_id":%q}`, relayID)
		conn, _, status := p3121DialRegister(t, ts, "Bearer wrong-credential", body)
		if conn != nil {
			conn.Close()
			t.Fatalf("registration with a BAD header was admitted — the removal took authentication with it")
		}
		if status != http.StatusUnauthorized {
			t.Fatalf("bad-header refusal status = %d, want 401", status)
		}
		if p3121Session(srv, relayID) != nil {
			t.Fatalf("bad-header registration left a session for %s", relayID)
		}
	})

	t.Run("no body token, absent header refused", func(t *testing.T) {
		srv, ts, cleanup := p2104Server(t)
		defer cleanup()

		const relayID = "p3121-no-header"
		body := fmt.Sprintf(`{"type":"relay_register","relay_id":%q}`, relayID)
		conn, _, status := p3121DialRegister(t, ts, "", body)
		if conn != nil {
			conn.Close()
			t.Fatalf("registration with NO header was admitted — anonymous relays would be a new hole")
		}
		if status != http.StatusUnauthorized {
			t.Fatalf("absent-header refusal status = %d, want 401", status)
		}
		if p3121Session(srv, relayID) != nil {
			t.Fatalf("headerless registration left a session for %s", relayID)
		}
	})
}
