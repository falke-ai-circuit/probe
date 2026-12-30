package server

// P34-04 — the chain view must report the transport the relay actually won,
// and a WAN-speed status read must not be marked down by the observe bound.
//
// The hop status responder here sleeps 400ms: longer than the old 300ms
// chainObserveTimeout (which marked a Hetzner hop down with context deadline
// exceeded), inside the new 2s bound.

import (
	"encoding/binary"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/gorilla/websocket"
)

type p3404Hop struct {
	ID        string `json:"id"`
	State     string `json:"state"`
	Error     string `json:"error"`
	Transport string `json:"transport"`
}

type p3404Chain struct {
	State string      `json:"state"`
	Hops  []p3404Hop  `json:"hops"`
}

func TestP3404_ChainHopCarriesTransportAndToleratesSlowHop(t *testing.T) {
	srv, cleanup := newV1TestServer(t)
	defer cleanup()
	ts := httptest.NewServer(srv.mux)
	defer ts.Close()
	serverWS := "ws" + strings.TrimPrefix(ts.URL, "http") + "/ws"

	// A hop whose status endpoint takes 400ms (> the old 300ms bound) and
	// reports upstream.transport="443" as the relay's own status does.
	slowStatus := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/v1/relay/status" {
			http.NotFound(w, r)
			return
		}
		time.Sleep(400 * time.Millisecond)
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]interface{}{
			"relay_id": "relay-slow",
			"upstream": map[string]interface{}{"state": "up", "transport": "443", "last_error": ""},
			"downstream": map[string]interface{}{"listen": "127.0.0.1:0", "channels": 0},
		})
	}))
	defer slowStatus.Close()
	slowAddr := strings.TrimPrefix(slowStatus.URL, "http://")

	conn, _, err := websocket.DefaultDialer.Dial(serverWS, http.Header{
		"Authorization": []string{"Bearer test-token"},
	})
	if err != nil {
		t.Fatalf("dial server: %v", err)
	}
	defer conn.Close()
	reg, _ := json.Marshal(map[string]interface{}{
		"type":     "relay_register",
		"relay_id": "relay-slow",
		"token":    "test-token",
		"metadata": map[string]interface{}{
			"listen_addr": slowAddr,
			"max_agents":  5,
		},
	})
	frame := make([]byte, 5+len(reg))
	frame[0] = 0x42
	binary.BigEndian.PutUint32(frame[1:5], 0)
	copy(frame[5:], reg)
	if err := conn.WriteMessage(websocket.BinaryMessage, frame); err != nil {
		t.Fatalf("send relay_register: %v", err)
	}

	p2108WaitFor(t, 3*time.Second, "slow relay admitted", func() bool {
		rec := httptest.NewRecorder()
		srv.mux.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/v1/relays", nil))
		return rec.Code == http.StatusOK && strings.Contains(rec.Body.String(), "relay-slow")
	})

	start := time.Now()
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/api/v1/chain", nil)
	req.Header.Set("Authorization", "Bearer test-token")
	srv.mux.ServeHTTP(rec, req)
	elapsed := time.Since(start)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /api/v1/chain: status=%d body=%s", rec.Code, rec.Body.String())
	}
	var out struct {
		OK   bool `json:"ok"`
		Data struct {
			Chains []p3404Chain `json:"chains"`
		} `json:"data"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
		t.Fatalf("decode chain: %v body=%s", err, rec.Body.String())
	}
	if len(out.Data.Chains) != 1 {
		t.Fatalf("chain count: got %d, want 1 (%s)", len(out.Data.Chains), rec.Body.String())
	}
	chain := out.Data.Chains[0]
	if chain.State != chainStateUp {
		t.Fatalf("chain state: got %q, want up after 400ms hop read (bound %v, elapsed %v): %s",
			chain.State, chainObserveTimeout, elapsed, rec.Body.String())
	}
	var hop *p3404Hop
	for i := range chain.Hops {
		if chain.Hops[i].ID == "relay-slow" {
			hop = &chain.Hops[i]
		}
	}
	if hop == nil {
		t.Fatalf("relay-slow hop missing: %s", rec.Body.String())
	}
	if hop.State != chainStateUp {
		t.Errorf("hop state: got %q, want up (%s)", hop.State, rec.Body.String())
	}
	if hop.Transport != "443" {
		t.Errorf("chain hop transport: got %q, want \"443\" (%s)", hop.Transport, rec.Body.String())
	}
	t.Logf("CHAIN WITH 400ms HOP: %s", rec.Body.String())
}
