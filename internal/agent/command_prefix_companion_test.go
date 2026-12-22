package agent

import (
	"runtime"
	"testing"

	"github.com/Twigpine/zero/internal/sandbox"
)

// runsWithApprovedPrefix reports whether "ps aux && command" runs on the
// strength of an approval for "ps aux" alone. Such a command can run outside
// the sandbox, so nothing that writes a file or starts a program may ride along.
func runsWithApprovedPrefix(t *testing.T, command string) bool {
	t.Helper()
	engine := sandbox.NewEngine(sandbox.EngineOptions{WorkspaceRoot: t.TempDir()})
	engine.GrantCommandPrefixForSession("bash", []string{"ps", "aux"})
	_, ok, _ := matchCommandPrefix("bash", map[string]any{"command": "ps aux && " + command}, Options{Sandbox: engine})
	return ok
}

func TestApprovedPrefixDoesNotCoverCommandsThatWriteOrRunPrograms(t *testing.T) {
	commands := []string{
		`echo ok \; rm -r dir`,
		"uniq in out",
		"uniq -c in out",
		"uniq - out",
		"uniq -- in -out",
		"./git status",
		"bin/ls",
		"/tmp/cat file",
		"git -c diff.external=./hook diff",
		"git -c core.fsmonitor=./hook status",
		"git --config-env=core.fsmonitor=HOOK status",
		"git --config-env core.fsmonitor=HOOK status",
		"git --exec-path=./bin status",
		"git --git-dir=other/.git status",
		"git --git-dir other/.git status",
		"git --work-tree=other status",
		"git -C other status",
		"rg -z needle",
		"rg -nz needle",
		"sed -n 1p -ewout",
		"sed -n 1p -i",
		"base64 -Do out",
		"base64 -oout",
		"base64 --output=out",
	}
	if runtime.GOOS != "windows" {
		// On Windows a backslash is part of the word, so these are other options.
		commands = append(commands, `find . \-delete`, `find . -de\lete`, `git diff \--output=out`)
	}
	for _, command := range commands {
		if runsWithApprovedPrefix(t, command) {
			t.Errorf("%q ran on the approval of another command", command)
		}
	}
}

func TestApprovedPrefixStillCoversReadOnlyCommands(t *testing.T) {
	commands := []string{
		"echo ok",
		"cd internal/agent",
		"git status --short",
		"git --no-pager log -5 --oneline",
		"git diff HEAD~1 -- internal/agent/loop.go",
		"git show origin/main:go.mod",
		"git branch --show-current",
		"rg -n needle internal",
	}
	if runtime.GOOS != "windows" {
		// These names are not trusted on Windows, where they are MSYS programs.
		commands = append(commands,
			"uniq", "uniq -c in", "sed -n 1,5p file", "base64 -d file", "base64 --wrap=0 file",
			"find . -type f -name file", "wc -l file", "echo one \\\n  two",
		)
	}
	for _, command := range commands {
		if !runsWithApprovedPrefix(t, command) {
			t.Errorf("%q no longer runs along with an approved command", command)
		}
	}
}

func TestReadsAsWritten(t *testing.T) {
	for _, testCase := range []struct {
		goos, command string
		want          bool
	}{
		{"linux", "go test ./... && git status", true},
		{"linux", "go test \\\n  ./...", true},
		{"linux", `find . \-delete`, false},
		{"linux", "echo \\\\\n", false},
		{"windows", "go test ./... && git status | rg -n a_b; echo user@host", true},
		{"windows", "go test ./...\r\ngit status", true},
		{"windows", `cd C:\src\zero && type docs\größe.md`, true},
		{"windows", `echo \; New-Item made`, false},
		{"windows", "echo a \\\nNew-Item made", false},
		{"windows", "echo a \\\r\nNew-Item made", false},
		{"windows", "echo a\rNew-Item made", false},
		{"windows", "git diff a,--output=out", false},
		{"windows", "git diff --stat\u00a0--output=out", false},
		{"windows", "echo a # & del file", false},
		{"windows", "echo %PATH%", false},
		{"windows", "echo ^a", false},
		{"windows", "echo @args", false},
	} {
		if got := readsAsWritten(testCase.command, testCase.goos); got != testCase.want {
			t.Errorf("readsAsWritten(%q, %s) = %v, want %v", testCase.command, testCase.goos, got, testCase.want)
		}
	}
}
