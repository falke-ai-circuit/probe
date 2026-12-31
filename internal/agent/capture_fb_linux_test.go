//go:build linux

package agent

// P41-11: framebuffer backend acceptance.
// - 32bpp BGRX and 16bpp RGB565 pixels decode to RGBA8 with expected geometry.
// - a readable /dev/fb0 keeps capture in the advertised capability list and
//   makes handleCapture return real pixels with no X11 display;
// - no X11 and no readable framebuffer means capture is not advertised (the
//   server then refuses with the typed 409 CAPABILITY_MISSING).

import (
	"encoding/binary"
	"errors"
	"os"
	"path/filepath"
	"strconv"
	"testing"

	"github.com/falke-ai-circuit/probe/internal/protocol"
)

func makeFakeFB(t *testing.T, w, h, stride, bpp int, raw []byte) (dev, sysroot string) {
	t.Helper()
	root := t.TempDir()
	sysroot = filepath.Join(root, "graphics")
	fbdir := filepath.Join(sysroot, "fb0")
	if err := os.MkdirAll(fbdir, 0o755); err != nil {
		t.Fatal(err)
	}
	dev = filepath.Join(root, "fb0")
	if err := os.WriteFile(dev, raw, 0o600); err != nil {
		t.Fatal(err)
	}
	write := func(name, val string) {
		if err := os.WriteFile(filepath.Join(fbdir, name), []byte(val), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	write("virtual_size", strconv.Itoa(w)+","+strconv.Itoa(h))
	write("stride", strconv.Itoa(stride))
	write("bits_per_pixel", strconv.Itoa(bpp))
	return dev, sysroot
}

func TestP4111_FramebufferDecode32BPP(t *testing.T) {
	raw := []byte{
		1, 2, 3, 255, 10, 20, 30, 255,
		40, 50, 60, 255, 70, 80, 90, 255,
	}
	dev, sysroot := makeFakeFB(t, 2, 2, 8, 32, raw)
	seam, err := openFramebufferDevice(dev, sysroot)
	if err != nil {
		t.Fatal(err)
	}
	defer seam.Close()
	f, err := seam.Capture(capturePlan{Kind: "screen"})
	if err != nil {
		t.Fatal(err)
	}
	if f.W != 2 || f.H != 2 {
		t.Fatalf("frame = %dx%d, want 2x2", f.W, f.H)
	}
	want := []byte{3, 2, 1, 255, 30, 20, 10, 255, 60, 50, 40, 255, 90, 80, 70, 255}
	for i := range want {
		if f.Pix[i] != want[i] {
			t.Fatalf("pixel byte %d = %d, want %d", i, f.Pix[i], want[i])
		}
	}
}

func TestP4111_FramebufferDecode16BPP(t *testing.T) {
	// RGB565: red = 0xf800, green = 0x07e0, blue = 0x001f, white = 0xffff.
	raw := make([]byte, 8)
	binary.LittleEndian.PutUint16(raw[0:], 0xf800)
	binary.LittleEndian.PutUint16(raw[2:], 0x07e0)
	binary.LittleEndian.PutUint16(raw[4:], 0x001f)
	binary.LittleEndian.PutUint16(raw[6:], 0xffff)
	dev, sysroot := makeFakeFB(t, 2, 2, 4, 16, raw)
	seam, err := openFramebufferDevice(dev, sysroot)
	if err != nil {
		t.Fatal(err)
	}
	defer seam.Close()
	f, err := seam.Capture(capturePlan{Kind: "screen"})
	if err != nil {
		t.Fatal(err)
	}
	want := []byte{255, 0, 0, 255, 0, 255, 0, 255, 0, 0, 255, 255, 255, 255, 255, 255}
	for i := range want {
		if f.Pix[i] != want[i] {
			t.Fatalf("pixel byte %d = %d, want %d", i, f.Pix[i], want[i])
		}
	}
}

func TestP4111_HeadlessFramebufferCaptureAndCapability(t *testing.T) {
	raw := []byte{1, 2, 3, 255, 4, 5, 6, 255, 7, 8, 9, 255, 10, 11, 12, 255}
	dev, sysroot := makeFakeFB(t, 2, 2, 8, 32, raw)
	oldDev, oldSys := fbDevicePath, fbSysfsDir
	fbDevicePath, fbSysfsDir = dev, sysroot
	defer func() { fbDevicePath, fbSysfsDir = oldDev, oldSys }()

	t.Setenv("DISPLAY", "")
	a := &Agent{captureFB: func() bool { return true }}
	a.openDisplay = func(int) (windowProbe, error) { return nil, errors.New("no X display") }
	if !hasCapabilityForP4102(a.advertisedCapabilities(), "capture") {
		t.Fatalf("capabilities = %v, want capture with readable framebuffer", a.advertisedCapabilities())
	}
	env := runCapture(t, a, `{}`)
	if env.Error != nil {
		t.Fatalf("headless framebuffer capture refused: %s %s", env.Error.Code, env.Error.Message)
	}
	res := captureResultOf(t, env)
	if res.Width != 2 || res.Height != 2 {
		t.Fatalf("result = %dx%d, want 2x2", res.Width, res.Height)
	}
	if res.Source != protocol.CaptureSourceScreenRegion {
		t.Fatalf("source = %q, want %q", res.Source, protocol.CaptureSourceScreenRegion)
	}
}

func TestP4111_NoDisplayNoFramebufferDropsCapture(t *testing.T) {
	t.Setenv("DISPLAY", "")
	oldDev, oldSys := fbDevicePath, fbSysfsDir
	fbDevicePath, fbSysfsDir = filepath.Join(t.TempDir(), "missing"), t.TempDir()
	defer func() { fbDevicePath, fbSysfsDir = oldDev, oldSys }()
	a := &Agent{captureFB: func() bool { return false }}
	a.openDisplay = func(int) (windowProbe, error) { return nil, errors.New("no X display") }
	if hasCapabilityForP4102(a.advertisedCapabilities(), "capture") {
		t.Fatalf("capabilities = %v, want capture absent with no display and no framebuffer", a.advertisedCapabilities())
	}
}
