package cli

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/Twigpine/zero/internal/config"
	"github.com/Twigpine/zero/internal/sessions"
	"github.com/Twigpine/zero/internal/worktrees"
	"github.com/Twigpine/zero/internal/zeroruntime"
)

// `zero exec --resume` without an id used to continue the latest session of any
// project, which sent that project's conversation along with this one's request.
func TestExecResumeWithoutAnIDStaysInTheFolder(t *testing.T) {
	isolateCLIUserState(t)
	here, elsewhere, empty, worktree := t.TempDir(), t.TempDir(), t.TempDir(), t.TempDir()
	link := filepath.Join(t.TempDir(), "link")
	linked := os.Symlink(here, link) == nil

	clock := time.Date(2026, 6, 4, 10, 0, 0, 0, time.UTC)
	store := sessions.NewStore(sessions.StoreOptions{Now: func() time.Time {
		clock = clock.Add(time.Minute)
		return clock
	}})
	for _, session := range []struct{ id, cwd, said string }{
		{"in_worktree", worktree, "said in the worktree"},
		{"here", here, "said here"},
		{"elsewhere", elsewhere, "said elsewhere"},
		{"unknown_folder", "", "said somewhere"},
	} {
		if _, err := store.Create(sessions.CreateInput{SessionID: session.id, Cwd: session.cwd}); err != nil {
			t.Fatal(err)
		}
		if _, err := store.AppendEvent(session.id, sessions.AppendEventInput{
			Type: sessions.EventMessage, Payload: map[string]any{"role": "user", "content": session.said},
		}); err != nil {
			t.Fatal(err)
		}
	}

	run := func(cwd string, args ...string) (int, string, string) {
		t.Helper()
		provider := &capturingImageProvider{}
		var stdout, stderr bytes.Buffer
		code := runWithDeps(append([]string{"exec", "--resume"}, append(args, "--", "go on")...), &stdout, &stderr, appDeps{
			stdin:         strings.NewReader(""),
			getwd:         func() (string, error) { return cwd, nil },
			resolveConfig: func(string, config.Overrides) (config.ResolvedConfig, error) { return execResolvedConfig(), nil },
			newProvider:   func(config.ProviderProfile) (zeroruntime.Provider, error) { return provider, nil },
			prepareWorktree: func(context.Context, worktrees.Options) (worktrees.Result, error) {
				return worktrees.Result{Path: worktree}, nil
			},
			releaseWorktree: func(context.Context, worktrees.Options, string) error { return nil },
		})
		return code, provider.prompt, stderr.String()
	}

	code, _, stderr := run(empty)
	if code == exitSuccess || !strings.Contains(stderr, "No Zero session of this folder to resume") || !strings.Contains(stderr, "zero sessions list") {
		t.Errorf("folder without sessions: exit = %d, stderr = %q", code, stderr)
	}

	// The worktree is new to the session, so the folder it was made from counts.
	code, prompt, stderr := run(here, "--worktree")
	if code != exitSuccess || !strings.Contains(prompt, "said here") || strings.Contains(prompt, "said elsewhere") || strings.Contains(prompt, "said somewhere") {
		t.Errorf("with --worktree: exit = %d, prompt = %q, stderr = %q", code, prompt, stderr)
	}
	code, prompt, stderr = run(empty, "--worktree")
	if code != exitSuccess || !strings.Contains(prompt, "said in the worktree") {
		t.Errorf("worktree with its own session: exit = %d, prompt = %q, stderr = %q", code, prompt, stderr)
	}

	folders := []string{here}
	if linked {
		folders = append(folders, link)
	}
	for _, folder := range folders {
		code, prompt, stderr := run(folder)
		if code != exitSuccess || !strings.Contains(prompt, "said here") || strings.Contains(prompt, "said elsewhere") || strings.Contains(prompt, "said somewhere") {
			t.Errorf("in %s: exit = %d, prompt = %q, stderr = %q", folder, code, prompt, stderr)
		}
	}
}
