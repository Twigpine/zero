//go:build !windows

package execution

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"
)

func TestRunCommandAbsolutePathWithEmptyPATH(t *testing.T) {
	t.Setenv("PATH", "")
	ctx := context.Background()
	// Start the test binary by its absolute path rather than /bin/sh, which
	// Android does not have.
	command := exec.CommandContext(ctx, os.Args[0], "-test.run=^$")
	if err := RunCommand(ctx, command); err != nil {
		t.Fatalf("RunCommand with absolute executable and empty PATH: %v", err)
	}
}

func TestPrepareCommandTreeRetainsGroupIdentity(t *testing.T) {
	attributes := &syscall.SysProcAttr{Setsid: true}
	// Hold the command until its group is checked: on macOS getpgid fails with
	// ESRCH for a child that has exited, even before it is reaped.
	command := exec.Command("sh", "-c", "read _; exit 7")
	command.SysProcAttr = attributes
	release, err := command.StdinPipe()
	if err != nil {
		t.Fatalf("command stdin: %v", err)
	}
	tree, err := prepareCommandTree(command)
	if err != nil {
		t.Fatalf("prepare command tree: %v", err)
	}
	defer tree.close()

	if command.SysProcAttr != attributes {
		t.Fatal("prepareCommandTree replaced existing SysProcAttr")
	}
	if !attributes.Setsid || !attributes.Setpgid || attributes.Pgid != tree.groupID {
		t.Fatalf("command attributes = %#v, want preserved Setsid and group %d", attributes, tree.groupID)
	}
	if pgid, err := syscall.Getpgid(tree.anchor.Process.Pid); err != nil || pgid != tree.groupID {
		t.Fatalf("anchor process group = %d, %v; want %d", pgid, err, tree.groupID)
	}

	// Setsid and joining an existing process group are intentionally incompatible;
	// it is retained above only to verify that unrelated caller fields survive.
	attributes.Setsid = false
	if err := command.Start(); err != nil {
		t.Fatalf("start command: %v", err)
	}
	waited := false
	t.Cleanup(func() {
		// Release and reap the command even if an assertion below fails.
		_ = release.Close()
		if !waited {
			_ = command.Process.Kill()
			_ = command.Wait()
		}
	})
	if err := tree.attach(command.Process); err != nil {
		t.Fatalf("attach command: %v", err)
	}
	if pgid, err := syscall.Getpgid(command.Process.Pid); err != nil || pgid != tree.groupID {
		t.Fatalf("command process group = %d, %v; want %d", pgid, err, tree.groupID)
	}
	if err := release.Close(); err != nil {
		t.Fatalf("release command: %v", err)
	}
	err = command.Wait()
	waited = true
	if err == nil {
		t.Fatal("command unexpectedly succeeded")
	}
	if err := syscall.Kill(tree.anchor.Process.Pid, 0); err != nil {
		t.Fatalf("anchor did not retain group identity after command exit: %v", err)
	}
}

func TestCommandTreeCancelSignalsOnce(t *testing.T) {
	ready := make(chan struct{})
	close(ready)
	wantErr := errors.New("signal failed")
	var calls atomic.Int32
	tree := &commandTree{
		ready:   ready,
		groupID: 123,
		signal: func(pid int, signal syscall.Signal) error {
			calls.Add(1)
			if pid != -123 || signal != syscall.SIGKILL {
				t.Errorf("signal target = (%d, %v), want (-123, SIGKILL)", pid, signal)
			}
			return wantErr
		},
	}

	const callers = 32
	var wait sync.WaitGroup
	wait.Add(callers)
	for range callers {
		go func() {
			defer wait.Done()
			if err := tree.cancel(); !errors.Is(err, wantErr) {
				t.Errorf("cancel error = %v, want %v", err, wantErr)
			}
		}()
	}
	wait.Wait()
	if got := calls.Load(); got != 1 {
		t.Fatalf("signal calls = %d, want 1", got)
	}
}

func TestCommandTreeCloseWaitsForCancelAndPreventsLaterSignals(t *testing.T) {
	command := exec.Command("sh", "-c", "exit 0")
	tree, err := prepareCommandTree(command)
	if err != nil {
		t.Fatalf("prepare command tree: %v", err)
	}
	if err := tree.attach(nil); err != nil {
		t.Fatalf("attach command tree: %v", err)
	}
	anchorPID := tree.anchor.Process.Pid

	signalStarted := make(chan struct{})
	releaseSignal := make(chan struct{})
	var calls atomic.Int32
	tree.signal = func(int, syscall.Signal) error {
		calls.Add(1)
		close(signalStarted)
		<-releaseSignal
		return nil
	}
	// Register teardown before cancel can block in the signal callback: release
	// the callback first, then close the tree, so a failed assertion cannot
	// strand the cancel goroutine or leave the anchor running.
	var releaseOnce sync.Once
	release := func() { releaseOnce.Do(func() { close(releaseSignal) }) }
	t.Cleanup(func() {
		release()
		_ = tree.close()
	})
	cancelDone := make(chan error, 1)
	go func() { cancelDone <- tree.cancel() }()
	select {
	case <-signalStarted:
	case err := <-cancelDone:
		t.Fatalf("cancel returned without signaling the group: %v", err)
	case <-time.After(5 * time.Second):
		t.Fatal("cancel did not signal the group within 5s")
	}

	closeDone := make(chan error, 1)
	go func() { closeDone <- tree.close() }()
	select {
	case err := <-closeDone:
		t.Fatalf("close returned while signal was in flight: %v", err)
	case <-time.After(100 * time.Millisecond):
	}
	if err := syscall.Kill(anchorPID, 0); err != nil {
		t.Fatalf("anchor was released while signal was in flight: %v", err)
	}

	release()
	if err := <-cancelDone; err != nil {
		t.Fatalf("cancel command tree: %v", err)
	}
	if err := <-closeDone; err != nil {
		t.Fatalf("close command tree: %v", err)
	}
	if err := tree.cancel(); err != nil {
		t.Fatalf("cancel after close: %v", err)
	}
	if err := tree.close(); err != nil {
		t.Fatalf("repeated close: %v", err)
	}
	if got := calls.Load(); got != 1 {
		t.Fatalf("signal calls after close = %d, want 1", got)
	}
}

func TestCommandTreeCancelAfterCloseDoesNotSignal(t *testing.T) {
	ready := make(chan struct{})
	close(ready)
	var calls atomic.Int32
	tree := &commandTree{
		ready:   ready,
		groupID: 123,
		signal: func(int, syscall.Signal) error {
			calls.Add(1)
			return nil
		},
	}

	if err := tree.close(); err != nil {
		t.Fatalf("close command tree: %v", err)
	}
	if err := tree.cancel(); err != nil {
		t.Fatalf("cancel after close: %v", err)
	}
	if got := calls.Load(); got != 0 {
		t.Fatalf("signal calls after close = %d, want 0", got)
	}
}

func TestAnchorShellSkipsUnusableCandidates(t *testing.T) {
	if !slices.Contains(anchorShells, "/system/bin/sh") {
		t.Fatalf("anchor shells %v omit the Android system shell", anchorShells)
	}
	dir := t.TempDir()
	missing := filepath.Join(dir, "missing")
	directory := filepath.Join(dir, "directory")
	if err := os.Mkdir(directory, 0o700); err != nil {
		t.Fatal(err)
	}
	notExecutable := filepath.Join(dir, "not-executable")
	if err := os.WriteFile(notExecutable, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	shell := filepath.Join(dir, "sh")
	if err := os.WriteFile(shell, nil, 0o700); err != nil {
		t.Fatal(err)
	}

	got, err := anchorShell([]string{missing, directory, notExecutable, shell})
	if err != nil || got != shell {
		t.Fatalf("anchorShell = %q, %v; want %q", got, err, shell)
	}
	if got, err := anchorShell([]string{missing, notExecutable}); !errors.Is(err, ErrNoAnchorShell) {
		t.Fatalf("anchorShell with no usable candidate = %q, %v, want %v", got, err, ErrNoAnchorShell)
	}
}

func TestRunCommandWithoutBinShUsesNextShell(t *testing.T) {
	// Reproduce Android, where /bin/sh is absent and the system shell lives
	// elsewhere, with an empty PATH so nothing is resolved by name.
	systemShell, err := anchorShell([]string{"/bin/sh"})
	if err != nil {
		t.Skipf("no /bin/sh to stand in for the Android system shell: %v", err)
	}
	original := anchorShells
	anchorShells = []string{filepath.Join(t.TempDir(), "bin", "sh"), systemShell}
	t.Cleanup(func() { anchorShells = original })
	t.Setenv("PATH", "")

	command := exec.Command(os.Args[0], "-test.run=^$")
	if err := RunCommand(context.Background(), command); err != nil {
		t.Fatalf("RunCommand without /bin/sh: %v", err)
	}
}
