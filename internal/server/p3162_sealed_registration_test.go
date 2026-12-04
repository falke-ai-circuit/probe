package server

// P31-65 — THE REGISTRATION IS SEALED ON A SEALED LINK (P31-62 §2.4, Step 4).
//
// Two cells, each written so the mutation the design names flips it RED:
//
//	TestP3162_SealedRegistrationIsNotCleartext
//	    a live sealed DIRECT session: the registration bytes are captured at the
//	    socket and must NOT be parseable as JSON — they are L3-framed, the
//	    shared operator credential does not open them, and the session's own
//	    k_c2s does.
//	TestP3162_LegacyRawRegistrationStillParses
//	    a client that never offers a handshake registers exactly as at d63dea9,
//	    on both transports that path has (plaintext TEXT, fleet-sealed binary).
//	    The fallback must not regress it.
//
// WHY A TEE AND NOT A STUB. The property is about BYTES ON THE WIRE, so the
// cell records them: the agent dials a loopback TCP tee, the tee pipes to the
// real server and keeps a copy of the agent→server stream (the same blind tee
// p3151 uses for the relay leg, and it derives nothing). The captured frames
// are then classified structurally — a WebSocket frame that parses as a
// cleartext agent_info envelope is the leak; one that reads as an L3 frame and
// opens under the server's own live record is the registration this unit
// exists to emit. Nothing here reimplements the seal.
//
// THE MUTATION. Skip the L3 attempt in the direct reader (server_ws.go, the
// `decryptAgentPayloadL3(sealedFor, next)` call): the L3-framed registration is
// handed to json.Unmarshal, the parse fails, the socket closes and the agent
// never registers — so the rig's wait for the registration times out and this
// cell goes RED. Measured, not assumed; the run is in the artefact.

import (
	"bytes"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/falke-ai-circuit/probe/internal/agent"
	"github.com/falke-ai-circuit/probe/internal/crypto"
	"github.com/falke-ai-circuit/probe/internal/protocol"
	"github.com/falke-ai-circuit/probe/internal/session"
	"github.com/gorilla/websocket"
)

const (
	// p3165Token is the credential the server admits on, the agent seals the
	// E2E posture with, and the tee's reader would hold — one fleet credential.
	// The cell asserts it does NOT open the registration once that registration
	// is L3-sealed.
	p3165Token     = "test-token"
	p3165AgentName = "p3165-victim"
	p3165Minter    = "srv-p3165"
)

// p3165WSFrame is one WebSocket frame the tee recorded, opcode preserved:
// a raw (pre-fix) registration is TEXT and would be invisible to a
// binary-only splitter, which is exactly the claim being tested.
type p3165WSFrame struct {
	op      byte
	payload []byte
}

// p3165WSFrames splits a recorded client→server byte stream into frames. The
// HTTP upgrade request precedes the first frame; everything after the blank
// line is masked WS framing (a client always masks), so the mask is undone
// here. Continuation frames are concatenated onto the frame they continue.
func p3165WSFrames(stream []byte) []p3165WSFrame {
	if i := bytes.Index(stream, []byte("\r\n\r\n")); i >= 0 {
		stream = stream[i+4:]
	}
	var out []p3165WSFrame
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
			return out // a frame still in flight; the caller polls for more
		}
		body := append([]byte(nil), stream[off:off+int(ln)]...)
		if masked {
			for k := range body {
				body[k] ^= key[k%4]
			}
		}
		switch {
		case op == 0x0 && len(out) > 0:
			out[len(out)-1].payload = append(out[len(out)-1].payload, body...)
		case op == 0x1 || op == 0x2:
			out = append(out, p3165WSFrame{op: op, payload: body})
		}
		i = off + int(ln)
	}
	return out
}

// p3165SealedDirectRig boots a real server (E2E ACTIVE, agent-sec dual) behind a
// recording tee and runs a production agent through it until a sealed direct
// session registers. E2E is ON deliberately: the defect this unit removes is a
// registration written RAW (cleartext) on a link that is BOTH E2E-active and
// sealed — the worst form of it.
func p3165SealedDirectRig(t *testing.T) (*Server, *p3151Tee) {
	t.Helper()
	srv := NewServer("", p3165Token, t.TempDir()+"/registry.json")
	srv.mux = http.NewServeMux()
	srv.mux.HandleFunc("/ws", srv.handleWebSocket)
	srv.SetE2E(p3165Token, true)
	if err := srv.SetAgentSec(AgentSecDual); err != nil {
		t.Fatalf("SetAgentSec(dual): %v", err)
	}
	ts := httptest.NewServer(srv.mux)
	t.Cleanup(func() {
		ts.Close()
		srv.registry.Stop()
		// Async registry writes land as atomic renames; drain before TempDir.
		time.Sleep(250 * time.Millisecond)
	})

	// The tee sits between the agent and the server, so what it records is
	// exactly what the agent puts on the wire.
	tee := p3151StartTee(t, strings.TrimPrefix(ts.URL, "http://"))

	// The server's K1 is what the agent pins; loading it here is the same call
	// the handshake makes.
	pin, err := session.LoadOrCreateIdentity(filepath.Dir(srv.serversPath()), srv.peerIdentitySnapshot().ID)
	if err != nil {
		t.Fatalf("server K1: %v", err)
	}

	a := agent.New(agent.Config{
		URL:               "ws://" + tee.ln.Addr().String() + "/ws",
		Mode:              "outbound",
		Token:             p3165Token,
		Name:              p3165AgentName,
		StateDir:          t.TempDir(),
		E2EEnabled:        true,
		AgentSec:          agent.AgentSecRequire, // must not fall back
		AgentSecServerPin: hex.EncodeToString(pin.Pub),
		AgentSecMinter:    p3165Minter,
		BackoffMin:        20 * time.Millisecond,
		BackoffMax:        80 * time.Millisecond,
	})
	k2, err := a.K2Identity()
	if err != nil {
		t.Fatalf("agent K2: %v", err)
	}
	if err := srv.SetAgentSecPin(p3165AgentName, k2.Pub); err != nil {
		t.Fatalf("pin agent K2: %v", err)
	}
	go func() { _ = a.Run() }()
	t.Cleanup(a.Stop)

	// This wait is also the mutation's trip wire: with the L3 attempt removed
	// from the direct reader, the sealed registration cannot parse and the row
	// never appears.
	p2108WaitFor(t, 20*time.Second, "the sealed registration of "+p3165AgentName, func() bool {
		return p2104RegistryHas(srv, p3165AgentName)
	})
	p2108WaitFor(t, 10*time.Second, "the admitted id recorded as sealed", func() bool {
		return srv.AgentSecState(p3165AgentName) == AgentSecStateSealed
	})
	return srv, tee
}

// TestP3162_SealedRegistrationIsNotCleartext is this unit's acceptance cell. It
// asserts three things about the bytes that crossed the socket, and the first is
// the defect itself:
//
//	(1) NO client→server frame is a cleartext agent_info envelope;
//	(2) the registration IS present, L3-framed (8-byte seq prefix + AEAD), and
//	    opens under the session record's k_c2s into the victim's agent_info;
//	(3) the shared operator credential — what a relay holds — does NOT open it,
//	    which is the row-1 property this frame now satisfies.
func TestP3162_SealedRegistrationIsNotCleartext(t *testing.T) {
	srv, tee := p3165SealedDirectRig(t)

	rec := srv.l3Session(p3165AgentName)
	if rec == nil {
		t.Fatalf("no L3 record for %q after a sealed registration — the fixture premise (a live payload session) is absent", p3165AgentName)
	}

	var sealedReg, cleartext []byte
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) && sealedReg == nil {
		for _, f := range p3165WSFrames(tee.upstream()) {
			var env protocol.Envelope
			if json.Unmarshal(f.payload, &env) == nil && env.Type == "agent_info" {
				cleartext = append([]byte(nil), f.payload...)
				continue
			}
			if f.op != 0x2 {
				continue
			}
			seq, serr := session.L3FrameSeq(f.payload)
			if serr != nil {
				continue
			}
			plain, oerr := session.OpenL3(rec.keys.AgentKey(), rec.aadID, rec.channelID, seq,
				session.DirC2S, session.L3OriginAgent, f.payload)
			if oerr != nil {
				continue
			}
			var opened protocol.Envelope
			if json.Unmarshal(plain, &opened) == nil && opened.Type == "agent_info" &&
				bytes.Contains(plain, []byte(p3165AgentName)) {
				sealedReg = append([]byte(nil), f.payload...)
			}
		}
		if sealedReg == nil {
			time.Sleep(20 * time.Millisecond)
		}
	}

	if cleartext != nil {
		t.Fatalf("CLEARTEXT REGISTRATION on a sealed link — an agent_info envelope crossed the socket readable (%d bytes):\n%s\n"+
			"P31-62 §2.4: the registration carries name/version/os/arch/mode/capabilities and must not cross a sealed link in the clear",
			len(cleartext), string(cleartext))
	}
	if sealedReg == nil {
		t.Fatalf("no L3-framed registration was captured on the agent→server leg (%d recorded bytes) — the registration did not arrive sealed under the session record's k_c2s",
			len(tee.upstream()))
	}

	// (2) it is NOT JSON: the recorded bytes are a frame, not an envelope.
	var env protocol.Envelope
	if err := json.Unmarshal(sealedReg, &env); err == nil && env.Type != "" {
		t.Fatalf("the captured registration PARSED AS A JSON ENVELOPE (type %q) on a sealed session — it is cleartext, not L3-framed", env.Type)
	}
	seq, serr := session.L3FrameSeq(sealedReg)
	if serr != nil {
		t.Fatalf("the captured registration does not carry an L3 seq prefix (%v) — it is not L3-framed", serr)
	}
	if seq != 1 {
		t.Fatalf("the registration is L3 seq %d, want 1 — it is the first payload on the channel and the server's exactly-next ledger admits nothing else", seq)
	}
	t.Logf("captured registration: %d bytes, L3 seq %d, not parseable as JSON", len(sealedReg), seq)

	// (3) the fleet credential a relay holds does not open it.
	fleet := crypto.NewManager(p3165Token, true)
	if !fleet.IsActive() {
		t.Fatal("FIXTURE: the fleet-key manager is inactive, so the hop-exclusion half of this cell is not being measured")
	}
	if plain, derr := fleet.Decrypt(sealedReg); derr == nil {
		t.Fatalf("the shared operator credential OPENED the sealed registration (%d bytes recovered) — the registration is still fleet-sealed, not L3:\n%s",
			len(plain), string(plain))
	}
}

// TestP3162_LegacyRawRegistrationStillParses is the compatibility cell: a client
// that never offers a handshake must register exactly as at d63dea9, on both
// transports that path has. Nothing in P31-65 may reach it.
func TestP3162_LegacyRawRegistrationStillParses(t *testing.T) {
	t.Run("plaintext text registration on a seal-admitting server", func(t *testing.T) {
		srv, ts, cleanup := p3110Server(t)
		defer cleanup()
		// `dual` is the posture that ADMITS sealing. A client that does not
		// offer falls through untouched — this is the fallback's control.
		if err := srv.SetAgentSec(AgentSecDual); err != nil {
			t.Fatalf("SetAgentSec(dual): %v", err)
		}
		conn := p3110Dial(t, ts)
		defer conn.Close()
		const name = "p3165-legacy-plain"
		p3110SendInfo(t, conn, name)

		p2104Wait(t, "the legacy plaintext registration", func() bool { return p2104RegistryHas(srv, name) })
		if got := srv.AgentSecState(name); got != AgentSecStatePlaintext {
			t.Fatalf("sec_state for a client that never handshook = %q, want %q", got, AgentSecStatePlaintext)
		}
		if rec := srv.l3Session(name); rec != nil {
			t.Fatalf("a client that never handshook has an L3 record — the fallback invented a session")
		}
	})

	t.Run("fleet-sealed binary registration on an E2E-active server", func(t *testing.T) {
		srv, wsURL := p2312StartWSServer(t) // E2E ON, posture off: the d63dea9 shape
		conn := p2312Dial(t, wsURL)
		defer conn.Close()

		mgr := crypto.NewManager(p3165Token, true)
		plain, err := json.Marshal(p2312AgentInfoEnvelope(t, "p3165-legacy-e2e"))
		if err != nil {
			t.Fatal(err)
		}
		cipher, err := mgr.Encrypt(plain)
		if err != nil {
			t.Fatalf("seal legacy registration: %v", err)
		}
		if err := conn.WriteMessage(websocket.BinaryMessage, cipher); err != nil {
			t.Fatalf("first-frame write: %v", err)
		}

		p2104Wait(t, "the legacy fleet-sealed registration", func() bool {
			return p2104RegistryHas(srv, "p3165-legacy-e2e")
		})
		if rec := srv.l3Session("p3165-legacy-e2e"); rec != nil {
			t.Fatalf("a legacy client that never handshook has an L3 record — the L3-first reader leaked into the fallback")
		}
	})
}
