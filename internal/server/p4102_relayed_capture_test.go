package server

// P41-03 (D2, A2.4): a full-size capture result must cross the relayed
// endpoint frame door and be returned through the composed agent id. The
// existing P31-162 cell covered only the stream-frame ROUTE, not the payload
// size; this cell drives a real capture request through a relayed channel and
// records the result and frame sizes.

import (
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/falke-ai-circuit/probe/internal/protocol"
	"github.com/gorilla/websocket"
)

func TestP41_02_RelayedCaptureFrame(t *testing.T) {
	srv, composed, conn, cleanup := p31162RelayedRig(t)
	defer cleanup()

	raw := make([]byte, 768*1024)
	for i := range raw {
		raw[i] = byte(i % 251)
	}
	result := protocol.CaptureV1Result{
		Format:    "png",
		Width:     1024,
		Height:    768,
		Hash:      "sha256:deadbeef",
		Source:    protocol.CaptureSourceScreenRegion,
		Units:     protocol.CaptureUnitsX11,
		Data:      base64.StdEncoding.EncodeToString(raw),
		SizeBytes: int64(len(raw)),
	}
	resultJSON, err := json.Marshal(result)
	if err != nil {
		t.Fatalf("marshal capture result: %v", err)
	}

	req := httptest.NewRequest(http.MethodPost,
		"/api/v1/agents/"+url.PathEscape(composed)+"/capture",
		strings.NewReader(`{}`))
	req.Header.Set("Authorization", "Bearer test-token")
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	done := make(chan struct{})
	go func() {
		srv.mux.ServeHTTP(rec, req)
		close(done)
	}()

	// Read the outbound capture envelope on the relayed channel. It is the
	// server -> relay side of the same frame door the result will cross.
	var reqID string
	conn.SetReadDeadline(time.Now().Add(4 * time.Second))
	for reqID == "" {
		_, data, rerr := conn.ReadMessage()
		if rerr != nil {
			t.Fatalf("read relayed capture request: %v", rerr)
		}
		_, ch, payload, perr := parseRelayFrame(data)
		if perr != nil || ch != p31162ChanID {
			continue
		}
		var env protocol.Envelope
		if json.Unmarshal(payload, &env) != nil {
			continue
		}
		if env.Type == protocol.TypeCapture {
			reqID = env.ID
		}
	}

	respEnv, err := json.Marshal(protocol.Envelope{
		ID:     reqID,
		Type:   protocol.TypeCaptureResult,
		Result: resultJSON,
	})
	if err != nil {
		t.Fatalf("marshal relayed capture response: %v", err)
	}
	frame := p2104Frame(p31162Magic, p31162ChanID, respEnv)
	if err := conn.WriteMessage(websocket.BinaryMessage, frame); err != nil {
		t.Fatalf("send relayed capture result: %v", err)
	}

	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("relayed capture handler did not return after the result frame")
	}
	if rec.Code != http.StatusOK {
		t.Fatalf("relayed capture answered %d, want 200: %s", rec.Code, strings.TrimSpace(rec.Body.String()))
	}
	var out struct {
		OK   bool                     `json:"ok"`
		Data protocol.CaptureV1Result `json:"data"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
		t.Fatalf("relayed capture response is not a v1 envelope: %v", err)
	}
	if !out.OK || out.Data.Data != result.Data || out.Data.Width != result.Width || out.Data.Height != result.Height {
		t.Fatalf("relayed capture lost the frame: ok=%v data_bytes=%d width=%d height=%d",
			out.OK, len(out.Data.Data), out.Data.Width, out.Data.Height)
	}
	t.Logf("relayed capture frame: request_id=%s result_json=%d bytes relay_frame=%d bytes base64=%d bytes",
		reqID, len(resultJSON), len(frame), len(result.Data))
}
