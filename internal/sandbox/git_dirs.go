package sandbox

import (
	"bytes"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
)

// Git runs the hooks of a repository and programs named in its configuration, outside of
// the sandbox. So a command may use the git directory in a write root, but not change
// where git gets these from. That is more than .git/hooks and .git/config: a file named
// commondir makes git take both from another directory, and linked working trees have git
// directories of their own in .git/worktrees.
//
// This is about the folder .git, and about linked working trees where commands may not
// write. It does not cover checkouts in the workspace and their submodules.

// gitPathProtection is what has to stay as it is for a git directory.
type gitPathProtection struct {
	// Folders may be used, but not moved away. A command could put its own in their
	// place otherwise. A folder comes after the one it is in.
	Folders []string
	// Settings may not be changed.
	Settings []string
	// Absent settings may not be made.
	Absent []string
	// Unreadable is why a folder in Settings could not be looked through.
	Unreadable error
}

// realGitDir returns the git directory of a root, or "" if .git is missing, a link or a
// file that points to another place.
func realGitDir(root string) string {
	path := filepath.Join(root, ".git")
	if info, err := os.Lstat(path); err != nil || !info.IsDir() {
		return ""
	}
	return path
}

// maxLinkedTrees is how many linked working trees are protected one by one, in all write
// roots. Each one takes up to 15 arguments of bubblewrap, and that ends with an error if
// there are more than 9000.
const maxLinkedTrees = 400

// protectGitDir returns what a command that runs with fs may not change for gitDir, the
// folder .git of a write root. If there are more than limit linked working trees, it may
// not change any of them.
func protectGitDir(gitDir string, fs FileSystemPolicy, limit int) gitPathProtection {
	if gitDir == "" {
		return gitPathProtection{}
	}
	repositories := 0
	for _, root := range fs.WriteRoots {
		if root.GitDir != "" {
			repositories++
		}
	}
	perTree := []string{"commondir"}
	// Git reads config.worktree only if the config asks for it. It does not get that far if
	// the config is a folder. Bubblewrap makes one while a command runs where there is no
	// repository.
	path := filepath.Join(gitDir, "config")
	config, err := os.ReadFile(path)
	asks := bytes.Contains(bytes.ToLower(config), []byte("worktreeconfig"))
	if err != nil && !os.IsNotExist(err) {
		info, err := os.Stat(path)
		asks = err != nil || !info.IsDir()
	}
	if asks {
		perTree = append(perTree, "config.worktree")
	}
	out := gitPathProtection{Folders: []string{gitDir}}
	if err := out.addSettings(gitDir, append([]string{"hooks", "config"}, perTree...)...); err != nil {
		out = gitPathProtection{Settings: []string{gitDir}, Unreadable: err}
	} else {
		dir := filepath.Join(gitDir, "worktrees")
		trees, err := protectLinkedTrees(dir, append(perTree, "gitdir", "modules"), fs, limit/max(1, repositories))
		if err != nil {
			trees = gitPathProtection{Settings: []string{dir}, Unreadable: err}
		}
		out.add(trees)
	}
	// If .git is broken, git looks whether the folder it is in is a git directory itself,
	// and takes the config from there. It has to have a file HEAD for that. Git replaces
	// the one in .git, so a command may break it. A folder with this name means nothing to
	// git, but a file must not come in its place.
	root := filepath.Dir(gitDir)
	head := filepath.Join(root, "HEAD")
	if info, err := os.Lstat(head); err == nil && info.IsDir() {
		out.Folders = append(out.Folders, head)
	} else if err := out.addSettings(root, "HEAD"); err != nil {
		out.add(gitPathProtection{Settings: []string{head}, Unreadable: err})
	}
	return out
}

func (out *gitPathProtection) add(more gitPathProtection) {
	out.Folders = append(out.Folders, more.Folders...)
	out.Settings = append(out.Settings, more.Settings...)
	out.Absent = append(out.Absent, more.Absent...)
	if out.Unreadable == nil {
		out.Unreadable = more.Unreadable
	}
}

// protectLinkedTrees protects the settings in the git directories of linked working trees
// in dir. Git keeps the submodules of such a tree in modules, and the file gitdir says
// where the checkout is.
//
// Trees with a checkout that commands may write to are left out, so that a command can
// remove one that an earlier command has made.
func protectLinkedTrees(dir string, settings []string, fs FileSystemPolicy, limit int) (gitPathProtection, error) {
	var out gitPathProtection
	names, err := subfolders(dir)
	if err != nil {
		return out, err
	}
	for _, name := range names {
		path := filepath.Join(dir, name)
		if checkoutMayChange(path, fs) {
			continue
		}
		if len(out.Folders) == 0 {
			out.Folders = append(out.Folders, dir)
		}
		if len(out.Folders) > limit {
			return out, fmt.Errorf("%s has more than %d linked working trees that are checked out elsewhere", dir, limit)
		}
		out.Folders = append(out.Folders, path)
		if err := out.addSettings(path, settings...); err != nil {
			return out, err
		}
	}
	return out, nil
}

// checkoutMayChange reports whether a command may replace the file .git in the checkout of
// the linked working tree with the git directory dir.
func checkoutMayChange(dir string, fs FileSystemPolicy) bool {
	content, err := os.ReadFile(filepath.Join(dir, "gitdir"))
	if err != nil {
		return false
	}
	file := filepath.FromSlash(strings.TrimRight(string(content), "\r\n"))
	if filepath.Base(file) != ".git" {
		return false
	}
	if !filepath.IsAbs(file) {
		file = filepath.Join(dir, file)
	}
	mayWrite := false
	for _, root := range fs.WriteRoots {
		protected := slices.Clone(root.ReadOnlySubpaths)
		for _, name := range root.ProtectedMetadataNames {
			protected = append(protected, filepath.Join(root.Root, name))
		}
		if slices.ContainsFunc(protected, func(path string) bool { return pathWithinRoot(path, file) }) {
			return false
		}
		mayWrite = mayWrite || pathWithinRoot(root.Root, file)
	}
	return mayWrite && !slices.ContainsFunc(fs.DenyWrite, func(path string) bool { return pathWithinRoot(path, file) })
}

func (out *gitPathProtection) addSettings(dir string, names ...string) error {
	for _, name := range names {
		path := filepath.Join(dir, name)
		_, err := os.Lstat(path)
		switch {
		case err == nil:
			out.Settings = append(out.Settings, path)
		case os.IsNotExist(err):
			out.Absent = append(out.Absent, path)
		default:
			return err
		}
	}
	return nil
}

// makeMissingGitPaths makes what git can also have empty. Only something that is there can
// be protected in place. For the rest somebody has to look while a command runs and remove
// it, and that could hit what the user has just made: git makes config.worktree for a
// sparse checkout, and modules for the submodules of a linked working tree.
func makeMissingGitPaths(fs FileSystemPolicy, limit int) {
	for _, root := range fs.WriteRoots {
		for _, path := range protectGitDir(root.GitDir, fs, limit).Absent {
			// If this fails, the path stays absent, and a command may not make it either.
			switch filepath.Base(path) {
			case "hooks", "modules":
				_ = os.Mkdir(path, 0o755)
			case "config.worktree":
				if file, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o644); err == nil {
					_ = file.Close()
				}
			}
		}
	}
}

// subfolders returns the names of the folders in dir, but does not follow dir if it is a
// link: a command could make one to the whole disk.
func subfolders(dir string) ([]string, error) {
	info, err := os.Lstat(dir)
	if os.IsNotExist(err) || err == nil && !info.IsDir() {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	entries, err := os.ReadDir(dir)
	var names []string
	for _, entry := range entries {
		if entry.IsDir() {
			names = append(names, entry.Name())
		}
	}
	return names, err
}
