//go:build !linux

package execution

import (
	"io"
	"os/exec"
)

func startPTYProcess(_ *exec.Cmd, _ io.Writer) (io.WriteCloser, func(), error) {
	return nil, nil, errNoPTY
}

func resizePTY(_ io.Writer, _, _ int) error {
	return errNoPTY
}
