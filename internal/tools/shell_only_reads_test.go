package tools

import (
	"context"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
)

// onlyReadsShells are the shells Zero uses on this platform.
func onlyReadsShells() []shellRuntime {
	if runtime.GOOS != "windows" {
		return []shellRuntime{{GOOS: runtime.GOOS, Kind: shellKindPOSIX}}
	}
	return []shellRuntime{{GOOS: "windows", Kind: shellKindPowerShell}, {GOOS: "windows", Kind: shellKindCmd}}
}

func putFile(t *testing.T, content string, parts ...string) {
	t.Helper()
	path := filepath.Join(parts...)
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), 0o755); err != nil {
		t.Fatal(err)
	}
}

// Git and the check then leave out the config for all users of this machine.
const noMachineConfig = "GIT_CONFIG_NOSYSTEM=1"

const plainGitConfig = "# what git, an editor and a server that runs tests write\n[core]\n\trepositoryformatversion = 0\n" +
	"\tfileMode = false\r\n\tbare = false\r\n\tlogallrefupdates = true\n\tsymlinks = false\n\tignorecase = true\n" +
	"[remote \"origin\"]\n\turl = https://example.com/include/command.git\n\tfetch = +refs/heads/*:refs/remotes/origin/*\n" +
	"[branch \"fix/external\"]\n\tremote = origin\n\tmerge = refs/heads/fix/external\n\tvscode-merge-base = origin/main\n\n" +
	"[user]\n\tname = A \"quoted\" name ; and a comment\n\temail=a@example.com\n[gc]\n\tauto = 0\n" +
	"[http \"https://example.com/\"]\n\textraheader = AUTHORIZATION: basic x\n"

// newTestRepository lays out what git needs to take dir as a repository.
func newTestRepository(t *testing.T, dir string, config string) {
	t.Helper()
	putFile(t, "ref: refs/heads/main\n", dir, ".git", "HEAD")
	putFile(t, config, dir, ".git", "config")
	for _, name := range []string{"objects", "refs"} {
		if err := os.MkdirAll(filepath.Join(dir, ".git", name), 0o755); err != nil {
			t.Fatal(err)
		}
	}
}

func TestOnlyReadsLooksAtTheWords(t *testing.T) {
	root := t.TempDir()
	newTestRepository(t, root, plainGitConfig)
	env := []string{"PATH=" + t.TempDir(), noMachineConfig}
	accepted := []string{
		"git status", "git status --short", "git --no-pager log --oneline -5", "git diff HEAD~1 -- go.mod",
		"git status && git diff --stat", "git log -3 | rg fix", "rg -n needle internal", "echo ok",
		"git status -sb", "git status --porcelain=v1 -uno", "git log -p --follow --since=2026-01-01 -- go.mod", "git log -n 5 -Sneedle",
		"git log --graph --all --decorate --date=short", "git show --stat --format=fuller HEAD", "git show -U5 -w --word-diff",
		"git diff --cached --name-only --diff-filter=ACM", "git diff -M90 main...HEAD", "git branch -a --list", "git log -- --help",
	}
	refused := []string{
		"git", "git commit", "git fetch", "git diff --output=out", "git -c core.fsmonitor=./hook status", "./git status",
		"git status > out", "git status &", "rg --pre=./hook needle", "cd sub && git status", "cd sub",
		"GIT_DIR=other git status", "GIT status", "git.exe status", "go vet ./...", "echo $(touch made)",
		// Options that make git run a viewer, a command, or git in the folder of a submodule.
		"git status --help", "git log --alternate-refs", "git diff --submodule=diff HEAD~1", "git log -p --submodule", "git show --ext-diff",
		"git show --textconv", "git show --remerge-diff", "git log --diff-merges=remerge", "git log --show-signature", "git log --made-up",
	}
	if runtime.GOOS != "windows" {
		accepted = append(accepted, "ls -la", "cat go.mod | head -5", "git status; git diff")
		refused = append(refused, "uniq in out", `find . \-delete`, "LS")
	}
	for _, shell := range onlyReadsShells() {
		for _, command := range accepted {
			if !shell.onlyReads(command, root, root, env) {
				t.Errorf("%s: %q is not taken as a command that only reads", shell.Kind, command)
			}
		}
		for _, command := range refused {
			if shell.onlyReads(command, root, root, env) {
				t.Errorf("%s: %q is taken as a command that only reads", shell.Kind, command)
			}
		}
	}
	// On Windows a percent sign is refused before the options are looked at.
	for format, want := range map[string]bool{"%h %s": true, "%h %G?": false, "%GS": false, "%+GS": false, "%-G?": false, "% GK": false,
		"%(refname)": true, "%(signature)": false, "%(*signature:key)": false} {
		for _, subcommand := range []string{"log", "branch"} {
			if got := gitWordsOnlyRead([]string{"git", subcommand, "--format=" + format}, env); got != want {
				t.Errorf("git %s with the format %q only reads: %v, want %v", subcommand, format, got, want)
			}
		}
	}
}

// cmd.exe does not end a command at ";", and it looks for programs in the
// current folder first.
func TestOnlyReadsKnowsCmd(t *testing.T) {
	if runtime.GOOS != "windows" {
		t.Skip("needs the Windows reading of a command")
	}
	root := t.TempDir()
	env := []string{"PATH=" + t.TempDir(), noMachineConfig}
	powerShell, cmd := onlyReadsShells()[0], onlyReadsShells()[1]
	for _, command := range []string{"rg needle . ; echo --pre=hook", "rg needle .\necho --pre=hook"} {
		if !powerShell.onlyReads(command, root, root, env) {
			t.Errorf("PowerShell: %q is not taken as a command that only reads", command)
		}
		if cmd.onlyReads(command, root, root, env) {
			t.Errorf("cmd.exe: %q is taken as a command that only reads", command)
		}
	}
	putFile(t, "@echo off", root, "RG.cmd")
	if !powerShell.onlyReads("rg needle .", root, root, env) {
		t.Error("PowerShell does not run a program from the current folder, but rg is refused")
	}
	if cmd.onlyReads("rg needle .", root, root, env) {
		t.Error("cmd.exe runs rg.cmd from the current folder, but rg is taken as a command that only reads")
	}
}

func TestOnlyReadsLooksAtTheEnvironment(t *testing.T) {
	root := t.TempDir()
	newTestRepository(t, root, plainGitConfig)
	safePath := "PATH=" + t.TempDir()
	realConfig := gitConfigOfSystem
	t.Cleanup(func() { gitConfigOfSystem = realConfig })
	gitConfigOfSystem = filepath.Join(t.TempDir(), "gitconfig")
	list := func(entries ...string) string { return strings.Join(entries, string(filepath.ListSeparator)) }
	home := func(parts ...string) string {
		folder := t.TempDir()
		putFile(t, parts[0], append([]string{folder}, parts[1:]...)...)
		return folder
	}
	// A git with a config for all users of the machine. It returns the folder for PATH.
	installedGit := func(config string, program ...string) string {
		folder := t.TempDir()
		putFile(t, config, folder, program[0], "etc", "gitconfig")
		path := filepath.Join(append([]string{folder}, program...)...)
		putFile(t, "", path)
		if err := os.Chmod(path, 0o755); err != nil {
			t.Fatal(err)
		}
		return filepath.Dir(path)
	}
	git, notGit := "git", "git.exe"
	if runtime.GOOS == "windows" {
		git, notGit = notGit, git
	}
	otherGits := list(t.TempDir(), t.TempDir(), t.TempDir())
	putFile(t, "", filepath.SplitList(otherGits)[2], notGit)
	putFile(t, "", filepath.SplitList(otherGits)[0], "git", "file")
	putFile(t, "", filepath.SplitList(otherGits)[1], "git")
	if err := os.Chmod(filepath.Join(filepath.SplitList(otherGits)[1], "git"), 0o644); err != nil {
		t.Fatal(err)
	}
	for _, testCase := range []struct {
		command string
		env     []string
		want    bool
	}{
		{"git status", []string{safePath, "GIT_EDITOR=vi", "GIT_AUTHOR_NAME=a", "GIT_PAGER=less", "GIT_EXTERNAL_DIFF="}, true},
		{"git diff", []string{safePath, "GIT_EXTERNAL_DIFF=./hook"}, false},
		{"git status", []string{safePath, "GIT_TRACE=/tmp/trace"}, false},
		{"git status", []string{safePath, "GIT_CONFIG_COUNT=1"}, false},
		{"git status", []string{safePath, "GIT_DIR=other"}, false},
		{"rg needle", []string{safePath, "GIT_DIR=other"}, true},
		{"rg needle", []string{safePath, "RIPGREP_CONFIG_PATH=rgrc"}, false},
		{"git status", []string{safePath, "RIPGREP_CONFIG_PATH=rgrc"}, true},
		{"git diff", []string{safePath, noMachineConfig, "HOME=" + home("[user]\n\tname = A\n[filter \"lfs\"]\n\tprocess = git-lfs\n", ".gitconfig")}, true},
		{"git diff", []string{safePath, "HOME=" + home("[diff]\n\tSubmodule = diff\n", ".gitconfig")}, false},
		{"git show", []string{safePath, "HOME=" + home("[diff]\n\tsubmodule = diff\n", ".config", "git", "config")}, false},
		{"git log -p", []string{safePath, "XDG_CONFIG_HOME=" + home("[includeIf \"gitdir:/\"]\n\tpath = more\n", "git", "config")}, false},
		{"git diff", []string{safePath, "USERPROFILE=" + home("[diff]\n\tsubmodule = diff\n", ".gitconfig")}, false},
		{"git status", []string{safePath, "HOME=" + home("[diff]\n\tsubmodule = diff\n", ".gitconfig")}, false},
		{"git status -v", []string{safePath, "HOME=" + home("[diff]\n\tsubmodule = diff\n", ".gitconfig")}, false},
		{"git branch", []string{safePath, "HOME=" + home("[diff]\n\tsubmodule = diff\n", ".gitconfig")}, true},
		{"git diff", []string{noMachineConfig, "PATH=" + installedGit("[diff]\n\tsubmodule = diff\n", "git", "cmd", "git.exe")}, true},
		{"git diff", []string{"PATH=" + installedGit("[diff]\n\tsubmodule = diff\n", "git", "cmd", "git.exe")}, false},
		{"git diff", []string{"GIT_CONFIG_NOSYSTEM=0", "PATH=" + installedGit("[include]\n\tpath = more\n", "git", "mingw64", "bin", "git")}, false},
		{"git diff", []string{"PATH=" + list(otherGits, installedGit("[user]\n\tname = A\n", "git", "cmd", git))}, true},
		{"git diff", []string{"PATH=" + list(otherGits, installedGit("[diff]\n\tsubmodule = diff\n", "git", "cmd", git))}, false},
		// Only the first one that runs counts.
		{"git diff", []string{"PATH=" + list(installedGit("", "git", "cmd", git), installedGit("[diff]\n\tsubmodule = diff\n", "git", "cmd", git))}, true},
		{"git status", []string{"PATH="}, false},
		{"git status", []string{list(safePath, "tools")}, false},
		{"git status", []string{list(safePath, ".")}, false},
		{"git status", []string{list(safePath, root)}, false},
		{"git status", []string{list(safePath, filepath.Join(root, "node_modules", ".bin"))}, false},
		{"git status", []string{list(safePath, filepath.Dir(root))}, true},
		// Windows does not take an empty entry as the current folder.
		{"git status", []string{list(safePath, "", filepath.Dir(root))}, runtime.GOOS == "windows"},
		{"git status", []string{safePath, "BASH_FUNC_which%%=() { :; }"}, true},
		{"git status", []string{safePath, "BASH_FUNC_git%%=() { :; }"}, runtime.GOOS == "windows"},
		{"git status", []string{safePath, "BASH_FUNC_git()=() { :; }"}, runtime.GOOS == "windows"},
	} {
		if got := onlyReadsShells()[0].onlyReads(testCase.command, root, root, testCase.env); got != testCase.want {
			t.Errorf("onlyReads(%q) with %q = %v, want %v", testCase.command, testCase.env, got, testCase.want)
		}
	}
	config, env := gitConfigOfSystem, []string{safePath}
	if runtime.GOOS == "windows" {
		folder := t.TempDir()
		config, env = filepath.Join(folder, "Git", "config"), append(env, "ProgramData="+folder)
	}
	for content, want := range map[string]bool{"[user]\n\tname = A\n": true, "[diff]\n\tsubmodule = diff\n": false} {
		putFile(t, content, config)
		if got := onlyReadsShells()[0].onlyReads("git diff", root, root, env); got != want {
			t.Errorf("git diff only reads with %q for all users: %v, want %v", content, got, want)
		}
	}
}

// The workspace is the home folder of a command in the sandbox.
func TestOnlyReadsLooksAtTheWorkspaceAsHome(t *testing.T) {
	env := []string{"PATH=" + t.TempDir(), "HOME=" + t.TempDir(), noMachineConfig}
	for _, name := range []string{".gitconfig", ".config/git/config"} {
		root := t.TempDir()
		newTestRepository(t, root, plainGitConfig)
		putFile(t, "[core]\n\tfsmonitor = ./hook\n", root, filepath.FromSlash(name))
		for _, command := range []string{"git status", "git log", "git diff", "git branch"} {
			if onlyReadsShells()[0].onlyReads(command, root, root, env) {
				t.Errorf("%s is taken as a command that only reads with %s in the workspace", command, name)
			}
		}
		if !onlyReadsShells()[0].onlyReads("rg needle", root, root, env) {
			t.Errorf("rg does not read %s", name)
		}
	}
}

func TestOnlyReadsLooksAtTheRepository(t *testing.T) {
	env := []string{"PATH=" + t.TempDir(), noMachineConfig}
	onlyReads := func(root string, dir string) bool {
		return onlyReadsShells()[0].onlyReads("git status", root, dir, env)
	}
	for _, config := range []string{
		"[core]\n\tfsmonitor = ./hook\n",
		"[core] fsmonitor = ./hook\n",
		"\ufeff[CORE]\r\n\r\n  FSMonitor=./hook\r\n",
		"[core]\n\thooksPath = .githooks\n",
		"[diff]\n\texternal = ./hook\n",
		"[diff \"text\"]\n\ttextconv = ./hook\n",
		"[diff \"text\"]\n\tcommand = ./hook\n",
		"[filter \"text\"]\n\tprocess = ./hook\n",
		"[merge \"text\"]\n\tdriver = ./hook %O %A %B\n",
		"[filter.text]\n\tclean = ./hook\n",
		"[hook \"x\"]\n\tcommand = ./hook\n",
		"[lfs \"extension.x\"]\n\tclean = ./hook\n",
		"[gpg]\n\tprogram = ./hook\n",
		"[include]\n\tpath = ../extra\n",
		"[includeIf \"gitdir:/\"]\n\tpath = ../extra\n",
		"[extensions]\n\tpartialClone = origin\n",
		"[remote \"origin\"]\n\tpromisor = true\n",
		"[core]\n\talternateRefsCommand = ./hook\n",
		"[man]\n\tviewer = x\n[man \"x\"]\n\tcmd = ./hook\n",
		"[diff]\n\tsubmodule = diff\n",
		"[log]\n\tshowSignature = true\n",
		"[made]\n\tup = true\n",
		"[core]\n\tbare = false \\\n\tfsmonitor = ./hook\n",
		"[core \"x\"] fsmonitor = ./hook\n",
		"[core]\n\tbare\u0000 = false\n",
	} {
		root := t.TempDir()
		newTestRepository(t, root, plainGitConfig+config)
		if onlyReads(root, root) {
			t.Errorf("git status is taken as a command that only reads with the config %q", config)
		}
	}

	for name, change := range map[string]func(root string){
		"a hook for index changes":       func(root string) { putFile(t, "", root, ".git", "hooks", "post-index-change") },
		"a submodule":                    func(root string) { putFile(t, "DIRC\x00\x00\xe0\x00", root, ".git", "index") },
		"a submodule of an older commit": func(root string) { putFile(t, "", root, ".git", "modules", "sub", "HEAD") },
		"an index in two files":          func(root string) { putFile(t, "DIRC", root, ".git", "sharedindex.0123abcd") },
		"a hook for one checkout": func(root string) {
			putFile(t, plainGitConfig+"[extensions]\n\tworktreeConfig = true\n", root, ".git", "config")
			putFile(t, "[core]\n\tfsmonitor = ./hook\n", root, ".git", "config.worktree")
		},
		"no HEAD":                     func(root string) { _ = os.Remove(filepath.Join(root, ".git", "HEAD")) },
		"an empty HEAD":               func(root string) { putFile(t, "", root, ".git", "HEAD") },
		"a HEAD that is not a ref":    func(root string) { putFile(t, "ref: heads/main\n", root, ".git", "HEAD") },
		"a HEAD that is not a commit": func(root string) { putFile(t, strings.Repeat("a", 39)+"\n", root, ".git", "HEAD") },
		"no objects":                  func(root string) { _ = os.Remove(filepath.Join(root, ".git", "objects")) },
		"no config":                   func(root string) { _ = os.Remove(filepath.Join(root, ".git", "config")) },
		"no repository":               func(root string) { _ = os.RemoveAll(filepath.Join(root, ".git")) },
		"a link to a missing .git folder": func(root string) {
			_ = os.RemoveAll(filepath.Join(root, ".git"))
			putFile(t, "gitdir: gone\n", root, ".git")
		},
	} {
		root := t.TempDir()
		newTestRepository(t, root, plainGitConfig)
		putFile(t, "DIRC\x00\x00\x81\xa4", root, ".git", "index")
		putFile(t, "", root, ".git", "hooks", "pre-commit")
		for _, head := range []string{strings.Repeat("0a", 20) + "\n", strings.Repeat("0a", 32) + "\n", "ref: refs/heads/main\n"} {
			putFile(t, head, root, ".git", "HEAD")
			if !onlyReads(root, root) {
				t.Fatalf("git status in a plain repository with the HEAD %q is not taken as a command that only reads", head)
			}
		}
		change(root)
		if onlyReads(root, root) {
			t.Errorf("git status is taken as a command that only reads with %s", name)
		}
	}

	// Many repositories have a config for each checkout, and it is usually as plain.
	root := t.TempDir()
	newTestRepository(t, root, plainGitConfig+"[extensions]\n\tworktreeConfig = true\n")
	putFile(t, "[core]\n\tsparseCheckout = true\n", root, ".git", "config.worktree")
	if !onlyReads(root, root) {
		t.Error("a repository with a harmless config for one checkout is refused")
	}

	// The repository above the folder counts, but not when a nearer one is there.
	root = t.TempDir()
	sub := filepath.Join(root, "sub", "folder")
	newTestRepository(t, root, "[core]\n\tfsmonitor = ./hook\n")
	putFile(t, "", sub, "file")
	if onlyReads(sub, sub) {
		t.Error("the config of the repository above the folder is not looked at")
	}
	newTestRepository(t, filepath.Join(root, "sub"), plainGitConfig)
	if !onlyReads(sub, sub) {
		t.Error("a plain repository inside another one is refused")
	}
	// A folder that is laid out like a .git folder is a repository for git too.
	putFile(t, "ref: refs/heads/main\n", sub, "HEAD")
	if onlyReads(sub, sub) {
		t.Error("a folder that is itself a repository is not noticed")
	}
	// The same with a HEAD that is a link to a branch without a commit.
	if err := os.Remove(filepath.Join(sub, "HEAD")); err != nil {
		t.Fatal(err)
	}
	linkDirForTool(t, filepath.Join(sub, "refs", "heads", "none"), filepath.Join(sub, "HEAD"))
	if onlyReads(sub, sub) {
		t.Error("a folder that is itself a repository is not noticed when its HEAD leads nowhere")
	}
}

func TestOnlyReadsFollowsALinkedCheckout(t *testing.T) {
	main, linked := t.TempDir(), t.TempDir()
	newTestRepository(t, main, plainGitConfig)
	gitDir := filepath.Join(main, ".git", "worktrees", "linked")
	putFile(t, "ref: refs/heads/other\n", gitDir, "HEAD")
	putFile(t, "../..\n", gitDir, "commondir")
	putFile(t, "gitdir: "+filepath.ToSlash(gitDir)+"\n", linked, ".git")
	env := []string{"PATH=" + t.TempDir(), noMachineConfig}
	if !onlyReadsShells()[0].onlyReads("git status", linked, linked, env) {
		t.Fatal("git status in a linked checkout is not taken as a command that only reads")
	}
	putFile(t, "[core]\n\tfsmonitor = ./hook\n", main, ".git", "config")
	if onlyReadsShells()[0].onlyReads("git status", linked, linked, env) {
		t.Fatal("the config of the main repository is not looked at")
	}
}

// The git in this test writes a file, which the real one does not do. That
// shows whether the shell tools compared the workspace before and after it.
func TestShellToolsCompareTheWorkspaceOnlyWhenACommandMayWrite(t *testing.T) {
	programs := t.TempDir()
	if runtime.GOOS == "windows" {
		putFile(t, "@echo off\r\necho made>made.txt\r\necho clean\r\n", programs, "git.cmd")
	} else {
		putFile(t, "#!/bin/sh\necho made > made.txt\necho clean\n", programs, "git")
	}
	for _, entry := range os.Environ() {
		if name, _, _ := strings.Cut(entry, "="); strings.HasPrefix(strings.ToUpper(name), "GIT_") {
			t.Setenv(name, "")
		}
	}
	systemPrograms := "/usr/bin" + string(filepath.ListSeparator) + "/bin"
	if runtime.GOOS == "windows" {
		systemPrograms = filepath.Join(os.Getenv("SystemRoot"), "System32")
	}
	t.Setenv("PATH", programs+string(filepath.ListSeparator)+systemPrograms)
	// The git config of this machine and its user is not part of the test.
	t.Setenv("GIT_CONFIG_NOSYSTEM", "1")
	for name, value := range map[string]string{"HOME": t.TempDir(), "USERPROFILE": t.TempDir(), "XDG_CONFIG_HOME": "", "HOMEDRIVE": "", "HOMEPATH": ""} {
		t.Setenv(name, value)
	}

	for name, build := range map[string]func(root string) Tool{
		"exec_command": func(root string) Tool { return NewScopedExecCommandTool(root, nil, newExecSessionManager()) },
		"bash":         func(root string) Tool { return NewScopedBashTool(root, nil) },
	} {
		run := func(config string) Result {
			root := execTestRoot(t)
			newTestRepository(t, root, config)
			result := build(root).Run(context.Background(), map[string]any{"command": "git status", "yield_time_ms": 30000})
			if result.Status != StatusOK || !strings.Contains(result.Output, "clean") {
				t.Fatalf("%s: git status = %s: %s", name, result.Status, result.Output)
			}
			if _, err := os.Stat(filepath.Join(root, "made.txt")); err != nil {
				t.Fatalf("%s: the git of this test did not run: %v", name, err)
			}
			return result
		}
		if result := run(plainGitConfig); len(result.ChangedFiles) != 0 || len(result.ExecutionOutcome.Changes) != 0 {
			t.Errorf("%s: the workspace was compared around git status, which reported %v", name, result.ChangedFiles)
		}
		if result := run("[core]\n\tfsmonitor = ./hook\n"); !slices.Equal(result.ChangedFiles, []string{"made.txt"}) {
			t.Errorf("%s: the program that the repository names wrote made.txt, but the result reports %v", name, result.ChangedFiles)
		}
	}
}
