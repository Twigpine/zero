package tools

import (
	"context"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

// A write that cannot be read back still changed the file.
func TestWriteThatCannotBeReadBackKeepsTheChangedFile(t *testing.T) {
	for _, name := range []string{"write_file", "edit_file"} {
		t.Run(name, func(t *testing.T) {
			workspace := t.TempDir()
			target := filepath.Join(workspace, "a.txt")
			// Stands in for whatever makes the published file unreadable.
			vanish := func(_ context.Context, root *os.Root, relative, _, _ string, _ PathScope, content string) formatOnWriteResult {
				if err := root.Remove(relative); err != nil {
					t.Fatal(err)
				}
				return formatOnWriteResult{Content: content}
			}
			tracker := NewFileTracker()
			var result Result
			if name == "write_file" {
				tool := NewScopedWriteFileTool(workspace, nil).(writeFileTool)
				tool.formatter = vanish
				result = tool.RunWithOptions(context.Background(), map[string]any{"path": "a.txt", "content": "new\n"}, RunOptions{FileTracker: tracker})
			} else {
				if err := os.WriteFile(target, []byte("old\n"), 0o600); err != nil {
					t.Fatal(err)
				}
				tool := NewScopedEditFileTool(workspace, nil).(editFileTool)
				tool.formatter = vanish
				result = tool.RunWithOptions(context.Background(), map[string]any{"path": "a.txt", "old_string": "old", "new_string": "new"}, RunOptions{})
			}
			if result.Status != StatusError || !strings.Contains(result.Output, "was written, but reading it back failed") {
				t.Fatalf("result = %s %q", result.Status, result.Output)
			}
			if !reflect.DeepEqual(result.ChangedFiles, []string{"a.txt"}) {
				t.Fatalf("ChangedFiles = %q", result.ChangedFiles)
			}
			if name == "write_file" && len(tracker.created) != 1 {
				t.Fatalf("created files = %q, want the new file", tracker.created)
			}
		})
	}
}
