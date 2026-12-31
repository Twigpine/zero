//go:build windows

package sandbox

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"golang.org/x/sys/windows"
)

// modifyOnlyFolder returns a new folder like those on a second drive: the user may
// change and delete everything in it, but does not have full control, so a file can
// only be deleted by who may delete the file itself.
func modifyOnlyFolder(t *testing.T) string {
	t.Helper()
	path := sharesFolder(t)
	setDACL(t, path, "D:(A;OICI;0x1301bf;;;"+testUserSID(t)+")(A;OICI;FA;;;SY)")
	return path
}

func testUserSID(t *testing.T) string {
	t.Helper()
	user, err := windows.GetCurrentProcessToken().GetTokenUser()
	if err != nil {
		t.Fatal(err)
	}
	return user.User.Sid.String()
}

func writeFiles(t *testing.T, root string, names ...string) {
	t.Helper()
	for _, name := range names {
		path := filepath.Join(root, name)
		if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte("content"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
}

// projectCommand is a sandboxed command in a project with the protected paths that a
// real one has.
func projectCommand(root, sandboxHome string, script string) WindowsSandboxCommandConfig {
	config := sandboxedCommandIn(root, sandboxHome, "cmd.exe", "/d", "/c", script)
	config.PermissionProfile.FileSystem.WriteRoots = []WritableRoot{{
		Root:                   root,
		ReadOnlySubpaths:       gitMetadataWriteCarveouts(root),
		ProtectedMetadataNames: sandboxFullyProtectedMetadataNames,
		GitDir:                 realGitDir(root),
	}}
	return config
}

// Outside the user's profile nothing in a project could be deleted or renamed, not
// even what the command had made itself.
func TestSandboxedCommandDeletesAndRenamesItsFiles(t *testing.T) {
	root := makeFolder(t, modifyOnlyFolder(t), "project")
	writeFiles(t, root, "old.txt", "dir/file.txt", "tree/a/b.txt")
	script := "del old.txt && ren dir renamed && rd /s /q tree && echo x> new.txt && move /y new.txt renamed\\file.txt"
	if code, output := runSandboxed(t, projectCommand(root, t.TempDir(), script)); code != 0 {
		t.Fatalf("exit code %d: %s", code, output)
	}
	for _, gone := range []string{"old.txt", "dir", "tree", "new.txt"} {
		if _, err := os.Lstat(filepath.Join(root, gone)); !os.IsNotExist(err) {
			t.Errorf("%s is still there: %v", gone, err)
		}
	}
	if content, err := os.ReadFile(filepath.Join(root, "renamed", "file.txt")); err != nil || strings.TrimSpace(string(content)) != "x" {
		t.Errorf("renamed/file.txt = %q, %v", content, err)
	}
}

func TestSandboxedGitCommitsOutsideTheProfile(t *testing.T) {
	if _, err := exec.LookPath("git.exe"); err != nil {
		t.Skip("git is not installed")
	}
	root := makeFolder(t, modifyOnlyFolder(t), "project")
	script := "git init -q && echo x> a.txt && git add a.txt && git -c user.name=a -c user.email=a@example.com commit -q -m first && git log --format=%s"
	config := projectCommand(root, t.TempDir(), script)
	// Where the test runs as administrator, the folders belong to the administrators and
	// git would refuse them.
	gitConfig := filepath.Join(t.TempDir(), "gitconfig")
	if err := os.WriteFile(gitConfig, []byte("[safe]\n\tdirectory = *\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	config.Env["GIT_CONFIG_GLOBAL"], config.Env["GIT_CONFIG_NOSYSTEM"] = gitConfig, "1"
	if code, output := runSandboxed(t, config); code != 0 || !strings.Contains(output, "first") {
		t.Fatalf("exit code %d: %s", code, output)
	}
}

// The right to delete must not let a command move a protected path away, with or
// without the folder it is in, and put its own there.
func TestSandboxedCommandCannotMoveProtectedPaths(t *testing.T) {
	parent := modifyOnlyFolder(t)
	root := makeFolder(t, parent, "project")
	second := makeFolder(t, parent, "second")
	writeFiles(t, root, ".git/config", ".git/hooks/pre-commit", ".git/index", ".zero/config.json", "docs/a/fixed/page.txt", "other/file.txt")
	config := projectCommand(root, t.TempDir(), "")
	config.PermissionProfile.FileSystem.WriteRoots = append(config.PermissionProfile.FileSystem.WriteRoots, WritableRoot{Root: second})
	config.PermissionProfile.FileSystem.DenyWrite = []string{filepath.Join(root, "docs", "a", "fixed")}
	run := func(script string) (int, string) {
		config.Command = []string{"cmd.exe", "/d", "/c", script}
		return runSandboxed(t, config)
	}
	// The same commands work on what is not protected.
	if code, output := run("ren other renamed && cd renamed && del file.txt && cd .. && rd renamed"); code != 0 {
		t.Fatalf("exit code %d: %s", code, output)
	}
	for _, script := range []string{
		"ren .git moved", "ren .git\\hooks moved", "ren .git\\config moved", "del /q .git\\config", "del /q .git\\hooks\\pre-commit",
		"ren .zero moved", "ren .zero\\config.json moved", "del /q .zero\\config.json",
		"ren docs moved", "ren docs\\a moved", "ren docs\\a\\fixed moved", "ren docs\\a\\fixed\\page.txt moved",
		"cd ..\\second && move ..\\project .",
	} {
		run(script)
		for _, path := range []string{".git/config", ".git/hooks/pre-commit", ".zero/config.json", "docs/a/fixed/page.txt"} {
			if _, err := os.Stat(filepath.Join(root, path)); err != nil {
				t.Fatalf("after %q: %v", script, err)
			}
		}
	}
	// What git itself changes stays changeable.
	if code, output := run("echo x> .git\\index.lock && move /y .git\\index.lock .git\\index && del .git\\index"); code != 0 {
		t.Errorf("exit code %d: %s", code, output)
	}
}

// Full control over a folder is about what is in it. Whether the folder itself can be
// renamed depends on the one above.
func TestSandboxedCommandCannotMoveAFolderWithFullControl(t *testing.T) {
	root := makeFolder(t, modifyOnlyFolder(t), "project")
	writeFiles(t, root, ".git/config")
	setDACLWith(t, filepath.Join(root, ".git"), "D:(A;OICI;FA;;;"+testUserSID(t)+")", windows.UNPROTECTED_DACL_SECURITY_INFORMATION)
	home := t.TempDir()
	if code, output := runSandboxed(t, projectCommand(root, home, "echo x> new.txt && del new.txt")); code != 0 {
		t.Fatalf("exit code %d: %s", code, output)
	}
	runSandboxed(t, projectCommand(root, home, "ren .git moved"))
	if _, err := os.Stat(filepath.Join(root, ".git")); err != nil {
		t.Fatal(err)
	}
}

// A workspace can be inside another write root, but behind a link in it.
func TestSandboxedCommandRunsBehindALink(t *testing.T) {
	outer := modifyOnlyFolder(t)
	target := makeFolder(t, modifyOnlyFolder(t), "target")
	writeFiles(t, target, "apps/one/.git/config", "apps/one/old.txt")
	makeLink(t, filepath.Join(outer, "link"), target)
	root := filepath.Join(outer, "link", "apps", "one")
	config := projectCommand(root, t.TempDir(), "del old.txt")
	config.PermissionProfile.FileSystem.WriteRoots = append(config.PermissionProfile.FileSystem.WriteRoots, WritableRoot{Root: outer})
	run := func(cwd, script string) (int, string) {
		config.CommandCWD, config.Command = cwd, []string{"cmd.exe", "/d", "/c", script}
		return runSandboxed(t, config)
	}
	if code, output := run(root, "del old.txt && if exist old.txt exit 1"); code != 0 {
		t.Fatalf("exit code %d: %s", code, output)
	}
	run(outer, "ren link moved & ren link\\apps moved & ren link\\apps\\one moved & ren link\\apps\\one\\.git moved & del link\\apps\\one\\.git\\config")
	if _, err := os.Stat(filepath.Join(root, ".git", "config")); err != nil {
		t.Fatal(err)
	}
}

// A project that an earlier version set up gets the right with the next command.
func TestEnsureWindowsUnelevatedSetupAddsTheRightToDelete(t *testing.T) {
	root := makeFolder(t, modifyOnlyFolder(t), "project")
	config := projectCommand(root, t.TempDir(), "del old.txt")
	_, plan, err := buildWindowsUnelevatedAppliedPlan(config)
	if err != nil {
		t.Fatal(err)
	}
	before := WindowsACLPlan{Entries: windowsACLEntriesWithoutDelete(plan.Entries)}
	hash, err := WindowsACLPlanHash(before)
	if err != nil {
		t.Fatal(err)
	}
	writeFiles(t, root, "old.txt")
	list := testWindowsDescriptor(t, root).String()
	setDACL(t, root, strings.Replace(list, "D:PAI", "D:", 1)+"(A;OICI;0x1201bf;;;"+plan.Entries[0].Capability+")")
	if err := recordWindowsUnelevatedAppliedPlan(config.SandboxHome, WindowsUnelevatedAppliedPlan{ACLPlanHash: hash, ACLPlanEntries: len(before.Entries)}); err != nil {
		t.Fatal(err)
	}
	if code, output := runSandboxed(t, config); code != 0 {
		t.Fatalf("exit code %d: %s", code, output)
	}
	if _, err := os.Lstat(filepath.Join(root, "old.txt")); !os.IsNotExist(err) {
		t.Fatalf("old.txt is still there: %v", err)
	}
}

// Where the user has full control deleting works as it is. The right for it would only make
// the first command after an update rewrite every file in the temp directory. A folder
// that has no entry yet is written anyway and gets the complete one. The entries that keep
// a folder in place are for the folder alone, and only its own list is written for them.
func TestApplyLeavesWhatIsInAFolderWithFullControlAlone(t *testing.T) {
	parent := sharesFolder(t)
	setDACL(t, parent, "D:(A;OICI;FA;;;"+testUserSID(t)+")(A;OICI;FA;;;SY)")
	root := makeFolder(t, parent, "project")
	plan, err := BuildWindowsACLPlan(projectCommand(root, t.TempDir(), ""))
	if err != nil {
		t.Fatal(err)
	}
	writeFiles(t, root, ".git/index")
	setDACLWith(t, root, "D:(A;OICI;0x1201bf;;;"+plan.Entries[0].Capability+")", windows.UNPROTECTED_DACL_SECURITY_INFORMATION)
	paths := []string{root, filepath.Join(root, ".git")}
	// Any write that is passed on would give this file its inherited list again.
	index := filepath.Join(root, ".git", "index")
	setOnlyThisWindowsDescriptor(t, index, mustDescriptor(t, "D:AI(A;;FA;;;OW)"))
	indexBefore := testWindowsDescriptor(t, index).String()
	fresh := makeFolder(t, parent, "fresh")
	if err := applyMissingWindowsACLs(WindowsACLPlan{Entries: []WindowsACLEntry{{Action: WindowsACLAllowWrite, Path: fresh, Capability: testWindowsTempSID}}}); err != nil {
		t.Fatal(err)
	}
	if list := testWindowsDescriptor(t, fresh).String(); !strings.Contains(list, "(A;OICI;0x1301bf;;;"+testWindowsTempSID+")") {
		t.Errorf("a new folder has the list %s", list)
	}
	var before []string
	for _, path := range paths {
		before = append(before, testWindowsDescriptor(t, path).String())
	}
	if err := applyMissingWindowsACLs(plan); err != nil {
		t.Fatal(err)
	}
	keep := "(D;;SDWDWO;;;" + plan.Entries[0].Capability + ")"
	for i, path := range paths {
		if after := testWindowsDescriptor(t, path).String(); !strings.Contains(after, keep) || strings.Replace(after, keep, "", 1) != before[i] {
			t.Errorf("%s changed from %s to %s", path, before[i], after)
		}
	}
	if after := testWindowsDescriptor(t, index).String(); after != indexBefore {
		t.Errorf("a file in .git changed from %s to %s", indexBefore, after)
	}
}

// Between a write root and a workspace inside it there can be a link. The entry goes on
// the link, and what it points to stays as it is.
func TestApplyKeepsALinkInPlace(t *testing.T) {
	root := modifyOnlyFolder(t)
	target := makeFolder(t, root, "target")
	writeFiles(t, target, "file.txt")
	link := filepath.Join(root, "link")
	makeLink(t, link, target)
	list := func() string {
		handle, _, err := openWindowsACLObject(link, windows.READ_CONTROL, true)
		if err != nil {
			t.Fatal(err)
		}
		defer windows.CloseHandle(handle)
		descriptor, err := windows.GetSecurityInfo(handle, windows.SE_FILE_OBJECT, windows.DACL_SECURITY_INFORMATION)
		if err != nil {
			t.Fatal(err)
		}
		return descriptor.String()
	}
	inside := func() string {
		return testWindowsDescriptor(t, target).String() + testWindowsDescriptor(t, filepath.Join(target, "file.txt")).String()
	}
	// An apply that wrote through the link would give this file its inherited list again.
	setOnlyThisWindowsDescriptor(t, filepath.Join(target, "file.txt"), mustDescriptor(t, "D:AI(A;;FA;;;OW)"))
	listBefore, insideBefore := list(), inside()
	undo, err := applyWindowsACLPlan(WindowsACLPlan{Entries: []WindowsACLEntry{
		{Action: WindowsACLDenyDelete, Path: link, Capability: testWindowsTempSID, NoInherit: true, Anchor: root},
	}})
	if err != nil {
		t.Fatal(err)
	}
	if after := list(); !strings.Contains(after, "(D;;SDWDWO;;;"+testWindowsTempSID+")") {
		t.Errorf("the link has the list %s", after)
	}
	if after := inside(); after != insideBefore {
		t.Errorf("the target changed from %s to %s", insideBefore, after)
	}
	if err := undo(); err != nil {
		t.Fatal(err)
	}
	if after := list(); after != listBefore {
		t.Errorf("the link has the list %s, had %s", after, listBefore)
	}
	if after := inside(); after != insideBefore {
		t.Errorf("undo changed the target from %s to %s", insideBefore, after)
	}
}

// asWindowsPrints returns an entry the way it appears in a list that Windows prints. Some
// accounts have a short name there, for example the one that runs the tests in CI.
func asWindowsPrints(t *testing.T, entry string) string {
	t.Helper()
	return strings.TrimPrefix(mustDescriptor(t, "D:"+entry).String(), "D:")
}

func mustDescriptor(t *testing.T, sddl string) *windows.SECURITY_DESCRIPTOR {
	t.Helper()
	descriptor, err := windows.SecurityDescriptorFromString(sddl)
	if err != nil {
		t.Fatal(err)
	}
	return descriptor
}
