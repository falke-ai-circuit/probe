//go:build linux

package platform

// P31-171 C3: the stream gate must match the frame backend. streamFrames
// produces frames through CaptureDisplay (import or scrot); the gate used to
// demand ffmpeg, which no path calls.

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func p31171WriteTool(t *testing.T, dir, name string) {
	t.Helper()
	path := filepath.Join(dir, name)
	if err := os.WriteFile(path, []byte("#!/bin/sh\nexit 0\n"), 0o755); err != nil {
		t.Fatalf("write %s: %v", name, err)
	}
}

func TestP31171_StreamGateMatchesCaptureBackend(t *testing.T) {
	p := New("p31171").(*linuxPlatform)

	t.Run("no capture tool refuses naming import/scrot", func(t *testing.T) {
		dir := t.TempDir()
		t.Setenv("PATH", dir)
		_, err := p.ScreenStreamStart(0, 5, 80)
		if err == nil {
			t.Fatal("stream-start succeeded with no capture tool on PATH")
		}
		if strings.Contains(err.Error(), "ffmpeg") {
			t.Fatalf("refusal = %q, still names ffmpeg", err.Error())
		}
		if !strings.Contains(err.Error(), "import") || !strings.Contains(err.Error(), "scrot") {
			t.Fatalf("refusal = %q, want it to name import and scrot", err.Error())
		}
	})

	t.Run("import satisfies the gate without ffmpeg", func(t *testing.T) {
		dir := t.TempDir()
		p31171WriteTool(t, dir, "import")
		t.Setenv("PATH", dir)
		res, err := p.ScreenStreamStart(0, 5, 80)
		if err != nil {
			t.Fatalf("stream-start refused with import present and no ffmpeg: %v", err)
		}
		if res.StreamID == "" {
			t.Fatal("stream-start returned an empty stream id")
		}
	})

	t.Run("scrot satisfies the gate without ffmpeg", func(t *testing.T) {
		dir := t.TempDir()
		p31171WriteTool(t, dir, "scrot")
		t.Setenv("PATH", dir)
		res, err := p.ScreenStreamStart(0, 5, 80)
		if err != nil {
			t.Fatalf("stream-start refused with scrot present and no ffmpeg: %v", err)
		}
		if res.StreamID == "" {
			t.Fatal("stream-start returned an empty stream id")
		}
	})

	t.Run("ffmpeg alone does not satisfy the gate", func(t *testing.T) {
		dir := t.TempDir()
		p31171WriteTool(t, dir, "ffmpeg")
		t.Setenv("PATH", dir)
		if _, err := p.ScreenStreamStart(0, 5, 80); err == nil {
			t.Fatal("stream-start succeeded with only ffmpeg present; the frame backend needs import or scrot")
		}
	})
}
