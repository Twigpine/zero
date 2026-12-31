//go:build windows

package sandbox

import (
	"bytes"
	"cmp"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"
)

var realSharedFolderRoots = windowsSharedFolderRoots

// No test may look at or change the shared folders of the machine it runs on.
func TestMain(m *testing.M) {
	windowsSharedFolderRoots = func() []windowsSharedFolderRoot { return nil }
	// The runner starts its own executable, which is this one in a test.
	if runWindowsHolder(os.Args[1:]) {
		os.Exit(0)
	}
	if len(os.Args) > 1 && os.Args[1] == WindowsCommandRunnerSubcommand {
		os.Exit(RunWindowsSandboxCommandRunner(os.Args[2:], os.Stderr))
	}
	// Tests call the runner many times in this process. Every call would put it into one
	// more job, and Windows then refuses to start a command.
	windowsJoinChildKillJob = func() (windows.Handle, error) { return 0, nil }
	os.Exit(m.Run())
}

func lookForSharedFoldersIn(t *testing.T, roots ...windowsSharedFolderRoot) {
	t.Helper()
	before := windowsSharedFolderRoots
	windowsSharedFolderRoots = func() []windowsSharedFolderRoot { return roots }
	t.Cleanup(func() { windowsSharedFolderRoots = before })
}

func setDACL(t *testing.T, path, sddl string) {
	t.Helper()
	setDACLWith(t, path, sddl, windows.PROTECTED_DACL_SECURITY_INFORMATION)
}

func setDACLWith(t *testing.T, path, sddl string, inheritance windows.SECURITY_INFORMATION) {
	t.Helper()
	var dacl *windows.ACL
	if sddl != "" {
		descriptor, err := windows.SecurityDescriptorFromString(sddl)
		if err != nil {
			t.Fatal(err)
		}
		if dacl, _, err = descriptor.DACL(); err != nil {
			t.Fatal(err)
		}
	}
	if err := windows.SetNamedSecurityInfo(path, windows.SE_FILE_OBJECT, windows.DACL_SECURITY_INFORMATION|inheritance, nil, nil, dacl, nil); err != nil {
		t.Fatal(err)
	}
}

// sharesFolder returns a new folder that is not shared, by its real name. That can
// differ from the one TempDir returns, which may have short names in it.
func sharesFolder(t *testing.T) string {
	t.Helper()
	path, err := windowsRealPath(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	setDACL(t, path, notForEveryone)
	return path
}

// makeLink makes a junction, which needs no administrator.
func makeLink(t *testing.T, link, target string) {
	t.Helper()
	if output, err := exec.Command("cmd.exe", "/d", "/c", "mklink", "/J", link, target).CombinedOutput(); err != nil {
		t.Fatalf("mklink: %v: %s", err, output)
	}
	t.Cleanup(func() {
		// What kept it in place for a command can still have it open for a moment.
		for deadline := time.Now().Add(20 * time.Second); errors.Is(os.Remove(link), windows.ERROR_SHARING_VIOLATION) && time.Now().Before(deadline); {
			time.Sleep(20 * time.Millisecond)
		}
	})
}

// testGuard returns a guard that knows the workspaces of a sandbox home.
func testGuard(t *testing.T, sandboxHome string) windowsSharedFolderGuard {
	t.Helper()
	guard, err := newWindowsSharedFolderGuard()
	if err != nil {
		t.Fatal(err)
	}
	if guard.workspaces, err = loadWindowsWorkspaces(sandboxHome); err != nil {
		t.Fatal(err)
	}
	return guard
}

// lookAgain looks as if a day had passed.
func lookAgain(t *testing.T, config WindowsSandboxCommandConfig) WindowsSharedFolders {
	t.Helper()
	if err := refreshWindowsSharedFolders(config, true); err != nil {
		t.Fatal(err)
	}
	result, ok, err := LoadWindowsSharedFolders(config.SandboxHome)
	if err != nil || !ok {
		t.Fatalf("result = %v, %v", ok, err)
	}
	return result
}

func makeFolder(t *testing.T, parts ...string) string {
	t.Helper()
	path := filepath.Join(parts...)
	if err := os.MkdirAll(path, 0o700); err != nil {
		t.Fatal(err)
	}
	return path
}

const (
	everyoneFull    = "D:(A;OICI;FA;;;WD)"
	notForEveryone  = "D:(A;OICI;FA;;;OW)(A;OICI;FA;;;SY)(A;OICI;0x1200a9;;;WD)"
	testWriteMarker = "written.txt"
)

func sandboxedCommandIn(root, sandboxHome string, command ...string) WindowsSandboxCommandConfig {
	env := map[string]string{}
	for _, entry := range os.Environ() {
		if key, value, ok := strings.Cut(entry, "="); ok && key != "" {
			env[key] = value
		}
	}
	return WindowsSandboxCommandConfig{
		SandboxHome:    sandboxHome,
		CommandCWD:     root,
		WorkspaceRoots: []string{root},
		SandboxLevel:   WindowsSandboxLevelUnelevated,
		Env:            env,
		Command:        command,
		PermissionProfile: PermissionProfile{
			FileSystem: FileSystemPolicy{
				Kind:                 FileSystemRestricted,
				ReadRoots:            []string{root},
				WriteRoots:           []WritableRoot{{Root: root, ProtectedMetadataNames: []string{".zero"}}},
				IncludePlatformRoots: true,
			},
			Network: NetworkPolicy{Mode: NetworkDeny},
		},
	}
}

// runSandboxed runs a command through the real runner, in this process, and
// returns its exit code with everything it printed.
func runSandboxed(t *testing.T, config WindowsSandboxCommandConfig) (int, string) {
	t.Helper()
	output, err := os.Create(filepath.Join(t.TempDir(), "output"))
	if err != nil {
		t.Fatal(err)
	}
	defer output.Close()
	nothing, err := os.Open(os.DevNull)
	if err != nil {
		t.Fatal(err)
	}
	defer nothing.Close()
	stdin, stdout, stderr := os.Stdin, os.Stdout, os.Stderr
	os.Stdin, os.Stdout, os.Stderr = nothing, output, output
	var problems bytes.Buffer
	code := runWindowsSandboxCommand(config, &problems)
	os.Stdin, os.Stdout, os.Stderr = stdin, stdout, stderr
	if _, err := output.Seek(0, io.SeekStart); err != nil {
		t.Fatal(err)
	}
	printed, err := io.ReadAll(output)
	if err != nil {
		t.Fatal(err)
	}
	return code, problems.String() + string(printed)
}

func mayWrite(t *testing.T, config WindowsSandboxCommandConfig, dir string) bool {
	t.Helper()
	marker := filepath.Join(dir, testWriteMarker)
	config.Command = deniedWriteCommand(marker)
	code, output := runSandboxed(t, config)
	_, err := os.Stat(marker)
	written := err == nil
	if written {
		_ = os.Remove(marker)
	}
	if written && code != 0 || !written && code != deniedWriteExitCode {
		t.Fatalf("writing to %s: written %v, but exit code %d: %s", dir, written, code, output)
	}
	return written
}

// These programs open the null device or a random number device when they start.
// All of them stopped working in the sandbox unnoticed for months (#1305).
func TestCommonProgramsRunInTheWindowsSandbox(t *testing.T) {
	root := t.TempDir()
	home := t.TempDir()
	// The cargo in PATH can be rustup, which reads its settings first.
	rustup := cmp.Or(os.Getenv("RUSTUP_HOME"), filepath.Join(os.Getenv("USERPROFILE"), ".rustup"))
	cargo, err := filepath.Glob(filepath.Join(rustup, "toolchains", "*", "bin", "cargo.exe"))
	if err != nil {
		t.Fatal(err)
	}
	isolatePrograms(t)
	for _, command := range [][]string{
		{"git", "init", "--quiet", "repository"},
		{"git", "-C", "repository", "status"},
		{"python", "-c", "import random, subprocess; open('python.txt', 'w').write(str(random.random()))"},
		{"curl.exe", "--version"},
		{append(cargo, "cargo")[0], "--version"},
		{"dotnet", "--version"},
		{"node", "-e", "require('fs').writeFileSync('node.txt', require('crypto').randomUUID())"},
		{"go", "version"},
		{"pwsh.exe", "-NoLogo", "-NoProfile", "-Command", "Set-Content pwsh.txt (New-Guid)"},
		{"powershell.exe", "-NoLogo", "-NoProfile", "-Command", "Set-Content powershell.txt ([guid]::NewGuid())"},
	} {
		t.Run(filepath.Base(command[0])+" "+strings.Join(command[1:min(len(command), 4)], " "), func(t *testing.T) {
			path, err := exec.LookPath(command[0])
			if err != nil {
				t.Skip(err)
			}
			direct := exec.Command(path, command[1:]...)
			direct.Dir = t.TempDir()
			if output, err := direct.CombinedOutput(); err != nil && !slices.Contains(command, "-C") {
				t.Skipf("does not run outside the sandbox either: %v: %s", err, output)
			}
			config := sandboxedCommandIn(root, home, append([]string{path}, command[1:]...)...)
			if code, output := runSandboxed(t, config); code != 0 {
				t.Errorf("exit code %#x: %s", uint32(code), output)
			}
		})
	}
}

// isolatePrograms keeps programs away from the settings and caches of the developer.
func isolatePrograms(t *testing.T) {
	t.Helper()
	for _, entry := range os.Environ() {
		name, _, _ := strings.Cut(entry, "=")
		for _, prefix := range []string{"GIT_", "PYTHON", "NODE_", "CURL_", "DOTNET_", "GO"} {
			if strings.HasPrefix(strings.ToUpper(name), prefix) {
				t.Setenv(name, "") // so that it is set again after the test
				if err := os.Unsetenv(name); err != nil {
					t.Fatal(err)
				}
			}
		}
	}
	private := t.TempDir()
	for _, name := range []string{"HOME", "USERPROFILE", "APPDATA", "LOCALAPPDATA", "XDG_CONFIG_HOME", "XDG_CACHE_HOME", "DOTNET_CLI_HOME", "GOPATH", "GOCACHE", "RUSTUP_HOME", "CARGO_HOME"} {
		t.Setenv(name, private)
	}
	t.Setenv("GIT_CONFIG_NOSYSTEM", "1")
	t.Setenv("GOENV", "off")
	t.Setenv("GOTOOLCHAIN", "local")
}

func TestSandboxMayNotWriteToSharedFolders(t *testing.T) {
	root, shares := t.TempDir(), sharesFolder(t)
	shared := makeFolder(t, shares, "shared")
	below := makeFolder(t, shared, "below")
	noList := makeFolder(t, shares, "no list")
	deep := makeFolder(t, shares, "one", "two")
	own := makeFolder(t, shared, "own list")
	setDACL(t, shared, everyoneFull)
	setDACL(t, noList, "")
	setDACL(t, deep, everyoneFull)
	setDACL(t, own, everyoneFull)
	private := makeFolder(t, shares, "private")
	// The real folder behind a link in PATH counts.
	linked := makeFolder(t, shares, "deeper", "than", "the", "look")
	setDACL(t, linked, everyoneFull)
	makeLink(t, filepath.Join(shares, "link"), linked)
	folders := []string{shared, below, noList, deep, own, linked}
	// Files in a folder without a list are private to who made them.
	secret := filepath.Join(noList, "secret.txt")
	if err := os.WriteFile(secret, nil, 0o600); err != nil {
		t.Fatal(err)
	}

	// Without the guard all of them are open, so the test measures it.
	unguarded := sandboxedCommandIn(root, t.TempDir())
	if !mayWrite(t, unguarded, root) || mayWrite(t, unguarded, private) {
		t.Fatal("the sandbox does not work at all")
	}
	for _, folder := range folders {
		if !mayWrite(t, unguarded, folder) {
			t.Fatalf("%s is not open to begin with", folder)
		}
	}

	lookForSharedFoldersIn(t, windowsSharedFolderRoot{filepath.Join(shares, "link"), 0}, windowsSharedFolderRoot{shares, 2})
	guarded := sandboxedCommandIn(root, t.TempDir())
	for _, folder := range folders {
		if mayWrite(t, guarded, folder) {
			t.Errorf("the sandbox can write to %s", folder)
		}
		// Everybody else still can.
		file := filepath.Join(folder, "outside.txt")
		if err := os.WriteFile(file, nil, 0o600); err != nil {
			t.Errorf("the folder is now closed outside the sandbox: %v", err)
		} else if err := os.Remove(file); err != nil {
			t.Error(err)
		}
	}
	if !mayWrite(t, guarded, root) {
		t.Error("the sandbox can no longer write to its workspace")
	}
	result, ok, err := LoadWindowsSharedFolders(guarded.SandboxHome)
	if err != nil || !ok || len(result.Open) != 0 {
		t.Fatalf("result = %+v, %v, %v, want no open folder", result, ok, err)
	}
	slices.Sort(result.Protected)
	want := []string{noList, deep, shared, own, linked}
	slices.Sort(want)
	if !slices.Equal(result.Protected, want) {
		t.Errorf("protected %q, want %q", result.Protected, want)
	}
	later := filepath.Join(noList, "later.txt")
	if err := os.WriteFile(later, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	for _, file := range []string{secret, later} {
		descriptor, err := windows.GetNamedSecurityInfo(file, windows.SE_FILE_OBJECT, windows.DACL_SECURITY_INFORMATION)
		if err != nil {
			t.Fatal(err)
		}
		if list := descriptor.String(); strings.Contains(list, ";;;WD)") {
			t.Errorf("%s is now open to everyone", filepath.Base(file))
		}
	}
}

func TestSharedFolderThatIsAWorkspaceStaysWritable(t *testing.T) {
	shares := sharesFolder(t)
	shared := makeFolder(t, shares, "shared")
	sub := makeFolder(t, shared, "sub")
	nested := makeFolder(t, shared, "nested")
	setDACL(t, shared, everyoneFull)
	setDACL(t, sub, everyoneFull)
	lookForSharedFoldersIn(t, windowsSharedFolderRoot{shares, 3})
	home := t.TempDir()
	other := sandboxedCommandIn(t.TempDir(), home)
	if mayWrite(t, other, shared) || mayWrite(t, other, sub) {
		t.Fatal("the sandbox can write to a shared folder")
	}

	// A workspace below a protected folder inherits the deny entry.
	config := sandboxedCommandIn(nested, home, "cmd.exe", "/d", "/c",
		"echo 1>a.txt && echo 2>>a.txt && ren a.txt b.txt && copy b.txt c.txt >nul && del b.txt && mkdir d && echo 3>d\\e.txt")
	if code, output := runSandboxed(t, config); code != 0 {
		t.Errorf("a workspace in a protected folder does not work, exit code %d: %s", code, output)
	}
	for name, want := range map[string]bool{"a.txt": false, "b.txt": false, "c.txt": true, `d\e.txt`: true} {
		if _, err := os.Stat(filepath.Join(nested, name)); (err == nil) != want {
			t.Errorf("%s: %v, want it there: %v", name, err, want)
		}
	}
	// The protected folder itself becomes a workspace.
	workspace := sandboxedCommandIn(shared, home)
	if !mayWrite(t, workspace, shared) || !mayWrite(t, workspace, sub) {
		t.Error("the sandbox cannot write to its own workspace")
	}
	// They are open to the other sandbox now, which is known at once and after the next
	// look, which leaves them alone.
	result, _, err := LoadWindowsSharedFolders(home)
	if err != nil {
		t.Fatal(err)
	}
	for _, result := range []WindowsSharedFolders{result, lookAgain(t, other)} {
		if len(result.Protected) != 0 || !slices.Equal(result.Open, []string{shared, sub}) {
			t.Errorf("result = %+v, want both folders open", result)
		}
	}
	guard := testGuard(t, home)
	for _, folder := range []string{shared, sub} {
		if !guard.state(folder).open {
			t.Errorf("the next look closed %s, where a command can be running", folder)
		}
	}
	if !mayWrite(t, workspace, shared) || !mayWrite(t, workspace, sub) {
		t.Error("the next look closed a workspace")
	}
}

// A workspace counts once the sandbox was let into it. A command that failed to start
// at the top of a drive must not keep every folder on the drive open.
func TestFailedWorkspaceDoesNotKeepSharedFoldersOpen(t *testing.T) {
	shares := sharesFolder(t)
	shared := makeFolder(t, shares, "shared")
	setDACL(t, shared, everyoneFull)
	lookForSharedFoldersIn(t, windowsSharedFolderRoot{shares, 1})
	home := t.TempDir()
	if _, err := BuildWindowsACLPlan(sandboxedCommandIn(shares, home)); err != nil {
		t.Fatal(err)
	}
	if mayWrite(t, sandboxedCommandIn(t.TempDir(), home), shared) {
		t.Error("the sandbox can write to a shared folder")
	}
}

// The entry can be from another sandbox home, or its record can be lost.
func TestWorkspaceOpensFoldersThatAnotherSandboxHomeClosed(t *testing.T) {
	shares := sharesFolder(t)
	project := makeFolder(t, shares, "project")
	data := makeFolder(t, project, "data")
	setDACL(t, data, everyoneFull)
	lookForSharedFoldersIn(t, windowsSharedFolderRoot{shares, 2})
	if mayWrite(t, sandboxedCommandIn(t.TempDir(), t.TempDir()), data) {
		t.Fatal("the sandbox can write to a shared folder")
	}
	// The name of the workspace leads through a junction.
	link := filepath.Join(t.TempDir(), "link")
	makeLink(t, link, shares)
	workspace := sandboxedCommandIn(filepath.Join(link, "project"), t.TempDir())
	if !mayWrite(t, workspace, data) {
		t.Error("the sandbox cannot write to a folder in its own workspace")
	}
	// The other one closes it again, after this one noted that it is open.
	if result := lookAgain(t, workspace); !slices.Equal(result.Open, []string{data}) {
		t.Fatalf("result = %+v, want the folder open", result)
	}
	testGuard(t, t.TempDir()).protect(data)
	if !mayWrite(t, workspace, data) {
		t.Error("the sandbox cannot write to a folder that another one closed again")
	}
}

// Nothing is written down twice when a command ends before the folder is closed, so
// what will be closed has to be known before.
func TestSharedFoldersAreKnownBeforeTheyAreClosed(t *testing.T) {
	shares := sharesFolder(t)
	shared := makeFolder(t, shares, "shared")
	setDACL(t, shared, everyoneFull)
	for i := range 500 {
		if err := os.WriteFile(filepath.Join(shared, strconv.Itoa(i)), nil, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	lookForSharedFoldersIn(t, windowsSharedFolderRoot{shares, 1})
	config := sandboxedCommandIn(t.TempDir(), t.TempDir())
	wait := windowsSharedFoldersWait
	windowsSharedFoldersWait = 0
	look := guardWindowsSharedFolders(config)
	defer func() {
		<-look
		windowsSharedFoldersWait = wait
	}()
	for deadline := time.Now().Add(20 * time.Second); time.Now().Before(deadline); time.Sleep(time.Millisecond) {
		result, ok, err := LoadWindowsSharedFolders(config.SandboxHome)
		if err != nil {
			t.Fatal(err)
		}
		if ok {
			if !slices.Equal(result.Protected, []string{shared}) {
				t.Errorf("first result = %+v, want the folder as protected", result)
			}
			return
		}
	}
	t.Fatal("no result")
}

// A command can replace a folder in its workspace by a link to another one.
func TestWorkspaceCannotOpenAFolderElsewhere(t *testing.T) {
	shares := sharesFolder(t)
	inside := makeFolder(t, shares, "workspace", "tools", "bin")
	outside := makeFolder(t, shares, "vendor", "bin")
	setDACL(t, inside, everyoneFull)
	setDACL(t, outside, everyoneFull)
	lookForSharedFoldersIn(t, windowsSharedFolderRoot{shares, 3})
	home := t.TempDir()
	if mayWrite(t, sandboxedCommandIn(t.TempDir(), home), outside) {
		t.Fatal("the sandbox can write to a shared folder")
	}
	tools := filepath.Dir(inside)
	if err := os.Rename(tools, tools+" old"); err != nil {
		t.Fatal(err)
	}
	makeLink(t, tools, filepath.Dir(outside))
	if mayWrite(t, sandboxedCommandIn(filepath.Dir(tools), home), outside) {
		t.Error("a link in the workspace opened a folder outside of it")
	}
}

// The same with a folder that the command may write to by itself. A command alone can
// do this, because a folder in the workspace is its own.
func TestCommandCannotOpenFoldersThroughItsWriteRoots(t *testing.T) {
	shares := sharesFolder(t)
	vendor := makeFolder(t, shares, "vendor")
	bin := makeFolder(t, vendor, "bin")
	setDACL(t, bin, everyoneFull)
	lookForSharedFoldersIn(t, windowsSharedFolderRoot{shares, 2})
	workspace, home := t.TempDir(), t.TempDir()
	out, data := makeFolder(t, workspace, "out"), makeFolder(t, workspace, "data")
	setDACL(t, data, everyoneFull)
	config := sandboxedCommandIn(workspace, home)
	config.PermissionProfile.FileSystem.WriteRoots = append(config.PermissionProfile.FileSystem.WriteRoots, WritableRoot{Root: out}, WritableRoot{Root: data})
	for _, target := range []string{bin, vendor} {
		if mayWrite(t, config, bin) {
			t.Fatal("the sandbox can write to a shared folder")
		}
		config.Command = []string{"cmd.exe", "/d", "/c", "rmdir", out, "&&", "mklink", "/J", out, target}
		if code, output := runSandboxed(t, config); code != 0 {
			t.Fatalf("exit code %d: %s", code, output)
		}
		if mayWrite(t, config, bin) {
			t.Errorf("a link to %s in the workspace opened a folder outside of it", filepath.Base(target))
		}
	}
	// One that is where its name says is opened.
	testGuard(t, home).protect(data)
	if !mayWrite(t, config, data) {
		t.Error("the sandbox cannot write to a folder in its own workspace")
	}
}

// The same with a folder in one that is open to everyone. Every command can replace it,
// also when the other folder was closed later.
func TestCommandCannotOpenFoldersThroughASharedFolder(t *testing.T) {
	for name, test := range map[string]struct {
		root   string
		closed bool
	}{"root": {"data", false}, "above": {filepath.Join("data", "bin"), false}, "closed later": {filepath.Join("data", "bin"), true}} {
		t.Run(name, func(t *testing.T) {
			shares, workspace, home := sharesFolder(t), t.TempDir(), t.TempDir()
			vendor := makeFolder(t, shares, "vendor")
			bin := makeFolder(t, vendor, "bin")
			tools := makeFolder(t, shares, "tools")
			root := makeFolder(t, tools, test.root)
			setDACL(t, tools, everyoneFull)
			setDACL(t, vendor, everyoneFull)
			setDACL(t, bin, everyoneFull)
			lookForSharedFoldersIn(t, windowsSharedFolderRoot{vendor, 1})
			config := sandboxedCommandIn(workspace, home)
			config.PermissionProfile.FileSystem.WriteRoots = append(config.PermissionProfile.FileSystem.WriteRoots, WritableRoot{Root: root})
			if mayWrite(t, config, vendor) || mayWrite(t, config, bin) {
				t.Fatal("the sandbox can write to a shared folder")
			}
			data := filepath.Join(tools, "data")
			config.Command = []string{"cmd.exe", "/d", "/c", "ren", data, "old", "&&", "mklink", "/J", data, vendor}
			if code, output := runSandboxed(t, config); code != 0 {
				t.Fatalf("exit code %d: %s", code, output)
			}
			if test.closed {
				testGuard(t, home).protect(tools)
			}
			if mayWrite(t, config, vendor) || mayWrite(t, config, bin) {
				t.Error("a link in a shared folder opened another one")
			}
		})
	}
}

// The same with a workspace in that of another command.
func TestCommandCannotOpenFoldersThroughAnotherWorkspace(t *testing.T) {
	shares, project, home := sharesFolder(t), t.TempDir(), t.TempDir()
	vendor := makeFolder(t, shares, "vendor")
	setDACL(t, vendor, everyoneFull)
	lookForSharedFoldersIn(t, windowsSharedFolderRoot{shares, 1})
	sub := makeFolder(t, project, "sub")
	inner := sandboxedCommandIn(sub, home)
	if !mayWrite(t, inner, sub) || mayWrite(t, inner, vendor) {
		t.Fatal("the sandbox does not work at all")
	}
	if code, output := runSandboxed(t, sandboxedCommandIn(project, home, "cmd.exe", "/d", "/c", "rmdir", sub, "&&", "mklink", "/J", sub, vendor)); code != 0 {
		t.Fatalf("exit code %d: %s", code, output)
	}
	if mayWrite(t, inner, vendor) {
		t.Error("a link in place of a workspace opened another folder")
	}
}

// Everyone can change the permissions of a folder without protection, a sandboxed
// command too. It knows its own identity.
func TestIdentityOfAWorkspaceDoesNotKeepAnotherFolderOpen(t *testing.T) {
	shares, workspace, home := sharesFolder(t), t.TempDir(), t.TempDir()
	shared := makeFolder(t, shares, "shared")
	lookForSharedFoldersIn(t, windowsSharedFolderRoot{shares, 1})
	config := sandboxedCommandIn(workspace, home)
	if !mayWrite(t, config, workspace) {
		t.Fatal("the sandbox does not work at all")
	}
	identity, err := WindowsWorkspaceCapabilitySID(home, workspace)
	if err != nil {
		t.Fatal(err)
	}
	setDACL(t, shared, everyoneFull+"(A;;0x1;;;"+identity+")")
	if result := lookAgain(t, config); !slices.Equal(result.Protected, []string{shared}) {
		t.Errorf("result = %+v, want the folder protected", result)
	}
}

func TestProtectDoesNotFollowALink(t *testing.T) {
	shares := sharesFolder(t)
	found := makeFolder(t, shares, "vendor", "tool", "bin")
	victim := makeFolder(t, shares, "victim", "bin")
	setDACL(t, victim, notForEveryone)
	tool := filepath.Dir(found)
	if err := os.Rename(tool, tool+" old"); err != nil {
		t.Fatal(err)
	}
	makeLink(t, tool, filepath.Dir(victim))
	guard := testGuard(t, t.TempDir())
	guard.protect(found)
	if guard.state(victim).denied {
		t.Error("a folder that was never shared has the entry")
	}
}

// Installers make such folders. They do not inherit anything, so nothing says that the
// files in them are for the accounts that the folder above names.
func TestPrivateFilesInAFolderWithoutAListStayPrivate(t *testing.T) {
	shares := sharesFolder(t)
	setDACL(t, shares, notForEveryone+"(A;OICI;0x1301bf;;;AU)")
	descriptor, err := windows.NewSecurityDescriptor()
	if err != nil {
		t.Fatal(err)
	}
	if err := descriptor.SetDACL(nil, true, false); err != nil {
		t.Fatal(err)
	}
	noList := filepath.Join(shares, "no list")
	name, err := windows.UTF16PtrFromString(noList)
	if err != nil {
		t.Fatal(err)
	}
	attributes := windows.SecurityAttributes{SecurityDescriptor: descriptor}
	attributes.Length = uint32(unsafe.Sizeof(attributes))
	if err := windows.CreateDirectory(name, &attributes); err != nil {
		t.Fatal(err)
	}
	private := filepath.Join(noList, "private.txt")
	if err := os.WriteFile(private, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	lookForSharedFoldersIn(t, windowsSharedFolderRoot{shares, 1})
	if result := lookAgain(t, sandboxedCommandIn(t.TempDir(), t.TempDir())); !slices.Equal(result.Protected, []string{noList}) {
		t.Fatalf("result = %+v, want the folder protected", result)
	}
	after, err := windows.GetNamedSecurityInfo(private, windows.SE_FILE_OBJECT, windows.DACL_SECURITY_INFORMATION)
	if err != nil {
		t.Fatal(err)
	}
	if list := after.String(); strings.Contains(list, ";;;AU)") || strings.Contains(list, ";;;WD)") {
		t.Error("the file is now open to all accounts")
	}
}

// A look must not close the workspace of a command that started after it, or a folder
// in the workspace.
func TestLookLeavesANewWorkspaceAlone(t *testing.T) {
	for _, workspace := range []string{"project", `project\shared`} {
		shares, home := sharesFolder(t), t.TempDir()
		shared := makeFolder(t, shares, "project", "shared")
		setDACL(t, shared, everyoneFull)
		lookForSharedFoldersIn(t, windowsSharedFolderRoot{shares, 2})
		roots := windowsSharedFolderRoots
		windowsSharedFolderRoots = func() []windowsSharedFolderRoot {
			if err := ensureWindowsUnelevatedSetup(sandboxedCommandIn(filepath.Join(shares, workspace), home)); err != nil {
				t.Error(err)
			}
			return roots()
		}
		if result := lookAgain(t, sandboxedCommandIn(t.TempDir(), home)); len(result.Protected) != 0 || !slices.Equal(result.Open, []string{shared}) {
			t.Errorf("%s: result = %+v, want the folder open", workspace, result)
		}
	}
}

// The same when the command starts between the last check and the entry. Taking off an
// entry is then nothing to do for it yet.
func TestFolderThatBecomesAWorkspaceWhileItIsClosedIsOpenedAgain(t *testing.T) {
	shares, home := sharesFolder(t), t.TempDir()
	shared := makeFolder(t, shares, "shared")
	setDACL(t, shared, everyoneFull)
	lookForSharedFoldersIn(t, windowsSharedFolderRoot{shares, 1})
	workspace := sandboxedCommandIn(shared, home)
	beforeEntry(t, func(string) {
		if err := ensureWindowsUnelevatedSetup(workspace); err != nil {
			t.Error(err)
		}
		if err := releaseWindowsSharedFolders(workspace); err != nil {
			t.Error(err)
		}
	})
	result := lookAgain(t, sandboxedCommandIn(t.TempDir(), home))
	if testGuard(t, home).state(shared).denied {
		t.Error("the workspace of a running command was closed")
	}
	if len(result.Protected) != 0 || !slices.Equal(result.Open, []string{shared}) {
		t.Errorf("result = %+v, want the folder open", result)
	}
}

// The entry can be one that this account may set, but not take off again.
func TestWorkspaceThatStaysClosedIsReported(t *testing.T) {
	shares, home := sharesFolder(t), t.TempDir()
	shared, other := makeFolder(t, shares, "shared"), makeFolder(t, shares, "then")
	for _, folder := range []string{shared, other} {
		setDACL(t, folder, "D:(A;OICI;0x1301bf;;;WD)(A;;FA;;;OW)")
	}
	lookForSharedFoldersIn(t, windowsSharedFolderRoot{shares, 1})
	beforeEntry(t, func(folder string) {
		if folder == shared {
			if err := ensureWindowsUnelevatedSetup(sandboxedCommandIn(shared, home)); err != nil {
				t.Error(err)
			}
		}
	})
	protect := protectWindowsSharedFolder
	protectWindowsSharedFolder = func(guard windowsSharedFolderGuard, folder string) {
		protect(guard, folder)
		if folder == shared {
			descriptor, err := windows.GetNamedSecurityInfo(folder, windows.SE_FILE_OBJECT, windows.DACL_SECURITY_INFORMATION)
			if err != nil {
				t.Error(err)
				return
			}
			setDACL(t, folder, strings.ReplaceAll(descriptor.String(), ";FA;;;OW)", ";RC;;;OW)"))
		}
	}
	config := sandboxedCommandIn(t.TempDir(), home)
	if err := refreshWindowsSharedFolders(config, true); err == nil || !strings.Contains(err.Error(), shared) {
		t.Errorf("error = %v, want one that names the workspace", err)
	}
	result, _, err := LoadWindowsSharedFolders(home)
	if err != nil || !slices.Equal(result.Protected, []string{shared, other}) || len(result.Pending) != 0 {
		t.Errorf("result = %+v, %v, want both folders closed", result, err)
	}
}

func beforeEntry(t *testing.T, do func(folder string)) {
	t.Helper()
	protect := protectWindowsSharedFolder
	protectWindowsSharedFolder = func(guard windowsSharedFolderGuard, folder string) {
		do(folder)
		protect(guard, folder)
	}
	t.Cleanup(func() { protectWindowsSharedFolder = protect })
}

// A command can end while it closes a folder with very many files. The next one goes on
// with the others, does not start over with that one, and does not wait before that.
func TestNextCommandClosesTheFoldersThatAreLeft(t *testing.T) {
	shares := sharesFolder(t)
	slow, next, last := makeFolder(t, shares, "a slow"), makeFolder(t, shares, "b"), makeFolder(t, shares, "c")
	for _, folder := range []string{slow, next, last} {
		setDACL(t, folder, everyoneFull)
	}
	lookForSharedFoldersIn(t, windowsSharedFolderRoot{shares, 1})
	config := sandboxedCommandIn(t.TempDir(), t.TempDir())
	begun, end := make(chan struct{}), make(chan struct{})
	var tried []string
	beforeEntry(t, func(folder string) {
		tried = append(tried, folder)
		if folder == slow {
			close(begun)
			<-end
			runtime.Goexit()
		}
	})
	ended := make(chan struct{})
	go func() {
		defer close(ended)
		_ = refreshWindowsSharedFolders(config, false)
	}()
	select {
	case <-begun:
	case <-ended:
		t.Fatal("no folder was closed")
	}
	start := time.Now()
	if err := refreshWindowsSharedFolders(config, false); err != nil {
		t.Error(err)
	}
	if took := time.Since(start); took > windowsSharedFoldersWait/2 {
		t.Errorf("a command waited %v for the one that closes the folders", took)
	}
	close(end)
	<-ended
	for range 2 {
		if err := refreshWindowsSharedFolders(config, false); err != nil {
			t.Fatal(err)
		}
	}
	if !slices.Equal(tried, []string{slow, next, last}) {
		t.Errorf("tried to close %q, want each folder once", tried)
	}
	result, _, err := LoadWindowsSharedFolders(config.SandboxHome)
	if err != nil || !slices.Equal(result.Protected, []string{next, last}) || !slices.Equal(result.Open, []string{slow}) || len(result.Pending) != 0 {
		t.Errorf("result = %+v, %v, want only the first folder open", result, err)
	}
}

// Going on with the folders that are left is not a look. If each command that ends early
// counted as one, new shared folders would not be found for longer than a day.
func TestFoldersThatAreLeftDoNotPutOffTheNextLook(t *testing.T) {
	shares := sharesFolder(t)
	shared := makeFolder(t, shares, "shared")
	setDACL(t, shared, everyoneFull)
	lookForSharedFoldersIn(t, windowsSharedFolderRoot{shares, 1})
	config := sandboxedCommandIn(t.TempDir(), t.TempDir())
	found := time.Now().Add(-23 * time.Hour)
	if err := saveWindowsSharedFolders(config.SandboxHome, WindowsSharedFolders{
		CheckedAt: found, Identity: testGuard(t, config.SandboxHome).deny.String(), Open: []string{shared}, Pending: []string{shared},
	}); err != nil {
		t.Fatal(err)
	}
	saved := func() time.Time {
		result, _, err := LoadWindowsSharedFolders(config.SandboxHome)
		if err != nil {
			t.Error(err)
		}
		return result.CheckedAt
	}
	beforeEntry(t, func(string) {
		if at := saved(); !at.Equal(found) {
			t.Errorf("the last look is now %v ago, want 23 hours", time.Since(at))
		}
	})
	if err := refreshWindowsSharedFolders(config, false); err != nil {
		t.Fatal(err)
	}
	if ago := time.Since(saved()); ago > time.Hour {
		t.Errorf("the last look is %v ago, but there was one at the end", ago)
	}
}

// The second look decides what is saved, and a workspace can start during it.
func TestResultKnowsAFolderThatWasOpenedDuringTheLook(t *testing.T) {
	shares, home := sharesFolder(t), t.TempDir()
	shared := makeFolder(t, shares, "shared")
	setDACL(t, shared, everyoneFull)
	lookForSharedFoldersIn(t, windowsSharedFolderRoot{shares, 1})
	config := sandboxedCommandIn(t.TempDir(), home)
	if result := lookAgain(t, config); !slices.Equal(result.Protected, []string{shared}) {
		t.Fatalf("result = %+v, want the folder closed", result)
	}
	lookForSharedFoldersIn(t)
	windowsSharedFolderRoots = func() []windowsSharedFolderRoot {
		if done, err := testGuard(t, home).release(shares, shared); !done || err != nil {
			t.Errorf("release: %v, %v", done, err)
		}
		return nil
	}
	if result := lookAgain(t, config); len(result.Protected) != 0 || !slices.Equal(result.Open, []string{shared}) {
		t.Errorf("result = %+v, want the folder open", result)
	}
}

// PATH can name a folder in a workspace, and the look then starts there. The names that
// the workspaces are recorded with can lead through a junction, or change with the case.
func TestLookKnowsTheWorkspaceAroundAFolderInPath(t *testing.T) {
	for _, test := range []struct {
		name, folder string
		linked       bool
	}{{"plain", "project", false}, {"junction", "project", true}, {"case", "\u0130stanbul", false}} {
		t.Run(test.name, func(t *testing.T) {
			shares, home := sharesFolder(t), t.TempDir()
			project := makeFolder(t, shares, test.folder)
			setDACL(t, project, "D:(A;OICI;FA;;;AU)")
			bin := makeFolder(t, project, "tools", "bin")
			workspace := project
			if test.linked {
				link := filepath.Join(t.TempDir(), "link")
				makeLink(t, link, shares)
				workspace = filepath.Join(link, test.folder)
			}
			config := sandboxedCommandIn(workspace, home)
			if !mayWrite(t, config, project) {
				t.Fatal("the sandbox does not work at all")
			}
			setDACL(t, bin, everyoneFull)
			lookForSharedFoldersIn(t, windowsSharedFolderRoot{bin, 0}, windowsSharedFolderRoot{shares, 3})
			if result := lookAgain(t, config); len(result.Protected) != 0 || !slices.Equal(result.Open, []string{bin}) {
				t.Errorf("result = %+v, want the folder open", result)
			}
		})
	}
}

// Windows gives no error when it cannot pass an entry on to a folder below, so only
// another look shows that the folder is still open.
func TestSharedFoldersThatCannotBeClosedAreNamed(t *testing.T) {
	guard := testGuard(t, t.TempDir())
	shares := sharesFolder(t)
	shared := makeFolder(t, shares, "shared")
	fixed, inherits := makeFolder(t, shared, "fixed"), makeFolder(t, shared, "inherits")
	setDACL(t, shared, "D:(A;OICI;0x1301bf;;;WD)(A;;FA;;;OW)")
	setDACL(t, fixed, "D:(A;OICI;0x1301bf;;;WD)(A;OICI;RC;;;OW)")
	setDACLWith(t, inherits, "D:(A;OICI;RC;;;OW)", windows.UNPROTECTED_DACL_SECURITY_INFORMATION)
	lookForSharedFoldersIn(t, windowsSharedFolderRoot{shares, 2})
	config := sandboxedCommandIn(t.TempDir(), t.TempDir())
	result := lookAgain(t, config)
	if !slices.Equal(result.Open, []string{fixed, inherits}) || !slices.Equal(result.Protected, []string{shared}) {
		t.Errorf("result = %+v, want the two folders below open", result)
	}
	if !guard.state(fixed).open || !guard.state(inherits).open || guard.state(shared).open {
		t.Error("the result is not what the folders say")
	}
}

// The same with a file. An administrator can close it, so the folder is tried again.
func TestFilesThatDidNotGetTheEntryAreNamed(t *testing.T) {
	shares, workspace, home := sharesFolder(t), t.TempDir(), t.TempDir()
	shared := makeFolder(t, shares, "shared")
	file := filepath.Join(shared, "file.txt")
	setDACL(t, shared, "D:(A;OICI;0x1301bf;;;WD)(A;;FA;;;OW)")
	if err := os.WriteFile(file, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	setDACLWith(t, file, "D:(A;;RC;;;OW)", windows.UNPROTECTED_DACL_SECURITY_INFORMATION)
	lookForSharedFoldersIn(t, windowsSharedFolderRoot{shares, 1}, windowsSharedFolderRoot{shared, 0})
	config := sandboxedCommandIn(workspace, home, "cmd.exe", "/d", "/c", "echo changed>"+file)
	for _, look := range []string{"first", "second"} {
		result := lookAgain(t, config)
		if !slices.Equal(result.Open, []string{shared}) || !slices.Equal(result.Protected, []string{shared}) {
			t.Errorf("%s look: result = %+v, want the folder as closed and as open", look, result)
		}
	}
	if code, output := runSandboxed(t, config); code != 0 {
		t.Errorf("the file is closed, so this test shows nothing: %d, %s", code, output)
	}

	// One that only did not get it, as an administrator sees it.
	if err := os.Remove(file); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(file, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	setInheritedDACL(t, file, "D:AI(A;ID;FA;;;WD)")
	if !testGuard(t, home).state(file).open {
		t.Fatal("the file is not open to begin with")
	}
	if result := lookAgain(t, config); len(result.Open) != 0 || !slices.Equal(result.Protected, []string{shared}) {
		t.Errorf("result = %+v, want the folder closed", result)
	}
	if code, _ := runSandboxed(t, config); code == 0 {
		t.Error("the sandbox can write to the file")
	}
}

// Nobody can say whether the sandbox can write to a file whose permissions this account
// may not read.
func TestFilesWithUnknownPermissionsAreNotCalledClosed(t *testing.T) {
	shares, home := sharesFolder(t), t.TempDir()
	shared := makeFolder(t, shares, "shared")
	file := filepath.Join(shared, "file.txt")
	setDACL(t, shared, "D:(A;OICI;0x1101bf;;;WD)(A;;FA;;;OW)")
	if err := os.WriteFile(file, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	setDACLWith(t, file, "D:(A;;0x100000;;;OW)", windows.UNPROTECTED_DACL_SECURITY_INFORMATION)
	guard := testGuard(t, home)
	if !guard.state(file).unknown {
		t.Skip("this account can read the permissions of every file")
	}
	lookForSharedFoldersIn(t, windowsSharedFolderRoot{shares, 1})
	config := sandboxedCommandIn(t.TempDir(), home)
	if result := lookAgain(t, config); !result.Incomplete || !slices.Equal(result.Protected, []string{shared}) {
		t.Errorf("result = %+v, want the folder closed and the look not complete", result)
	}
	if err := os.Remove(file); err != nil {
		t.Fatal(err)
	}
	if result := lookAgain(t, config); result.Incomplete {
		t.Errorf("result = %+v, want a complete look without the file", result)
	}

	later := time.Now().Add(time.Minute)
	if open, complete := guard.hasOpenFile(filepath.Join(shares, "gone"), later); open || !complete {
		t.Errorf("a folder that is gone: open %v, complete %v", open, complete)
	}
	if _, complete := guard.hasOpenFile(filepath.Join(shares, "gone"), time.Now()); complete {
		t.Error("a folder is looked into after the time is up")
	}
	setDACL(t, shared, "D:(A;;RCWDSD;;;OW)")
	if _, complete := guard.hasOpenFile(shared, later); complete {
		t.Error("a folder that cannot be listed counts as seen")
	}
}

// setInheritedDACL sets a list as it is, without what the folder above adds.
func setInheritedDACL(t *testing.T, path, sddl string) {
	t.Helper()
	descriptor, err := windows.SecurityDescriptorFromString(sddl)
	if err != nil {
		t.Fatal(err)
	}
	name, err := windows.UTF16PtrFromString(path)
	if err != nil {
		t.Fatal(err)
	}
	handle, err := windows.CreateFile(name, windows.WRITE_DAC, windows.FILE_SHARE_READ|windows.FILE_SHARE_WRITE, nil, windows.OPEN_EXISTING, 0, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = windows.CloseHandle(handle) }()
	if err := windows.SetKernelObjectSecurity(handle, windows.DACL_SECURITY_INFORMATION, descriptor); err != nil {
		t.Fatal(err)
	}
}

// A list names each identity only by its address, and the memory there can be used for
// something else before Windows reads it. That needs a pause at the right moment, so
// there is more to do here than there are processors for.
func TestIdentitiesStayInMemoryUntilTheListIsMade(t *testing.T) {
	defer runtime.GOMAXPROCS(runtime.GOMAXPROCS(2))
	stop := make(chan struct{})
	var others sync.WaitGroup
	defer others.Wait()
	defer close(stop)
	for i := range 6 {
		others.Go(func() {
			var kept [64][]byte
			for n := 0; ; n++ {
				select {
				case <-stop:
					return
				default:
				}
				if i == 0 {
					runtime.GC()
				}
				kept[n%len(kept)] = bytes.Repeat([]byte{0xff}, 16<<(n%3))
			}
		})
	}
	var entries []WindowsACLEntry
	want := "D:"
	for i := range 200 {
		sid := fmt.Sprintf("S-1-5-21-1-2-3-%d", 1000+i)
		entries = append(entries, WindowsACLEntry{Action: WindowsACLDenyWrite, Capability: sid})
		want += "(D;OICI;DCLCRPDTCRSDRCWDWO;;;" + sid + ")"
	}
	for deadline := time.Now().Add(time.Second); time.Now().Before(deadline); {
		var pinner runtime.Pinner
		_, access, err := prepareWindowsACLPathGroupEntries(entries, true, nil, &pinner)
		if err != nil {
			t.Fatal(err)
		}
		dacl, err := windows.ACLFromEntries(access, nil)
		pinner.Unpin()
		if err != nil {
			t.Fatalf("list of entries: %v", err)
		}
		if listText(t, dacl) != want {
			t.Fatal("the list names other identities than the entries")
		}
	}
	for deadline := time.Now().Add(time.Second); time.Now().Before(deadline); {
		dacl, err := windowsMissingDACL(true)
		if err != nil {
			t.Fatalf("list for a folder without one: %v", err)
		}
		if got := listText(t, dacl); got != "D:(A;;FA;;;WD)(A;OICIIO;FA;;;CO)(A;OICIIO;FA;;;SY)(A;OICIIO;FA;;;BA)" {
			t.Fatalf("list for a folder without one = %s", got)
		}
	}
}

func listText(t *testing.T, dacl *windows.ACL) string {
	t.Helper()
	descriptor, err := windows.NewSecurityDescriptor()
	if err != nil {
		t.Fatal(err)
	}
	if err := descriptor.SetDACL(dacl, true, false); err != nil {
		t.Fatal(err)
	}
	return descriptor.String()
}

// A folder that only an administrator can open again does not stop the commands in the
// workspace around it.
func TestWorkspaceAroundAClosedFolderStillWorks(t *testing.T) {
	shares := sharesFolder(t)
	project := makeFolder(t, shares, "project")
	setDACL(t, project, "D:(A;OICI;FA;;;AU)")
	closed := makeFolder(t, project, "closed")
	home := t.TempDir()
	deny := testGuard(t, home).deny.String()
	setDACL(t, closed, "D:(D;OICI;0x1301bf;;;"+deny+")(A;OICI;0x1301bf;;;WD)(A;OICI;RC;;;OW)")
	lookForSharedFoldersIn(t, windowsSharedFolderRoot{shares, 2})
	workspace := sandboxedCommandIn(project, home)
	if !mayWrite(t, workspace, project) {
		t.Error("the sandbox cannot write to its own workspace")
	}
	if mayWrite(t, workspace, closed) {
		t.Error("the folder is open, so this test shows nothing")
	}
	if err := releaseWindowsSharedFolders(sandboxedCommandIn(closed, home)); err == nil || !strings.Contains(err.Error(), "zero sandbox setup") {
		t.Errorf("error for the folder itself = %v, want it to name the setup", err)
	}
}

// With an entry that only an administrator can take off, the setup has to do it.
func TestSetupOpensAWorkspaceThatWasClosed(t *testing.T) {
	shares := sharesFolder(t)
	shared := makeFolder(t, shares, "shared")
	setDACL(t, shared, everyoneFull)
	lookForSharedFoldersIn(t, windowsSharedFolderRoot{shares, 1})
	if result := lookAgain(t, sandboxedCommandIn(t.TempDir(), t.TempDir())); !slices.Equal(result.Protected, []string{shared}) {
		t.Fatalf("result = %+v, want the folder closed", result)
	}
	config := sandboxedCommandIn(shared, t.TempDir())
	plan, err := BuildWindowsACLPlan(config)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := applyWindowsACLPlan(plan); err != nil {
		t.Fatal(err)
	}
	var notes bytes.Buffer
	if err := setUpWindowsSharedFolders(config, &notes); err != nil || notes.Len() != 0 {
		t.Fatalf("setup: %v, %s", err, notes.String())
	}
	if state := testGuard(t, config.SandboxHome).state(shared); state.denied || !state.open {
		t.Errorf("state after the setup = %+v, want the folder open for its sandbox", state)
	}
	if result, _, err := LoadWindowsSharedFolders(config.SandboxHome); err != nil || !slices.Equal(result.Open, []string{shared}) {
		t.Errorf("result after the setup = %+v, %v, want the folder as open", result, err)
	}
}

func TestSharedFolderRootsAreOnThisMachine(t *testing.T) {
	guard := testGuard(t, t.TempDir())
	t.Setenv("PATH", `\\192.0.2.1\tools\bin;relative;`+os.Getenv("SystemRoot"))
	roots := realSharedFolderRoots()
	if !slices.Contains(roots, windowsSharedFolderRoot{`\\192.0.2.1\tools\bin`, 0}) {
		t.Fatalf("roots = %v, want those in PATH", roots)
	}
	// The server does not exist, and asking for it would take many seconds.
	start := time.Now()
	look := guard.find(roots[:2], start.Add(time.Minute))
	if took := time.Since(start); !look.complete || took > time.Second {
		t.Errorf("the look took %v, complete %v", took, look.complete)
	}
	if look := guard.find([]windowsSharedFolderRoot{{sharesFolder(t), 0}}, start); look.complete {
		t.Error("a look without time is complete")
	}
}

func TestSharedFoldersAreLookedForOnceADay(t *testing.T) {
	config := sandboxedCommandIn(t.TempDir(), t.TempDir())
	identity := testGuard(t, config.SandboxHome).deny.String()
	looks := 0
	before := windowsSharedFolderRoots
	windowsSharedFolderRoots = func() []windowsSharedFolderRoot { looks++; return nil }
	t.Cleanup(func() { windowsSharedFolderRoots = before })
	for _, step := range []struct {
		name string
		age  time.Duration
		want int
	}{{"never", 0, 1}, {"an hour ago", time.Hour, 0}, {"two days ago", 48 * time.Hour, 1}, {"in the future", -time.Hour, 1}} {
		if step.age != 0 {
			if err := saveWindowsSharedFolders(config.SandboxHome, WindowsSharedFolders{CheckedAt: time.Now().Add(-step.age), Identity: identity}); err != nil {
				t.Fatal(err)
			}
		}
		looks = 0
		<-guardWindowsSharedFolders(config)
		<-guardWindowsSharedFolders(config)
		if looks != step.want {
			t.Errorf("last look %s: looked %d times, want %d", step.name, looks, step.want)
		}
	}
	if err := os.WriteFile(windowsSharedFoldersPath(config.SandboxHome), []byte("{"), 0o600); err != nil {
		t.Fatal(err)
	}
	looks = 0
	<-guardWindowsSharedFolders(config)
	if looks != 1 {
		t.Errorf("with a broken result: looked %d times, want 1", looks)
	}
	// An administrator with another account can run the setup.
	if err := saveWindowsSharedFolders(config.SandboxHome, WindowsSharedFolders{CheckedAt: time.Now(), Identity: "S-1-5-21-1-2-3-4"}); err != nil {
		t.Fatal(err)
	}
	looks = 0
	<-guardWindowsSharedFolders(config)
	if looks != 1 {
		t.Errorf("with the result of another user: looked %d times, want 1", looks)
	}
}

// A folder with very many files takes minutes. The command must not wait for it,
// and the next command must not start over with it.
func TestCommandDoesNotWaitForALargeSharedFolder(t *testing.T) {
	config := sandboxedCommandIn(t.TempDir(), t.TempDir())
	release := make(chan struct{})
	before, wait := windowsSharedFolderRoots, windowsSharedFoldersWait
	windowsSharedFolderRoots = func() []windowsSharedFolderRoot { <-release; return nil }
	windowsSharedFoldersWait = 50 * time.Millisecond
	var looks []<-chan struct{}
	t.Cleanup(func() {
		close(release)
		for _, look := range looks {
			<-look
		}
		windowsSharedFolderRoots, windowsSharedFoldersWait = before, wait
	})
	start := time.Now()
	looks = append(looks, guardWindowsSharedFolders(config), guardWindowsSharedFolders(config))
	if took := time.Since(start); took > 5*time.Second {
		t.Fatalf("waited %v", took)
	}
}

func TestOpenByDACL(t *testing.T) {
	guard, err := newWindowsSharedFolderGuard()
	if err != nil {
		t.Fatal(err)
	}
	deny := guard.deny.String()
	for _, tt := range []struct {
		sddl      string
		open, own bool
	}{
		{"D:(A;OICI;FA;;;WD)", true, true},
		{"D:(A;OICIID;FA;;;WD)", true, false},
		{"D:(A;OICI;0x1200a9;;;WD)", false, false},       // reading
		{"D:(A;;0x100000;;;WD)", false, false},           // waiting
		{"D:(A;;0x4;;;WD)", true, true},                  // new folders
		{"D:(A;;0x40000;;;WD)", true, true},              // changing the permissions
		{"D:(A;OICIIO;GA;;;WD)", true, true},             // only what is in the folder
		{"D:(A;OICIIO;GW;;;WD)", true, true},             //
		{"D:(A;OICI;FA;;;BU)(A;;FA;;;AU)", false, false}, // other groups
		{"D:(D;OICI;FA;;;" + deny + ")(A;OICI;FA;;;WD)", false, false},
		{"D:(D;OICIID;FA;;;" + deny + ")(A;OICIID;FA;;;WD)", false, false},
		{"D:(A;OICI;FA;;;WD)(D;OICIID;FA;;;" + deny + ")", true, true},   // the first entry counts
		{"D:(D;;FA;;;" + deny + ")(A;OICI;FA;;;WD)", true, true},         // files in it are open
		{"D:(D;OICIIO;FA;;;" + deny + ")(A;OICI;FA;;;WD)", true, true},   // the folder is open
		{"D:(D;OICI;0x2;;;" + deny + ")(A;OICI;0x2;;;WD)", false, false}, // all that is granted
		{"D:(D;OICI;0x2;;;" + deny + ")(A;OICI;0x6;;;WD)", true, true},   // not all that is granted
		{"D:(D;OICI;0x116;;;WD)(A;OICI;0x1301bf;;;WD)", true, true},      // deleting is left
		{"D:(D;OICI;FA;;;WD)(A;OICI;FA;;;WD)", false, false},             // denied to everyone
		{"D:(D;OICI;FA;;;S-1-5-21-1-2-3-4)(A;OICI;FA;;;WD)", true, true}, // another identity
	} {
		descriptor, err := windows.SecurityDescriptorFromString(tt.sddl)
		if err != nil {
			t.Fatalf("%s: %v", tt.sddl, err)
		}
		dacl, _, err := descriptor.DACL()
		if err != nil {
			t.Fatal(err)
		}
		if open, own := guard.openByDACL(dacl); open != tt.open || own != tt.own {
			t.Errorf("%s: open %v, own %v, want %v, %v", strings.ReplaceAll(tt.sddl, deny, "<deny>"), open, own, tt.open, tt.own)
		}
	}
}

func restrictedSIDs(t *testing.T, token windows.Token) []string {
	t.Helper()
	var size uint32
	_ = windows.GetTokenInformation(token, windows.TokenRestrictedSids, nil, 0, &size)
	buffer := make([]byte, size)
	if err := windows.GetTokenInformation(token, windows.TokenRestrictedSids, &buffer[0], size, &size); err != nil {
		t.Fatal(err)
	}
	var out []string
	for _, group := range (*windows.Tokengroups)(unsafe.Pointer(&buffer[0])).AllGroups() {
		out = append(out, group.Sid.String())
	}
	return out
}

func TestTokenHasEveryoneOnlyWithTheSharedFolderIdentity(t *testing.T) {
	guard, err := newWindowsSharedFolderGuard()
	if err != nil {
		t.Fatal(err)
	}
	const capability = "S-1-5-21-1-2-3-4"
	for _, writeRestricted := range []bool{true, false} {
		token, err := createWindowsRestrictedTokenForCapabilitySIDs([]string{capability}, writeRestricted)
		if err != nil {
			t.Fatal(err)
		}
		got := restrictedSIDs(t, token)
		_ = token.Close()
		for _, sid := range got {
			if parsed, err := windows.StringToSid(sid); err != nil || !windowsMayBeInCommandToken(parsed) {
				t.Errorf("%s of the token is not known to windowsMayBeInCommandToken", sid)
			}
		}
		// The fourth one is the logon session.
		rest := slices.DeleteFunc(slices.Clone(got), func(sid string) bool { return strings.HasPrefix(sid, "S-1-5-5-") })
		if want := []string{capability, guard.everyone.String(), guard.deny.String()}; len(got) != 4 || !slices.Equal(rest, want) {
			t.Errorf("write restricted %v: %q, want %q and the logon session", writeRestricted, got, want)
		}
	}
}
