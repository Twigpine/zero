//go:build darwin

package tools

import (
	"os"
	"syscall"
)

// hiddenFlag is UF_HIDDEN from sys/stat.h: the file is not shown in the Finder.
const hiddenFlag = 0x8000

// carriedFileAttributes returns the hidden flag of the file an overwrite is
// about to replace, out of what was read through its validated handle.
func carriedFileAttributes(info os.FileInfo) *uint32 {
	stat, ok := info.Sys().(*syscall.Stat_t)
	if !ok {
		return nil
	}
	carried := stat.Flags & hiddenFlag
	return &carried
}

// applyFileAttributes hides the staged file when the replaced one was hidden,
// and keeps its other flags. A new file is never hidden to begin with.
func applyFileAttributes(staged *os.File, attributes *uint32) error {
	if attributes == nil || *attributes == 0 {
		return nil
	}
	info, err := staged.Stat()
	if err != nil {
		return err
	}
	stat, ok := info.Sys().(*syscall.Stat_t)
	if !ok {
		return nil
	}
	return syscall.Fchflags(int(staged.Fd()), int(stat.Flags|*attributes))
}
