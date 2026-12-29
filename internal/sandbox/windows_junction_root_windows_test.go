//go:build windows

package sandbox

import (
	"os"
	"path/filepath"
	"testing"
)

// The user can open a project through a junction. Commands work in it like in the folder
// itself, and what is protected there stays protected.
func TestCommandsWorkInAWorkspaceThatIsAJunction(t *testing.T) {
	for _, level := range []WindowsSandboxLevel{WindowsSandboxLevelUnelevated, WindowsSandboxLevelRestrictedToken} {
		t.Run(string(level), func(t *testing.T) {
			// The scope uses the long name of a folder, and the temporary folder can have a short one.
			parent, err := filepath.EvalSymlinks(t.TempDir())
			if err != nil {
				t.Fatal(err)
			}
			project, other, link := makeFolder(t, parent, "project"), makeFolder(t, parent, "other"), filepath.Join(parent, "link")
			writeFiles(t, project, ".git/config", ".git/hooks/pre-commit")
			linkFolder(t, project, link)
			scope, err := NewScope(link, nil)
			if err != nil {
				t.Fatal(err)
			}
			config := sandboxedCommandIn(link, t.TempDir())
			run := func(script string) (int, string) {
				t.Helper()
				config.Command = []string{"cmd.exe", "/d", "/c", script}
				config.PermissionProfile = PermissionProfileFromPolicy(link, DefaultPolicy(), scope)
				// The real folders for temporary files are not part of this test.
				roots := &config.PermissionProfile.FileSystem.WriteRoots
				*roots = (*roots)[:1]
				if level == WindowsSandboxLevelRestrictedToken {
					setUpAsAdministrator(t, &config)
				}
				return runSandboxed(t, config)
			}
			if code, output := run("echo x> file.txt"); code != 0 {
				t.Fatalf("exit code %d: %s", code, output)
			}
			if _, err := os.Stat(filepath.Join(project, "file.txt")); err != nil {
				t.Error(err)
			}
			if code, _ := run("echo x> .git\\config"); code == 0 {
				t.Error("a command changed .git/config")
			}
			if got := scope.Roots()[0]; got != link {
				t.Errorf("the file tools see %s, want %s", got, link)
			}

			// A junction that leads somewhere else later gives no command access there.
			if err := os.Remove(link); err != nil {
				t.Fatal(err)
			}
			linkFolder(t, other, link)
			run("echo x> file.txt")
			if _, err := os.Stat(filepath.Join(other, "file.txt")); err == nil {
				t.Error("a command wrote to the new folder behind the junction")
			}
		})
	}
}
