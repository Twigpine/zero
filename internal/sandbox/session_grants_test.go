package sandbox

import (
	"os"
	"path/filepath"
	"testing"
)

// turnEngine is what a surface with one engine per turn builds. The Scope is made
// by hand because NewScope opens the temporary directory, where the test runs.
func turnEngine(workspace string) *Engine {
	return NewEngine(EngineOptions{WorkspaceRoot: workspace, Scope: &Scope{workspaceRoot: workspace}})
}

func fileProfile(read []string, write []string) RequestPermissionProfile {
	return RequestPermissionProfile{FileSystem: &FileSystemPermissions{Read: read, Write: write}}
}

func TestSessionGrantsReachTheEngineOfTheNextTurn(t *testing.T) {
	workspace, readDir, writeDir, turnDir := resolvedTempDir(t), resolvedTempDir(t), resolvedTempDir(t), resolvedTempDir(t)
	enabled := true
	network := RequestPermissionProfile{Network: &NetworkPermissions{Enabled: &enabled}}
	grants := NewSessionGrants()

	first := turnEngine(workspace).WithSessionGrants(grants)
	if _, err := first.GrantForSession(GrantInput{ToolName: "fetch", Decision: GrantAllow}); err != nil {
		t.Fatal(err)
	}
	first.GrantCommandPrefixForSession("exec_command", []string{"git", "push"})
	for _, profile := range []RequestPermissionProfile{network, fileProfile([]string{readDir}, nil), fileProfile(nil, []string{writeDir})} {
		if _, err := first.GrantRequestPermissions(profile, PermissionGrantScopeSession); err != nil {
			t.Fatal(err)
		}
	}
	// Approved for one turn only, and that turn never cleaned up.
	if _, err := first.GrantRequestPermissions(fileProfile(nil, []string{turnDir}), PermissionGrantScopeTurn); err != nil {
		t.Fatal(err)
	}

	check := func(name string, engine *Engine, want bool) {
		t.Helper()
		if got := engine.lookupSessionGrant("fetch", "").Matched; got != want {
			t.Errorf("%s: tool approval = %v, want %v", name, got, want)
		}
		if _, got := engine.LookupCommandPrefixForSession("exec_command", []string{"git", "push", "origin"}); got != want {
			t.Errorf("%s: command prefix approval = %v, want %v", name, got, want)
		}
		if got := engine.CoversRequestPermissions(network); got != want {
			t.Errorf("%s: network approval = %v, want %v", name, got, want)
		}
		if got := engine.CoversRequestPermissions(fileProfile([]string{readDir}, nil)); got != want {
			t.Errorf("%s: read approval = %v, want %v", name, got, want)
		}
		if got := engine.CoversRequestPermissions(fileProfile(nil, []string{writeDir})); got != want {
			t.Errorf("%s: write approval = %v, want %v", name, got, want)
		}
		if got := containsString(engine.Scope().Roots(), writeDir); got != want {
			t.Errorf("%s: write root in scope = %v, want %v", name, got, want)
		}
		if containsString(engine.Scope().Roots(), readDir) {
			t.Errorf("%s: a read approval became a write root", name)
		}
		if engine.CoversRequestPermissions(fileProfile(nil, []string{turnDir})) {
			t.Errorf("%s: an approval for one turn outlived it", name)
		}
	}
	check("next turn", turnEngine(workspace).WithSessionGrants(grants), true)
	check("another session", turnEngine(workspace).WithSessionGrants(NewSessionGrants()), false)
	check("no session", turnEngine(workspace), false)
}

func TestSessionGrantsDropAPathThatALinkRedirected(t *testing.T) {
	workspace, parent, elsewhere := resolvedTempDir(t), resolvedTempDir(t), resolvedTempDir(t)
	folder, file := filepath.Join(parent, "folder"), filepath.Join(parent, "files", "new.txt")
	for _, dir := range []string{folder, filepath.Dir(file)} {
		if err := os.Mkdir(dir, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	target := filepath.Join(elsewhere, "target.txt")
	if err := os.WriteFile(target, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	grants := NewSessionGrants()
	denied := fileProfile(nil, nil)
	denied.FileSystem.DenyRead = []string{folder}
	for _, profile := range []RequestPermissionProfile{fileProfile([]string{folder}, []string{folder}), fileProfile(nil, []string{file}), denied} {
		if _, err := turnEngine(workspace).WithSessionGrants(grants).GrantRequestPermissions(profile, PermissionGrantScopeSession); err != nil {
			t.Fatal(err)
		}
	}
	if engine := turnEngine(workspace).WithSessionGrants(grants); !engine.CoversRequestPermissions(fileProfile(nil, []string{file})) {
		t.Fatal("an approved file that does not exist yet was dropped")
	}

	// Both approved places now lead to a folder the user was never asked about.
	if err := os.Remove(folder); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(elsewhere, folder); err != nil {
		t.Skipf("symlinks are not available: %v", err)
	}
	if err := os.Symlink(target, file); err != nil {
		t.Fatal(err)
	}
	engine := turnEngine(workspace).WithSessionGrants(grants)
	if engine.CoversRequestPermissions(fileProfile(nil, []string{target})) || engine.CoversRequestPermissions(fileProfile(nil, []string{folder})) {
		t.Error("an approval followed a link to another folder")
	}
	for _, root := range append(engine.Scope().Roots(), engine.Scope().ReadRoots()...) {
		if root != workspace && root != filepath.Dir(file) {
			t.Errorf("scope got %q", root)
		}
	}
	policy := engine.effectivePolicy(engine.policy)
	for _, allowed := range resolvePolicyPaths(append(policy.AllowRead, policy.AllowWrite...)) {
		if pathWithinRoot(elsewhere, allowed) {
			t.Errorf("policy allows %q", allowed)
		}
	}
	if !containsString(policy.DenyRead, folder) {
		t.Error("the denied path was dropped as well")
	}

	// The approval does not come back when the folder does.
	if err := os.Remove(folder); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(folder, 0o755); err != nil {
		t.Fatal(err)
	}
	if turnEngine(workspace).WithSessionGrants(grants).CoversRequestPermissions(fileProfile(nil, []string{folder})) {
		t.Error("a dropped approval came back")
	}
}
