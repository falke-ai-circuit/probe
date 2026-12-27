package main

import (
	"strings"
	"testing"
)

// TestP33_06B_ApplyDefaultsCIDR pins the supervisor/unified-config default for
// --allowed-cidr (P33-06B, design §5.2 / P33-06G N1): the probe supervisor path
// (UnifiedConfig.applyDefaults → internal/modes/server_mode.go SetAllowedCIDR)
// must carry the same tailnet-only default as the two entrypoint flags, and an
// explicitly configured list must be preserved untouched.
func TestP33_06B_ApplyDefaultsCIDR(t *testing.T) {
	t.Run("empty_default_is_tailnet_only", func(t *testing.T) {
		uc := &UnifiedConfig{Server: &ServerConfig{}}
		uc.applyDefaults()

		if got := uc.Server.AllowedCIDR; got != "100.64.0.0/10" {
			t.Fatalf("supervisor allowed_cidr default = %q, want %q", got, "100.64.0.0/10")
		}
		for _, dropped := range []string{"10.10.10.0/24", "172.16.0.0/12"} {
			if strings.Contains(uc.Server.AllowedCIDR, dropped) {
				t.Fatalf("supervisor allowed_cidr default still carries the dropped range %q: %q", dropped, uc.Server.AllowedCIDR)
			}
		}
	})

	t.Run("explicit_value_preserved", func(t *testing.T) {
		const explicit = "100.64.0.0/10,10.10.10.1/32"
		uc := &UnifiedConfig{Server: &ServerConfig{AllowedCIDR: explicit}}
		uc.applyDefaults()

		if got := uc.Server.AllowedCIDR; got != explicit {
			t.Fatalf("explicit allowed_cidr was rewritten: got %q, want %q", got, explicit)
		}
	})
}
