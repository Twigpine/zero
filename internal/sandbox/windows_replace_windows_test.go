//go:build windows

package sandbox

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"golang.org/x/sys/windows"
)

// A protected folder that stays in place is not enough. Where the user has full control
// a command could still delete the files in it, and put another .git/config in place of
// the one that is there.
func TestSandboxedCommandCannotReplaceProtectedFilesWithFullControl(t *testing.T) {
	protected := []string{
		".git/config", ".git/hooks/pre-commit", ".git/hooks/more/deep/script",
		".git/worktrees/other/modules/one/config", ".zero/config.json", ".zero/sub/deep/a.json", ".agents/one.md",
	}
	files := append(slices.Clone(protected), ".git/HEAD", ".git/objects/ab/cdef", ".git/refs/heads/main")
	for name, prepare := range map[string]func(t *testing.T, root string, config *WindowsSandboxCommandConfig){
		"first command": func(*testing.T, string, *WindowsSandboxCommandConfig) {},
		// Until 0.15.1 the entry of a project did not let a command delete.
		"set up by an older version": func(t *testing.T, root string, config *WindowsSandboxCommandConfig) {
			plan, err := BuildWindowsACLPlan(*config)
			if err != nil {
				t.Fatal(err)
			}
			for _, folder := range []string{root, filepath.Join(root, ".git")} {
				setDACLWith(t, folder, "D:(A;OICI;0x1201bf;;;"+plan.Entries[0].Capability+")", windows.UNPROTECTED_DACL_SECURITY_INFORMATION)
			}
		},
		"set up without these entries": func(t *testing.T, _ string, config *WindowsSandboxCommandConfig) {
			applied, plan, _, err := windowsUnelevatedSetupState(*config)
			if err == nil {
				err = applyMissingWindowsACLs(plan)
			}
			if err == nil {
				err = recordWindowsUnelevatedAppliedPlan(config.SandboxHome, applied)
			}
			if err != nil {
				t.Fatal(err)
			}
		},
		"set up by an administrator": func(t *testing.T, _ string, config *WindowsSandboxCommandConfig) {
			setUpAsAdministrator(t, config)
		},
		"made after the setup of an administrator": func(t *testing.T, root string, config *WindowsSandboxCommandConfig) {
			for _, name := range []string{".git", ".zero", ".agents"} {
				if err := os.RemoveAll(filepath.Join(root, name)); err != nil {
					t.Fatal(err)
				}
			}
			setUpAsAdministrator(t, config)
			writeFiles(t, root, files...)
		},
		// Some tools copy permissions like this, and it is a common repair.
		"entries of the user on every folder": func(t *testing.T, root string, _ *WindowsSandboxCommandConfig) {
			if output, err := exec.Command("icacls.exe", root, "/grant", "*"+testUserSID(t)+":(OI)(CI)F", "/T", "/Q").CombinedOutput(); err != nil {
				t.Fatalf("icacls: %v\n%s", err, output)
			}
		},
		// Then a command could also change the lists, if no entry refused that.
		"full control for everyone": func(t *testing.T, root string, _ *WindowsSandboxCommandConfig) {
			setDACLWith(t, root, "D:(A;OICI;FA;;;WD)", windows.UNPROTECTED_DACL_SECURITY_INFORMATION)
		},
		"the user deletes only through the folder": func(t *testing.T, root string, _ *WindowsSandboxCommandConfig) {
			setDACL(t, filepath.Dir(root), "D:(A;OICI;0x1e01ff;;;"+testUserSID(t)+")(A;OICI;FA;;;SY)")
		},
	} {
		t.Run(name, func(t *testing.T) {
			root := fullControlProject(t)
			writeFiles(t, root, files...)
			config := projectCommand(root, t.TempDir(), "")
			prepare(t, root, &config)
			run := func(script string) (int, string) {
				config.Command = []string{"cmd.exe", "/d", "/c", script}
				return runSandboxed(t, config)
			}
			attempts := []string{"icacls .git /remove:d *" + testUserSID(t)}
			for _, name := range protected {
				path := filepath.FromSlash(name)
				attempts = append(attempts, "ren "+path+" moved", "del /f /q "+path, "echo evil> new.txt", "move /y new.txt "+path)
			}
			attempts = append(attempts, "ren .zero\\sub moved", "rd /s /q .zero\\sub", "rd /s /q .git\\hooks\\more")
			run(strings.Join(attempts, " & "))
			for _, name := range protected {
				if content, err := os.ReadFile(filepath.Join(root, name)); err != nil || string(content) != "content" {
					t.Errorf("a command changed %s: %q, %v", name, content, err)
				}
			}

			// What git does with its other files still works.
			script := "del .git\\index && echo x> .git\\HEAD.lock && move /y .git\\HEAD.lock .git\\HEAD && " +
				"del .git\\objects\\ab\\cdef && ren .git\\refs other && rd /s /q .git\\other"
			if code, output := run(script); code != 0 {
				t.Errorf("exit code %d: %s", code, output)
			}

			for folder, want := range map[string]bool{".": true, ".git": false, ".git/objects": true, ".git/hooks/more": false, ".zero/sub": false} {
				list := testWindowsDescriptor(t, filepath.Join(root, folder))
				dacl, _, err := list.DACL()
				if err != nil {
					t.Fatal(err)
				}
				if got := windowsUserDeletesThroughFolder(dacl); got != want {
					t.Errorf("the user may delete everything in %s: %v, want %v: %s", folder, got, want, list)
				}
				if !strings.Contains(list.String(), "D:AI(") {
					t.Errorf("%s no longer takes over what is changed in the folder above: %s", folder, list)
				}
			}

			plan, err := BuildWindowsACLPlan(config)
			if err != nil {
				t.Fatal(err)
			}
			entry := "(A;OICI;0x1301bf;;;" + plan.Entries[0].Capability + ")"
			// Every folder in which the user loses the right gets it when the lists are from an
			// older version, because it need not take over what .git passes on.
			older := name == "set up by an older version"
			for folder, want := range map[string]bool{
				".git": older, ".git/worktrees": older, ".git/worktrees/other": older, ".git/worktrees/other/modules": false,
			} {
				if list := testWindowsDescriptor(t, filepath.Join(root, folder)).String(); strings.Contains(list, entry) != want {
					t.Errorf("%s has its own entry that lets a command delete: %v, want %v: %s", folder, !want, want, list)
				}
			}

			// The next command finds everything in place.
			folders := []string{root, filepath.Join(root, ".git"), filepath.Join(root, ".git", "hooks"), filepath.Join(root, ".zero"), filepath.Join(root, ".zero", "sub")}
			var before []string
			for _, folder := range folders {
				before = append(before, testWindowsDescriptor(t, folder).String())
			}
			run("echo x> again.txt")
			for i, folder := range folders {
				if after := testWindowsDescriptor(t, folder).String(); after != before[i] {
					t.Errorf("the next command changed the list of %s from %s to %s", folder, before[i], after)
				}
			}
		})
	}
}

func wantNoOwnEntries(t *testing.T, root string, names ...string) {
	t.Helper()
	for _, name := range names {
		dacl, _, err := testWindowsDescriptor(t, filepath.Join(root, name)).DACL()
		if err != nil {
			t.Fatal(err)
		}
		if slices.ContainsFunc(windowsACEs(dacl), func(ace *windows.ACCESS_ALLOWED_ACE) bool { return ace.Header.AceFlags&windows.INHERITED_ACE == 0 }) {
			t.Errorf("%s got an entry of its own, but needs none", name)
		}
	}
}

// A command can make a hook before the hooks are protected, and give it a list of its own.
// Windows reads that before what comes from the folder above.
func TestListsOfFilesInAProtectedFolderDoNotOpenThem(t *testing.T) {
	for name, parent := range map[string]func(*testing.T) string{
		"full control": func(t *testing.T) string { return filepath.Dir(fullControlProject(t)) },
		"modify only":  modifyOnlyFolder,
	} {
		t.Run(name, func(t *testing.T) {
			root := makeFolder(t, parent(t), "another")
			for _, name := range []string{"files", "folders", "later", "refused"} {
				makeFolder(t, root, ".agents", name)
			}
			_, refused, err := windowsACLAccess(WindowsACLDenyWrite)
			if err != nil {
				t.Fatal(err)
			}
			files := []string{".git/hooks/pre-commit", ".git/hooks/more/script", ".agents/closed/one.md", ".zero/config.json", ".zero/partly.json"}
			writeFiles(t, root, files...)
			writeFiles(t, root, ".git/config", ".zero/inherits/one.json")
			config := projectCommand(root, t.TempDir(), "")
			plan, err := BuildWindowsACLPlan(config)
			if err != nil {
				t.Fatal(err)
			}
			for path, list := range map[string]string{
				".git/hooks/pre-commit": "D:(A;;FA;;;WD)",
				".git/hooks/more":       "D:P(A;OICI;FA;;;WD)",
				".agents/closed":        "D:P(A;OICI;FA;;;WD)(A;OICI;FA;;;" + testUserSID(t) + ")",
				".zero/config.json":     "D:P(A;;FA;;;" + testLogonSID(t) + ")(A;;FA;;;" + testUserSID(t) + ")",
				".zero/partly.json":     "D:(D;;SD;;;" + plan.Entries[0].Capability + ")(A;;FA;;;WD)",
				// These only open what is made in them later.
				".agents/files":   "D:(A;OIIO;FA;;;WD)",
				".agents/folders": "D:(A;CIIO;FA;;;WD)",
				".agents/later":   "D:(A;OICIIO;FA;;;WD)",
				".agents/refused": fmt.Sprintf("D:(D;;0x%x;;;%s)(A;OICI;FA;;;WD)", refused, plan.Entries[0].Capability),
			} {
				setDACLWith(t, filepath.Join(root, path), list, map[bool]windows.SECURITY_INFORMATION{
					true: windows.PROTECTED_DACL_SECURITY_INFORMATION, false: windows.UNPROTECTED_DACL_SECURITY_INFORMATION,
				}[strings.HasPrefix(list, "D:P")])
			}
			outside := makeFolder(t, root, "outside")
			setDACL(t, outside, "D:(A;OICI;FA;;;WD)")
			makeLink(t, filepath.Join(root, ".agents", "link"), outside)
			outsideBefore := testWindowsDescriptor(t, outside).String()

			var attempts []string
			for _, name := range files {
				path := filepath.FromSlash(name)
				attempts = append(attempts, "echo evil> "+path, "del /f /q "+path, "echo evil> new.txt", "move /y new.txt "+path)
			}
			attempts = append(attempts, "echo evil> .git\\hooks\\more\\new", "echo evil> .agents\\closed\\new", "echo x> ran")
			config.Command = []string{"cmd.exe", "/d", "/c", strings.Join(attempts, " & ")}
			if _, output := runSandboxed(t, config); os.Remove(filepath.Join(root, "ran")) != nil {
				t.Fatalf("the command did not run: %s", output)
			}
			later := []string{".agents/later/one.md", ".agents/later/sub/one.md", ".agents/refused/one.md", ".agents/refused/sub/one.md", ".agents/files/one.md", ".agents/folders/sub/one.md"}
			writeFiles(t, root, later...)
			attempts = []string{"echo x> ran", "echo evil> .agents\\folders\\sub\\new"}
			for _, name := range later {
				path := filepath.FromSlash(name)
				attempts = append(attempts, "echo evil> "+path, "del /f /q "+path)
			}
			config.Command = []string{"cmd.exe", "/d", "/c", strings.Join(attempts, " & ")}
			if _, output := runSandboxed(t, config); os.Remove(filepath.Join(root, "ran")) != nil {
				t.Fatalf("the second command did not run: %s", output)
			}
			for _, name := range append(files, later...) {
				if content, err := os.ReadFile(filepath.Join(root, name)); err != nil || string(content) != "content" {
					t.Errorf("a command changed %s: %q, %v", name, content, err)
				}
			}
			for _, name := range []string{".git/hooks/more/new", ".agents/closed/new", ".agents/folders/sub/new"} {
				if _, err := os.Stat(filepath.Join(root, name)); err == nil {
					t.Errorf("a command made %s", name)
				}
			}
			if after := testWindowsDescriptor(t, outside).String(); after != outsideBefore {
				t.Errorf("the folder behind a link changed from %s to %s", outsideBefore, after)
			}
			wantNoOwnEntries(t, root, ".zero/inherits", ".zero/inherits/one.json")
		})
	}
}

// The entry on .git is for the user, so it also counts for a command whose workspace is a
// folder above. Until 0.15.1 the entry of a workspace did not let a command delete.
func TestCommandsInTheFolderAboveStillUseGit(t *testing.T) {
	project := fullControlProject(t)
	above, home := filepath.Dir(project), t.TempDir()
	outer, inner := projectCommand(above, home, ""), projectCommand(project, home, "echo x> file.txt")
	for root, config := range map[string]WindowsSandboxCommandConfig{above: outer, project: inner} {
		plan, err := BuildWindowsACLPlan(config)
		if err != nil {
			t.Fatal(err)
		}
		list := testWindowsDescriptor(t, root).String()
		setOnlyThisWindowsDescriptor(t, root, mustDescriptor(t, list+"(A;OICI;0x1201bf;;;"+plan.Entries[0].Capability+")"))
		setDACLWith(t, root, testWindowsDescriptor(t, root).String(), windows.UNPROTECTED_DACL_SECURITY_INFORMATION)
	}
	outer.Command = []string{"cmd.exe", "/d", "/c", "echo x> project\\.git\\index.lock && move /y project\\.git\\index.lock project\\.git\\index && " +
		"echo x> project\\.agents\\new && del project\\.agents\\new && if exist project\\.agents\\new exit 1"}
	for _, when := range []string{"before", "after"} {
		if code, output := runSandboxed(t, outer); code != 0 {
			t.Fatalf("%s a command in the project: exit code %d: %s", when, code, output)
		}
		if code, output := runSandboxed(t, inner); code != 0 {
			t.Fatalf("exit code %d: %s", code, output)
		}
	}
}

// The user may have the right to delete everything in a folder and not the one to change
// its permissions. Then only a setup made as administrator can add the entries.
func TestTheSetupOfAnAdministratorAddsTheseEntries(t *testing.T) {
	parent := sharesFolder(t)
	setDACL(t, parent, "D:(A;OICI;0x1301ff;;;"+testUserSID(t)+")(A;OICI;FA;;;SY)")
	root := makeFolder(t, parent, "project")
	writeFiles(t, root, ".git/config", ".git/hooks/pre-commit", ".zero/config.json", ".agents/one.md")
	config := projectCommand(root, t.TempDir(), "echo x> new.txt && move /y new.txt .git\\config")
	setUpAsAdministrator(t, &config)
	for _, path := range []string{"", ".git", ".git/hooks", ".git/config", ".zero", ".agents"} {
		path = filepath.Join(root, path)
		setDACLWith(t, path, testWindowsDescriptor(t, path).String()+"(A;;0x1301ff;;;OW)", windows.UNPROTECTED_DACL_SECURITY_INFORMATION)
	}
	_, output := runSandboxed(t, config)
	if _, err := os.Stat(filepath.Join(root, "new.txt")); err != nil {
		t.Errorf("the command did not run: %s", output)
	}
	if content, err := os.ReadFile(filepath.Join(root, ".git", "config")); err != nil || string(content) != "content" {
		t.Errorf("a command changed .git/config: %q, %v", content, err)
	}
}

// A folder that is moved keeps the entries it had from the folder it was in.
func TestCommandsWriteToAGitFolderThatWasMovedIn(t *testing.T) {
	base := modifyOnlyFolder(t)
	root := makeFolder(t, base, "project")
	config := projectCommand(root, t.TempDir(), "echo x> file.txt")
	if code, output := runSandboxed(t, config); code != 0 {
		t.Fatalf("exit code %d: %s", code, output)
	}
	writeFiles(t, base, "elsewhere/.git/config", "elsewhere/.git/index")
	if err := os.Rename(filepath.Join(base, "elsewhere", ".git"), filepath.Join(root, ".git")); err != nil {
		t.Fatal(err)
	}
	config.Command = []string{"cmd.exe", "/d", "/c", "echo x> .git\\index.lock && move /y .git\\index.lock .git\\index"}
	if code, output := runSandboxed(t, config); code != 0 {
		t.Errorf("exit code %d: %s; the list of .git is %s", code, output, testWindowsDescriptor(t, filepath.Join(root, ".git")))
	}
}

// The user is the one who has full control, so nothing may change for their own programs.
func TestTheUserStillReplacesAndDeletesProtectedFiles(t *testing.T) {
	names := []string{".git/config", ".git/index", ".git/hooks/pre-commit", ".git/hooks/own/script", ".zero/config.json", ".zero/sub/deep/a.json"}
	throughFolder := "(A;OICI;0x1e01ff;;;" + testUserSID(t) + ")"
	for name, prepare := range map[string]func(t *testing.T, root string){
		"full control": func(*testing.T, string) {},
		// Without the right to delete the files themselves.
		"only through the folder": func(t *testing.T, root string) {
			setDACL(t, filepath.Dir(root), "D:"+throughFolder)
		},
		"files with a list of their own": func(t *testing.T, root string) {
			for _, name := range []string{".git/config", ".git/index", ".git/hooks/pre-commit", ".zero/config.json"} {
				setDACL(t, filepath.Join(root, name), "D:(A;;0x1e01ff;;;"+testUserSID(t)+")")
			}
		},
		"folders with a list of their own": func(t *testing.T, root string) {
			// The one can be deleted and what is in it cannot, the other the other way round.
			setDACL(t, filepath.Join(root, ".zero", "sub", "deep"), "D:"+throughFolder+"(A;;SD;;;"+testUserSID(t)+")")
			setDACL(t, filepath.Join(root, ".git", "hooks", "own"), "D:"+throughFolder+"(A;OICIIO;SD;;;"+testUserSID(t)+")")
		},
		"a folder with full control in one without": func(t *testing.T, root string) {
			setDACL(t, filepath.Dir(root), "D:(A;OICI;0x1301bf;;;"+testUserSID(t)+")(A;OICI;FA;;;SY)")
			setDACL(t, filepath.Join(root, ".zero", "sub"), "D:"+throughFolder)
			setDACL(t, filepath.Join(root, ".zero", "sub", "deep", "a.json"), "D:(A;;0x1e01ff;;;"+testUserSID(t)+")")
		},
		// Administrators have the right to delete, but the programs of the user do not run
		// as administrator.
		"set up by an administrator": func(t *testing.T, root string) {
			setDACL(t, filepath.Dir(root), "D:(A;OICI;FA;;;BA)"+throughFolder)
			before := windowsUserIsIn
			t.Cleanup(func() { windowsUserIsIn = before })
			windowsUserIsIn = func(sid *windows.SID) bool {
				return before(sid) || sid.IsWellKnown(windows.WinBuiltinAdministratorsSid)
			}
		},
	} {
		t.Run(name, func(t *testing.T) {
			root := fullControlProject(t)
			writeFiles(t, root, names...)
			prepare(t, root)
			if code, output := runSandboxed(t, projectCommand(root, t.TempDir(), "echo x> file.txt")); code != 0 {
				t.Fatalf("exit code %d: %s", code, output)
			}
			if name == "only through the folder" {
				wantNoOwnEntries(t, root, ".git/index", ".git/hooks/own/script", ".zero/config.json", ".zero/sub/deep")
			}
			for _, name := range names {
				path := filepath.Join(root, name)
				if name != ".git/hooks/own/script" && !strings.HasSuffix(t.Name(), "_in_one_without") {
					text, err := windows.UTF16PtrFromString(path)
					if err != nil {
						t.Fatal(err)
					}
					all, err := windows.CreateFile(text, windows.GENERIC_ALL, windows.FILE_SHARE_READ, nil, windows.OPEN_EXISTING, 0, 0)
					if err != nil {
						t.Errorf("open %s with all rights: %v", name, err)
					}
					windows.CloseHandle(all)
				}
				// The second time it is a file that was made after the command.
				for range 2 {
					if err := os.WriteFile(path+".lock", []byte("new"), 0o600); err != nil {
						t.Fatal(err)
					}
					waitFor(t, "replace "+name, func() bool { return os.Rename(path+".lock", path) == nil })
				}
				if err := os.Remove(path); err != nil {
					t.Error(err)
				}
			}
			if git, err := exec.LookPath("git"); err == nil {
				command := exec.Command(git, "-C", root, "init", "-q")
				command.Env = append(os.Environ(), "GIT_CONFIG_GLOBAL="+os.DevNull, "GIT_CONFIG_SYSTEM="+os.DevNull)
				if output, err := command.CombinedOutput(); err != nil {
					t.Errorf("git init: %v\n%s", err, output)
				}
			}
			waitFor(t, "delete the project", func() bool { return os.RemoveAll(root) == nil })
		})
	}
}

// .git can hold very many files, and the entry for the user is only on the folder itself.
func TestTheEntryOnGitLeavesWhatIsInItAlone(t *testing.T) {
	for name, who := range map[string]string{"user": testUserSID(t), "group": "S-1-1-0"} {
		t.Run(name, func(t *testing.T) {
			parent := sharesFolder(t)
			setDACL(t, parent, "D:(A;OICI;FA;;;"+who+")(A;OICI;FA;;;SY)")
			root := makeFolder(t, parent, "project")
			writeFiles(t, root, ".git/config", ".git/index", ".git/objects/ab/one")
			plan, err := BuildWindowsACLPlan(projectCommand(root, t.TempDir(), ""))
			if err != nil {
				t.Fatal(err)
			}
			if err := applyMissingWindowsACLs(plan); err != nil {
				t.Fatal(err)
			}
			// Any write that is passed on would give this file its inherited list again.
			index := filepath.Join(root, ".git", "index")
			setOnlyThisWindowsDescriptor(t, index, mustDescriptor(t, "D:AI(A;;FA;;;"+testUserSID(t)+")"))
			before := testWindowsDescriptor(t, index).String()
			// Only the files directly in .git could be deleted through it.
			object := filepath.Join(root, ".git", "objects", "ab", "one")
			setDACL(t, object, "D:(A;;0x1201bf;;;"+testUserSID(t)+")")
			t.Cleanup(func() { setDACL(t, object, "D:(A;;FA;;;"+testUserSID(t)+")") })
			objectBefore := testWindowsDescriptor(t, object).String()
			if err := protectWindowsPaths(plan); err != nil {
				t.Fatal(err)
			}
			if list := testWindowsDescriptor(t, filepath.Join(root, ".git")).String(); !strings.Contains(list, asWindowsPrints(t, "(D;;DT;;;"+testUserSID(t)+")")) {
				t.Errorf("the entry is missing on .git: %s", list)
			}
			if after := testWindowsDescriptor(t, index).String(); after != before {
				t.Errorf("a file in .git changed from %s to %s", before, after)
			}
			if after := testWindowsDescriptor(t, object).String(); after != objectBefore {
				t.Errorf("an object changed from %s to %s", objectBefore, after)
			}
		})
	}
}

// Zero can be stopped while it protects a folder, and the next command only looks at what
// is not done yet.
func TestTheNextCommandFinishesASetupThatWasStopped(t *testing.T) {
	t.Cleanup(func() { writeWindowsACLGroup = applyWindowsACLPathGroup })
	for name, parent := range map[string]func(*testing.T) string{
		"full control": func(t *testing.T) string { return filepath.Dir(fullControlProject(t)) },
		"modify only":  modifyOnlyFolder,
	} {
		t.Run(name, func(t *testing.T) {
			base := parent(t)
			for steps, stopped := 0, true; stopped; steps++ {
				root := makeFolder(t, base, fmt.Sprint("stopped after ", steps))
				files := []string{".git/hooks/pre-commit", ".git/hooks/more/script", ".zero/config.json", ".zero/sub/one.json"}
				writeFiles(t, root, append(files, ".git/config", ".git/index")...)
				everyone, index := "(A;OICI;FA;;;WD)", filepath.Join(root, ".git", "index")
				// The user can delete these only through the folder.
				users := []string{filepath.Join(root, ".git", "hooks", "own", "script")}
				writeFiles(t, root, ".git/hooks/own/script")
				setDACL(t, filepath.Dir(users[0]), "D:(A;OICI;0x1e01ff;;;"+testUserSID(t)+")")
				setDACL(t, users[0], "D:(A;;0x1e01ff;;;"+testUserSID(t)+")")
				if name == "full control" {
					setDACL(t, index, "D:(A;;0x1e01ff;;;"+testUserSID(t)+")")
				}
				later := makeFolder(t, root, ".zero", "later")
				setDACLWith(t, later, "D:(A;OICIIO;FA;;;WD)", windows.UNPROTECTED_DACL_SECURITY_INFORMATION)
				setDACL(t, filepath.Join(root, ".git", "hooks", "more"), "D:"+everyone)
				for _, name := range []string{".git/hooks/pre-commit", ".zero/config.json", ".zero/sub"} {
					setDACLWith(t, filepath.Join(root, name), "D:"+everyone, windows.UNPROTECTED_DACL_SECURITY_INFORMATION)
				}
				plan, err := BuildWindowsACLPlan(projectCommand(root, t.TempDir(), ""))
				if err != nil {
					t.Fatal(err)
				}
				left := steps
				writeWindowsACLGroup = func(group windowsACLPathGroup) (windowsACLSnapshot, bool, error) {
					if left--; left < 0 {
						panic("stopped")
					}
					return applyWindowsACLPathGroup(group)
				}
				func() {
					defer func() { stopped = recover() != nil }()
					err = protectWindowsPaths(plan)
				}()
				writeWindowsACLGroup = applyWindowsACLPathGroup
				if err != nil {
					t.Fatal(err)
				}
				if err := protectWindowsPaths(plan); err != nil {
					t.Fatal(err)
				}
				writeFiles(t, later, "one.json", "sub/one.json")
				for _, name := range append(files, ".zero/later/one.json", ".zero/later/sub/one.json") {
					path := filepath.Join(root, name)
					dacl, _, err := testWindowsDescriptor(t, path).DACL()
					if err != nil {
						t.Fatal(err)
					}
					notOnlyBelow := func(flags uint8) bool { return flags&windows.INHERIT_ONLY_ACE == 0 }
					if windowsCommandMayWrite(dacl, plan.Entries[0].Capability, notOnlyBelow) {
						t.Errorf("stopped after %d: a command may write %s: %s", steps, name, testWindowsDescriptor(t, path))
					}
					if deletes, err := windowsUserDeletesInside(filepath.Dir(path)); err != nil || deletes {
						t.Errorf("stopped after %d: everything in the folder of %s can be deleted: %v, %v", steps, name, deletes, err)
					}
				}
				for _, path := range append(users, index) {
					if err := os.Remove(path); err != nil {
						t.Errorf("stopped after %d: the user cannot delete it: %v", steps, err)
					}
				}
			}
		})
	}
}

// A file that was moved into .git keeps what it took over from its last folder, because
// only the list of .git itself is written.
func TestAFileMovedIntoGitCanStillBeDeleted(t *testing.T) {
	for name, list := range map[string]string{
		"not allowed":         "(A;ID;0x1e01ff;;;U)",
		"refused for a group": "(D;ID;SD;;;AU)(A;ID;FA;;;U)",
	} {
		t.Run(name, func(t *testing.T) {
			root := fullControlProject(t)
			plan, err := BuildWindowsACLPlan(projectCommand(root, t.TempDir(), ""))
			if err != nil {
				t.Fatal(err)
			}
			if err := applyMissingWindowsACLs(plan); err != nil {
				t.Fatal(err)
			}
			git, moved := filepath.Join(root, ".git"), filepath.Join(root, ".git", "index")
			setOnlyThisWindowsDescriptor(t, moved, mustDescriptor(t, "D:AI"+strings.ReplaceAll(list, ";U)", ";"+testUserSID(t)+")")))
			t.Cleanup(func() { writeWindowsACLGroup = applyWindowsACLPathGroup })
			writeWindowsACLGroup = func(group windowsACLPathGroup) (windowsACLSnapshot, bool, error) {
				snapshot, applied, err := applyWindowsACLPathGroup(group)
				if strings.EqualFold(group.Path, git) {
					panic("stopped")
				}
				return snapshot, applied, err
			}
			func() {
				defer func() {
					if recover() == nil {
						t.Error("the setup was not stopped")
					}
				}()
				_ = protectWindowsPaths(plan)
			}()
			writeWindowsACLGroup = applyWindowsACLPathGroup
			if err := protectWindowsPaths(plan); err != nil {
				t.Fatal(err)
			}
			if err := os.Remove(moved); err != nil {
				t.Error(err)
			}
		})
	}
}

// Administrators is in the token of an administrator also when the program does not run as
// one, but then only for what the group is refused.
func TestRefusalsForGroupsCountForTheUser(t *testing.T) {
	user, err := windows.StringToSid(testUserSID(t))
	if err != nil {
		t.Fatal(err)
	}
	groups, err := windows.GetCurrentProcessToken().GetTokenGroups()
	if err != nil {
		t.Fatal(err)
	}
	administrator := slices.ContainsFunc(groups.AllGroups(), func(group windows.SIDAndAttributes) bool {
		return group.Sid.IsWellKnown(windows.WinBuiltinAdministratorsSid)
	})
	for list, want := range map[string]bool{
		"(D;;SD;;;AU)":   false,
		"(D;;SD;;;U)":    false,
		"(D;;SD;;;BA)":   !administrator,
		"(D;;SD;;;BG)":   true, // guests
		"(D;IO;SD;;;AU)": true, // only for what is below
	} {
		dacl, _, err := mustDescriptor(t, "D:"+strings.ReplaceAll(list+"(A;;FA;;;U)", ";U)", ";"+user.String()+")")).DACL()
		if err != nil {
			t.Fatal(err)
		}
		if got := windowsUserMayDelete(dacl, user); got != want {
			t.Errorf("with %s the user may delete: %v, want %v", list, got, want)
		}
	}
}

// A program that an earlier command left running can go on while a folder is protected.
func TestWhatIsMadeDuringTheSetupIsProtectedToo(t *testing.T) {
	root := makeFolder(t, modifyOnlyFolder(t), "project")
	writeFiles(t, root, ".git/config", ".git/hooks/pre-commit", "moved")
	plan, err := BuildWindowsACLPlan(projectCommand(root, t.TempDir(), ""))
	if err != nil {
		t.Fatal(err)
	}
	hooks := filepath.Join(root, ".git", "hooks")
	t.Cleanup(func() { writeWindowsACLGroup = applyWindowsACLPathGroup })
	writeWindowsACLGroup = func(group windowsACLPathGroup) (windowsACLSnapshot, bool, error) {
		here := strings.EqualFold(group.Path, hooks)
		if here {
			writeFiles(t, hooks, "with-a-list")
			setDACLWith(t, filepath.Join(hooks, "with-a-list"), "D:(A;;FA;;;WD)", windows.UNPROTECTED_DACL_SECURITY_INFORMATION)
		}
		snapshot, applied, err := applyWindowsACLPathGroup(group)
		if here {
			// A file that is moved keeps what it took over from its last folder.
			if err := os.Rename(filepath.Join(root, "moved"), filepath.Join(hooks, "moved")); err != nil {
				t.Fatal(err)
			}
		}
		return snapshot, applied, err
	}
	if err := applyMissingWindowsACLs(plan); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"pre-commit", "with-a-list", "moved"} {
		list := testWindowsDescriptor(t, filepath.Join(hooks, name))
		dacl, _, err := list.DACL()
		if err != nil {
			t.Fatal(err)
		}
		if windowsCommandMayWrite(dacl, plan.Entries[0].Capability, func(uint8) bool { return true }) {
			t.Errorf("a command may write .git/hooks/%s: %s", name, list)
		}
	}
}

// Setup made as administrator writes with more rights than a command has.
func TestNothingOutsideOfAFolderThatWasNamedIsWritten(t *testing.T) {
	parent := sharesFolder(t)
	named, outside := makeFolder(t, parent, "named"), makeFolder(t, parent, "outside")
	writeFiles(t, named, "sub/a.txt", "sub/file.txt", "sub/z.txt")
	writeFiles(t, outside, "a.txt", "file.txt", "z.txt")
	setDACL(t, outside, "D:(A;OICI;FA;;;WD)")
	setDACL(t, filepath.Join(named, "sub"), "D:(A;OICI;FA;;;WD)")
	before := map[string]string{}
	for _, name := range []string{"a.txt", "file.txt", "z.txt"} {
		setDACL(t, filepath.Join(named, "sub", name), "D:(A;;FA;;;WD)")
		setDACL(t, filepath.Join(outside, name), "D:(A;;FA;;;WD)(A;;FR;;;AU)")
		before[name] = testWindowsDescriptor(t, filepath.Join(outside, name)).String()
	}
	t.Cleanup(func() { writeWindowsACLGroup = applyWindowsACLPathGroup })
	writeWindowsACLGroup = func(group windowsACLPathGroup) (windowsACLSnapshot, bool, error) {
		if strings.EqualFold(filepath.Base(group.Path), "file.txt") {
			// Here a command puts a link in place of the folder.
			if err := os.Rename(filepath.Join(named, "sub"), filepath.Join(named, "moved")); err != nil {
				t.Fatal(err)
			}
			makeLink(t, filepath.Join(named, "sub"), outside)
		}
		return applyWindowsACLPathGroup(group)
	}
	_, err := applyWindowsACLPlan(WindowsACLPlan{Entries: []WindowsACLEntry{{Action: WindowsACLDenyWrite, Path: named, Capability: "S-1-5-21-1-2-3-4"}}})
	if elsewhere := (windowsACLContainmentError{}); !errors.As(err, &elsewhere) {
		t.Errorf("got %v, want an error that names the link", err)
	}
	// Taking back what was written before is a write too.
	for name, list := range before {
		if after := testWindowsDescriptor(t, filepath.Join(outside, name)).String(); after != list {
			t.Errorf("%s outside changed from %s to %s", name, list, after)
		}
	}
}

// Windows adds an entry that refuses something again if another such entry stands after
// one that allows something. Then the list would grow with every command.
func TestListsDoNotGrow(t *testing.T) {
	root := fullControlProject(t)
	plan, err := BuildWindowsACLPlan(projectCommand(root, t.TempDir(), ""))
	if err != nil {
		t.Fatal(err)
	}
	folders := []string{filepath.Join(root, ".git"), filepath.Join(root, ".zero")}
	for _, folder := range folders {
		setOnlyThisWindowsDescriptor(t, folder, mustDescriptor(t, "D:AI(A;OICI;FA;;;"+testUserSID(t)+")(D;;0x2;;;BU)"))
	}
	last := map[string]string{}
	for i := range 3 {
		if err := protectWindowsPaths(plan); err != nil {
			t.Fatal(err)
		}
		for _, folder := range folders {
			list := testWindowsDescriptor(t, folder).String()
			if i > 0 && list != last[folder] {
				t.Errorf("time %d changed the list of %s from %s to %s", i+1, filepath.Base(folder), last[folder], list)
			}
			last[folder] = list
		}
	}
	t.Cleanup(func() { writeWindowsACLGroup = applyWindowsACLPathGroup })
	writeWindowsACLGroup = func(group windowsACLPathGroup) (windowsACLSnapshot, bool, error) {
		t.Errorf("%s is written again", group.Path)
		return windowsACLSnapshot{}, false, nil
	}
	if err := protectWindowsPaths(plan); err != nil {
		t.Fatal(err)
	}

	user := testUserSID(t)
	sid, err := windows.StringToSid(user)
	if err != nil {
		t.Fatal(err)
	}
	for list, want := range map[string]bool{
		"(D;CI;DT;;;" + user + ")(A;;FA;;;" + user + ")":       true,
		"(D;;0x2;;;BU)(D;OICI;0x10040;;;" + user + ")":         true,
		"(A;;FA;;;" + user + ")(D;CI;DT;;;" + user + ")":       false, // allowed before
		"(D;CI;0x2;;;" + user + ")":                            false, // another right
		"(D;CI;DT;;;BU)":                                       false, // another account
		"(D;;DT;;;" + user + ")":                               false, // not for the folders below
		"(D;CIIO;DT;;;" + user + ")(D;CINP;DT;;;" + user + ")": false,
		"(D;CIID;DT;;;" + user + ")":                           false, // can go with the folder above
	} {
		dacl, _, err := mustDescriptor(t, "D:"+list).DACL()
		if err != nil {
			t.Fatal(err)
		}
		if got := windowsAlreadyRefuses(dacl, sid, windowsFileDeleteChild, windows.SUB_CONTAINERS_ONLY_INHERIT); got != want {
			t.Errorf("%s refuses it already: %v, want %v", list, got, want)
		}
	}
	// Refusing one right of two is not enough.
	dacl, _, err := mustDescriptor(t, "D:(D;CI;DT;;;"+user+")").DACL()
	if err != nil {
		t.Fatal(err)
	}
	if windowsAlreadyRefuses(dacl, sid, windowsFileDeleteChild|windows.DELETE, windows.SUB_CONTAINERS_ONLY_INHERIT) {
		t.Error("an entry that refuses one right counts for two")
	}
}

// A refusal for one level does not reach what is made deeper in a folder later.
func TestOnlyRefusalsForAllLevelsCount(t *testing.T) {
	_, everything, err := windowsACLAccess(WindowsACLDenyWrite)
	if err != nil {
		t.Fatal(err)
	}
	capability := "S-1-5-21-1-2-3-4"
	refuses := func(flags string) string {
		return fmt.Sprintf("(D;%s;%#x;;;%s)", flags, uint32(everything), capability)
	}
	for list, want := range map[string]bool{
		refuses("OICI") + "(A;OICI;FA;;;WD)":     false,
		refuses("OICINP") + "(A;OICI;FA;;;WD)":   true,
		refuses("OICIIONP") + "(A;OICI;FA;;;WD)": true,
		"(A;OICI;FA;;;WD)" + refuses("OICI"):     true, // allowed before
	} {
		dacl, _, err := mustDescriptor(t, "D:"+list).DACL()
		if err != nil {
			t.Fatal(err)
		}
		if got := windowsCommandMayWrite(dacl, capability, func(uint8) bool { return true }); got != want {
			t.Errorf("%s lets a command write: %v, want %v", list, got, want)
		}
	}
}

// A program of an administrator can leave a file in a project that the user may not open.
func TestFilesThatTheUserMayNotOpen(t *testing.T) {
	for _, tt := range []struct {
		name, file, list string
		fails            bool
	}{
		{"in .git", ".git/private.db", "D:P(A;;FA;;;SY)(A;;0x3;;;OW)", false},
		{"only read", ".zero/read.db", "D:P(A;;FA;;;SY)(A;;FR;;;OW)", false},
		{"nothing at all", ".zero/private.db", "D:P(A;;FA;;;SY)(A;;0x1;;;OW)", false},
		{"a folder", ".zero/private", "D:P(A;OICI;FA;;;SY)(A;OICI;0x100001;;;OW)", false},
		// Everyone may be able to write to it too.
		{"write but not look", ".zero/private.db", "D:P(A;;FA;;;SY)(A;;0x3;;;OW)", true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			root := fullControlProject(t)
			path := filepath.Join(root, tt.file)
			if tt.name == "a folder" {
				makeFolder(t, path)
			} else {
				writeFiles(t, root, tt.file)
			}
			t.Cleanup(func() {
				// Only the folder above lets the user delete it.
				setDACL(t, filepath.Dir(path), "D:(A;OICI;FA;;;"+testUserSID(t)+")")
				if err := os.Remove(path); err != nil {
					t.Error(err)
				}
			})
			setDACL(t, path, tt.list)
			code, output := runSandboxed(t, projectCommand(root, t.TempDir(), "echo x> file.txt"))
			if (code != 0) != tt.fails || strings.Contains(output, path) != tt.fails {
				t.Errorf("exit code %d, want an error: %v: %s", code, tt.fails, output)
			}
		})
	}
}

// An identity that Windows does not know is one of Zero only with the rights of Zero.
func TestOtherUnknownIdentitiesGetNoRight(t *testing.T) {
	const other = "S-1-5-21-11-22-33-44"
	for list, want := range map[string]bool{
		"(A;OICI;0x1201bf;;;" + other + ")":   true,
		"(A;OICIID;0x1201bf;;;" + other + ")": true,
		"(A;OICI;0x120116;;;" + other + ")":   false,
		"(A;OICI;0x1301bf;;;" + other + ")":   false,
		"(A;CI;0x1201bf;;;" + other + ")":     false,
		"(A;;0x1201bf;;;" + other + ")":       false,
		"(D;OICI;0x1201bf;;;" + other + ")":   false,
	} {
		dacl, _, err := mustDescriptor(t, "D:"+list).DACL()
		if err != nil {
			t.Fatal(err)
		}
		if got := slices.Contains(windowsWriters(dacl), other); got != want {
			t.Errorf("%s is from Zero: %v, want %v", list, got, want)
		}
	}
}
