package tools

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// edit_file refuses a target that is reached through a link inside the
// workspace, the same way write_file does: the path the user was asked about
// must be the file that changes.
func TestEditFileRefusesTargetBehindSymlink(t *testing.T) {
	for _, tc := range []struct{ name, link, path string }{
		{"linked file", "notes.txt", "notes.txt"},
		{"linked folder", "linked", "linked/config"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root := t.TempDir()
			target := filepath.Join(root, ".git", "config")
			if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(target, []byte("one\n"), 0o644); err != nil {
				t.Fatal(err)
			}
			linkTo := target
			if tc.path != tc.link {
				linkTo = filepath.Dir(target)
			}
			if err := os.Symlink(linkTo, filepath.Join(root, tc.link)); err != nil {
				t.Skipf("cannot create a symlink here: %v", err)
			}

			result := NewScopedEditFileTool(root, nil).Run(context.Background(), map[string]any{
				"path": tc.path, "old_string": "one", "new_string": "two",
			})

			if result.Status != StatusError || !strings.Contains(result.Output, "must not traverse symlink") {
				t.Fatalf("result = %s %q, want a refusal that names the symlink", result.Status, result.Output)
			}
			if content, err := os.ReadFile(target); err != nil || string(content) != "one\n" {
				t.Fatalf("target = %q, %v, want it unchanged", content, err)
			}
		})
	}
}
