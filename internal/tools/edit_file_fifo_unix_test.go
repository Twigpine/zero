//go:build unix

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

func TestEditFileRefusesAFIFOWithAWriter(t *testing.T) {
	root := t.TempDir()
	pipe := filepath.Join(root, "pipe")
	if err := syscall.Mkfifo(pipe, 0o600); err != nil {
		t.Skipf("cannot create a FIFO here: %v", err)
	}
	// Read and write, so that opening it here does not wait for the other side.
	writer, err := os.OpenFile(pipe, os.O_RDWR, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer writer.Close()

	done := make(chan Result, 1)
	go func() {
		done <- NewScopedEditFileTool(root, nil).Run(context.Background(), map[string]any{
			"path": "pipe", "old_string": "a", "new_string": "b",
		})
	}()
	select {
	case result := <-done:
		if result.Status != StatusError || !strings.Contains(result.Output, "not a regular file") {
			t.Fatalf("result = %s %q", result.Status, result.Output)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("edit_file waited for the FIFO")
	}
}
