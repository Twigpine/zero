package tools

import (
	"context"
	"os"
	"path/filepath"
	"slices"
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
			args := map[string]any{"patch": test.patch}
			// The targets are what /rewind can restore.
			if targets := MutationTargets(root, "apply_patch", args); !slices.Equal(targets, []string{"docs/my notes.txt"}) {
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

func TestDiffGitNewPath(t *testing.T) {
	for line, want := range map[string]string{
		"diff --git a/x.txt b/x.txt":               "x.txt",
		"diff --git a/old.txt b/new.txt":           "new.txt",
		"diff --git x.txt x.txt":                   "x.txt",
		"diff --git a/a b/c.txt b/a b/c.txt":       "a b/c.txt",
		`diff --git "a/q\"u x.txt" "b/q\"u x.txt"`: `q"u x.txt`,
		"diff --git a/my old.txt b/my new.txt":     "", // cannot tell where the first name ends
	} {
		if got := diffGitNewPath(line); got != want {
			t.Errorf("%s: %q, want %q", line, got, want)
		}
	}
}
