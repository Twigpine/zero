package tools

import (
	"context"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

// runForFileDiffs runs a file tool as an editor session does.
func runForFileDiffs(tool Tool, args map[string]any) Result {
	return tool.(optionsAwareTool).RunWithOptions(context.Background(), args, RunOptions{FileDiffs: true})
}

// changeWithEachFileTool replaces the line "before" of a file with "after", once
// with every tool that can do it, through the registry like a run does.
func changeWithEachFileTool(t *testing.T, content string, options RunOptions) map[string]Result {
	t.Helper()
	if strings.Count(content, "before\n") != 1 {
		t.Fatalf("content needs one line to change: %q", content)
	}
	options.PermissionGranted = true
	root := t.TempDir()
	path := filepath.Join(root, "file.txt")
	registry := NewRegistry()
	registry.RegisterBatch(CoreWriteToolsScoped(root, nil))
	results := map[string]Result{}
	for name, args := range map[string]map[string]any{
		"edit_file":   {"path": "file.txt", "old_string": "before\n", "new_string": "after\n"},
		"write_file":  {"path": "file.txt", "content": strings.Replace(content, "before\n", "after\n", 1), "overwrite": true},
		"apply_patch": {"patch": "*** Begin Patch\n*** Update File: file.txt\n@@\n-before\n+after\n*** End Patch\n"},
	} {
		if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
		result := registry.RunWithOptions(context.Background(), name, args, options)
		if result.Status != StatusOK || len(result.ChangedFiles) != 1 {
			t.Fatalf("%s failed: %s", name, result.Output)
		}
		results[name] = result
	}
	return results
}

// Blanking the secrets in the text before and after a change is slow, so it is
// only done for a caller that asks for the text. The rest of the result is the
// same.
func TestFileToolsReturnFileDiffsOnlyWhenAsked(t *testing.T) {
	asked := changeWithEachFileTool(t, "one\nbefore\n", RunOptions{FileDiffs: true})
	for name, result := range changeWithEachFileTool(t, "one\nbefore\n", RunOptions{}) {
		if len(result.FileDiffs) != 0 {
			t.Errorf("%s returned %d file diffs nobody asked for", name, len(result.FileDiffs))
		}
		want := asked[name]
		if len(want.FileDiffs) != 1 || want.FileDiffs[0].OldText != "one\nbefore\n" || want.FileDiffs[0].NewText != "one\nafter\n" {
			t.Errorf("%s file diffs when asked = %#v", name, want.FileDiffs)
		}
		result.FileDiffs, want.FileDiffs = nil, nil
		if !reflect.DeepEqual(result, want) {
			t.Errorf("%s result without file diffs = %#v, want %#v", name, result, want)
		}
	}
}

// zero exec and saved sessions report Redacted and never ask for file diffs, so
// the mark of a file that hides a credential must not depend on them.
func TestFileToolsMarkCredentialsWithoutFileDiffs(t *testing.T) {
	const secret = "ghp_ABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789"
	hidden := secret[:20] + "\u200b" + secret[20:]
	far := strings.Repeat("filler\n", 10)
	for _, tc := range []struct {
		name          string
		content       string
		want          bool
		wantWithDiffs bool
	}{
		{"no credential", far + "before\n", false, false},
		{"hidden next to the change", hidden + "\nbefore\n", true, true},
		{"hidden far from the change", hidden + "\n" + far + "before\n", true, true},
		{"plain next to the change", secret + "\nbefore\n", true, true},
		// It is only in the file diff, so nothing is blanked without one.
		{"plain far from the change", secret + "\n" + far + "before\n", false, true},
	} {
		for _, fileDiffs := range []bool{false, true} {
			want := tc.want
			if fileDiffs {
				want = tc.wantWithDiffs
			}
			for name, result := range changeWithEachFileTool(t, tc.content, RunOptions{FileDiffs: fileDiffs}) {
				if result.Redacted != want {
					t.Errorf("%s, %s, file diffs %t: redacted = %t, want %t", tc.name, name, fileDiffs, result.Redacted, want)
				}
				if strings.Contains(result.Display.Preview, secret) || strings.Contains(result.Display.Preview, hidden) {
					t.Errorf("%s, %s: the preview shows the credential: %q", tc.name, name, result.Display.Preview)
				}
			}
		}
	}
}

func TestBoundedFileDiffRefusesPartialOrBinaryContent(t *testing.T) {
	path := filepath.Join(t.TempDir(), "a.txt")
	if diff, ok := boundedFileDiff(path, "old", "new", true, true); !ok || diff.Path != path || !diff.OldExists || !diff.NewExists || diff.OldText != "old" || diff.NewText != "new" {
		t.Fatalf("small text diff = %#v, %t", diff, ok)
	}
	for _, tc := range []struct {
		name string
		old  string
		new  string
	}{
		{"unchanged", "same", "same"},
		{"binary old", string([]byte{0xff}), "text"},
		{"binary new", "text", string([]byte{0xff})},
		{"nul old", "token=sk-proj-abc\x00def", "text"},
		{"escape new", "text", "token=sk-proj-abc\x1bdef"},
		{"c1 old", "token=sk-proj-abc\u0085def", "text"},
		{"zero width space", "token=sk-proj-abc\u200bdef", "text"},
		{"zero width joiner", "token=sk-proj-abc\u200ddef", "text"},
		{"byte order mark", "token=sk-proj-abc\ufeffdef", "text"},
		{"soft hyphen", "token=sk-proj-abc\u00addef", "text"},
		{"non breaking space", "token=sk-proj-abc\u00a0def", "text"},
		{"too large", strings.Repeat("a", maxToolPreviewBytes+1), "b"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if diff, ok := boundedFileDiff(path, tc.old, tc.new, true, true); ok || diff != (FileDiff{}) {
				t.Fatalf("unexpected diff = %#v, %t", diff, ok)
			}
		})
	}
}

func TestBoundedFileDiffPreservesEmptyFileOperations(t *testing.T) {
	path := filepath.Join(t.TempDir(), "empty.txt")
	for _, tc := range []struct {
		name                 string
		oldExists, newExists bool
	}{
		{name: "create", newExists: true},
		{name: "delete", oldExists: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			diff, ok := boundedFileDiff(path, "", "", tc.oldExists, tc.newExists)
			if !ok || diff.OldExists != tc.oldExists || diff.NewExists != tc.newExists {
				t.Fatalf("empty %s = %#v, %t", tc.name, diff, ok)
			}
		})
	}
}

func TestBoundedUnifiedDiffRejectsUnsafeRichText(t *testing.T) {
	if got := boundedUnifiedDiff("safe.txt", "before\n", "after\n"); got == "" {
		t.Fatal("safe unified diff was unexpectedly omitted")
	}
	for _, content := range []string{
		"token=sk-proj-abc\x00def",
		"token=sk-proj-abc\x1bdef",
		"token=sk-proj-abc\u200bdef",
		string([]byte{0xff}),
	} {
		if got := boundedUnifiedDiff("secret.txt", content, "safe\n"); got != "" {
			t.Fatalf("unsafe rich diff = %q", got)
		}
	}

	old := strings.Repeat("unchanged\n", 12) + "form\ffeed\n" + strings.Repeat("unchanged\n", 12)
	updated := strings.Replace(old, "unchanged\n", "changed\n", 1)
	if got := boundedUnifiedDiff("safe-hunk.txt", old, updated); got == "" || strings.Contains(got, "\f") {
		t.Fatalf("safe hunk near unrelated unsafe text = %q", got)
	}
}

func TestStructuredPatchFileDiffsPreserveEmptyOperationsAndResultBudget(t *testing.T) {
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	changes := []structuredPatchChange{
		{kind: structuredPatchAdd, to: structuredPatchTarget{absolute: filepath.Join(root, "created"), relative: "created"}},
		{kind: structuredPatchDelete, from: structuredPatchTarget{absolute: filepath.Join(root, "deleted"), relative: "deleted"}},
		{kind: structuredPatchUpdate, from: structuredPatchTarget{absolute: filepath.Join(root, "from"), relative: "from"}, to: structuredPatchTarget{absolute: filepath.Join(root, "to"), relative: "to"}},
	}
	diffs := fileDiffsFromStructuredPatch(".", changes)
	if len(diffs) != 4 {
		t.Fatalf("empty create/delete/move diffs = %#v", diffs)
	}
	for _, diff := range diffs {
		if diff.Path == "" || (!diff.OldExists && !diff.NewExists) {
			t.Fatalf("invalid diff = %#v", diff)
		}
	}

	large := strings.Repeat("x", maxToolResultFileDiffBytes/3+1)
	budgeted := fileDiffsFromStructuredPatch(".", []structuredPatchChange{
		{kind: structuredPatchAdd, to: structuredPatchTarget{absolute: filepath.Join(root, "one")}, after: large},
		{kind: structuredPatchAdd, to: structuredPatchTarget{absolute: filepath.Join(root, "two")}, after: "tiny"},
		{kind: structuredPatchAdd, to: structuredPatchTarget{absolute: filepath.Join(root, "three")}, after: large},
		{kind: structuredPatchAdd, to: structuredPatchTarget{absolute: filepath.Join(root, "four")}, after: large},
	})
	if len(budgeted) != 3 || filepath.Base(budgeted[0].Path) != "one" || filepath.Base(budgeted[1].Path) != "two" || filepath.Base(budgeted[2].Path) != "three" {
		t.Fatalf("ordered aggregate file-diff budget = %#v", budgeted)
	}
}

func TestStructuredPatchFileDiffsKeepEligibleSameBasenameSibling(t *testing.T) {
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	diffs := fileDiffsFromStructuredPatch(".", []structuredPatchChange{
		{
			kind:  structuredPatchAdd,
			to:    structuredPatchTarget{absolute: filepath.Join(root, "a.go"), relative: "a.go"},
			after: strings.Repeat("x", maxToolPreviewBytes+1),
		},
		{
			kind:  structuredPatchAdd,
			to:    structuredPatchTarget{absolute: filepath.Join(root, "sub", "a.go"), relative: filepath.Join("sub", "a.go")},
			after: "package sub\n",
		},
	})
	if len(diffs) != 1 || diffs[0].Path != filepath.Join(root, "sub", "a.go") {
		t.Fatalf("same-basename rich diffs = %#v", diffs)
	}
}

func TestBoundedDiffPreservesOrdinaryUnicodeButRejectsObfuscatedSecrets(t *testing.T) {
	path := filepath.Join(t.TempDir(), "unicode.txt")
	for name, content := range map[string]string{
		"family emoji":              "family: 👨‍👩‍👧‍👦\n",
		"emoji variation selector":  "heart: ❤️\n",
		"combining grapheme joiner": "ordinary\u034fprose\n",
		"nonbreaking space":         "ordinary\u00a0prose\n",
		"byte order mark":           "\ufeffdocument\n",
		"soft hyphen":               "co\u00adoperate\n",
	} {
		t.Run(name, func(t *testing.T) {
			if _, ok := boundedFileDiff(path, "before\n", content, true, true); !ok {
				t.Fatalf("ordinary Unicode content was rejected: %q", content)
			}
			if preview := boundedUnifiedDiff("unicode.txt", "before\n", content); preview == "" {
				t.Fatal("ordinary Unicode preview was omitted")
			}
		})
	}

	secret := "sk-ant-api03-AAAABBBBCCCCDDDDEEEEFFFFGGGG"
	for name, separator := range map[string]string{
		"zero width space":          "\u200b",
		"zero width joiner":         "\u200d",
		"byte order mark":           "\ufeff",
		"soft hyphen":               "\u00ad",
		"nonbreaking space":         "\u00a0",
		"combining grapheme joiner": "\u034f",
		"variation selector":        "\ufe0f",
	} {
		t.Run("split "+name, func(t *testing.T) {
			obfuscated := secret[:20] + separator + secret[20:]
			if _, ok := boundedFileDiff(path, "before\n", obfuscated, true, true); ok {
				t.Fatalf("obfuscated credential produced a rich diff: %q", obfuscated)
			}
			if preview := boundedUnifiedDiff("secret.txt", "before\n", obfuscated); preview != "" {
				t.Fatalf("obfuscated credential produced preview: %q", preview)
			}
		})
	}
}

func TestWriteFileMarksSuppressedObfuscatedSecretAsRedacted(t *testing.T) {
	root := t.TempDir()
	secret := "sk-ant-api03-AAAABBBBCCCCDDDDEEEEFFFFGGGG"
	obfuscated := secret[:20] + "\u200b" + secret[20:]
	result := NewScopedWriteFileTool(root, nil).Run(t.Context(), map[string]any{
		"path": "secret.txt", "content": obfuscated,
	})
	if result.Status != StatusOK || len(result.ChangedFiles) != 1 || len(result.FileDiffs) != 0 || !result.Redacted {
		t.Fatalf("obfuscated-secret result = status=%s changed=%#v diffs=%#v redacted=%t", result.Status, result.ChangedFiles, result.FileDiffs, result.Redacted)
	}
}
