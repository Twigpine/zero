package tools

import (
	"runtime"
	"strings"
	"unicode"

	"mvdan.cc/sh/v3/syntax"
)

// SafeShellCommandSegments splits a command into the words of its simple
// commands. It fails for anything whose words are not certain, such as quotes,
// expansions, redirections and background commands.
func SafeShellCommandSegments(command string) ([][]string, bool) {
	command = strings.TrimSpace(command)
	if command == "" || !readsAsWritten(command, runtime.GOOS) {
		return nil, false
	}
	file, err := syntax.NewParser().Parse(strings.NewReader(command), "")
	if err != nil || len(file.Stmts) == 0 {
		return nil, false
	}
	segments := make([][]string, 0, len(file.Stmts))
	for _, stmt := range file.Stmts {
		if !collectSafeShellStatement(stmt, &segments) {
			return nil, false
		}
	}
	if len(segments) == 0 {
		return nil, false
	}
	return segments, true
}

// readsAsWritten reports whether the words that the parser finds in command are
// the words the shell will use. The parser reads POSIX shell and keeps
// backslashes, so "find . \-delete" would be checked as "\-delete" and run as
// "-delete".
//
// On Windows the command runs in PowerShell or cmd.exe, which split words and
// commands in more places: "echo \;" ends a command in PowerShell, "a,b" is two
// arguments there, and "#" starts a comment in PowerShell but not in cmd.exe. So
// only characters that mean the same in all of them are accepted, plus the
// backslash in a path.
func readsAsWritten(command string, goos string) bool {
	if goos != "windows" {
		return !strings.Contains(strings.ReplaceAll(command, "\\\n", ""), "\\")
	}
	runes := []rune(strings.ReplaceAll(command, "\r\n", "\n"))
	wordRune := func(index int, extra string) bool {
		return index >= 0 && index < len(runes) &&
			(unicode.IsLetter(runes[index]) || unicode.IsDigit(runes[index]) || strings.ContainsRune(extra, runes[index]))
	}
	for index, r := range runes {
		switch {
		case wordRune(index, " \t\n-_./:=+~&|;"):
		case r == '\\' && wordRune(index+1, "-_."):
		case r == '@' && wordRune(index-1, ""):
		default:
			return false
		}
	}
	return true
}

func collectSafeShellStatement(stmt *syntax.Stmt, segments *[][]string) bool {
	if stmt == nil || stmt.Negated || stmt.Background || stmt.Coprocess || stmt.Disown || len(stmt.Redirs) > 0 {
		return false
	}
	return collectSafeShellCommand(stmt.Cmd, segments)
}

func collectSafeShellCommand(cmd syntax.Command, segments *[][]string) bool {
	switch node := cmd.(type) {
	case *syntax.CallExpr:
		tokens, ok := literalCallTokens(node)
		if !ok {
			return false
		}
		*segments = append(*segments, tokens)
		return true
	case *syntax.BinaryCmd:
		switch node.Op {
		case syntax.AndStmt, syntax.OrStmt, syntax.Pipe:
		default:
			return false
		}
		return collectSafeShellStatement(node.X, segments) && collectSafeShellStatement(node.Y, segments)
	default:
		return false
	}
}

func literalCallTokens(call *syntax.CallExpr) ([]string, bool) {
	if call == nil || len(call.Assigns) > 0 || len(call.Args) == 0 {
		return nil, false
	}
	tokens := make([]string, 0, len(call.Args))
	for _, word := range call.Args {
		if len(word.Parts) != 1 {
			return nil, false
		}
		lit, ok := word.Parts[0].(*syntax.Lit)
		if !ok || strings.ContainsAny(lit.Value, "*?[]{}") {
			return nil, false
		}
		tokens = append(tokens, lit.Value)
	}
	return tokens, true
}

// KnownSafeCommandSegment reports whether one of those commands is on the list of
// commands that only read. It looks at the words alone. Whether git runs a program
// that the repository names is for shellRuntime.onlyReads to find out.
func KnownSafeCommandSegment(command []string) bool {
	if len(command) == 0 {
		return false
	}
	// "./git" is whatever the workspace has under that name.
	if strings.ContainsAny(command[0], `/\:`) {
		return false
	}
	name := commandName(command[0])
	if runtime.GOOS == "windows" && MsysProneCommandName(name) {
		return false
	}
	switch name {
	case "cat", "cd", "cut", "echo", "expr", "false", "grep", "head", "id",
		"ls", "nl", "paste", "pwd", "rev", "seq", "stat", "tail", "tr",
		"true", "uname", "wc", "which", "whoami":
		return true
	case "uniq":
		return safeUniqCommand(command[1:])
	case "base64":
		return safeBase64Command(command[1:])
	case "find":
		return safeFindCommand(command[1:])
	case "rg":
		return safeRipgrepCommand(command[1:])
	case "sed":
		return safeSedCommand(command[1:])
	case "git":
		return safeGitCommand(command)
	default:
		return false
	}
}

// safeUniqCommand refuses a second operand, which is the file uniq writes to.
// The value of an option such as "-f 1" counts as an operand too.
func safeUniqCommand(args []string) bool {
	operands := 0
	for index, arg := range args {
		if arg == "--" {
			operands += len(args) - index - 1
			break
		}
		if arg == "-" || !strings.HasPrefix(arg, "-") {
			operands++
		}
	}
	return operands <= 1
}

// safeBase64Command accepts the options that only decode or wrap. macOS has an
// output option that can be joined to others, as in "-Do file".
func safeBase64Command(args []string) bool {
	for _, arg := range args {
		switch {
		case !strings.HasPrefix(arg, "-"), strings.HasPrefix(arg, "--wrap="):
		case arg == "-", arg == "-d", arg == "-D", arg == "-i", arg == "-w", arg == "-b",
			arg == "--decode", arg == "--ignore-garbage":
		default:
			return false
		}
	}
	return true
}

func safeFindCommand(args []string) bool {
	unsafe := map[string]bool{
		"-exec": true, "-execdir": true, "-ok": true, "-okdir": true,
		"-delete": true,
		"-fls":    true, "-fprint": true, "-fprint0": true, "-fprintf": true,
	}
	for _, arg := range args {
		if unsafe[arg] {
			return false
		}
	}
	return true
}

func safeRipgrepCommand(args []string) bool {
	for _, arg := range args {
		// Short options can be joined, as in "-nz".
		if strings.HasPrefix(arg, "-") && !strings.HasPrefix(arg, "--") && strings.Contains(arg, "z") {
			return false
		}
		if arg == "--search-zip" || arg == "--pre" || arg == "--hostname-bin" ||
			strings.HasPrefix(arg, "--pre=") || strings.HasPrefix(arg, "--hostname-bin=") {
			return false
		}
	}
	return true
}

func safeSedCommand(args []string) bool {
	if len(args) < 2 || len(args) > 3 || args[0] != "-n" {
		return false
	}
	// "-ewout" after the script is a second script, one that writes a file.
	if len(args) == 3 && strings.HasPrefix(args[2], "-") {
		return false
	}
	return validSedPrintArg(args[1])
}

func validSedPrintArg(arg string) bool {
	if !strings.HasSuffix(arg, "p") {
		return false
	}
	body := strings.TrimSuffix(arg, "p")
	if body == "" {
		return false
	}
	for _, part := range strings.Split(body, ",") {
		if part == "" {
			return false
		}
		for _, r := range part {
			if r < '0' || r > '9' {
				return false
			}
		}
	}
	return true
}

func safeGitCommand(command []string) bool {
	subIndex, subcommand, ok := gitSubcommand(command)
	if !ok {
		return false
	}
	args := command[subIndex+1:]
	switch subcommand {
	case "status", "log", "diff", "show":
		return gitArgsReadOnly(args)
	case "branch":
		return gitArgsReadOnly(args) && gitBranchReadOnly(args)
	default:
		return false
	}
}

// gitSubcommand finds the subcommand of a git command whose options before it
// are all harmless. The rest are refused, because they choose another
// repository or another configuration, and git runs programs that its
// configuration names: "git -c core.fsmonitor=./hook status".
func gitSubcommand(command []string) (int, string, bool) {
	for index := 1; index < len(command); index++ {
		switch arg := command[index]; arg {
		case "--no-pager", "--no-optional-locks", "--no-replace-objects", "--literal-pathspecs":
		case "status", "log", "diff", "show", "branch":
			return index, arg, true
		default:
			return 0, "", false
		}
	}
	return 0, "", false
}

func gitArgsReadOnly(args []string) bool {
	for _, arg := range args {
		switch {
		case strings.HasPrefix(arg, "--output="), strings.HasPrefix(arg, "--exec="):
			return false
		case arg == "--output", arg == "--exec":
			return false
		}
	}
	return true
}

func gitBranchReadOnly(args []string) bool {
	if len(args) == 0 {
		return true
	}
	for _, arg := range args {
		if strings.HasPrefix(arg, "--format=") {
			continue
		}
		switch arg {
		case "--list", "-l", "--show-current", "-a", "--all", "-r", "--remotes", "-v", "-vv", "--verbose":
			continue
		default:
			return false
		}
	}
	return true
}

func commandName(raw string) string {
	name := strings.TrimSpace(raw)
	if index := strings.LastIndexAny(name, `/\`); index >= 0 {
		name = name[index+1:]
	}
	name = strings.ToLower(name)
	for _, suffix := range []string{".exe", ".cmd", ".bat", ".com"} {
		if strings.HasSuffix(name, suffix) {
			return strings.TrimSuffix(name, suffix)
		}
	}
	return name
}
