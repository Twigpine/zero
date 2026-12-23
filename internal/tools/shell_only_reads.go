package tools

import (
	"bytes"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strings"
)

// onlyReads reports whether command, run by this shell in dir with env, is
// certain to change no file and to run no program that the workspace names. The
// workspace is not compared before and after such a command.
//
// The list of safe commands decides about the words. The rest is about what the
// shell and git make of them here. Programs that the user has set up for
// themselves, such as a git-lfs filter in their own git config, are not looked
// at. In every doubtful case the answer is no, which costs time and nothing else.
func (shell shellRuntime) onlyReads(command string, workspaceRoot string, dir string, env []string) bool {
	segments, ok := SafeShellCommandSegments(command)
	if !ok {
		return false
	}
	// cmd.exe hands everything after a ";" to the command before it, so
	// "rg x ; echo --pre=hook" makes rg run a program.
	if shell.Kind == shellKindCmd && strings.ContainsAny(command, ";\n") {
		return false
	}
	var names []string
	for _, words := range segments {
		// After a cd the rest runs in a folder that is not checked here.
		if !KnownSafeCommandSegment(words) || words[0] != commandName(words[0]) || words[0] == "cd" {
			return false
		}
		names = append(names, words[0])
	}
	if !environmentOnlyReads(names, workspaceRoot, dir, env) {
		return false
	}
	if shell.Kind == shellKindCmd && folderHasProgram(dir, names) {
		return false
	}
	return !slices.Contains(names, "git") || repositoryNamesNoProgram(dir)
}

// callCapabilities returns the capabilities of one shell call. A command that is
// certain to only read can run next to other reads. Anything but a plain command
// in the workspace itself keeps the static capabilities.
func (shell shellRuntime) callCapabilities(static ToolCapabilities, command string, workspaceRoot string, folder string, args map[string]any) ToolCapabilities {
	permissions, err := sandboxPermissionsArg(args)
	if err != nil || permissions != SandboxPermissionsUseDefault || args["additional_permissions"] != nil {
		return static
	}
	if folder != "." && filepath.Clean(folder) != workspaceRoot {
		return static
	}
	if !shell.onlyReads(command, workspaceRoot, workspaceRoot, os.Environ()) {
		return static
	}
	return ToolCapabilities{Effect: EffectReadOnly, ThreadSafe: true}
}

// environmentOnlyReads refuses variables that make one of the named programs
// write a file or start another program, and a PATH that finds programs in the
// workspace. Links in PATH are not followed: that takes far longer than the rest
// of the check on Windows.
func environmentOnlyReads(names []string, workspaceRoot string, dir string, env []string) bool {
	for _, entry := range env {
		key, value, _ := strings.Cut(entry, "=")
		if runtime.GOOS == "windows" {
			key = strings.ToUpper(key)
		}
		switch {
		case key == "PATH":
			// An empty entry is the current folder, but not on Windows.
			if value == "" {
				return false
			}
			for _, folder := range filepath.SplitList(value) {
				if folder == "" && runtime.GOOS == "windows" {
					continue
				}
				if !filepath.IsAbs(folder) || pathIsWithin(workspaceRoot, folder) || pathIsWithin(dir, folder) {
					return false
				}
			}
		case value == "":
		case key == "RIPGREP_CONFIG_PATH":
			if slices.Contains(names, "rg") {
				return false
			}
		case strings.HasPrefix(key, "GIT_"):
			if slices.Contains(names, "git") && !harmlessGitVariable(key) {
				return false
			}
		case strings.HasPrefix(key, "BASH_FUNC_"):
			// A function that bash exports, which replaces the program where sh is bash.
			name := strings.TrimRight(strings.TrimPrefix(key, "BASH_FUNC_"), "%()")
			if slices.Contains(names, name) {
				return false
			}
		}
	}
	return true
}

func harmlessGitVariable(key string) bool {
	switch key {
	case "GIT_ASKPASS", "GIT_EDITOR", "GIT_OPTIONAL_LOCKS", "GIT_PAGER", "GIT_SEQUENCE_EDITOR",
		"GIT_SSH", "GIT_SSH_COMMAND", "GIT_TERMINAL_PROMPT":
		return true
	}
	return strings.HasPrefix(key, "GIT_AUTHOR_") || strings.HasPrefix(key, "GIT_COMMITTER_")
}

func pathIsWithin(root string, path string) bool {
	relative, err := filepath.Rel(root, path)
	return err == nil && (relative == "." || filepath.IsLocal(relative))
}

// folderHasProgram reports whether dir has a file with one of the names, with
// any extension. cmd.exe looks there before it looks in PATH.
func folderHasProgram(dir string, names []string) bool {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return true
	}
	return slices.ContainsFunc(entries, func(entry os.DirEntry) bool {
		stem, _, _ := strings.Cut(strings.ToLower(entry.Name()), ".")
		return slices.Contains(names, stem)
	})
}

// repositoryProgramConfig finds the git config keys and sections that can make a
// command from the list run a program: the file system monitor, hooks, diff
// drivers, filters, merge drivers ("git show --remerge-diff" merges again),
// signature checks, and the transport that fetches objects a partial clone
// lacks. Included files and the config of a single checkout can hold any of
// them. A key can follow its section on the same line, and values that look like
// a key only cost time.
var repositoryProgramConfig = regexp.MustCompile(`(?i)\[\s*(filter|include)|` +
	`(^|[\n\]])[\s\x{feff}]*(fsmonitor|hookspath|external|textconv|command|clean|driver|program|promisor|partialclone|worktreeconfig)\b`)

// gitlinkMode is how the index stores the mode of a submodule, 0160000. git
// status and git diff run git in every submodule, under that repository's own
// config.
var gitlinkMode = []byte{0x00, 0x00, 0xe0, 0x00}

// repositoryNamesNoProgram reports whether the repository that git finds from dir
// is certain not to name a program for git to run. It reads the files itself:
// asking git takes a process, which in a small workspace costs more than the
// comparison it would save.
func repositoryNamesNoProgram(dir string) bool {
	gitDir, ok := repositoryFolder(dir)
	if !ok {
		return false
	}
	commonDir := gitDir
	switch link, err := os.ReadFile(filepath.Join(gitDir, "commondir")); {
	case err == nil:
		commonDir = strings.TrimSpace(string(link))
		if !filepath.IsAbs(commonDir) {
			commonDir = filepath.Join(gitDir, commonDir)
		}
	case !errors.Is(err, fs.ErrNotExist):
		return false
	}
	// Without these git does not take the folder and goes on to the one above.
	for _, name := range []string{"objects", "refs"} {
		if _, err := os.Stat(filepath.Join(commonDir, name)); err != nil {
			return false
		}
	}
	config, err := os.ReadFile(filepath.Join(commonDir, "config"))
	if err != nil || repositoryProgramConfig.Match(config) {
		return false
	}
	// The only hook these commands can run: git status and git diff write the
	// index when they have refreshed it.
	for _, name := range []string{"post-index-change", "post-index-change.exe"} {
		if _, err := os.Lstat(filepath.Join(commonDir, "hooks", name)); !errors.Is(err, fs.ErrNotExist) {
			return false
		}
	}
	// The submodules that were set up here are in "modules". With one that only an
	// older commit has, "git show --submodule=diff" still runs git in its folder.
	// A split index keeps most of its entries in a second file.
	entries, err := os.ReadDir(gitDir)
	if err != nil || slices.ContainsFunc(entries, func(entry os.DirEntry) bool {
		return entry.Name() == "modules" || strings.HasPrefix(entry.Name(), "sharedindex.")
	}) {
		return false
	}
	index, err := os.ReadFile(filepath.Join(gitDir, "index"))
	if err != nil {
		return errors.Is(err, fs.ErrNotExist)
	}
	return !bytes.Contains(index, gitlinkMode)
}

// repositoryFolder finds the .git folder for dir the way git does.
func repositoryFolder(dir string) (string, bool) {
	dir, err := filepath.EvalSymlinks(dir)
	if err != nil {
		return "", false
	}
	for {
		gitDir := filepath.Join(dir, ".git")
		info, err := os.Stat(gitDir)
		if err == nil && !info.IsDir() {
			data, readErr := os.ReadFile(gitDir)
			target, isLink := strings.CutPrefix(string(data), "gitdir: ")
			if readErr != nil || !isLink {
				return "", false
			}
			gitDir = strings.TrimSpace(target)
			if !filepath.IsAbs(gitDir) {
				gitDir = filepath.Join(dir, gitDir)
			}
		}
		if err == nil {
			_, err = os.Stat(filepath.Join(gitDir, "HEAD"))
			return gitDir, err == nil
		}
		if !errors.Is(err, fs.ErrNotExist) {
			return "", false
		}
		// git also takes a folder that is itself laid out like a .git folder.
		if _, err := os.Stat(filepath.Join(dir, "HEAD")); !errors.Is(err, fs.ErrNotExist) {
			return "", false
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			return "", false
		}
		dir = parent
	}
}
