//go:build windows

package execution

import (
	"context"
	"os/exec"
	"testing"

	"golang.org/x/sys/windows"
)

// TestStartingACommandDoesNotListEveryThread keeps the slow way of resuming a
// command for systems where the fast one fails.
func TestStartingACommandDoesNotListEveryThread(t *testing.T) {
	fast, slow := resumeProcess, resumeProcessThread
	t.Cleanup(func() { resumeProcess, resumeProcessThread = fast, slow })
	listed := 0
	resumeProcessThread = func(pid uint32) error { listed++; return slow(pid) }
	run := func() {
		t.Helper()
		if err := RunCommand(context.Background(), exec.Command("cmd.exe", "/c", "exit 0")); err != nil {
			t.Fatalf("RunCommand: %v", err)
		}
	}

	run()
	if listed != 0 {
		t.Fatalf("the threads of all processes were listed %d times to start one command", listed)
	}
	resumeProcess = func(windows.Handle) error { return windows.ERROR_PROC_NOT_FOUND }
	run()
	if listed != 1 {
		t.Fatalf("the fallback ran %d times, want once", listed)
	}
}

// TestStoppingAnEndedCommandLeavesOtherHandlesAlone covers a stop that arrives
// while the command ends. Windows reuses handle numbers, so a closed job must
// never be used again.
func TestStoppingAnEndedCommandLeavesOtherHandlesAlone(t *testing.T) {
	command := exec.CommandContext(t.Context(), "cmd.exe", "/c", "exit 0")
	kill, release, err := startProcessTree(command)
	if err != nil {
		t.Fatalf("startProcessTree: %v", err)
	}
	if err := command.Wait(); err != nil {
		t.Fatalf("Wait: %v", err)
	}
	release()
	if err := kill(command.Process.Pid); err != nil {
		t.Fatalf("the released job was used again: %v", err)
	}
}
