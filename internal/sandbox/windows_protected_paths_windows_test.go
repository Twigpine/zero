//go:build windows

package sandbox

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"golang.org/x/sys/windows"
)

// setUpAsAdministrator does what the setup of an administrator does with a project.
func setUpAsAdministrator(t *testing.T, config *WindowsSandboxCommandConfig) {
	t.Helper()
	config.SandboxLevel = WindowsSandboxLevelRestrictedToken
	plan, err := BuildWindowsACLPlan(*config)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := applyWindowsSetupPlan(plan, nil); err != nil {
		t.Fatal(err)
	}
	if _, err := WriteWindowsSandboxSetupMarker(WindowsSandboxSetupConfigFromCommand(*config)); err != nil {
		t.Fatal(err)
	}
}

// The setup of a project runs once, usually before there is a .zero folder or even a
// repository.
func TestPathsMadeAfterTheSetupAreProtected(t *testing.T) {
	for name, level := range map[string]WindowsSandboxLevel{
		"with every command": WindowsSandboxLevelUnelevated,
		"as administrator":   WindowsSandboxLevelRestrictedToken,
	} {
		t.Run(name, func(t *testing.T) {
			root := t.TempDir()
			config := projectCommand(root, t.TempDir(), "")
			if level == WindowsSandboxLevelRestrictedToken {
				setUpAsAdministrator(t, &config)
			}
			if !mayWrite(t, config, root) {
				t.Fatal("a command cannot write to the project")
			}

			folders := []string{".zero", ".agents", filepath.Join(".git", "hooks")}
			for _, folder := range folders {
				makeFolder(t, root, folder)
			}
			for _, folder := range folders {
				if mayWrite(t, config, filepath.Join(root, folder)) {
					t.Errorf("a command wrote to %s", folder)
				}
			}
			gitConfig := filepath.Join(root, ".git", "config")
			// The second one replaces the first, as git does it.
			for _, content := range []string{"first", "second"} {
				if err := os.WriteFile(gitConfig+".lock", []byte(content), 0o600); err != nil {
					t.Fatal(err)
				}
				if err := os.Rename(gitConfig+".lock", gitConfig); err != nil {
					t.Fatal(err)
				}
				config.Command = []string{"cmd.exe", "/d", "/c", "echo changed> .git\\config"}
				_, output := runSandboxed(t, config)
				if got, err := os.ReadFile(gitConfig); err != nil || string(got) != content {
					t.Errorf(".git/config = %q, %v; want %q; the command printed %s", got, err, content, output)
				}
			}
			if !mayWrite(t, config, root) {
				t.Error("a command can no longer write to the project")
			}
		})
	}
}

func testLogonSID(t *testing.T) string {
	t.Helper()
	sid, err := copyWindowsLogonSID(windows.GetCurrentProcessToken())
	if err != nil {
		t.Fatal(err)
	}
	return sidFromBytes(sid).String()
}

// deleteEntry is the entry that only keeps a folder in place.
func deleteEntry(t *testing.T, config WindowsSandboxCommandConfig) string {
	t.Helper()
	plan, err := BuildWindowsACLPlan(config)
	if err != nil {
		t.Fatal(err)
	}
	return "(D;;SDWDWO;;;" + plan.Entries[0].Capability + ")"
}

// dropDeleteEntry leaves a folder as the setup of an account does that deletes through the
// folder above. The user cannot add the entry.
func dropDeleteEntry(t *testing.T, config WindowsSandboxCommandConfig, folder string) {
	t.Helper()
	list, entry := testWindowsDescriptor(t, folder).String(), deleteEntry(t, config)
	if !strings.Contains(list, entry) {
		t.Fatalf("no entry %s in %s", entry, list)
	}
	setOnlyThisWindowsDescriptor(t, folder, mustDescriptor(t, strings.Replace(list, entry, "", 1)))
	limitToModify(t, folder)
}

// limitToModify takes the right to change the list of a path away from the user, who
// otherwise always has it as the owner.
func limitToModify(t *testing.T, path string) {
	t.Helper()
	setDACLWith(t, path, testWindowsDescriptor(t, path).String()+"(A;;0x1301bf;;;OW)", windows.UNPROTECTED_DACL_SECURITY_INFORMATION)
	if handle, _, err := openWindowsACLTarget(path); err == nil {
		windows.CloseHandle(handle)
		t.Fatalf("the list of %s can still be changed", path)
	}
}

// A project can belong to somebody else, for example to the administrators when one of
// their programs made it. The setup of an administrator then does what the user may not,
// and commands must run with it, also after a protected path is made later.
func TestCommandsRunWhereTheUserCannotChangePermissions(t *testing.T) {
	root := makeFolder(t, modifyOnlyFolder(t), "project")
	writeFiles(t, root, ".git/config", ".zero/config.json")
	config := projectCommand(root, t.TempDir(), "")
	setUpAsAdministrator(t, &config)
	limitToModify(t, root)
	limitToModify(t, filepath.Join(root, ".git"))
	limitToModify(t, filepath.Join(root, ".git", "config"))
	if !mayWrite(t, config, root) {
		t.Fatal("a command cannot write to the project")
	}
	hooks := makeFolder(t, root, ".git/hooks")
	if mayWrite(t, config, hooks) {
		t.Error("a command wrote to .git/hooks")
	}
	// This one can be protected only by the administrator.
	limitToModify(t, makeFolder(t, root, ".agents"))
	config.Command = []string{"cmd.exe", "/d", "/c", "echo x> new.txt"}
	if code, output := runSandboxed(t, config); code == 0 || !strings.Contains(output, "zero sandbox setup") {
		t.Errorf("exit code %d: %s", code, output)
	}
}

// Only the entries that keep a folder in place may be missing, not the one that lets a
// command write.
func TestTheFirstSetupNeedsTheRightToChangePermissions(t *testing.T) {
	root := makeFolder(t, modifyOnlyFolder(t), "project")
	limitToModify(t, root)
	code, output := runSandboxed(t, projectCommand(root, t.TempDir(), "echo x> new.txt"))
	if code == 0 || !strings.Contains(output, "zero sandbox setup") {
		t.Errorf("exit code %d: %s", code, output)
	}
}

// The setup leaves out the entries that only keep a folder in place if its account
// deletes through the folder above. Another account with the same sandbox home still
// expects them, and may not be able to add them.
func TestCommandsRunAfterTheSetupOfAnotherAccount(t *testing.T) {
	for _, level := range []WindowsSandboxLevel{WindowsSandboxLevelUnelevated, WindowsSandboxLevelRestrictedToken} {
		t.Run(string(level), func(t *testing.T) {
			root := makeFolder(t, modifyOnlyFolder(t), "project")
			writeFiles(t, root, ".git/config", ".git/hooks/pre-commit")
			config := projectCommand(root, t.TempDir(), "")
			setUpAsAdministrator(t, &config)
			config.SandboxLevel = level
			if !mayWrite(t, config, root) {
				t.Fatal("a command cannot write to the project")
			}
			dropDeleteEntry(t, config, root)
			dropDeleteEntry(t, config, filepath.Join(root, ".git"))
			config.Command = []string{"cmd.exe", "/d", "/c", "echo x> new.txt"}
			if code, output := runSandboxed(t, config); code != 0 {
				t.Fatalf("exit code %d: %s", code, output)
			}
			config.Command = []string{"cmd.exe", "/d", "/c", "ren .git moved"}
			runSandboxed(t, config)
			if _, err := os.Stat(filepath.Join(root, ".git", "config")); err != nil {
				t.Error(err)
			}
		})
	}
}

// Adding an entry writes the list of everything in the folder again. If it cannot be
// added to a folder below, that must not be taken back and done again for each command.
func TestAFolderTheUserCannotChangeDoesNotStopTheOthers(t *testing.T) {
	root := makeFolder(t, modifyOnlyFolder(t), "project")
	writeFiles(t, root, ".git/config", ".git/hooks/pre-commit")
	config := projectCommand(root, t.TempDir(), "echo x> new.txt")
	setUpAsAdministrator(t, &config)
	before := testWindowsDescriptor(t, root).String()
	dropDeleteEntry(t, config, filepath.Join(root, ".git"))
	setOnlyThisWindowsDescriptor(t, root, mustDescriptor(t, strings.Replace(before, deleteEntry(t, config), "", 1)))
	if code, output := runSandboxed(t, config); code != 0 {
		t.Fatalf("exit code %d: %s", code, output)
	}
	if after := testWindowsDescriptor(t, root).String(); strings.Replace(after, "D:AI", "D:", 1) != strings.Replace(before, "D:AI", "D:", 1) {
		t.Errorf("the list of the project is %s, want %s", after, before)
	}
	plan, err := BuildWindowsACLPlan(config)
	if err != nil {
		t.Fatal(err)
	}
	if !windowsACLsApplied(windowsProtectedPathEntries(plan)) {
		t.Error("the next command waits for the setup of others")
	}
}

// Windows goes through a list from the top, and an entry can be for a part of what is
// there. A command can make a folder whose list has the entry of Zero in a place or a
// form in which it refuses nothing.
func TestTheEntryOfAProtectedPathCounts(t *testing.T) {
	const everyone = "(A;OICI;FA;;;WD)"
	for name, test := range map[string]struct {
		list string
		keep bool
	}{
		"after one that allows":              {everyone + "(D;OICI;0xf0156;;;ID)", false},
		"after one that allows, twice":       {"(D;OICIIO;0xf0156;;;ID)" + everyone + "(D;OICI;0xf0156;;;ID)", false},
		"only for what is inside":            {"(D;OICIIO;0xf0156;;;ID)" + everyone, false},
		"only for one level":                 {"(D;OICINP;0xf0156;;;ID)" + everyone, false},
		"only for one type of object":        {"(OD;OICI;0xf0156;;bf967aba-0de6-11d0-a285-00aa003049e2;ID)" + everyone, false},
		"after one that allows only reading": {"(A;OICI;FRFX;;;WD)(D;OICI;0xf0156;;;ID)" + everyone, true},
		"after one for the logon":            {"(A;OICI;FA;;;LOGON)(D;OICI;0xf0156;;;ID)" + everyone, false},
		// Zero runs with these, the command does not.
		"after those of the user and groups": {"(A;OICI;FA;;;USER)(A;OICI;FA;;;SY)(A;OICI;FA;;;BA)(A;OICI;FA;;;AU)(A;OICI;FA;;;OW)(D;OICI;0xf0156;;;ID)" + everyone, true},
	} {
		t.Run(name, func(t *testing.T) {
			root := makeFolder(t, modifyOnlyFolder(t), "project")
			hooks, gitConfig := makeFolder(t, root, ".git/hooks"), filepath.Join(root, ".git", "config")
			writeFiles(t, root, ".git/config")
			config := projectCommand(root, t.TempDir(), "")
			plan, err := BuildWindowsACLPlan(config)
			if err != nil {
				t.Fatal(err)
			}
			names := strings.NewReplacer("ID)", plan.Entries[0].Capability+")", "USER)", testUserSID(t)+")", "LOGON)", testLogonSID(t)+")")
			list := mustDescriptor(t, "D:P"+names.Replace(test.list))
			setOnlyThisWindowsDescriptor(t, hooks, list)
			setOnlyThisWindowsDescriptor(t, gitConfig, list)
			refused := func(path string) {
				t.Helper()
				ran := filepath.Join(root, "ran")
				config.Command = []string{"cmd.exe", "/d", "/c", "echo x> ran & echo x> " + path}
				if _, output := runSandboxed(t, config); os.Remove(ran) != nil {
					t.Fatalf("the command did not run: %s", output)
				}
				if got, err := os.ReadFile(filepath.Join(root, path)); err == nil && string(got) != "content" {
					t.Errorf("a command wrote to %s", path)
				}
			}
			before := testWindowsDescriptor(t, hooks).String()
			refused(".git\\hooks\\new")
			refused(".git\\config")
			after := testWindowsDescriptor(t, hooks).String()
			// The one that takes the right to delete everything in the folder is new.
			kept := strings.NewReplacer("D:PAI", "D:P", asWindowsPrints(t, "(D;CI;DT;;;"+testUserSID(t)+")"), "").Replace(after)
			if test.keep && kept != before {
				t.Errorf("the list changed from %s to %s", before, after)
			}
			makeFolder(t, hooks, "a/b")
			refused(".git\\hooks\\a\\b\\new")
			if again := testWindowsDescriptor(t, hooks).String(); again != after {
				t.Errorf("the next command changed the list from %s to %s", after, again)
			}
		})
	}
}

func TestALinkInPlaceOfAProtectedPathIsExplained(t *testing.T) {
	for _, setup := range []string{"no setup ", "setup of another account "} {
		for _, link := range []string{".agents", ".git"} {
			t.Run(setup+link, func(t *testing.T) {
				root := makeFolder(t, modifyOnlyFolder(t), "project")
				config := projectCommand(root, t.TempDir(), "echo x> file.txt")
				if setup != "no setup " {
					setUpAsAdministrator(t, &config)
					dropDeleteEntry(t, config, root)
				}
				target := makeFolder(t, root, "target")
				writeFiles(t, target, "config")
				makeLink(t, filepath.Join(root, link), target)
				code, output := runSandboxed(t, config)
				if code == 0 || !strings.Contains(output, "remove the link") || strings.Contains(output, "zero sandbox setup") {
					t.Errorf("exit code %d: %s", code, output)
				}
			})
		}
	}
}

// A repository made after the setup must not be moved away either.
func TestFoldersMadeAfterTheSetupStayInPlace(t *testing.T) {
	root := makeFolder(t, modifyOnlyFolder(t), "project")
	config := projectCommand(root, t.TempDir(), "echo x> file.txt")
	if code, output := runSandboxed(t, config); code != 0 {
		t.Fatalf("exit code %d: %s", code, output)
	}
	writeFiles(t, root, ".git/config", ".git/hooks/pre-commit")
	config.Command = []string{"cmd.exe", "/d", "/c", "ren .git moved"}
	runSandboxed(t, config)
	if _, err := os.Stat(filepath.Join(root, ".git", "config")); err != nil {
		t.Fatal(err)
	}
	// While the command runs the folder is held in place too, so look at the entry.
	if list := testWindowsDescriptor(t, filepath.Join(root, ".git")).String(); !strings.Contains(list, deleteEntry(t, config)) {
		t.Errorf("no entry that keeps .git in place in %s", list)
	}
}
