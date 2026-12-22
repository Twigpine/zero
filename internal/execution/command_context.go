package execution

import (
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"reflect"
	"runtime"
	"sync"
	"sync/atomic"
	"syscall"
)

// errAttachProcessTree marks a command RunCommand killed because it could not
// contain it. Only Windows can report it, and there the process is still
// suspended, so the command never ran.
var errAttachProcessTree = errors.New("execution: attach process tree")

// RunCommand runs a context-bound command in a retained process tree and
// prevents inherited output handles from blocking Wait indefinitely.
func RunCommand(ctx context.Context, command *exec.Cmd) (err error) {
	if command == nil {
		return errors.New("execution: nil command")
	}
	if ctx == nil {
		ctx = context.Background()
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	drains := observeOutputDrains(command)
	tree, err := prepareCommandTree(command)
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, tree.close()) }()

	command.WaitDelay = processWaitDelay
	// Adapters may return exec.Command, which rejects a non-nil Cancel.
	// The watcher below also owns cancellation for commands without that hook.
	var hookCanceled atomic.Bool
	if command.Cancel != nil {
		command.Cancel = func() error {
			// Record the call before terminating the tree. Cmd.Wait does not
			// return until this hook has returned, so the flag is visible after
			// Wait whichever watcher reached the context first.
			hookCanceled.Store(true)
			return tree.cancel()
		}
	}
	if err := command.Start(); err != nil {
		_ = tree.attach(nil)
		return err
	}
	if err := tree.attach(command.Process); err != nil {
		killErr := command.Process.Kill()
		waitErr := command.Wait()
		return errors.Join(fmt.Errorf("%w: %w", errAttachProcessTree, err), killErr, waitErr)
	}
	waitComplete := make(chan struct{})
	gate := &terminationGate{}
	cancelResult := watchCancellation(ctx, waitComplete, gate, tree.cancel)
	waitErr := command.Wait()
	gate.finish()
	close(waitComplete)
	canceled := <-cancelResult
	if canceled.canceled {
		return errors.Join(waitErr, ctx.Err(), canceled.err)
	}
	if hookCanceled.Load() {
		// os/exec's own context watcher can run the Cancel hook and let Wait
		// return before the watcher above observes ctx.Done. Wait then reports
		// only the kill's exit status, which would read as an ordinary exit, so
		// restore the cancellation it dropped.
		if ctxErr := ctx.Err(); ctxErr != nil {
			return errors.Join(waitErr, ctxErr, tree.cancel())
		}
	}
	if waitErr != nil && drains.err() != nil {
		// Cmd.Wait intentionally prefers an ExitError over a copying error, so
		// retain the copy failure and keep result consumers from reconciling it
		// as an ordinary command exit.
		if callerErr := drains.callerErr(); callerErr != nil {
			// The caller's writer or stdin reader failed; no pipe was cut off.
			return errors.Join(waitErr, callerErr, tree.cancel())
		}
		// Copying through one of the command's pipes failed, which after a
		// nonzero root exit means WaitDelay forcibly closed a pipe that an
		// inherited handle held open.
		return errors.Join(waitErr, exec.ErrWaitDelay, tree.cancel())
	}
	if waitErr != nil {
		return errors.Join(waitErr, tree.cancel())
	}
	return waitErr
}

type cancellation struct {
	err      error
	canceled bool
}

// watchCancellation runs cancel through gate when ctx ends while the command
// is still running. Completion that gate recorded first takes precedence over
// a context that ended at the same moment, so a finished command keeps its own
// result and its surviving descendants.
func watchCancellation(ctx context.Context, waitComplete <-chan struct{}, gate *terminationGate, cancel func() error) <-chan cancellation {
	result := make(chan cancellation, 1)
	go func() {
		select {
		case <-ctx.Done():
			started, err := gate.terminate(cancel)
			result <- cancellation{err: err, canceled: started}
		case <-waitComplete:
			result <- cancellation{}
		}
	}()
	return result
}

// terminationGate makes recording command completion and starting
// termination one decision. Whichever claims the gate first wins: a command
// recorded as finished is never terminated, and a termination that started is
// always reported as a cancellation.
type terminationGate struct {
	mu      sync.Mutex
	settled bool
}

// finish records that Wait returned. It waits out a termination already in
// progress and reports whether completion won.
func (gate *terminationGate) finish() bool {
	gate.mu.Lock()
	defer gate.mu.Unlock()
	if gate.settled {
		return false
	}
	gate.settled = true
	return true
}

// terminate runs cancel unless completion was recorded first. It holds the
// lock while cancel runs, so finish cannot claim a command mid-termination.
func (gate *terminationGate) terminate(cancel func() error) (started bool, err error) {
	gate.mu.Lock()
	defer gate.mu.Unlock()
	if gate.settled {
		return false, nil
	}
	gate.settled = true
	return true, cancel()
}

// outputDrains observes the goroutines os/exec runs to copy the command's
// pipes: stdout and stderr out to the caller, and the caller's stdin in.
type outputDrains struct {
	stdin  *inputObserver
	stdout *drainObserver
	stderr *drainObserver
}

func observeOutputDrains(command *exec.Cmd) outputDrains {
	drains := outputDrains{}
	if _, file := command.Stdin.(*os.File); command.Stdin != nil && !file {
		drains.stdin = &inputObserver{reader: command.Stdin}
		command.Stdin = drains.stdin
	}
	sharedOutput := sameWriter(command.Stderr, command.Stdout)
	if !isFile(command.Stdout) && command.Stdout != nil {
		drains.stdout = &drainObserver{writer: command.Stdout}
		command.Stdout = drains.stdout
	}
	if sharedOutput && drains.stdout != nil {
		command.Stderr = drains.stdout
		drains.stderr = drains.stdout
	} else if !isFile(command.Stderr) && command.Stderr != nil {
		drains.stderr = &drainObserver{writer: command.Stderr}
		command.Stderr = drains.stderr
	}
	return drains
}

func (drains outputDrains) err() error {
	if drains.stdout != nil && drains.stdout.err() != nil {
		return drains.stdout.err()
	}
	if drains.stderr != nil && drains.stderr.err() != nil {
		return drains.stderr.err()
	}
	if drains.stdin != nil {
		return drains.stdin.err()
	}
	return nil
}

// callerErr returns a copy failure on the caller's side, from its output
// writer or its stdin reader, rather than in one of the command's pipes.
func (drains outputDrains) callerErr() error {
	if drains.stdout != nil && drains.stdout.callerErr() != nil {
		return drains.stdout.callerErr()
	}
	if drains.stderr != nil && drains.stderr.callerErr() != nil {
		return drains.stderr.callerErr()
	}
	if drains.stdin != nil {
		return drains.stdin.callerErr()
	}
	return nil
}

func isFile(writer io.Writer) bool {
	_, ok := writer.(*os.File)
	return ok
}

func sameWriter(left io.Writer, right io.Writer) bool {
	if left == nil || right == nil {
		return false
	}
	// A comparable type can still hold uncomparable values (a struct with an
	// interface field holding a slice), and == on those panics, so check the
	// values themselves.
	leftValue, rightValue := reflect.ValueOf(left), reflect.ValueOf(right)
	return leftValue.Type() == rightValue.Type() &&
		leftValue.Comparable() && rightValue.Comparable() &&
		left == right
}

// drainObserver records an error from os/exec's output-copying goroutine.
// Cmd.Wait drops that error when process exit itself fails.
type drainObserver struct {
	writer       io.Writer
	mu           sync.Mutex
	copyErr      error
	sourceFailed bool
}

func (observer *drainObserver) Write(data []byte) (int, error) {
	return observer.writer.Write(data)
}

func (observer *drainObserver) ReadFrom(reader io.Reader) (int64, error) {
	source := &drainSource{reader: reader}
	written, err := io.Copy(observer.writer, source)
	if err != nil {
		observer.mu.Lock()
		observer.copyErr = err
		observer.sourceFailed = source.failed
		observer.mu.Unlock()
	}
	return written, err
}

func (observer *drainObserver) err() error {
	observer.mu.Lock()
	defer observer.mu.Unlock()
	return observer.copyErr
}

// callerErr returns the copy error when reading the command's pipe did not
// fail, so the failure came from the caller's writer.
func (observer *drainObserver) callerErr() error {
	observer.mu.Lock()
	defer observer.mu.Unlock()
	if observer.sourceFailed {
		return nil
	}
	return observer.copyErr
}

// drainSource records whether a copy failed while reading the command's output
// pipe, as it does when WaitDelay closes that pipe, rather than while writing.
// It exposes only Read, so io.Copy still uses the destination's ReadFrom.
type drainSource struct {
	reader io.Reader
	failed bool
}

func (source *drainSource) Read(data []byte) (int, error) {
	read, err := source.reader.Read(data)
	if err != nil && err != io.EOF {
		source.failed = true
	}
	return read, err
}

// inputObserver records an error from os/exec's stdin-copying goroutine.
// Cmd.Wait drops that error when process exit itself fails, so without it a
// stdin pipe that WaitDelay cut off would read as an ordinary exit.
type inputObserver struct {
	reader       io.Reader
	mu           sync.Mutex
	copyErr      error
	sourceFailed bool
}

func (observer *inputObserver) Read(data []byte) (int, error) {
	return observer.reader.Read(data)
}

// WriteTo is the path os/exec's io.Copy takes to feed the stdin pipe.
func (observer *inputObserver) WriteTo(writer io.Writer) (int64, error) {
	source := &drainSource{reader: observer.reader}
	written, err := io.Copy(writer, source)
	// Only a failed write into the command's pipe can mean the command closed
	// its stdin. A caller reader's error is kept whatever its shape.
	if err != nil && (source.failed || !commandClosedStdin(err)) {
		observer.mu.Lock()
		observer.copyErr = err
		observer.sourceFailed = source.failed
		observer.mu.Unlock()
	}
	return written, err
}

func (observer *inputObserver) err() error {
	observer.mu.Lock()
	defer observer.mu.Unlock()
	return observer.copyErr
}

// callerErr returns the copy error when the caller's stdin reader failed,
// rather than the write into the command's pipe.
func (observer *inputObserver) callerErr() error {
	observer.mu.Lock()
	defer observer.mu.Unlock()
	if observer.sourceFailed {
		return observer.copyErr
	}
	return nil
}

// commandClosedStdin reports whether a stdin copy failed only because the
// command closed its end of the pipe. A command need not read all of its
// input, so os/exec ignores this case, and the checks match its
// skipStdinCopyError for each supported platform.
func commandClosedStdin(err error) bool {
	pathErr, ok := err.(*fs.PathError)
	if !ok || pathErr.Op != "write" {
		return false
	}
	if runtime.GOOS == "windows" {
		const errorBrokenPipe, errorNoData = syscall.Errno(109), syscall.Errno(232)
		return pathErr.Err == errorBrokenPipe || pathErr.Err == errorNoData
	}
	return pathErr.Err == syscall.EPIPE
}
