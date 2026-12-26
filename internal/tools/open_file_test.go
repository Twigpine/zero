//go:build !windows

package tools

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"
)

// Nothing ever writes to the pipe, so a tool that opens it does not come back.
func TestFileToolsDoNotWaitForAPipe(t *testing.T) {
	root := t.TempDir()
	pipe := filepath.Join(root, "pipe")
	if err := syscall.Mkfifo(pipe, 0o644); err != nil {
		t.Skipf("no named pipes here: %v", err)
	}
	if err := os.Symlink("pipe", filepath.Join(root, "link")); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "a.txt"), []byte("needle\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	const refused = "it is a pipe, a socket or a device, and not a file"
	for _, tc := range []struct {
		name   string
		tool   Tool
		args   map[string]any
		status Status
		want   string
	}{
		{"grep in a folder with a pipe", NewGrepTool(root), map[string]any{"pattern": "needle"}, StatusOK, "a.txt"},
		{"grep in the pipe", NewGrepTool(root), map[string]any{"pattern": "needle", "path": "pipe"}, StatusError, refused},
		{"read_file", NewReadFileTool(root), map[string]any{"path": "pipe"}, StatusError, refused},
		{"read_file with a link", NewReadFileTool(root), map[string]any{"path": "link"}, StatusError, refused},
		{"read_minified_file", NewReadMinifiedFileTool(root), map[string]any{"path": "pipe"}, StatusError, refused},
		{"edit_file", NewScopedEditFileTool(root, nil), map[string]any{"path": "pipe", "old_string": "a", "new_string": "b"}, StatusError, refused},
		{"write_file", NewScopedWriteFileTool(root, nil), map[string]any{"path": "pipe", "content": "b", "overwrite": true}, StatusError, refused},
	} {
		t.Run(tc.name, func(t *testing.T) {
			done := make(chan Result, 1)
			go func() { done <- tc.tool.Run(context.Background(), tc.args) }()
			select {
			case result := <-done:
				if result.Status != tc.status || !strings.Contains(result.Output, tc.want) {
					t.Errorf("got [%s] %s, want [%s] with %q", result.Status, result.Output, tc.status, tc.want)
				}
			case <-time.After(5 * time.Second):
				t.Error("the tool still waits for the pipe")
			}
		})
	}
	if info, err := os.Lstat(pipe); err != nil || info.Mode()&os.ModeNamedPipe == 0 {
		t.Errorf("the pipe was replaced: %v, %v", info, err)
	}
}
