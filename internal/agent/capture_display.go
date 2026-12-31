//go:build linux || darwin || windows

package agent

// Platform display capture backend for non-X11 hosts.
//
// Windows has a working GDI display capture (platform_windows.go
// CaptureDisplay -> BitBlt) and darwin has screencapture. Neither needs an X11
// connection or a geometry/hit-test backend, so routing capture through
// openContextDisplay (the X11 geometry resolver) refused before the platform
// capture was ever reached. This seam reads screen pixels from
// platform.Platform.CaptureDisplay and normalises them into the §10
// captureFrame the handler hashes and re-encodes.

import (
	"bytes"
	"encoding/base64"
	"fmt"
	"image"
	"image/draw"
	"runtime"

	"github.com/falke-ai-circuit/probe/internal/platform"
	"github.com/falke-ai-circuit/probe/internal/protocol"
)

// usesPlatformDisplayCapture answers which screen-capture backend this build
// uses. Linux reads through the same X11 connection its tree/geometry path
// uses; every other platform has no X11 and uses the platform display capture.
func (a *Agent) usesPlatformDisplayCapture() bool {
	if a.capturePlatform != nil {
		return a.capturePlatform()
	}
	return runtime.GOOS != "linux"
}

// captureAvailable reports whether this host can actually produce a capture
// frame. P41-03: the advertised capability list must be per-client truth, not
// a static build claim — a headless Linux box has no X11 display to read and
// must not advertise "capture" only for the server's gate to dispatch a call
// that is refused every time. The probe is the same display-open path the
// capture handler uses; the platform path is available when the platform
// backend exists.
func (a *Agent) captureAvailable() bool {
	if a.usesPlatformDisplayCapture() {
		return a.plat != nil
	}
	// P41-15: a Wayland seat renders into the compositor's output, not the
	// rootless Xwayland root or the legacy /dev/fb0 console buffer. Probe it
	// before X11/fb0 so the capability list reflects the backend the handler
	// will actually use.
	if a.waylandCaptureAvailable() {
		return true
	}
	probe, _, refusal := a.openContextDisplay(protocol.Envelope{}, "capture", nil, "")
	if refusal == nil && probe != nil {
		_ = probe.Close()
		return true
	}
	// P41-11: a headless Linux host may still have a usable console
	// framebuffer. Advertise capture when that backend can produce a frame;
	// hosts with neither X11 nor /dev/fb0 drop capture and get the 409 gate.
	return a.framebufferCaptureAvailable()
}

// platformCaptureSeam adapts Platform.CaptureDisplay to captureSeam.
type platformCaptureSeam struct {
	plat    platform.Platform
	display int
	quality int
}

func (s *platformCaptureSeam) Capture(plan capturePlan) (*captureFrame, error) {
	if plan.Kind == "window" {
		return nil, &capturePlatformError{Backend: "platform",
			Err: fmt.Errorf("window capture needs a geometry/hit-test backend; the display backend captures the screen only")}
	}
	res, err := s.plat.CaptureDisplay(s.display, s.quality)
	if err != nil {
		return nil, &capturePlatformError{Backend: "platform", Err: err}
	}
	frame, derr := decodePlatformCapture(res)
	if derr != nil {
		return nil, derr
	}
	if plan.Kind == "region" {
		cropped, cerr := cropCaptureFrame(frame, plan.Rect)
		if cerr != nil {
			return nil, cerr
		}
		frame = cropped
	}
	return frame, nil
}

func (s *platformCaptureSeam) Close() error { return nil }

// platformCaptureBackend builds the non-X11 capture seam and its context echo.
// Window capture is not offered: this platform has no geometry/hit-test
// backend, and a full-screen read would silently be a different surface than
// the window the caller named.
func (a *Agent) platformCaptureBackend(env protocol.Envelope, params protocol.ScreenParams, kind string) (captureSeam, protocol.UITreeContextRef, *protocol.Envelope) {
	requested := ""
	if params.Context != nil {
		requested = *params.Context
	}
	ref := protocol.UITreeContextRef{
		Requested: requested,
		Resolved:  fmt.Sprintf("display::%d", params.Display),
		Kind:      "display",
		Source:    "agent_default",
	}
	if kind == "window" {
		en := protocol.NewErrorDetail(env.ID, protocol.ErrPrimitiveUnsupported,
			"capture: window capture needs a geometry/hit-test backend on this platform; the display backend captures the screen only",
			map[string]interface{}{
				"reason":  protocol.ReasonNoBackend,
				"context": requested,
				"window":  params.Window,
				"ran":     false,
			})
		return nil, ref, &en
	}
	if a.plat == nil {
		en := noBackend(env, "capture")
		return nil, ref, &en
	}
	return &platformCaptureSeam{plat: a.plat, display: params.Display, quality: params.Quality}, ref, nil
}

// decodePlatformCapture turns the encoded image a platform backend returned
// into the RGBA8, stride-normalised frame §10 hashes. A backend that returns
// bytes its own decoder cannot read is a decode error, never a 0x0 success.
func decodePlatformCapture(res protocol.CaptureResult) (*captureFrame, error) {
	raw, err := base64.StdEncoding.DecodeString(res.Data)
	if err != nil {
		return nil, &captureDecodeError{Backend: "platform", Err: fmt.Errorf("base64: %w", err)}
	}
	return decodeEncodedCapture("platform", raw)
}

// decodeEncodedCapture turns encoded image bytes (grim PNG, platform capture
// output) into the RGBA8, stride-normalised frame §10 hashes. Each backend
// names itself in a decode error rather than pretending the bytes were X11.
func decodeEncodedCapture(backend string, raw []byte) (*captureFrame, error) {
	img, _, err := image.Decode(bytes.NewReader(raw))
	if err != nil {
		return nil, &captureDecodeError{Backend: backend, Err: fmt.Errorf("decode: %w", err)}
	}
	bounds := img.Bounds()
	w, h := bounds.Dx(), bounds.Dy()
	if w <= 0 || h <= 0 {
		return nil, &captureDecodeError{Backend: backend, Err: fmt.Errorf("decoded a %dx%d image", w, h)}
	}
	if px := w * h; px > protocol.CaptureMaxPixels {
		return nil, &captureTooLargeError{Px: px}
	}
	dst := image.NewRGBA(image.Rect(0, 0, w, h))
	draw.Draw(dst, dst.Bounds(), img, bounds.Min, draw.Src)
	return &captureFrame{
		Pix:    append([]byte(nil), dst.Pix...),
		W:      w,
		H:      h,
		Source: protocol.CaptureSourceScreenRegion,
	}, nil
}

// cropCaptureFrame lifts a region out of a full-screen frame. Out-of-bounds
// rectangles are refused rather than clamped: a clamped image would answer a
// different region than the caller asked for.
func cropCaptureFrame(f *captureFrame, r protocol.Rect) (*captureFrame, error) {
	if r.X < 0 || r.Y < 0 || r.W <= 0 || r.H <= 0 || r.X+r.W > f.W || r.Y+r.H > f.H {
		return nil, &captureDecodeError{Backend: "platform",
			Err: fmt.Errorf("region %d,%d %dx%d is outside the %dx%d screen", r.X, r.Y, r.W, r.H, f.W, f.H)}
	}
	pix := make([]byte, r.W*r.H*4)
	for y := 0; y < r.H; y++ {
		src := ((r.Y+y)*f.W + r.X) * 4
		dst := y * r.W * 4
		copy(pix[dst:dst+r.W*4], f.Pix[src:src+r.W*4])
	}
	return &captureFrame{Pix: pix, W: r.W, H: r.H, Source: f.Source}, nil
}
