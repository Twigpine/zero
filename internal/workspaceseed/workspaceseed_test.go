package workspaceseed

import (
	"context"
	"errors"
	"fmt"
	"math"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/Twigpine/zero/internal/testutil"
	"github.com/Twigpine/zero/internal/workspaceindex"
)

func TestBuildOrdersAndClassifiesWorkspaceSeed(t *testing.T) {
	dirty := true
	got := Build(Input{
		CWD:        filepath.Join("tmp", "Zero"),
		GitBranch:  "feat/context",
		GitDirty:   &dirty,
		GitSummary: "3 modified, 1 untracked",
		Paths: []string{
			"internal/agent/loop.go",
			"docs/STREAM_JSON_PROTOCOL.md",
			"package.json",
			"cmd/zero/main.go",
			"AGENTS.md",
			"docs/INSTALL.md",
			"README.md",
			"ZERO.md",
			"go.mod",
		},
	})

	if got.CWD != filepath.Clean(filepath.Join("tmp", "Zero")) {
		t.Fatalf("CWD=%q", got.CWD)
	}
	if got.GitBranch != "feat/context" {
		t.Fatalf("GitBranch=%q", got.GitBranch)
	}
	if got.GitSummary != "dirty: 3 modified, 1 untracked" {
		t.Fatalf("GitSummary=%q", got.GitSummary)
	}
	if want := []string{"AGENTS.md", "README.md", "ZERO.md", "cmd/", "docs/", "go.mod", "internal/", "package.json"}; !reflect.DeepEqual(got.Layout, want) {
		t.Fatalf("Layout=%v want %v", got.Layout, want)
	}
	if want := []string{"README.md", "go.mod", "package.json", "AGENTS.md", "docs/INSTALL.md", "docs/STREAM_JSON_PROTOCOL.md"}; !reflect.DeepEqual(got.ProjectFiles, want) {
		t.Fatalf("ProjectFiles=%v want %v", got.ProjectFiles, want)
	}
	if want := []string{"AGENTS.md", "ZERO.md"}; !reflect.DeepEqual(got.MemoryFiles, want) {
		t.Fatalf("MemoryFiles=%v want %v", got.MemoryFiles, want)
	}
}

func TestBuildKeepsPathsRelativeToCWD(t *testing.T) {
	root := filepath.Join(t.TempDir(), "Zero")
	dirty := false
	got := Build(Input{
		CWD:       root,
		GitBranch: "main",
		GitDirty:  &dirty,
		Paths: []string{
			filepath.Join(root, "go.mod"),
			filepath.Join(root, "docs", "INSTALL.md"),
			filepath.Join(filepath.Dir(root), "outside", "AGENTS.md"),
		},
	})

	rendered := Render(got, RenderOptions{MaxLines: 20, Width: 120})
	if strings.Contains(rendered, filepath.ToSlash(root)) || strings.Contains(rendered, root) {
		t.Fatalf("Render leaked absolute root %q in:\n%s", root, rendered)
	}
	if strings.Contains(rendered, "outside") {
		t.Fatalf("Render included path outside root:\n%s", rendered)
	}
	if !strings.Contains(rendered, "cwd: Zero") {
		t.Fatalf("Render should use safe cwd base, got:\n%s", rendered)
	}
	if got.GitSummary != "clean" {
		t.Fatalf("GitSummary=%q want clean", got.GitSummary)
	}
}

func TestBuildRejectsAbsolutePathsWithoutCWD(t *testing.T) {
	got := Build(Input{
		Paths: []string{"/home/alice/repo/go.mod", `C:\Users\alice\repo\package.json`},
	})

	if len(got.ProjectFiles) != 0 {
		t.Fatalf("ProjectFiles=%v want none", got.ProjectFiles)
	}
	if len(got.Layout) != 0 {
		t.Fatalf("Layout=%v want none", got.Layout)
	}
}

func TestBuildNormalizesBackslashPathsBeforeTraversalChecks(t *testing.T) {
	got := Build(Input{
		Paths: []string{
			`docs\INSTALL.md`,
			`..\..\etc\passwd`,
			`\\server\share\secret.txt`,
		},
	})

	if want := []string{"docs/"}; !reflect.DeepEqual(got.Layout, want) {
		t.Fatalf("Layout=%v want %v", got.Layout, want)
	}
	if want := []string{"docs/INSTALL.md"}; !reflect.DeepEqual(got.ProjectFiles, want) {
		t.Fatalf("ProjectFiles=%v want %v", got.ProjectFiles, want)
	}
}

func TestRenderHonorsLineAndWidthBudgets(t *testing.T) {
	seed := Build(Input{
		CWD:       "/repo/Zero",
		GitBranch: "feature/very-long-branch-name",
		Paths: []string{
			"averyveryveryverylongdirectoryname/averyveryveryverylongfilename.go",
			"cmd/zero/main.go",
			"docs/INSTALL.md",
			"docs/STREAM_JSON_PROTOCOL.md",
			"go.mod",
			"package.json",
			"AGENTS.md",
			"ZERO.md",
		},
	})

	got := Render(seed, RenderOptions{MaxLines: 5, Width: 42})
	lines := strings.Split(got, "\n")
	if len(lines) > 5 {
		t.Fatalf("line count=%d want <= 5:\n%s", len(lines), got)
	}
	for _, line := range lines {
		if len(line) > 42 {
			t.Fatalf("line %q length=%d exceeds width", line, len(line))
		}
	}
	if !strings.Contains(got, "...") {
		t.Fatalf("Render should indicate clipping when constrained:\n%s", got)
	}
}

func TestRenderClampsOnRuneBoundaries(t *testing.T) {
	got := clampLineNoFlag("café au lait", 7)

	if got != "café..." {
		t.Fatalf("clamped line = %q", got)
	}
	if strings.ContainsRune(got, '\uFFFD') {
		t.Fatalf("clamped line split a rune: %q", got)
	}
}

func TestBuildFromWorkspaceUsesWorkspaceIndexWithoutGit(t *testing.T) {
	root := t.TempDir()
	writeSeedFile(t, root, "go.mod", "module example.test/zero\n")
	writeSeedFile(t, root, "cmd/zero/main.go", "package main\n")
	writeSeedFile(t, root, "docs/INSTALL.md", "# Install\n")
	writeSeedFile(t, root, "node_modules/pkg/index.js", "ignored")

	got, err := BuildFromWorkspace(root, GitInfo{Branch: "main", Summary: "clean"})
	if err != nil {
		t.Fatalf("BuildFromWorkspace: %v", err)
	}

	if got.GitSummary != "clean" {
		t.Fatalf("GitSummary=%q want clean", got.GitSummary)
	}
	if want := []string{"go.mod", "docs/INSTALL.md"}; !reflect.DeepEqual(got.ProjectFiles, want) {
		t.Fatalf("ProjectFiles=%v want %v", got.ProjectFiles, want)
	}
	if contains(got.Layout, "node_modules/") {
		t.Fatalf("Layout should inherit workspaceindex skip rules, got %v", got.Layout)
	}
}

func TestBuildFromWorkspaceNamesTheRootOfALargeRepository(t *testing.T) {
	root := t.TempDir()
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(home, ".config"))
	t.Setenv("GIT_CONFIG_GLOBAL", os.DevNull)
	t.Setenv("GIT_CONFIG_NOSYSTEM", "1")
	testutil.ClearGitLocation(t)
	for _, args := range [][]string{{"init"}, {"status", "--ignored=matching"}} {
		if output, err := exec.Command("git", append([]string{"-C", root}, args...)...).CombinedOutput(); err != nil {
			t.Skipf("needs git 2.16 or later: git %v: %v: %s", args, err, output)
		}
	}
	writeSeedFile(t, root, ".gitignore", "/out/\n*.log\nSTREAM_JSON_PROTOCOL.md\n")
	for _, rel := range []string{
		"api/main.go", "docs/INSTALL.md", "docs/STREAM_JSON_PROTOCOL.md", "go.mod", "package.json", "server/main.go", "web/index.ts",
		"assets/icon.png", "debug.log", "logo.png", "node_modules/pkg/index.js", "out/x.js", "target/x.go",
	} {
		writeSeedFile(t, root, rel, "")
	}
	writeSeedFile(t, root, "venv/.gitignore", "*\n")
	writeSeedFile(t, root, "venv/lib/x.py", "")
	// Windows may refuse this. There is nothing to skip then.
	_ = os.Symlink("go.mod", filepath.Join(root, "link"))

	check := func(name, path string, wantProjectFiles []string, wantLayout ...string) {
		t.Run(name, func(t *testing.T) {
			trace := filepath.Join(t.TempDir(), "trace")
			t.Setenv("GIT_TRACE", trace)
			t.Setenv("PATH", path)
			got, err := BuildFromWorkspace(root, GitInfo{})
			if err != nil {
				t.Fatalf("BuildFromWorkspace: %v", err)
			}
			if !reflect.DeepEqual(got.Layout, wantLayout) {
				t.Errorf("Layout=%v want %v", got.Layout, wantLayout)
			}
			if !reflect.DeepEqual(got.ProjectFiles, wantProjectFiles) {
				t.Errorf("ProjectFiles=%v want %v", got.ProjectFiles, wantProjectFiles)
			}
			// Without git there is no trace.
			calls, _ := os.ReadFile(trace)
			if lookups := strings.Count(string(calls), "built-in: git status"); lookups > 1 {
				t.Errorf("git was asked %d times for the ignored files", lookups)
			}
		})
	}
	for _, size := range []string{"small", "large"} {
		if size == "large" {
			for i := range workspaceindex.DefaultMaxFiles {
				writeSeedFile(t, root, fmt.Sprintf("api/%04d.go", i), "")
			}
		}
		check(size+" with git", os.Getenv("PATH"),
			[]string{"go.mod", "package.json", "docs/INSTALL.md"},
			".gitignore", "api/", "docs/", "go.mod", "package.json", "server/", "target/", "web/")
		check(size+" without git", t.TempDir(),
			[]string{"go.mod", "package.json", "docs/INSTALL.md", "docs/STREAM_JSON_PROTOCOL.md"},
			".gitignore", "api/", "debug.log", "docs/", "go.mod", "out/", "package.json", "server/", "web/")
	}
}

func TestBuildFromWorkspaceLimitsTheLayoutOfACutScan(t *testing.T) {
	t.Setenv("PATH", t.TempDir()) // no git
	root := t.TempDir()
	want := []string{}
	for i := range defaultMaxLayoutEntries + 1 {
		// The only file is deeper than the scan goes.
		writeSeedFile(t, root, fmt.Sprintf("dir%02d/1/2/3/4/5/6/7/main.go", i), "")
		want = append(want, fmt.Sprintf("dir%02d/", i))
	}

	got, err := BuildFromWorkspace(root, GitInfo{})
	if err != nil {
		t.Fatalf("BuildFromWorkspace: %v", err)
	}
	if want = want[:defaultMaxLayoutEntries]; !reflect.DeepEqual(got.Layout, want) {
		t.Errorf("Layout=%v want %v", got.Layout, want)
	}
	if !got.Truncated {
		t.Error("the seed does not say that the layout is cut")
	}
}

// endingContext is done after its error was asked for a number of times.
type endingContext struct {
	context.Context
	left int
}

func (ctx *endingContext) Err() error {
	if ctx.left--; ctx.left < 0 {
		return context.Canceled
	}
	return nil
}

func TestBuildFromWorkspaceEndsWithTheContextOfItsLookup(t *testing.T) {
	t.Setenv("PATH", t.TempDir()) // no git
	root := t.TempDir()
	// The first file is deeper than the scan goes.
	for _, rel := range []string{"a/1/2/3/4/5/6/7/main.go", "b/main.go", "go.mod"} {
		writeSeedFile(t, root, rel, "")
	}
	// Read in parts of 256, once for each of the two project files that docs can hold.
	const images = 600
	for i := range images {
		writeSeedFile(t, root, fmt.Sprintf("docs/%d.png", i), "")
	}
	writeSeedFile(t, root, "docs/z.md", "")
	ctx := &endingContext{Context: context.Background(), left: math.MaxInt}
	ignored := workspaceindex.LookUpIgnored(ctx, root)

	start := ctx.left
	if _, err := workspaceindex.Scan(root, workspaceindex.Options{MaxDepth: workspaceindex.DefaultMaxDepth, Ignored: ignored}); err != nil {
		t.Fatalf("Scan: %v", err)
	}
	scan := start - ctx.left
	start = ctx.left
	if _, err := BuildFromWorkspace(root, GitInfo{Ignored: ignored}); err != nil {
		t.Fatalf("BuildFromWorkspace: %v", err)
	}
	reading := start - ctx.left - scan
	if parts := 2 * (images/256 + 1); reading < parts {
		t.Errorf("looked %d times whether to go on, want at least %d for the parts of docs", reading, parts)
	}
	// The scan still gets to its end, and the reading of the root does not.
	for looks := range reading {
		ctx.left = scan + looks
		if got, err := BuildFromWorkspace(root, GitInfo{Ignored: ignored}); !errors.Is(err, context.Canceled) {
			t.Errorf("done after %d looks: got %+v, %v", looks, got, err)
		}
	}
}

func writeSeedFile(t *testing.T, root, rel, contents string) {
	t.Helper()
	path := filepath.Join(root, filepath.FromSlash(rel))
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatalf("MkdirAll: %v", err)
	}
	if err := os.WriteFile(path, []byte(contents), 0o644); err != nil {
		t.Fatalf("WriteFile: %v", err)
	}
}

func contains(values []string, want string) bool {
	for _, value := range values {
		if value == want {
			return true
		}
	}
	return false
}
