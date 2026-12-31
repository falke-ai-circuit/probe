//go:build linux

package agent

// P41-11: headless Linux capture backend.
//
// A headless Linux host (Proxmox console, DietPi NAS) has no X11 display, but
// its kernel console is a real display device: /dev/fb0. Reading the
// framebuffer gives a truthful screen frame on those hosts instead of a
// permanent "no X11 display" refusal. The backend is pure Go (no shelling out
// to scrot/import) and reads geometry from sysfs so it works on amd64 and
// arm64 without ioctl struct layout assumptions. Unsupported pixel formats are
// refused as decode errors, never reported as a 0x0 success.

import (
	"encoding/binary"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/falke-ai-circuit/probe/internal/protocol"
)

var (
	fbDevicePath = "/dev/fb0"
	fbSysfsDir   = "/sys/class/graphics"
)

// fbCaptureSeam is the captureSeam implementation for a Linux framebuffer.
type fbCaptureSeam struct {
	path   string
	file   *os.File
	w, h   int
	stride int
	bpp    int
}

// framebufferCaptureAvailable reports whether this agent can actually read a
// console framebuffer. Tests may override it with Agent.captureFB.
func (a *Agent) framebufferCaptureAvailable() bool {
	if a.captureFB != nil {
		return a.captureFB()
	}
	seam, err := openFramebufferDevice(fbDevicePath, fbSysfsDir)
	if err != nil {
		return false
	}
	_ = seam.Close()
	return true
}

// framebufferCaptureBackend opens the framebuffer for one capture request. It
// returns ok=false when the kernel console is not readable; the caller then
// keeps the X11 refusal so a host with neither backend stays honest.
func (a *Agent) framebufferCaptureBackend(params protocol.ScreenParams) (captureSeam, protocol.UITreeContextRef, bool) {
	seam, err := openFramebufferDevice(fbDevicePath, fbSysfsDir)
	if err != nil {
		return nil, protocol.UITreeContextRef{}, false
	}
	requested := ""
	if params.Context != nil {
		requested = *params.Context
	}
	ref := protocol.UITreeContextRef{
		Requested: requested,
		Resolved:  "framebuffer::" + fbDevicePath,
		Kind:      "display",
		Source:    "agent_default",
	}
	return seam, ref, true
}

// openFramebufferDevice opens path and validates the sysfs geometry under
// sysfsRoot. The file is kept open for the lifetime of the seam so one
// capture sees one consistent screen configuration.
func openFramebufferDevice(path, sysfsRoot string) (*fbCaptureSeam, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	name := filepath.Base(path)
	base := filepath.Join(sysfsRoot, name)

	vs, err := os.ReadFile(filepath.Join(base, "virtual_size"))
	if err != nil {
		_ = f.Close()
		return nil, fmt.Errorf("read %s/virtual_size: %w", base, err)
	}
	parts := strings.Split(strings.TrimSpace(string(vs)), ",")
	if len(parts) != 2 {
		_ = f.Close()
		return nil, fmt.Errorf("virtual_size %q is not WIDTH,HEIGHT", string(vs))
	}
	w, err1 := strconv.Atoi(strings.TrimSpace(parts[0]))
	h, err2 := strconv.Atoi(strings.TrimSpace(parts[1]))
	if err1 != nil || err2 != nil || w <= 0 || h <= 0 {
		_ = f.Close()
		return nil, fmt.Errorf("virtual_size %q is not usable", string(vs))
	}
	stride, err := readSysfsInt(filepath.Join(base, "stride"))
	if err != nil {
		_ = f.Close()
		return nil, err
	}
	bpp, err := readSysfsInt(filepath.Join(base, "bits_per_pixel"))
	if err != nil {
		_ = f.Close()
		return nil, err
	}
	if bpp != 16 && bpp != 32 {
		_ = f.Close()
		return nil, fmt.Errorf("%s bits_per_pixel=%d: this build decodes 16 and 32 bpp only", path, bpp)
	}
	rowBytes := w * (bpp / 8)
	if stride < rowBytes {
		_ = f.Close()
		return nil, fmt.Errorf("stride %d is smaller than row width %d", stride, rowBytes)
	}
	if px := w * h; px > protocol.CaptureMaxPixels {
		_ = f.Close()
		return nil, &captureTooLargeError{Px: px}
	}
	return &fbCaptureSeam{path: path, file: f, w: w, h: h, stride: stride, bpp: bpp}, nil
}

func readSysfsInt(path string) (int, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return 0, err
	}
	n, err := strconv.Atoi(strings.TrimSpace(string(raw)))
	if err != nil || n <= 0 {
		return 0, fmt.Errorf("%s value %q is not a positive integer", path, string(raw))
	}
	return n, nil
}

func (s *fbCaptureSeam) Close() error {
	if s.file == nil {
		return nil
	}
	return s.file.Close()
}

// Capture implements captureSeam. The framebuffer has no window geometry, so
// window capture is refused rather than silently returning the whole screen;
// screen and region captures are real pixels from /dev/fb0.
func (s *fbCaptureSeam) Capture(plan capturePlan) (*captureFrame, error) {
	if plan.Kind == "window" {
		return nil, &capturePlatformError{Backend: "framebuffer",
			Err: fmt.Errorf("window capture needs an X11 geometry backend; the framebuffer backend captures the screen only")}
	}
	raw := make([]byte, s.stride*s.h)
	if _, err := io.ReadFull(io.NewSectionReader(s.file, 0, int64(len(raw))), raw); err != nil {
		return nil, &capturePlatformError{Backend: "framebuffer", Err: fmt.Errorf("read %s: %w", s.path, err)}
	}
	frame := &captureFrame{Pix: make([]byte, s.w*s.h*4), W: s.w, H: s.h, Source: protocol.CaptureSourceScreenRegion}
	switch s.bpp {
	case 32:
		for y := 0; y < s.h; y++ {
			row := raw[y*s.stride:]
			dst := frame.Pix[y*s.w*4:]
			for x := 0; x < s.w; x++ {
				// Console framebuffers are little-endian BGRX.
				b := row[x*4+0]
				g := row[x*4+1]
				r := row[x*4+2]
				dst[x*4+0], dst[x*4+1], dst[x*4+2], dst[x*4+3] = r, g, b, 0xff
			}
		}
	case 16:
		for y := 0; y < s.h; y++ {
			row := raw[y*s.stride:]
			dst := frame.Pix[y*s.w*4:]
			for x := 0; x < s.w; x++ {
				v := binary.LittleEndian.Uint16(row[x*2:])
				r5 := (v >> 11) & 0x1f
				g6 := (v >> 5) & 0x3f
				b5 := v & 0x1f
				r := (r5 << 3) | (r5 >> 2)
				g := (g6 << 2) | (g6 >> 4)
				b := (b5 << 3) | (b5 >> 2)
				dst[x*4+0], dst[x*4+1], dst[x*4+2], dst[x*4+3] = byte(r), byte(g), byte(b), 0xff
			}
		}
	default:
		return nil, &captureDecodeError{Backend: "framebuffer", Err: fmt.Errorf("unsupported %d bpp framebuffer", s.bpp)}
	}
	if plan.Kind == "region" {
		return cropCaptureFrame(frame, plan.Rect)
	}
	return frame, nil
}
