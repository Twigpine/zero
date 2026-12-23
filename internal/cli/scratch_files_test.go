package cli

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/Twigpine/zero/internal/testutil"
)

func runGitForScratchTest(t *testing.T, dir string, args ...string) {
	t.Helper()
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not available")
	}
	testutil.ClearGitLocation(t)
	cmd := exec.Command("git", append([]string{"-C", dir}, args...)...)
	cmd.Env = append(os.Environ(),
		"GIT_AUTHOR_NAME=test", "GIT_AUTHOR_EMAIL=test@example.com",
		"GIT_COMMITTER_NAME=test", "GIT_COMMITTER_EMAIL=test@example.com",
	)
	if output, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("git %v: %v\n%s", args, err, output)
	}
}

func TestScratchFileWarningFlagsUntrackedCreatedFile(t *testing.T) {
	root := t.TempDir()
	runGitForScratchTest(t, root, "init")
	if err := os.WriteFile(filepath.Join(root, "README.md"), []byte("hi"), 0o644); err != nil {
		t.Fatal(err)
	}
	runGitForScratchTest(t, root, "add", "README.md")
	runGitForScratchTest(t, root, "commit", "-m", "init")
	baseline := scratchFileSnapshot(t.Context(), root)

	scratchPath := filepath.Join(root, "_debug file.py")
	if err := os.WriteFile(scratchPath, []byte("print('debug')"), 0o644); err != nil {
		t.Fatal(err)
	}

	warning := scratchFileWarning(t.Context(), root, baseline)
	if warning == "" {
		t.Fatal("expected a warning about the untracked scratch file")
	}
	if !strings.Contains(warning, "_debug file.py") {
		t.Fatalf("expected warning to mention _debug file.py, got %q", warning)
	}
}

func TestScratchFileWarningDetectsShellCreatedScratchFile(t *testing.T) {
	root := t.TempDir()
	runGitForScratchTest(t, root, "init")
	if err := os.WriteFile(filepath.Join(root, "README.md"), []byte("hi"), 0o644); err != nil {
		t.Fatal(err)
	}
	runGitForScratchTest(t, root, "add", "README.md")
	runGitForScratchTest(t, root, "commit", "-m", "init")
	baseline := scratchFileSnapshot(t.Context(), root)

	// Simulate a shell heredoc/redirect creating a scratch file. The warning is
	// based on the git before/after state, not only FileTracker-created paths.
	if err := os.WriteFile(filepath.Join(root, "_fix_test.py"), []byte("print('debug')"), 0o644); err != nil {
		t.Fatal(err)
	}

	warning := scratchFileWarning(t.Context(), root, baseline)
	if !strings.Contains(warning, "_fix_test.py") {
		t.Fatalf("expected warning to mention shell-created _fix_test.py, got %q", warning)
	}
}

func TestScratchFileWarningSilentForNormalDeliverableFile(t *testing.T) {
	root := t.TempDir()
	runGitForScratchTest(t, root, "init")
	if err := os.WriteFile(filepath.Join(root, "README.md"), []byte("hi"), 0o644); err != nil {
		t.Fatal(err)
	}
	runGitForScratchTest(t, root, "add", "README.md")
	runGitForScratchTest(t, root, "commit", "-m", "init")
	baseline := scratchFileSnapshot(t.Context(), root)

	if err := os.WriteFile(filepath.Join(root, "app.py"), []byte("print('app')"), 0o644); err != nil {
		t.Fatal(err)
	}
	if warning := scratchFileWarning(t.Context(), root, baseline); warning != "" {
		t.Fatalf("expected no warning for a normal new deliverable file, got %q", warning)
	}
}

func TestScratchFileWarningSilentForUnderscoreDeliverableFile(t *testing.T) {
	root := t.TempDir()
	runGitForScratchTest(t, root, "init")
	if err := os.WriteFile(filepath.Join(root, "README.md"), []byte("hi"), 0o644); err != nil {
		t.Fatal(err)
	}
	runGitForScratchTest(t, root, "add", "README.md")
	runGitForScratchTest(t, root, "commit", "-m", "init")
	baseline := scratchFileSnapshot(t.Context(), root)

	if err := os.WriteFile(filepath.Join(root, "_generated.go"), []byte("package main\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if warning := scratchFileWarning(t.Context(), root, baseline); warning != "" {
		t.Fatalf("expected no warning for an underscore-prefixed deliverable file, got %q", warning)
	}
}

func TestScratchFileWarningSilentWhenFileIsTracked(t *testing.T) {
	root := t.TempDir()
	runGitForScratchTest(t, root, "init")
	baseline := scratchFileSnapshot(t.Context(), root)
	trackedPath := filepath.Join(root, "_debug.py")
	if err := os.WriteFile(trackedPath, []byte("print('app')"), 0o644); err != nil {
		t.Fatal(err)
	}
	runGitForScratchTest(t, root, "add", "_debug.py")
	runGitForScratchTest(t, root, "commit", "-m", "init")

	// A scratch-like file subsequently staged/committed by the
	// model itself is no longer a loose scratch file, so no warning.
	if warning := scratchFileWarning(t.Context(), root, baseline); warning != "" {
		t.Fatalf("expected no warning for a tracked file, got %q", warning)
	}
}

func TestScratchFileWarningSilentWhenNoFilesCreated(t *testing.T) {
	root := t.TempDir()
	runGitForScratchTest(t, root, "init")
	baseline := scratchFileSnapshot(t.Context(), root)
	if warning := scratchFileWarning(t.Context(), root, baseline); warning != "" {
		t.Fatalf("expected no warning when nothing was created, got %q", warning)
	}
}

func TestScratchFileWarningSilentWhenFileWasRemovedAgain(t *testing.T) {
	root := t.TempDir()
	runGitForScratchTest(t, root, "init")
	baseline := scratchFileSnapshot(t.Context(), root)
	scratchPath := filepath.Join(root, "_debug.py")
	if err := os.WriteFile(scratchPath, []byte("print('debug')"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(scratchPath); err != nil {
		t.Fatal(err)
	}
	// The model created and then cleaned up its own scratch file — nothing to warn about.
	if warning := scratchFileWarning(t.Context(), root, baseline); warning != "" {
		t.Fatalf("expected no warning for a removed file, got %q", warning)
	}
}

func TestScratchFileWarningSilentForPreexistingScratchFile(t *testing.T) {
	root := t.TempDir()
	runGitForScratchTest(t, root, "init")
	if err := os.WriteFile(filepath.Join(root, "_debug.py"), []byte("print('debug')"), 0o644); err != nil {
		t.Fatal(err)
	}
	baseline := scratchFileSnapshot(t.Context(), root)

	if warning := scratchFileWarning(t.Context(), root, baseline); warning != "" {
		t.Fatalf("expected no warning for a pre-existing scratch file, got %q", warning)
	}
}

func TestScratchFileWarningSilentWhenNotAGitRepo(t *testing.T) {
	root := t.TempDir()
	scratchPath := filepath.Join(root, "_debug.py")
	if err := os.WriteFile(scratchPath, []byte("print('debug')"), 0o644); err != nil {
		t.Fatal(err)
	}
	if warning := scratchFileWarning(t.Context(), root, scratchFileSnapshot(t.Context(), root)); warning != "" {
		t.Fatalf("expected no warning outside a git repo, got %q", warning)
	}
}

// Quitting waits for a cancelled run to end, so git must not keep one going. A
// filter from the user's own config stands in for a git call that takes long.
func TestScratchFileSnapshotReturnsWhenItsRunIsCancelled(t *testing.T) {
	root := t.TempDir()
	runGitForScratchTest(t, root, "init")
	for name, content := range map[string]string{"notes.txt": "notes\n", ".gitattributes": "notes.txt filter=slow\n"} {
		if err := os.WriteFile(filepath.Join(root, name), []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	runGitForScratchTest(t, root, "add", ".")
	runGitForScratchTest(t, root, "commit", "-m", "init")
	// The size still matches and the time does not, so git reads the file again,
	// and that runs the filter.
	past := time.Now().Add(-time.Hour)
	if err := os.Chtimes(filepath.Join(root, "notes.txt"), past, past); err != nil {
		t.Fatal(err)
	}

	home := t.TempDir()
	running := filepath.Join(home, "running")
	marker := "'" + filepath.ToSlash(running) + "'"
	gitConfig := filepath.Join(home, ".gitconfig")
	filter := "[filter \"slow\"]\n\tclean = \"touch " + marker + "; while [ -e " + marker + " ]; do sleep 0.1; done; cat\"\n"
	if err := os.WriteFile(gitConfig, []byte(filter), 0o644); err != nil {
		t.Fatal(err)
	}
	t.Setenv("HOME", home)
	t.Setenv("GIT_CONFIG_GLOBAL", gitConfig)
	t.Cleanup(func() {
		// Removing the marker ends the filter. Windows keeps the folder until the
		// last process started in it is gone.
		for deadline := time.Now().Add(30 * time.Second); time.Now().Before(deadline); time.Sleep(10 * time.Millisecond) {
			_ = os.Remove(running)
			if os.RemoveAll(root) == nil {
				return
			}
		}
	})

	// Long enough that only the cancel can end the wait in time.
	limit := gitUntrackedTimeout
	gitUntrackedTimeout = 10 * time.Minute
	t.Cleanup(func() { gitUntrackedTimeout = limit })

	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	returned := make(chan struct{})
	go func() {
		defer close(returned)
		scratchFileSnapshot(ctx, root)
	}()
	for {
		if _, err := os.Stat(running); err == nil {
			break
		}
		select {
		case <-returned:
			t.Fatal("SETUP INVALID: git ended without running the filter")
		case <-time.After(10 * time.Millisecond):
		}
	}
	cancel()
	select {
	case <-returned:
	case <-time.After(20 * time.Second):
		t.Error("a cancelled run still waits for what git started")
	}
}
