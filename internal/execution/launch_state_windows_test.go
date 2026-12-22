//go:build windows

package execution

import (
	"context"
	"testing"

	"golang.org/x/sys/windows"
)

// RunCommand creates the process suspended and kills it if it cannot be put in
// its job. exec.Cmd.Process is set by then, but the command never ran.
func TestLaunchStateOfAProcessKilledWhileSuspended(t *testing.T) {
	original := assignCommandProcessToJob
	assignCommandProcessToJob = func(windows.Handle, windows.Handle) error { return windows.ERROR_ACCESS_DENIED }
	t.Cleanup(func() { assignCommandProcessToJob = original })

	result := captured(t, context.Background(), &launchStatePreparer{script: "echo ran"})
	if result.Err == nil || result.Stdout != "" {
		t.Fatalf("SETUP INVALID: the command ran: output %q, error %v", result.Stdout, result.Err)
	}
	if result.Outcome.Launched {
		t.Error("a process killed before it was resumed was recorded as launched")
	}
	if got := result.Outcome.AppliedEnforcementNotices(); len(got) != 0 {
		t.Errorf("an enforcement trade was claimed for a command that never ran: %#v", got)
	}
}
