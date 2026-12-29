package tools

import (
	"context"
	"os"
	"path/filepath"
	"testing"
)

// The files are what git apply makes of the same patches.
func TestApplyPatchKeepsTheEndOfTheFile(t *testing.T) {
	const noNewline = "\\ No newline at end of file\n"
	for name, test := range map[string]struct{ before, hunk, after string }{
		"blank line after a last line without newline": {"a\nx", "@@ -1,2 +1,3 @@\n a\n-x\n" + noNewline + "+x\n+\n", "a\nx\n\n"},
		"two blank lines":                        {"x", "@@ -1 +1,3 @@\n-x\n" + noNewline + "+x\n+\n+\n", "x\n\n\n"},
		"only a blank line is left":              {"x", "@@ -1 +1 @@\n-x\n" + noNewline + "+\n", "\n"},
		"blank line with CRLF":                   {"a\r\nx", "@@ -1,2 +1,3 @@\n a\n-x\n" + noNewline + "+x\n+\n", "a\r\nx\r\n\r\n"},
		"newline added":                          {"x", "@@ -1 +1 @@\n-x\n" + noNewline + "+x\n", "x\n"},
		"newline removed":                        {"x\n", "@@ -1 +1 @@\n-x\n+x\n" + noNewline, "x"},
		"blank line and last newline removed":    {"x\n\n", "@@ -1,2 +1 @@\n-x\n-\n+x\n" + noNewline, "x"},
		"text for an empty file":                 {"", "@@ -0,0 +1 @@\n+x\n", "x\n"},
		"text without newline for an empty file": {"", "@@ -0,0 +1 @@\n+x\n" + noNewline, "x"},
		"blank line for an empty file":           {"", "@@ -0,0 +1 @@\n+\n", "\n"},
		"everything removed":                     {"x\n", "@@ -1 +0,0 @@\n-x\n", ""},
		"last line without newline untouched":    {"a\nb\nx", "@@ -1 +1 @@\n-a\n+c\n", "c\nb\nx"},
	} {
		t.Run(name, func(t *testing.T) {
			root := t.TempDir()
			file := filepath.Join(root, "f.txt")
			if err := os.WriteFile(file, []byte(test.before), 0o644); err != nil {
				t.Fatal(err)
			}
			patch := "--- a/f.txt\n+++ b/f.txt\n" + test.hunk
			if result := NewScopedApplyPatchTool(root, nil).Run(context.Background(), map[string]any{"patch": patch}); result.Status != StatusOK {
				t.Fatalf("status %s: %s", result.Status, result.Output)
			}
			if after, err := os.ReadFile(file); err != nil || string(after) != test.after {
				t.Errorf("file = %q, %v, want %q", after, err, test.after)
			}
		})
	}
}
