//go:build linux

package agent

// P41-15: Wayland screencopy backend.
//
// A wlroots seat (labwc) renders into its Wayland output, not into its
// rootless Xwayland root or the legacy /dev/fb0 console buffer. Reading the
// framebuffer on that seat succeeds with a 1920x1080 all-zero image, which is
// indistinguishable from a real blank screen and violates P41-01 D2 ("never a
// 200 with empty pixels"). When a Wayland socket is reachable, take the frame
// from the compositor through grim instead of falling through to X11/fb0.
//
// Window capture still needs X11 geometry and is not routed through this
// screen-only backend. The agent service may start without XDG_RUNTIME_DIR /
// WAYLAND_DISPLAY (as the DietPi seat does), so the session is discovered from
// the user's runtime directory when those variables are absent.

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/falke-ai-circuit/probe/internal/protocol"
)

const waylandCaptureTimeout = 15 * time.Second

// waylandCaptureSeam runs grim for one capture request. Environ is built at
// seam construction so the child sees the discovered socket even when the
// agent process itself was started without WAYLAND_DISPLAY.
type waylandCaptureSeam struct {
	grimPath string
	env      []string
	display  string
}

func (s *waylandCaptureSeam) Close() error { return nil }

func (s *waylandCaptureSeam) Capture(plan capturePlan) (*captureFrame, error) {
	if plan.Kind == "window" {
		return nil, &capturePlatformError{Backend: "wayland",
			Err: fmt.Errorf("window capture needs an X11 geometry backend; the Wayland backend captures the screen only")}
	}
	ctx, cancel := context.WithTimeout(context.Background(), waylandCaptureTimeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, s.grimPath, "-")
	cmd.Env = s.env
	var out, errb bytes.Buffer
	cmd.Stdout = &out
	cmd.Stderr = &errb
	if err := cmd.Run(); err != nil {
		msg := strings.TrimSpace(errb.String())
		if msg != "" {
			return nil, &capturePlatformError{Backend: "wayland", Err: fmt.Errorf("grim: %v: %s", err, msg)}
		}
		return nil, &capturePlatformError{Backend: "wayland", Err: fmt.Errorf("grim: %w", err)}
	}
	frame, derr := decodeEncodedCapture("wayland", out.Bytes())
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

// waylandCaptureAvailable reports whether this host has a reachable Wayland
// compositor and the grim screencopy client. It is used by the capability
// probe so a Wayland-only seat advertises capture truthfully.
func (a *Agent) waylandCaptureAvailable() bool {
	_, _, ok := waylandSession()
	return ok
}

// waylandCaptureBackend builds the seam for a default screen/region request.
// Explicit contexts and window captures stay on the X11/geometry path.
func (a *Agent) waylandCaptureBackend(params protocol.ScreenParams, kind string) (captureSeam, protocol.UITreeContextRef, bool) {
	requested := ""
	if params.Context != nil {
		requested = *params.Context
	}
	ref := protocol.UITreeContextRef{Requested: requested, Kind: "display", Source: "agent_default"}
	if params.Context != nil || kind == "window" {
		return nil, ref, false
	}
	runtimeDir, display, ok := waylandSession()
	if !ok {
		return nil, ref, false
	}
	grim, err := exec.LookPath("grim")
	if err != nil {
		return nil, ref, false
	}
	ref.Resolved = "wayland::" + display
	return &waylandCaptureSeam{
		grimPath: grim,
		env:      waylandChildEnv(runtimeDir, display),
		display:  display,
	}, ref, true
}

// waylandSession resolves the Wayland socket and grim executable. The agent
// service may not inherit the operator's XDG_RUNTIME_DIR or WAYLAND_DISPLAY,
// so fall back to the uid runtime directory and the first wayland-* socket.
func waylandSession() (runtimeDir, display string, ok bool) {
	runtimeDir = strings.TrimSpace(os.Getenv("XDG_RUNTIME_DIR"))
	if runtimeDir == "" {
		runtimeDir = fmt.Sprintf("/run/user/%d", os.Getuid())
	}
	display = strings.TrimSpace(os.Getenv("WAYLAND_DISPLAY"))
	if display == "" {
		name, found := firstWaylandSocket(runtimeDir)
		if !found {
			return "", "", false
		}
		display = name
	}
	if filepath.IsAbs(display) {
		if !isUnixSocket(display) {
			return "", "", false
		}
	} else if !isUnixSocket(filepath.Join(runtimeDir, display)) {
		return "", "", false
	}
	if _, err := exec.LookPath("grim"); err != nil {
		return "", "", false
	}
	return runtimeDir, display, true
}

func firstWaylandSocket(dir string) (string, bool) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return "", false
	}
	var names []string
	for _, e := range entries {
		if !strings.HasPrefix(e.Name(), "wayland-") {
			continue
		}
		info, err := e.Info()
		if err != nil {
			continue
		}
		if info.Mode()&os.ModeSocket != 0 {
			names = append(names, e.Name())
		}
	}
	if len(names) == 0 {
		return "", false
	}
	sort.Strings(names)
	return names[0], true
}

func isUnixSocket(path string) bool {
	info, err := os.Stat(path)
	return err == nil && info.Mode()&os.ModeSocket != 0
}

func waylandChildEnv(runtimeDir, display string) []string {
	overrides := map[string]string{
		"XDG_RUNTIME_DIR": runtimeDir,
		"WAYLAND_DISPLAY": display,
	}
	env := make([]string, 0, len(os.Environ())+len(overrides))
	for _, kv := range os.Environ() {
		key := kv
		if i := strings.IndexByte(kv, '='); i >= 0 {
			key = kv[:i]
		}
		if _, replaced := overrides[key]; replaced {
			continue
		}
		env = append(env, kv)
	}
	for k, v := range overrides {
		env = append(env, k+"="+v)
	}
	return env
}
