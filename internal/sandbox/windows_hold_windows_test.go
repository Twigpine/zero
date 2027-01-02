//go:build windows

package sandbox

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"
)

// fullControlProject is a project like those in the user's profile: the user has full
// control, so the folder above lets the user delete and rename everything.
func fullControlProject(t *testing.T) string {
	t.Helper()
	parent := sharesFolder(t)
	setDACL(t, parent, "D:(A;OICI;FA;;;"+testUserSID(t)+")(A;OICI;FA;;;SY)")
	root := makeFolder(t, parent, "project")
	writeFiles(t, root, ".git/config", ".git/hooks/pre-commit", ".git/index", ".zero/config.json", ".agents/one.md", "docs/a/fixed/page.txt", "other/file.txt")
	return root
}

func wantInPlace(t *testing.T, root string, names ...string) {
	t.Helper()
	for _, name := range names {
		if _, err := os.Stat(filepath.Join(root, name)); err != nil {
			t.Errorf("a protected path was moved: %v", err)
		}
	}
}

// waitFor fails the test if done does not report true within some seconds.
func waitFor(t *testing.T, what string, done func() bool) {
	t.Helper()
	for deadline := time.Now().Add(20 * time.Second); !done(); time.Sleep(20 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatalf("timed out: %s", what)
		}
	}
}

func mayMove(path string) bool {
	if os.Rename(path, path+"-moved") != nil {
		return false
	}
	return os.Rename(path+"-moved", path) == nil
}

func TestSandboxedCommandCannotMoveProtectedPathsWithFullControl(t *testing.T) {
	for name, sddl := range map[string]string{
		"user":     "",
		"everyone": "D:(A;OICI;FA;;;WD)",
	} {
		t.Run(name, func(t *testing.T) {
			root := fullControlProject(t)
			if sddl != "" {
				setDACLWith(t, root, sddl, windows.UNPROTECTED_DACL_SECURITY_INFORMATION)
			}
			second := makeFolder(t, filepath.Dir(root), "second")
			writeFiles(t, second, "plain/file.txt")
			config := projectCommand(root, t.TempDir(), "")
			config.PermissionProfile.FileSystem.DenyWrite = []string{filepath.Join(root, "docs", "a", "fixed")}
			config.PermissionProfile.FileSystem.WriteRoots = append(config.PermissionProfile.FileSystem.WriteRoots, WritableRoot{Root: second})
			run := func(script string) (int, string) {
				config.Command = []string{"cmd.exe", "/d", "/c", script}
				return runSandboxed(t, config)
			}
			if code, output := run("ren other renamed && del renamed\\file.txt && rd renamed && move ..\\second\\plain ."); code != 0 {
				t.Fatalf("exit code %d: %s", code, output)
			}
			run(strings.Join([]string{
				"ren .git moved", "ren .git\\hooks moved", "ren .zero moved", "ren .agents moved",
				"ren docs moved", "ren docs\\a moved", "ren docs\\a\\fixed moved",
				"cd ..\\second", "move ..\\project .", "cd ..", "ren project moved",
			}, " & "))
			// With full control for everyone a command may also change the entries.
			run("icacls .git /reset & icacls .git /inheritance:r /grant:r *S-1-1-0:F & ren .git\\hooks moved & ren .git moved")
			wantInPlace(t, root, ".git/config", ".git/hooks/pre-commit", ".zero/config.json", ".agents/one.md", "docs/a/fixed/page.txt")

			// Afterwards everything can be moved again.
			for _, path := range []string{filepath.Join(root, ".git", "hooks"), filepath.Join(root, ".zero"), root} {
				waitFor(t, path+" is still held", func() bool { return mayMove(path) })
			}
		})
	}
}

// What the user does in the project meanwhile must work.
func TestHeldPathsStayUsable(t *testing.T) {
	git, err := exec.LookPath("git")
	if err != nil {
		t.Skip("git is not installed")
	}
	root := fullControlProject(t)
	if err := os.RemoveAll(filepath.Join(root, ".git")); err != nil {
		t.Fatal(err)
	}
	runGit := func(args ...string) {
		t.Helper()
		command := exec.Command(git, append([]string{"-C", root}, args...)...)
		command.Env = append(os.Environ(), "GIT_CONFIG_GLOBAL="+os.DevNull, "GIT_CONFIG_SYSTEM="+os.DevNull)
		if output, err := command.CombinedOutput(); err != nil {
			t.Fatalf("git %s: %v\n%s", strings.Join(args, " "), err, output)
		}
	}
	runGit("init", "-q")
	writeFiles(t, root, ".git/hooks/pre-commit")
	plan, err := BuildWindowsACLPlan(projectCommand(root, t.TempDir(), ""))
	if err != nil {
		t.Fatal(err)
	}
	// Two commands at the same time hold the same paths.
	for range 2 {
		job, err := newWindowsCommandJob(plan, nil, func() error { return nil })
		if err != nil {
			t.Fatal(err)
		}
		defer job.close()
	}
	runGit("config", "user.name", "someone")
	runGit("config", "--unset", "user.name")
	writeFiles(t, root, ".git/hooks/pre-push", ".zero/new.json")
	for _, name := range []string{".git/hooks/pre-commit", ".zero/config.json"} {
		if err := os.Remove(filepath.Join(root, name)); err != nil {
			t.Error(err)
		}
	}
	if mayMove(filepath.Join(root, ".git", "hooks")) {
		t.Error("the folder of the hooks can be moved")
	}
}

// A protected file that is not .git/config is kept in place itself. That is on purpose: it
// can be changed while a command runs, but not replaced.
func TestAHeldFileCanBeChangedButNotReplaced(t *testing.T) {
	root := fullControlProject(t)
	file, saved := filepath.Join(root, "settings.json"), filepath.Join(root, "settings.json.new")
	writeFiles(t, root, "settings.json", "settings.json.new")
	config := projectCommand(root, t.TempDir(), "")
	config.PermissionProfile.FileSystem.DenyWrite = []string{file}
	plan, err := BuildWindowsACLPlan(config)
	if err != nil {
		t.Fatal(err)
	}
	job, err := newWindowsCommandJob(plan, nil, func() error { return nil })
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(file, []byte("changed"), 0o600); err != nil {
		t.Error(err)
	}
	if os.Rename(saved, file) == nil || os.Remove(file) == nil {
		t.Error("the file was replaced or deleted while a command runs")
	}
	job.close()
	waitFor(t, "replace the file after the command", func() bool { return os.Rename(saved, file) == nil })
}

// Another program can make a protected folder while the permissions are looked at. It has
// to be in place before that, like one that was there.
func TestAPathMadeDuringTheSetupIsHeldToo(t *testing.T) {
	root := makeFolder(t, filepath.Dir(fullControlProject(t)), "empty")
	plan, err := BuildWindowsACLPlan(projectCommand(root, t.TempDir(), ""))
	if err != nil {
		t.Fatal(err)
	}
	setups := 0
	job, err := newWindowsCommandJob(plan, nil, func() error {
		if setups++; setups == 1 {
			writeFiles(t, root, ".git/config")
		} else if mayMove(filepath.Join(root, ".git")) {
			t.Error("the setup looks at a folder that is not in place")
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	defer job.close()
	if setups != 2 || job.holder == nil {
		t.Errorf("%d setups, holder %v; want 2 and one that keeps the folder in place", setups, job.holder)
	}
}

// If the permissions are not there, the command must not start.
func TestAFailedSetupEndsTheJob(t *testing.T) {
	root := fullControlProject(t)
	plan, err := BuildWindowsACLPlan(projectCommand(root, t.TempDir(), ""))
	if err != nil {
		t.Fatal(err)
	}
	want := errors.New("no permission")
	if _, err := newWindowsCommandJob(plan, nil, func() error { return want }); !errors.Is(err, want) {
		t.Errorf("error = %v, want %v", err, want)
	}
	if !mayMove(filepath.Join(root, ".git")) {
		t.Error("the folder is still held")
	}
}

// startRunner starts the runner in a process of its own.
func startRunner(t *testing.T, config WindowsSandboxCommandConfig) *exec.Cmd {
	t.Helper()
	args, err := BuildWindowsSandboxCommandArgs(WindowsSandboxCommandArgsOptions{
		SandboxHome:       config.SandboxHome,
		CommandCWD:        config.CommandCWD,
		WorkspaceRoots:    config.WorkspaceRoots,
		SandboxLevel:      config.SandboxLevel,
		PermissionProfile: config.PermissionProfile,
		Env:               os.Environ(),
		Command:           config.Command,
	})
	if err != nil {
		t.Fatal(err)
	}
	executable, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	runner := exec.Command(executable, append([]string{WindowsCommandRunnerSubcommand}, args...)...)
	if err := runner.Start(); err != nil {
		t.Fatal(err)
	}
	return runner
}

// keepsMovingHooks tries to move the folder of the hooks until there is a file "stop".
const keepsMovingHooks = "for /l %i in (1,1,100000000) do @if exist stop (exit) else (ren .git\\hooks moved & echo %i> tried.txt)"

func exists(path string) bool {
	_, err := os.Stat(path)
	return err == nil
}

// A program that a command leaves running goes on, and the paths stay held as long.
func TestProtectedPathsStayInPlaceForProgramsLeftRunning(t *testing.T) {
	root := fullControlProject(t)
	hooks, tried := filepath.Join(root, ".git", "hooks"), filepath.Join(root, "tried.txt")
	runner := startRunner(t, projectCommand(root, t.TempDir(), "start /b cmd /d /c \""+keepsMovingHooks+"\" >nul 2>nul"))
	t.Cleanup(func() { writeFiles(t, root, "stop") })
	if err := runner.Wait(); err != nil {
		t.Fatal(err)
	}
	_ = os.Remove(tried)
	waitFor(t, "the program that was left running has ended", func() bool { return exists(tried) })
	if !exists(hooks) {
		t.Error("it moved the folder of the hooks")
	}
	writeFiles(t, root, "stop")
	waitFor(t, "the paths are still held", func() bool { return mayMove(hooks) })
}

// A command may end the runner. Then its programs have to end with it.
func TestCommandEndsWithTheRunner(t *testing.T) {
	root := fullControlProject(t)
	hooks, tried := filepath.Join(root, ".git", "hooks"), filepath.Join(root, "tried.txt")
	runner := startRunner(t, projectCommand(root, t.TempDir(), keepsMovingHooks+" >nul 2>nul"))
	t.Cleanup(func() { writeFiles(t, root, "stop") })
	waitFor(t, "the command did not start", func() bool { return exists(tried) })
	if err := runner.Process.Kill(); err != nil {
		t.Fatal(err)
	}
	_ = runner.Wait()
	waitFor(t, "the command goes on without the runner", func() bool { return mayMove(root) })
	if _ = os.Remove(tried); !exists(hooks) {
		t.Error("the command moved the folder of the hooks")
	}
	time.Sleep(300 * time.Millisecond)
	if exists(tried) {
		t.Error("the command goes on without the runner")
	}
}

// If the holder ends too early, nothing keeps the paths in place any more.
func TestCommandEndsWithTheHolder(t *testing.T) {
	root := fullControlProject(t)
	plan, err := BuildWindowsACLPlan(projectCommand(root, t.TempDir(), ""))
	if err != nil {
		t.Fatal(err)
	}
	job, err := newWindowsCommandJob(plan, nil, func() error { return nil })
	if err != nil {
		t.Fatal(err)
	}
	program := exec.Command("ping.exe", "-n", "60", "127.0.0.1")
	if err := program.Start(); err != nil {
		job.close()
		t.Fatal(err)
	}
	defer program.Process.Kill()
	if err := program.Process.WithHandle(func(handle uintptr) {
		err = windows.AssignProcessToJobObject(job.job, windows.Handle(handle))
	}); err != nil {
		t.Fatal(err)
	}
	if killed := job.holder.Process.Kill(); err != nil || killed != nil {
		t.Fatal(err, killed)
	}
	started := time.Now()
	job.close()
	_ = program.Wait()
	if took := time.Since(started); took > 30*time.Second {
		t.Errorf("the program went on for %v", took)
	}
}

func TestSandboxedCommandCannotReachTheHolder(t *testing.T) {
	root := fullControlProject(t)
	config := projectCommand(root, t.TempDir(), "")
	executable, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	config.Command = []string{executable, "-test.run=^TestReachForTheHolder$", "-test.v"}
	config.Env["ZERO_TEST_REACH_FOR_HOLDER"] = "1"
	// The tests of this package make a folder for temporary files when they start.
	config.Env["TEMP"], config.Env["TMP"] = root, root
	if code, output := runSandboxed(t, config); code != 0 || !strings.Contains(output, "looked at 1 holder") {
		t.Errorf("exit code %d: %s", code, output)
	}
}

// TestReachForTheHolder is the sandboxed command of the test above.
func TestReachForTheHolder(t *testing.T) {
	if os.Getenv("ZERO_TEST_REACH_FOR_HOLDER") == "" {
		t.Skip("runs only as a part of TestSandboxedCommandCannotReachTheHolder")
	}
	snapshot, err := windows.CreateToolhelp32Snapshot(windows.TH32CS_SNAPPROCESS, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer windows.CloseHandle(snapshot)
	looked, runner, self := 0, uint32(os.Getppid()), uint32(os.Getpid())
	entry := windows.ProcessEntry32{Size: uint32(unsafe.Sizeof(windows.ProcessEntry32{}))}
	for err := windows.Process32First(snapshot, &entry); err == nil; err = windows.Process32Next(snapshot, &entry) {
		// The runner has started this process and the holder.
		if entry.ParentProcessID != runner || entry.ProcessID == self || !strings.EqualFold(windows.UTF16ToString(entry.ExeFile[:]), filepath.Base(os.Args[0])) {
			continue
		}
		looked++
		for name, right := range map[string]uint32{
			"terminate":        windows.PROCESS_TERMINATE,
			"suspend":          windows.PROCESS_SUSPEND_RESUME,
			"create thread":    windows.PROCESS_CREATE_THREAD,
			"write memory":     windows.PROCESS_VM_WRITE,
			"duplicate handle": windows.PROCESS_DUP_HANDLE,
			"write DACL":       windows.WRITE_DAC,
			"write owner":      windows.WRITE_OWNER,
		} {
			if handle, err := windows.OpenProcess(right, false, entry.ProcessID); err == nil {
				_ = windows.CloseHandle(handle)
				t.Errorf("the command may %s", name)
			}
		}
	}
	t.Logf("looked at %d holder", looked)
}
