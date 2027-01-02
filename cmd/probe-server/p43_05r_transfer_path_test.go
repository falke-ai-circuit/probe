package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func p4305rFreeAddr(t *testing.T) string {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	defer ln.Close()
	return ln.Addr().String()
}

func p4305rWriteSeed(t *testing.T, dataDir string) string {
	t.Helper()
	if err := os.MkdirAll(dataDir, 0o755); err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC().Format(time.RFC3339Nano)
	seed := map[string]interface{}{
		"xfer-p4305r-seed": map[string]interface{}{
			"id": "xfer-p4305r-seed", "agent_id": "ghost", "direction": "upload",
			"remote_path": "/remote/seed.bin", "local_path": "/tmp/seed.bin",
			"total_size": 8, "acked_offset": 4, "offset": 4, "chunk_size": 65536,
			"state": "active", "status": "transferring", "attempt": 1,
			"sha256": strings.Repeat("a", 64), "created_at": now, "updated_at": now,
		},
	}
	raw, _ := json.Marshal(seed)
	path := filepath.Join(dataDir, "transfers.json")
	if err := os.WriteFile(path, raw, 0o644); err != nil {
		t.Fatal(err)
	}
	return path
}

func p4305rWaitFor(t *testing.T, timeout time.Duration, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		if cond() {
			return
		}
		time.Sleep(50 * time.Millisecond)
	}
	t.Fatalf("timed out waiting for %s", what)
}

func p4305rWaitPort(t *testing.T, addr string, logPath string) {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		c, err := net.DialTimeout("tcp", addr, 150*time.Millisecond)
		if err == nil {
			c.Close()
			return
		}
		time.Sleep(50 * time.Millisecond)
	}
	log, _ := os.ReadFile(logPath)
	t.Fatalf("server did not listen on %s\n%s", addr, log)
}

// TestP43_05R_TransferPathWired proves the built probe-server entrypoint wires
// transfers.json beside the registry: an active row seeded before boot is
// loaded and rewritten interrupted(server_restart), and a new API-created row
// is persisted to the same file.
func TestP43_05R_TransferPathWired(t *testing.T) {
	bin := filepath.Join(t.TempDir(), "probe-server")
	build := exec.Command("go", "build", "-o", bin, ".")
	build.Env = os.Environ()
	if out, err := build.CombinedOutput(); err != nil {
		t.Fatalf("build probe-server: %v\n%s", err, out)
	}
	tmp := t.TempDir()
	dataDir := filepath.Join(tmp, "data")
	statePath := p4305rWriteSeed(t, dataDir)
	src := filepath.Join(tmp, "src.bin")
	if err := os.WriteFile(src, []byte("hello-p43"), 0o644); err != nil {
		t.Fatal(err)
	}
	addr := p4305rFreeAddr(t)
	logPath := filepath.Join(tmp, "server.log")
	logFile, err := os.Create(logPath)
	if err != nil {
		t.Fatal(err)
	}
	args := []string{
		"--addr", addr, "--token", "p43r-token", "--registry", filepath.Join(dataDir, "registry.json"),
		"--operator-db", filepath.Join(dataDir, "operators.json"),
		"--enrollment-db", filepath.Join(dataDir, "enrollment.json"),
		"--rotated-tokens-db", filepath.Join(dataDir, "rotated-tokens.json"),
		"--builder-db", filepath.Join(dataDir, "builds.json"),
		"--builder-output-dir", filepath.Join(dataDir, "builds"),
		"--files-dir", filepath.Join(tmp, "files"),
		"--profiles-db", filepath.Join(dataDir, "profiles.json"),
		"--ca-dir", filepath.Join(dataDir, "ca"),
		"--relay-identity-db", filepath.Join(dataDir, "relay-identities.json"),
		"--allowed-cidr", "127.0.0.0/8", "--e2e=false", "--require-api-auth=false",
	}
	cmd := exec.Command(bin, args...)
	cmd.Stdout, cmd.Stderr = logFile, logFile
	if err := cmd.Start(); err != nil {
		t.Fatalf("start: %v", err)
	}
	defer func() {
		_ = cmd.Process.Kill()
		_, _ = cmd.Process.Wait()
		logFile.Close()
	}()

	p4305rWaitFor(t, 10*time.Second, "seeded active row rewritten interrupted(server_restart)", func() bool {
		raw, err := os.ReadFile(statePath)
		if err != nil {
			return false
		}
		return bytes.Contains(raw, []byte(`"state": "interrupted"`)) &&
			bytes.Contains(raw, []byte(`"reason": "server_restart"`))
	})

	p4305rWaitPort(t, addr, logPath)
	body := fmt.Sprintf(`{"direction":"upload","remote_path":"/remote/new.bin","local_path":%q}`, src)
	resp, err := http.Post("http://"+addr+"/api/v1/agents/ghost/transfer", "application/json", strings.NewReader(body))
	if err != nil {
		t.Fatalf("POST transfer: %v", err)
	}
	defer resp.Body.Close()
	rawResp, _ := io.ReadAll(resp.Body)
	if resp.StatusCode != http.StatusCreated {
		log, _ := os.ReadFile(logPath)
		t.Fatalf("create transfer status=%d body=%s\nlog=%s", resp.StatusCode, rawResp, log)
	}
	var out struct {
		OK   bool `json:"ok"`
		Data struct {
			ID string `json:"id"`
		} `json:"data"`
	}
	if err := json.Unmarshal(rawResp, &out); err != nil || out.Data.ID == "" {
		t.Fatalf("create transfer response=%s err=%v", rawResp, err)
	}
	p4305rWaitFor(t, 5*time.Second, "new transfer row persisted to transfers.json", func() bool {
		raw, err := os.ReadFile(statePath)
		return err == nil && bytes.Contains(raw, []byte(out.Data.ID))
	})
}
