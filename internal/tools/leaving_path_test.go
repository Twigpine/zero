package tools

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Twigpine/zero/internal/sandbox"
)

func TestToolsReachAnAddedFolderByRelativePath(t *testing.T) {
	base := tempDirOutsideDefaultTemp(t)
	workspace, lib, other := filepath.Join(base, "work"), filepath.Join(base, "lib"), filepath.Join(base, "other")
	for _, dir := range []string{workspace, lib, other} {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, "a.txt"), []byte("text of "+filepath.Base(dir)+"\n"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	scope, err := sandbox.NewScope(workspace, []string{lib})
	if err != nil {
		t.Fatal(err)
	}
	run := func(tool Tool, args map[string]any) Result {
		t.Helper()
		return tool.Run(context.Background(), args)
	}

	for path, want := range map[string]string{"../lib/a.txt": "text of lib", "../work/a.txt": "text of work"} {
		if got := run(NewScopedReadFileTool(workspace, scope), map[string]any{"path": path}); got.Status != StatusOK || !strings.Contains(got.Output, want) {
			t.Errorf("read_file %s: %s %s", path, got.Status, got.Output)
		}
	}
	if got := run(NewScopedWriteFileTool(workspace, scope), map[string]any{"path": "../lib/new.txt", "content": "one\n"}); got.Status != StatusOK {
		t.Errorf("write_file: %s", got.Output)
	}
	if got := run(NewScopedEditFileTool(workspace, scope), map[string]any{"path": "../lib/new.txt", "old_string": "one", "new_string": "two"}); got.Status != StatusOK {
		t.Errorf("edit_file: %s", got.Output)
	}
	if data, err := os.ReadFile(filepath.Join(lib, "new.txt")); err != nil || string(data) != "two\n" {
		t.Errorf("file in the added folder: %q %v", data, err)
	}
	if got, _, err := resolveScopedPath(workspace, scope, "../lib"); err != nil || got != lib {
		t.Errorf("working folder ../lib is %q (%v), want %s", got, err, lib)
	}

	// The policy reads this one as "/../../lib/a.txt", which is another file.
	for _, path := range []string{" /../../lib/a.txt", "../lib/a.txt "} {
		if got := run(NewScopedReadFileTool(workspace, scope), map[string]any{"path": path}); got.Status == StatusOK {
			t.Errorf("read_file %q: %s", path, got.Output)
		}
	}

	// A folder that was not added stays closed, and so does ".." without a scope.
	for _, scope := range []PathScope{scope, nil} {
		if got := run(NewScopedReadFileTool(workspace, scope), map[string]any{"path": "../other/a.txt"}); got.Status == StatusOK || !strings.Contains(got.Output, "../other/a.txt must stay inside the workspace") {
			t.Errorf("read_file in a folder that was not added: %s %s", got.Status, got.Output)
		}
		if got := run(NewScopedWriteFileTool(workspace, scope), map[string]any{"path": "../other/new.txt", "content": "x"}); got.Status == StatusOK {
			t.Error("write_file wrote to a folder that was not added")
		}
	}
	if _, err := os.Stat(filepath.Join(other, "new.txt")); !os.IsNotExist(err) {
		t.Errorf("other/new.txt: %v", err)
	}
}
