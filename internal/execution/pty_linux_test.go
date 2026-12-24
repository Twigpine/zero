//go:build linux

package execution

import (
	"context"
	"errors"
	"io/fs"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// TestTerminalCommandThatCannotStartSaysWhy covers a program that is missing or
// not executable: the error used to be "exec: already started".
func TestTerminalCommandThatCannotStartSaysWhy(t *testing.T) {
	root := t.TempDir()
	manager := NewProcessManager(ProcessManagerOptions{})
	command := exec.CommandContext(t.Context(), filepath.Join(root, "missing"))
	_, err := manager.Start(context.Background(), ProcessStart{
		Prepared: PreparedCommand{Command: command}, Request: processManagerRequest(root, command), TTY: true,
	}, time.Second)
	if !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("Start error = %v, want one that says the program does not exist", err)
	}
}

func TestCommandStillStartsWithoutTerminal(t *testing.T) {
	multiplexer := ptyMultiplexer
	t.Cleanup(func() { ptyMultiplexer = multiplexer })
	ptyMultiplexer = filepath.Join(t.TempDir(), "missing")
	root := t.TempDir()
	manager := NewProcessManager(ProcessManagerOptions{})
	t.Cleanup(func() { manager.StopAll() })
	command := exec.CommandContext(t.Context(), "/bin/sh", "-c", "test -t 1 || echo no terminal")
	result, err := manager.Start(context.Background(), ProcessStart{
		Prepared: PreparedCommand{Command: command}, Request: processManagerRequest(root, command), TTY: true,
	}, 10*time.Second)
	if err != nil {
		t.Fatalf("Start: %v", err)
	}
	if result.TTY || !result.Exited || !strings.Contains(result.Output, "no terminal") {
		t.Fatalf("result = %+v, want a finished command without a terminal", result)
	}
}
