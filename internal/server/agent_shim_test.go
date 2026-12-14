package server

// P31-166 — the in-package doubles for an agent transport must open the frame
// the way a real agent does.
//
// The server has ONE agent-ward writer (l3_terminus.go sendAgentFrame): with the
// E2E posture active it seals and writes a BINARY frame, and every caller gets
// that without choosing. A double that implements only WriteJSON therefore
// receives nothing at all under an active posture — the frame is written into a
// no-op and the command it carried times out at the 60s forward deadline. That
// is how one stale double can red an entire family of cells while the shipped
// server is correct: the assertion is right, the transport model is not.
//
// So the doubles below and in credentials_test.go / p818_remediation_test.go /
// p1904_agent_token_test.go route both write methods through here: text frames
// are the plaintext envelope, binary frames are opened under the fleet key the
// server sealed them with (the posture's own key, derived from the same shared
// token this double was registered with).

import (
	"encoding/json"
	"fmt"

	"github.com/falke-ai-circuit/probe/internal/protocol"
	"github.com/gorilla/websocket"
)

// openShimAgentFrame decodes one agent-ward write. It returns protocol's
// envelope, so a double can dispatch on env.Type exactly as it did for the
// plaintext-only path.
func openShimAgentFrame(srv *Server, msgType int, data []byte) (protocol.Envelope, error) {
	var env protocol.Envelope
	payload := data
	if msgType == websocket.BinaryMessage {
		mgr := srv.e2eMgr
		if mgr == nil || !mgr.IsActive() {
			return env, fmt.Errorf("shim: sealed frame with no active E2E posture")
		}
		plain, err := mgr.Decrypt(payload)
		if err != nil {
			return env, err
		}
		payload = plain
	}
	if err := json.Unmarshal(payload, &env); err != nil {
		return env, err
	}
	return env, nil
}
