package tools

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/Twigpine/zero/internal/sandbox"
)

// Whatever name a call uses, a file in a protected folder may only change after
// the user said yes. Which names lead there differs between file systems, so
// every call runs twice: with permission, to see whether it changes a file below
// .zero here, and without.
func TestFileToolsAskBeforeTheyWriteToAProtectedFolder(t *testing.T) {
	const before, after = "before\n", "after\n"
	run := func(t *testing.T, tool string, args func(root string) map[string]any, granted bool) (result Result, changed bool) {
		t.Helper()
		root := filepath.Join(t.TempDir(), "Work")
		hooks := filepath.Join(root, ".zero", "hooks.json")
		for _, file := range []string{hooks, filepath.Join(root, "notes.txt"), filepath.Join(root, "docs", "a.txt")} {
			if err := os.MkdirAll(filepath.Dir(file), 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(file, []byte(before), 0o644); err != nil {
				t.Fatal(err)
			}
		}
		target, link := filepath.Join(root, ".zero"), filepath.Join(root, "link")
		if runtime.GOOS == "windows" {
			if out, err := exec.Command("cmd", "/c", "mklink", "/J", link, target).CombinedOutput(); err != nil {
				t.Fatalf("create junction: %v (%s)", err, out)
			}
		} else if err := os.Symlink(target, link); err != nil {
			t.Fatal(err)
		}
		scope, err := sandbox.NewScope(root, nil)
		if err != nil {
			t.Fatal(err)
		}
		registry := NewRegistry()
		registry.RegisterBatch([]Tool{NewScopedWriteFileTool(root, scope), NewScopedEditFileTool(root, scope), NewScopedApplyPatchTool(root, scope)})
		engine := sandbox.NewEngine(sandbox.EngineOptions{WorkspaceRoot: root, Policy: sandbox.DefaultPolicy(), Scope: scope})
		result = registry.RunWithOptions(context.Background(), tool, args(root), RunOptions{Sandbox: engine, PermissionMode: "auto", PermissionGranted: granted})
		content, err := os.ReadFile(hooks)
		if err != nil {
			return result, true
		}
		entries, err := os.ReadDir(filepath.Dir(hooks))
		if err != nil {
			t.Fatal(err)
		}
		return result, string(content) != before || len(entries) != 1
	}

	type call struct {
		name, tool string
		args       func(root string) map[string]any
		reaches    bool // on every system
	}
	var calls []call
	add := func(name, tool string, reaches bool, args func(root string) map[string]any) {
		calls = append(calls, call{name: tool + " " + name, tool: tool, args: args, reaches: reaches})
	}
	for _, folder := range []string{".zero", "docs/../.zero", "../Work/.zero", ".ZERO", "./.Zero", "ROOT/.ZERO", ".zero.", ".zero ", "/.zero", "link"} {
		// The other names are another folder on some systems.
		reaches := folder == ".zero" || folder == "docs/../.zero"
		in := func(root, file string) string { return strings.ReplaceAll(folder+file, "ROOT", root) }
		add(folder, "write_file", reaches || folder == "../Work/.zero", func(root string) map[string]any {
			return map[string]any{"path": in(root, "/hooks.json"), "content": after, "overwrite": true}
		})
		add(folder, "edit_file", reaches || folder == "../Work/.zero", func(root string) map[string]any {
			return map[string]any{"path": in(root, "/hooks.json"), "old_string": "before", "new_string": "after"}
		})
		add("header "+folder, "apply_patch", reaches, func(root string) map[string]any {
			return map[string]any{"patch": "*** Begin Patch\n*** Update File: " + in(root, "/hooks.json") + "\n@@\n-before\n+after\n*** End Patch\n"}
		})
		add("cwd "+folder, "apply_patch", reaches || folder == "link", func(root string) map[string]any {
			return map[string]any{"patch": "*** Begin Patch\n*** Add File: new.json\n+{}\n*** End Patch\n", "cwd": in(root, "")}
		})
	}
	for name, patch := range map[string]string{
		"rename":                        "--- a/notes.txt\n+++ b/notes.txt\n@@ -1 +1 @@\n-before\n+after\nrename from docs/a.txt\nrename to .zero/new.json\n",
		"name with a space":             "--- /dev/null\n+++ b/my docs/../.zero/new.json\n@@ -0,0 +1 @@\n+{}\n",
		"quoted name":                   "--- /dev/null\n+++ \"b/.zero/new.json\"\n@@ -0,0 +1 @@\n+{}\n",
		"empty file":                    "diff --git a/.zero/new.json b/.zero/new.json\nnew file mode 100644\n",
		"empty file, name with a space": "diff --git a/my docs/../.zero/new.json b/my docs/../.zero/new.json\nnew file mode 100644\n",
	} {
		add(name, "apply_patch", true, func(string) map[string]any { return map[string]any{"patch": patch} })
	}
	for name, patch := range map[string]string{
		"empty file, unclear names":        "diff --git a/old.json b/old.json .zero/new.json\nnew file mode 100644\n",
		"rename to a name like a header":   "rename from docs/a.txt\nrename to copy to .zero/new.json\n",
		"rename from a name like a header": "rename from copy from .zero/hooks.json\nrename to docs/new.json\n",
		"backslash in a name":              "*** Begin Patch\n*** Add File: a\\b/../.zero/new.json\n+{}\n*** End Patch\n",
	} {
		add(name, "apply_patch", false, func(string) map[string]any { return map[string]any{"patch": patch} })
	}

	for _, call := range calls {
		t.Run(call.name, func(t *testing.T) {
			allowed, reached := run(t, call.tool, call.args, true)
			if call.reaches && !reached {
				t.Fatalf("setup: the call did not change a file below .zero: %s", allowed.Output)
			}
			asked, changed := run(t, call.tool, call.args, false)
			if changed {
				t.Fatalf("a file below .zero changed without a question: %s", asked.Output)
			}
			if reached && (asked.Meta[PolicyRefusalMeta] != PolicyRefusalSandboxApproval || !strings.HasPrefix(asked.Output, "Error: Sandbox approval required for "+call.tool+": ")) {
				t.Fatalf("result = %q, want the usual request for approval", asked.Output)
			}
		})
	}
}
