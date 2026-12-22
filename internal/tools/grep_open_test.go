package tools

import (
	"context"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// Resolving a path looks at every folder from the drive or file system root
// down. Doing that for each file made up most of the time of a search on
// Windows. The search therefore has to cost the same per file no matter how deep
// the workspace is. Counting allocations shows this without measuring time.
func TestGrepCostPerFileDoesNotGrowWithFolderDepth(t *testing.T) {
	const files, extraFolders = 20, 20
	perFile := func(workspace string) float64 {
		for i := range files {
			writeTestFile(t, filepath.Join(workspace, "many", fmt.Sprintf("f%02d.txt", i)), "text\n")
		}
		writeTestFile(t, filepath.Join(workspace, "one", "f00.txt"), "text\n")
		tool := NewGrepTool(workspace)
		search := func(folder string, matches int) float64 {
			return testing.AllocsPerRun(1, func() {
				result := tool.Run(context.Background(), map[string]any{"pattern": "text", "path": folder, "output_mode": "count"})
				if want := fmt.Sprintf("%d matches found", matches); result.Output != want {
					t.Fatalf("output = %q, want %q", result.Output, want)
				}
			})
		}
		// The search with one file takes out what a search costs once.
		return (search("many", files) - search("one", 1)) / (files - 1)
	}

	base := t.TempDir()
	shallow := perFile(filepath.Join(base, "s"))
	deep := perFile(filepath.Join(base, strings.Repeat("d/", extraFolders)))
	if extra := deep - shallow; extra >= extraFolders {
		t.Fatalf("%d more folders above the workspace cost %.0f more allocations per file, so the search resolves them for every file", extraFolders, extra)
	}
}

// The walk lists a regular file, then one of its folders is replaced by a link
// that leaves the workspace. The open has to notice.
func TestOpenGrepFileRefusesFolderSwappedForOutsideLink(t *testing.T) {
	workspace, root := openGrepTestRoot(t)
	outside := t.TempDir()
	writeTestFile(t, filepath.Join(outside, "file.txt"), "outside\n")
	writeTestFile(t, filepath.Join(workspace, "sub", "file.txt"), "inside\n")
	listed := filepath.Join(workspace, "sub", "file.txt")

	if got := readGrepFile(t, root, workspace, listed); got != "sub/file.txt: inside\n" {
		t.Fatalf("before the swap: %q", got)
	}
	if err := os.RemoveAll(filepath.Join(workspace, "sub")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, filepath.Join(workspace, "sub")); err != nil {
		t.Skipf("symlinks unsupported: %v", err)
	}
	if got := readGrepFile(t, root, workspace, listed); got != "" {
		t.Fatalf("after the swap the search read a file outside the workspace: %q", got)
	}
}

// The rooted open refuses some files that opening by path allows, for example
// below a folder that may be entered but not listed. They are still searched.
func TestOpenGrepFileFallsBackToThePath(t *testing.T) {
	workspace, root := openGrepTestRoot(t)
	writeTestFile(t, filepath.Join(workspace, "sub", "file.txt"), "inside\n")
	if err := root.Close(); err != nil {
		t.Fatal(err)
	}
	if got := readGrepFile(t, root, workspace, filepath.Join(workspace, "sub", "file.txt")); got != "sub/file.txt: inside\n" {
		t.Fatalf("got %q, want the file opened by its path", got)
	}
}

// A link inside the workspace is searched under the name of its target, and the
// name of the target decides whether the file is skipped.
func TestGrepReportsLinkInsideWorkspaceUnderItsTarget(t *testing.T) {
	workspace := t.TempDir()
	writeTestFile(t, filepath.Join(workspace, "real", "one.txt"), "needle\n")
	writeTestFile(t, filepath.Join(workspace, "real", "two.png"), "needle\n")
	for link, target := range map[string]string{"link.png": "one.txt", "link.txt": "two.png"} {
		if err := os.Symlink(filepath.Join("real", target), filepath.Join(workspace, link)); err != nil {
			t.Skipf("symlinks unsupported: %v", err)
		}
	}
	result := NewGrepTool(workspace).Run(context.Background(), map[string]any{"pattern": "needle"})
	if want := "real/one.txt:1: needle\nreal/one.txt:1: needle"; result.Output != want {
		t.Fatalf("output = %q, want %q", result.Output, want)
	}
}

func openGrepTestRoot(t *testing.T) (string, *os.Root) {
	t.Helper()
	workspace, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	root, err := os.OpenRoot(workspace)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = root.Close() })
	return workspace, root
}

// readGrepFile returns "path: content" for a file the search would read, and ""
// for one it leaves out.
func readGrepFile(t *testing.T, root *os.Root, workspace string, file string) string {
	t.Helper()
	handle, relative, _, ok := openGrepFile(root, workspace, file)
	if !ok {
		return ""
	}
	defer handle.Close()
	content, err := io.ReadAll(handle)
	if err != nil {
		t.Fatal(err)
	}
	return relative + ": " + string(content)
}
