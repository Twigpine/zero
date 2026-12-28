package sandbox

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

// fileToolCallAsks reports whether a file tool call needs the user's yes.
func fileToolCallAsks(t *testing.T, engine *Engine, tool string, args map[string]any) bool {
	t.Helper()
	decision := engine.Evaluate(context.Background(), Request{
		ToolName:       tool,
		SideEffect:     SideEffectWrite,
		Permission:     PermissionPrompt,
		PermissionMode: PermissionModeAuto,
		Args:           args,
	})
	switch {
	case decision.Action == ActionPrompt && decision.Block == nil:
		return true
	case decision.Action == ActionAllow && decision.AutoAllowed:
		return false
	}
	t.Fatalf("%s %v: decision = %#v, want a prompt or an automatic allow", tool, args, decision)
	return false
}

func protectedMetadataWorkspace(t *testing.T, folders ...string) string {
	t.Helper()
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	for _, folder := range append([]string{"docs"}, folders...) {
		if err := os.MkdirAll(filepath.Join(root, filepath.FromSlash(folder)), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	return root
}

// linkFolder makes link lead to target. Creating a symlink needs a privilege on
// Windows, a junction does not.
func linkFolder(t *testing.T, target, link string) {
	t.Helper()
	if runtime.GOOS == "windows" {
		if out, err := exec.Command("cmd", "/c", "mklink", "/J", link, target).CombinedOutput(); err != nil {
			t.Fatalf("create junction: %v (%s)", err, out)
		}
		return
	}
	if err := os.Symlink(target, link); err != nil {
		t.Fatalf("create symlink: %v", err)
	}
}

func TestProtectedFoldersAskUnderEveryName(t *testing.T) {
	windows := runtime.GOOS == "windows"
	for _, state := range []struct {
		name    string
		folders []string
	}{
		{"folders exist", []string{".zero", ".git", ".agents"}},
		{"folders do not exist yet", nil},
	} {
		t.Run(state.name, func(t *testing.T) {
			root := protectedMetadataWorkspace(t, state.folders...)
			engine := NewEngine(EngineOptions{WorkspaceRoot: root, Policy: DefaultPolicy()})
			// Windows and macOS ask on every volume. Elsewhere it depends on the file
			// system: docs always exists, so DOCS tells whether it ignores case.
			_, err := os.Stat(filepath.Join(root, "DOCS"))
			ignoresCase := windows || runtime.GOOS == "darwin" || err == nil
			for _, tc := range []struct {
				path string
				want bool
			}{
				{".zero/hooks.json", true},
				{"../" + filepath.Base(root) + "/.zero/hooks.json", true},
				{".ZERO/hooks.json", ignoresCase},
				{"docs/../.Zero/hooks.json", ignoresCase},
				{".Git/config", ignoresCase},
				{".AGENTS/a.json", ignoresCase},
				{filepath.Join(root, ".Git", "config"), ignoresCase},
				{".gitignore", false},
				{".github/workflows/ci.yml", false},
				{".zeroignore", false},
				{".zero-notes/a.txt", false},
				{"zero/a.txt", false},
				{"docs/.git/config", false},
				{".zero/.. ", true}, // the last name keeps its space
				{"docs/a.txt ", false},
			} {
				if got := fileToolCallAsks(t, engine, "write_file", map[string]any{"path": tc.path}); got != tc.want {
					t.Errorf("write_file %q asks = %v, want %v", tc.path, got, tc.want)
				}
			}
			for _, path := range []string{".zero./hooks.json", ".git /config", "/.zero/hooks.json", `\.zero\hooks.json`, ".zero::$INDEX_ALLOCATION/hooks.json"} {
				if windows && !fileToolCallAsks(t, engine, "write_file", map[string]any{"path": path}) {
					t.Errorf("write_file %q did not ask", path)
				}
			}
		})
	}
}

func TestProtectedFolderBehindALinkAsks(t *testing.T) {
	root := protectedMetadataWorkspace(t, ".zero/plugins")
	linkFolder(t, filepath.Join(root, ".zero"), filepath.Join(root, "settings"))
	linkFolder(t, filepath.Join(root, ".zero", "plugins"), filepath.Join(root, "docs", "extras"))
	linkFolder(t, filepath.Join(root, "docs"), filepath.Join(root, "manual"))
	parent := filepath.Dir(root)
	linkFolder(t, root, filepath.Join(parent, "alias"))
	addFile := "*** Begin Patch\n*** Add File: new.json\n+{}\n*** End Patch\n"

	engine := NewEngine(EngineOptions{WorkspaceRoot: root, Policy: DefaultPolicy()})
	for _, tc := range []struct {
		tool string
		args map[string]any
		want bool
	}{
		{"write_file", map[string]any{"path": "settings/new.json"}, true},
		{"apply_patch", map[string]any{"patch": addFile, "cwd": "settings"}, true},
		{"apply_patch", map[string]any{"patch": addFile, "cwd": "docs/extras"}, true},
		{"apply_patch", map[string]any{"patch": addFile, "cwd": "manual"}, false},
		{"apply_patch", map[string]any{"patch": addFile, "cwd": "docs"}, false},
	} {
		if got := fileToolCallAsks(t, engine, tc.tool, tc.args); got != tc.want {
			t.Errorf("%s %v asks = %v, want %v", tc.tool, tc.args, got, tc.want)
		}
	}

	// The workspace was opened through a link, and the folder around it is a
	// second writable root, so the real path is allowed under that one.
	scope, err := NewScope(filepath.Join(parent, "alias"), []string{parent})
	if err != nil {
		t.Fatal(err)
	}
	engine = NewEngine(EngineOptions{WorkspaceRoot: scope.WorkspaceRoot(), Policy: DefaultPolicy(), Scope: scope})
	for _, folder := range []string{".zero", ".agents"} { // .agents does not exist yet
		if !fileToolCallAsks(t, engine, "write_file", map[string]any{"path": filepath.Join(root, folder, "a.json")}) {
			t.Errorf("%s under the real path of a workspace opened through a link did not ask", folder)
		}
	}
}

// The file tools use a path as it was sent. Without the space in front, the same
// text is another file, here one in the second writable root.
func TestSpaceInFrontOfAPathIsKept(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("a path that starts with a slash is not absolute on Windows and asks as outside the workspace")
	}
	outer := protectedMetadataWorkspace(t)
	root := filepath.Join(outer, outer, "Work")
	if err := os.MkdirAll(root, 0o755); err != nil {
		t.Fatal(err)
	}
	scope, err := NewScope(root, []string{outer})
	if err != nil {
		t.Fatal(err)
	}
	engine := NewEngine(EngineOptions{WorkspaceRoot: root, Policy: DefaultPolicy(), Scope: scope})
	workspace := " " + strings.Repeat("/..", strings.Count(outer, "/")+2) + filepath.Join(outer, "Work")
	addFile := func(name string) string { return "*** Begin Patch\n*** Add File: " + name + "\n+{}\n*** End Patch\n" }
	for name, want := range map[string]bool{".zero/hooks.json": true, "docs/new.json": false} {
		if got := fileToolCallAsks(t, engine, "write_file", map[string]any{"path": workspace + "/" + name}); got != want {
			t.Errorf("write_file %s asks = %v, want %v", name, got, want)
		}
		if got := fileToolCallAsks(t, engine, "apply_patch", map[string]any{"cwd": workspace, "patch": addFile(name)}); got != want {
			t.Errorf("apply_patch %s asks = %v, want %v", name, got, want)
		}
	}
}

// A Linux mount can ignore letter case too. As long as the folder does not
// exist, only the file system can tell whether .ZERO would become .zero.
func TestOtherCaseOnLinuxDependsOnTheFileSystem(t *testing.T) {
	root := protectedMetadataWorkspace(t)
	_, err := os.Stat(filepath.Join(root, "DOCS"))
	ignoresCase := err == nil
	empty := filepath.Join(root, "docs")
	for _, folder := range []string{root, empty} {
		if got := namesProtectedMetadata("linux", folder, ".ZERO"); got != ignoresCase {
			t.Errorf("%s: .ZERO is protected = %v, file system ignores case = %v", folder, got, ignoresCase)
		}
	}
	for _, goos := range []string{"windows", "darwin"} {
		// Older macOS volumes ignore the invisible character in the second name.
		for _, name := range []string{".ZERO", ".ze\u200cro"} {
			if !namesProtectedMetadata(goos, root, name) {
				t.Errorf("%s: %q is not protected", goos, name)
			}
		}
	}
}

// The sandbox has to see every target the apply_patch tool reads from a unified
// diff, not only the ones in plain --- and +++ lines.
func TestApplyPatchAsksForEveryTargetTheToolReads(t *testing.T) {
	root := protectedMetadataWorkspace(t)
	engine := NewEngine(EngineOptions{WorkspaceRoot: root, Policy: DefaultPolicy()})
	change := "--- a/notes.txt\n+++ b/notes.txt\n@@ -1 +1 @@\n-a\n+b\n"
	for name, patch := range map[string]string{
		"rename":                         change + "rename from old.json\nrename to TARGET\n",
		"copy":                           change + "copy from old.json\ncopy to TARGET\n",
		"quoted name":                    "--- /dev/null\n+++ \"b/TARGET\"\n@@ -0,0 +1 @@\n+{}\n",
		"name with a space":              "--- /dev/null\n+++ b/my docs/../TARGET\n@@ -0,0 +1 @@\n+{}\n",
		"empty file":                     "diff --git a/my old docs/../TARGET b/my old docs/../TARGET\nnew file mode 100644\n",
		"byte order mark":                "\ufeffdiff --git a/TARGET b/TARGET\nnew file mode 100644\n" + change,
		"tab after the name":             "--- /dev/null\n+++ b/TARGET\t2020-01-01\n@@ -0,0 +1 @@\n+{}\n",
		"plain --- and +++":              "--- a/TARGET\n+++ b/TARGET\n@@ -1 +1 @@\n-a\n+b\n",
		"move in the other patch format": "*** Begin Patch\n*** Update File: notes.txt\n*** Move to: TARGET\n@@\n-a\n+b\n*** End Patch\n",
	} {
		t.Run(name, func(t *testing.T) {
			for target, want := range map[string]bool{".zero/hooks.json": true, "docs/new.json": false} {
				args := map[string]any{"patch": strings.ReplaceAll(patch, "TARGET", target)}
				if got := fileToolCallAsks(t, engine, "apply_patch", args); got != want {
					t.Errorf("patch with target %s asks = %v, want %v", target, got, want)
				}
			}
		})
	}
}
