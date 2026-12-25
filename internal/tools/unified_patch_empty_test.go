package tools

import (
	"context"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"

	"github.com/Twigpine/zero/internal/sandbox"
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

// Windows has no file names like these.
func TestApplyPatchEmptyFileWithNameThatLooksCut(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("no such file names on Windows")
	}
	for line, file := range map[string]string{
		"diff --git a/x  b/x ":       "x ",
		`diff --git "a/x\\" "b/x\\"`: `x\`,
	} {
		root := t.TempDir()
		for _, name := range []string{"x", file} {
			if err := os.WriteFile(filepath.Join(root, name), nil, 0o644); err != nil {
				t.Fatal(err)
			}
		}
		args := map[string]any{"patch": line + "\ndeleted file mode 100644\nindex e69de29..0000000\n"}
		if targets := MutationTargets(root, "apply_patch", args); !slices.Equal(targets, []string{file}) {
			t.Errorf("%s: targets = %q", line, targets)
		}
		result := NewScopedApplyPatchTool(root, nil).Run(context.Background(), args)
		entries, err := os.ReadDir(root)
		if err != nil {
			t.Fatal(err)
		}
		if result.Status != StatusOK || len(entries) != 1 || entries[0].Name() != "x" {
			t.Errorf("%s: status %s, files left = %v: %s", line, result.Status, entries, result.Output)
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
	policy := sandbox.DefaultPolicy()
	policy.DenyWrite = []string{denied}
	engine := sandbox.NewEngine(sandbox.EngineOptions{WorkspaceRoot: root, Policy: policy})
	args := map[string]any{"patch": "diff --git a/my notes.txt b/my notes.txt\ndeleted file mode 100644\n"}
	decision := engine.Evaluate(context.Background(), sandbox.Request{
		ToolName: "apply_patch", SideEffect: sandbox.SideEffectWrite, Permission: sandbox.PermissionPrompt, PermissionMode: sandbox.PermissionModeAsk,
		Args: args, PatchPaths: ApplyPatchPaths(args),
	})
	if decision.Action != sandbox.ActionDeny {
		t.Fatalf("decision = %s (%s), want deny", decision.Action, decision.Reason)
	}
}
