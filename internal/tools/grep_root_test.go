package tools

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Twigpine/zero/internal/sandbox"
)

// grepRootScope grants folders without the temp folder, as the MCP server does.
type grepRootScope []string

func (scope grepRootScope) Roots() []string { return append([]string(nil), scope...) }

// The notice for cut output tells the model to grep the saved file. read_file
// accepts that file under any scope, so grep has to search it as well.
func TestGrepSearchesSavedOutputOutsideEveryRoot(t *testing.T) {
	setTestTempDir(t)
	workspace := t.TempDir()
	saved := spillTruncatedOutput("exec_command", "one\nneedle two\nneedle needle\n")
	other := spillTruncatedOutput("exec_command", "needle in another saved file\n")
	if saved == "" || other == "" {
		t.Fatal("saving the output failed")
	}
	resolved, err := filepath.EvalSymlinks(saved)
	if err != nil {
		t.Fatal(err)
	}
	label := filepath.ToSlash(resolved)

	// Only the files in the folder are open to the read tools. The folder itself
	// is not, and neither is a link that leads out of it.
	refused := []string{filepath.Dir(saved)}
	private := filepath.Join(t.TempDir(), "private.txt")
	writeTestFile(t, private, "needle outside\n")
	// Not every Windows user may create links. The folder is checked anyway.
	if link := filepath.Join(filepath.Dir(saved), "link.txt"); os.Symlink(private, link) == nil {
		refused = append(refused, link)
	}

	for name, scope := range map[string]PathScope{
		"no scope":                  nil,
		"scope without temp folder": grepRootScope{workspace, t.TempDir()},
	} {
		t.Run(name, func(t *testing.T) {
			registry := NewRegistry()
			registry.RegisterBatch(CoreReadOnlyToolsScoped(workspace, scope))
			if read := registry.Run(context.Background(), "read_file", map[string]any{"path": saved}); !strings.Contains(read.Output, "needle two") {
				t.Fatalf("read_file does not accept the saved file: %s", read.Output)
			}
			for mode, want := range map[string]string{
				"content":            label + ":2: needle two\n" + label + ":3: needle needle",
				"files_with_matches": label,
				"count":              "3 matches found",
			} {
				got := registry.Run(context.Background(), "grep", map[string]any{"pattern": "needle", "path": saved, "output_mode": mode})
				if got.Status != StatusOK || got.Output != want {
					t.Errorf("grep %s = %s %q, want %q", mode, got.Status, got.Output, want)
				}
			}
			for _, path := range refused {
				got := registry.Run(context.Background(), "grep", map[string]any{"pattern": "needle", "path": path})
				if got.Status != StatusError || !strings.Contains(got.Output, "must stay inside the workspace") {
					t.Errorf("grep %s = %s %q, want an error", path, got.Status, got.Output)
				}
			}
		})
	}
}

// Approving a read outside the workspace grants a read-only root. The search the
// user approved has to look there.
func TestGrepSearchesApprovedReadOnlyFolder(t *testing.T) {
	workspace := t.TempDir()
	outside := tempDirOutsideDefaultTemp(t)
	folder := filepath.Join(outside, "logs")
	writeTestFile(t, filepath.Join(folder, "app.txt"), "needle in the approved folder\n")
	writeTestFile(t, filepath.Join(outside, "private.txt"), "needle next to the approved folder\n")
	// The search must not follow it. Not every Windows user may create links.
	_ = os.Symlink(filepath.Join(outside, "private.txt"), filepath.Join(folder, "link.txt"))

	scope, err := sandbox.NewScope(workspace, nil)
	if err != nil {
		t.Fatal(err)
	}
	engine := sandbox.NewEngine(sandbox.EngineOptions{WorkspaceRoot: workspace, Policy: sandbox.DefaultPolicy(), Scope: scope})
	registry := NewRegistry()
	registry.Register(NewScopedGrepTool(workspace, scope))
	grep := func(path string) Result {
		return registry.RunWithOptions(context.Background(), "grep", map[string]any{"pattern": "needle", "path": path}, RunOptions{Sandbox: engine})
	}

	if before := grep(folder); before.Status != StatusError || !strings.Contains(before.Output, "outside the workspace") {
		t.Fatalf("before the approval grep = %s %q, want an error", before.Status, before.Output)
	}
	if _, err := engine.GrantRequestPermissions(sandbox.RequestPermissionProfile{
		FileSystem: &sandbox.FileSystemPermissions{Read: []string{folder}},
	}, sandbox.PermissionGrantScopeTurn); err != nil {
		t.Fatal(err)
	}
	file := filepath.Join(folder, "app.txt")
	want := filepath.ToSlash(file) + ":1: needle in the approved folder"
	for _, path := range []string{folder, file} {
		if got := grep(path); got.Status != StatusOK || got.Output != want {
			t.Errorf("grep %s = %s %q, want %q", path, got.Status, got.Output, want)
		}
	}
	if got := grep(outside); got.Status != StatusError || !strings.Contains(got.Output, "outside the workspace") {
		t.Errorf("grep on the parent folder = %s %q, want an error", got.Status, got.Output)
	}
}

// A grant can end after the path was accepted. Searching the target under some
// other root skips every file, which reads as "No matches found.".
func TestResolveGrepRootRefusesTargetOutsideEveryRoot(t *testing.T) {
	workspace := t.TempDir()
	outside := t.TempDir()
	for name, scope := range map[string]PathScope{"no scope": nil, "scope": grepRootScope{workspace}} {
		root, err := resolveGrepRoot(workspace, scope, outside)
		if err == nil || !strings.Contains(err.Error(), "must stay inside the workspace") {
			t.Errorf("%s: root = %q, error = %v, want an error about the workspace", name, root, err)
		}
	}
}

// Relative paths belong to the workspace of the tool, also when the scope does
// not list it.
func TestGrepSearchesWorkspaceMissingFromScope(t *testing.T) {
	workspace := t.TempDir()
	writeTestFile(t, filepath.Join(workspace, "sub", "a.txt"), "needle\n")
	got := NewScopedGrepTool(workspace, grepRootScope{t.TempDir()}).Run(context.Background(), map[string]any{"pattern": "needle", "path": "sub"})
	if want := "sub/a.txt:1: needle"; got.Output != want {
		t.Fatalf("output = %q, want %q", got.Output, want)
	}
}

// A folder search skips files that cannot be opened. A search in one such file
// has to say so, as read_file does.
func TestGrepReportsRequestedFileItCannotOpen(t *testing.T) {
	setTestTempDir(t)
	workspace := t.TempDir()
	inWorkspace := filepath.Join(workspace, "locked.txt")
	writeTestFile(t, inWorkspace, "needle locked\n")
	writeTestFile(t, filepath.Join(workspace, "open.txt"), "needle open\n")
	saved := spillTruncatedOutput("exec_command", "needle saved\n")
	if saved == "" {
		t.Fatal("saving the output failed")
	}
	registry := NewRegistry()
	registry.RegisterBatch(CoreReadOnlyToolsScoped(workspace, nil))

	for _, path := range []string{inWorkspace, saved} {
		defer makeFileWriteOnly(t, path)()
		resolved, err := filepath.EvalSymlinks(path)
		if err != nil {
			t.Fatal(err)
		}
		handle, openErr := os.Open(resolved)
		if openErr == nil {
			_ = handle.Close()
			t.Skip("this user can read the file without permission")
		}
		if read := registry.Run(context.Background(), "read_file", map[string]any{"path": path}); read.Status != StatusError {
			t.Fatalf("read_file = %s %q, want an error", read.Status, read.Output)
		}
		for _, mode := range []string{"content", "files_with_matches", "count"} {
			got := registry.Run(context.Background(), "grep", map[string]any{"pattern": "needle", "path": path, "output_mode": mode})
			if want := "Error running grep: " + openErr.Error(); got.Status != StatusError || got.Output != want {
				t.Errorf("grep %s = %s %q, want error %q", mode, got.Status, got.Output, want)
			}
		}
	}
	if got := registry.Run(context.Background(), "grep", map[string]any{"pattern": "needle"}); got.Output != "open.txt:1: needle open" {
		t.Errorf("folder search = %s %q, want only the file that can be read", got.Status, got.Output)
	}
}
