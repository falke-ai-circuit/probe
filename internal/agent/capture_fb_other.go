//go:build !linux

package agent

import "github.com/falke-ai-circuit/probe/internal/protocol"

// P41-11: non-Linux hosts use their platform display backend, not the Linux
// framebuffer. These stubs keep the cross-platform capture handler buildable.

func (a *Agent) framebufferCaptureAvailable() bool { return false }

func (a *Agent) framebufferCaptureBackend(params protocol.ScreenParams) (captureSeam, protocol.UITreeContextRef, bool) {
	return nil, protocol.UITreeContextRef{}, false
}
