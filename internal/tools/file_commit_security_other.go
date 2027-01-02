//go:build !windows

package tools

import (
	"os"
	"path/filepath"
	"syscall"

	"github.com/Twigpine/zero/internal/pathjail"
)

// openWithoutWaiting is the open flag that keeps a FIFO from blocking.
const openWithoutWaiting = syscall.O_NONBLOCK

// createSideFile creates the side file an overwrite or a create stages its
// bytes in. The mode is the kernel's exclusive-create mode, so an overwrite's
// side file is owner-only from the moment it exists.
func createSideFile(root *os.Root, relativePath string, mode os.FileMode, _ *fileSecurity) (*os.File, string, error) {
	return pathjail.CreateTempMode(root, filepath.Dir(relativePath), "zero-write", ".tmp", mode)
}
