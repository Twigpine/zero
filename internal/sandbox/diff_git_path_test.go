package sandbox

import (
	"context"
	"os"
	"path/filepath"
	"slices"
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
		"diff --git a/x b/x ":                      "x", // a space after the line, not in the name
		"diff --git a/my old.txt b/my new.txt":     "",  // cannot tell where the first name ends
	} {
		if _, got := DiffGitPaths(line); got != filepath.ToSlash(want) {
			t.Errorf("%s: %q, want %q", line, got, want)
		}
	}
}

// A word of a name is not a path of its own: "../x" is not a parent directory here.
func TestDiffGitLineWithSpacesNamesOnlyRealPaths(t *testing.T) {
	for line, want := range map[string][]string{
		"diff --git a/foo ../x b/foo ../x": {"foo ../x", "foo ../x"},
		"diff --git a/old.txt b/new.txt":   {"old.txt", "new.txt"},
		"diff --git a/my old b/my new":     {"my", "old"}, // unreadable: every word is checked as before
	} {
		if got := PatchHeaderPaths(line + "\n"); !slices.Equal(got, want) {
			t.Errorf("%s: %q, want %q", line, got, want)
		}
	}
}

// The deny list has to see the same name that apply_patch uses.
func TestDenyWriteSeesEmptyFileWithSpacesInItsName(t *testing.T) {
	root := t.TempDir()
	denied := filepath.Join(root, "my notes.txt")
	if err := os.WriteFile(denied, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	policy := DefaultPolicy()
	policy.DenyWrite = []string{denied}
	engine := NewEngine(EngineOptions{WorkspaceRoot: root, Policy: policy})
	decision := engine.Evaluate(context.Background(), Request{
		ToolName: "apply_patch", SideEffect: SideEffectWrite, Permission: PermissionPrompt, PermissionMode: PermissionModeAsk,
		Args: map[string]any{"patch": "diff --git a/my notes.txt b/my notes.txt\ndeleted file mode 100644\n"},
	})
	if decision.Action != ActionDeny {
		t.Fatalf("decision = %s (%s), want deny", decision.Action, decision.Reason)
	}
}
