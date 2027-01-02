package tools

import (
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"testing"
)

func TestMutationTargets(t *testing.T) {
	root := t.TempDir()
	cases := []struct {
		tool string
		args map[string]any
		want []string
	}{
		{"write_file", map[string]any{"path": "a/b.txt", "content": "x"}, []string{"a/b.txt"}},
		{"edit_file", map[string]any{"path": "c.txt", "old_string": "x", "new_string": "y"}, []string{"c.txt"}},
		{"apply_patch", map[string]any{"patch": "--- a/d.txt\n+++ b/d.txt\n@@ -1 +1 @@\n-x\n+y\n"}, []string{"d.txt"}},
		{"apply_patch", map[string]any{"patch": "*** Begin Patch\n*** Add File: nested/new.txt\n+x\n*** Update File: old.txt\n*** Move to: moved.txt\n@@\n-old\n+new\n*** End Patch\n"}, []string{"nested/new.txt", "old.txt", "moved.txt"}},
		{"bash", map[string]any{"command": "echo hi"}, nil},
		{"read_file", map[string]any{"path": "e.txt"}, nil},
		{"grep", map[string]any{"pattern": "x"}, nil},
	}
	for _, tc := range cases {
		got := MutationTargets(root, tc.tool, tc.args)
		if !reflect.DeepEqual(got, tc.want) {
			t.Errorf("%s: got %v, want %v", tc.tool, got, tc.want)
		}
	}
}

func TestMutationTargetsResolvesAliasKeys(t *testing.T) {
	root := t.TempDir()
	cases := []struct {
		name string
		tool string
		args map[string]any
		want []string
	}{
		{"write_file file alias", "write_file", map[string]any{"file": "x.go", "content": "x"}, []string{"x.go"}},
		{"write_file file_path alias", "write_file", map[string]any{"file_path": "y.go", "content": "x"}, []string{"y.go"}},
		{"write_file filename alias", "write_file", map[string]any{"filename": "z.go", "content": "x"}, []string{"z.go"}},
		{"edit_file file alias", "edit_file", map[string]any{"file": "e.go", "old_string": "a", "new_string": "b"}, []string{"e.go"}},
		{"apply_patch diff alias", "apply_patch", map[string]any{"diff": "--- a/d.txt\n+++ b/d.txt\n@@ -1 +1 @@\n-x\n+y\n"}, []string{"d.txt"}},
	}
	for _, tc := range cases {
		got := MutationTargets(root, tc.tool, tc.args)
		if !reflect.DeepEqual(got, tc.want) {
			t.Errorf("%s: got %v, want %v", tc.name, got, tc.want)
		}
	}
}

func TestMutationTargetsSkipsProtectedCredentialMutations(t *testing.T) {
	root := t.TempDir()
	token := filepath.Join(root, "bridge-token")
	if err := os.WriteFile(token, []byte("secret"), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("ZERO_DAEMON_REMOTE_TOKEN", "")
	t.Setenv("ZERO_DAEMON_REMOTE_TOKEN_FILE", token)
	t.Setenv("ZERO_INTERNAL_DAEMON_REMOTE_TOKEN_FILE_RESOLVED", "")
	t.Setenv("ZERO_INTERNAL_DAEMON_REMOTE_TOKEN_FILE_IDENTITY", "")
	for _, tool := range []string{"write_file", "edit_file"} {
		if targets := MutationTargets(root, tool, map[string]any{"path": "bridge-token"}); len(targets) != 0 {
			t.Fatalf("%s protected checkpoint targets = %v, want none", tool, targets)
		}
	}
}

func TestMutationTargetsRejectsEscapingPaths(t *testing.T) {
	root := t.TempDir()
	if got := MutationTargets(root, "write_file", map[string]any{"path": "../escape.txt", "content": "x"}); len(got) != 0 {
		t.Errorf("expected no targets for escaping path, got %v", got)
	}
	// apply_patch must also reject a patch whose paths escape the workspace, so it
	// never returns an out-of-workspace checkpoint target.
	escapePatch := "--- a/../escape.txt\n+++ b/../escape.txt\n@@ -1 +1 @@\n-one\n+two\n"
	if got := MutationTargets(root, "apply_patch", map[string]any{"patch": escapePatch}); len(got) != 0 {
		t.Errorf("expected no targets for escaping apply_patch, got %v", got)
	}
	structuredEscapePatch := "*** Begin Patch\n*** Add File: ../escape.txt\n+x\n*** End Patch\n"
	if got := MutationTargets(root, "apply_patch", map[string]any{"patch": structuredEscapePatch}); len(got) != 0 {
		t.Errorf("expected no targets for escaping structured apply_patch, got %v", got)
	}
}

// Finding 3: with cwd != ".", apply_patch's MutationTargets must return
// WORKSPACE-relative paths (cwd-prefixed), not paths relative to the patch cwd —
// otherwise /rewind snapshots the wrong (workspace-root-relative) path.
func TestMutationTargetsApplyPatchPrefixesCwd(t *testing.T) {
	root := t.TempDir()
	// cwd must exist for the patch to be applicable; MutationTargets resolves it
	// the same way apply_patch does (resolveWorkspacePath -> EvalSymlinks).
	if err := os.MkdirAll(filepath.Join(root, "sub", "dir"), 0o755); err != nil {
		t.Fatal(err)
	}
	patch := "--- a/d.txt\n+++ b/d.txt\n@@ -1 +1 @@\n-x\n+y\n"

	got := MutationTargets(root, "apply_patch", map[string]any{"patch": patch, "cwd": "sub/dir"})
	want := []string{"sub/dir/d.txt"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("got %v, want %v", got, want)
	}

	structuredPatch := "*** Begin Patch\n*** Update File: d.txt\n@@\n-x\n+y\n*** End Patch\n"
	got = MutationTargets(root, "apply_patch", map[string]any{"patch": structuredPatch, "cwd": "sub/dir"})
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("structured cwd: got %v, want %v", got, want)
	}

	// cwd "." (the default) must keep paths unprefixed.
	got = MutationTargets(root, "apply_patch", map[string]any{"patch": patch, "cwd": "."})
	if !reflect.DeepEqual(got, []string{"d.txt"}) {
		t.Fatalf("cwd=.: got %v, want [d.txt]", got)
	}

	// Absent cwd behaves like ".".
	got = MutationTargets(root, "apply_patch", map[string]any{"patch": patch})
	if !reflect.DeepEqual(got, []string{"d.txt"}) {
		t.Fatalf("no cwd: got %v, want [d.txt]", got)
	}
}

// The names have to be those the tool writes, or /rewind cannot bring the files back.
func TestMutationTargetsApplyPatchQuotedAndRenamed(t *testing.T) {
	root := t.TempDir()
	for _, test := range []struct {
		patch string
		want  []string
	}{
		{"diff --git \"a/caf\\303\\251 notes.txt\" \"b/caf\\303\\251 notes.txt\"\nnew file mode 100644\n", []string{"café notes.txt"}},
		{"diff --git a/my notes.txt b/old/my notes.txt\nsimilarity index 100%\nrename from my notes.txt\nrename to old/my notes.txt\n", []string{"my notes.txt", "old/my notes.txt"}},
	} {
		got := MutationTargets(root, "apply_patch", map[string]any{"patch": test.patch})
		for _, want := range test.want {
			if !slices.Contains(got, want) {
				t.Errorf("got %q, want %q in it for\n%s", got, want, test.patch)
			}
		}
	}
}

func TestStripPatchPrefixStripsOnlyOne(t *testing.T) {
	root := t.TempDir()
	// A workspace file under a directory literally named "b".
	got := MutationTargets(root, "apply_patch", map[string]any{
		"patch": "--- a/b/foo.txt\n+++ b/b/foo.txt\n@@ -1 +1 @@\n-x\n+y\n",
	})
	if len(got) != 1 || got[0] != "b/foo.txt" {
		t.Fatalf("expected [b/foo.txt], got %v", got)
	}
}

func TestApplyPatchRejectsDisagreeingExecutorOperationPaths(t *testing.T) {
	for _, tc := range []struct {
		name  string
		patch string
	}{
		{
			name: "delete header disagrees with diff git",
			patch: "diff --git a/decoy.txt b/decoy.txt\n" +
				"deleted file mode 100644\n" +
				"--- a/secret.txt\n" +
				"+++ /dev/null\n" +
				"@@ -1 +0,0 @@\n" +
				"-secret\n",
		},
		{
			name: "unmatched a b prefixes",
			patch: "diff --git a/secret.txt secret.txt\n" +
				"--- a/secret.txt\n" +
				"+++ secret.txt\n" +
				"@@ -1 +1 @@\n" +
				"-secret\n" +
				"+changed\n",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			prepared, err := prepareApplyPatchArguments(map[string]any{"patch": tc.patch})
			if err == nil {
				t.Fatalf("prepare patch = %#v, want disagreement error", prepared)
			}
		})
	}
}
