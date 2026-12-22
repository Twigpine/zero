package execution

import (
	"io"
	"os/exec"
	"syscall"
	"time"
)

const processWaitDelay = 2 * time.Second

type processTransportStarter func(*exec.Cmd, io.Writer, bool) (io.WriteCloser, bool, func(), error)

func startProcessTransport(command *exec.Cmd, output io.Writer, ttyRequested bool) (io.WriteCloser, bool, func(), error) {
	if ttyRequested {
		original := cloneSysProcAttr(command.SysProcAttr)
		if stdin, cleanup, err := startPTYProcess(command, output); err == nil {
			return stdin, true, cleanup, nil
		}
		resetCommandAfterPTYFallback(command, original)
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
			return nil, false, nil, err
		}
		stdin = pipe
	}
	command.Stdout = output
	command.Stderr = output
	ConfigureProcessGroup(command)
	command.WaitDelay = processWaitDelay
	if err := command.Start(); err != nil {
		return nil, false, nil, err
	}
	return stdin, false, func() {}, nil
}

func cloneSysProcAttr(attributes *syscall.SysProcAttr) *syscall.SysProcAttr {
	if attributes == nil {
		return nil
	}
	cloned := *attributes
	return &cloned
}

func resetCommandAfterPTYFallback(command *exec.Cmd, original *syscall.SysProcAttr) {
	command.Stdin = nil
	command.Stdout = nil
	command.Stderr = nil
	command.SysProcAttr = original
	command.Cancel = nil
	command.WaitDelay = 0
}
