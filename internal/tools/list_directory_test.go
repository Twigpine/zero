package tools

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Twigpine/zero/internal/sandbox"
)

// The model takes the listing at its word: a folder that is missing from it does
// not exist, and one that is "empty" can be removed or written over.
func TestListDirectoryNamesTheFoldersItDoesNotOpen(t *testing.T) {
	root := t.TempDir()
	for _, file := range []string{"out/dist/app.js", "out/tmp/x", "web/src/a.ts", "web/node_modules/pkg/index.js"} {
		path := filepath.Join(root, filepath.FromSlash(file))
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, nil, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	for _, tc := range []struct {
		name string
		args map[string]any
		want string
	}{
		{"nothing else in it", map[string]any{"path": "out"}, "Contents of out:\n\ndist/\ntmp/"},
		{"next to others", map[string]any{"path": "web"}, "Contents of web:\n\nnode_modules/\nsrc/"},
		{"recursive", map[string]any{"path": "web", "recursive": true}, "Contents of web:\n\nnode_modules/ (not listed)\nsrc/\n  a.ts"},
		{"at the last level", map[string]any{"recursive": true, "max_depth": 1}, "Contents of .:\n\nout/\n  dist/\n  tmp/\nweb/\n  node_modules/\n  src/"},
		{"asked for", map[string]any{"path": "web/node_modules", "recursive": true}, "Contents of web/node_modules:\n\npkg/\n  index.js"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := NewListDirectoryTool(root).Run(context.Background(), tc.args)
			if got.Status != StatusOK || got.Output != tc.want {
				t.Fatalf("%s:\n%s\nwant:\n%s", got.Status, got.Output, tc.want)
			}
		})
	}
}

// A folder that is only named, not opened, still has to stay out of the listing
// when reading it is denied.
func TestListDirectoryDoesNotNameADeniedSkippedFolder(t *testing.T) {
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"dist", filepath.Join("node_modules", "open")} {
		if err := os.MkdirAll(filepath.Join(root, name), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	for _, tc := range []struct {
		name  string
		allow []string
	}{
		{"denied", nil},
		{"denied with an allowed folder inside", []string{filepath.Join(root, "node_modules", "open")}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			engine := sandbox.NewEngine(sandbox.EngineOptions{
				WorkspaceRoot: root,
				Policy: sandbox.Policy{
					Mode:             sandbox.ModeEnforce,
					EnforceWorkspace: true,
					DenyRead:         []string{filepath.Join(root, "node_modules")},
					AllowRead:        tc.allow,
				},
			})
			registry := NewRegistry()
			registry.Register(NewScopedListDirectoryTool(root, nil))
			result := registry.RunWithOptions(context.Background(), "list_directory", map[string]any{
				"recursive": true,
			}, RunOptions{Sandbox: engine})
			if result.Status != StatusOK || !strings.Contains(result.Output, "dist/ (not listed)") {
				t.Fatalf("result = %s: %s", result.Status, result.Output)
			}
			if strings.Contains(result.Output, "node_modules") {
				t.Fatalf("a denied folder was named:\n%s", result.Output)
			}
		})
	}
}
