package execution

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"testing"
	"time"
)

// TestStopReachesDescendantsWhoseParentExited covers a script that puts a server
// in the background: the shell that started the server is gone, so nothing links
// the server to the command any more.
func TestStopReachesDescendantsWhoseParentExited(t *testing.T) {
	const helper = "ZERO_STOP_TREE_HELPER"
	const directoryVariable = "ZERO_STOP_TREE_DIRECTORY"
	self := func(role string) *exec.Cmd {
		command := exec.Command(os.Args[0], "-test.run=^TestStopReachesDescendantsWhoseParentExited$")
		command.Env = append(os.Environ(), helper+"="+role)
		return command
	}
	directory := os.Getenv(directoryVariable)
	if directory == "" {
		directory = t.TempDir()
	}
	stopFile := filepath.Join(directory, "stop")
	pidFile := filepath.Join(directory, "server.pid")
	orphanedFile := filepath.Join(directory, "orphaned")
	switch os.Getenv(helper) {
	case "root":
		if err := self("middle").Run(); err != nil {
			os.Exit(2)
		}
		if err := os.WriteFile(orphanedFile, nil, 0o600); err != nil {
			os.Exit(5)
		}
		waitForCommandTreeStop(stopFile, helperLifetime)
		os.Exit(0)
	case "middle":
		server := self("server")
		if err := server.Start(); err != nil {
			os.Exit(3)
		}
		if err := os.WriteFile(pidFile, []byte(strconv.Itoa(server.Process.Pid)), 0o600); err != nil {
			_ = server.Process.Kill()
			os.Exit(4)
		}
		os.Exit(0)
	case "server":
		waitForCommandTreeStop(stopFile, helperLifetime)
		os.Exit(0)
	}

	server := ownHelperProcess(t, pidFile, stopFile)
	command := self("root")
	command.Env = append(command.Env, directoryVariable+"="+directory)
	manager := NewProcessManager(ProcessManagerOptions{})
	t.Cleanup(func() { manager.StopAll() })
	started, err := manager.Start(context.Background(), ProcessStart{
		Prepared: PreparedCommand{Command: command}, Request: processManagerRequest(directory, command),
	}, 0)
	if err != nil {
		t.Fatalf("Start: %v", err)
	}
	server.waitReady(t, 20*time.Second)
	if !waitForCommandTreeStop(orphanedFile, 20*time.Second) {
		t.Fatal("the shell that started the server did not exit")
	}

	stopped, err := manager.Continue(context.Background(), ProcessContinue{
		ProcessID: started.ProcessID, Interrupt: true, Wait: 10 * time.Second,
	})
	if err != nil {
		t.Fatalf("Continue: %v", err)
	}
	if !stopped.Exited {
		t.Fatalf("the command is still running after it was stopped: %+v", stopped)
	}
	server.awaitExit(t)
}
