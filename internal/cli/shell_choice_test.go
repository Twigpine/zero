package cli

import (
	"testing"

	"github.com/Twigpine/zero/internal/config"
)

// The shell tools start with the shell that works in the sandbox. Without the
// sandbox they get the user's own one, which can be a different one on Windows.
func TestMatchShellToSandbox(t *testing.T) {
	on, off := true, false
	for _, tt := range []struct {
		name    string
		enabled *bool
		change  bool
	}{
		{"not configured", nil, false},
		{"on", &on, false},
		{"off", &off, true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			registry := newCoreRegistry(t.TempDir())
			before := registry.Snapshot().Generation
			matchShellToSandbox(registry, config.SandboxConfig{Enabled: tt.enabled})
			if changed := registry.Snapshot().Generation != before; changed != tt.change {
				t.Fatalf("the shell tools were replaced: %v, want %v", changed, tt.change)
			}
		})
	}
}
