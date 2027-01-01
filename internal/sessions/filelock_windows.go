//go:build windows

package sessions

import (
	"fmt"
	"os"

	"golang.org/x/sys/windows"
)

// lockSessionFile takes an exclusive OS lock (LockFileEx) on a session's open .lock
// file so concurrent processes — and separate Store instances within one process
// — sharing the same RootDir serialize their session mutations, matching the
// flock behavior on unix. It blocks until the lock is available and returns a
// release function; closing the handle and unlocking the region releases it. file
// is closed on failure too.
func lockSessionFile(file *os.File) (func(), error) {
	handle := windows.Handle(file.Fd())
	overlapped := new(windows.Overlapped)
	// Lock a fixed 1-byte region. A blocking exclusive lock (no
	// LOCKFILE_FAIL_IMMEDIATELY) waits until any current holder releases.
	if err := windows.LockFileEx(handle, windows.LOCKFILE_EXCLUSIVE_LOCK, 0, 1, 0, overlapped); err != nil {
		_ = file.Close()
		return nil, fmt.Errorf("lock zero session: %w", err)
	}
	return func() {
		_ = windows.UnlockFileEx(handle, 0, 1, 0, overlapped)
		_ = file.Close()
	}, nil
}
