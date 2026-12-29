package tools

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// changeWhileStaged runs change on the target of a write_file and of an
// apply_patch, once the replacement is staged and just before it is published,
// and expects both to leave the file alone.
func changeWhileStaged(t *testing.T, prepare, change func(t *testing.T, path string)) {
	t.Helper()
	for name, run := range map[string]func(dir string, hook func()) Result{
		"write_file": func(dir string, hook func()) Result {
			installFileWriteBeforePublish(t, func(string) { hook() })
			return NewScopedWriteFileTool(dir, nil).Run(context.Background(), map[string]any{
				"path": "a.txt", "content": "new\n", "overwrite": true,
			})
		},
		"apply_patch": func(dir string, hook func()) Result {
			prior := structuredPatchBeforeRename
			structuredPatchBeforeRename = func(structuredPatchChange) { hook() }
			t.Cleanup(func() { structuredPatchBeforeRename = prior })
			return NewScopedApplyPatchTool(dir, nil).Run(context.Background(), map[string]any{
				"patch": "*** Begin Patch\n*** Update File: a.txt\n@@\n-old\n+new\n*** End Patch\n",
			})
		},
	} {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			path := filepath.Join(dir, "a.txt")
			if err := os.WriteFile(path, []byte("old\n"), 0o644); err != nil {
				t.Fatal(err)
			}
			prepare(t, path)
			ran := false
			result := run(dir, func() { ran = true; change(t, path) })
			if !ran {
				t.Fatal("the file was not changed during the write")
			}
			if result.Status != StatusError || !strings.Contains(result.Output, "changed") {
				t.Errorf("result = %s %q, want a refusal that names the change", result.Status, result.Output)
			}
			_ = os.Chmod(path, 0o600)
			if content, err := os.ReadFile(path); err != nil || string(content) != "old\n" {
				t.Errorf("content = %q, %v, want the old file", content, err)
			}
			entries, err := os.ReadDir(dir)
			if err != nil || len(entries) != 1 {
				t.Errorf("left in the folder: %v, %v", entries, err)
			}
		})
	}
}

// On Windows this is the read-only attribute.
func TestOverwriteRefusesWhenThePermissionsChangeMeanwhile(t *testing.T) {
	changeWhileStaged(t, func(*testing.T, string) {}, func(t *testing.T, path string) {
		if err := os.Chmod(path, 0o444); err != nil {
			t.Fatal(err)
		}
	})
}
