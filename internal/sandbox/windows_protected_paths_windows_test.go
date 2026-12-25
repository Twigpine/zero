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
	if _, err := applyWindowsACLPlan(plan); err != nil {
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
			plan, err := BuildWindowsACLPlan(config)
			if err != nil {
				t.Fatal(err)
			}
			for _, folder := range []string{root, filepath.Join(root, ".git")} {
				list := testWindowsDescriptor(t, folder).String()
				entry := "(D;;SDWDWO;;;" + plan.Entries[0].Capability + ")"
				if !strings.Contains(list, entry) {
					t.Fatalf("no entry %s in %s", entry, list)
				}
				setOnlyThisWindowsDescriptor(t, folder, mustDescriptor(t, strings.Replace(list, entry, "", 1)))
				limitToModify(t, folder)
			}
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

// Windows goes through a list from the top. An entry that refuses writes does nothing
// below one that allows them to everyone.
func TestTheEntryOfAProtectedPathGoesFirst(t *testing.T) {
	root := makeFolder(t, modifyOnlyFolder(t), "project")
	hooks := makeFolder(t, root, ".git/hooks")
	config := projectCommand(root, t.TempDir(), "")
	plan, err := BuildWindowsACLPlan(config)
	if err != nil {
		t.Fatal(err)
	}
	setOnlyThisWindowsDescriptor(t, hooks, mustDescriptor(t, "D:P(A;OICI;FA;;;WD)(D;OICI;0xd0156;;;"+plan.Entries[0].Capability+")"))
	if mayWrite(t, config, hooks) {
		t.Errorf("a command wrote to .git/hooks with the list %s", testWindowsDescriptor(t, hooks))
	}
	unchanged := func() {
		t.Helper()
		list := testWindowsDescriptor(t, hooks).String()
		if mayWrite(t, config, hooks) {
			t.Errorf("a command wrote to .git/hooks with the list %s", list)
		}
		if again := testWindowsDescriptor(t, hooks).String(); again != list {
			t.Errorf("the next command changed the list from %s to %s", list, again)
		}
	}
	unchanged()
	// What allows only reading may come first.
	setOnlyThisWindowsDescriptor(t, hooks, mustDescriptor(t, "D:P(A;OICI;FRFX;;;WD)(D;OICI;0xf0156;;;"+plan.Entries[0].Capability+")(A;OICI;FA;;;WD)"))
	unchanged()
}

func TestALinkInPlaceOfAProtectedPathIsExplained(t *testing.T) {
	root := makeFolder(t, modifyOnlyFolder(t), "project")
	config := projectCommand(root, t.TempDir(), "echo x> file.txt")
	makeLink(t, filepath.Join(root, ".agents"), makeFolder(t, root, "target"))
	code, output := runSandboxed(t, config)
	if code == 0 || !strings.Contains(output, "remove the link") || strings.Contains(output, "zero sandbox setup") {
		t.Errorf("exit code %d: %s", code, output)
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
}
