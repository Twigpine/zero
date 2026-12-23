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
	"time"
)

func ConfigureProcessGroup(cmd *exec.Cmd) {}

// startProcessTree starts command in a job object of its own. It returns how to
// kill everything in that job, and how to release it.
//
// taskkill /T finds descendants through their parents, so it misses the ones
// whose parent has already exited, and all of them once the root has exited.
func startProcessTree(command *exec.Cmd) (kill func(pid int) error, release func(), err error) {
	tree, err := prepareCommandTree(command)
	if err != nil {
		return nil, nil, err
	}
	if err := command.Start(); err != nil {
		_ = tree.attach(nil)
		return nil, nil, errors.Join(err, tree.close())
	}
	if err := tree.attach(command.Process); err != nil {
		killErr := command.Process.Kill()
		waitErr := command.Wait()
		return nil, nil, errors.Join(fmt.Errorf("execution: attach process tree: %w", err), killErr, waitErr, tree.close())
	}
	return func(int) error { return tree.cancel() }, func() { _ = tree.close() }, nil
}

// KillProcessTree asks taskkill /T to kill pid and descendants it can still
// discover from that live root. If taskkill fails, it falls back to killing pid
// alone but still returns the tree error because descendants may have survived.
// Neither path can recover descendants after the root has exited.
func KillProcessTree(pid int) error {
	return killProcessTree(pid, runTaskkill, killRootProcess)
}

func killProcessTree(pid int, killTree, killRoot func(int) error) error {
	treeErr := killTree(pid)
	if treeErr == nil {
		return nil
	}
	rootErr := killRoot(pid)
	if rootErr != nil {
		return errors.Join(
			fmt.Errorf("kill process tree rooted at %d: %w", pid, treeErr),
			fmt.Errorf("kill root process %d: %w", pid, rootErr),
		)
	}
	return fmt.Errorf("kill process tree rooted at %d (root process killed directly): %w", pid, treeErr)
}

// taskkillTimeout is long, because a busy machine can take seconds to start
// taskkill, and the fallback does not reach the descendants.
const taskkillTimeout = 10 * time.Second

func runTaskkill(pid int) error {
	return runWithin(taskkillTimeout, taskkillPath(), "/T", "/F", "/PID", strconv.Itoa(pid))
}

// runWithin runs a program and kills it when it takes longer than timeout.
func runWithin(timeout time.Duration, name string, args ...string) error {
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	err := exec.CommandContext(ctx, name, args...).Run()
	if err != nil && ctx.Err() != nil {
		return fmt.Errorf("%s did not finish: %w", filepath.Base(name), ctx.Err())
	}
	return err
}

func killRootProcess(pid int) error {
	process, err := os.FindProcess(pid)
	if err != nil {
		return err
	}
	return process.Kill()
}

func TerminateProcessTree(pid int, _, _ time.Duration) error { return KillProcessTree(pid) }

func taskkillPath() string {
	systemRoot := os.Getenv("SystemRoot")
	if systemRoot == "" {
		systemRoot = os.Getenv("windir")
	}
	if systemRoot == "" {
		systemRoot = `C:\Windows`
	}
	return filepath.Join(systemRoot, "System32", "taskkill.exe")
}
