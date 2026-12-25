package execution

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"strconv"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"
)

func TestRunCommandCanceledBeforePlainCommandStart(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	command := exec.Command(os.Args[0], "-test.run=^$")
	err := RunCommand(ctx, command)
	if !errors.Is(err, context.Canceled) || command.Process != nil {
		t.Fatalf("canceled command must not start: err=%v process=%v", err, command.Process)
	}
}

// hiddenDoneContext reports cancellation through Err but never through Done,
// so RunCommand's own watcher cannot observe it. That fixes the interleaving
// in which the command's Cancel hook stops the tree and Wait returns before the
// watcher's select runs.
type hiddenDoneContext struct{ context.Context }

func (hiddenDoneContext) Done() <-chan struct{} { return nil }

func TestRunCommandReportsCancellationWhenCommandHookWins(t *testing.T) {
	if os.Getenv("ZERO_HOOK_CANCEL_HELPER") == "root" {
		if err := os.WriteFile(os.Getenv("ZERO_HOOK_CANCEL_PID_FILE"), []byte(strconv.Itoa(os.Getpid())), 0o600); err != nil {
			os.Exit(2)
		}
		waitForCommandTreeStop(os.Getenv("ZERO_HOOK_CANCEL_STOP_FILE"), helperLifetime)
		return
	}

	root := t.TempDir()
	pidFile := root + string(os.PathSeparator) + "root.pid"
	stopFile := root + string(os.PathSeparator) + "stop"
	rootOwner := ownHelperProcess(t, pidFile, stopFile)
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	cmd := exec.CommandContext(ctx, os.Args[0], "-test.run=^TestRunCommandReportsCancellationWhenCommandHookWins$")
	cmd.Env = append(os.Environ(),
		"ZERO_HOOK_CANCEL_HELPER=root",
		"ZERO_HOOK_CANCEL_PID_FILE="+pidFile,
		"ZERO_HOOK_CANCEL_STOP_FILE="+stopFile,
	)

	result := runCommandAsync(hiddenDoneContext{ctx}, cmd)
	rootOwner.waitReady(t, 20*time.Second)
	cancel()
	err := waitForRunCommand(t, result)
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("RunCommand error = %v, want context.Canceled", err)
	}
	if _, pure := AsPureExitError(err); pure {
		t.Fatalf("RunCommand error = %v classified as an ordinary exit after cancellation", err)
	}
	rootOwner.awaitExit(t)
}

func TestWatchCancellationPrefersCompletedWait(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	waitComplete := make(chan struct{})
	close(waitComplete)
	// Both cases are ready, and select chooses among ready cases at random, so
	// repeat enough times that a watcher acting on the context alone fails
	// reliably. RunCommand records completion before closing waitComplete.
	for range 100 {
		gate := &terminationGate{}
		gate.finish()
		var calls atomic.Int32
		result := <-watchCancellation(ctx, waitComplete, gate, func() error {
			calls.Add(1)
			return nil
		})
		if result.canceled || calls.Load() != 0 {
			t.Fatalf("completed wait was canceled: canceled = %t, cancel calls = %d", result.canceled, calls.Load())
		}
	}

	running := make(chan struct{})
	var calls atomic.Int32
	result := <-watchCancellation(ctx, running, &terminationGate{}, func() error {
		calls.Add(1)
		return nil
	})
	if !result.canceled || calls.Load() != 1 {
		t.Fatalf("running command was not canceled: canceled = %t, cancel calls = %d", result.canceled, calls.Load())
	}
}

func TestTerminationGateMakesCompletionAndTerminationOneDecision(t *testing.T) {
	t.Run("completion first", func(t *testing.T) {
		gate := &terminationGate{}
		if !gate.finish() {
			t.Fatal("completion recorded first did not win")
		}
		var calls atomic.Int32
		started, err := gate.terminate(func() error {
			calls.Add(1)
			return nil
		})
		if started || err != nil || calls.Load() != 0 {
			t.Fatalf("terminated a finished command: started = %t, err = %v, cancel calls = %d", started, err, calls.Load())
		}
	})

	t.Run("termination in progress", func(t *testing.T) {
		gate := &terminationGate{}
		entered := make(chan struct{})
		release := make(chan struct{})
		var releaseOnce sync.Once
		releaseCancel := func() { releaseOnce.Do(func() { close(release) }) }
		t.Cleanup(releaseCancel)
		terminated := make(chan bool, 1)
		go func() {
			started, _ := gate.terminate(func() error {
				close(entered)
				<-release
				return nil
			})
			terminated <- started
		}()
		select {
		case <-entered:
		case <-time.After(5 * time.Second):
			t.Fatal("termination did not start within 5s")
		}

		finished := make(chan bool, 1)
		go func() { finished <- gate.finish() }()
		select {
		case won := <-finished:
			t.Fatalf("finish returned %t while termination was in progress", won)
		case <-time.After(100 * time.Millisecond):
		}
		releaseCancel()
		if !<-terminated {
			t.Fatal("termination that claimed the gate did not report starting")
		}
		if <-finished {
			t.Fatal("completion won after termination had started")
		}
	})
}

// taggedWriter has a comparable type whose values may not be comparable.
type taggedWriter struct{ tag any }

func (taggedWriter) Write(data []byte) (int, error) { return len(data), nil }

func TestSameWriterRejectsUncomparableValues(t *testing.T) {
	writer := taggedWriter{tag: []byte("output")}
	if sameWriter(writer, writer) {
		t.Fatal("uncomparable writer values reported as the same writer")
	}
	if !sameWriter(taggedWriter{tag: "output"}, taggedWriter{tag: "output"}) {
		t.Fatal("equal comparable writer values not reported as the same writer")
	}
	shared := &bytes.Buffer{}
	if !sameWriter(shared, shared) {
		t.Fatal("one *bytes.Buffer not reported as the same writer")
	}
	if sameWriter(shared, &bytes.Buffer{}) {
		t.Fatal("distinct *bytes.Buffer values reported as the same writer")
	}
}

var errRejectedOutput = errors.New("rejected output")

type rejectingWriter struct{}

func (rejectingWriter) Write([]byte) (int, error) { return 0, errRejectedOutput }

func TestRunCommandReportsWriterFailureAfterNonzeroExit(t *testing.T) {
	if os.Getenv("ZERO_REJECTED_OUTPUT_HELPER") == "1" {
		fmt.Println("output")
		os.Exit(7)
	}

	cmd := exec.Command(os.Args[0], "-test.run=^TestRunCommandReportsWriterFailureAfterNonzeroExit$")
	cmd.Env = append(os.Environ(), "ZERO_REJECTED_OUTPUT_HELPER=1")
	cmd.Stdout = rejectingWriter{}
	err := waitForRunCommand(t, runCommandAsync(context.Background(), cmd))
	if !errors.Is(err, errRejectedOutput) {
		t.Fatalf("RunCommand error = %v, want the writer's error", err)
	}
	if errors.Is(err, exec.ErrWaitDelay) {
		t.Fatalf("RunCommand error = %v reports a WaitDelay cutoff that did not happen", err)
	}
	var exitErr *exec.ExitError
	if !errors.As(err, &exitErr) || exitErr.ExitCode() != 7 {
		t.Fatalf("RunCommand error = %v, want exit code 7", err)
	}
	if _, pure := AsPureExitError(err); pure {
		t.Fatalf("RunCommand error = %v classified as an ordinary exit", err)
	}
}

// unreadStdinSize exceeds any pipe buffer, so copying it blocks until the
// command reads it, closes its end, or WaitDelay closes the pipe.
const unreadStdinSize = 4 << 20

func TestRunCommandReportsStdinCutoffAfterNonzeroExit(t *testing.T) {
	switch os.Getenv("ZERO_STDIN_TREE_HELPER") {
	case "root":
		// The child inherits stdin and never reads it, so the pipe stays open
		// and full after this root exits.
		child := exec.Command(os.Args[0], "-test.run=^TestRunCommandReportsStdinCutoffAfterNonzeroExit$")
		child.Env = append(os.Environ(),
			"ZERO_STDIN_TREE_HELPER=child",
			"ZERO_STDIN_TREE_STOP_FILE="+os.Getenv("ZERO_STDIN_TREE_STOP_FILE"),
		)
		child.Stdin = os.Stdin
		if err := child.Start(); err != nil {
			os.Exit(2)
		}
		if err := os.WriteFile(os.Getenv("ZERO_STDIN_TREE_PID_FILE"), []byte(strconv.Itoa(child.Process.Pid)), 0o600); err != nil {
			_ = os.WriteFile(os.Getenv("ZERO_STDIN_TREE_STOP_FILE"), nil, 0o600)
			_ = child.Wait()
			os.Exit(3)
		}
		os.Exit(7)
	case "child":
		waitForCommandTreeStop(os.Getenv("ZERO_STDIN_TREE_STOP_FILE"), helperLifetime)
		return
	}

	root := t.TempDir()
	pidFile := root + string(os.PathSeparator) + "child.pid"
	stopFile := root + string(os.PathSeparator) + "stop"
	child := ownHelperProcess(t, pidFile, stopFile)
	cmd := exec.Command(os.Args[0], "-test.run=^TestRunCommandReportsStdinCutoffAfterNonzeroExit$")
	cmd.Env = append(os.Environ(),
		"ZERO_STDIN_TREE_HELPER=root",
		"ZERO_STDIN_TREE_PID_FILE="+pidFile,
		"ZERO_STDIN_TREE_STOP_FILE="+stopFile,
	)
	cmd.Stdin = bytes.NewReader(make([]byte, unreadStdinSize))

	result := runCommandAsync(context.Background(), cmd)
	child.waitReady(t, 20*time.Second)
	err := waitForRunCommand(t, result)
	if !errors.Is(err, exec.ErrWaitDelay) {
		t.Fatalf("RunCommand error = %v, want exec.ErrWaitDelay for the cut-off stdin pipe", err)
	}
	var exitErr *exec.ExitError
	if !errors.As(err, &exitErr) || exitErr.ExitCode() != 7 {
		t.Fatalf("RunCommand error = %v, want exit code 7", err)
	}
	if _, pure := AsPureExitError(err); pure {
		t.Fatalf("RunCommand error = %v classified as an ordinary exit", err)
	}
	child.awaitExit(t)
}

func TestRunCommandIgnoresStdinTheCommandDidNotRead(t *testing.T) {
	if os.Getenv("ZERO_UNREAD_STDIN_HELPER") == "1" {
		os.Exit(7)
	}

	cmd := exec.Command(os.Args[0], "-test.run=^TestRunCommandIgnoresStdinTheCommandDidNotRead$")
	cmd.Env = append(os.Environ(), "ZERO_UNREAD_STDIN_HELPER=1")
	cmd.Stdin = bytes.NewReader(make([]byte, unreadStdinSize))
	err := waitForRunCommand(t, runCommandAsync(context.Background(), cmd))
	// The command closing its end of stdin is a normal exit, as os/exec treats
	// it, not a cleanup failure.
	exitErr, pure := AsPureExitError(err)
	if !pure || exitErr.ExitCode() != 7 {
		t.Fatalf("RunCommand error = %v, want an ordinary exit with code 7", err)
	}
}

func TestRunCommandKeepsStdinReaderFailureShapedLikeBrokenPipe(t *testing.T) {
	if os.Getenv("ZERO_STDIN_READER_FAILURE_HELPER") == "1" {
		os.Exit(7)
	}

	// The caller's reader fails with the same shape os/exec ignores for a
	// command that closed its stdin, but the failure is the caller's.
	readerErr := &fs.PathError{Op: "write", Path: "upstream", Err: syscall.EPIPE}
	reader, writer := io.Pipe()
	_ = writer.CloseWithError(readerErr)
	cmd := exec.Command(os.Args[0], "-test.run=^TestRunCommandKeepsStdinReaderFailureShapedLikeBrokenPipe$")
	cmd.Env = append(os.Environ(), "ZERO_STDIN_READER_FAILURE_HELPER=1")
	cmd.Stdin = reader
	err := waitForRunCommand(t, runCommandAsync(context.Background(), cmd))
	if !errors.Is(err, readerErr) {
		t.Fatalf("RunCommand error = %v, want the stdin reader's error", err)
	}
	var exitErr *exec.ExitError
	if !errors.As(err, &exitErr) || exitErr.ExitCode() != 7 {
		t.Fatalf("RunCommand error = %v, want exit code 7", err)
	}
	if _, pure := AsPureExitError(err); pure {
		t.Fatalf("RunCommand error = %v classified as an ordinary exit", err)
	}
}

func TestRunCommandKillsDescendantAfterRootExit(t *testing.T) {
	switch os.Getenv("ZERO_COMMAND_TREE_HELPER") {
	case "root":
		if err := os.WriteFile(os.Getenv("ZERO_COMMAND_TREE_ROOT_PID_FILE"), []byte(strconv.Itoa(os.Getpid())), 0o600); err != nil {
			os.Exit(4)
		}
		child := exec.Command(os.Args[0], "-test.run=^TestRunCommandKillsDescendantAfterRootExit$")
		child.Env = append(os.Environ(),
			"ZERO_COMMAND_TREE_HELPER=child",
			"ZERO_COMMAND_TREE_STOP_FILE="+os.Getenv("ZERO_COMMAND_TREE_STOP_FILE"),
		)
		child.Stdout = os.Stdout
		child.Stderr = os.Stderr
		if err := child.Start(); err != nil {
			os.Exit(2)
		}
		if err := os.WriteFile(os.Getenv("ZERO_COMMAND_TREE_PID_FILE"), []byte(strconv.Itoa(child.Process.Pid)), 0o600); err != nil {
			_ = os.WriteFile(os.Getenv("ZERO_COMMAND_TREE_STOP_FILE"), nil, 0o600)
			_ = child.Wait()
			os.Exit(3)
		}
		// Stay alive until the test holds its own reference to this process,
		// so it can observe the exit without relying on RunCommand reaping it.
		waitForCommandTreeStop(os.Getenv("ZERO_COMMAND_TREE_ROOT_EXIT_FILE"), helperLifetime)
		return
	case "child":
		waitForCommandTreeStop(os.Getenv("ZERO_COMMAND_TREE_STOP_FILE"), helperLifetime)
		return
	}

	root := t.TempDir()
	pidFile := root + string(os.PathSeparator) + "child.pid"
	stopFile := root + string(os.PathSeparator) + "stop"
	rootPIDFile := root + string(os.PathSeparator) + "root.pid"
	rootExitFile := root + string(os.PathSeparator) + "root-exit"
	child := ownHelperProcess(t, pidFile, stopFile)
	rootProcess := ownHelperProcess(t, rootPIDFile, rootExitFile)
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	cmd := exec.CommandContext(ctx, os.Args[0], "-test.run=^TestRunCommandKillsDescendantAfterRootExit$")
	cmd.Env = append(os.Environ(),
		"ZERO_COMMAND_TREE_HELPER=root",
		"ZERO_COMMAND_TREE_PID_FILE="+pidFile,
		"ZERO_COMMAND_TREE_STOP_FILE="+stopFile,
		"ZERO_COMMAND_TREE_ROOT_PID_FILE="+rootPIDFile,
		"ZERO_COMMAND_TREE_ROOT_EXIT_FILE="+rootExitFile,
	)
	var output bytes.Buffer
	cmd.Stdout = &output
	cmd.Stderr = &output

	result := runCommandAsync(ctx, cmd)
	child.waitReady(t, 20*time.Second)
	rootProcess.waitReady(t, 20*time.Second)
	// Let the root exit while the child still holds its output pipes, and see
	// it gone before cancelling, so cancellation reaches only a descendant.
	if err := os.WriteFile(rootExitFile, nil, 0o600); err != nil {
		t.Fatalf("release root process: %v", err)
	}
	rootProcess.awaitExit(t)
	cancel()
	err := waitForRunCommand(t, result)
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("RunCommand error = %v, want context.Canceled", err)
	}
	child.awaitExit(t)
}

func TestRunCommandKillsDescendantWhenWaitDelayExpires(t *testing.T) {
	switch os.Getenv("ZERO_WAIT_DELAY_TREE_HELPER") {
	case "root":
		child := exec.Command(os.Args[0], "-test.run=^TestRunCommandKillsDescendantWhenWaitDelayExpires$")
		child.Env = append(os.Environ(),
			"ZERO_WAIT_DELAY_TREE_HELPER=child",
			"ZERO_WAIT_DELAY_TREE_STOP_FILE="+os.Getenv("ZERO_WAIT_DELAY_TREE_STOP_FILE"),
		)
		child.Stdout = os.Stdout
		child.Stderr = os.Stderr
		if err := child.Start(); err != nil {
			os.Exit(2)
		}
		if err := os.WriteFile(os.Getenv("ZERO_WAIT_DELAY_TREE_PID_FILE"), []byte(strconv.Itoa(child.Process.Pid)), 0o600); err != nil {
			_ = os.WriteFile(os.Getenv("ZERO_WAIT_DELAY_TREE_STOP_FILE"), nil, 0o600)
			_ = child.Wait()
			os.Exit(3)
		}
		if os.Getenv("ZERO_WAIT_DELAY_TREE_EXIT_CODE") == "7" {
			os.Exit(7)
		}
		return
	case "child":
		waitForCommandTreeStop(os.Getenv("ZERO_WAIT_DELAY_TREE_STOP_FILE"), helperLifetime)
		return
	}

	root := t.TempDir()
	pidFile := root + string(os.PathSeparator) + "child.pid"
	stopFile := root + string(os.PathSeparator) + "stop"
	child := ownHelperProcess(t, pidFile, stopFile)
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	cmd := exec.CommandContext(ctx, os.Args[0], "-test.run=^TestRunCommandKillsDescendantWhenWaitDelayExpires$")
	cmd.Env = append(os.Environ(),
		"ZERO_WAIT_DELAY_TREE_HELPER=root",
		"ZERO_WAIT_DELAY_TREE_PID_FILE="+pidFile,
		"ZERO_WAIT_DELAY_TREE_STOP_FILE="+stopFile,
	)
	var output bytes.Buffer
	cmd.Stdout = &output
	cmd.Stderr = &output

	result := runCommandAsync(ctx, cmd)
	child.waitReady(t, 20*time.Second)
	err := waitForRunCommand(t, result)
	if !errors.Is(err, exec.ErrWaitDelay) {
		t.Fatalf("RunCommand error = %v, want exec.ErrWaitDelay", err)
	}
	child.awaitExit(t)
}

func TestRunCommandPreservesWaitDelayAfterNonzeroRootExit(t *testing.T) {
	root := t.TempDir()
	pidFile := root + string(os.PathSeparator) + "child.pid"
	stopFile := root + string(os.PathSeparator) + "stop"
	child := ownHelperProcess(t, pidFile, stopFile)
	cmd := exec.Command(os.Args[0], "-test.run=^TestRunCommandKillsDescendantWhenWaitDelayExpires$")
	cmd.Env = append(os.Environ(),
		"ZERO_WAIT_DELAY_TREE_HELPER=root",
		"ZERO_WAIT_DELAY_TREE_PID_FILE="+pidFile,
		"ZERO_WAIT_DELAY_TREE_STOP_FILE="+stopFile,
		"ZERO_WAIT_DELAY_TREE_EXIT_CODE=7",
	)
	var output bytes.Buffer
	cmd.Stdout = &output
	cmd.Stderr = &output

	result := runCommandAsync(context.Background(), cmd)
	child.waitReady(t, 20*time.Second)
	err := waitForRunCommand(t, result)
	if !errors.Is(err, exec.ErrWaitDelay) {
		t.Fatalf("RunCommand error = %v, want exec.ErrWaitDelay", err)
	}
	var exitErr *exec.ExitError
	if !errors.As(err, &exitErr) || exitErr.ExitCode() != 7 {
		t.Fatalf("RunCommand error = %v, want exit code 7", err)
	}
	child.awaitExit(t)
}

func TestRunCommandKillsDescendantAfterNonzeroRootExit(t *testing.T) {
	switch os.Getenv("ZERO_NONZERO_TREE_HELPER") {
	case "root":
		nullFile, err := os.OpenFile(os.DevNull, os.O_RDWR, 0)
		if err != nil {
			os.Exit(2)
		}
		defer nullFile.Close()
		child := exec.Command(os.Args[0], "-test.run=^TestRunCommandKillsDescendantAfterNonzeroRootExit$")
		child.Env = append(os.Environ(),
			"ZERO_NONZERO_TREE_HELPER=child",
			"ZERO_NONZERO_TREE_STOP_FILE="+os.Getenv("ZERO_NONZERO_TREE_STOP_FILE"),
		)
		child.Stdin = nullFile
		child.Stdout = nullFile
		child.Stderr = nullFile
		if err := child.Start(); err != nil {
			os.Exit(3)
		}
		if err := os.WriteFile(os.Getenv("ZERO_NONZERO_TREE_PID_FILE"), []byte(strconv.Itoa(child.Process.Pid)), 0o600); err != nil {
			_ = os.WriteFile(os.Getenv("ZERO_NONZERO_TREE_STOP_FILE"), nil, 0o600)
			_ = child.Wait()
			os.Exit(4)
		}
		// Leave time for the parent test to retain an independent cleanup handle
		// before the root's abnormal exit triggers production tree cleanup.
		if waitForCommandTreeStop(os.Getenv("ZERO_NONZERO_TREE_STOP_FILE"), 500*time.Millisecond) {
			_ = child.Wait()
			return
		}
		os.Exit(7)
	case "child":
		waitForCommandTreeStop(os.Getenv("ZERO_NONZERO_TREE_STOP_FILE"), helperLifetime)
		return
	}

	root := t.TempDir()
	pidFile := root + string(os.PathSeparator) + "child.pid"
	stopFile := root + string(os.PathSeparator) + "stop"
	child := ownHelperProcess(t, pidFile, stopFile)
	ctx := context.Background()
	cmd := exec.CommandContext(ctx, os.Args[0], "-test.run=^TestRunCommandKillsDescendantAfterNonzeroRootExit$")
	cmd.Env = append(os.Environ(),
		"ZERO_NONZERO_TREE_HELPER=root",
		"ZERO_NONZERO_TREE_PID_FILE="+pidFile,
		"ZERO_NONZERO_TREE_STOP_FILE="+stopFile,
	)
	result := runCommandAsync(ctx, cmd)
	child.waitReady(t, 20*time.Second)
	err := waitForRunCommand(t, result)
	var exitErr *exec.ExitError
	if !errors.As(err, &exitErr) || exitErr.ExitCode() != 7 {
		t.Fatalf("RunCommand error = %v, want exit code 7", err)
	}
	child.awaitExit(t)
}

const (
	// helperLifetime is after how long a program of these tests ends by itself. It is
	// longer than all waits of a test together, so a program that is gone was ended.
	helperLifetime = 2 * time.Minute
	// helperExitLimit is how long an ended program may take to be gone on a busy computer.
	helperExitLimit = 10 * time.Second
)

func waitForCommandTreeStop(stopFile string, lifetime time.Duration) bool {
	deadline := time.Now().Add(lifetime)
	for time.Now().Before(deadline) {
		if _, err := os.Stat(stopFile); err == nil {
			return true
		}
		time.Sleep(10 * time.Millisecond)
	}
	return false
}

func runCommandAsync(ctx context.Context, command *exec.Cmd) <-chan error {
	result := make(chan error, 1)
	go func() { result <- RunCommand(ctx, command) }()
	return result
}

// waitForRunCommand waits long enough for a busy computer, but not until a program of the
// test ends by itself.
func waitForRunCommand(t *testing.T, result <-chan error) error {
	t.Helper()
	const timeout = 20 * time.Second
	select {
	case err := <-result:
		return err
	case <-time.After(timeout):
		t.Fatalf("RunCommand did not return within %s", timeout)
		return nil
	}
}
