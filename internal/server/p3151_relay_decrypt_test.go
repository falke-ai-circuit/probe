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
// decrypt is then done with the real constructor, crypto.NewE2E(token), under
// the credential the relay was configured with. Nothing here reimplements the
// cipher.

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/falke-ai-circuit/probe/internal/agent"
	"github.com/falke-ai-circuit/probe/internal/crypto"
	"github.com/falke-ai-circuit/probe/internal/relay"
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
}

func p3151StartRig(t *testing.T) *p3151Rig {
	t.Helper()
	srv := NewServer("", p3151Token, t.TempDir()+"/registry.json")
	srv.mux = http.NewServeMux()
	srv.mux.HandleFunc("/ws", srv.handleWebSocket)
	srv.SetE2E(p3151Token, true)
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
		Token:              p3151Token,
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

	a := agent.New(agent.Config{
		URL:        "ws://" + relayAddr + "/ws",
		Mode:       "outbound",
		Token:      p3151Token,
		Name:       p3151AgentName,
		E2EEnabled: true,
		BackoffMin: 50 * time.Millisecond,
		BackoffMax: 200 * time.Millisecond,
	})
	go func() { _ = a.Run() }()
	t.Cleanup(a.Stop)

	want := "relay/" + p3151RelayID + "/" + p3151AgentName
	p2108WaitFor(t, 20*time.Second, "the sealed registration of "+want+" through the hop", func() bool {
		return p2104RegistryHas(srv, want)
	})

	return &p3151Rig{srv: srv, ts: ts, tee: tee, relayAddr: relayAddr}
}

// p3151CapturedSealedForm returns the first relay→server data frame whose
// payload the FLEET KEY opens as an agent_info envelope — i.e. a sealed agent
// frame the relay forwarded, found by trying the key rather than by position.
// A fixture failure (nothing captured) is a Fatalf on purpose: it must never be
// mistaken for the security assertion below.
func p3151CapturedSealedForm(t *testing.T, rig *p3151Rig) (raw, payload, plain []byte, chanID uint32) {
	t.Helper()
	e2e, err := crypto.NewE2E(p3151Token)
	if err != nil {
		t.Fatalf("FIXTURE: crypto.NewE2E(token): %v", err)
	}
	var lastN int
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		frames := p3151WSFrames(rig.tee.upstream())
		lastN = len(frames)
		for _, f := range frames {
			if len(f) < 6 {
				continue
			}
			_, ch, p, perr := parseRelayFrame(f)
			if perr != nil || ch == 0 || len(p) == 0 {
				continue
			}
			out, derr := e2e.Decrypt(p)
			if derr != nil {
				continue
			}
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
				t.Logf("premise holds: %d sealed bytes, no link/channel binding inside them (channel %d is framing only)",
					len(payload), ch)
				return raw, payload, plain, ch
			}
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatalf("FIXTURE: no sealed agent_info frame was captured on the relay→server leg "+
		"(%d binary frames recorded, %d bytes) — the attack cannot be aimed without one",
		lastN, len(rig.tee.upstream()))
	return nil, nil, nil, 0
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
// the SECURE property:
//
//	a relay process holding the operator token CANNOT recover the plaintext of
//	a sealed agent payload it forwards.
//
// At 5626b06 the property is false and this cell FAILS, naming the plaintext.
func TestP3151_RelayCannotDecryptPayloadItForwards(t *testing.T) {
	rig := p3151StartRig(t)

	raw, payload, plain, chanID := p3151CapturedSealedForm(t, rig)
	fp := sha256.Sum256([]byte(p3151Token))
	t.Logf("captured relay→server frame: channel %d, sealed payload %d bytes, frame %d bytes",
		chanID, len(payload), len(raw))
	t.Logf("the credential the relay holds is the fleet token; key = sha256(token) = %s",
		hex.EncodeToString(fp[:8]))

	if bytes.Contains(plain, []byte(p3151AgentName)) {
		t.Errorf("ROW 1 BREACH — the relay DECRYPTED a payload it forwards: the credential it must hold "+
			"(the operator token) derives the same AES-GCM key as the agent, and e2e.go seals with nil AAD, "+
			"so nothing excludes the hop. Recovered %d bytes of plaintext:\n%s",
			len(plain), string(plain))
	}
}
