package tools

import (
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
)

func installFileWriteSync(t *testing.T, file func(*os.File) error, directory func(*os.Root, string) error) {
	t.Helper()
	priorFile, priorDirectory := fileWriteSync, fileWriteSyncDirectory
	fileWriteSync, fileWriteSyncDirectory = file, directory
	t.Cleanup(func() { fileWriteSync, fileWriteSyncDirectory = priorFile, priorDirectory })
}

// missingFile is what contentOf returns for a file that does not exist.
const missingFile = "(missing)"

// syncedWrites are the ways a file tool publishes "new\n" to sub/file.txt.
var syncedWrites = []struct {
	name, before string
	run          func(root string) Result
}{
	{"write_file create", missingFile, func(root string) Result {
		return NewScopedWriteFileTool(root, nil).Run(context.Background(), map[string]any{
			"path": "sub/file.txt", "content": "new\n",
		})
	}},
	{"write_file overwrite", "old\n", func(root string) Result {
		return NewScopedWriteFileTool(root, nil).Run(context.Background(), map[string]any{
			"path": "sub/file.txt", "content": "new\n", "overwrite": true,
		})
	}},
	{"edit_file", "old\n", func(root string) Result {
		return NewScopedEditFileTool(root, nil).Run(context.Background(), map[string]any{
			"path": "sub/file.txt", "old_string": "old", "new_string": "new",
		})
	}},
	{"apply_patch add", missingFile, func(root string) Result {
		return NewScopedApplyPatchTool(root, nil).Run(context.Background(), map[string]any{
			"patch": "*** Begin Patch\n*** Add File: sub/file.txt\n+new\n*** End Patch\n",
		})
	}},
	{"apply_patch update", "old\n", func(root string) Result {
		return NewScopedApplyPatchTool(root, nil).Run(context.Background(), map[string]any{
			"patch": "*** Begin Patch\n*** Update File: sub/file.txt\n@@\n-old\n+new\n*** End Patch\n",
		})
	}},
}

func prepareSyncedWrite(t *testing.T, before string) (root, target string) {
	t.Helper()
	root = t.TempDir()
	target = filepath.Join(root, "sub", "file.txt")
	if err := os.Mkdir(filepath.Dir(target), 0o755); err != nil {
		t.Fatal(err)
	}
	if before != missingFile {
		if err := os.WriteFile(target, []byte(before), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return root, target
}

func contentOf(t *testing.T, path string) string {
	t.Helper()
	content, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return missingFile
	}
	if err != nil {
		t.Fatal(err)
	}
	return string(content)
}

// The complete staged file is synced while the target is still the old one, and
// the directory is synced once the target is the new one.
func TestFileToolsSyncTheFileBeforeAndTheDirectoryAfterPublishing(t *testing.T) {
	for _, write := range syncedWrites {
		t.Run(write.name, func(t *testing.T) {
			root, target := prepareSyncedWrite(t, write.before)
			var events []string
			installFileWriteSync(t, func(file *os.File) error {
				events = append(events, "file")
				// Read through the handle: Windows refuses to open the file again.
				staged, err := io.ReadAll(io.NewSectionReader(file, 0, 1024))
				if err != nil || string(staged) != "new\n" {
					t.Errorf("synced file holds %q, %v, want the complete new content", staged, err)
				}
				if got := contentOf(t, target); got != write.before {
					t.Errorf("target holds %q during the file sync, want %q", got, write.before)
				}
				return file.Sync()
			}, func(root *os.Root, name string) error {
				events = append(events, "directory "+filepath.ToSlash(name))
				if got := contentOf(t, target); got != "new\n" {
					t.Errorf("target holds %q during the directory sync, want the new content", got)
				}
				return syncRootedDirectory(root, name)
			})

			if result := write.run(root); result.Status != StatusOK {
				t.Fatalf("status %s: %s", result.Status, result.Output)
			}
			if want := []string{"file", "directory sub"}; !slices.Equal(events, want) {
				t.Fatalf("syncs = %q, want %q", events, want)
			}
		})
	}
}

func TestFileToolsRefuseTheWriteWhenTheFileSyncFails(t *testing.T) {
	for _, write := range syncedWrites {
		t.Run(write.name, func(t *testing.T) {
			root, target := prepareSyncedWrite(t, write.before)
			syncs := 0
			installFileWriteSync(t,
				func(*os.File) error {
					syncs++
					return errors.New("injected file sync failure")
				},
				func(*os.Root, string) error {
					t.Error("the directory was synced although nothing was published")
					return nil
				})

			result := write.run(root)
			if result.Status != StatusError || !strings.Contains(result.Output, "injected file sync failure") {
				t.Fatalf("status %s, want the sync failure: %s", result.Status, result.Output)
			}
			if syncs != 1 {
				t.Fatalf("syncs = %d, want 1", syncs)
			}
			if got := contentOf(t, target); got != write.before {
				t.Fatalf("target holds %q, want %q", got, write.before)
			}
			entries, err := os.ReadDir(filepath.Dir(target))
			if err != nil {
				t.Fatal(err)
			}
			for _, entry := range entries {
				if entry.Name() != "file.txt" {
					t.Errorf("side file %s was left behind", entry.Name())
				}
			}
		})
	}
}

// The file is in place by then, so reporting a failure would be wrong.
func TestFileToolsSucceedWhenTheDirectorySyncFails(t *testing.T) {
	for _, write := range syncedWrites {
		t.Run(write.name, func(t *testing.T) {
			root, target := prepareSyncedWrite(t, write.before)
			syncs := 0
			installFileWriteSync(t, fileWriteSync, func(*os.Root, string) error {
				syncs++
				return errors.New("injected directory sync failure")
			})

			if result := write.run(root); result.Status != StatusOK {
				t.Fatalf("status %s: %s", result.Status, result.Output)
			}
			if got := contentOf(t, target); got != "new\n" {
				t.Fatalf("target holds %q, want the new content", got)
			}
			if syncs != 1 {
				t.Fatalf("syncs = %d, want 1", syncs)
			}
		})
	}
}

// A create can be published although its staging name could not be removed. The
// directory is synced then too, and the cleanup error is the one reported.
func TestCreateSyncsTheDirectoryAfterACleanupFailure(t *testing.T) {
	root, target := prepareSyncedWrite(t, missingFile)
	installFileWriteNoReplaceRename(t, func(*os.Root, string, string) error { return errors.ErrUnsupported })
	priorRemove := fileWriteRemove
	fileWriteRemove = func(*os.Root, string) error { return errors.New("injected cleanup failure") }
	t.Cleanup(func() { fileWriteRemove = priorRemove })
	syncs := 0
	installFileWriteSync(t, fileWriteSync, func(*os.Root, string) error {
		syncs++
		return errors.New("injected directory sync failure")
	})

	result := syncedWrites[0].run(root)
	if !strings.Contains(result.Output, "injected cleanup failure") || strings.Contains(result.Output, "directory sync") {
		t.Fatalf("status %s, want only the cleanup failure: %s", result.Status, result.Output)
	}
	if got := contentOf(t, target); got != "new\n" || syncs != 1 {
		t.Fatalf("target holds %q after %d directory syncs", got, syncs)
	}
}

func TestSyncRootedDirectory(t *testing.T) {
	root, err := os.OpenRoot(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	if err := syncRootedDirectory(root, "."); err != nil {
		t.Errorf("syncing a directory: %v", err)
	}
	// Windows skips the directory, so it does not notice that it is missing.
	if err := syncRootedDirectory(root, "missing"); (err == nil) != (runtime.GOOS == "windows") {
		t.Errorf("syncing a missing directory: %v", err)
	}
}

// Without hard links apply_patch copies the staged file into a second one,
// which needs its own sync.
func TestPatchCopyFallbackSyncsTheCopy(t *testing.T) {
	for name, syncErr := range map[string]error{"synced": nil, "failed": errors.New("injected file sync failure")} {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			if err := os.WriteFile(filepath.Join(dir, "staged.tmp"), []byte("new\n"), 0o600); err != nil {
				t.Fatal(err)
			}
			root, err := os.OpenRoot(dir)
			if err != nil {
				t.Fatal(err)
			}
			defer root.Close()
			target := filepath.Join(dir, "file.txt")
			syncs := 0
			installFileWriteSync(t, func(file *os.File) error {
				syncs++
				synced, err := file.Stat()
				if err != nil {
					t.Fatal(err)
				}
				if info, err := os.Stat(target); err != nil || !os.SameFile(synced, info) {
					t.Errorf("synced another file than the copy: %v", err)
				}
				if got := contentOf(t, target); got != "new\n" {
					t.Errorf("synced copy holds %q, want the complete content", got)
				}
				return syncErr
			}, fileWriteSyncDirectory)

			published, err := copyStructuredPatchNoReplace(root, "staged.tmp", "file.txt", 0o644, nil, nil)
			if !errors.Is(err, syncErr) || published != (syncErr == nil) {
				t.Fatalf("published = %v, err = %v", published, err)
			}
			if syncs != 1 {
				t.Fatalf("syncs = %d, want 1", syncs)
			}
			if syncErr != nil && contentOf(t, target) != missingFile {
				t.Fatal("the copy was left behind")
			}
		})
	}
}
