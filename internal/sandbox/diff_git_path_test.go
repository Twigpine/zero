package sandbox

import (
	"path/filepath"
	"strings"
	"testing"
)

func TestDiffGitPathsNewName(t *testing.T) {
	for line, want := range map[string]string{
		"diff --git a/x.txt b/x.txt":               "x.txt",
		"diff --git a/old.txt b/new.txt":           "new.txt",
		"diff --git x.txt x.txt":                   "x.txt",
		"diff --git a/a b/c.txt b/a b/c.txt":       "a b/c.txt",
		`diff --git "a/q\"u x.txt" "b/q\"u x.txt"`: `q"u x.txt`,
		`diff --git "a/x\\" "b/x\\"`:               `x\`,
		`diff --git a/old.txt "b/q\"u x.txt"`:      `q"u x.txt`,
		`diff --git "a/q\"u x.txt" b/my new.txt`:   "my new.txt",
		`diff --git "a/x\q" "b/x\q"`:               "", // not an escape git writes
		`diff --git a/x "b/x`:                      "", // no closing quote
		"diff --git a/x  b/x ":                     "x ",
		"diff --git a/x b/x ":                      "x ", // every byte belongs to the name
		"diff --git a/my old.txt b/my new.txt":     "my new.txt",
		"diff --git my old.txt my new.txt":         "", // cannot tell where the first name ends
	} {
		if _, got, _ := DiffGitPaths(strings.TrimPrefix(line, "diff --git ")); filepath.ToSlash(got) != filepath.ToSlash(want) {
			t.Errorf("%s: %q, want %q", line, got, want)
		}
	}
}

// A word of a name is not a path of its own: "../x" is not a parent directory here.
func TestDiffGitLineWithSpacesNamesOnlyRealPaths(t *testing.T) {
	for operands, want := range map[string][2]string{
		"a/foo ../x b/foo ../x": {"foo ../x", "foo ../x"},
		"a/old.txt b/new.txt":   {"old.txt", "new.txt"},
	} {
		oldPath, newPath, ok := DiffGitPaths(operands)
		if !ok || oldPath != want[0] || newPath != want[1] {
			t.Errorf("%s: %q, %q, %v, want %q", operands, oldPath, newPath, ok, want)
		}
	}
}
