//go:build darwin

package tools

import (
	"context"
	"os"
	"path/filepath"
	"strings"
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

// A resource fork is an extended attribute without a size limit. One that is too
// large to hold refuses the write and leaves the file as it was.
func TestOverwriteRefusesAnOversizedResourceFork(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "a.txt")
	if err := os.WriteFile(path, []byte("old\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path+"/..namedfork/rsrc", make([]byte, maxCarriedAttributes+1), 0o644); err != nil {
		t.Skipf("no resource forks on this filesystem: %v", err)
	}
	result := NewScopedWriteFileTool(dir, nil).Run(context.Background(), map[string]any{
		"path": "a.txt", "content": "new\n", "overwrite": true,
	})
	if result.Status == StatusOK || !strings.Contains(result.Output, errAttributesTooLarge.Error()) {
		t.Fatalf("status %s: %s", result.Status, result.Output)
	}
	if content, err := os.ReadFile(path); err != nil || string(content) != "old\n" {
		t.Errorf("content = %q, %v", content, err)
	}
	if entries, err := os.ReadDir(dir); err != nil || len(entries) != 1 {
		t.Errorf("a staging file was left behind: %v, %v", entries, err)
	}
}
