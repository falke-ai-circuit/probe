package main

// P32-08 — leg 1 (probe connect half): the embedded configB64 reader in
// cmd/probe/connect.go decodes a config that carries `servers:[{url,pin}]`
// (P32-04/A21) and resolves the ordered candidate list through
// agent.ResolveTargets, so the walker hops from an unreachable candidate 0 to
// candidate 1. The fixture is injected with
// `-ldflags "-X main.configB64=..."` — the same mechanism the builder uses
// (build_matrix.go:317).
//
// D-7/A18 limitation: the builder itself still emits a single `server` key, so
// only a hand-built/ldflags-embedded config can carry servers[]. This cell
// proves the reader path, not builder emission.

import (
	"encoding/base64"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/gorilla/websocket"
)

// p3208ConnectDeadCandidate returns a ws URL whose listener accepts and closes
// at once: the walker classifies the dial failure as transport and hops.
func p3208ConnectDeadCandidate(t *testing.T) string {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen dead candidate: %v", err)
	}
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			_ = c.Close()
		}
	}()
	t.Cleanup(func() { _ = ln.Close() })
	return "ws://" + ln.Addr().String() + "/ws"
}

// p3208ConnectLiveCandidate returns a ws URL that upgrades and holds open.
func p3208ConnectLiveCandidate(t *testing.T) string {
	t.Helper()
	up := websocket.Upgrader{CheckOrigin: func(*http.Request) bool { return true }}
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		c, err := up.Upgrade(w, r, nil)
		if err != nil {
			return
		}
		go func() {
			defer c.Close()
			for {
				if _, _, err := c.ReadMessage(); err != nil {
					return
				}
			}
		}()
	}))
	t.Cleanup(ts.Close)
	return "ws" + strings.TrimPrefix(ts.URL, "http") + "/ws"
}

// p3208ConnectLogBuf is a goroutine-safe capture for the child process streams.
type p3208ConnectLogBuf struct {
	mu sync.Mutex
	b  strings.Builder
}

func (l *p3208ConnectLogBuf) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.Write(p)
}

func (l *p3208ConnectLogBuf) String() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.String()
}

// TestP3208_ProbeConnect_EmbeddedConfigServersHops builds the probe binary
// with a base64 `servers[]` config embedded and runs `probe connect`,
// requiring the ordered candidate list line and the [failover] hop line naming
// from_index=0 to_index=1 with both URLs.
func TestP3208_ProbeConnect_EmbeddedConfigServersHops(t *testing.T) {
	deadURL := p3208ConnectDeadCandidate(t)
	liveURL := p3208ConnectLiveCandidate(t)
	cfgJSON := fmt.Sprintf(
		`{"servers":[{"url":%q},{"url":%q}],"token":"test-token","name":"p3208-embedded-probe","mode":"silent","backoffMin":"50ms","backoffMax":"200ms"}`,
		deadURL, liveURL)
	b64 := base64.StdEncoding.EncodeToString([]byte(cfgJSON))
	t.Logf("fixture json: %s", cfgJSON)
	t.Logf("fixture configB64: %s", b64)

	bin := filepath.Join(t.TempDir(), "probe")
	build := exec.Command("go", "build", "-ldflags", "-X main.configB64="+b64, "-o", bin, ".")
	if out, err := build.CombinedOutput(); err != nil {
		t.Fatalf("build probe with embedded config: %v\n%s", err, out)
	}

	var out p3208ConnectLogBuf
	cmd := exec.Command(bin, "connect")
	cmd.Env = append(os.Environ(), "PROBE_STATE_DIR="+t.TempDir())
	cmd.Stdout = &out
	cmd.Stderr = &out
	if err := cmd.Start(); err != nil {
		t.Fatalf("start probe connect: %v", err)
	}
	defer func() {
		_ = cmd.Process.Kill()
		_, _ = cmd.Process.Wait()
	}()

	wantList := fmt.Sprintf("Connect candidates: 2 [%s, %s]", deadURL, liveURL)
	wantHop := fmt.Sprintf("from_index=0 to_index=1 from=%s to=%s", deadURL, liveURL)
	deadline := time.Now().Add(30 * time.Second)
	var log string
	for {
		log = out.String()
		if strings.Contains(log, wantHop) || time.Now().After(deadline) {
			break
		}
		time.Sleep(50 * time.Millisecond)
	}
	if !strings.Contains(log, wantHop) {
		t.Fatalf("embedded configB64 with servers[] did not hop to candidate 1 (want %q):\n%s", wantHop, log)
	}
	if !strings.Contains(log, "[failover] hop=1 ") {
		t.Fatalf("missing [failover] hop=1 line after the hop:\n%s", log)
	}
	if !strings.Contains(log, wantList) {
		t.Fatalf("ordered candidate list not resolved from embedded servers[] (want %q):\n%s", wantList, log)
	}
}
