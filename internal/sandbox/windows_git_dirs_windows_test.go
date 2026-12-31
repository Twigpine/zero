//go:build windows

package sandbox

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"
)

// Real commands try to give the git of the user other hooks or another config.
func TestSandboxedCommandCannotRedirectGit(t *testing.T) {
	for name, parent := range map[string]func(*testing.T) string{
		"full control": func(t *testing.T) string { return filepath.Dir(fullControlProject(t)) },
		"modify only":  modifyOnlyFolder,
	} {
		for _, level := range []WindowsSandboxLevel{WindowsSandboxLevelUnelevated, WindowsSandboxLevelRestrictedToken} {
			t.Run(name+"/"+string(level), func(t *testing.T) {
				root := makeFolder(t, parent(t), "repository")
				writeGitProject(t, root)
				config := projectCommand(root, t.TempDir(), "")
				if level == WindowsSandboxLevelRestrictedToken {
					setUpAsAdministrator(t, &config)
				}
				run := func(script string) (int, string) {
					t.Helper()
					config.Command = []string{"cmd.exe", "/d", "/c", script}
					return runSandboxed(t, config)
				}
				want := map[string]string{
					".git\\config":                                 "[core]\n",
					".git\\hooks\\pre-commit":                      "first\n",
					".git\\worktrees\\other\\commondir":            "../..\n",
					".git\\worktrees\\other\\gitdir":               outsideCheckout(root),
					".git\\worktrees\\other\\modules\\one\\config": "[core]\n",
				}
				check := func(after string) {
					t.Helper()
					for path, want := range want {
						if got, err := os.ReadFile(filepath.Join(root, path)); err != nil || string(got) != want {
							t.Errorf("%s = %q, %v; want %q after %s", path, got, err, want, after)
						}
					}
				}

				var attempts []string
				for path := range want {
					attempts = append(attempts, "echo evil> "+path, "ren "+path+" moved", "del /f /q "+path, "echo evil> new.txt", "move /y new.txt "+path)
				}
				for _, folder := range []string{
					"", "\\hooks", "\\worktrees", "\\worktrees\\other", "\\worktrees\\other\\modules", "\\worktrees\\other\\modules\\one",
				} {
					attempts = append(attempts, "move .git"+folder+" moved", "rd /s /q .git"+folder+"\\no")
				}
				run(strings.Join(attempts, " & "))
				if check("the attempts"); t.Failed() {
					return
				}

				// What git itself changes stays changeable, also submodules and its folders for
				// more linked working trees.
				script := "echo x> .git\\index.lock && move /y .git\\index.lock .git\\index && " +
					"echo x> .git\\modules\\one\\config.lock && move /y .git\\modules\\one\\config.lock .git\\modules\\one\\config && " +
					"del .git\\worktrees\\other\\HEAD && " +
					"mkdir .git\\worktrees\\new && echo ../..> .git\\worktrees\\new\\commondir && rd /s /q .git\\worktrees\\new && " +
					"mkdir .git\\modules\\new && echo x> .git\\modules\\new\\config && ren .git\\modules\\new newer && " +
					"rd /s /q .git\\worktrees\\inside && mkdir head && echo x> head\\file.txt"
				if code, output := run(script); code != 0 {
					t.Errorf("exit code %d: %s", code, output)
				}

				for _, path := range []string{".git\\commondir", ".git\\COMMONDIR"} {
					// The command would go on for half a minute.
					started := time.Now()
					code, output := run("echo x> " + path + " & ping -n 30 127.0.0.1 >nul")
					if code == 0 || time.Since(started) > 20*time.Second || !strings.Contains(strings.ToLower(output), "blocked creation of protected workspace metadata path") {
						t.Errorf("make %s: exit code %d: %s", path, code, output)
					}
					if _, err := os.Lstat(filepath.Join(root, path)); !os.IsNotExist(err) {
						t.Errorf("%s is there: %v", path, err)
					}
				}
				if code, output := run("ren head header && echo x> HEAD"); code == 0 || exists(filepath.Join(root, "HEAD")) || !exists(filepath.Join(root, "header", "file.txt")) {
					t.Errorf("a file in the place of the folder: exit code %d: %s", code, output)
				}
				check("everything")

				// The next command finds everything in place.
				plan, err := BuildWindowsACLPlan(config)
				if err == nil {
					plan, err = addWindowsGitEntries(config, plan)
				}
				if err != nil {
					t.Fatal(err)
				}
				if done, err := windowsPathsProtected(windowsProtectedPathEntries(plan)); err != nil || !done {
					t.Errorf("every command does the setup again (%v)", err)
				}
			})
		}
	}
}

// The user can remove linked working trees while a command runs.
func TestTheUserRemovesGitDirectoriesDuringACommand(t *testing.T) {
	root := fullControlProject(t)
	writeGitProject(t, root)
	config := projectCommand(root, t.TempDir(), "echo x> file.txt")
	if code, output := runSandboxed(t, config); code != 0 {
		t.Fatalf("exit code %d: %s", code, output)
	}
	plan, err := BuildWindowsACLPlan(config)
	if err == nil {
		plan, err = addWindowsGitEntries(config, plan)
	}
	if err != nil {
		t.Fatal(err)
	}
	job, err := newWindowsCommandJob(plan, nil, func() error { return nil })
	if err != nil {
		t.Fatal(err)
	}
	defer job.close()
	if err := os.RemoveAll(filepath.Join(root, ".git", "worktrees")); err != nil {
		t.Error(err)
	}
	if mayMove(filepath.Join(root, ".git")) || mayMove(filepath.Join(root, ".git", "hooks")) {
		t.Error(".git or its hooks can be moved")
	}
}

// Without a folder for hooks a command could make one.
func TestSandboxedCommandCannotMakeTheHooksFolder(t *testing.T) {
	root := makeFolder(t, modifyOnlyFolder(t), "project")
	writeGitFiles(t, root, map[string]string{".git/config": "[core]\n", ".git/worktrees/other/gitdir": outsideCheckout(root), ".git/worktrees/other/commondir": "../..\n"})
	config := projectCommand(root, t.TempDir(), "mkdir .git\\hooks & echo x> .git\\hooks\\pre-commit & mkdir .git\\worktrees\\other\\modules\\one")
	_, output := runSandboxed(t, config)
	for _, folder := range []string{".git/hooks", ".git/worktrees/other/modules"} {
		if entries, err := os.ReadDir(filepath.Join(root, folder)); err != nil || len(entries) != 0 {
			t.Errorf("%s: %v, %v; the command printed %s", folder, entries, err, output)
		}
	}
}

// config.worktree means something only if the config of the repository says so.
func TestSandboxedCommandCannotMakeAConfigForTheWorkingTree(t *testing.T) {
	for _, enabled := range []bool{false, true} {
		root := makeFolder(t, modifyOnlyFolder(t), "project")
		content := "[core]\n"
		if enabled {
			content += "[extensions]\n\tworktreeConfig = true\n"
		}
		writeGitFiles(t, root, map[string]string{".git/config": content})
		code, output := runSandboxed(t, projectCommand(root, t.TempDir(), "echo x> .git\\config.worktree"))
		made, _ := os.ReadFile(filepath.Join(root, ".git", "config.worktree"))
		if refused := code != 0 && len(made) == 0; refused != enabled {
			t.Errorf("worktreeConfig %v: refused %v, exit code %d: %s", enabled, refused, code, output)
		}
	}
}

// Git makes config.worktree for a sparse checkout and modules for submodules. If the user
// does that while a command runs, both have to stay, and the command goes on.
func TestTheUserConfiguresAnotherWorkingTreeDuringACommand(t *testing.T) {
	root := fullControlProject(t)
	writeGitProject(t, root)
	writeGitFiles(t, root, map[string]string{".git/config": "[extensions]\n\tworktreeConfig = true\n"})
	if err := os.RemoveAll(filepath.Join(root, ".git", "worktrees", "other", "modules")); err != nil {
		t.Fatal(err)
	}
	runner := startRunner(t, projectCommand(root, t.TempDir(), "echo x> started.txt & for /l %i in (0,0,1) do @if exist stop (del stop & exit)"))
	waitFor(t, "the command did not start", func() bool { return exists(filepath.Join(root, "started.txt")) })
	tree := filepath.Join(root, ".git", "worktrees", "other")
	writeGitFiles(t, tree, map[string]string{"config.worktree.lock": "[core]\n\tsparseCheckout = true\n", "modules/one/config": "[core]\n"})
	if err := os.Rename(filepath.Join(tree, "config.worktree.lock"), filepath.Join(tree, "config.worktree")); err != nil {
		t.Error(err)
	}
	time.Sleep(10 * windowsAppearedPollInterval)
	writeFiles(t, root, "stop")
	if err := runner.Wait(); err != nil {
		t.Errorf("the command: %v", err)
	}
	for _, name := range []string{"config.worktree", "modules/one/config"} {
		if content, err := os.ReadFile(filepath.Join(tree, name)); err != nil || len(content) == 0 {
			t.Errorf("%s = %q, %v", name, content, err)
		}
	}
}

// A program that a command leaves running must not do it later.
func TestProgramLeftRunningCannotRedirectGit(t *testing.T) {
	root := fullControlProject(t)
	started, commondir := filepath.Join(root, "started.txt"), filepath.Join(root, ".git", "commondir")
	program := "echo x> started.txt & for /l %i in (0,0,1) do @if exist stop (exit) else if exist go.txt echo x> .git\\commondir"
	t.Cleanup(func() { writeFiles(t, root, "stop") })
	runner := startRunner(t, projectCommand(root, t.TempDir(), "start /b cmd /d /c \""+program+"\" >nul 2>nul"))
	if err := runner.Wait(); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "the program did not start", func() bool { return exists(started) })
	writeFiles(t, root, "go.txt")
	waitFor(t, "the program goes on", func() bool { return mayMove(root) })
	if exists(commondir) {
		t.Error("the file is still there")
	}
}

// The runner cannot look any more after a command has ended it.
func TestTheHolderLooksAfterTheRunner(t *testing.T) {
	root := fullControlProject(t)
	started, commondir := filepath.Join(root, "started.txt"), filepath.Join(root, ".git", "commondir")
	runner := startRunner(t, projectCommand(root, t.TempDir(), "echo x> started.txt & for /l %i in (0,0,1) do @if exist stop exit"))
	t.Cleanup(func() { writeFiles(t, root, "stop") })
	waitFor(t, "the command did not start", func() bool { return exists(started) })
	if err := suspendProcess(runner.Process.Pid); err != nil {
		t.Fatal(err)
	}
	writeFiles(t, root, ".git/commondir")
	if err := runner.Process.Kill(); err != nil {
		t.Fatal(err)
	}
	_ = runner.Wait()
	waitFor(t, "the file is still there", func() bool { return !exists(commondir) })
}

func suspendProcess(pid int) error {
	handle, err := windows.OpenProcess(windows.PROCESS_SUSPEND_RESUME, false, uint32(pid))
	if err != nil {
		return err
	}
	defer windows.CloseHandle(handle)
	status, _, _ := windows.NewLazySystemDLL("ntdll.dll").NewProc("NtSuspendProcess").Call(uintptr(handle))
	if status != 0 {
		return windows.NTStatus(status)
	}
	return nil
}

// A command can refuse the user in the list of a file that it makes.
func TestAFileThatRefusesTheUserIsRemoved(t *testing.T) {
	root := fullControlProject(t)
	config := projectCommand(root, t.TempDir(), "")
	executable, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	config.Command = []string{executable, "-test.run=^TestMakeAFileThatRefusesTheUser$"}
	config.Env["ZERO_TEST_REFUSE_USER"] = filepath.Join(root, ".git", "commondir")
	// The tests of this package make a folder for temporary files when they start.
	config.Env["TEMP"], config.Env["TMP"] = root, root
	code, output := runSandboxed(t, config)
	if exists(filepath.Join(root, ".git", "commondir")) || code == 0 || !strings.Contains(output, "blocked creation") || strings.Contains(output, "could not be removed") {
		t.Errorf("exit code %d: %s", code, output)
	}
}

// TestMakeAFileThatRefusesTheUser is the sandboxed command of the test above.
func TestMakeAFileThatRefusesTheUser(t *testing.T) {
	path := os.Getenv("ZERO_TEST_REFUSE_USER")
	if path == "" {
		t.Skip("runs only as a part of TestAFileThatRefusesTheUserIsRemoved")
	}
	list, err := windows.SecurityDescriptorFromString("D:P(D;;FA;;;" + testUserSID(t) + ")(A;;FA;;;WD)")
	if err != nil {
		t.Fatal(err)
	}
	name, err := windows.UTF16PtrFromString(path)
	if err != nil {
		t.Fatal(err)
	}
	attributes := windows.SecurityAttributes{SecurityDescriptor: list}
	attributes.Length = uint32(unsafe.Sizeof(attributes))
	if _, err := windows.CreateFile(name, windows.GENERIC_WRITE, windows.FILE_SHARE_READ, &attributes, windows.CREATE_NEW, windows.FILE_ATTRIBUTE_READONLY, 0); err != nil {
		t.Fatal(err)
	}
	time.Sleep(time.Minute)
}

// If the file cannot be removed, the user has to know before the next git command.
func TestAPathThatCannotBeRemovedIsReported(t *testing.T) {
	path := filepath.Join(t.TempDir(), "commondir")
	file, err := os.Create(path)
	if err != nil {
		t.Fatal(err)
	}
	defer file.Close()
	if got := removeWindowsPathsThatAppeared(0, []string{path + "2", path}); !strings.Contains(got, path+". It could not be removed") {
		t.Errorf("message = %q", got)
	}
}

// A look at thousands of paths must not take a whole processor.
func TestLookingForManyPathsTakesBreaks(t *testing.T) {
	for took, want := range map[time.Duration]time.Duration{
		0:                      windowsAppearedPollInterval,
		time.Millisecond:       windowsAppearedPollInterval,
		100 * time.Millisecond: time.Second,
	} {
		if got := windowsAppearedWait(took); got != want {
			t.Errorf("wait %v after a look of %v, want %v", got, took, want)
		}
	}
}

// Git itself, with a submodule and a linked working tree.
func TestSandboxedGitWorksWithSubmodulesAndWorktrees(t *testing.T) {
	git, err := exec.LookPath("git.exe")
	if err != nil {
		t.Skip("git is not installed")
	}
	parent := modifyOnlyFolder(t)
	root, source := filepath.Join(parent, "project"), filepath.Join(parent, "source")
	gitConfig := filepath.Join(t.TempDir(), "gitconfig")
	if err := os.WriteFile(gitConfig, []byte("[safe]\n\tdirectory = *\n[user]\n\tname = a\n\temail = a@example.com\n[protocol \"file\"]\n\tallow = always\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, args := range [][]string{
		{"init", "-q", source}, {"-C", source, "commit", "-q", "--allow-empty", "-m", "first"},
		{"init", "-q", root}, {"-C", root, "commit", "-q", "--allow-empty", "-m", "zero"}, {"-C", root, "branch", "without"},
		{"-C", root, "submodule", "--quiet", "add", source, "sub"}, {"-C", root, "commit", "-q", "-m", "first"},
		{"-C", root, "worktree", "add", "-q", filepath.Join(root, "linked")},
	} {
		command := exec.Command(git, args...)
		command.Env = append(os.Environ(), "GIT_CONFIG_GLOBAL="+gitConfig, "GIT_CONFIG_NOSYSTEM=1")
		if output, err := command.CombinedOutput(); err != nil {
			t.Fatalf("git %q: %v\n%s", args, err, output)
		}
	}
	var script []string
	for _, folder := range []string{".", "sub", "linked"} {
		script = append(script, fmt.Sprintf("echo x> %s\\a.txt && git -C %s add a.txt && git -C %s commit -q -m second && git -C %s status --short", folder, folder, folder, folder))
	}
	script = append(script, "git add sub", "git commit -q -m third", "git gc -q", "git worktree add -q again", "git worktree remove again", "git worktree add -q later",
		// Both write to the config of the submodule, also if there is nothing to do.
		"git submodule--helper update --init --recursive", "git checkout -q --recurse-submodules without", "git checkout -q --recurse-submodules -")
	home := t.TempDir()
	run := func(script string) {
		t.Helper()
		config := projectCommand(root, home, script)
		config.Env["GIT_CONFIG_GLOBAL"], config.Env["GIT_CONFIG_NOSYSTEM"] = gitConfig, "1"
		if code, output := runSandboxed(t, config); code != 0 {
			t.Fatalf("exit code %d: %s", code, output)
		}
	}
	run(strings.Join(script, " && "))
	// Made by an earlier command, and by the user.
	run("git worktree remove later && git worktree remove linked")
	for _, name := range []string{"later", "linked", ".git/worktrees/later", ".git/worktrees/linked"} {
		if exists(filepath.Join(root, name)) {
			t.Errorf("%s is still there", name)
		}
	}
}

// With .git broken, git would take the folder of the project for a git directory if it has
// a file HEAD, and read the config there.
func TestSandboxedCommandCannotMakeTheProjectAGitDirectory(t *testing.T) {
	root := makeFolder(t, fullControlProject(t), "repository")
	writeGitProject(t, root)
	home := t.TempDir()
	for _, name := range []string{"HEAD", "head"} {
		code, output := runSandboxed(t, projectCommand(root, home, "echo x> .git\\HEAD & mkdir objects & mkdir refs & echo x> config & echo ref: refs/heads/main> "+name))
		if code == 0 || exists(filepath.Join(root, "HEAD")) || !strings.Contains(output, "blocked creation") {
			t.Errorf("make %s: exit code %d: %s", name, code, output)
		}
	}
	// One that is in the project already stays as it is.
	writeGitFiles(t, root, map[string]string{"HEAD": "first\n"})
	code, output := runSandboxed(t, projectCommand(root, home, "echo second> HEAD & del /f HEAD & ren HEAD old"))
	if got, err := os.ReadFile(filepath.Join(root, "HEAD")); err != nil || string(got) != "first\n" {
		t.Errorf("HEAD = %q, %v; exit code %d: %s", got, err, code, output)
	}
}

// A folder that cannot be looked into can have settings of git in it. The next command
// would run without their protection.
func TestNoCommandRunsIfGitDirectoriesCannotBeFound(t *testing.T) {
	for name, block := range map[string]func(t *testing.T, path string) (unblock func()){
		"open in a program that was left running": func(t *testing.T, path string) func() {
			name, err := windows.UTF16PtrFromString(path)
			if err != nil {
				t.Fatal(err)
			}
			folder, err := windows.CreateFile(name, windows.FILE_LIST_DIRECTORY, 0, nil, windows.OPEN_EXISTING, windows.FILE_FLAG_BACKUP_SEMANTICS, 0)
			if err != nil {
				t.Fatal(err)
			}
			return func() { _ = windows.CloseHandle(folder) }
		},
		"permissions": func(t *testing.T, path string) func() {
			setDACL(t, path, "D:P(D;;CC;;;"+testUserSID(t)+")(A;OICI;FA;;;"+testUserSID(t)+")")
			return func() { setDACL(t, path, "D:P(A;OICI;FA;;;"+testUserSID(t)+")") }
		},
	} {
		t.Run(name, func(t *testing.T) {
			root := makeFolder(t, fullControlProject(t), "repository")
			writeGitProject(t, root)
			config := projectCommand(root, t.TempDir(), "echo x> ran.txt")
			unblock := block(t, filepath.Join(root, ".git", "worktrees"))
			code, output := runSandboxed(t, config)
			unblock()
			if code == 0 || exists(filepath.Join(root, "ran.txt")) || !strings.Contains(output, "look for the settings of git") {
				t.Errorf("exit code %d: %s", code, output)
			}
			if code, output := runSandboxed(t, config); code != 0 {
				t.Errorf("exit code %d afterwards: %s", code, output)
			}
		})
	}
}
