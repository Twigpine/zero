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

// A FIFO without a writer takes the file's place while the formatter runs.
func TestReadBackDoesNotWaitForAFIFO(t *testing.T) {
	for _, name := range []string{"write_file", "edit_file"} {
		t.Run(name, func(t *testing.T) {
			workspace := t.TempDir()
			target := filepath.Join(workspace, "a.txt")
			if err := syscall.Mkfifo(filepath.Join(t.TempDir(), "probe"), 0o600); err != nil {
				t.Skipf("cannot create a FIFO here: %v", err)
			}
			swap := func(_ context.Context, root *os.Root, relative, _, _ string, _ PathScope, content string) formatOnWriteResult {
				if err := root.Remove(relative); err != nil {
					t.Error(err)
				}
				if err := syscall.Mkfifo(target, 0o600); err != nil {
					t.Error(err)
				}
				return formatOnWriteResult{Content: content}
			}
			done := make(chan Result, 1)
			if name == "write_file" {
				tool := NewScopedWriteFileTool(workspace, nil).(writeFileTool)
				tool.formatter = swap
				go func() {
					done <- tool.Run(context.Background(), map[string]any{"path": "a.txt", "content": "new\n"})
				}()
			} else {
				if err := os.WriteFile(target, []byte("old\n"), 0o600); err != nil {
					t.Fatal(err)
				}
				tool := NewScopedEditFileTool(workspace, nil).(editFileTool)
				tool.formatter = swap
				go func() {
					done <- tool.Run(context.Background(), map[string]any{"path": "a.txt", "old_string": "old", "new_string": "new"})
				}()
			}
			select {
			case result := <-done:
				if result.Status != StatusError || !strings.Contains(result.Output, "not a regular file") {
					t.Fatalf("result = %s %q", result.Status, result.Output)
				}
			case <-time.After(5 * time.Second):
				t.Fatal("the read back waited for the FIFO")
			}
		})
	}
}

func TestReadToolsDoNotWaitForAFIFO(t *testing.T) {
	workspace := t.TempDir()
	if err := syscall.Mkfifo(filepath.Join(workspace, "pipe.go"), 0o600); err != nil {
		t.Skipf("cannot create a FIFO here: %v", err)
	}
	for _, tool := range []Tool{
		NewScopedReadMinifiedFileTool(workspace, nil),
		NewScopedReadFileTool(workspace, nil),
	} {
		t.Run(tool.Name(), func(t *testing.T) {
			done := make(chan Result, 1)
			go func() { done <- tool.Run(context.Background(), map[string]any{"path": "pipe.go"}) }()
			select {
			case result := <-done:
				if result.Status != StatusError || !strings.Contains(result.Output, "not a regular file") {
					t.Fatalf("result = %s %q", result.Status, result.Output)
				}
			case <-time.After(5 * time.Second):
				t.Fatal("the read waited for the FIFO")
			}
		})
	}
}
