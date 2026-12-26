package tools

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strings"
	"unicode/utf8"

	"github.com/Twigpine/zero/internal/sandbox"
)

type globTool struct {
	baseTool
	workspaceRoot string
	scope         PathScope
}

func (globTool) outputCategory(map[string]any) outputCategory { return outputCategorySearch }

func NewGlobTool(workspaceRoot string) Tool {
	return NewScopedGlobTool(workspaceRoot, nil)
}

func NewScopedGlobTool(workspaceRoot string, scope PathScope) Tool {
	return globTool{
		baseTool: baseTool{
			name:        "glob",
			description: "Find files by glob pattern inside the workspace or an explicitly granted extra root.",
			parameters: Schema{
				Type: "object",
				Properties: map[string]PropertySchema{
					"pattern":      {Type: "string", Description: `Glob pattern to match, for example "**/*.{ts,tsx}".`},
					"cwd":          {Type: "string", Description: "Directory to scan. Relative paths stay in the workspace; use an absolute path to scan a granted extra root. Defaults to workspace root.", Default: "."},
					"limit":        {Type: "integer", Description: "Maximum matches to return.", Default: 100, Minimum: intPtr(1), Maximum: intPtr(1000)},
					"include_dirs": {Type: "boolean", Description: "Whether directory matches should be included.", Default: false},
				},
				Required:             []string{"pattern"},
				AdditionalProperties: false,
			},
			safety:       readOnlySafety("Finds matching paths without reading contents or modifying files."),
			capabilities: ToolCapabilities{Effect: EffectReadOnly, ThreadSafe: true, ResourceKeys: scopedScanResourceKeys},
		},
		workspaceRoot: normalizeWorkspaceRoot(workspaceRoot),
		scope:         scope,
	}
}

func (tool globTool) Run(ctx context.Context, args map[string]any) Result {
	return tool.runWith(ctx, args, sandboxReadExcluderWithin(nil, tool.workspaceRoot), true)
}

// RunWithOptions falls back to sandboxReadExcluderWithin, not a bare no-op
// excluder, when options.Sandbox is nil — see the matching comment on grepTool
// for why an engine-less call is a real production path this must still cover.
func (tool globTool) RunWithOptions(ctx context.Context, args map[string]any, options RunOptions) Result {
	return tool.runWith(ctx, args, sandboxReadExcluderWithin(options.Sandbox, tool.workspaceRoot), false)
}

// RunWithSandbox runs glob while skipping subtrees the sandbox policy denies
// reads to (DenyRead). With no DenyRead configured the excluder is a no-op and
// behavior is unchanged.
func (tool globTool) RunWithSandbox(ctx context.Context, args map[string]any, engine *sandbox.Engine) Result {
	return tool.runWith(ctx, args, sandboxReadExcluder(engine), true)
}

func (tool globTool) runWith(ctx context.Context, args map[string]any, exclude readExcluder, directBudget bool) Result {
	pattern, err := aliasedStringArg(args, []string{"pattern", "glob", "match", "query", "expression"}, "", true, false)
	if err != nil {
		return errorResult("Error: Invalid arguments for glob: " + err.Error())
	}
	// Optional with a "." default: treat an explicit empty cwd (a common
	// weak-model quirk) the same as the key being absent rather than erroring.
	cwd, err := aliasedStringArg(args, []string{"cwd", "dir", "directory", "path"}, ".", false, true)
	if err != nil {
		return errorResult("Error: Invalid arguments for glob: " + err.Error())
	}
	if cwd == "" {
		cwd = "."
	}
	limit, err := intArg(args, "limit", 100, 1, 1000)
	if err != nil {
		return errorResult("Error: Invalid arguments for glob: " + err.Error())
	}
	includeDirs, err := boolArg(args, "include_dirs", false)
	if err != nil {
		return errorResult("Error: Invalid arguments for glob: " + err.Error())
	}

	root, displayRoot, err := resolveScopedReadPath(tool.workspaceRoot, tool.scope, cwd)
	if err != nil {
		return errorResult("Error running glob " + fmt.Sprintf("%q", pattern) + ": " + err.Error())
	}
	matcher, leftOut, err := compileSearchGlob(root, pattern, exclude)
	if err != nil {
		return errorResult("Error running glob " + fmt.Sprintf("%q", pattern) + ": " + err.Error())
	}

	matches, err := scanGlob(ctx, root, displayRoot, matcher, includeDirs, exclude)
	if err != nil {
		if res, ok := searchCancelledResult("glob", err); ok {
			return res
		}
		return errorResult("Error running glob " + fmt.Sprintf("%q", pattern) + ": " + err.Error())
	}
	if len(matches) == 0 {
		// Asked after the walk, because it does report a folder with such a name.
		if shouldSkipWorkspaceFile(pattern) {
			return errorResult("Error running glob " + fmt.Sprintf("%q", pattern) + ": " + leftOutError("glob", pattern).Error())
		}
		return okResult("No matches found for " + pattern + leftOut)
	}

	sort.Strings(matches)
	totalMatches := len(matches)
	truncated := totalMatches > limit
	if truncated {
		matches = matches[:limit]
	}
	output := strings.Join(matches, "\n")
	if truncated {
		output += fmt.Sprintf("\n\n[truncated: showing first %d of %d matches; increase limit or narrow cwd/pattern]", len(matches), totalMatches)
	}
	output += leftOut
	meta := map[string]string{}
	meta["pattern"] = pattern
	if truncated {
		meta["truncated"] = "true"
		meta["truncation_reason"] = "limit"
	}

	result := Result{
		Status:    StatusOK,
		Output:    output,
		Truncated: truncated,
		Meta:      meta,
	}
	if directBudget {
		return applyLegacyByteBudgetToResult(result, searchOutputBudgetBytes, "increase limit or narrow cwd/pattern")
	}
	return result
}

func scanGlob(ctx context.Context, root string, displayRoot string, matcher *regexp.Regexp, includeDirs bool, exclude readExcluder) ([]string, error) {
	matches := []string{}
	err := filepath.WalkDir(root, func(path string, entry fs.DirEntry, walkErr error) error {
		// Checked first, ahead of walkErr: an unscoped scan over a large tree can
		// run long enough that cancelling the run must stop the walk promptly
		// rather than visiting every remaining entry to completion.
		if err := ctx.Err(); err != nil {
			return err
		}
		if walkErr != nil {
			if path == root {
				return walkErr
			}
			if entry != nil && entry.IsDir() {
				return filepath.SkipDir
			}
			return nil
		}
		if path == root {
			// WalkDir does not enter a link or a file.
			if !entry.IsDir() {
				return notFolderError(path, displayRoot)
			}
			return nil
		}
		if entry.IsDir() && shouldSkipDirectory(entry.Name()) {
			return filepath.SkipDir
		}
		if entry.IsDir() && exclude.dirExcluded(path) {
			// Skip a read-denied subtree (sandbox DenyRead) wholesale.
			return filepath.SkipDir
		}
		if entry.IsDir() && !includeDirs {
			return nil
		}

		relative, err := filepath.Rel(root, path)
		if err != nil {
			return err
		}
		normalized := filepath.ToSlash(relative)
		if !entry.IsDir() && shouldSkipWorkspaceFile(normalized) {
			return nil
		}
		// A read-denied path (even an includeDirs directory with a nested allow we
		// still descended into) must not appear in results.
		if exclude.fileExcluded(path) {
			return nil
		}
		if matcher.MatchString(normalized) {
			match := normalized
			// When cwd resolved to an extra (non-workspace) root, resolveScopedPath
			// returns an absolute displayRoot. Emit absolute matches there so the
			// agent can feed them straight back into read_file/edit_file; a bare
			// relative "foo.txt" would otherwise resolve against the workspace and
			// hit the wrong file when the same name exists in both roots.
			if filepath.IsAbs(displayRoot) {
				match = filepath.ToSlash(filepath.Join(displayRoot, relative))
			}
			matches = append(matches, match)
		}
		return nil
	})
	return matches, err
}

// maxGlobChoiceBytes limits the total length of the patterns that one pattern with
// choices stands for. Groups in a row multiply, and each file is compared with all.
const maxGlobChoiceBytes = 8 << 10

// compileSearchGlob compiles a pattern that is matched against paths relative to
// folder. In it {a,b} stands for a or b, and [ab] for one of the letters. The pattern
// also matches the way it is written, because folders and files can have names like
// "[id]".
//
// A pattern for a place the search never goes to is an error, because "No matches
// found" would say that there are no such files. When that is true for one of the
// choices, the others are searched and leftOut is a note for the end of the answer.
func compileSearchGlob(folder string, pattern string, exclude readExcluder) (matcher *regexp.Regexp, leftOut string, err error) {
	var expressions [][]string
	written, writtenPlace, writtenErr := searchGlobExpression(folder, pattern, false, exclude)
	if writtenErr == nil {
		expressions = append(expressions, written)
	}

	var refused []error
	// Only the pattern as it is written looks for a folder that is called "{a,b}". With
	// a denied folder above it, every name is refused, also when there is no such folder.
	named := writtenPlace == "" || exclude.fileExcluded(filepath.Dir(writtenPlace))
	if strings.ContainsAny(pattern, "{[") {
		choices := expandBraces(pattern)
		if choices == nil {
			return nil, "", errors.New("the pattern is too long or has too many choices. Search for a part of them at a time")
		}
		for _, choice := range choices {
			expression, place, err := searchGlobExpression(folder, choice, true, exclude)
			named = named || place == writtenPlace
			if expression != nil {
				expressions = append(expressions, expression)
			}
			if err == nil && shouldSkipWorkspaceFile(choice) {
				err = leftOutError("the search", choice)
			}
			if err != nil {
				refused = append(refused, err)
			}
		}
	}
	if len(expressions) == 0 {
		return nil, "", writtenErr
	}
	if !named {
		refused = slices.Insert(refused, 0, writtenErr)
	}
	if len(refused) == 1 {
		leftOut = fmt.Sprintf("\n\n[left out of the results: %v]", refused[0])
	} else if len(refused) > 1 {
		leftOut = fmt.Sprintf("\n\n[left out of the results, with %d more of the choices: %v]", len(refused)-1, refused[0])
	}
	var expression strings.Builder
	writeAnyOf(&expression, expressions)
	matcher, err = regexp.Compile("^" + expression.String() + "$")
	return matcher, leftOut, err
}

// searchGlobExpression returns the regular expression for a pattern without choices,
// in parts, or an error when the search does not go there. It returns both when the
// pattern names such a place only if a name like "[id]" is taken as it is written. The
// place is set when it is a folder that was looked up. The pattern may also be the
// absolute path of files in folder.
func searchGlobExpression(folder string, pattern string, sets bool, exclude readExcluder) (expression []string, place string, err error) {
	const hint = "Name the folder to search and use a pattern relative to it"
	slashed := filepath.ToSlash(pattern)
	// These two are asked first, because filepath.Clean and filepath.Rel remove what they look for.
	if slices.Contains(strings.Split(slashed, "/"), "..") {
		return nil, "", fmt.Errorf("the pattern %s contains \"..\", which never matches. %s", pattern, hint)
	}
	namesFolder := strings.HasSuffix(slashed, "/") || strings.HasSuffix(slashed, "/.")
	if strings.HasPrefix(slashed, "/") || filepath.IsAbs(pattern) {
		// folder is resolved. The pattern may name it by any path that leads there. Links
		// in folder stay in the pattern and are refused below.
		relative, err := filepath.Rel(folder, sandbox.NormalizePrefixForRoot(filepath.Clean(pattern), folder))
		if err != nil || !filepath.IsLocal(relative) {
			return nil, "", fmt.Errorf("the pattern %s is an absolute path outside %s. %s", pattern, folder, hint)
		}
		slashed = filepath.ToSlash(relative)
	}

	names := strings.Split(slashed, "/")
	last := names[len(names)-1]
	if namesFolder || last == "." {
		return nil, "", fmt.Errorf("the pattern %s names a folder and not the files in it. %s", pattern, hint)
	}
	// "a//b" and "a/./b" are other spellings of "a/b", which is what the walk reports.
	folders := slices.DeleteFunc(names[:len(names)-1], func(name string) bool { return name == "" || name == "." })
	wildcard, set := false, false
	current := folder
	var refusal error
	for _, name := range folders {
		if shouldSkipDirectory(name) {
			return nil, "", fmt.Errorf("the pattern %s asks for files below %s, and a search leaves out folders with that name. %s", pattern, name, hint)
		}
		wildcard = wildcard || strings.ContainsAny(name, "*?")
		if wildcard {
			continue
		}
		current = filepath.Join(current, name)
		if exclude.dirExcluded(current) {
			refusal = fmt.Errorf("the pattern %s asks for files below %s, which is excluded by the sandbox DenyRead policy", pattern, name)
		} else if _, err := os.Readlink(current); err == nil {
			// The walk does not go into links either.
			refusal = fmt.Errorf("the pattern %s asks for files below %s, which is a link, and a search does not follow links. %s", pattern, name, hint)
		}
		// Names with a set are looked up as they are written, like "[id]". They stand
		// for other folders too, so the rest of the pattern is still searched.
		set = set || sets && hasGlobSet(name)
		if refusal != nil {
			place = current
			wildcard = true // names behind it are not looked up
			if !set {
				return nil, place, refusal
			}
		}
	}
	return globToRegexp(strings.Join(append(folders, last), "/"), sets), place, refusal
}

// expandBraces returns the patterns that a pattern stands for when {a,b} means a or
// b, as in a shell. An unbalanced brace and a pair without a comma are ordinary
// characters. The result is nil when it would be longer than maxGlobChoiceBytes.
func expandBraces(pattern string) []string {
	if len(pattern) > maxGlobChoiceBytes {
		return nil
	}
	for index := range len(pattern) {
		if pattern[index] != '{' {
			continue
		}
		choices, rest := splitBraces(pattern[index:])
		if choices == nil {
			continue
		}
		endings := expandBraces(rest)
		if endings == nil {
			return nil
		}
		var expanded []string
		size := 0
		for _, choice := range choices {
			middles := expandBraces(choice)
			if middles == nil {
				return nil
			}
			for _, middle := range middles {
				for _, ending := range endings {
					size += index + len(middle) + len(ending) + 1
					if size > maxGlobChoiceBytes {
						return nil
					}
					expanded = append(expanded, pattern[:index]+middle+ending)
				}
			}
		}
		return expanded
	}
	return []string{pattern}
}

// splitBraces returns the choices of the group that pattern starts with and what
// follows it, or no choices when it is not a group.
func splitBraces(pattern string) (choices []string, rest string) {
	depth, start := 0, 1
	for index := range len(pattern) {
		switch pattern[index] {
		case '{':
			depth++
		case ',':
			if depth == 1 {
				choices = append(choices, pattern[start:index])
				start = index + 1
			}
		case '}':
			depth--
			if depth == 0 {
				if choices == nil {
					return nil, ""
				}
				return append(choices, pattern[start:index]), pattern[index+1:]
			}
		}
	}
	return nil, ""
}

// writeAnyOf writes an expression that matches what one of the given expressions
// matches. The parts they have in common at the start are written once, which keeps
// "**/*.{ts,tsx,js}" as fast as a pattern without choices.
func writeAnyOf(builder *strings.Builder, expressions [][]string) {
	if len(expressions) == 1 {
		builder.WriteString(strings.Join(expressions[0], ""))
		return
	}
	var starts []string
	rests := map[string][][]string{}
	for _, expression := range expressions {
		start := "" // for an expression that ends here
		if len(expression) > 0 {
			start = expression[0]
		}
		if _, seen := rests[start]; !seen {
			starts = append(starts, start)
			rests[start] = nil
		}
		if len(expression) > 0 {
			rests[start] = append(rests[start], expression[1:])
		}
	}
	if len(starts) > 1 {
		builder.WriteString("(?:")
	}
	for index, start := range starts {
		if index > 0 {
			builder.WriteString("|")
		}
		builder.WriteString(start)
		if len(rests[start]) > 0 {
			writeAnyOf(builder, rests[start])
		}
	}
	if len(starts) > 1 {
		builder.WriteString(")")
	}
}

// globToRegexp returns the regular expression for a pattern in parts, one for each
// wildcard, set or letter.
func globToRegexp(pattern string, sets bool) []string {
	var parts []string
	for index := 0; index < len(pattern); index++ {
		char := pattern[index]
		switch char {
		case '*':
			if index+1 < len(pattern) && pattern[index+1] == '*' {
				index++
				if index+1 < len(pattern) && pattern[index+1] == '/' {
					index++
					parts = append(parts, "(?:.*/)?")
				} else {
					parts = append(parts, ".*")
				}
			} else {
				parts = append(parts, "[^/]*")
			}
		case '?':
			parts = append(parts, "[^/]")
		default:
			if char == '[' && sets {
				if set, length := globSet(pattern[index:]); length > 0 {
					parts = append(parts, set)
					index += length - 1
					continue
				}
			}
			letter, size := utf8.DecodeRuneInString(pattern[index:])
			index += size - 1
			parts = append(parts, regexp.QuoteMeta(string(letter)))
		}
	}
	return parts
}

// hasGlobSet reports whether a name has a set in it, and not only a "[".
func hasGlobSet(name string) bool {
	for index := range len(name) {
		if name[index] == '[' {
			if _, length := globSet(name[index:]); length > 0 {
				return true
			}
		}
	}
	return false
}

// globSet returns the expression and the length of the set that pattern starts with,
// or a length of 0 when it is not closed. "[a-z_]" stands for one of the letters, and
// "[!a-z_]" and "[^a-z_]" for any other. A set is a part of one name, so it ends before
// the next "/" and never matches one. It matches its own text too, as in "[id].tsx".
func globSet(pattern string) (string, int) {
	name, _, _ := strings.Cut(pattern, "/")
	var set strings.Builder
	first := 1
	if len(name) > 1 && (name[1] == '!' || name[1] == '^') {
		first = 2
		set.WriteString("[^/")
	} else {
		// No name contains this character. Without it a set could be empty.
		set.WriteString(`[\x00`)
	}
	// The first member may be a "]".
	if len(name) <= first+1 {
		return "", 0
	}
	length := strings.IndexByte(name[first+1:], ']')
	if length < 0 {
		return "", 0
	}
	end := first + 1 + length

	members := []rune(name[first:end])
	for index := 0; index < len(members); index++ {
		low, high := members[index], members[index]
		if index+2 < len(members) && members[index+1] == '-' {
			high = members[index+2]
			index += 2
		}
		if low < '/' && '/' < high {
			fmt.Fprintf(&set, `\x{%x}-\x{%x}`, low, '/'-1)
			low = '/' + 1
		}
		if low <= high {
			fmt.Fprintf(&set, `\x{%x}-\x{%x}`, low, high)
		}
	}
	return "(?:" + set.String() + "]|" + regexp.QuoteMeta(name[:end+1]) + ")", end + 1
}
