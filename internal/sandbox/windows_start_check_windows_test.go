//go:build windows

package sandbox

import (
	"context"
	"os/exec"
	"path/filepath"
	"testing"
	"time"
)

func TestStartsInWindowsSandbox(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	cmd, err := exec.LookPath("cmd.exe")
	if err != nil {
		t.Fatal(err)
	}
	for _, tt := range []struct {
		name string
		path string
		args []string
		want bool
	}{
		{"exits with 0", cmd, []string{"/c", "exit 0"}, true},
		{"exits with 3", cmd, []string{"/c", "exit 3"}, false},
		{"may not write here", cmd, []string{"/c", "type nul>" + filepath.Join(t.TempDir(), "new.txt")}, false},
		{"does not exist", filepath.Join(t.TempDir(), "missing.exe"), nil, false},
	} {
		t.Run(tt.name, func(t *testing.T) {
			got, err := StartsInWindowsSandbox(ctx, tt.path, tt.args...)
			if err != nil {
				t.Fatal(err)
			}
			if got != tt.want {
				t.Fatalf("StartsInWindowsSandbox = %v, want %v", got, tt.want)
			}
		})
	}
}
