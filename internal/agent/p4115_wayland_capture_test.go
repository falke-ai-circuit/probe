//go:build linux

package agent

// P41-15: a Wayland seat must be captured from the compositor, not from an
// all-zero rootless Xwayland/legacy framebuffer. The first test drives the real
// grim seam through a fake grim executable and a fake wayland-0 socket while
// the framebuffer is deliberately all-zero; the old path would return a 200
// with 0 non-black pixels. The second pins the handler-level P41-01 D2 guard:
// any backend that still produces an all-black frame must answer the typed
// PRIMITIVE_UNSUPPORTED/no-backend refusal, never a 200.

import (
	"bytes"
	"encoding/base64"
	"errors"
	"image"
	"image/color"
	"image/png"
	"net"
	"os"
	"path/filepath"
	"testing"

	"github.com/falke-ai-circuit/probe/internal/protocol"
)

func makeWaylandGrimPNG(t *testing.T, w, h int) []byte {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, w, h))
	for y := 0; y < h; y++ {
		for x := 0; x < w; x++ {
			img.Set(x, y, color.RGBA{R: 200, G: 40, B: 80, A: 255})
		}
	}
	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func setupFakeWayland(t *testing.T, pngBytes []byte) (runtimeDir string, cleanup func()) {
	t.Helper()
	runtimeDir, err := os.MkdirTemp("", "wl")
	if err != nil {
		t.Fatal(err)
	}
	sock := filepath.Join(runtimeDir, "wayland-0")
	ln, err := net.Listen("unix", sock)
	if err != nil {
		_ = os.RemoveAll(runtimeDir)
		t.Fatalf("listen wayland socket: %v", err)
	}
	bin := t.TempDir()
	frame := filepath.Join(bin, "frame.png")
	if err := os.WriteFile(frame, pngBytes, 0o600); err != nil {
		t.Fatal(err)
	}
	script := filepath.Join(bin, "grim")
	if err := os.WriteFile(script, []byte("#!/bin/sh\n/bin/cat '"+frame+"'\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	oldPath := os.Getenv("PATH")
	t.Setenv("PATH", bin+":"+oldPath)
	t.Setenv("XDG_RUNTIME_DIR", runtimeDir)
	t.Setenv("WAYLAND_DISPLAY", "")
	return runtimeDir, func() {
		_ = ln.Close()
		_ = os.RemoveAll(runtimeDir)
	}
}

func decodedNonBlackPixels(t *testing.T, b64 string) (w, h, nonBlack int) {
	t.Helper()
	raw, err := base64.StdEncoding.DecodeString(b64)
	if err != nil {
		t.Fatalf("base64 decode: %v", err)
	}
	img, err := png.Decode(bytes.NewReader(raw))
	if err != nil {
		t.Fatalf("png decode: %v", err)
	}
	bounds := img.Bounds()
	for y := bounds.Min.Y; y < bounds.Max.Y; y++ {
		for x := bounds.Min.X; x < bounds.Max.X; x++ {
			r, g, b, _ := img.At(x, y).RGBA()
			if r != 0 || g != 0 || b != 0 {
				nonBlack++
			}
		}
	}
	return bounds.Dx(), bounds.Dy(), nonBlack
}

func TestP41_15_WaylandCapturePreferredOverEmptyFramebuffer(t *testing.T) {
	// The old DietPi route: X11 rootless GetImage fails, then /dev/fb0 returns
	// a 1920x1080 all-zero buffer. Put an all-zero fake framebuffer in place so
	// a regression that falls back to fb0 would produce the old empty 200.
	raw := make([]byte, 2*2*4)
	dev, sysroot := makeFakeFB(t, 2, 2, 8, 32, raw)
	oldDev, oldSys := fbDevicePath, fbSysfsDir
	fbDevicePath, fbSysfsDir = dev, sysroot
	defer func() { fbDevicePath, fbSysfsDir = oldDev, oldSys }()

	_, cleanup := setupFakeWayland(t, makeWaylandGrimPNG(t, 6, 4))
	defer cleanup()

	a := &Agent{captureFB: func() bool { return true }}
	a.openDisplay = func(int) (windowProbe, error) { return nil, errors.New("no X display") }
	captureBaselines.reset()
	if !hasCapabilityForP4102(a.advertisedCapabilities(), "capture") {
		t.Fatalf("capabilities = %v, want capture on a Wayland seat", a.advertisedCapabilities())
	}
	env := runCapture(t, a, `{}`)
	if env.Error != nil {
		t.Fatalf("Wayland capture refused: %s %s", env.Error.Code, env.Error.Message)
	}
	res := captureResultOf(t, env)
	if res.ContextRef.Resolved != "wayland::wayland-0" {
		t.Fatalf("context_ref.resolved = %q, want wayland::wayland-0", res.ContextRef.Resolved)
	}
	w, h, nonBlack := decodedNonBlackPixels(t, res.Data)
	if w != 6 || h != 4 {
		t.Fatalf("decoded frame = %dx%d, want 6x4", w, h)
	}
	if nonBlack == 0 || nonBlack != w*h {
		t.Fatalf("non-black pixels = %d/%d, want all %d rendered pixels (not the empty fb0)", nonBlack, w*h, w*h)
	}
}

func TestP41_15_AllBlackFrameRefused(t *testing.T) {
	// No Wayland socket in this test: drive the X11 seam with a 2x2 zero frame.
	t.Setenv("XDG_RUNTIME_DIR", t.TempDir())
	t.Setenv("WAYLAND_DISPLAY", "")
	black := &captureFrame{Pix: make([]byte, 2*2*4), W: 2, H: 2, Source: protocol.CaptureSourceScreenRegion}
	a := captureAgent(&fakeCapture{frame: black})
	env := runCapture(t, a, `{}`)
	if env.Error == nil {
		t.Fatal("all-black capture returned 200; P41-01 D2 requires a typed refusal")
	}
	if env.Error.Code != protocol.ErrPrimitiveUnsupported {
		t.Fatalf("code = %q, want %q", env.Error.Code, protocol.ErrPrimitiveUnsupported)
	}
	if env.Error.Detail["reason"] != protocol.ReasonNoBackend {
		t.Fatalf("reason = %v, want %q", env.Error.Detail["reason"], protocol.ReasonNoBackend)
	}
}
