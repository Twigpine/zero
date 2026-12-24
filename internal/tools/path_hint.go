package tools

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
)

// looksLikePosixAbsolutePath reports whether p has the shape of an absolute
// POSIX path: a single leading "/". Windows treats both "/" and "\" as
// separators, so two leading separators in any combination (//server/share,
// /\server/share, /\?\C:...) are UNC or device-style paths, and a drive-letter
// path is Windows-absolute, so none of them is a POSIX path the model
// hallucinated. Shape-only: it never consults GOOS or the filesystem.
func looksLikePosixAbsolutePath(p string) bool {
	if !strings.HasPrefix(p, "/") {
		return false
	}
	return len(p) < 2 || (p[1] != '/' && p[1] != '\\')
}

// annotateMissingPosixPathError appends a Windows-only hint to a read-path
// resolution error. On Windows a leading-slash POSIX path is not absolute
// (filepath.IsAbs is false without a volume name), so it is joined under the
// workspace root and a miss surfaces as a raw OS-level error; the hint names
// the host OS and the workspace root so the model stops retrying the same
// shape. The error is wrapped with %w so errors.Is/errors.As keep working.
//
// It returns err unchanged unless the host is Windows, requestedPath looks
// like an absolute POSIX path, and err reports a missing path. It never
// changes which path is resolved or opened.
func annotateMissingPosixPathError(goos string, workspaceRoot string, requestedPath string, err error) error {
	if err == nil || goos != "windows" || !looksLikePosixAbsolutePath(requestedPath) || !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	// Manual quotes rather than %q: %q escapes the backslashes in a Windows
	// workspace root, which makes the suggestion harder to use verbatim.
	hint := "[zero] path hint: this host is Windows, so the POSIX path was resolved under the workspace root \"" +
		workspaceRoot + "\" and does not exist there.\n" +
		"Suggestion: use a workspace-relative path such as \"internal/tools/workspace.go\", or a Windows absolute path under that workspace root."
	return fmt.Errorf("%w\n%s", err, hint)
}

var errJunctionNotFollowed = errors.New("junctions are not followed")

// explainJunction replaces err when path leads through a Windows junction. Such a
// path cannot be resolved: filepath.EvalSymlinks returns a path that ends in a
// junction unchanged, and below one it fails as if the path did not exist. The
// tools therefore cannot tell whether it stays in root and do not follow it.
func explainJunction(root string, path string, err error) error {
	link, target := firstLink(path)
	// Lstat reports a junction as irregular and not as a symlink.
	if info, statErr := os.Lstat(link); statErr != nil || info.Mode()&os.ModeIrregular == 0 {
		return err
	}
	return junctionError(nameBelow(root, link), target, filepath.Join(target, path[len(link):]))
}

// firstLink returns the first link on the way to path and where it leads. It does
// not look behind that link, which may lead out of the workspace.
func firstLink(path string) (link string, target string) {
	if parent := filepath.Dir(path); parent != path {
		if link, target = firstLink(parent); link != "" {
			return link, target
		}
	}
	target, err := os.Readlink(path)
	if err != nil {
		return "", ""
	}
	return path, target
}

// junctionError names the path without the junction, which goes through all
// checks when it is requested. For the workspace itself, or a folder added to it,
// that path is always outside.
func junctionError(junction string, target string, resolved string) error {
	return fmt.Errorf("%s is a Windows junction to %s, and %w. Use %s instead. If that is outside the workspace, the user has to allow it first, for example with --add-dir", junction, target, errJunctionNotFollowed, resolved)
}

// notFolderError says why a resolved path that was requested as a folder has
// nothing to list or to search. The only link that is left in it is a junction at
// its end. name is the path as the tools report it.
func notFolderError(path string, name string) error {
	if name == "." {
		name = path
	}
	if target, err := os.Readlink(path); err == nil {
		return junctionError(name, target, target)
	}
	return fmt.Errorf("%s is not a folder", name)
}

// leftOutError answers a request for files that shouldSkipWorkspaceFile leaves out.
func leftOutError(tool string, files string) error {
	return fmt.Errorf("%s was not searched, because %s leaves out files with this name or extension", files, tool)
}

// nameBelow returns path relative to root when it is below it.
func nameBelow(root string, path string) string {
	relative, err := filepath.Rel(root, path)
	if err != nil || relative == "." || !filepath.IsLocal(relative) {
		return path
	}
	return filepath.ToSlash(relative)
}
