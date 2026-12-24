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
		if words[0] == "git" && !gitWordsOnlyRead(words, env) {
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
	return !slices.Contains(names, "git") || !hasGitConfigOfUser(workspaceRoot) && repositoryNamesNoProgram(dir)
}

// hasGitConfigOfUser reports whether the workspace has the files that git reads as the
// user's own config in the sandbox, where the workspace is the home folder. They can
// come with the repository and name any program.
func hasGitConfigOfUser(workspaceRoot string) bool {
	return slices.ContainsFunc(gitConfigsOfHome(workspaceRoot), func(file string) bool {
		_, err := os.Lstat(file)
		return !errors.Is(err, fs.ErrNotExist)
	})
}

func gitConfigsOfHome(home string) []string {
	return []string{filepath.Join(home, ".gitconfig"), filepath.Join(home, ".config", "git", "config")}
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
	case "GIT_ASKPASS", "GIT_CONFIG_NOSYSTEM", "GIT_EDITOR", "GIT_OPTIONAL_LOCKS", "GIT_PAGER", "GIT_SEQUENCE_EDITOR",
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

// harmlessGitOptions are the options of git status, log, diff and show that make git
// run no other program. It is a list of what is known to be harmless, because git
// has more of the other kind than anyone remembers: --help runs a viewer that the
// config names, --alternate-refs a command, and --submodule=diff another git in
// the folder of a submodule. An option that is missing here only costs time.
var harmlessGitOptions = regexp.MustCompile(`^(-[0-9]+|-[abcgimpqrstuvwzEFPRW]+|-u(no|normal|all)|-[nU][0-9]*|-[MCB][0-9%]*|-[SGL].*|--(` +
	strings.Join([]string{
		// what to show
		"cached|staged|merge-base|all|branches|tags|remotes|glob|exclude|max-count|skip|since|after|until|before",
		"author|committer|grep|all-match|invert-grep|regexp-ignore-case|fixed-strings|extended-regexp|perl-regexp",
		"merges|no-merges|first-parent|follow|left-right|left-only|right-only|cherry|cherry-pick|cherry-mark",
		"ancestry-path|full-history|simplify-by-decoration|boundary|no-walk|walk-reflogs|diff-filter|pickaxe-all|pickaxe-regex",
		"untracked-files|ignored|show-stash|ahead-behind|no-ahead-behind|ignore-submodules",
		// how to show it
		"oneline|graph|decorate|no-decorate|format|pretty|date|abbrev|no-abbrev|abbrev-commit|no-abbrev-commit|source|parents",
		"reverse|topo-order|date-order|author-date-order|notes|no-notes|mailmap|no-mailmap",
		"patch|no-patch|unified|raw|stat|shortstat|numstat|dirstat|summary|compact-summary|patch-with-stat|name-only|name-status",
		"color|no-color|color-words|word-diff|word-diff-regex|color-moved|no-color-moved|text|binary|full-index|cc",
		"ignore-all-space|ignore-space-change|ignore-space-at-eol|ignore-cr-at-eol|ignore-blank-lines",
		"minimal|patience|histogram|diff-algorithm|function-context|inter-hunk-context|relative|no-relative",
		"find-renames|find-copies|find-copies-harder|renames|no-renames|no-prefix|src-prefix|dst-prefix",
		"no-ext-diff|no-textconv|check|quiet|exit-code|short|branch|porcelain|long|verbose|column|no-column|null",
	}, "|") + `)(=.*)?)$`)

// gitSignatureFormat finds the parts of a format that ask about signatures, which
// another program checks. A sign or a space can stand after the percent sign.
var gitSignatureFormat = regexp.MustCompile(`%[-+ ]?(G|\(\*?signature)`)

// gitWordsOnlyRead reports whether a git command from the list of safe commands has
// only harmless options and cannot compare the inside of submodules.
func gitWordsOnlyRead(words []string, env []string) bool {
	index, subcommand, ok := gitSubcommand(words)
	if !ok {
		return false
	}
	// Only branch cannot show patches, and the list of safe commands names all its
	// options.
	if subcommand != "branch" && userComparesSubmodules(env) {
		return false
	}
	for _, word := range words[index+1:] {
		if word == "--" {
			break
		}
		if !strings.HasPrefix(word, "-") {
			continue
		}
		if subcommand != "branch" && !harmlessGitOptions.MatchString(word) {
			return false
		}
		if gitSignatureFormat.MatchString(word) {
			return false
		}
	}
	return true
}

// userComparesSubmodules reports whether the git config of the user or the machine can
// turn on diff.submodule=diff. An older commit can name a repository in the workspace as a
// submodule that neither the index nor .git knows, and git then runs in that
// folder, under its config. Included files are not read.
func userComparesSubmodules(env []string) bool {
	values := map[string]string{}
	for _, entry := range env {
		key, value, _ := strings.Cut(entry, "=")
		if runtime.GOOS == "windows" {
			key = strings.ToUpper(key)
		}
		values[key] = value
	}
	var files []string
	if skip := strings.ToLower(values["GIT_CONFIG_NOSYSTEM"]); skip != "1" && skip != "true" {
		files = gitConfigsOfMachine(values)
	}
	if folder := values["XDG_CONFIG_HOME"]; folder != "" {
		files = append(files, filepath.Join(folder, "git", "config"))
	}
	// Without HOME git looks for the other two on Windows.
	for _, home := range []string{values["HOME"], values["HOMEDRIVE"] + values["HOMEPATH"], values["USERPROFILE"]} {
		if home != "" {
			files = append(files, gitConfigsOfHome(home)...)
		}
	}
	for _, file := range files {
		config, err := os.ReadFile(file)
		if errors.Is(err, fs.ErrNotExist) {
			continue
		}
		config = bytes.ToLower(config)
		if err != nil || bytes.Contains(config, []byte("submodule")) || bytes.Contains(config, []byte("[include")) {
			return true
		}
	}
	return false
}

// gitConfigOfSystem is the config for all users on Linux and macOS.
var gitConfigOfSystem = "/etc/gitconfig"

// gitConfigsOfMachine returns where the config for all users of a machine can be. Linux
// and macOS have it in /etc and older versions on Windows in ProgramData. Others have
// it next to the folder of the git in PATH, one level up from "cmd" or "bin" and two
// from "mingw64\bin". The shell passes over a folder or a file that is no program, so
// the search ends at the first git that everyone can run. Looking through all of PATH
// would take longer than the comparison that this check saves.
func gitConfigsOfMachine(env map[string]string) []string {
	files := []string{gitConfigOfSystem}
	if runtime.GOOS == "windows" {
		files = []string{filepath.Join(env["PROGRAMDATA"], "Git", "config")}
	}
	for _, folder := range filepath.SplitList(env["PATH"]) {
		for _, name := range []string{"git", "git.exe"} {
			info, err := os.Stat(filepath.Join(folder, name))
			if err != nil {
				continue
			}
			files = append(files, filepath.Join(folder, "..", "etc", "gitconfig"), filepath.Join(folder, "..", "..", "etc", "gitconfig"))
			program := name == "git" && info.Mode().Perm()&0o111 == 0o111
			if runtime.GOOS == "windows" {
				program = name == "git.exe"
			}
			if program && info.Mode().IsRegular() {
				return files
			}
		}
	}
	return files
}

// harmlessGitConfig are the keys that git itself, the tools around it and people
// usually put into the config of a repository, by section. None of them makes a
// command from the list run a program. Many others do: the file system monitor,
// hooks, diff and merge drivers, filters, signature checks, included files.
var harmlessGitConfig = map[string][]string{
	"core": {"repositoryformatversion", "filemode", "bare", "logallrefupdates", "ignorecase", "symlinks",
		"precomposeunicode", "autocrlf", "eol", "safecrlf", "longpaths", "untrackedcache", "sparsecheckout", "sparsecheckoutcone"},
	// Makes git read config.worktree too, see repositoryNamesNoProgram.
	"extensions": {"worktreeconfig"},
	"remote":     {"url", "pushurl", "fetch", "tagopt", "prune", "gh-resolved"},
	"branch": {"remote", "merge", "rebase", "pushremote", "description", "vscode-merge-base", "gh-merge-base",
		"github-pr-owner-number"},
	"user":   {"name", "email", "signingkey"},
	"commit": {"gpgsign"},
	"pull":   {"rebase", "ff"},
	"push":   {"default", "autosetupremote", "followtags"},
	"fetch":  {"prune"},
	"rerere": {"enabled", "autoupdate"},
	"gc":     {"auto"},
	"http":   {"extraheader"},
	"lfs":    {"repositoryformatversion", "access", "locksverify"},
}

var (
	gitConfigSection = regexp.MustCompile(`^\[([A-Za-z]+)([ \t]+"([^"\\]|\\.)*")?\]$`)
	gitConfigKey     = regexp.MustCompile(`^([A-Za-z][A-Za-z0-9-]*)[ \t]*(=(.*[^\\])?)?$`)
)

// harmlessConfig reports whether a repository config has only harmless keys. It
// reads the usual layout, with one section or key on a line, and refuses the rest.
func harmlessConfig(config []byte) bool {
	var keys []string
	for line := range strings.SplitSeq(string(config), "\n") {
		line = strings.TrimSpace(line)
		if line == "" || line[0] == '#' || line[0] == ';' {
			continue
		}
		if section := gitConfigSection.FindStringSubmatch(line); section != nil {
			keys = harmlessGitConfig[strings.ToLower(section[1])]
			continue
		}
		key := gitConfigKey.FindStringSubmatch(line)
		if key == nil || !slices.Contains(keys, strings.ToLower(key[1])) {
			return false
		}
	}
	return true
}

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
	// Without these git does not take the folder and goes on to the one above. The dot
	// asks for the permission to go into them, as git does.
	for _, name := range []string{"objects", "refs"} {
		if _, err := os.Stat(filepath.Join(commonDir, name) + string(filepath.Separator) + "."); err != nil {
			return false
		}
	}
	config, err := os.ReadFile(filepath.Join(commonDir, "config"))
	if err != nil || !harmlessConfig(config) {
		return false
	}
	config, err = os.ReadFile(filepath.Join(gitDir, "config.worktree"))
	if !errors.Is(err, fs.ErrNotExist) && (err != nil || !harmlessConfig(config)) {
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

// gitHead is what a HEAD has to hold. With anything else git does not take the
// folder and goes on to the one above. It also takes a link to a ref, which only
// very old repositories have.
var gitHead = regexp.MustCompile(`^(ref:\s*refs/\S+|[0-9a-fA-F]{40}|[0-9a-fA-F]{64})\s*$`)

func validGitHead(path string) bool {
	info, err := os.Lstat(path)
	if err != nil || !info.Mode().IsRegular() {
		return false
	}
	head, err := os.ReadFile(path)
	return err == nil && gitHead.Match(head)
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
			return gitDir, validGitHead(filepath.Join(gitDir, "HEAD"))
		}
		if !errors.Is(err, fs.ErrNotExist) {
			return "", false
		}
		// git also takes a folder that is itself laid out like a .git folder. There HEAD
		// can be a link to a branch that does not exist yet.
		if _, err := os.Lstat(filepath.Join(dir, "HEAD")); !errors.Is(err, fs.ErrNotExist) {
			return "", false
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			return "", false
		}
		dir = parent
	}
}
