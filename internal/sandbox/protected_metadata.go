package sandbox

import (
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"unicode"
)

// pathTouchesProtectedMetadata reports whether path lies in one of the
// protectedMetadataNames folders directly below a writable root. The same folder
// can be reached under more than one name, so a path that does not spell it out
// is compared with the folders it really opens.
func pathTouchesProtectedMetadata(scope *Scope, workspaceRoot string, path string) bool {
	if path == "" {
		return false
	}
	var roots []string
	if scope != nil {
		roots = scope.Roots()
	} else {
		roots = []string{normalizeWorkspaceRootBestEffort(workspaceRoot)}
	}
	if !filepath.IsAbs(path) {
		// The tools join every other path to the workspace root, including one
		// with a leading slash on Windows and one that leaves and comes back.
		path = filepath.Join(roots[0], path)
	}
	path = filepath.Clean(path)
	for _, root := range roots {
		relative, err := filepath.Rel(root, path)
		if err != nil || root == "" {
			continue
		}
		first, _, _ := strings.Cut(relative, string(filepath.Separator))
		if namesProtectedMetadata(runtime.GOOS, root, first) {
			return true
		}
	}
	folder, child := existingFolder(path)
	for index, root := range roots {
		protected, inside := opensProtectedMetadata(root, folder, child)
		if protected {
			return true
		}
		if inside && index == 0 {
			// An ordinary write in the workspace ends here.
			return false
		}
	}
	return false
}

// existingFolder splits path into the deepest part that exists, at the place it
// really lives, and the name directly below that part.
func existingFolder(path string) (string, string) {
	child := ""
	for {
		if _, err := os.Lstat(path); err == nil {
			break
		}
		parent := filepath.Dir(path)
		if parent == path {
			break
		}
		path, child = parent, filepath.Base(path)
	}
	if resolved, err := PhysicalPath(path); err == nil {
		path = resolved
	}
	return path, child
}

// opensProtectedMetadata climbs from folder to root and compares each folder on
// the way with the protected folders of root. It looks at the folders themselves,
// not at their names, which covers links, Windows short names, another spelling
// of root, and letter case on a mount that ignores it. child is the name below
// folder. inside reports whether folder is root or lies below it.
func opensProtectedMetadata(root string, folder string, child string) (protected bool, inside bool) {
	rootInfo, err := os.Stat(root)
	if err != nil {
		return false, false
	}
	var folders []os.FileInfo
	for _, name := range protectedMetadataNames {
		if info, err := os.Stat(filepath.Join(root, name)); err == nil {
			folders = append(folders, info)
		}
	}
	for {
		if info, err := os.Stat(folder); err == nil {
			for _, candidate := range folders {
				if os.SameFile(info, candidate) {
					return true, true
				}
			}
			if os.SameFile(info, rootInfo) {
				return namesProtectedMetadata(runtime.GOOS, root, child), true
			}
		}
		parent := filepath.Dir(folder)
		if parent == folder {
			return false, false
		}
		folder, child = parent, filepath.Base(folder)
	}
}

// namesProtectedMetadata reports whether name, directly below root, is a
// protected folder or would become one. Windows and macOS ignore letter case and
// some extra characters, so a similar name is enough there. On other systems a
// similar name is a different folder, unless the file system below root ignores
// letter case, as a Windows drive mounted in WSL does.
func namesProtectedMetadata(goos string, root string, name string) bool {
	for _, protected := range protectedMetadataNames {
		if name == protected {
			return true
		}
		if strings.EqualFold(simplifiedFolderName(name), protected) {
			return goos == "windows" || goos == "darwin" || ignoresLetterCase(root)
		}
	}
	return false
}

// simplifiedFolderName drops what a file system may ignore in a name: trailing
// dots and spaces and a stream suffix on Windows, invisible characters on older
// macOS volumes.
func simplifiedFolderName(name string) string {
	name, _, _ = strings.Cut(name, ":")
	name = strings.Map(func(r rune) rune {
		if unicode.Is(unicode.Cf, r) {
			return -1
		}
		return r
	}, name)
	return strings.TrimRight(name, ". ")
}

// ignoresLetterCase asks the file system whether dir finds one of its entries
// under the opposite letter case. A folder without a usable entry is judged by its
// own name in the folder above.
func ignoresLetterCase(dir string) bool {
	entries, _ := os.ReadDir(dir)
	for _, entry := range entries {
		if same, known := sameInOtherCase(dir, entry.Name()); known {
			return same
		}
	}
	for parent := filepath.Dir(dir); parent != dir; dir, parent = parent, filepath.Dir(parent) {
		if same, known := sameInOtherCase(parent, filepath.Base(dir)); known {
			return same
		}
	}
	return false
}

func sameInOtherCase(dir string, name string) (same bool, known bool) {
	other := strings.Map(func(r rune) rune {
		if ('a' <= r && r <= 'z') || ('A' <= r && r <= 'Z') {
			return r ^ ('a' - 'A')
		}
		return r
	}, name)
	info, err := os.Lstat(filepath.Join(dir, name))
	if other == name || err != nil {
		return false, false
	}
	otherInfo, err := os.Lstat(filepath.Join(dir, other))
	return err == nil && os.SameFile(info, otherInfo), true
}
