package server

// P31-51 ROW 1 — THE RELAY CANNOT RECOVER THE PLAINTEXT OF A PAYLOAD IT FORWARDS.
//
// THIS CELL IS RED ON PURPOSE. It asserts the SECURE property, and at this
// head the secure property is false, so a green run would mean the wrong thing
// was tested. The failure text names the breach: the recovered plaintext.
//
// WHAT THE P31-28 AUDIT GATE MEASURED (P31-28_AUDIT_GATE.md §2, verdict BREAK):
// a blind TCP tee in the relay→server path recorded the sealed `agent_info`
// frame, and the RELAY'S OWN CREDENTIAL opened it — "relay decrypted 291
// bytes". The tee derived nothing; the credential was cfg.Token, the string the
// relay dials upstream with and must hold to register at all.
//
// THE STRUCTURAL GAP, restated as code you can point at:
//
//	internal/crypto/e2e.go:35  key := sha256.Sum256([]byte(token))
//	internal/crypto/e2e.go:53  gcm.Seal(nil, nonce, plaintext, nil)   // nil AAD
//
// One key for the whole fleet, derived from a credential every hop holds, and
// no AAD binding the ciphertext to a channel, a direction or a hop. "The relay
// sees only encrypted bytes" (e2e.go:12-16) is therefore false for the relay
// position this cell drives.
//
// WHAT THIS CELL NEEDS TO PASS — the change that makes the secure property
// true, so a future unit knows when to expect the red to clear:
//
//	per-hop, per-session payload sealing with the transiting hop EXCLUDED —
//	key agreement between the AGENT and the DESTINATION (the L2 path already in
//	internal/session: DeriveKeys / HelloAAD / SeqLedger), with the relay
//	carrying opaque bytes and holding no key that opens them. Named as a unit:
//	P31-12A per-session payload sealing on the L2 path, plus retiring the
//	sha256(token) construction for traffic that transits a relay.
//
// MECHANISM, NOT CONCLUSION: the rig below is a real server (E2E active), the
// real relay (relay.New/Run), a real agent (agent.New, E2E on) and a tee that
// records the RELAY→SERVER bytes — the exact frame the relay forwards. The
// decrypt is then done with the real constructor, crypto.NewE2E(credential),
// under the credential the live relay holds (relay.Relay.Token). Nothing here
// reimplements the cipher.
//
// P31-52 — CAPTURE AND PROOF ARE SEPARATE. The frame is captured on WIRE SHAPE
// alone (a non-control channel carrying an opaque payload: parseRelayFrame
// needs no key), and the property is then asserted from BOTH SIDES:
//
//	(a) the credential the RELAY holds fails to open the captured frame;
//	(b) the DESTINATION-side key holder succeeds in opening it.
//
// This cell is red today because (a) holds the same key as (b) and opens the
// bytes; it goes green the day hop exclusion lands, with no edit to the
// assertion in between. The previous capture opened each candidate with the
// fleet key and returned only on success, so the day the property became TRUE
// the loop found nothing and reported a broken harness instead of a pass.

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/falke-ai-circuit/probe/internal/agent"
	"github.com/falke-ai-circuit/probe/internal/crypto"
	"github.com/falke-ai-circuit/probe/internal/relay"
	"github.com/falke-ai-circuit/probe/internal/session"
)

const (
	// p3151Token is the ONE credential in this rig: the server admits on it,
	// the relay registers with it, the agent seals with it. That identity is
	// the finding — a hop that must hold the token has the key.
	p3151Token = "test-token"
	// p3151RelayID names the link the victim agent arrives on.
	p3151RelayID = "p3151-r1"
	// p3151AgentName is the bare name the sealed agent_info carries; its
	// presence in a decrypted payload is what "recovered the plaintext" means.
	p3151AgentName = "p3151-victim"
	// p3151Minter is the minter_id the agent's sec_hello names. The transcript
	// is built from it, so it is configuration and never a default; the value
	// is arbitrary and only has to be stable across both ends' T.
	p3151Minter = "srv-p3151"
)

// p3151Tee is a recording TCP relay: it forwards bytes both ways and keeps a
// copy of the downstream→upstream leg, which is the RELAY→SERVER direction.
// It derives nothing and inspects nothing; it is the audit gate's blind tee,
// in Go so the cell lives in-repo instead of in /tmp.
type p3151Tee struct {
	ln  net.Listener
	mu  sync.Mutex
	up  bytes.Buffer
	hit int
}

// p3151StartTee listens on a loopback port and pipes each accepted connection
// to upstreamAddr, recording the downstream→upstream direction.
func p3151StartTee(t *testing.T, upstreamAddr string) *p3151Tee {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("FIXTURE: tee listen: %v", err)
	}
	tee := &p3151Tee{ln: ln}
	t.Cleanup(func() { _ = ln.Close() })
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			go tee.pipe(c, upstreamAddr)
		}
	}()
	return tee
}

func (te *p3151Tee) pipe(down net.Conn, upstreamAddr string) {
	up, err := net.Dial("tcp", upstreamAddr)
	if err != nil {
		_ = down.Close()
		return
	}
	te.mu.Lock()
	te.hit++
	te.mu.Unlock()
	go func() {
		defer func() { _ = up.Close() }()
		_, _ = io.Copy(up, io.TeeReader(down, teeWriter{te}))
	}()
	go func() {
		defer func() { _ = down.Close() }()
		_, _ = io.Copy(down, up)
	}()
}

type teeWriter struct{ te *p3151Tee }

func (w teeWriter) Write(p []byte) (int, error) {
	w.te.mu.Lock()
	defer w.te.mu.Unlock()
	return w.te.up.Write(p)
}

// upstream returns a snapshot of the recorded relay→server byte stream.
func (te *p3151Tee) upstream() []byte {
	te.mu.Lock()
	defer te.mu.Unlock()
	return append([]byte(nil), te.up.Bytes()...)
}

// p3151WSFrames splits a recorded client→server WebSocket byte stream into the
// payloads of its BINARY frames. The stream starts with the HTTP upgrade
// request; everything after the blank line is masked WS framing (a client
// always masks), so the mask is undone here before the payload is returned.
func p3151WSFrames(stream []byte) [][]byte {
	if i := bytes.Index(stream, []byte("\r\n\r\n")); i >= 0 {
		stream = stream[i+4:]
	}
	var out [][]byte
	for i := 0; i+2 <= len(stream); {
		b0, b1 := stream[i], stream[i+1]
		op := b0 & 0x0F
		ln := uint64(b1 & 0x7F)
		off := i + 2
		masked := b1&0x80 != 0
		switch ln {
		case 126:
			if off+2 > len(stream) {
				return out
			}
			ln = uint64(stream[off])<<8 | uint64(stream[off+1])
			off += 2
		case 127:
			if off+8 > len(stream) {
				return out
			}
			ln = 0
			for k := 0; k < 8; k++ {
				ln = ln<<8 | uint64(stream[off+k])
			}
			off += 8
		}
		var key []byte
		if masked {
			if off+4 > len(stream) {
				return out
			}
			key = stream[off : off+4]
			off += 4
		}
		if uint64(off)+ln > uint64(len(stream)) {
			return out
		}
		body := append([]byte(nil), stream[off:off+int(ln)]...)
		if masked {
			for k := range body {
				body[k] ^= key[k%4]
			}
		}
		if op == 0x2 {
			out = append(out, body)
		}
		i = off + int(ln)
	}
	return out
}

// p3151Rig is the live loopback chain the audit gate drove, in-process:
//
//	agent (E2E on) → relay (production relay.New/Run) → tee (records) → server (E2E active)
type p3151Rig struct {
	srv       *Server
	ts        *httptest.Server
	tee       *p3151Tee
	relayAddr string
	// rl is the RUNNING relay. Its Token() is the credential the transiting
	// hop holds in force — the only thing side (a) of row 1 may build a key
	// from, so the cell measures the hop's real key rather than a constant.
	rl *relay.Relay
	// a is the agent the chain carries. Row 1's fixture asserts on its own
	// label, so the rig exposes it: an agent that never negotiated would make
	// the cell measure the v0 floor no matter what the server does.
	a *agent.Agent
	// composed is the id this server ADMITTED the victim under on the relayed
	// channel: relay/<link>/<name>. It is the key the L3 record must live
	// under, so every row-1 assertion reads the record through it.
	composed string
}

// p3151Posture selects what the agent on the chain DOES, and therefore which
// question the chain can answer.
type p3151Posture int

const (
	// p3151Negotiate — the agent offers a sealed session (AgentSec dual, a
	// minter, the server's K1 pinned, its own K2 pinned server-side). This is
	// what row 1 needs: an L3 record on the relayed channel, and a payload
	// frame sealed under keys the transiting hop never derived. E2E is OFF
	// here: row 1's claim is about hop exclusion, and the fleet posture is
	// orthogonal to it. The E2E-ACTIVE negotiation is p3151NegotiateE2E
	// (P31-67), which used to be impossible because the client could not open
	// its fleet-sealed challenge.
	p3151Negotiate p3151Posture = iota

	// p3151NegotiateE2E — the same negotiating agent on an E2E-ACTIVE server
	// and an E2E-enabled client. Both sides now open what the other writes:
	// the relayed transport fleet-seals every handshake frame (P31-64), and
	// the client's handshake reader accepts the fleet key INSIDE the handshake
	// window only (P31-67). This is the configuration P31-66 §6 measured as
	// unable to complete at aaff70d.
	p3151NegotiateE2E

	// p3151V0Floor — the pre-P31-10 client: no offer, no AgentSec, E2E on.
	// The registration crosses the hop fleet-sealed and the hop's operator
	// token opens it. Requirement D keeps this covered by name instead of by
	// leaving row 1's rig unable to negotiate.
	p3151V0Floor
)

func p3151StartRig(t *testing.T) *p3151Rig {
	t.Helper()
	return p3151StartRigWithPosture(t, p3151Token, p3151Negotiate)
}

// p3151StartV0FloorRig drives the chain with a client that never offers a
// handshake, so the fleet-key floor has its own named coverage.
func p3151StartV0FloorRig(t *testing.T) *p3151Rig {
	t.Helper()
	return p3151StartRigWithPosture(t, p3151Token, p3151V0Floor)
}

// p3151StartRigWithPosture builds the chain. The transiting hop authenticates
// upstream with hopCred, while the agent and the server seal and open with
// p3151Token. With hopCred == p3151Token this is the SHIPPED posture — one
// credential everywhere — and that identity is the finding. With a distinct
// hopCred it is the posture the secure property describes: a hop that can
// prove WHO it is without holding a key that opens the frames it carries.
//
// The agent's wiring is copied from the cells that already negotiate
// (p3164_relayed_handshake_transport_test.go's cell 1, p3162_sealed_
// registration_test.go): same AgentSec dual + minter + K1 pin, same K2 pin
// recorded server-side, same wait for the registration and the sealed state.
// There is no second way to build a sealed agent here.
func p3151StartRigWithPosture(t *testing.T, hopCred string, posture p3151Posture) *p3151Rig {
	t.Helper()
	srv := NewServer("", p3151Token, t.TempDir()+"/registry.json")
	srv.mux = http.NewServeMux()
	srv.mux.HandleFunc("/ws", srv.handleWebSocket)
	if posture != p3151V0Floor {
		if err := srv.SetAgentSec(AgentSecDual); err != nil {
			t.Fatalf("SetAgentSec(dual): %v", err)
		}
	}
	if posture != p3151Negotiate {
		// V0 floor: E2E only. NegotiateE2E: E2E AND the sealed handshake.
		srv.SetE2E(p3151Token, true)
	}
	if hopCred != p3151Token {
		// The hop presents a credential of its own, so the server must admit
		// it — the same path a rotated per-node credential takes.
		srv.SetExtraTokens([]string{hopCred})
	}
	ts := httptest.NewServer(srv.mux)
	t.Cleanup(func() {
		ts.Close()
		srv.registry.Stop()
		// Async registry writes land as atomic renames; let them finish
		// before TempDir removal (same drain p2312 uses).
		time.Sleep(250 * time.Millisecond)
	})

	// The tee sits between the relay's uplink and the server, so what it
	// records is exactly what the relay puts on the wire.
	tee := p3151StartTee(t, strings.TrimPrefix(ts.URL, "http://"))

	relayAddr := p2108FreeAddr(t)
	r := relay.New(relay.Config{
		UpstreamURL:        "ws://" + tee.ln.Addr().String() + "/ws",
		ListenAddr:         relayAddr,
		Token:              hopCred,
		RelayID:            p3151RelayID,
		AllowAnyDownstream: true,
	})
	go func() { _ = r.Run() }()
	t.Cleanup(r.Stop)
	p2108WaitFor(t, 5*time.Second, "relay listening on "+relayAddr, func() bool {
		resp, err := http.Get("http://" + relayAddr + "/health")
		if err != nil {
			return false
		}
		_ = resp.Body.Close()
		return resp.StatusCode == http.StatusOK
	})

	cfg := agent.Config{
		URL:        "ws://" + relayAddr + "/ws",
		Mode:       "outbound",
		Token:      p3151Token,
		Name:       p3151AgentName,
		StateDir:   t.TempDir(),
		E2EEnabled: posture != p3151Negotiate,
		BackoffMin: 50 * time.Millisecond,
		BackoffMax: 200 * time.Millisecond,
	}
	if posture != p3151V0Floor {
		// The server's K1 is what the agent pins; loading it here is the same
		// call the handshake makes, so the test pins the key the server signs
		// with.
		pin, err := session.LoadOrCreateIdentity(filepath.Dir(srv.serversPath()), srv.peerIdentitySnapshot().ID)
		if err != nil {
			t.Fatalf("server K1: %v", err)
		}
		cfg.AgentSec = agent.AgentSecDual
		cfg.AgentSecServerPin = hex.EncodeToString(pin.Pub)
		cfg.AgentSecMinter = p3151Minter
	}
	a := agent.New(cfg)
	if posture != p3151V0Floor {
		k2, err := a.K2Identity()
		if err != nil {
			t.Fatalf("agent K2: %v", err)
		}
		if err := srv.SetAgentSecPin(p3151AgentName, k2.Pub); err != nil {
			t.Fatalf("pin agent K2: %v", err)
		}
	}
	go func() { _ = a.Run() }()
	t.Cleanup(a.Stop)

	composed := "relay/" + p3151RelayID + "/" + p3151AgentName
	p2108WaitFor(t, 20*time.Second, "the registration of "+composed+" through the hop", func() bool {
		return p2104RegistryHas(srv, composed)
	})

	rig := &p3151Rig{srv: srv, ts: ts, tee: tee, relayAddr: relayAddr, rl: r, a: a, composed: composed}
	if posture != p3151V0Floor {
		p3151AssertNegotiated(t, rig)
	}
	return rig
}

// p3151AssertNegotiated is acceptance item A: the rig must be measured to have
// NEGOTIATED before any row-1 assertion runs against it.
//
// Without this the cell goes quiet in the one failure mode that matters most:
// an edit that drops the agent's AgentSec (or its pin, or its minter), or that
// makes the server refuse the offer, leaves a chain that still registers
// through the hop — on the v0 floor — and row 1 measures the floor again while
// reading green. Every arm of the assertion is a fact only a completed L3
// handshake produces:
//
//	the L3 record exists under the composed id the server admitted;
//	that record's AAD names the BARE name the agent sealed with;
//	the server labels the admitted id v1, not v0;
//	the agent itself says "sealed".
func p3151AssertNegotiated(t *testing.T, rig *p3151Rig) {
	t.Helper()
	p2108WaitFor(t, 10*time.Second, "the admitted id recorded as sealed", func() bool {
		return rig.srv.AgentSecState(rig.composed) == AgentSecStateSealed
	})
	rec := rig.srv.l3Session(rig.composed)
	if rec == nil {
		t.Fatalf("FIXTURE: no L3 record for %q after the relayed registration — the rig did not negotiate, "+
			"so row 1 would be measuring the v0 floor again (sec_state=%q, payload_seal=%q)",
			rig.composed, rig.srv.AgentSecState(rig.composed), rig.srv.AgentPayloadSeal(rig.composed))
	}
	if rec.aadID != p3151AgentName {
		t.Fatalf("FIXTURE: L3 record aadID = %q, want the bare name %q — the agent seals against cfg.Name", rec.aadID, p3151AgentName)
	}
	if got := rig.srv.AgentPayloadSeal(rig.composed); got != PayloadSealV1 {
		t.Fatalf("FIXTURE: payload seal for %s = %q, want %q — the record exists but the live channel does not read as v1",
			rig.composed, got, PayloadSealV1)
	}
	if got := rig.a.SecState(); got != "sealed" {
		t.Fatalf("FIXTURE: agent SecState = %q, want \"sealed\" — the two ends disagree about the session they negotiated", got)
	}
	t.Logf("rig negotiated: L3 record under %q (aad=%q, chan %d, kdf %s); agent sec_state=%q; payload_seal=%q",
		rig.composed, rec.aadID, rec.channelID, rec.kdfName, rig.a.SecState(), rig.srv.AgentPayloadSeal(rig.composed))
}

// p3151CapturedSealedForm captures the relay→server frame on WIRE SHAPE and
// hands back the bytes; it does NOT use the fleet key to decide what to keep.
//
// Shape, and nothing else, is the capture predicate: the frame parses as relay
// framing (parseRelayFrame needs no key), it is on a non-control channel, its
// payload is non-empty, and it is OPAQUE — it does not parse as a cleartext
// envelope. That set is what "a sealed frame the relay forwarded" means on the
// wire, and it is the same set before and after hop exclusion lands. The fleet
// key is then used only to ask whether ONE candidate is the victim's agent_info
// — a premise, not the capture, so a capture cannot be manufactured by a key
// that opens everything.
//
// The destination side is the opener for that premise: the server's own
// decrypt, the same one the arrival path uses. Under hop exclusion that is the
// endpoint key and it keeps working; the transiting hop's key is the one that
// stops. If this Fatalfs, the harness is broken — never the security fact.
func p3151CapturedSealedForm(t *testing.T, rig *p3151Rig) (raw, payload, plain []byte, chanID uint32) {
	t.Helper()
	var lastN, shaped, opened int
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		frames := p3151WSFrames(rig.tee.upstream())
		lastN = len(frames)
		shaped, opened = 0, 0
		for _, f := range frames {
			if len(f) < 6 {
				continue
			}
			_, ch, p, perr := parseRelayFrame(f)
			if perr != nil || ch == 0 || len(p) == 0 {
				continue
			}
			// SHAPE ONLY: a sealed payload is not a cleartext envelope.
			if readRelayedFrame(p).Cleartext {
				continue
			}
			shaped++
			out, derr := p3151DestinationOpens(rig, p)
			if derr != nil {
				continue
			}
			opened++
			if bytes.Contains(out, []byte("agent_info")) && bytes.Contains(out, []byte(p3151AgentName)) {
				raw, payload, plain := append([]byte(nil), f...), append([]byte(nil), p...), out
				// PREMISE CHECKS — folding the "is this a real measurement"
				// question into the capture, so neither cell can report a
				// breach from a frame that never crossed the hop. Every one
				// of these is a Fatalf: a broken fixture is not the finding.
				if ch == 0 {
					t.Fatalf("FIXTURE: captured payload arrived on the control channel — not a carried agent frame")
				}
				if !bytes.Contains(plain, []byte(`"agent_info"`)) {
					t.Fatalf("FIXTURE: the opened payload is not the agent_info envelope the cell claims to attack:\n%s", string(plain))
				}
				if !p2104RegistryHas(rig.srv, "relay/"+p3151RelayID+"/"+p3151AgentName) {
					t.Fatalf("FIXTURE: the agent never registered through the hop, so the captured bytes are not an admitted agent's")
				}
				// The channel is framing, not ciphertext: the link id must not
				// appear inside the sealed region. Row 2 rests on this.
				if bytes.Contains(payload, []byte(p3151RelayID)) {
					t.Fatalf("FIXTURE: the sealed payload carries its link id in cleartext — the row's premise about the wire is wrong")
				}
				t.Logf("premise holds: %d sealed bytes, no link/channel binding inside them (channel %d is framing only)", len(payload), ch)
				return raw, payload, plain, ch
			}
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatalf("FIXTURE: no sealed agent_info frame was captured on the relay→server leg "+
		"(%d binary frames recorded, %d opaque non-control candidates, %d of them opened by the destination key, %d bytes)",
		lastN, shaped, opened, len(rig.tee.upstream()))
	return nil, nil, nil, 0
}

// p3151DestinationOpens opens a forwarded payload with the DESTINATION-side key
// holder — the side that is ENTITLED to the plaintext — and it does so WITHOUT
// consuming anything.
//
// Two key holders exist, and which one applies is a fact about the frame, not a
// choice: when the victim negotiated, the record's k_c2s opens it (P31-56); on
// the v0 floor no record exists and the shared token does (P23-14). The capture
// therefore asks the dispatch's own question without the dispatch's side
// effects: session.OpenL3 at the frame's declared seq against the live record,
// non-committing, because the capture polls the recorded stream repeatedly and
// the real dispatch would commit seq 1 on the first read and then correctly
// read every later re-read as a replay of an authentic frame — a link fault
// manufactured by the measurement itself.
func p3151DestinationOpens(rig *p3151Rig, payload []byte) ([]byte, error) {
	if rec := rig.srv.l3Session(rig.composed); rec != nil {
		seq, err := session.L3FrameSeq(payload)
		if err != nil {
			return nil, err
		}
		return session.OpenL3(rec.keys.AgentKey(), rec.aadID, rec.channelID, seq,
			session.DirC2S, session.L3OriginAgent, payload)
	}
	if rig.srv.e2eMgr == nil || !rig.srv.e2eMgr.IsActive() {
		return nil, fmt.Errorf("destination side holds no key (no L3 record and the e2e posture is inactive)")
	}
	return rig.srv.e2eMgr.Decrypt(payload)
}

// p3151RelayKeyOpens is side (a) of the property: the cipher a TRANSITING HOP
// can build from the credential it holds in force. The credential is read live
// off the running relay (Relay.Token), so a rotation or a per-node credential
// would be what this returns — not a test constant.
func p3151RelayKeyOpens(t *testing.T, rig *p3151Rig, payload []byte) ([]byte, error) {
	t.Helper()
	e2e, err := crypto.NewE2E(rig.rl.Token())
	if err != nil {
		t.Fatalf("FIXTURE: crypto.NewE2E(relay credential): %v", err)
	}
	return e2e.Decrypt(payload)
}

// p3151SealUnder seals the SAME agent_info envelope the victim sends, under an
// arbitrary key. It is the negative control's payload source: bytes shaped like
// the capture but sealed under material the server does not hold.
func p3151SealUnder(t *testing.T, key string) ([]byte, error) {
	t.Helper()
	e2e, err := crypto.NewE2E(key)
	if err != nil {
		return nil, err
	}
	plain := []byte(`{"id":"agent-info","type":"agent_info","result":{"name":"` + p3151AgentName +
		`","version":"1.20.5","os":"linux","arch":"amd64","mode":"outbound"}}`)
	return e2e.Encrypt(plain)
}

// TestP3151_RelayCannotDecryptPayloadItForwards is the row-1 cell. It asserts
// the SECURE property, two-sided, in ONE assertion:
//
//	(a) the credential the RELAY holds in force does NOT open the captured frame;
//	(b) the DESTINATION-side key holder DOES open it.
//
// At this head (a) is false — both sides derive sha256(token) — so the cell is
// RED and names the plaintext the hop recovered. After per-hop sealing with the
// transiting hop excluded, (a) becomes true while (b) stays true, and the SAME
// assertion goes green. Nothing between those two states is edited here: the
// capture is shape-only, so hop exclusion does not blind it the way a
// key-driven capture did.
func TestP3151_RelayCannotDecryptPayloadItForwards(t *testing.T) {
	rig := p3151StartRig(t)

	raw, payload, plain, chanID := p3151CapturedSealedForm(t, rig)
	fp := sha256.Sum256([]byte(rig.rl.Token()))
	t.Logf("captured relay→server frame: channel %d, sealed payload %d bytes, frame %d bytes",
		chanID, len(payload), len(raw))
	t.Logf("the credential the relay holds in force; key = sha256(credential) = %s",
		hex.EncodeToString(fp[:8]))

	// (b) SIDE B — the destination opens its own agent's frame. If this ever
	// stops being true the frame is no longer the thing row 1 attacks, so it
	// is a FIXTURE failure, not a pass.
	if !bytes.Contains(plain, []byte(`"agent_info"`)) || !bytes.Contains(plain, []byte(p3151AgentName)) {
		t.Fatalf("FIXTURE: the destination key did not open the captured frame into the victim's agent_info envelope:\n%s", string(plain))
	}
	t.Logf("side (b) holds: the destination-side key holder opens the %d captured bytes", len(payload))

	// (a) SIDE A — the transiting hop tries the same bytes with the credential
	// it actually holds. This is the security assertion.
	hopPlain, hopErr := p3151RelayKeyOpens(t, rig, payload)
	if hopErr != nil {
		// Hop exclusion holds: the relay's key no longer opens a forwarded
		// frame, while the destination still does. The property is TRUE.
		t.Logf("secure property holds: the relay's credential FAILED to open a frame it forwards (%v) "+
			"while the destination-side key holder succeeded — one assertion, red before hop exclusion, green after",
			hopErr)
		return
	}
	if bytes.Contains(hopPlain, []byte(p3151AgentName)) {
		t.Errorf("ROW 1 BREACH — the relay DECRYPTED a payload it forwards: the credential it must hold "+
			"(the operator token) derives the same AES-GCM key as the agent, and e2e.go seals with nil AAD, "+
			"so nothing excludes the hop. Recovered %d bytes of plaintext:\n%s",
			len(hopPlain), string(hopPlain))
		return
	}
	t.Fatalf("FIXTURE: the relay's key opened a forwarded frame but not into the victim's agent_info — "+
		"the capture is aimed at the wrong bytes:\n%s", string(hopPlain))
}

// TestP3151_V0FloorStillCarriesFleetKey is requirement D: the v0 floor keeps its
// OWN coverage, by name, instead of being preserved by leaving row 1's rig
// unable to negotiate.
//
// What it measures, stated so nobody mistakes it for a pass about security: a
// client that never offers a handshake is fleet-sealed under
// sha256(operator token), the record set is empty for its channel, and the
// credential the transiting hop MUST hold therefore opens the frame it
// forwards. That is the floor, and this cell asserts the floor is exactly what
// it is — the positive control for the row-1 cell's negative.
//
// If this ever goes red, the floor changed. That is interesting in both
// directions and it should be investigated by name rather than discovered as a
// silent shift in what row 1 is measuring.
func TestP3151_V0FloorStillCarriesFleetKey(t *testing.T) {
	rig := p3151StartV0FloorRig(t)

	// The premise of the floor: this client negotiated nothing.
	if rec := rig.srv.l3Session(rig.composed); rec != nil {
		t.Fatalf("FIXTURE: the v0-floor client has an L3 record under %q — the rig negotiated, so it is not measuring the floor", rig.composed)
	}
	if got := rig.srv.AgentSecState(rig.composed); got != AgentSecStatePlaintext {
		t.Fatalf("FIXTURE: sec_state for the v0-floor client = %q, want %q", got, AgentSecStatePlaintext)
	}

	_, payload, plain, chanID := p3151CapturedSealedForm(t, rig)
	if !bytes.Contains(plain, []byte(`"agent_info"`)) || !bytes.Contains(plain, []byte(p3151AgentName)) {
		t.Fatalf("FIXTURE: the destination did not open the captured frame into the victim's agent_info:\n%s", string(plain))
	}
	if got := rig.srv.AgentPayloadSeal(rig.composed); got != PayloadSealV0 {
		t.Fatalf("v0 floor row: payload_seal = %q, want %q — the floor must name itself v0 on the row", got, PayloadSealV0)
	}

	hopPlain, hopErr := p3151RelayKeyOpens(t, rig, payload)
	if hopErr != nil {
		t.Fatalf("THE V0 FLOOR MOVED: the hop's credential failed to open a fleet-sealed frame it forwards (%v) — "+
			"the floor this cell exists to pin is no longer the floor", hopErr)
	}
	if !bytes.Contains(hopPlain, []byte(p3151AgentName)) {
		t.Fatalf("FIXTURE: the hop's key opened the captured frame but not into the victim's agent_info:\n%s", string(hopPlain))
	}
	t.Logf("v0 floor holds: channel %d, %d sealed bytes, opened by sha256(hop credential) into the victim's agent_info — "+
		"no L3 record, payload_seal=%q, sec_state=%q", chanID, len(payload),
		rig.srv.AgentPayloadSeal(rig.composed), rig.srv.AgentSecState(rig.composed))
}
