package sandbox

import (
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"slices"
	"strings"
	"testing"
)

func writeGitFiles(t *testing.T, root string, files map[string]string) {
	t.Helper()
	for name, content := range files {
		path := filepath.Join(root, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
}

// gitProject has a submodule and two linked working trees, one of them with a checkout
// outside of the project and with a submodule of its own.
func gitProject(t *testing.T) string {
	t.Helper()
	root := t.TempDir()
	writeGitProject(t, root)
	return root
}

func writeGitProject(t *testing.T, root string) {
	t.Helper()
	writeGitFiles(t, root, map[string]string{
		".git/HEAD":                               "ref: refs/heads/main\n",
		".git/config":                             "[core]\n",
		".git/hooks/pre-commit":                   "first\n",
		".git/index":                              "first\n",
		".git/worktrees/other/HEAD":               "ref: refs/heads/other\n",
		".git/worktrees/other/commondir":          "../..\n",
		".git/worktrees/other/gitdir":             outsideCheckout(root),
		".git/worktrees/other/modules/one/config": "[core]\n",
		".git/worktrees/inside/HEAD":              "ref: refs/heads/inside\n",
		".git/worktrees/inside/commondir":         "../..\n",
		".git/worktrees/inside/gitdir":            filepath.ToSlash(root) + "/inside/.git\n",
		".git/modules/one/config":                 "[core]\n",
	})
}

// outsideCheckout is what the file gitdir has for a checkout where no command may write.
func outsideCheckout(root string) string {
	return filepath.ToSlash(filepath.VolumeName(root)) + "/nowhere/other/.git\n"
}

func writeRoot(root string) WritableRoot {
	return WritableRoot{
		Root: root, ReadOnlySubpaths: gitMetadataWriteCarveouts(root), ProtectedMetadataNames: sandboxFullyProtectedMetadataNames, GitDir: realGitDir(root),
	}
}

func writeRoots(roots ...string) FileSystemPolicy {
	out := FileSystemPolicy{Kind: FileSystemRestricted}
	for _, root := range roots {
		out.WriteRoots = append(out.WriteRoots, writeRoot(root))
	}
	return out
}

func relativeTo(t *testing.T, root string, paths []string) []string {
	t.Helper()
	var out []string
	for _, path := range paths {
		name, err := filepath.Rel(root, path)
		if err != nil {
			t.Fatal(err)
		}
		out = append(out, filepath.ToSlash(name))
	}
	return out
}

func TestProtectGitDirFindsTheSettingsOfGit(t *testing.T) {
	for name, test := range map[string]struct {
		more                      map[string]string
		folders, settings, absent []string
	}{
		"usual": {nil,
			[]string{".git", ".git/worktrees", ".git/worktrees/other"},
			[]string{".git/hooks", ".git/config", ".git/worktrees/other/commondir", ".git/worktrees/other/gitdir", ".git/worktrees/other/modules"},
			[]string{".git/commondir", "HEAD"}},
		"config.worktree": {map[string]string{".git/config": "[extensions]\n\tworktreeConfig = true\n", ".git/config.worktree": "[core]\n"},
			[]string{".git", ".git/worktrees", ".git/worktrees/other"},
			[]string{".git/hooks", ".git/config", ".git/config.worktree", ".git/worktrees/other/commondir", ".git/worktrees/other/gitdir", ".git/worktrees/other/modules"},
			[]string{".git/commondir", ".git/worktrees/other/config.worktree", "HEAD"}},
		// A command must not put a file in the place of this folder.
		"folder HEAD": {map[string]string{"HEAD/a.h": ""},
			[]string{".git", ".git/worktrees", ".git/worktrees/other", "HEAD"},
			[]string{".git/hooks", ".git/config", ".git/worktrees/other/commondir", ".git/worktrees/other/gitdir", ".git/worktrees/other/modules"},
			[]string{".git/commondir"}},
	} {
		t.Run(name, func(t *testing.T) {
			root := gitProject(t)
			writeGitFiles(t, root, test.more)
			got := protectGitDir(realGitDir(root), writeRoots(root), maxLinkedTrees)
			for name, check := range map[string]struct{ got, want []string }{
				"folders": {got.Folders, test.folders}, "settings": {got.Settings, test.settings}, "absent": {got.Absent, test.absent},
			} {
				if names := relativeTo(t, root, check.got); !reflect.DeepEqual(names, check.want) {
					t.Errorf("%s:\n got %q\nwant %q", name, names, check.want)
				}
			}
		})
	}
}

// What git can have empty is made, so that nothing the user makes has to be removed.
func TestMissingGitPathsAreMade(t *testing.T) {
	root := t.TempDir()
	writeGitFiles(t, root, map[string]string{
		".git/config": "[extensions]\n\tworktreeConfig = true\n", ".git/config.worktree": "[core]\n", ".git/worktrees/other/gitdir": outsideCheckout(root),
		".git/worktrees/inside/gitdir": filepath.ToSlash(root) + "/inside/.git\n",
	})
	makeMissingGitPaths(writeRoots(root), maxLinkedTrees)
	got := protectGitDir(realGitDir(root), writeRoots(root), maxLinkedTrees)
	if names := relativeTo(t, root, got.Absent); !reflect.DeepEqual(names, []string{".git/commondir", ".git/worktrees/other/commondir", "HEAD"}) {
		t.Errorf("still missing: %q", names)
	}
	for name, want := range map[string]string{".git/config.worktree": "[core]\n", ".git/worktrees/other/config.worktree": ""} {
		if content, err := os.ReadFile(filepath.Join(root, name)); err != nil || string(content) != want {
			t.Errorf("%s = %q, %v; want %q", name, content, err, want)
		}
	}
	for _, name := range []string{".git/hooks", ".git/worktrees/other/modules"} {
		if entries, err := os.ReadDir(filepath.Join(root, name)); err != nil || len(entries) != 0 {
			t.Errorf("%s: %v, %v; want an empty folder", name, entries, err)
		}
	}
	if entries, err := os.ReadDir(filepath.Join(root, ".git", "worktrees", "inside")); err != nil || len(entries) != 1 {
		t.Errorf("a working tree that a command may change got more files: %v, %v", entries, err)
	}
}

// While a command runs in a folder without a repository, bubblewrap has these two folders
// there. The next command must not add a file, because they could not be removed then.
func TestTheFoldersOfBubblewrapStayEmpty(t *testing.T) {
	root := t.TempDir()
	for _, name := range []string{"hooks", "config"} {
		if err := os.MkdirAll(filepath.Join(root, ".git", name), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	makeMissingGitPaths(writeRoots(root), maxLinkedTrees)
	if names, err := filepath.Glob(filepath.Join(root, ".git", "*")); err != nil || len(names) != 2 {
		t.Errorf("in .git: %q, %v; want the two folders only", names, err)
	}
	got := protectGitDir(realGitDir(root), writeRoots(root), maxLinkedTrees)
	if names := relativeTo(t, root, got.Settings); !reflect.DeepEqual(names, []string{".git/hooks", ".git/config"}) {
		t.Errorf("protected: %q", names)
	}
}

// Git removes the git directory of a linked working tree together with its checkout. That
// has to work in a sandboxed command if it may change the checkout.
func TestLinkedWorkingTreesThatACommandMayChange(t *testing.T) {
	root, second, denied := gitProject(t), t.TempDir(), t.TempDir()
	writeGitFiles(t, second, map[string]string{".git": "gitdir: x\n"})
	fs := writeRoots(root, second, denied)
	fs.DenyWrite = []string{filepath.Join(denied, "no")}
	slash := filepath.ToSlash
	for gitdir, want := range map[string]bool{
		slash(root) + "/a/.git\n":        false,
		slash(root) + "/a/.git":          false,
		"../../../a/.git\n":              false,
		slash(denied) + "/a/.git\n":      false,
		outsideCheckout(root):            true,
		"../../../../a/.git\n":           true,
		"":                               true,
		slash(root) + "/a\n":             true,
		slash(second) + "/.git\n":        true,
		slash(root) + "/.zero/a/.git\n":  true,
		slash(root) + "/.git/hooks/.git": true,
		slash(denied) + "/no/a/.git\n":   true,
	} {
		writeGitFiles(t, root, map[string]string{".git/worktrees/other/gitdir": gitdir})
		got := protectGitDir(realGitDir(root), fs, maxLinkedTrees)
		dir := filepath.Join(root, ".git", "worktrees", "other")
		if slices.Contains(got.Folders, dir) != want || slices.Contains(got.Settings, filepath.Join(dir, "commondir")) != want || slices.Contains(got.Folders, filepath.Dir(dir)) != want {
			t.Errorf("gitdir %q: protected %v, want %v", gitdir, !want, want)
		}
	}
	if err := os.Remove(filepath.Join(root, ".git", "worktrees", "other", "gitdir")); err != nil {
		t.Fatal(err)
	}
	got := protectGitDir(realGitDir(root), fs, maxLinkedTrees)
	if want := filepath.Join(root, ".git", "worktrees", "other", "gitdir"); !slices.Contains(got.Absent, want) {
		t.Errorf("a command may say where the checkout is: %+v", got)
	}
}

// A command can make what it likes in .git/worktrees, but must not keep Zero busy with it.
func TestProtectGitDirLooksOnlySoFar(t *testing.T) {
	t.Run("link", func(t *testing.T) {
		root, outside := t.TempDir(), t.TempDir()
		writeGitFiles(t, root, map[string]string{".git/config": ""})
		writeGitFiles(t, outside, map[string]string{"one/commondir": ""})
		if err := os.Symlink(outside, filepath.Join(root, ".git", "worktrees")); err != nil {
			t.Skip(err)
		}
		if got := protectGitDir(realGitDir(root), writeRoots(root), maxLinkedTrees); len(got.Folders) != 1 {
			t.Errorf("folders = %q, want only .git", got.Folders)
		}
	})
	// Two repositories share the limit.
	t.Run("many", func(t *testing.T) {
		root, second := t.TempDir(), t.TempDir()
		writeGitFiles(t, second, map[string]string{".git/config": ""})
		writeGitFiles(t, root, map[string]string{".git/config": ""})
		for i := range 3 {
			writeGitFiles(t, root, map[string]string{
				fmt.Sprintf(".git/worktrees/%d/gitdir", i):       outsideCheckout(root),
				fmt.Sprintf(".git/worktrees/inside%d/gitdir", i): filepath.ToSlash(root) + "/inside/.git\n",
			})
		}
		trees := filepath.Join(root, ".git", "worktrees")
		if got := protectGitDir(realGitDir(root), writeRoots(root), 5); got.Unreadable != nil || slices.Contains(got.Settings, trees) || len(got.Folders) != 5 {
			t.Errorf("one repository: %+v", got)
		}
		got := protectGitDir(realGitDir(root), writeRoots(root, second), 5)
		if got.Unreadable == nil || !slices.Contains(got.Settings, trees) || len(got.Folders) != 1 {
			t.Errorf("two repositories: %+v, want all of %s in the settings and no folder in it", got, trees)
		}
	})
}

// Bubblewrap refuses to start with more than 9000 arguments.
func TestLinuxBwrapPlanStaysBelowTheArgumentLimit(t *testing.T) {
	root := t.TempDir()
	writeGitFiles(t, root, map[string]string{".git/config": "[extensions]\nworktreeConfig = true\n"})
	folder := filepath.Join(root, ".git", "worktrees")
	add := func(i int) {
		for _, file := range []string{"commondir", "gitdir", "config.worktree", "modules/x"} {
			writeGitFiles(t, folder, map[string]string{fmt.Sprintf("%d/%s", i, file): ""})
		}
	}
	arguments := func() []string {
		plan, err := buildLinuxBwrapFilesystemPlan(PermissionProfile{FileSystem: writeRoots(root)})
		if err != nil {
			t.Fatal(err)
		}
		args := plan.Args
		if len(args) > 8000 {
			t.Errorf("%d arguments", len(args))
		}
		return args
	}
	for i := range maxLinkedTrees {
		add(i)
	}
	last := filepath.Join(folder, "99", "modules")
	if args := arguments(); !slices.Contains(args, last) {
		t.Errorf("%s is not protected", last)
	}
	add(maxLinkedTrees)
	if args := arguments(); slices.Contains(args, last) || !slices.Contains(args, folder) {
		t.Errorf("with one more: want one argument for %s, got %d arguments", folder, len(args))
	}
}

func TestRealGitDirIsAFolder(t *testing.T) {
	root := t.TempDir()
	if got := realGitDir(root); got != "" {
		t.Errorf("without .git: %q", got)
	}
	writeGitFiles(t, root, map[string]string{".git": "gitdir: ../outside\n"})
	if got := realGitDir(root); got != "" {
		t.Errorf("with a file: %q", got)
	}
}

func TestLinuxBwrapPlanProtectsGitDirectories(t *testing.T) {
	root := gitProject(t)
	plan, err := buildLinuxBwrapFilesystemPlan(PermissionProfile{FileSystem: writeRoots(root)})
	if err != nil {
		t.Fatal(err)
	}
	path := func(name string) string { return filepath.Join(root, filepath.FromSlash(name)) }
	last := func(option, path string) int {
		for i := len(plan.Args) - 3; i >= 0; i-- {
			if plan.Args[i] == option && plan.Args[i+1] == path && plan.Args[i+2] == path {
				return i
			}
		}
		t.Errorf("no %s %s in %q", option, path, plan.Args)
		return -1
	}
	// A mount hides those that were made below it before.
	for _, names := range [][]string{
		{"", ".git", ".git/hooks"},
		{".git", ".git/config"},
		{".git", ".git/worktrees", ".git/worktrees/other", ".git/worktrees/other/commondir"},
		{".git", ".git/worktrees", ".git/worktrees/other", ".git/worktrees/other/modules"},
	} {
		previous := -1
		for i, name := range names {
			option := "--bind"
			if i == len(names)-1 {
				option = "--ro-bind"
			}
			at := last(option, path(name))
			if at <= previous {
				t.Errorf("%s is mounted before %s", name, names[max(i-1, 0)])
			}
			previous = at
		}
	}
	for _, name := range []string{"HEAD", ".git/commondir"} {
		if !slices.Contains(plan.ProtectedCreateTargets, path(name)) {
			t.Errorf("%s may be made", name)
		}
	}
}

func TestSeatbeltProfileProtectsGitDirectories(t *testing.T) {
	root := gitProject(t)
	rules := seatbeltGitDirRules(realGitDir(root), writeRoots(root))
	denied := func(name string) bool {
		path := root + "/" + name
		return slices.ContainsFunc(rules, func(rule string) bool {
			_, regex, found := strings.Cut(rule, `(deny file-write* (regex #"`)
			return found && regexp.MustCompile(strings.TrimSuffix(regex, `"))`)).MatchString(path)
		})
	}
	if filepath.Separator == '/' {
		for name, want := range map[string]bool{
			".git/commondir": true, ".git/CommonDir": true, ".git/hooks": true, ".git/HOOKS/pre-commit": true, ".git/config": true,
			".git/worktrees/other/commondir": true, ".git/worktrees/other/gitdir": true, ".git/worktrees/other/modules/one/config": true,
			"HEAD": true, "head": true, ".git/HEAD": false, ".git/index": false, ".git/config.lock": false, ".git/refs/heads/config": false,
			".git/modules/one/config": false, ".git/worktrees/other/HEAD": false, ".git/worktrees/inside/commondir": false, "header.h": false,
		} {
			if got := denied(name); got != want {
				t.Errorf("writing %s is denied: %v, want %v", name, got, want)
			}
		}
	}
	for _, name := range []string{"", "worktrees", "worktrees/other"} {
		want := `(deny file-write-unlink (literal "` + sandboxProfileString(filepath.Join(root, ".git", filepath.FromSlash(name))) + `"))`
		if !slices.Contains(rules, want) {
			t.Errorf("no rule %s", want)
		}
	}
}
