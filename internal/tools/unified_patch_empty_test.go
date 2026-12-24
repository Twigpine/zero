package tools

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// git writes no ---/+++ lines for an empty file, so its name comes from the
// "diff --git" line, where a name with spaces is not quoted.
func TestApplyPatchEmptyFileWithSpacesInItsName(t *testing.T) {
	const deleted = "diff --git a/docs/my notes.txt b/docs/my notes.txt\ndeleted file mode 100644\nindex e69de29..0000000\n"
	const created = "diff --git a/docs/my notes.txt b/docs/my notes.txt\nnew file mode 100644\nindex 0000000..e69de29\n"
	for name, test := range map[string]struct {
		patch         string
		before, after []string
	}{
		"delete": {deleted, []string{"docs/my notes.txt", "notes.txt"}, []string{"notes.txt"}},
		"create": {created, nil, []string{"docs/my notes.txt"}},
		// With core.quotePath=false git writes other kinds of space as they are.
		"no-break space": {strings.ReplaceAll(created, "my notes", "my\u00a0notes"), nil, []string{"docs/my\u00a0notes.txt"}},
	} {
		t.Run(name, func(t *testing.T) {
			root := t.TempDir()
			if err := os.Mkdir(filepath.Join(root, "docs"), 0o755); err != nil {
				t.Fatal(err)
			}
			for _, file := range test.before {
				if err := os.WriteFile(filepath.Join(root, file), nil, 0o644); err != nil {
					t.Fatal(err)
				}
			}
			target := "docs/my notes.txt"
			if name == "no-break space" {
				target = "docs/my\u00a0notes.txt"
			}
			args := map[string]any{"patch": test.patch}
			// The targets are what /rewind can restore.
			if targets := MutationTargets(root, "apply_patch", args); !slices.Equal(targets, []string{target}) {
				t.Errorf("targets = %q", targets)
			}
			if result := NewScopedApplyPatchTool(root, nil).Run(context.Background(), args); result.Status != StatusOK {
				t.Errorf("status %s: %s", result.Status, result.Output)
			}
			var after []string
			for _, pattern := range []string{"docs/*", "*.txt"} {
				matches, _ := filepath.Glob(filepath.Join(root, pattern))
				for _, match := range matches {
					relative, _ := filepath.Rel(root, match)
					after = append(after, filepath.ToSlash(relative))
				}
			}
			if !slices.Equal(after, test.after) {
				t.Errorf("files = %q, want %q", after, test.after)
			}
		})
	}
}
