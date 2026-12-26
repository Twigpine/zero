package tools

import (
	"context"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/Twigpine/zero/internal/sandbox"
)

// globSetsRunner returns a function that gives the same pattern to glob and to the
// file filter of grep, through the registry.
func globSetsRunner(workspace string, engine *sandbox.Engine) func(pattern string) map[string]Result {
	registry := NewRegistry()
	registry.RegisterBatch(CoreReadOnlyToolsScoped(workspace, nil))
	return func(pattern string) map[string]Result {
		results := map[string]Result{}
		for tool, args := range map[string]map[string]any{
			"glob": {"pattern": pattern},
			"grep": {"glob": pattern, "pattern": "needle", "output_mode": "files_with_matches"},
		} {
			results[tool] = registry.RunWithOptions(context.Background(), tool, args, RunOptions{Sandbox: engine})
		}
		return results
	}
}

func globSetsWorkspace(t *testing.T, files ...string) string {
	t.Helper()
	workspace, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	for _, file := range files {
		writeTestFile(t, filepath.Join(workspace, filepath.FromSlash(file)), "needle\n")
	}
	return workspace
}

func TestSearchGlobChoicesAndSets(t *testing.T) {
	run := globSetsRunner(globSetsWorkspace(t,
		"src/api/a.go", "src/api/v1/b.go", "src/web/c.go", "src/web/page.ts", "src/web/page.test.ts", "src/web/page.tsx",
		"file1.txt", "file2.txt", "file-.txt", "file].txt", "日本.txt",
		"app/[id]/page.tsx", "app/i/page.tsx", "(group)/{x}.txt", "(group)/{y,z}.txt", "(group)/y.txt",
		"open{1,2.txt", "open[1.txt",
	), nil)
	windows := runtime.GOOS == "windows"

	for _, tc := range []struct{ pattern, want string }{
		// Choices.
		{"src/web/*.{ts,tsx}", "src/web/page.test.ts src/web/page.ts src/web/page.tsx"},
		{"src/{api,web}/**/*.go", "src/api/a.go src/api/v1/b.go src/web/c.go"},
		{"src/{api/v1,web}/*.go", "src/api/v1/b.go src/web/c.go"},
		{"src/web/page{,.test}.ts", "src/web/page.test.ts src/web/page.ts"},
		{"{**/,}file1.txt", "file1.txt"},
		{"{src/{api,web},app/{i,j}}/{a,c,page}.{go,tsx}", "app/i/page.tsx src/api/a.go src/web/c.go src/web/page.tsx"},
		{"{./src,.}/web/c.go", "src/web/c.go"},
		// Sets.
		{"file[0-9].txt", "file1.txt file2.txt"},
		{"file[13-].txt", "file-.txt file1.txt"},
		{"file[]2].txt", "file2.txt file].txt"},
		{"file[!0-9].txt", "file-.txt file].txt"},
		{"file[^1].txt", "file-.txt file2.txt file].txt"},
		{"file[9-0].txt", ""},
		{"[r-t]rc/[!a]*/c.go", "src/web/c.go"},
		{"[日月]本.txt", "日本.txt"},
		{"日本.txt", "日本.txt"},
		// A set never matches the separator.
		{"src[!x]web/c.go", ""},
		{"src/web[,-0]c.go", ""},
		{"file[,-0].txt", "file-.txt"},
		{"src[/]web/c.go", ""},
		// A set in one of the choices, and choices behind a set.
		{"{file[12],nofile}.txt", "file1.txt file2.txt"},
		{"file[12].{txt,md}", "file1.txt file2.txt"},
		// The names in the pattern may be real names.
		{"app/[id]/page.tsx", "app/[id]/page.tsx app/i/page.tsx"},
		{"app/[id]/*.{ts,tsx}", "app/[id]/page.tsx app/i/page.tsx"},
		{"(group)/{x}.txt", "(group)/{x}.txt"},
		{"(group)/{y,z}.txt", "(group)/y.txt (group)/{y,z}.txt"},
		// Without a partner a brace or bracket is an ordinary character.
		{"open{1,2.txt", "open{1,2.txt"},
		{"open[1.txt", "open[1.txt"},
		{"open[1.{txt,md}", "open[1.txt"},
		{"open{1,{2,3}.txt", "open{1,2.txt"},
		{"src/{api/*.go", ""},
		{"src}/web/c.go", ""},
		// The backslash separates folders on Windows. Elsewhere it is an ordinary
		// character. It does not take the meaning away from the next one.
		{`src\{api,web}\*.go`, map[bool]string{true: "src/api/a.go src/web/c.go"}[windows]},
		{`file\[1].txt`, ""},
	} {
		for tool, got := range run(tc.pattern) {
			want := strings.ReplaceAll(tc.want, " ", "\n")
			if want == "" {
				want = map[string]string{"glob": "No matches found for " + tc.pattern, "grep": "No matches found."}[tool]
			}
			if got.Status != StatusOK || got.Output != want {
				t.Errorf("%s %s = %s %q, want %q", tool, tc.pattern, got.Status, got.Output, want)
			}
		}
	}
}

// Every choice goes through the checks for places that are not searched. The others
// are searched, and the answer names what is missing.
func TestSearchGlobNamesChoicesItLeavesOut(t *testing.T) {
	workspace := globSetsWorkspace(t, "src/a.go", "node_modules/b.go", "secret/c.go", "secret[1/c.go", "hidden{1,2}/e.go", "hidden2/e.go", "partly/c.go", "partly/open/d.go", "picture.png")
	linkDirForTool(t, filepath.Join(workspace, "src"), filepath.Join(workspace, "link"))
	linkDirForTool(t, filepath.Join(workspace, "src"), filepath.Join(workspace, "[cr]"))
	linkDirForTool(t, filepath.Join(workspace, "src"), filepath.Join(workspace, "link[1"))
	// mklink does not take a name with a comma.
	linkDirForTool(t, filepath.Join(workspace, "src"), filepath.Join(workspace, "new"))
	if err := os.Rename(filepath.Join(workspace, "new"), filepath.Join(workspace, "link{1,2}")); err != nil {
		t.Fatal(err)
	}
	writeTestFile(t, filepath.Join(workspace, "c", "a.go"), "needle\n")
	policy := sandbox.DefaultPolicy()
	policy.DenyRead = []string{filepath.Join(workspace, "secret"), filepath.Join(workspace, "partly"), filepath.Join(workspace, "secret[1"), filepath.Join(workspace, "hidden{1,2}")}
	policy.AllowRead = []string{filepath.Join(workspace, "partly", "open")}
	run := globSetsRunner(workspace, sandbox.NewEngine(sandbox.EngineOptions{WorkspaceRoot: workspace, Policy: policy}))

	const none = "No matches found"
	for _, tc := range []struct{ pattern, want, note string }{
		{"{node_modules,src}/**", "src/a.go", "[left out of the results: the pattern node_modules/** asks for files below node_modules, and"},
		{"{node_modules,.git}/**", none, "[left out of the results, with 1 more of the choices: the pattern node_modules/** asks for files below node_modules, and"},
		{"{link,src}/*.go", "src/a.go", "[left out of the results: the pattern link/*.go asks for files below link, which is a link, and"},
		{"[cr]/{a,b}.go", "c/a.go", "[left out of the results, with 1 more of the choices: the pattern [cr]/a.go asks for files below [cr], which is a link, and"},
		{"{..,src}/*.go", "src/a.go", "[left out of the results: the pattern ../*.go contains \"..\", which never matches."},
		{"{" + filepath.ToSlash(workspace) + "/src,/elsewhere}/*.go", "src/a.go", "[left out of the results: the pattern /elsewhere/*.go is an absolute path outside "},
		{"./*.{png,go}", none, "[left out of the results: ./*.png was not searched, because the search leaves out files with this name or extension]"},
		// The files of a denied folder stay out, however the pattern gets to them.
		{"{secret,src}/*.go", "src/a.go", "[left out of the results: the pattern secret/*.go asks for files below secret, which is excluded by the sandbox DenyRead policy]"},
		{"{part,secre}{ly,t}/c.go", none, "[left out of the results: the pattern secret/c.go asks for files below secret, which is excluded by the sandbox DenyRead policy]"},
		{"partly/{c,open/d}.go", "partly/open/d.go", ""},
		{"partly/ope{n,r}/d.go", "partly/open/d.go", "[left out of the results: the pattern partly/oper/d.go asks for files below oper, which is excluded by the sandbox DenyRead policy]"},
		// Folders whose names look like choices.
		{"link{1,2}/*.go", none, "[left out of the results: the pattern link{1,2}/*.go asks for files below link{1,2}, which is a link, and"},
		{"link{1,2}/*.{go,png}", none, "[left out of the results, with 2 more of the choices: the pattern link{1,2}/*.{go,png} asks for files below link{1,2}, which is a link, and"},
		{"hidden{1,2}/[d-f].go", "hidden2/e.go", "[left out of the results: the pattern hidden{1,2}/[d-f].go asks for files below hidden{1,2}, which is excluded by the sandbox DenyRead policy]"},
		{"{**/c,**/a}.go", "c/a.go\nsrc/a.go", ""},
		{"[ps][ae][cr]*/[a-c].go", none, ""},
		{"[!l]*/{,open/}[a-d].go", "c/a.go\npartly/open/d.go\nsrc/a.go", ""},
	} {
		for tool, got := range run(tc.pattern) {
			results, note, _ := strings.Cut(got.Output, "\n\n")
			if tc.want == none && strings.HasPrefix(results, none) {
				results = none
			}
			if got.Status != StatusOK || results != tc.want || !strings.HasPrefix(note, tc.note) || (note == "") != (tc.note == "") {
				t.Errorf("%s %s = %s %q, want %q and %q", tool, tc.pattern, got.Status, got.Output, tc.want, tc.note)
			}
		}
	}

	// Without a choice that can be searched the answer is an error as before.
	for _, pattern := range []string{"node_modules/{a,b}.go", "secret/[a-z].go", "link/{a,b}.go", "{a,b}/../c.go", "src/{a,b}/",
		// A "[" that is not closed is no set, so these name one folder.
		"link[1/a.go", "link[1/[a-z].go", "secret[1/*.go"} {
		for tool, got := range run(pattern) {
			if got.Status != StatusError || !strings.Contains(got.Output, "the pattern "+pattern+" ") {
				t.Errorf("%s %s = %s %q, want an error for the pattern", tool, pattern, got.Status, got.Output)
			}
		}
	}
}

// The checks also find a place below a folder that is really called "[id]".
func TestSearchGlobLooksBelowNamesLikeSets(t *testing.T) {
	workspace := globSetsWorkspace(t, "src/a.go", "app/[id]/secret/in/b.go", "app/i/secret/in/b.go")
	linkDirForTool(t, filepath.Join(workspace, "src"), filepath.Join(workspace, "app", "[id]", "link"))
	policy := sandbox.DefaultPolicy()
	policy.DenyRead = []string{filepath.Join(workspace, "app", "[id]", "secret")}
	run := globSetsRunner(workspace, sandbox.NewEngine(sandbox.EngineOptions{WorkspaceRoot: workspace, Policy: policy}))

	for _, tc := range []struct{ pattern, want, note string }{
		{"app/[id]/link/a.go", "No matches found", "[left out of the results: the pattern app/[id]/link/a.go asks for files below link, which is a link, and"},
		{"app/[id]/secret/in/*.go", "app/i/secret/in/b.go", "[left out of the results: the pattern app/[id]/secret/in/*.go asks for files below secret, which is excluded by the sandbox DenyRead policy]"},
	} {
		for tool, got := range run(tc.pattern) {
			results, note, _ := strings.Cut(got.Output, "\n\n")
			if got.Status != StatusOK || !strings.HasPrefix(results, tc.want) || !strings.HasPrefix(note, tc.note) {
				t.Errorf("%s %s = %s %q, want %q and %q", tool, tc.pattern, got.Status, got.Output, tc.want, tc.note)
			}
		}
	}
}

func TestSearchGlobLimitsChoices(t *testing.T) {
	workspace := globSetsWorkspace(t, "a.txt")
	run := globSetsRunner(workspace, nil)
	for name, pattern := range map[string]string{
		"groups in a row":    strings.Repeat("{a,b}", 14),
		"empty choices":      strings.Repeat("{,}", 14),
		"groups in groups":   strings.Repeat("{a,", 14) + strings.Repeat("{a,b}", 10) + strings.Repeat("}", 14),
		"one long beginning": strings.Repeat("a", maxGlobChoiceBytes/2) + "{a,b}",
	} {
		for tool, got := range run(pattern) {
			if got.Status != StatusError || !strings.Contains(got.Output, "too many choices") {
				t.Errorf("%s with %s = %s %.200q, want an error", tool, name, got.Status, got.Output)
			}
		}
	}

	for name, pattern := range map[string]string{
		"many choices":         "{" + strings.Repeat("b,", maxGlobChoiceBytes/4) + "a}*",
		"open braces":          strings.Repeat("{", maxGlobChoiceBytes),
		"open brackets":        strings.Repeat("[", maxGlobChoiceBytes),
		"open groups":          strings.Repeat("{a,", maxGlobChoiceBytes/3),
		"beginnings in others": "{" + strings.Join(growing("*?", 80), ",") + "}",
	} {
		for tool, got := range run(pattern) {
			if got.Status != StatusOK {
				t.Errorf("%s with %s = %s %.200q", tool, name, got.Status, got.Output)
			}
		}
	}

	// Every file is compared with all choices. What they share is compared once.
	matcher, _, err := compileSearchGlob(workspace, "**/*.{ts,tsx,js}", readExcluder{})
	if err != nil {
		t.Fatal(err)
	}
	if count := strings.Count(matcher.String(), "(?:.*/)?[^/]*"); count != 1 {
		t.Errorf("the common beginning is in %s %d times", matcher, count)
	}
}

func growing(part string, count int) []string {
	parts := make([]string, count)
	for index := range parts {
		parts[index] = strings.Repeat(part, index+1)
	}
	return parts
}
