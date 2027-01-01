//go:build !windows

package sessions

import (
	"fmt"
	"os"

	"golang.org/x/sys/unix"
)

// lockSessionFile takes an exclusive OS advisory lock (flock) on a session's
// open .lock file so concurrent processes sharing the same RootDir (e.g. CLI rewind
// vs TUI) serialize their session mutations. It blocks until the lock is
// available and returns a release function. The lock is held via the open file
// descriptor; closing it releases the lock. file is closed on failure too.
func lockSessionFile(file *os.File) (func(), error) {
	if err := unix.Flock(int(file.Fd()), unix.LOCK_EX); err != nil {
		_ = file.Close()
		return nil, fmt.Errorf("lock zero session: %w", err)
	}
	return func() {
		_ = unix.Flock(int(file.Fd()), unix.LOCK_UN)
		_ = file.Close()
	}, nil
}
