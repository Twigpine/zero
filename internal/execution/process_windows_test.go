//go:build windows

package execution

import (
	"context"
	"errors"
	"os/exec"
	"strings"
	"testing"
	"time"
)

func TestKillProcessTreeRetainsTreeErrorWhenRootFallbackSucceeds(t *testing.T) {
	treeErr := errors.New("taskkill failed")
	err := killProcessTree(42, func(int) error { return treeErr }, func(int) error { return nil })
	if !errors.Is(err, treeErr) {
		t.Fatalf("killProcessTree error = %v, want tree error", err)
	}
	if !strings.Contains(err.Error(), "root process killed directly") {
		t.Fatalf("killProcessTree error = %q, want fallback context", err)
	}
}

func TestKillProcessTreeJoinsTreeAndRootErrors(t *testing.T) {
	treeErr := errors.New("taskkill failed")
	rootErr := errors.New("root kill failed")
	err := killProcessTree(42, func(int) error { return treeErr }, func(int) error { return rootErr })
	if !errors.Is(err, treeErr) || !errors.Is(err, rootErr) {
		t.Fatalf("killProcessTree error = %v, want both failures", err)
	}
}

func TestRunWithinEndsAProgramThatDoesNotFinish(t *testing.T) {
	ping, err := exec.LookPath("ping.exe")
	if err != nil {
		t.Skip(err)
	}
	started := time.Now()
	err = runWithin(300*time.Millisecond, ping, "-n", "60", "127.0.0.1")
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("runWithin = %v, want a deadline error", err)
	}
	if took := time.Since(started); took > 30*time.Second {
		t.Fatalf("runWithin came back after %s", took)
	}
}
