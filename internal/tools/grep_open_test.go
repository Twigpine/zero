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
	workspace, folders := openGrepTestFolders(t)
	outside := t.TempDir()
	writeTestFile(t, filepath.Join(outside, "file.txt"), "outside\n")
	writeTestFile(t, filepath.Join(workspace, "sub", "file.txt"), "inside\n")
	listed := filepath.Join(workspace, "sub", "file.txt")

	if got := readGrepFile(t, folders, workspace, listed); got != "sub/file.txt: inside\n" {
		t.Fatalf("before the swap: %q", got)
	}
	if err := os.RemoveAll(filepath.Join(workspace, "sub")); err != nil {
		t.Fatal(err)
	}
	linkDirForTool(t, outside, filepath.Join(workspace, "sub"))
	if got := readGrepFile(t, folders, workspace, listed); got != "" {
		t.Fatalf("after the swap the search read a file outside the workspace: %q", got)
	}
}

// The walk lists a regular file, then the file or its folder is replaced by a link
// that stays in the workspace. The search has to treat it like a link that was
// there from the start: report it under its target, and let the name of the target
// decide whether it is skipped.
func TestOpenGrepFileResolvesWhatBecameALink(t *testing.T) {
	for _, tc := range []struct {
		name, listed, link, target, want string
	}{
		{"file", "top.txt", "top.txt", "real/one.txt", "real/one.txt: one\n"},
		{"file to a skipped one", "top.txt", "top.txt", "real/two.png", ""},
		{"file to another folder", "sub/file.txt", "sub/file.txt", "real/one.txt", "real/one.txt: one\n"},
		{"folder", "sub/one.txt", "sub", "real", "real/one.txt: one\n"},
		{"folder further up", "sub/deep/one.txt", "sub", "real", "real/deep/one.txt: deep\n"},
	} {
		// Once with the folders of the file already open, and once without.
		for _, entered := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s entered %v", tc.name, entered), func(t *testing.T) {
				workspace, folders := openGrepTestFolders(t)
				for path, content := range map[string]string{
					"real/one.txt": "one\n", "real/two.png": "two\n", "real/deep/one.txt": "deep\n",
					"top.txt": "listed\n", "sub/file.txt": "listed\n", "sub/one.txt": "listed\n", "sub/deep/one.txt": "listed\n",
				} {
					writeTestFile(t, filepath.Join(workspace, filepath.FromSlash(path)), content)
				}
				listed := filepath.Join(workspace, filepath.FromSlash(tc.listed))
				if entered {
					if got := readGrepFile(t, folders, workspace, listed); got != tc.listed+": listed\n" {
						t.Fatalf("before the swap: %q", got)
					}
				}
				link := filepath.Join(workspace, filepath.FromSlash(tc.link))
				if err := os.RemoveAll(link); err != nil {
					t.Fatal(err)
				}
				// Relative, because os.Root follows no other link.
				target, err := filepath.Rel(filepath.Dir(link), filepath.Join(workspace, filepath.FromSlash(tc.target)))
				if err != nil {
					t.Fatal(err)
				}
				if err := os.Symlink(target, link); err != nil {
					t.Skipf("symlinks unsupported: %v", err)
				}
				if got := readGrepFile(t, folders, workspace, listed); got != tc.want {
					t.Fatalf("after the swap: %q, want %q", got, tc.want)
				}
			})
		}
	}
}

// The walk leaves a folder and comes back to one above it, and folders with the
// same name exist more than once.
func TestOpenGrepFileFollowsTheWalkBetweenFolders(t *testing.T) {
	workspace, folders := openGrepTestFolders(t)
	for _, path := range []string{"a/a/f.txt", "a/b/a/f.txt", "a/b/f.txt", "a/f.txt", "b/a/f.txt", "f.txt", "a/a/f.txt"} {
		writeTestFile(t, filepath.Join(workspace, filepath.FromSlash(path)), path)
		if got := readGrepFile(t, folders, workspace, filepath.Join(workspace, filepath.FromSlash(path))); got != path+": "+path {
			t.Fatalf("%s was read as %q", path, got)
		}
		if want := strings.Count(path, "/") + 1; len(folders.open) != want {
			t.Fatalf("%d folders are open at %s, want %d", len(folders.open), path, want)
		}
	}
}

// Going from folder to folder refuses some files that opening by path allows, for
// example below a folder that may be entered but not listed. They are still
// searched.
func TestOpenGrepFileFallsBackToThePath(t *testing.T) {
	workspace, folders := openGrepTestFolders(t)
	writeTestFile(t, filepath.Join(workspace, "sub", "file.txt"), "inside\n")
	if err := folders.open[0].root.Close(); err != nil {
		t.Fatal(err)
	}
	if got := readGrepFile(t, folders, workspace, filepath.Join(workspace, "sub", "file.txt")); got != "sub/file.txt: inside\n" {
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

func openGrepTestFolders(t *testing.T) (string, *grepFolders) {
	t.Helper()
	workspace, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	folders := newGrepFolders(workspace)
	if folders.open[0].root == nil {
		t.Fatal("the workspace could not be opened")
	}
	t.Cleanup(folders.close)
	return workspace, folders
}

// readGrepFile returns "path: content" for a file the search would read, and ""
// for one it leaves out.
func readGrepFile(t *testing.T, folders *grepFolders, workspace string, file string) string {
	t.Helper()
	handle, relative, _, ok := openGrepFile(folders, workspace, file)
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
