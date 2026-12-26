package worktrees

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"

	"github.com/Twigpine/zero/internal/testutil"
)

// Runs that start in the same second each get a worktree of their own, also when the
// first one is over and has left its files there.
func TestRunsInTheSameSecondDoNotShareAWorktree(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not available")
	}
	testutil.ClearGitLocation(t)
	repository := t.TempDir()
	for _, args := range [][]string{
		{"init", "--quiet"},
		{"-c", "user.name=zero", "-c", "user.email=zero@example.com", "commit", "--quiet", "--allow-empty", "-m", "initial"},
	} {
		command := exec.Command("git", args...)
		command.Dir = repository
		if out, err := command.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
	}
	now := time.Now()
	options := Options{Cwd: repository, BaseDir: t.TempDir(), Now: func() time.Time { return now }, LeasePID: os.Getpid()}

	first, err := Prepare(context.Background(), options)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(first.Path, "left"), nil, 0o644); err != nil {
		t.Fatal(err)
	}
	second, err := Prepare(context.Background(), options)
	if err != nil {
		t.Fatalf("while the first run is active: %v", err)
	}
	if err := Release(context.Background(), options, first.Path); err != nil {
		t.Fatal(err)
	}
	third, err := Prepare(context.Background(), options)
	if err != nil {
		t.Fatal(err)
	}
	for name, result := range map[string]Result{"second": second, "third": third} {
		if _, err := os.Stat(filepath.Join(result.Path, "left")); result.Reused || !os.IsNotExist(err) {
			t.Errorf("the %s run got the worktree of the first one: %+v", name, result)
		}
	}
	if second.Path == third.Path {
		t.Errorf("the second and the third run share %s", second.Path)
	}
}
