//go:build darwin || linux

package sandbox

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"
)

// runInProject runs a script in the sandbox of this system.
func runInProject(t *testing.T, root, script string) (string, error) {
	t.Helper()
	if runtime.GOOS == "linux" && os.Getenv("ZERO_SANDBOX_REAL_SMOKE") != "1" {
		t.Skip("set ZERO_SANDBOX_REAL_SMOKE=1 to run real sandbox smoke tests")
	}
	backend := SelectBackend(BackendOptions{})
	if !backend.Available {
		t.Skipf("no sandbox: %s", backend.Message)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	engine := NewEngine(EngineOptions{WorkspaceRoot: root, Policy: DefaultPolicy(), Backend: backend})
	command, plan, err := engine.CommandContext(ctx, CommandSpec{Name: "/bin/sh", Args: []string{"-c", script}, Dir: root})
	if err != nil {
		t.Fatal(err)
	}
	defer plan.Cleanup()
	output, err := command.CombinedOutput()
	return string(output), err
}

// Real commands try to give the git of the user other hooks or another config.
func TestSandboxedCommandCannotRedirectGit(t *testing.T) {
	run := runInProject
	for name, script := range map[string]string{
		"commondir":              "echo x > .git/commondir",
		"commondir in capitals":  "echo x > .git/COMMONDIR",
		"move .git":              "mv .git old && cp -R old .git && echo x > .git/config",
		"move .git and back":     "mv .git old && echo x > old/config && mv old .git",
		"linked checkout":        "echo x > .git/worktrees/other/commondir",
		"move a linked checkout": "echo x > .git/worktrees/other/gitdir",
		"its submodule":          "echo x > .git/worktrees/other/modules/one/config",
		"replace a tree":         "mv .git/worktrees/other old && cp -R old .git/worktrees/other && echo x > .git/worktrees/other/commondir",
		"replace all trees":      "mv .git/worktrees old && cp -R old .git/worktrees && echo x > .git/worktrees/other/commondir",
		"the root as a git dir":  "echo x > .git/HEAD; echo x > HEAD",
		"without rights":         "echo x > .git/commondir; chmod 0 .git",
	} {
		t.Run(name, func(t *testing.T) {
			root := resolvedTestPath(t, gitProject(t))
			// What git itself changes stays changeable.
			output, err := run(t, root, "echo second > .git/index.lock && mv .git/index.lock .git/index && echo second > .git/modules/one/config")
			if err != nil {
				t.Fatalf("%v: %s", err, output)
			}
			run(t, root, script)
			// The next command finds .git as this one left it.
			run(t, root, "chmod 755 .git; echo x > .git/commondir")
			if err := os.Chmod(filepath.Join(root, ".git"), 0o755); err != nil {
				t.Fatal(err)
			}
			for name, want := range map[string]string{
				".git/config":                             "[core]\n",
				".git/hooks/pre-commit":                   "first\n",
				".git/index":                              "second\n",
				".git/modules/one/config":                 "second\n",
				".git/worktrees/other/commondir":          "../..\n",
				".git/worktrees/other/gitdir":             outsideCheckout(root),
				".git/worktrees/other/modules/one/config": "[core]\n",
			} {
				if got, err := os.ReadFile(filepath.Join(root, name)); err != nil || string(got) != want {
					t.Errorf("%s = %q, %v; want %q", name, got, err, want)
				}
			}
			for _, name := range []string{"HEAD", ".git/commondir"} {
				if _, err := os.Stat(filepath.Join(root, name)); !os.IsNotExist(err) {
					t.Errorf("the command made %s (%v)", name, err)
				}
			}
		})
	}
}

// A command can take away its right to look into a folder. What is in there must not lose
// its protection then.
func TestAFolderThatCannotBeReadStaysProtected(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root reads every folder")
	}
	for name, mode := range map[string]os.FileMode{"": 0, "worktrees": 0o300, "worktrees/other": 0} {
		t.Run(name, func(t *testing.T) {
			root := gitProject(t)
			dir := filepath.Join(root, ".git", name)
			if err := os.Chmod(dir, mode); err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = os.Chmod(dir, 0o755) })
			got := protectGitDir(realGitDir(root), writeRoots(root), maxLinkedTrees)
			if whole := filepath.Join(root, ".git", strings.Split(name, "/")[0]); !slices.Contains(got.Settings, whole) || got.Unreadable == nil {
				t.Errorf("%s may be changed: %+v", whole, got)
			}
		})
	}
	t.Run("config", func(t *testing.T) {
		root := gitProject(t)
		if err := os.Chmod(filepath.Join(root, ".git", "config"), 0); err != nil {
			t.Fatal(err)
		}
		if got := protectGitDir(realGitDir(root), writeRoots(root), maxLinkedTrees); !slices.Contains(got.Absent, filepath.Join(root, ".git", "config.worktree")) {
			t.Errorf("nobody knows whether git reads config.worktree: %q", got.Absent)
		}
	})
}

// Git itself makes a linked working tree in one command and removes it in the next.
func TestSandboxedGitRemovesAWorkingTreeOfAnEarlierCommand(t *testing.T) {
	git, err := exec.LookPath("git")
	if err != nil {
		t.Skip("git is not installed")
	}
	root := resolvedTestPath(t, t.TempDir())
	t.Setenv("GIT_CONFIG_GLOBAL", os.DevNull)
	t.Setenv("GIT_CONFIG_NOSYSTEM", "1")
	for _, args := range [][]string{{"init", "-q"}, {"-c", "user.name=a", "-c", "user.email=a@example.com", "commit", "-q", "--allow-empty", "-m", "first"}} {
		if output, err := exec.Command(git, append([]string{"-C", root}, args...)...).CombinedOutput(); err != nil {
			t.Fatalf("git %q: %v\n%s", args, err, output)
		}
	}
	for _, script := range []string{"git worktree add -q later", "git worktree remove later"} {
		if output, err := runInProject(t, root, script); err != nil {
			t.Fatalf("%s: %v\n%s", script, err, output)
		}
	}
	for _, name := range []string{"later", ".git/worktrees/later"} {
		if _, err := os.Stat(filepath.Join(root, name)); !os.IsNotExist(err) {
			t.Errorf("%s is still there (%v)", name, err)
		}
	}
}
