package execution

import (
	"errors"
	"io"
	"os/exec"
	"time"
)

const processWaitDelay = 2 * time.Second

// errNoPTY means that there is no terminal to give to a command. The command
// is untouched and can still be started without one.
var errNoPTY = errors.New("pty transport is unavailable on this platform")

// processTransport is how Zero talks to a started command and stops it.
type processTransport struct {
	stdin io.WriteCloser
	tty   bool
	// kill ends the command and everything it started.
	kill func(pid int) error
	// cleanup releases what the transport holds once the command was reaped.
	cleanup func()
}

type processTransportStarter func(*exec.Cmd, io.Writer, bool) (processTransport, error)

func startProcessTransport(command *exec.Cmd, output io.Writer, ttyRequested bool) (processTransport, error) {
	if ttyRequested {
		stdin, cleanup, err := startPTYProcess(command, output)
		if err == nil {
			return processTransport{stdin: stdin, tty: true, kill: KillProcessTree, cleanup: cleanup}, nil
		}
		// A command can only be started once. If the terminal was there and the
		// command did not start, trying again would only hide the reason.
		if !errors.Is(err, errNoPTY) {
			return processTransport{}, err
		}
	}
	// Nothing can write to a command without a terminal, so it reads the null
	// device: a program that reads its input would wait on an open pipe forever.
	// Closing the pipe is not enough either. Search tools such as rg search
	// piped input instead of the working directory, and would find nothing.
	//
	// A command that asked for a terminal on a platform without one keeps the
	// open pipe, because some watchers stop as soon as their input ends.
	var stdin io.WriteCloser
	command.Stdin = nil
	if ttyRequested {
		pipe, err := command.StdinPipe()
		if err != nil {
			return processTransport{}, err
		}
		stdin = pipe
	}
	command.Stdout = output
	command.Stderr = output
	command.WaitDelay = processWaitDelay
	kill, release, err := startProcessTree(command)
	if err != nil {
		return processTransport{}, err
	}
	return processTransport{stdin: stdin, kill: kill, cleanup: release}, nil
}
