//go:build windows

package execution

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"testing"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"
)

func TestRunCommandFailsBeforeDescendantCanEscapeWhenJobAssignmentFails(t *testing.T) {
	switch os.Getenv("ZERO_ASSIGNMENT_FAILURE_TREE_HELPER") {
	case "root":
		child := exec.Command(os.Args[0], "-test.run=^TestRunCommandFailsBeforeDescendantCanEscapeWhenJobAssignmentFails$")
		child.Env = append(os.Environ(),
			"ZERO_ASSIGNMENT_FAILURE_TREE_HELPER=child",
			"ZERO_ASSIGNMENT_FAILURE_TREE_STOP_FILE="+os.Getenv("ZERO_ASSIGNMENT_FAILURE_TREE_STOP_FILE"),
		)
		child.Stdout = os.Stdout
		child.Stderr = os.Stderr
		if err := child.Start(); err != nil {
			os.Exit(2)
		}
		if err := os.WriteFile(os.Getenv("ZERO_ASSIGNMENT_FAILURE_TREE_PID_FILE"), []byte(strconv.Itoa(child.Process.Pid)), 0o600); err != nil {
			_ = os.WriteFile(os.Getenv("ZERO_ASSIGNMENT_FAILURE_TREE_STOP_FILE"), nil, 0o600)
			_ = child.Wait()
			os.Exit(3)
		}
		return
	case "child":
		waitForCommandTreeStop(os.Getenv("ZERO_ASSIGNMENT_FAILURE_TREE_STOP_FILE"), 30*time.Second)
		return
	}

	root := t.TempDir()
	stopFile := filepath.Join(root, "stop")
	originalAssign := assignCommandProcessToJob
	commandOwner := ownHelperHandle(t, stopFile)
	// Observe the root at the assignment seam itself. A root that had already
	// been resumed would usually still be killed before it could spawn, so the
	// PID-file check below cannot tell the two orders apart.
	var suspendedAtAssignment bool
	var suspendCheckErr error
	assignCommandProcessToJob = func(_ windows.Handle, process windows.Handle) error {
		if err := commandOwner.retain(process); err != nil {
			return err
		}
		suspendedAtAssignment, suspendCheckErr = processThreadSuspended(process)
		return windows.ERROR_ACCESS_DENIED
	}
	t.Cleanup(func() { assignCommandProcessToJob = originalAssign })

	pidFile := filepath.Join(root, "child.pid")
	escapedChild := ownHelperProcess(t, pidFile, stopFile)
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	command := exec.CommandContext(ctx, os.Args[0], "-test.run=^TestRunCommandFailsBeforeDescendantCanEscapeWhenJobAssignmentFails$")
	command.Env = append(os.Environ(),
		"ZERO_ASSIGNMENT_FAILURE_TREE_HELPER=root",
		"ZERO_ASSIGNMENT_FAILURE_TREE_PID_FILE="+pidFile,
		"ZERO_ASSIGNMENT_FAILURE_TREE_STOP_FILE="+stopFile,
	)
	err := waitForRunCommand(t, runCommandAsync(ctx, command), 4*time.Second)
	if !errors.Is(err, windows.ERROR_ACCESS_DENIED) {
		t.Fatalf("RunCommand error = %v, want ERROR_ACCESS_DENIED", err)
	}
	if suspendCheckErr != nil || !suspendedAtAssignment {
		t.Fatalf("command was not suspended when job assignment ran: suspended = %t, check error = %v", suspendedAtAssignment, suspendCheckErr)
	}
	if command.ProcessState == nil || !command.ProcessState.Exited() {
		t.Fatalf("suspended command was not killed and reaped: state = %v", command.ProcessState)
	}
	observed, observeErr := escapedChild.observeReady()
	_, statErr := os.Stat(pidFile)
	if observeErr != nil || observed || !errors.Is(statErr, os.ErrNotExist) {
		t.Fatalf("suspended command spawned a descendant after job assignment failed: observed = %t, observation error = %v, PID file error = %v", observed, observeErr, statErr)
	}
}

var procSuspendThread = windows.NewLazySystemDLL("kernel32.dll").NewProc("SuspendThread")

// processThreadSuspended reports whether the first thread of process has a
// nonzero suspend count. It suspends and then resumes that thread, so the
// count is unchanged when it returns.
func processThreadSuspended(process windows.Handle) (bool, error) {
	pid, err := windows.GetProcessId(process)
	if err != nil {
		return false, fmt.Errorf("get process ID: %w", err)
	}
	snapshot, err := windows.CreateToolhelp32Snapshot(windows.TH32CS_SNAPTHREAD, 0)
	if err != nil {
		return false, fmt.Errorf("snapshot threads: %w", err)
	}
	defer windows.CloseHandle(snapshot)

	entry := windows.ThreadEntry32{Size: uint32(unsafe.Sizeof(windows.ThreadEntry32{}))}
	if err := windows.Thread32First(snapshot, &entry); err != nil {
		return false, fmt.Errorf("read first thread: %w", err)
	}
	for entry.OwnerProcessID != pid {
		if err := windows.Thread32Next(snapshot, &entry); err != nil {
			return false, fmt.Errorf("find thread of process %d: %w", pid, err)
		}
	}
	thread, err := windows.OpenThread(windows.THREAD_SUSPEND_RESUME, false, entry.ThreadID)
	if err != nil {
		return false, fmt.Errorf("open thread %d: %w", entry.ThreadID, err)
	}
	defer windows.CloseHandle(thread)
	previous, _, callErr := procSuspendThread.Call(uintptr(thread))
	if uint32(previous) == ^uint32(0) {
		return false, fmt.Errorf("suspend thread %d: %w", entry.ThreadID, callErr)
	}
	if _, err := windows.ResumeThread(thread); err != nil {
		return false, fmt.Errorf("resume thread %d: %w", entry.ThreadID, err)
	}
	return previous > 0, nil
}
