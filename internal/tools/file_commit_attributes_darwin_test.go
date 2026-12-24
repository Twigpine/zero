//go:build darwin

package tools

import (
	"os"
	"syscall"
	"testing"
)

func TestOverwriteKeepsAHiddenFileHidden(t *testing.T) {
	overwriteWithBothTools(t, func(t *testing.T, path string) {
		if err := syscall.Chflags(path, hiddenFlag); err != nil {
			t.Fatal(err)
		}
	}, func(t *testing.T, path string) {
		info, err := os.Stat(path)
		if err != nil {
			t.Fatal(err)
		}
		if info.Sys().(*syscall.Stat_t).Flags&hiddenFlag == 0 {
			t.Error("the hidden file is visible after the overwrite")
		}
	})
}
