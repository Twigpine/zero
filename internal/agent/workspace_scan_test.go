package agent

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Twigpine/zero/internal/testutil"
	"github.com/Twigpine/zero/internal/workspaceindex"
)

func scanWorkspace(t *testing.T) string {
	t.Helper()
	root := t.TempDir()
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(home, ".config"))
	t.Setenv("GIT_CONFIG_GLOBAL", os.DevNull)
	t.Setenv("GIT_CONFIG_NOSYSTEM", "1")
	testutil.ClearGitLocation(t)
	if output, err := exec.Command("git", "-C", root, "init").CombinedOutput(); err != nil {
		t.Skipf("git init: %v: %s", err, output)
	}
	writeScanFile(t, root, "early.go")
	return root
}

func writeScanFile(t *testing.T, root, name string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(root, name), []byte("x\n"), 0o600); err != nil {
		t.Fatal(err)
	}
}

// Each of the seed and the repo map used to ask git what it ignores, one after
// the other, before every run.
func TestSystemPromptAsksGitOnceWhatItIgnores(t *testing.T) {
	root := scanWorkspace(t)
	trace := filepath.Join(t.TempDir(), "git-trace")
	t.Setenv("GIT_TRACE", trace)

	prompt := buildSystemPrompt(Options{Cwd: root})
	if !strings.Contains(prompt, "<workspace_seed>") || !strings.Contains(prompt, "## Repo map") {
		t.Fatalf("the prompt lacks the seed or the repo map:\n%s", prompt)
	}

	log, err := os.ReadFile(trace)
	if err != nil {
		t.Fatal(err)
	}
	statuses := 0
	for line := range strings.Lines(string(log)) {
		if strings.Contains(line, "built-in: git status") {
			statuses++
		}
	}
	if statuses != 1 {
		t.Errorf("git status ran %d times, want 1:\n%s", statuses, log)
	}
}

func TestSystemPromptUsesAnEarlierScanOfTheSameDirectory(t *testing.T) {
	root := scanWorkspace(t)
	scan := StartWorkspaceScan(root)
	defer scan.Stop()
	<-scan.Done()
	writeScanFile(t, root, "late.go")

	prompt := buildSystemPrompt(Options{Cwd: root, WorkspaceScan: scan})
	if !strings.Contains(prompt, "early.go") {
		t.Errorf("the prompt does not list the workspace:\n%s", prompt)
	}
	if strings.Contains(prompt, "late.go") {
		t.Error("the workspace was scanned again")
	}

	elsewhere := scanWorkspace(t)
	writeScanFile(t, elsewhere, "other.go")
	prompt = buildSystemPrompt(Options{Cwd: elsewhere, WorkspaceScan: scan})
	if !strings.Contains(prompt, "other.go") {
		t.Errorf("a scan of another directory was used for this one:\n%s", prompt)
	}
}

// The prompt must not depend on whether the scan was started earlier.
func TestSystemPromptIsTheSameWithAnEarlierScan(t *testing.T) {
	root := scanWorkspace(t)
	scan := StartWorkspaceScan(root)
	defer scan.Stop()
	if early, late := buildSystemPrompt(Options{Cwd: root, WorkspaceScan: scan}), buildSystemPrompt(Options{Cwd: root}); early != late {
		t.Errorf("prompts differ\nwith an earlier scan:\n%s\nwithout:\n%s", early, late)
	}
}

func TestBothWalksEndWithTheScan(t *testing.T) {
	root := scanWorkspace(t)
	ctx, cancel := context.WithCancel(t.Context())
	ignored := workspaceindex.LookUpIgnored(ctx, root)
	cancel()
	if seed := workspaceSeedContext(root, ignored); seed != "" {
		t.Errorf("the workspace was walked for the seed after the scan was stopped:\n%s", seed)
	}
	if repoMap := repoMapContext(root, ignored); repoMap != "" {
		t.Errorf("the workspace was walked for the repo map after the scan was stopped:\n%s", repoMap)
	}
}
