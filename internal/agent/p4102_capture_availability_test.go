//go:build linux

package agent

// P41-03 (D2): capture is a host capability. A headless Linux agent must not
// advertise "capture"; a display-capable agent must. The refusal stays the
// existing typed PRIMITIVE_UNSUPPORTED / noBackend envelope.

import (
	"errors"
	"testing"

	"github.com/falke-ai-circuit/probe/internal/protocol"
)

func hasCapabilityForP4102(caps []string, want string) bool {
	for _, c := range caps {
		if c == want {
			return true
		}
	}
	return false
}

func TestP41_02_CaptureAvailability(t *testing.T) {
	t.Run("display seam available", func(t *testing.T) {
		t.Setenv("DISPLAY", ":0")
		f := &fakeCapture{frame: testPattern()}
		a := captureAgent(f)
		if !hasCapabilityForP4102(a.advertisedCapabilities(), "capture") {
			t.Fatalf("capabilities = %v, want capture when the display seam opens", a.advertisedCapabilities())
		}
		env := runCapture(t, a, `{}`)
		if env.Error != nil {
			t.Fatalf("capture refused with an open display seam: %s %s", env.Error.Code, env.Error.Message)
		}
		if res := captureResultOf(t, env); res.Width != 4 || res.Height != 3 {
			t.Fatalf("frame = %dx%d, want 4x3", res.Width, res.Height)
		}
	})

	t.Run("display seam unavailable", func(t *testing.T) {
		t.Setenv("DISPLAY", ":99")
		a := &Agent{}
		a.openDisplay = func(int) (windowProbe, error) { return nil, errors.New("no X display") }
		a.captureFB = func() bool { return false }
		if hasCapabilityForP4102(a.advertisedCapabilities(), "capture") {
			t.Fatalf("capabilities = %v, want capture absent when the display seam is unavailable", a.advertisedCapabilities())
		}
		env := runCapture(t, a, `{}`)
		if env.Error == nil {
			t.Fatal("headless capture succeeded; want typed refusal")
		}
		if env.Error.Code != protocol.ErrPrimitiveUnsupported {
			t.Fatalf("code = %q, want %q", env.Error.Code, protocol.ErrPrimitiveUnsupported)
		}
		if env.Error.Detail["reason"] != protocol.ReasonNoBackend {
			t.Fatalf("reason = %v, want %q", env.Error.Detail["reason"], protocol.ReasonNoBackend)
		}
	})

	t.Run("display-capable platform keeps capture", func(t *testing.T) {
		a := &Agent{plat: &p31171Platform{}, capturePlatform: func() bool { return true }}
		if !hasCapabilityForP4102(a.advertisedCapabilities(), "capture") {
			t.Fatalf("capabilities = %v, want capture for a display-capable platform", a.advertisedCapabilities())
		}
	})
}
