package tools

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func runEdit(t *testing.T, dir, initial string, args map[string]any) (Result, string) {
	t.Helper()
	path := filepath.Join(dir, "target.txt")
	if err := os.WriteFile(path, []byte(initial), 0o644); err != nil {
		t.Fatal(err)
	}
	if args["path"] == nil {
		args["path"] = "target.txt"
	}
	result := NewScopedEditFileTool(dir, nil).Run(context.Background(), args)
	after, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return result, string(after)
}

func TestEditExactMatchStillPreferred(t *testing.T) {
	// The fast path must keep byte-exact semantics: an exact match wins even
	// when fuzzy strategies would also find candidates elsewhere.
	result, after := runEdit(t, t.TempDir(), "alpha\nbeta\ngamma\n", map[string]any{
		"old_string": "beta",
		"new_string": "delta",
	})
	if result.Status != StatusOK {
		t.Fatalf("expected ok, got %q", result.Output)
	}
	if after != "alpha\ndelta\ngamma\n" {
		t.Fatalf("unexpected content: %q", after)
	}
}

func TestEditFuzzyLineTrimmed(t *testing.T) {
	// Model reproduced the lines without the file's leading indentation; the
	// line-trimmed strategy must find the real indented span and preserve the
	// file's own indentation on the replaced region boundary.
	initial := "func a() {\n\tx := 1\n\treturn x\n}\n"
	result, after := runEdit(t, t.TempDir(), initial, map[string]any{
		"old_string": "x := 1\nreturn x",
		"new_string": "y := 2\nreturn y",
	})
	if result.Status != StatusOK {
		t.Fatalf("expected ok, got %q", result.Output)
	}
	// new_string was written at old_string's outdented shape; the span's
	// indentation must be re-applied so the file keeps its tabs.
	if !strings.Contains(after, "\ty := 2\n\treturn y\n}") {
		t.Fatalf("unexpected content: %q", after)
	}
	if strings.Contains(after, "x := 1") {
		t.Fatalf("old span survived: %q", after)
	}
}

func TestEditFuzzyWhitespaceNormalizedSingleLine(t *testing.T) {
	// Whitespace runs collapsed: "x  :=   1" in the file, single spaces from
	// the model.
	initial := "start\nx  :=   1\nend\n"
	result, after := runEdit(t, t.TempDir(), initial, map[string]any{
		"old_string": "x := 1",
		"new_string": "x := 2",
	})
	if result.Status != StatusOK {
		t.Fatalf("expected ok, got %q", result.Output)
	}
	if !strings.Contains(after, "x := 2") || strings.Contains(after, ":=   1") {
		t.Fatalf("unexpected content: %q", after)
	}
}

func TestEditFuzzyRejectsInteriorDrift(t *testing.T) {
	initial := "func a() {\n\tx := 1\n\ty := 2\n\tz := 3\n\treturn\n}\n"
	find := "func a() {\n\tx := 1\n\ty := 99\n\tz := 3\n\treturn\n}"
	result, after := runEdit(t, t.TempDir(), initial, map[string]any{
		"old_string": find,
		"new_string": "func a() {}",
	})
	if result.Status != StatusError || !strings.Contains(result.Output, "Could not find the exact string") {
		t.Fatalf("expected exact-match error, got %q", result.Output)
	}
	if after != initial {
		t.Fatalf("file must be unchanged, got %q", after)
	}
}

func TestEditFuzzyIndentationFlexible(t *testing.T) {
	// The whole block sits one nesting level deeper in the file than in the
	// model's old_string, with interior relative indentation preserved.
	initial := "if ok {\n\t\tfor i := range xs {\n\t\t\tsum += xs[i]\n\t\t}\n}\n"
	result, after := runEdit(t, t.TempDir(), initial, map[string]any{
		"old_string": "for i := range xs {\n\tsum += xs[i]\n}",
		"new_string": "sum += total(xs)",
	})
	if result.Status != StatusOK {
		t.Fatalf("expected ok, got %q", result.Output)
	}
	// The replacement lands at the span's real depth (two tabs), not at
	// old_string's outdented depth.
	if !strings.Contains(after, "\t\tsum += total(xs)") || strings.Contains(after, "range xs") {
		t.Fatalf("unexpected content: %q", after)
	}
}

func TestEditFuzzyCRLFLineTrimmedPreservesCarriageReturns(t *testing.T) {
	// CRLF file + a multi-line outdented old_string: the resolved span carries
	// tabs and trailing CRs; the replacement must inherit both so the file's
	// CRLF pairs and indentation survive the edit.
	initial := "func a() {\r\n\tx := 1\r\n\treturn x\r\n}\r\n"
	result, after := runEdit(t, t.TempDir(), initial, map[string]any{
		"old_string": "x := 1\nreturn x",
		"new_string": "y := 2\nreturn y",
	})
	if result.Status != StatusOK {
		t.Fatalf("expected ok, got %q", result.Output)
	}
	if !strings.Contains(after, "\ty := 2\r\n\treturn y\r\n}") {
		t.Fatalf("unexpected content: %q", after)
	}
	if strings.Contains(after, "\n\treturn y\n") {
		t.Fatalf("bare LF introduced into CRLF file: %q", after)
	}
}

func TestUniformIndentDelta(t *testing.T) {
	cases := []struct {
		span, find string
		want       string
		ok         bool
	}{
		{"\tx := 1\n\treturn x", "x := 1\nreturn x", "\t", true},
		{"\t\tfor {\n\t\t\tgo()\n\t\t}", "for {\n\tgo()\n}", "\t\t", true},
		{"x := 1", "x := 1", "", true},                          // no shift needed
		{"\tx := 1\n  return x", "x := 1\nreturn x", "", false}, // mixed delta
		{"\ta\n\tb\n\tc", "a\nb", "", false},                    // line-count mismatch
		{"  a", "\ta", "", false},                               // find indent not a suffix
	}
	for _, c := range cases {
		got, ok := uniformIndentDelta(c.span, c.find)
		if ok != c.ok || (ok && got != c.want) {
			t.Errorf("uniformIndentDelta(%q, %q) = %q,%v want %q,%v", c.span, c.find, got, ok, c.want, c.ok)
		}
	}
}

func TestAdaptReplacementLeavesNonUniformSpansAlone(t *testing.T) {
	// A non-uniform span has no safe indentation delta, so the replacement must
	// pass through untouched.
	span := "\tfunc h() {\n\t\t// drifted comment\n\t}"
	find := "func h() {\n// different comment\n}"
	if got := adaptReplacementToSpan(span, find, "replacement()"); got != "replacement()" {
		t.Fatalf("non-uniform span must not re-indent: %q", got)
	}
}

func TestEditFuzzyEscapeNormalized(t *testing.T) {
	// Model reproduced the line as it would appear inside a quoted string
	// literal, with escaped quotes.
	initial := "console.log(\"hello world\")\n"
	result, after := runEdit(t, t.TempDir(), initial, map[string]any{
		"old_string": `console.log(\"hello world\")`,
		"new_string": `console.log("goodbye")`,
	})
	if result.Status != StatusOK {
		t.Fatalf("expected ok, got %q", result.Output)
	}
	if !strings.Contains(after, `console.log("goodbye")`) {
		t.Fatalf("unexpected content: %q", after)
	}
}

func TestEditFuzzyTrimmedBoundary(t *testing.T) {
	// Stray whitespace around an otherwise-exact old_string; "  two  " is not a
	// substring of the file, so only the fuzzy cascade can resolve it.
	initial := "one\ntwo\nthree\n"
	result, after := runEdit(t, t.TempDir(), initial, map[string]any{
		"old_string": "  two  ",
		"new_string": "2",
	})
	if result.Status != StatusOK {
		t.Fatalf("expected ok, got %q", result.Output)
	}
	if after != "one\n2\nthree\n" {
		t.Fatalf("unexpected content: %q", after)
	}
}

func TestTrimmedBoundaryReplacerYieldsTrimmedSpan(t *testing.T) {
	candidates := trimmedBoundaryReplacer("one\ntwo\nthree\n", "\ntwo\n")
	if len(candidates) == 0 || candidates[0] != "two" {
		t.Fatalf("expected trimmed candidate \"two\", got %v", candidates)
	}
	if trimmedBoundaryReplacer("anything", "already-trimmed") != nil {
		t.Fatal("already-trimmed find must yield no candidates")
	}
}

// Two identical blocks that only match old_string after indentation-tolerant
// matching: exact search finds nothing, fuzzy finds both.
const ambiguousBlocks = "\tif x {\n\t\tgo()\n\t}\nmid\n\tif x {\n\t\tgo()\n\t}\n"

func TestEditFuzzyAmbiguousReportsError(t *testing.T) {
	// No strategy can disambiguate identical blocks, so the tool must refuse
	// rather than guess, and the file must be untouched.
	result, after := runEdit(t, t.TempDir(), ambiguousBlocks, map[string]any{
		"old_string": "if x {\n\tgo()\n}",
		"new_string": "stop()",
	})
	if result.Status != StatusError || !strings.Contains(result.Output, "multiple locations") {
		t.Fatalf("expected ambiguity error, got %q", result.Output)
	}
	if after != ambiguousBlocks {
		t.Fatalf("file must be unchanged, got %q", after)
	}
}

func TestEditFuzzyReplaceAll(t *testing.T) {
	// replace_all applies the fuzzy-resolved span at every occurrence.
	result, after := runEdit(t, t.TempDir(), ambiguousBlocks, map[string]any{
		"old_string":  "if x {\n\tgo()\n}",
		"new_string":  "stop()",
		"replace_all": true,
	})
	if result.Status != StatusOK {
		t.Fatalf("expected ok, got %q", result.Output)
	}
	if strings.Count(after, "stop()") != 2 || strings.Contains(after, "go()") {
		t.Fatalf("unexpected content: %q", after)
	}
}

func TestEditFuzzyNotFoundKeepsExactError(t *testing.T) {
	result, after := runEdit(t, t.TempDir(), "alpha\n", map[string]any{
		"old_string": "omega",
		"new_string": "x",
	})
	if result.Status != StatusError || !strings.Contains(result.Output, "Could not find the exact string") {
		t.Fatalf("expected not-found error, got %q", result.Output)
	}
	if after != "alpha\n" {
		t.Fatalf("file must be unchanged, got %q", after)
	}
}

func TestEditFuzzyCRLFFile(t *testing.T) {
	// CRLF file + LF old_string with indentation drift: the CRLF translation
	// feeds the cascade and the replacement preserves CRLF endings.
	initial := "func a() {\r\n\tx := 1\r\n}\r\n"
	result, after := runEdit(t, t.TempDir(), initial, map[string]any{
		"old_string": "x := 1",
		"new_string": "x := 2",
	})
	if result.Status != StatusOK {
		t.Fatalf("expected ok, got %q", result.Output)
	}
	if !strings.Contains(after, "\tx := 2\r\n") {
		t.Fatalf("unexpected content: %q", after)
	}
}

func TestIsDisproportionateEditMatch(t *testing.T) {
	// A candidate span that dwarfs old_string must be refused.
	big := strings.Repeat("line\n", 10)
	if !isDisproportionateEditMatch(big, "a\nb\nc") {
		t.Fatal("10-line span for 3-line find must be disproportionate")
	}
	if isDisproportionateEditMatch("a\nb\nc\nd", "a\nb\nc") {
		t.Fatal("one extra line within tolerance must be allowed")
	}
	if isDisproportionateEditMatch("single line", "single") {
		t.Fatal("single-line finds are exempt from the byte-length guard")
	}
	if !isDisproportionateEditMatch("xx\n"+strings.Repeat("y", 900)+"\nzz", "xx\nab\nzz") {
		t.Fatal("byte-length blowup must be disproportionate")
	}
}

func TestEditFuzzyDistinctCandidatesAreAmbiguous(t *testing.T) {
	// Two same-content blocks at DIFFERENT indentation: each resolved span is
	// distinct and occurs exactly once, so the old literal-uniqueness check
	// passed and silently edited the first block. Distinct-shaped candidates
	// from one strategy must instead report ambiguity and leave the file alone.
	initial := "\tif x {\n\t\tgo()\n\t}\nmid\n\t\tif x {\n\t\t\tgo()\n\t\t}\n"
	result, after := runEdit(t, t.TempDir(), initial, map[string]any{
		"old_string": "if x {\n\tgo()\n}",
		"new_string": "stop()",
	})
	if result.Status != StatusError || !strings.Contains(result.Output, "multiple locations") {
		t.Fatalf("distinct fuzzy candidates must be ambiguous, got %q", result.Output)
	}
	if after != initial {
		t.Fatalf("file must be unchanged, got %q", after)
	}
}

func TestEditFuzzyDoesNotChooseBetweenDriftedBlocks(t *testing.T) {
	// Shared first and last lines do not make either drifted interior safe to
	// replace. Neither block may be selected.
	initial := strings.Join([]string{
		"func setup(cfg Config) {",
		"\tvalue := compute(alpha, beta, gamma)",
		"}",
		"",
		"func setup(cfg Config) {",
		"\tvalue := compute(alpha, delta, gamma)",
		"}",
		"",
	}, "\n")
	find := strings.Join([]string{
		"func setup(cfg Config) {",
		"\tvalue := compute(alpha, omega, gamma)",
		"}",
	}, "\n")
	result, after := runEdit(t, t.TempDir(), initial, map[string]any{
		"old_string": find,
		"new_string": "func setup(cfg Config) {}",
	})
	if result.Status != StatusError || !strings.Contains(result.Output, "Could not find the exact string") {
		t.Fatalf("expected exact-match error, got %q", result.Output)
	}
	if after != initial {
		t.Fatalf("file must be unchanged, got %q", after)
	}
}

func TestEditReplacementTakesTheShapeOfTheFile(t *testing.T) {
	const python = "def f():\n    a = 1\n    b = 2\n    return a\n"
	cases := []struct {
		name, file, old, new, want string
		all                        bool
	}{
		// old_string matches exactly.
		{name: "CRLF one line to several", file: "using A;\r\nusing B;\r\nclass C {}\r\n", old: "using B;", new: "using B;\nusing D;",
			want: "using A;\r\nusing B;\r\nusing D;\r\nclass C {}\r\n"},
		{name: "CRLF one line to several, replace_all", file: "a\r\nx\r\na\r\n", old: "a", new: "a\nb", all: true,
			want: "a\r\nb\r\nx\r\na\r\nb\r\n"},
		{name: "CRLF in new_string", file: "a\r\nx\r\n", old: "a", new: "a\r\nb",
			want: "a\r\nb\r\nx\r\n"},
		{name: "CRLF in old_string", file: "using A;\r\nusing B;\r\nclass C {}\r\n", old: "using B;\r\n", new: "using B;\nusing D;\n",
			want: "using A;\r\nusing B;\r\nusing D;\r\nclass C {}\r\n"},
		{name: "mostly LF", file: "a\nb\nc\r\n", old: "a", new: "a\nd",
			want: "a\nd\nb\nc\r\n"},

		// old_string ends with a line break and matches after normalization.
		{name: "line break at the end", file: "# T\nfirst  \nsecond\nthird\n", old: "first\nsecond\n", new: "first\nSECOND\n",
			want: "# T\nfirst\nSECOND\nthird\n"},
		{name: "line break at the end, CRLF", file: "# T\r\nfirst  \r\nsecond\r\nthird\r\n", old: "first\nsecond\n", new: "first\nSECOND\n",
			want: "# T\r\nfirst\r\nSECOND\r\nthird\r\n"},
		{name: "line break at both ends, CRLF", file: "a\r\n    b\r\n    c\r\nd\r\n", old: "\nb\n    c\n", new: "B\n    C\n",
			want: "a\r\n    B\r\n    C\r\nd\r\n"},
		{name: "line break at the end, replace_all", file: "\ta\nx\n\ta\ny\n", old: "\ta  \n", new: "\tb\n", all: true,
			want: "\tb\nx\n\tb\ny\n"},
		{name: "blank line at the end", file: "first  \n\nthird\n", old: "first\n\n", new: "FIRST\n\n",
			want: "FIRST\n\nthird\n"},
		{name: "added blank line", file: "first  \nsecond\n", old: "first\n", new: "FIRST\n\n",
			want: "FIRST\n\nsecond\n"},
		{name: "span with the blank line behind it", file: "a  \nb\nX\na  \nb\n   \nY\n", old: "a\nb\n", new: "a\nB\n",
			want: "a  \nb\nX\na\nB\n   \nY\n"},
		{name: "span with the blank line in front of it", file: "type A int\n\ntype T struct {\n\tName string\n\tAge  int\n}\nvar x T\n", old: "type T struct {\n\tName string\n\tAge int\n}\n", new: "type T struct {\n\tName string\n\tAge  int\n\tID   int\n}\n",
			want: "type A int\n\ntype T struct {\n\tName string\n\tAge  int\n\tID   int\n}\nvar x T\n"},
		{name: "span with the blank line in front of it, CRLF", file: "a\r\n\r\nx  = 1\r\ny = 2\r\nb\r\n", old: "x = 1\ny = 2\n", new: "x = 3\ny = 4\n",
			want: "a\r\n\r\nx = 3\r\ny = 4\r\nb\r\n"},
		{name: "span with a blank line at both ends", file: "x\n\na  = 1\nb\n\ny\n", old: "\na = 1\nb\n", new: "\nA\nB\n",
			want: "x\n\nA\nB\n\ny\n"},
		{name: "wrapped line in the file", file: "f(a,\n  b)\ng()\nh()\n", old: "f(a, b)\ng()\n", new: "f(c)\ng()\n",
			want: "f(c)\ng()\nh()\n"},
		{name: "CRLF in old_string, tolerant match", file: "a  \r\nb\r\nc\r\n", old: "a\r\nb\r\n", new: "A\nB\n",
			want: "A\r\nB\r\nc\r\n"},
		{name: "CRLF in old_string, LF in the span", file: "a  \nb\nc\r\nd\r\ne\r\n", old: "a\r\nb", new: "A\nB",
			want: "A\nB\nc\r\nd\r\ne\r\n"},
		{name: "CRLF in new_string, tolerant match", file: "a  \r\nb\r\nc\r\n", old: "a\nb", new: "A\r\nB",
			want: "A\r\nB\r\nc\r\n"},
		{name: "new_string without a line break", file: "x = 1  \ny = 2\nz = 3\n", old: "x = 1\ny = 2\n", new: "x = 2",
			want: "x = 2\nz = 3\n"},
		{name: "new_string without a line break, end of the file", file: "x  = 1\ny = 2\n", old: "x = 1\ny = 2\n", new: "x = 2",
			want: "x = 2"},
		{name: "file without a line break at the end", file: "a  ", old: "a\n", new: "A\n",
			want: "A\n"},
		{name: "file without a line break at the end, deeper, CRLF", file: "f() {\r\n\ta()", old: "\t\ta()\n", new: "\t\tb()\n\t\tc()\n",
			want: "f() {\r\n\tb()\r\n\tc()\r\n"},
		{name: "file without a line break at the end, span with the blank line in front of it", file: "x\n\na  = 1\nb", old: "a = 1\nb\n", new: "A\nB\n",
			want: "x\n\nA\nB\n"},
		{name: "file without a line break at the end, replace_all", file: "a  \nb\na  ", old: "a\n", new: "A\n", all: true,
			want: "A\nb\nA\n"},
		{name: "file without a line break at the end, match in front of its last line", file: "a  \nb", old: "a\n", new: "A\n",
			want: "A\nb"},
		{name: "file without a line break at the end, overlapping matches, replace_all", file: "a a a", old: "a  a\n", new: "A\n", all: true,
			want: "A a"},
		{name: "file without a line break at the end, new_string without one", file: "x\na", old: "a\n", new: "A",
			want: "x\nA"},
		{name: "blank line in old_string that the end of the file does not have", file: "a  \n", old: "a\n\n", new: "A\n",
			want: "A\n"},
		{name: "blank line in old_string, file without a line break at the end", file: "x\na  ", old: "x\na\n\n", new: "A\n",
			want: "A  \n"},

		// The same with an empty new_string.
		{name: "delete the last line of a file without a line break at the end", file: "x\na", old: "a\n",
			want: "x\n"},
		{name: "delete lines", file: "def f():\n    a = 1  \n    b = 2\n    return a\n", old: "    a = 1\n    b = 2\n",
			want: "def f():\n    return a\n"},
		{name: "delete lines, CRLF", file: "x\r\na  \r\nb\r\ny\r\n", old: "a\nb\n",
			want: "x\r\ny\r\n"},
		{name: "delete lines, line break at both ends, CRLF", file: "x\r\na\r\nb\r\ny\r\n", old: "\na\nb  \n",
			want: "x\r\ny\r\n"},
		{name: "delete neighbouring lines, replace_all", file: "x\n\ta\n\ta\ny\n\ta\nz\n", old: "\ta  \n", all: true,
			want: "x\ny\nz\n"},
		{name: "delete lines, span with the blank line in front of it", file: "x\n\na  = 1\nb\ny\n", old: "a = 1\nb\n",
			want: "x\n\ny\n"},
		{name: "delete lines, span with the blank line behind it, CRLF", file: "x\r\na  = 1\r\nb\r\n\r\ny\r\n", old: "a = 1\nb\n",
			want: "x\r\n\r\ny\r\n"},
		{name: "delete part of a line", file: "// x  =  1\ny()\n", old: "x = 1\n",
			want: "// \ny()\n"},
		{name: "delete lines without a line break in old_string", file: "x\na  \nb\ny\n", old: "a\nb",
			want: "x\n\ny\n"},

		// old_string is deeper than the file.
		{name: "deeper", file: python, old: "        a = 1\n        b = 2", new: "        a = 3\n        if a:\n            b = 4",
			want: "def f():\n    a = 3\n    if a:\n        b = 4\n    return a\n"},
		{name: "deeper, tabs, CRLF", file: "f() {\r\n\ta()\r\n\r\n\tb()\r\n}\r\n", old: "\t\ta()\n\n\t\tb()\n", new: "\n\t\tc()\n\n\t\td()\n",
			want: "f() {\r\n\r\n\tc()\r\n\r\n\td()\r\n}\r\n"},
		{name: "deeper, blank line at the end, replace_all", file: "\ta()\n\nx\n\ta()\n\ny\n", old: "\t\ta()\n\n", new: "\t\tb()\n\n", all: true,
			want: "\tb()\n\nx\n\tb()\n\ny\n"},
		{name: "deeper, new_string at the depth of the file", file: python, old: "        a = 1\n        b = 2", new: "    a = 3\n    b = 4",
			want: "def f():\n    a = 3\n    b = 4\n    return a\n"},
		{name: "deeper, new_string with a line at column zero", file: python, old: "        return a", new: "        return b\nf()",
			want: "def f():\n    a = 1\n    b = 2\n        return b\nf()\n"},
		{name: "deeper, span with the blank line behind it", file: "def f():\n    x  = 1\n    y = 2\n\nf()\n", old: "        x = 1\n        y = 2\n", new: "        x = 3\n        y = 4\n",
			want: "def f():\n    x = 3\n    y = 4\n\nf()\n"},
		{name: "deeper, end of the file, CRLF", file: "def f():\r\n    x  = 1\r\n    y = 2\r\n", old: "        x = 1\n        y = 2\n", new: "        x = 3\n        y = 4\n",
			want: "def f():\r\n    x = 3\r\n    y = 4\r\n"},
		{name: "shallower, span with the blank line in front of it", file: "{\n\n\tx  = 1\n\ty = 2\n}\n", old: "x = 1\ny = 2\n", new: "x = 3\ny = 4\n",
			want: "{\n\n\tx = 3\n\ty = 4\n}\n"},

		// The span starts behind the indentation of its line.
		{name: "part of a line", file: "web:\n  image:   nginx # pinned\n", old: "  image: nginx", new: "  tag: 1\n  image: nginx",
			want: "web:\n  tag: 1\n  image: nginx # pinned\n"},
		{name: "part of a line, new_string starts with a blank line", file: "def f():\n    x  = 1  # note\n", old: "    x = 1", new: "\n    y = 2\n    x = 1",
			want: "def f():\n    \n    y = 2\n    x = 1  # note\n"},
		{name: "part of a line, deeper", file: "def f():\n    return a  # note\n", old: "        return a", new: "        if a:\n            return a",
			want: "def f():\n    if a:\n        return a  # note\n"},
		{name: "part of a line, shallower, CRLF", file: "f() {\r\n\t\ta( b ) // note\r\n}\r\n", old: "\ta( b  )\n", new: "\tc()\n\ta(b)\n",
			want: "f() {\r\n\t\tc()\r\n\t\ta(b) // note\r\n}\r\n"},
		{name: "part of a line, new_string starts shallower", file: "    if a:\n        return  b  # note\n", old: "        return b", new: "    return b",
			want: "    if a:\n        return b  # note\n"},
		{name: "part of a line, tabs in the file and spaces in old_string", file: "f() {\n\treturn a // note\n}\n", old: "    return a", new: "    if a {\n        return a\n    }",
			want: "f() {\n\tif a {\n\t    return a\n\t} // note\n}\n"},
		{name: "part of a line, old_string without indentation", file: "def f():\n    x  = 1  # note\n", old: "x = 1", new: "x = 1\n    y = 2",
			want: "def f():\n    x = 1\n    y = 2  # note\n"},
		{name: "part of a line, escaped quotes", file: "\t\tf(\"a\")\n", old: "\tf(\\\"a\\\")", new: "\tf(\"b\")\n\t\tf(\"c\")",
			want: "\t\tf(\"b\")\n\t\tf(\"c\")\n"},
		{name: "part of a line, item of a list", file: "- image: nginx # pinned\n", old: "  image: nginx", new: "  image: nginx\n  tag: 1",
			want: "- image: nginx\n  tag: 1 # pinned\n"},
		{name: "part of a line, lines of different depth, replace_all", file: "\ta  = 1 // x\n\t\ta  = 1 // y\n", old: "\ta = 1", new: "\ta = 2", all: true,
			want: "\ta = 2 // x\n\t\ta = 2 // y\n"},
		{name: "part of several lines", file: "    a = 1\n    b = 2 # note\n", old: "    a = 1\n    b = 2 \n", new: "    a = 3\n    b = 4\n",
			want: "    a = 3\n    b = 4 # note\n"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			result, after := runEdit(t, t.TempDir(), c.file, map[string]any{
				"old_string":  c.old,
				"new_string":  c.new,
				"replace_all": c.all,
			})
			if result.Status != StatusOK {
				t.Fatalf("expected ok, got %q", result.Output)
			}
			if after != c.want {
				t.Fatalf("\ngot  %q\nwant %q", after, c.want)
			}
		})
	}
}
