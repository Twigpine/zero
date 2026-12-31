package tools

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/Twigpine/zero/internal/sandbox"
)

const patchAddNew = "*** Begin Patch\n*** Add File: new.txt\n+new\n*** End Patch\n"

// linkedWorkspace returns a workspace with three links: out leads to a folder
// nobody added, in stays inside, and added leads to a folder the user added.
// On Windows the links are junctions.
func linkedWorkspace(t *testing.T) (workspace, outside, added string) {
	t.Helper()
	base := tempDirOutsideDefaultTemp(t)
	workspace, outside, added = filepath.Join(base, "work"), filepath.Join(base, "outside"), filepath.Join(base, "added")
	real := filepath.Join(workspace, "real")
	for _, dir := range []string{real, outside, added} {
		writeTestFile(t, filepath.Join(dir, "sub", "old.txt"), "before\n")
		writeTestFile(t, filepath.Join(dir, "old.txt"), "before\n")
	}
	writeTestFile(t, filepath.Join(workspace, "notes.txt"), "before\n")
	linkDirForTool(t, outside, filepath.Join(workspace, "out"))
	linkDirForTool(t, real, filepath.Join(workspace, "in"))
	linkDirForTool(t, added, filepath.Join(workspace, "added"))
	return workspace, outside, added
}

func folderNames(t *testing.T, dir string) []string {
	t.Helper()
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, entry := range entries {
		names = append(names, entry.Name())
	}
	return names
}

func TestFileToolsDoNotLeaveTheWorkspaceThroughALink(t *testing.T) {
	workspace, outside, added := linkedWorkspace(t)
	scope, err := sandbox.NewScope(workspace, []string{added})
	if err != nil {
		t.Fatal(err)
	}
	registry := NewRegistry()
	registry.RegisterBatch(CoreWriteToolsScoped(workspace, scope))
	engine := sandbox.NewEngine(sandbox.EngineOptions{WorkspaceRoot: workspace, Policy: sandbox.DefaultPolicy(), Scope: scope})
	run := func(tool string, args map[string]any) Result {
		return registry.RunWithOptions(context.Background(), tool, args, RunOptions{Sandbox: engine, PermissionMode: "auto"})
	}

	for _, folder := range []string{"out", "out/sub", filepath.Join(workspace, "out")} {
		header := filepath.ToSlash(folder)
		for name, call := range map[string]struct {
			tool string
			args map[string]any
		}{
			"write a new file":         {"write_file", map[string]any{"path": folder + "/new.txt", "content": "new\n"}},
			"overwrite a file":         {"write_file", map[string]any{"path": folder + "/old.txt", "content": "new\n", "overwrite": true}},
			"edit a file":              {"edit_file", map[string]any{"path": folder + "/old.txt", "old_string": "before", "new_string": "after"}},
			"patch folder, new file":   {"apply_patch", map[string]any{"cwd": folder, "patch": patchAddNew}},
			"patch folder, old file":   {"apply_patch", map[string]any{"cwd": folder, "patch": "--- a/old.txt\n+++ b/old.txt\n@@ -1 +1 @@\n-before\n+after\n"}},
			"patch header, new file":   {"apply_patch", map[string]any{"patch": "--- /dev/null\n+++ b/" + header + "/new.txt\n@@ -0,0 +1 @@\n+new\n"}},
			"patch header, old file":   {"apply_patch", map[string]any{"patch": "*** Begin Patch\n*** Delete File: " + header + "/old.txt\n*** End Patch\n"}},
			"patch moves a file there": {"apply_patch", map[string]any{"patch": "*** Begin Patch\n*** Update File: notes.txt\n*** Move to: " + header + "/new.txt\n@@\n-before\n+after\n*** End Patch\n"}},
		} {
			result := run(call.tool, call.args)
			for _, dir := range []string{outside, filepath.Join(outside, "sub")} {
				content, err := os.ReadFile(filepath.Join(dir, "old.txt"))
				if names := folderNames(t, dir); slices.Contains(names, "new.txt") || err != nil || string(content) != "before\n" {
					t.Fatalf("%s through %s changed %s without a question: %s", name, folder, dir, result.Output)
				}
			}
			if result.Status != StatusError || !strings.Contains(result.Output, outside) {
				t.Errorf("%s through %s: result = %q, want a refusal that names %s", name, folder, result.Output, outside)
			}
		}
	}

	// A link that stays inside, or leads to a folder the user added, still works.
	for folder, real := range map[string]string{
		"in":                              filepath.Join(workspace, "real"),
		filepath.Join(workspace, "added"): added,
	} {
		result := run("apply_patch", map[string]any{"cwd": folder, "patch": patchAddNew})
		if result.Status != StatusOK || !slices.Contains(folderNames(t, real), "new.txt") {
			t.Errorf("patch in %s: result = %q, want new.txt in %s", folder, result.Output, real)
		}
	}
	for _, name := range []string{"made.txt", "sub/made.txt"} {
		result := run("write_file", map[string]any{"path": filepath.Join(workspace, "added", name), "content": "new\n"})
		if _, err := os.Stat(filepath.Join(added, name)); result.Status != StatusOK || err != nil {
			t.Errorf("write_file %s through the link: result = %q, want it in %s", name, result.Output, added)
		}
	}
}

// The check and the write are two steps. A folder that becomes a link in between
// must not take the write along.
func TestPatchFolderSwappedForALinkAfterTheCheck(t *testing.T) {
	workspace, outside, _ := linkedWorkspace(t)
	tool := NewScopedApplyPatchTool(workspace, nil).(applyPatchTool)
	operations, err := parseStructuredPatch(patchAddNew)
	if err != nil {
		t.Fatal(err)
	}
	checked, relative, err := resolveScopedPath(workspace, nil, "real")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.RemoveAll(filepath.Join(workspace, "real")); err != nil {
		t.Fatal(err)
	}
	linkDirForTool(t, outside, filepath.Join(workspace, "real"))

	result := tool.applyOperations(checked, relative, operations, RunOptions{})
	if slices.Contains(folderNames(t, outside), "new.txt") {
		t.Fatalf("the patch was written outside the workspace: %s", result.Output)
	}
	if result.Status != StatusError || !strings.Contains(result.Output, outside) {
		t.Fatalf("result = %q, want a refusal that names %s", result.Output, outside)
	}
}

// The workspace itself may be opened through a link.
func TestPatchFolderInAWorkspaceOpenedThroughALink(t *testing.T) {
	workspace, outside, _ := linkedWorkspace(t)
	alias := filepath.Join(filepath.Dir(workspace), "alias")
	linkDirForTool(t, workspace, alias)
	for _, folder := range []string{".", "real", "in"} {
		root, err := openScopedWriteFolder(alias, nil, filepath.Join(alias, folder))
		if err != nil {
			t.Errorf("open %s: %v", folder, err)
			continue
		}
		_ = root.Close()
	}
	if root, err := openScopedWriteFolder(alias, nil, filepath.Join(alias, "out")); err == nil {
		_ = root.Close()
		t.Errorf("a link to %s was opened for writing", outside)
	}
}
