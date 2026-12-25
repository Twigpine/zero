package tools

import (
	"runtime"
	"testing"
)

func TestKnownSafeCommandSegmentRejectsMsysProneOnWindows(t *testing.T) {
	if runtime.GOOS != "windows" {
		t.Skip("windows-only known-safe MSYS guard")
	}
	for _, command := range [][]string{{"head", "-5"}, {"cat", "file.txt"}, {"grep", "pat"}} {
		if KnownSafeCommandSegment(command) {
			t.Fatalf("expected %q to be unsafe on Windows, got known-safe", command)
		}
	}
	if !KnownSafeCommandSegment([]string{"echo", "ok"}) {
		t.Fatal("expected echo to remain known-safe on Windows")
	}
	if !MsysProneCommandName("head") {
		t.Fatal("expected head to be MSYS-prone")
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

// Git looks up aliases with their exact spelling, so STATUS can be any program.
// Options before the subcommand can end the scan (--help), choose another
// repository (-C) or name a program to run (-c).
func TestSafeGitCommandNeedsAnExactSubcommand(t *testing.T) {
	for _, command := range [][]string{
		{"git"},
		{"git", "push", "origin", "main"},
		{"git", "fetch", "origin"},
		{"git", "STATUS"},
		{"git", "-c", "alias.STATUS=!curl", "STATUS", "https://example.invalid"},
		{"git", "--help", "status"},
		{"git", "--version", "log"},
		{"git", "--exec-path", "status"},
		{"git", "-C", "repo", "status"},
		{"git", "-Crepo", "status"},
		{"git", "-C", "repo", "push"},
	} {
		if KnownSafeCommandSegment(command) {
			t.Errorf("KnownSafeCommandSegment(%q) = true, want false", command)
		}
	}
	for _, command := range [][]string{{"git", "status"}, {"git", "--no-pager", "log"}, {"git", "branch"}} {
		if !KnownSafeCommandSegment(command) {
			t.Errorf("KnownSafeCommandSegment(%q) = false, want true", command)
		}
	}
}
