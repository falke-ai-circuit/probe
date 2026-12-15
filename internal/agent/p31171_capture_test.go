//go:build linux

package agent

// P31-171: capture on Windows must reach platform.Platform.CaptureDisplay
// (BitBlt) instead of being refused by the X11 geometry resolver, and headless
// Linux must stay a typed "no display" refusal.

import (
	"bytes"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"image"
	"image/png"
	"testing"

	"github.com/falke-ai-circuit/probe/internal/platform"
	"github.com/falke-ai-circuit/probe/internal/protocol"
)

type p31171Platform struct {
	platform.Platform
	calls   int
	display int
	quality int
	res     protocol.CaptureResult
	err     error
}

func (p *p31171Platform) CaptureDisplay(display, quality int) (protocol.CaptureResult, error) {
	p.calls++
	p.display, p.quality = display, quality
	return p.res, p.err
}

func p31171Pattern(w, h int) *image.RGBA {
	img := image.NewRGBA(image.Rect(0, 0, w, h))
	for y := 0; y < h; y++ {
		for x := 0; x < w; x++ {
			o := (y*w + x) * 4
			img.Pix[o] = byte(10 + x)
			img.Pix[o+1] = byte(20 + y)
			img.Pix[o+2] = byte(30 + x + y)
			img.Pix[o+3] = 255
		}
	}
	return img
}

// C1: the platform display backend is chosen without any geometry call, and
// its encoded image is decoded, hashed as pixels, and served as a real capture.
func TestP31171_PlatformCaptureUsesCaptureDisplay(t *testing.T) {
	const w, h = 8, 6
	img := p31171Pattern(w, h)
	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		t.Fatalf("encode fixture: %v", err)
	}
	plat := &p31171Platform{res: protocol.CaptureResult{
		Format:    "png",
		Width:     w,
		Height:    h,
		Data:      base64.StdEncoding.EncodeToString(buf.Bytes()),
		SizeBytes: int64(buf.Len()),
	}}
	a := &Agent{plat: plat, capturePlatform: func() bool { return true }}
	a.openDisplay = func(int) (windowProbe, error) {
		t.Fatal("platform capture must not call openContextDisplay / the X11 geometry path")
		return nil, nil
	}
	captureBaselines.reset()

	env := runCapture(t, a, `{"format":"png","quality":80}`)
	if env.Error != nil {
		t.Fatalf("capture refused: %s %s %v", env.Error.Code, env.Error.Message, env.Error.Detail)
	}
	if plat.calls != 1 {
		t.Fatalf("CaptureDisplay calls = %d, want 1", plat.calls)
	}
	res := captureResultOf(t, env)
	sum := sha256.Sum256(img.Pix)
	wantHash := "sha256:" + hex.EncodeToString(sum[:])
	if res.Hash != wantHash {
		t.Fatalf("hash = %q, want hash of decoded pixels %q", res.Hash, wantHash)
	}
	if res.Width != w || res.Height != h {
		t.Fatalf("dims = %dx%d, want %dx%d", res.Width, res.Height, w, h)
	}
	if res.Source != protocol.CaptureSourceScreenRegion {
		t.Fatalf("source = %q, want %q", res.Source, protocol.CaptureSourceScreenRegion)
	}
	if res.ContextRef.Resolved != "display::0" {
		t.Fatalf("context_ref.resolved = %q, want display::0", res.ContextRef.Resolved)
	}
	if res.Data == "" {
		t.Fatal("capture returned no image data")
	}
	raw, err := base64.StdEncoding.DecodeString(res.Data)
	if err != nil {
		t.Fatalf("result data is not base64: %v", err)
	}
	gotImg, err := png.Decode(bytes.NewReader(raw))
	if err != nil {
		t.Fatalf("result data is not PNG: %v", err)
	}
	if gotImg.Bounds().Dx() != w || gotImg.Bounds().Dy() != h {
		t.Fatalf("served image dims = %dx%d, want %dx%d", gotImg.Bounds().Dx(), gotImg.Bounds().Dy(), w, h)
	}
}

// C1 negative control: a window-scoped capture on the display-only backend is
// a typed NO_BACKEND refusal and never falls through to a whole-screen image.
func TestP31171_PlatformWindowCaptureRefused(t *testing.T) {
	plat := &p31171Platform{}
	a := &Agent{plat: plat, capturePlatform: func() bool { return true }}
	env := runCapture(t, a, `{"window":"0x1234"}`)
	if env.Error == nil {
		t.Fatal("window capture on the display backend succeeded; it has no geometry/hit-test backend")
	}
	if env.Error.Code != protocol.ErrPrimitiveUnsupported {
		t.Fatalf("code = %q, want %q", env.Error.Code, protocol.ErrPrimitiveUnsupported)
	}
	if env.Error.Detail["reason"] != protocol.ReasonNoBackend {
		t.Fatalf("reason = %v, want %q", env.Error.Detail["reason"], protocol.ReasonNoBackend)
	}
	if plat.calls != 0 {
		t.Fatalf("CaptureDisplay calls = %d, want 0 for a refused window capture", plat.calls)
	}
}

// C2: headless Linux is a named, typed refusal that says there is no display —
// not a panic, not the generic "no platform backend" answer.
func TestP31171_HeadlessLinuxCaptureIsTypedNoDisplay(t *testing.T) {
	t.Setenv("DISPLAY", "")
	t.Setenv("WAYLAND_DISPLAY", "")
	a := &Agent{}
	captureBaselines.reset()

	env := runCapture(t, a, `{}`)
	if env.Error == nil {
		t.Fatal("headless capture succeeded; there is no display to read")
	}
	if env.Error.Code != protocol.ErrPrimitiveUnsupported {
		t.Fatalf("code = %q, want %q", env.Error.Code, protocol.ErrPrimitiveUnsupported)
	}
	if env.Error.Detail["reason"] != protocol.ReasonNoBackend {
		t.Fatalf("reason = %v, want %q", env.Error.Detail["reason"], protocol.ReasonNoBackend)
	}
	if env.Error.Detail["ran"] != false {
		t.Fatalf("ran = %v, want false", env.Error.Detail["ran"])
	}
	msg := env.Error.Message
	if !containsAll(msg, "capture", "no display") {
		t.Fatalf("message = %q, want it to name capture and the missing display", msg)
	}
	if containsAll(msg, "no platform backend in this build") {
		t.Fatalf("message = %q is the generic no-backend refusal, not a no-display refusal", msg)
	}
	if len(env.Result) != 0 {
		t.Fatalf("refusal carries a result body: %s", string(env.Result))
	}
}

func containsAll(s string, subs ...string) bool {
	for _, sub := range subs {
		found := false
		for i := 0; i+len(sub) <= len(s); i++ {
			if s[i:i+len(sub)] == sub {
				found = true
				break
			}
		}
		if !found {
			return false
		}
	}
	return true
}
