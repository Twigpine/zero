//go:build windows

package execution

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"syscall"
	"testing"
	"time"

	"golang.org/x/sys/windows"
)

const processStillActive = 259

func TestRunCommandPreservesDetachedChildAfterSuccessfulExit(t *testing.T) {
	switch os.Getenv("ZERO_SUCCESSFUL_COMMAND_TREE_HELPER") {
	case "root":
		nullFile, err := os.OpenFile(os.DevNull, os.O_RDWR, 0)
		if err != nil {
			os.Exit(2)
		}
		defer nullFile.Close()
		child := exec.Command(os.Args[0], "-test.run=^TestRunCommandPreservesDetachedChildAfterSuccessfulExit$")
		child.Env = append(os.Environ(),
			"ZERO_SUCCESSFUL_COMMAND_TREE_HELPER=child",
			"ZERO_SUCCESSFUL_COMMAND_TREE_STOP_FILE="+os.Getenv("ZERO_SUCCESSFUL_COMMAND_TREE_STOP_FILE"),
			"ZERO_SUCCESSFUL_COMMAND_TREE_ACK_FILE="+os.Getenv("ZERO_SUCCESSFUL_COMMAND_TREE_ACK_FILE"),
		)
		child.Stdin = nullFile
		child.Stdout = nullFile
		child.Stderr = nullFile
		child.SysProcAttr = &syscall.SysProcAttr{
			CreationFlags: windows.DETACHED_PROCESS | windows.CREATE_NEW_PROCESS_GROUP,
		}
		if err := child.Start(); err != nil {
			os.Exit(3)
		}
		if err := os.WriteFile(os.Getenv("ZERO_SUCCESSFUL_COMMAND_TREE_PID_FILE"), []byte(strconv.Itoa(child.Process.Pid)), 0o600); err != nil {
			_ = os.WriteFile(os.Getenv("ZERO_SUCCESSFUL_COMMAND_TREE_STOP_FILE"), nil, 0o600)
			_ = child.Wait()
			os.Exit(4)
		}
		return
	case "child":
		if waitForCommandTreeStop(os.Getenv("ZERO_SUCCESSFUL_COMMAND_TREE_STOP_FILE"), 30*time.Second) {
			_ = os.WriteFile(os.Getenv("ZERO_SUCCESSFUL_COMMAND_TREE_ACK_FILE"), nil, 0o600)
		}
		return
	}

	root := t.TempDir()
	pidFile := filepath.Join(root, "child.pid")
	stopFile := filepath.Join(root, "stop")
	ackFile := filepath.Join(root, "ack")
	child := ownHelperProcess(t, pidFile, stopFile)
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	command := exec.CommandContext(ctx, os.Args[0], "-test.run=^TestRunCommandPreservesDetachedChildAfterSuccessfulExit$")
	command.Env = append(os.Environ(),
		"ZERO_SUCCESSFUL_COMMAND_TREE_HELPER=root",
		"ZERO_SUCCESSFUL_COMMAND_TREE_PID_FILE="+pidFile,
		"ZERO_SUCCESSFUL_COMMAND_TREE_STOP_FILE="+stopFile,
		"ZERO_SUCCESSFUL_COMMAND_TREE_ACK_FILE="+ackFile,
	)
	result := runCommandAsync(ctx, command)
	pid := child.waitReady(t, 20*time.Second)
	if err := waitForRunCommand(t, result, 4*time.Second); err != nil {
		t.Fatalf("RunCommand failed: %v", err)
	}
	// A child that cleanup has started terminating can still report
	// STILL_ACTIVE for a moment, so require it to act after RunCommand returns:
	// only a surviving child can see the stop request and acknowledge it.
	if err := os.WriteFile(stopFile, nil, 0o600); err != nil {
		t.Fatalf("request detached child stop: %v", err)
	}
	if !waitForCommandTreeStop(ackFile, 5*time.Second) {
		t.Fatalf("successful RunCommand terminated detached child %d: no stop acknowledgment", pid)
	}
}
