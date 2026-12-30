package cli

import (
	"bytes"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/Twigpine/zero/internal/cron"
)

func testCronStore(t *testing.T) *cron.Store {
	t.Helper()
	return cron.NewStore(cron.StoreOptions{RootDir: t.TempDir(), Now: func() time.Time { return time.Date(2026, 6, 9, 8, 0, 0, 0, time.UTC) }})
}

func TestCronAddListRemove(t *testing.T) {
	store := testCronStore(t)
	var out, errb bytes.Buffer
	now := func() time.Time { return time.Date(2026, 6, 9, 8, 0, 0, 0, time.UTC) }

	if code := runCronWith(store, now, []string{"add", "0 9 * * *", "--prompt", "daily"}, &out, &errb); code != 0 {
		t.Fatalf("add exit=%d err=%s", code, errb.String())
	}
	jobs, err := store.List()
	if err != nil {
		t.Fatalf("List: %v", err)
	}
	if len(jobs) != 1 || jobs[0].Expr != "0 9 * * *" || jobs[0].Prompt != "daily" {
		t.Fatalf("job not stored: %+v", jobs)
	}
	if jobs[0].NextRunAt.IsZero() {
		t.Fatal("NextRunAt should be set on add")
	}

	out.Reset()
	if code := runCronWith(store, now, []string{"list"}, &out, &errb); code != 0 {
		t.Fatalf("list exit=%d", code)
	}
	if !strings.Contains(out.String(), jobs[0].ID) || !strings.Contains(out.String(), "0 9 * * *") {
		t.Fatalf("list output missing job:\n%s", out.String())
	}

	if code := runCronWith(store, now, []string{"pause", jobs[0].ID}, &out, &errb); code != 0 {
		t.Fatalf("pause exit=%d", code)
	}
	j, err := store.Get(jobs[0].ID)
	if err != nil {
		t.Fatalf("Get: %v", err)
	}
	if j.Status != cron.StatusPaused {
		t.Fatalf("pause did not persist, status=%q", j.Status)
	}

	if code := runCronWith(store, now, []string{"rm", jobs[0].ID}, &out, &errb); code != 0 {
		t.Fatalf("rm exit=%d", code)
	}
	jobs, err = store.List()
	if err != nil {
		t.Fatalf("List: %v", err)
	}
	if len(jobs) != 0 {
		t.Fatalf("expected removed, got %v", jobs)
	}
}

func TestCronAddRejectsBadExpr(t *testing.T) {
	store := testCronStore(t)
	var out, errb bytes.Buffer
	now := func() time.Time { return time.Now() }
	if code := runCronWith(store, now, []string{"add", "99 * * * *", "--prompt", "x"}, &out, &errb); code == 0 {
		t.Fatal("expected non-zero exit for invalid cron expr")
	}
	if !strings.Contains(errb.String(), "minute") {
		t.Fatalf("error should name the bad field, got %q", errb.String())
	}
}

// A job added in one folder has to run there, wherever `cron run` is started.
func TestCronJobRunsInTheFolderItWasAddedFrom(t *testing.T) {
	added := t.TempDir()
	if err := os.Mkdir(filepath.Join(added, "sub"), 0o755); err != nil {
		t.Fatal(err)
	}
	absolute := t.TempDir()
	for _, tc := range []struct {
		name string
		args []string
		want string
	}{
		{name: "no --cwd", want: added},
		{name: "relative --cwd", args: []string{"--cwd", "sub"}, want: filepath.Join(added, "sub")},
		{name: "absolute --cwd", args: []string{"--cwd=" + absolute}, want: absolute},
	} {
		t.Run(tc.name, func(t *testing.T) {
			store := testCronStore(t)
			now := func() time.Time { return time.Date(2026, 6, 9, 8, 0, 0, 0, time.UTC) }
			var out, errb bytes.Buffer
			t.Chdir(added)
			args := append([]string{"add", "0 9 * * *", "--prompt", "p", "--run-now"}, tc.args...)
			if code := runCronWith(store, now, args, &out, &errb); code != 0 {
				t.Fatalf("add exit=%d err=%s", code, errb.String())
			}

			t.Chdir(t.TempDir())
			var got string
			exec := func(args []string, _, _ io.Writer) int {
				if i := slices.Index(args, "--cwd"); i >= 0 {
					got = args[i+1]
				}
				return 0
			}
			if code := cronRun(store, now, []string{"--once"}, &out, &errb, exec); code != 0 {
				t.Fatalf("run exit=%d err=%s", code, errb.String())
			}
			if got != tc.want {
				t.Fatalf("job ran with --cwd %q, want %q", got, tc.want)
			}
		})
	}
}

func TestCronAddRejectsMissingFolder(t *testing.T) {
	store := testCronStore(t)
	var out, errb bytes.Buffer
	missing := filepath.Join(t.TempDir(), "gone")
	if code := runCronWith(store, time.Now, []string{"add", "0 9 * * *", "--prompt", "p", "--cwd", missing}, &out, &errb); code != exitUsage {
		t.Fatalf("add exit=%d, want %d", code, exitUsage)
	}
	if jobs, _ := store.List(); len(jobs) != 0 {
		t.Fatalf("job was stored: %+v", jobs)
	}
}

func TestCronAddRejectsFolderThatExecWouldTrim(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("Windows drops a trailing space from folder names")
	}
	dir := filepath.Join(t.TempDir(), "repo ")
	if err := os.Mkdir(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	t.Chdir(dir)
	store := testCronStore(t)
	var out, errb bytes.Buffer
	if code := runCronWith(store, time.Now, []string{"add", "0 9 * * *", "--prompt", "p"}, &out, &errb); code != exitUsage {
		t.Fatalf("add exit=%d, want %d", code, exitUsage)
	}
	if jobs, _ := store.List(); len(jobs) != 0 {
		t.Fatalf("job was stored: %+v", jobs)
	}
}

func TestCronAddRecipe(t *testing.T) {
	store := testCronStore(t)
	var out, errb bytes.Buffer
	now := func() time.Time { return time.Date(2026, 6, 9, 8, 0, 0, 0, time.UTC) }
	if code := runCronWith(store, now, []string{"add", "--recipe", "git-recap"}, &out, &errb); code != 0 {
		t.Fatalf("add --recipe exit=%d err=%s", code, errb.String())
	}
	jobs, err := store.List()
	if err != nil {
		t.Fatalf("List: %v", err)
	}
	if len(jobs) != 1 || jobs[0].Expr != "*/30 * * * *" {
		t.Fatalf("recipe job not stored: %+v", jobs)
	}
}

func TestCronAddExplicitExprOverridesRecipe(t *testing.T) {
	store := testCronStore(t)
	var out, errb bytes.Buffer
	now := func() time.Time { return time.Date(2026, 6, 9, 8, 0, 0, 0, time.UTC) }
	// An explicit positional schedule must win over the recipe's default expr
	// instead of being silently dropped.
	if code := runCronWith(store, now, []string{"add", "0 9 * * *", "--recipe", "git-recap"}, &out, &errb); code != 0 {
		t.Fatalf("add exit=%d err=%s", code, errb.String())
	}
	jobs, err := store.List()
	if err != nil {
		t.Fatalf("List: %v", err)
	}
	if len(jobs) != 1 || jobs[0].Expr != "0 9 * * *" {
		t.Fatalf("explicit expr should win over recipe, got: %+v", jobs)
	}
	// The recipe's prompt must actually propagate — assert the exact recipe text,
	// not just non-empty (which a default prompt would also satisfy).
	recipe, ok := cron.Recipe("git-recap")
	if !ok {
		t.Fatal("git-recap recipe missing")
	}
	if jobs[0].Prompt != recipe.Prompt {
		t.Fatalf("recipe prompt not propagated: got %q want %q", jobs[0].Prompt, recipe.Prompt)
	}
}

func TestCronAddRejectsExtraArgs(t *testing.T) {
	store := testCronStore(t)
	now := func() time.Time { return time.Date(2026, 6, 9, 8, 0, 0, 0, time.UTC) }
	var out, errb bytes.Buffer
	if code := runCronWith(store, now, []string{"add", "0 9 * * *", "extra", "--prompt", "x"}, &out, &errb); code == 0 {
		t.Fatal("expected non-zero exit for extra positional args")
	}
	jobs, err := store.List()
	if err != nil {
		t.Fatalf("List: %v", err)
	}
	if len(jobs) != 0 {
		t.Fatalf("no job should be stored on a usage error, got %v", jobs)
	}
}

func TestCronResumeRejectsImpossibleSchedule(t *testing.T) {
	store := testCronStore(t)
	now := func() time.Time { return time.Date(2026, 6, 9, 8, 0, 0, 0, time.UTC) }
	job, err := store.Add(cron.Job{Expr: "0 0 30 2 *", Prompt: "x", Status: cron.StatusPaused})
	if err != nil {
		t.Fatalf("Add: %v", err)
	}
	var out, errb bytes.Buffer
	if code := runCronWith(store, now, []string{"resume", job.ID}, &out, &errb); code == 0 {
		t.Fatal("resume of an impossible schedule must be rejected")
	}
	j, err := store.Get(job.ID)
	if err != nil {
		t.Fatalf("Get: %v", err)
	}
	if j.Status != cron.StatusPaused {
		t.Fatalf("job must remain paused after a rejected resume, got %q", j.Status)
	}
}

func TestCronSubcommandsShowHelp(t *testing.T) {
	store := testCronStore(t)
	run := func(args ...string) (int, string, string) {
		var out, errb bytes.Buffer
		code := runCronWith(store, time.Now, args, &out, &errb)
		return code, out.String(), errb.String()
	}
	for _, args := range [][]string{
		{"add"}, {"add", "0 9 * * *", "--prompt", "p"}, {"list"}, {"rm"}, {"pause"}, {"resume"}, {"run"}, {"run", "--once"},
	} {
		for _, flag := range []string{"--help", "-h"} {
			code, stdout, stderr := run(append(args[:len(args):len(args)], flag)...)
			if code != exitSuccess || !strings.Contains(stdout, "zero cron add <cron-expr>") || stderr != "" {
				t.Errorf("cron %v %s: exit=%d stdout=%q stderr=%q", args, flag, code, stdout, stderr)
			}
		}
	}
	if jobs, _ := store.List(); len(jobs) != 0 {
		t.Fatalf("asking for help stored a job: %+v", jobs)
	}

	// In a prompt it is only text.
	for _, prompt := range []string{"help", "--help"} {
		if code, _, stderr := run("add", "0 9 * * *", "--prompt="+prompt); code != exitSuccess {
			t.Fatalf("add exit=%d err=%s", code, stderr)
		}
	}
	if code, stdout, stderr := run("add", "0 9 * * *", "--prompt", "help"); code != exitSuccess || !strings.Contains(stdout, "Added cron job") {
		t.Fatalf("add exit=%d out=%s err=%s", code, stdout, stderr)
	}
	if jobs, _ := store.List(); len(jobs) != 3 {
		t.Fatalf("stored %d jobs, want 3", len(jobs))
	}
}
