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

// "No matches found" has to mean that the search looked. These tests ask for
// places it does not go to and expect either the matches or the reason.

const junctionRefusal = " is a Windows junction to "

// A symlink is resolved before the search, so it works when it stays in the
// workspace. A junction is not, and the answer has to name the folder behind it.
func TestFileToolsExplainFolderLinks(t *testing.T) {
	workspace, outside := searchPathWorkspace(t)
	linkDirForTool(t, filepath.Join(workspace, "real"), filepath.Join(workspace, "inside"))
	linkDirForTool(t, outside, filepath.Join(workspace, "outside"))
	run := searchPathRunner(workspace)

	for _, tc := range []struct{ tool, path, behind, want string }{
		{"grep", "inside", "real", "real/sub/one.txt:1: needle"},
		{"grep", "inside/", "real", "real/sub/one.txt:1: needle"},
		{"grep", "inside/sub", "real/sub", "real/sub/one.txt:1: needle"},
		{"grep", "inside/sub/one.txt", "real/sub/one.txt", "real/sub/one.txt:1: needle"},
		{"glob", "inside", "real", "sub/one.txt"},
		{"glob", "inside/sub", "real/sub", "one.txt"},
		{"list_directory", "inside", "real", "Contents of real:\n\nsub/"},
		{"list_directory", "inside/sub", "real/sub", "Contents of real/sub:\n\none.txt"},
		{"read_file", "inside/sub/one.txt", "real/sub/one.txt", "File: real/sub/one.txt (1 lines)\n\n1→needle"},
	} {
		got := run(tc.tool, tc.path)
		if runtime.GOOS == "windows" {
			behind := filepath.Join(workspace, filepath.FromSlash(tc.behind))
			if got.Status != StatusError || !strings.Contains(got.Output, ": inside"+junctionRefusal) || !strings.Contains(got.Output, "Use "+behind+" instead.") {
				t.Errorf("%s %s = %s %q, want an error that names %s", tc.tool, tc.path, got.Status, got.Output, behind)
			}
			got = run(tc.tool, behind)
		}
		if got.Status != StatusOK || got.Output != tc.want {
			t.Errorf("%s %s = %s %q, want %q", tc.tool, tc.path, got.Status, got.Output, tc.want)
		}
	}

	for _, tool := range []string{"grep", "glob", "list_directory", "read_file"} {
		for _, path := range []string{"outside", "outside/", "outside/sub", "outside/private.txt", filepath.Join(workspace, "outside")} {
			got := run(tool, path)
			want := "must stay inside the workspace"
			if runtime.GOOS == "windows" {
				want = ": outside" + junctionRefusal
			}
			if tool == "read_file" && filepath.Base(path) == "outside" {
				want = "Error reading file" // reading a folder fails anyway
			}
			if got.Status != StatusError || !strings.Contains(got.Output, want) {
				t.Errorf("%s %s = %s %q, want an error with %q", tool, path, got.Status, got.Output, want)
			}
		}
	}
}

// The answer for a path outside the workspace does not tell where a link leads.
func TestFileToolsKeepLinkOutsideWorkspacePrivate(t *testing.T) {
	workspace, outside := searchPathWorkspace(t)
	link := filepath.Join(t.TempDir(), "link")
	linkDirForTool(t, outside, link)
	for _, tool := range []string{"grep", "glob", "list_directory", "read_file"} {
		for _, path := range []string{link, filepath.Join(link, "sub")} {
			got := searchPathRunner(workspace)(tool, path)
			if got.Status != StatusError || strings.Contains(got.Output, filepath.Base(outside)) {
				t.Errorf("%s %s = %s %q, want an error that does not name %s", tool, path, got.Status, got.Output, outside)
			}
		}
	}
}

// The sandbox compares a denied folder with the requested path, in which it does
// not see where a junction leads.
func TestFolderLinkDoesNotReachDeniedFolder(t *testing.T) {
	workspace, _ := searchPathWorkspace(t)
	linkDirForTool(t, filepath.Join(workspace, "real"), filepath.Join(workspace, "inside"))
	scope, err := sandbox.NewScope(workspace, nil)
	if err != nil {
		t.Fatal(err)
	}
	policy := sandbox.DefaultPolicy()
	policy.DenyRead = []string{filepath.Join(workspace, "real")}
	engine := sandbox.NewEngine(sandbox.EngineOptions{WorkspaceRoot: workspace, Policy: policy, Scope: scope})
	registry := NewRegistry()
	registry.RegisterBatch(CoreReadOnlyToolsScoped(workspace, scope))

	for tool, args := range map[string]map[string]any{
		"grep":           {"path": "inside", "pattern": "needle"},
		"glob":           {"cwd": "inside", "pattern": "**"},
		"list_directory": {"path": "inside"},
	} {
		got := registry.RunWithOptions(context.Background(), tool, args, RunOptions{Sandbox: engine})
		if got.Status != StatusError || strings.Contains(got.Output, "sub/") {
			t.Errorf("%s = %s %q, want an error without the files of the denied folder", tool, got.Status, got.Output)
		}
	}
}

// A pattern that goes into a denied folder is refused before anything in that folder
// is looked at, so the answer does not tell which names in it are links.
func TestSearchGlobExplainsDeniedFolder(t *testing.T) {
	workspace, outside := searchPathWorkspace(t)
	linkDirForTool(t, outside, filepath.Join(workspace, "real", "next"))
	policy := sandbox.DefaultPolicy()
	policy.DenyRead = []string{filepath.Join(workspace, "real")}
	policy.AllowRead = []string{filepath.Join(workspace, "real", "sub")}
	engine := sandbox.NewEngine(sandbox.EngineOptions{WorkspaceRoot: workspace, Policy: policy})
	registry := NewRegistry()
	registry.RegisterBatch(CoreReadOnlyToolsScoped(workspace, nil))

	for pattern, want := range map[string]string{
		"real/sub/*.txt":     "real/sub/one.txt", // allowed again
		"real/next/*.txt":    "real/next/*.txt asks for files below next, which is excluded by the sandbox DenyRead policy",
		"real/missing/*.txt": "real/missing/*.txt asks for files below missing, which is excluded by the sandbox DenyRead policy",
	} {
		for tool, args := range map[string]map[string]any{
			"grep": {"glob": pattern, "pattern": "needle", "output_mode": "files_with_matches"},
			"glob": {"pattern": pattern},
		} {
			got := registry.RunWithOptions(context.Background(), tool, args, RunOptions{Sandbox: engine})
			if !strings.HasSuffix(got.Output, want) {
				t.Errorf("%s %s = %s %q, want %q", tool, pattern, got.Status, got.Output, want)
			}
		}
	}
}

// The workspace itself may be reached through a link.
func TestFileToolsExplainWorkspaceBehindLink(t *testing.T) {
	workspace, _ := searchPathWorkspace(t)
	links := t.TempDir()
	linkDirForTool(t, workspace, filepath.Join(links, "direct"))
	linkDirForTool(t, filepath.Dir(workspace), filepath.Join(links, "above"))

	for _, opened := range []string{filepath.Join(links, "direct"), filepath.Join(links, "above", filepath.Base(workspace))} {
		run := searchPathRunner(opened)
		for tool, want := range map[string]string{"grep": "real/sub/one.txt:1: needle", "glob": "real/sub/one.txt\ntop.txt"} {
			got := run(tool, ".")
			if runtime.GOOS == "windows" {
				if got.Status != StatusError || !strings.Contains(got.Output, junctionRefusal) || !strings.Contains(got.Output, "Use "+workspace+" instead.") {
					t.Errorf("%s in %s = %s %q, want an error that names %s", tool, opened, got.Status, got.Output, workspace)
				}
			} else if got.Status != StatusOK || got.Output != want {
				t.Errorf("%s in %s = %s %q, want %q", tool, opened, got.Status, got.Output, want)
			}
		}
	}
	if got := searchPathRunner(filepath.Join(links, "direct"))("list_directory", "."); got.Status != StatusOK || !strings.Contains(got.Output, "top.txt") {
		t.Errorf("list_directory = %s %q, want the files of the workspace", got.Status, got.Output)
	}
}

// What a link outside the workspace leads to is not looked up through a link in it.
func TestFileToolsDoNotLookBehindFolderLink(t *testing.T) {
	workspace, outside := searchPathWorkspace(t)
	further := filepath.Join(filepath.Dir(outside), "further")
	writeTestFile(t, filepath.Join(further, "sub", "private.txt"), "needle\n")
	linkDirForTool(t, further, filepath.Join(outside, "next"))
	linkDirForTool(t, outside, filepath.Join(workspace, "outside"))
	for _, tool := range []string{"grep", "glob", "list_directory", "read_file"} {
		for _, path := range []string{"outside/next", "outside/next/sub"} {
			got := searchPathRunner(workspace)(tool, path)
			if got.Status != StatusError || strings.Contains(got.Output, further) {
				t.Errorf("%s %s = %s %q, want an error that does not name %s", tool, path, got.Status, got.Output, further)
			}
		}
	}
}

// A folder that the user added or allowed to read is treated like the workspace: it
// may be a link itself, and a link in it is explained.
func TestFileToolsExplainLinkInAddedFolder(t *testing.T) {
	workspace, outside := searchPathWorkspace(t)
	added := filepath.Join(t.TempDir(), "added")
	linkDirForTool(t, outside, added)
	linkDirForTool(t, filepath.Join(workspace, "real"), filepath.Join(outside, "back"))
	// NewScope resolves an added folder the same way. It is not used here, because
	// it also adds the temp folder, which contains all folders of this test.
	resolved, err := filepath.EvalSymlinks(added)
	if err != nil {
		t.Fatal(err)
	}
	for name, scope := range map[string]PathScope{
		"added":           fixedRoots{write: []string{workspace, resolved}},
		"allowed to read": fixedRoots{write: []string{workspace}, read: []string{resolved}},
	} {
		got := NewScopedListDirectoryTool(workspace, scope).Run(context.Background(), map[string]any{"path": added})
		if got.Status != StatusOK || !strings.Contains(got.Output, "private.txt") {
			t.Errorf("list_directory of a folder that was %s = %s %q, want its files", name, got.Status, got.Output)
		}
	}

	below := filepath.Join(outside, "back", "sub")
	got := NewScopedGrepTool(workspace, fixedRoots{write: []string{workspace, outside}}).Run(context.Background(), map[string]any{"pattern": "needle", "path": below})
	if runtime.GOOS == "windows" {
		if behind := filepath.Join(workspace, "real", "sub"); got.Status != StatusError || !strings.Contains(got.Output, "Use "+behind+" instead.") {
			t.Errorf("grep = %s %q, want an error that names %s", got.Status, got.Output, behind)
		}
	} else if got.Status != StatusOK || got.Output != "real/sub/one.txt:1: needle" {
		t.Errorf("grep = %s %q, want the match", got.Status, got.Output)
	}
}

type fixedRoots struct{ write, read []string }

func (roots fixedRoots) Roots() []string     { return roots.write }
func (roots fixedRoots) ReadRoots() []string { return slices.Concat(roots.write, roots.read) }

func TestGlobAndListDirectoryExplainFileAsFolder(t *testing.T) {
	workspace, _ := searchPathWorkspace(t)
	for _, tool := range []string{"glob", "list_directory"} {
		got := searchPathRunner(workspace)(tool, "top.txt")
		if want := ": top.txt is not a folder"; got.Status != StatusError || !strings.HasSuffix(got.Output, want) {
			t.Errorf("%s = %s %q, want an error with %q", tool, got.Status, got.Output, want)
		}
	}
}

func TestGrepExplainsRequestedFileItDoesNotSearch(t *testing.T) {
	workspace, _ := searchPathWorkspace(t)
	writeTestFile(t, filepath.Join(workspace, "picture.png"), "needle\n")
	for _, tc := range []struct{ path, glob, want string }{
		{"picture.png", "*", ": picture.png was not searched, because grep leaves out files with this name or extension"},
		{"top.txt", "*.go", ": top.txt was not searched, because its name does not match the glob"},
	} {
		for _, mode := range []string{"content", "files_with_matches", "count"} {
			got := NewGrepTool(workspace).Run(context.Background(), map[string]any{"pattern": "needle", "path": tc.path, "glob": tc.glob, "output_mode": mode})
			if got.Status != StatusError || !strings.HasSuffix(got.Output, tc.want) {
				t.Errorf("%s %s = %s %q, want an error with %q", tc.path, mode, got.Status, got.Output, tc.want)
			}
		}
	}
}

// A single file is compared with the glob by its name, also when the glob is an
// absolute path.
func TestGrepMatchesRequestedFileWithAbsoluteGlob(t *testing.T) {
	workspace, _ := searchPathWorkspace(t)
	file := filepath.Join(workspace, "real", "sub", "one.txt")
	for _, path := range []string{"real/sub/one.txt", file} {
		for _, glob := range []string{"*.txt", file, filepath.Join(filepath.Dir(file), "*.txt")} {
			for mode, want := range map[string]string{
				"content":            "real/sub/one.txt:1: needle",
				"files_with_matches": "real/sub/one.txt",
				"count":              "1 matches found",
			} {
				got := NewGrepTool(workspace).Run(context.Background(), map[string]any{"pattern": "needle", "path": path, "glob": glob, "output_mode": mode})
				if got.Status != StatusOK || !strings.HasPrefix(got.Output, want) {
					t.Errorf("%s with glob %s, %s = %s %q, want %q", path, glob, mode, got.Status, got.Output, want)
				}
			}
		}
	}
}

// The pattern of glob and the file filter of grep are compared with paths below
// the searched folder.
func TestSearchGlobReachesFilesOrExplains(t *testing.T) {
	workspace, outside := searchPathWorkspace(t)
	writeTestFile(t, filepath.Join(workspace, "node_modules", "pkg", "index.txt"), "needle\n")
	writeTestFile(t, filepath.Join(workspace, "real", "picture.png"), "needle\n")
	linkDirForTool(t, filepath.Join(workspace, "real"), filepath.Join(workspace, "sub"))
	// On systems that resolve links this is another spelling of the workspace.
	alias := workspace
	if runtime.GOOS != "windows" {
		alias = filepath.Join(t.TempDir(), "alias")
		linkDirForTool(t, workspace, alias)
	}

	const hint = "Name the folder to search and use a pattern relative to it"
	for _, tc := range []struct{ folder, pattern, want, refusal string }{
		{".", "./real/sub/*.txt", "real/sub/one.txt", ""},
		{".", "././/real/sub/one.txt", "real/sub/one.txt", ""},
		{".", "real//sub/./*.txt", "real/sub/one.txt", ""},
		{".", "node_modules//pkg/*.txt", "", hint},
		{".", filepath.Join(workspace, "real", "**", "*.txt"), "real/sub/one.txt", ""},
		{".", filepath.ToSlash(alias) + "/real/**/*.txt", "real/sub/one.txt", ""},
		{"real", filepath.ToSlash(alias) + "/real/sub/*.txt", "sub/one.txt", ""},
		{"node_modules/pkg", "*.txt", "index.txt", ""},
		{".", "*/sub/*.txt", "real/sub/one.txt", ""}, // not the link with that name
		{"real", filepath.ToSlash(workspace) + "/top.txt", "", hint},
		{".", filepath.ToSlash(outside) + "/*.txt", "", hint},
		{".", "/top.txt", "", hint},
		{".", "../*.txt", "", hint},
		{".", "real/../top.txt", "", hint},
		{".", filepath.ToSlash(alias) + "/real/../top.txt", "", hint},
		{".", filepath.ToSlash(alias) + "/real/**/../*.txt", "", hint},
		{".", filepath.ToSlash(alias) + "/..", "", "which never matches. " + hint},
		{".", "node_modules/pkg/*.txt", "", hint},
		{".", "**/node_modules/**", "", hint},
		{".", "sub/sub/*.txt", "", hint},
		{".", filepath.ToSlash(alias) + "/sub/sub/*.txt", "", hint},
		{".", "real/", "", hint},
		{".", "./", "", hint},
		{".", filepath.ToSlash(alias) + "/", "", hint},
		{".", filepath.ToSlash(alias) + "/real/", "", hint},
		{".", filepath.ToSlash(alias) + "/real/.", "", hint},
		{".", filepath.ToSlash(alias) + "/top.txt/", "", hint},
		{".", "**/*.png", "", " leaves out files with this name or extension"},
		// These say where to look and are answered as before.
		{".", "real/*.txt", "", ""},
		{".", "missing/*.txt", "", ""},
		{".", "top.txt/*", "", ""},
		{".", "*.go", "", ""},
	} {
		wantGlob, wantGrep := tc.want, tc.want
		if tc.want == "" {
			wantGlob, wantGrep = "No matches found for "+tc.pattern, "No matches found."
		} else if tc.folder != "." {
			wantGrep = tc.folder + "/" + tc.want
		}
		check := func(tool Tool, args map[string]any, want string) {
			got := tool.Run(context.Background(), args)
			if tc.refusal != "" {
				if got.Status != StatusError || !strings.HasSuffix(got.Output, tc.refusal) {
					t.Errorf("%s %s in %s = %s %q, want an error with %q", tool.Name(), tc.pattern, tc.folder, got.Status, got.Output, tc.refusal)
				}
			} else if got.Status != StatusOK || got.Output != want {
				t.Errorf("%s %s in %s = %s %q, want %q", tool.Name(), tc.pattern, tc.folder, got.Status, got.Output, want)
			}
		}
		check(NewGlobTool(alias), map[string]any{"cwd": tc.folder, "pattern": tc.pattern}, wantGlob)
		check(NewGrepTool(alias), map[string]any{"path": tc.folder, "pattern": "needle", "glob": tc.pattern, "output_mode": "files_with_matches"}, wantGrep)
	}
}

// A folder can have more than one path, such as /tmp and /private/tmp on macOS. The
// search takes any that leads to it, so an absolute pattern may start with any too.
func TestSearchTakesAbsoluteGlobForAnyPathToFolder(t *testing.T) {
	workspace, outside := searchPathWorkspace(t)
	links := t.TempDir()
	added, inside := filepath.Join(links, "added"), filepath.Join(workspace, "inside")
	for link, target := range map[string]string{added: outside, inside: filepath.Join(workspace, "real", "sub")} {
		if err := os.Symlink(target, link); err != nil {
			t.Skipf("cannot create a symlink: %v", err)
		}
	}
	const hint = "Name the folder to search and use a pattern relative to it"
	file := filepath.ToSlash(outside) + "/private.txt" // outside the workspace the answer is the full path
	for name, scope := range map[string]PathScope{
		"added":           fixedRoots{write: []string{workspace, outside}},
		"allowed to read": fixedRoots{write: []string{workspace}, read: []string{outside}},
	} {
		for _, tc := range []struct{ folder, pattern, wantGrep, wantGlob string }{
			{added, filepath.Join(added, "*.txt"), file, file},
			{added, filepath.Join(outside, "*.txt"), file, file},
			{outside, filepath.Join(added, "*.txt"), file, file},
			{inside, filepath.Join(inside, "*.txt"), "real/sub/one.txt", "one.txt"},
			{filepath.Join(workspace, "real", "sub"), filepath.Join(inside, "*.txt"), "real/sub/one.txt", "one.txt"},
			{added, filepath.Join(workspace, "*.txt"), "", ""},
			{added, filepath.Join(links, "*.txt"), "", ""},
			{workspace, filepath.Join(added, "*.txt"), "", ""},
			{workspace, filepath.Join(inside, "*.txt"), "", ""}, // a link in the searched folder
		} {
			check := func(tool Tool, args map[string]any, want string) {
				got := tool.Run(context.Background(), args)
				if want == "" {
					if got.Status != StatusError || !strings.HasSuffix(got.Output, hint) {
						t.Errorf("%s %s in %s that was %s = %s %q, want an error with %q", tool.Name(), tc.pattern, tc.folder, name, got.Status, got.Output, hint)
					}
				} else if got.Status != StatusOK || got.Output != want {
					t.Errorf("%s %s in %s that was %s = %s %q, want %q", tool.Name(), tc.pattern, tc.folder, name, got.Status, got.Output, want)
				}
			}
			check(NewScopedGrepTool(workspace, scope), map[string]any{"path": tc.folder, "pattern": "needle", "glob": tc.pattern, "output_mode": "files_with_matches"}, tc.wantGrep)
			check(NewScopedGlobTool(workspace, scope), map[string]any{"cwd": tc.folder, "pattern": tc.pattern}, tc.wantGlob)
		}
	}
}

// searchPathWorkspace returns a workspace at its resolved path and a folder
// outside of it.
func searchPathWorkspace(t *testing.T) (workspace string, outside string) {
	t.Helper()
	base, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	workspace, outside = filepath.Join(base, "workspace"), filepath.Join(base, "elsewhere")
	writeTestFile(t, filepath.Join(workspace, "top.txt"), "text\n")
	writeTestFile(t, filepath.Join(workspace, "real", "sub", "one.txt"), "needle\n")
	writeTestFile(t, filepath.Join(outside, "private.txt"), "needle\n")
	if err := os.Mkdir(filepath.Join(outside, "sub"), 0o755); err != nil {
		t.Fatal(err)
	}
	return workspace, outside
}

func searchPathRunner(workspace string) func(tool string, path string) Result {
	registry := NewRegistry()
	registry.RegisterBatch(CoreReadOnlyToolsScoped(workspace, nil))
	return func(tool string, path string) Result {
		args := map[string]any{"path": path}
		switch tool {
		case "grep":
			args["pattern"] = "needle"
		case "glob":
			args = map[string]any{"cwd": path, "pattern": "**/*.txt"}
		}
		return registry.Run(context.Background(), tool, args)
	}
}
