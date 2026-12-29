package execution

import (
	"context"
	"fmt"
	"io"
	"os"
	"os/exec"
	"strings"
	"testing"
	"time"
)

// TestProcessInputHelper stands in for a command that reads its input. It says
// what kind of input it got, because search tools pick what to search by that.
func TestProcessInputHelper(t *testing.T) {
	if os.Getenv("ZERO_PROCESS_INPUT_HELPER") != "1" {
		return
	}
	info, err := os.Stdin.Stat()
	if err != nil {
		fmt.Printf("stat input: %v\n", err)
		os.Exit(1)
	}
	data, err := io.ReadAll(os.Stdin)
	fmt.Printf("device=%t bytes=%d err=%v\n", info.Mode()&os.ModeCharDevice != 0, len(data), err)
	os.Exit(0)
}

// TestCommandWithoutTerminalReadsNoInput covers "rg needle" and "cat": their
// input used to be an open pipe that nothing could write to or close, so they
// waited until they were stopped. The input must be a device, not a closed
// pipe, or rg would search the empty input instead of the working directory.
func TestCommandWithoutTerminalReadsNoInput(t *testing.T) {
	root := t.TempDir()
	manager := NewProcessManager(ProcessManagerOptions{})
	t.Cleanup(func() { manager.StopAll() })
	command := exec.Command(os.Args[0], "-test.run=^TestProcessInputHelper$")
	command.Env = append(os.Environ(), "ZERO_PROCESS_INPUT_HELPER=1")
	result, err := manager.Start(context.Background(), ProcessStart{
		Prepared: PreparedCommand{Command: command}, Request: processManagerRequest(root, command),
	}, 20*time.Second)
	if err != nil {
		t.Fatalf("Start: %v", err)
	}
	if !result.Exited {
		t.Fatalf("the command is still waiting for input nobody can send: %+v", result)
	}
	if want := "device=true bytes=0 err=<nil>"; !strings.Contains(result.Output, want) {
		t.Fatalf("command output = %q, want %q", result.Output, want)
	}
}

// TestCommandAskingForTerminalKeepsItsInputOpen covers platforms without a
// terminal: a watcher that stops when its input ends must not stop at once.
func TestCommandAskingForTerminalKeepsItsInputOpen(t *testing.T) {
	root := t.TempDir()
	manager := NewProcessManager(ProcessManagerOptions{})
	t.Cleanup(func() { manager.StopAll() })
	command := exec.CommandContext(t.Context(), os.Args[0], "-test.run=^TestProcessInputHelper$")
	command.Env = append(os.Environ(), "ZERO_PROCESS_INPUT_HELPER=1")
	result, err := manager.Start(context.Background(), ProcessStart{
		Prepared: PreparedCommand{Command: command}, Request: processManagerRequest(root, command), TTY: true,
	}, 3*time.Second)
	if err != nil {
		t.Fatalf("Start: %v", err)
	}
	if result.Exited {
		t.Fatalf("the command saw the end of its input: %q", result.Output)
	}
}
