package tools

import (
	"fmt"
	"strings"
	"testing"
	"unicode/utf8"
)

func semanticTestBudget() outputBudget {
	return outputBudget{maxEstimatedTokens: 140, hardMaxBytes: 900}
}

func TestFileOutputPolicyKeepsCompleteHeadAndTailLines(t *testing.T) {
	lines := []string{"File: huge.go (500 lines)", "1 | package main"}
	for index := 2; index < 500; index++ {
		lines = append(lines, fmt.Sprintf("%d | value := %d", index, index))
	}
	lines = append(lines, "500 | // END_MARK")
	got := budgetSemanticOutput(strings.Join(lines, "\n"), outputCategoryFile, semanticTestBudget())
	if !got.truncated || !strings.Contains(got.text, "File: huge.go") || !strings.Contains(got.text, "END_MARK") {
		t.Fatalf("file policy lost boundaries: %#v", got)
	}
	if !utf8.ValidString(got.text) || strings.Contains(got.text, "value := 49\ufffd") {
		t.Fatalf("file policy produced invalid or split text: %q", got.text)
	}
}

func TestSearchOutputPolicyPreservesMultiFileCoverage(t *testing.T) {
	var lines []string
	for _, file := range []string{"a.go", "b.go", "c.go", "d.go"} {
		for line := 1; line <= 30; line++ {
			lines = append(lines, fmt.Sprintf("%s:%d: match value %d", file, line, line))
		}
	}
	lines = append(lines, "120 matches found")
	got := budgetSemanticOutput(strings.Join(lines, "\n"), outputCategorySearch, semanticTestBudget())
	for _, want := range []string{"a.go:", "b.go:", "c.go:", "d.go:", "120 matches"} {
		if !strings.Contains(got.text, want) {
			t.Fatalf("search policy missing %q:\n%s", want, got.text)
		}
	}
}

func TestSearchOutputPolicyPreservesWindowsPathCoverage(t *testing.T) {
	var lines []string
	for _, file := range []string{"a.go", "b.go", "c.go", "d.go"} {
		for line := 1; line <= 30; line++ {
			lines = append(lines, fmt.Sprintf(`C:\workspace\%s:%d: match value %d`, file, line, line))
		}
	}
	lines = append(lines, "120 matches found")
	got := budgetSemanticOutput(strings.Join(lines, "\n"), outputCategorySearch, semanticTestBudget())
	for _, want := range []string{`C:\workspace\a.go:`, `C:\workspace\b.go:`, `C:\workspace\c.go:`, `C:\workspace\d.go:`, "120 matches"} {
		if !strings.Contains(got.text, want) {
			t.Fatalf("search policy missing %q:\n%s", want, got.text)
		}
	}
}

func TestSearchResultFileIgnoresNumericMatchContent(t *testing.T) {
	tests := []struct {
		line string
		want string
	}{
		{line: `C:\workspace\a.go:12: error code:123: failed`, want: `C:\workspace\a.go`},
		{line: `/workspace/a.go:12: error code:123: failed`, want: `/workspace/a.go`},
		{line: `/workspace/name:with-colon.go:12: match`, want: `/workspace/name:with-colon.go`},
	}
	for _, test := range tests {
		if got := searchResultFile(test.line); got != test.want {
			t.Errorf("searchResultFile(%q) = %q, want %q", test.line, got, test.want)
		}
	}
}

func TestProcessOutputPolicyCollapsesRepetitiveLogsAndKeepsDiagnostics(t *testing.T) {
	input := "starting server\n" + strings.Repeat("polling...\n", 300) + "WARNING: queue slow\nERROR: request failed\nshutdown complete"
	got := budgetSemanticOutput(input, outputCategoryProcess, semanticTestBudget())
	for _, want := range []string{"starting server", "repeated", "WARNING", "ERROR", "shutdown complete"} {
		if !strings.Contains(got.text, want) {
			t.Fatalf("process policy missing %q:\n%s", want, got.text)
		}
	}
	if strings.Count(got.text, "polling...") > 1 {
		t.Fatalf("repetitive line was not collapsed:\n%s", got.text)
	}
}

func TestProcessOutputPolicyKeepsTheEndThenErrorsThenWarnings(t *testing.T) {
	numbered := func(format string, from, to int) string {
		var lines strings.Builder
		for index := from; index < to; index++ {
			fmt.Fprintf(&lines, format+"\n", index)
		}
		return lines.String()
	}
	const (
		warning  = "a.c:%d: warning: unused variable"
		failure  = "a.ts(%d,5): error TS2322: wrong type"
		progress = "compiling object %d"
	)
	errors := []string{
		"src/errors/b.c:7:1: error: unused variable 'x' [-Werror=unused-variable]",
		"cc1: all warnings being treated as errors",
		"src/errors/b.ts(7,5): error TS2322: Type 'warning' is not assignable",
		`C:\work\errors\b.cs(7,5): error CS1002: ; expected [C:\work\errors\app.csproj]`,
		"src/errors/b.go:7:2: assignment failed",
		"E   json.decoder.JSONDecodeError: Expecting value",
		"FAILED tests/test_warning.py::test_x - assert 1 == 2",
		"test_warning (tests.ParserTests) ... ERROR",
		"test_warn (tests.ParserTests) ... ERROR",
		"Done. PASS=8 WARN=1 ERROR=1 SKIP=0 TOTAL=10",
		`level=ERROR msg="request failed"`,
		"ParserTest > testWarning FAILED",
		"==== 5 passed, 1 warning, 1 error in 0.12s ====",
		"panic: runtime error: index out of range [5]",
		"make: *** [Makefile:3: build/errors/b.o] Error 1",
	}
	for _, line := range errors {
		if !isProcessErrorLine(strings.ToLower(line)) {
			t.Errorf("%q has not the rank of an error", line)
		}
	}
	errorsAmong := func(line string) string {
		return numbered("%d", 0, 10) + numbered(line, 0, 200) + strings.Join(errors, "\n") + "\n" + numbered("%d", 0, 16) + "exit_code: 1"
	}
	tests := []struct {
		name  string
		input string
		want  []string
	}{
		{"error among warnings", numbered(warning, 0, 100) + "b.c:7: error: undeclared\n" + numbered(warning, 100, 200) + "exit_code: 1",
			[]string{"a.c:0:", "b.c:7: error", "a.c:20:", "exit_code: 1"}},
		{"only errors", numbered(failure, 0, 200) + "200 problems found\nexit_code: 2",
			[]string{"a.ts(0,", "a.ts(20,", "200 problems found", "exit_code: 2"}},
		{"one warning in quiet output", numbered(progress, 0, 100) + "b.c:7: warning: unused\n" + numbered(progress, 100, 200) + "exit_code: 0",
			[]string{"object 0", "b.c:7: warning", "object 20", "exit_code: 0"}},
		{"one warning of a logger in quiet output", numbered(progress, 0, 100) + "level=WARN msg=\"low on disk\"\n" + numbered(progress, 100, 200) + "exit_code: 0",
			[]string{"object 0", "level=WARN", "object 20", "exit_code: 0"}},
		{"no room for all of the end", numbered("step %d "+strings.Repeat("x", 100), 0, 100) + "done: " + strings.Repeat("y", 100) + "\nexit_code: 0",
			[]string{"step 0 ", "done: ", "exit_code: 0"}},
		{"long lines at the start", numbered("%03d "+strings.Repeat("x", 191), 0, 100) + "\nsession_id: 1000\nUse write_stdin to poll.",
			[]string{"000 ", "session_id: 1000", "Use write_stdin"}},
		{"warnings in a folder with error in its name", errorsAmong("src/errors/a.c:%d:12: warning: unused variable"), errors},
		{"warnings in a file with error in its name", errorsAmong("error.c:%d:12: warning: unused variable"), errors},
		{"warnings that mention an error", errorsAmong("  %d:5  warning  Unexpected error handling  no-throw"), errors},
		{"warnings of Python", errorsAmong("a.py:%d: RemovedInDjango60Warning: errors='strict' is the default"), errors},
		{"warnings of Python with a word for an error in the class", errorsAmong("a.py:%d: FitFailedWarning: some fits had no score"), errors},
		{"warnings of a logger", errorsAmong(`level=WARN msg="request %d failed, retrying"`), errors},
		{"warnings of a logger, level in brackets", errorsAmong("[WARN] request %d failed, retrying"), errors},
		{"warnings of a logger, level before a comma", errorsAmong("level=WARN, msg=request %d failed"), errors},
		{"coloured warnings", errorsAmong("%d:5  \x1b[33mwarning\x1b[39m  Unexpected error handling"), errors},
		{"warnings of a Windows build", errorsAmong(`C:\work\errors\a.cs(%d,5): warning CS0168: unused [C:\work\errors\app.csproj]`), errors},
		{"commands with error in a path", errorsAmong(`cc -Ierrors/inc -c src\errors\a%d.c -o build/errors/a.o`), errors},
		{"few lines", "output:\n" + strings.Repeat("x", 2000) + "\nb.c:7: error: undeclared\nexit_code: 1",
			[]string{"output:", "b.c:7: error", "exit_code: 1"}},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			got := budgetSemanticOutput(test.input, outputCategoryProcess, outputBudget{maxEstimatedTokens: 500, hardMaxBytes: 2000})
			if len(got.text) > 2000 || got.reason != "semantic_process_budget" {
				t.Fatalf("bytes = %d, reason = %q", len(got.text), got.reason)
			}
			for _, want := range test.want {
				if !strings.Contains(got.text, want) {
					t.Errorf("%q is not in the output", want)
				}
			}
			requireOmissionMarksMatch(t, test.input, got.text)
		})
	}
}

// requireOmissionMarksMatch checks that the kept lines are in their original
// order and that every mark counts the lines left out at its place.
func requireOmissionMarksMatch(t *testing.T, original, retained string) {
	t.Helper()
	lines := strings.Split(original, "\n")
	position := 0
	for _, line := range strings.Split(retained, "\n") {
		omitted := 0
		if _, err := fmt.Sscanf(line, "[zero] ... %d section(s) omitted ...", &omitted); err == nil {
			position += omitted
			continue
		}
		if position >= len(lines) || lines[position] != line {
			t.Fatalf("%q is not line %d of the original", line, position)
		}
		position++
	}
	if position != len(lines) {
		t.Fatalf("kept and omitted lines add up to %d, want %d", position, len(lines))
	}
}

func TestTestOutputPolicyKeepsFailureAndFinalSummary(t *testing.T) {
	input := "=== RUN TestSuite\n" + strings.Repeat("ok progress\n", 300) +
		"--- FAIL: TestImportant (0.01s)\n    thing_test.go:42: expected 7, got 9\nFAIL\nexit status 1"
	got := budgetSemanticOutput(input, outputCategoryTest, semanticTestBudget())
	for _, want := range []string{"TestImportant", "expected 7", "FAIL", "exit status 1"} {
		if !strings.Contains(got.text, want) {
			t.Fatalf("test policy missing %q:\n%s", want, got.text)
		}
	}
}

func TestDiffOutputPolicyKeepsFilesAndCompleteHunks(t *testing.T) {
	var diff strings.Builder
	for file := 1; file <= 4; file++ {
		fmt.Fprintf(&diff, "diff --git a/f%d.go b/f%d.go\n--- a/f%d.go\n+++ b/f%d.go\n", file, file, file, file)
		for hunk := 1; hunk <= 8; hunk++ {
			fmt.Fprintf(&diff, "@@ -%d,2 +%d,2 @@\n-old%d_%d\n+new%d_%d\n", hunk, hunk, file, hunk, file, hunk)
		}
	}
	got := budgetSemanticOutput(diff.String(), outputCategoryDiff, outputBudget{maxEstimatedTokens: 220, hardMaxBytes: 1400})
	for file := 1; file <= 4; file++ {
		if !strings.Contains(got.text, fmt.Sprintf("diff --git a/f%d.go", file)) {
			t.Fatalf("diff policy lost file %d header:\n%s", file, got.text)
		}
	}
	for _, line := range strings.Split(got.text, "\n") {
		if strings.HasPrefix(line, "@@ ") {
			// Each retained hunk is an indivisible three-line unit.
			if !strings.Contains(got.text, line+"\n-old") {
				t.Fatalf("hunk header was sliced from its body: %q", line)
			}
		}
	}
}

func TestWorkerOutputPolicyKeepsStatusErrorsAndConclusion(t *testing.T) {
	input := "session_id: child_1\nstatus: error\n" + strings.Repeat("worker progress\n", 200) +
		"tools executed: grep, read_file\nchanged files: a.go, b.go\nerror: verification failed\nConclusion: fix the nil check before merging."
	got := budgetSemanticOutput(input, outputCategoryWorker, semanticTestBudget())
	for _, want := range []string{"session_id", "status: error", "tools executed", "changed files", "verification failed", "Conclusion"} {
		if !strings.Contains(got.text, want) {
			t.Fatalf("worker policy missing %q:\n%s", want, got.text)
		}
	}
}

func TestSemanticPoliciesAreDeterministic(t *testing.T) {
	input := "start\n" + strings.Repeat("tick\n", 500) + "ERROR: boom\nend"
	want := budgetSemanticOutput(input, outputCategoryProcess, semanticTestBudget())
	for iteration := 0; iteration < 20; iteration++ {
		if got := budgetSemanticOutput(input, outputCategoryProcess, semanticTestBudget()); got != want {
			t.Fatalf("iteration %d differs:\n got %#v\nwant %#v", iteration, got, want)
		}
	}
}
