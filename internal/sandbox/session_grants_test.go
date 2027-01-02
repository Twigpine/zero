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

func TestSessionGrantThatFailsHalfwayLeavesNothing(t *testing.T) {
	workspace, first, parent := resolvedTempDir(t), resolvedTempDir(t), resolvedTempDir(t)
	for _, profile := range []RequestPermissionProfile{
		fileProfile([]string{first, filepath.Join(parent, "gone", "file")}, nil),
		fileProfile(nil, []string{first, filepath.Join(parent, "gone", "file")}),
		fileProfile([]string{first}, []string{filepath.Join(parent, "gone", "file")}),
	} {
		grants := NewSessionGrants()
		engine := turnEngine(workspace).WithSessionGrants(grants)
		if _, err := engine.GrantRequestPermissions(profile, PermissionGrantScopeSession); err == nil {
			t.Fatal("a folder that is gone was granted")
		}
		for name, engine := range map[string]*Engine{"same turn": engine, "next turn": turnEngine(workspace).WithSessionGrants(grants)} {
			if engine.CoversRequestPermissions(fileProfile([]string{first}, nil)) || len(engine.Scope().ReadRoots()) != 1 {
				t.Errorf("%s: a part of the failed approval stayed", name)
			}
		}
	}
}

// The user approved the place the link led to. Neither the Scope nor the policy may
// look at the link again.
func TestSessionGrantThroughALinkKeepsThePlaceItLedTo(t *testing.T) {
	workspace, parent, approved, elsewhere := resolvedTempDir(t), resolvedTempDir(t), resolvedTempDir(t), resolvedTempDir(t)
	link := filepath.Join(parent, "link")
	if err := os.Symlink(approved, link); err != nil {
		t.Skipf("symlinks are not available: %v", err)
	}
	grants := NewSessionGrants()
	first := turnEngine(workspace).WithSessionGrants(grants)
	if _, err := first.GrantRequestPermissions(fileProfile(nil, []string{link}), PermissionGrantScopeSession); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(link); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(elsewhere, link); err != nil {
		t.Fatal(err)
	}
	for name, engine := range map[string]*Engine{"same turn": first, "next turn": turnEngine(workspace).WithSessionGrants(grants)} {
		if !engine.CoversRequestPermissions(fileProfile(nil, []string{approved})) {
			t.Errorf("%s: the approved folder is missing", name)
		}
		if engine.CoversRequestPermissions(fileProfile(nil, []string{elsewhere})) {
			t.Errorf("%s: the approval followed the link", name)
		}
	}
}

// The answer comes after the question, and what was asked about may have changed.
func TestPreparedGrantFailsWhenItsPathChanged(t *testing.T) {
	for _, scope := range []PermissionGrantScope{PermissionGrantScopeTurn, PermissionGrantScopeSession} {
		for _, name := range []string{"folder", "folder/file", "folder/new"} {
			for _, change := range []string{"removed", "link"} {
				t.Run(string(scope)+"/"+name+"/"+change, func(t *testing.T) {
					workspace, parent, elsewhere := resolvedTempDir(t), resolvedTempDir(t), resolvedTempDir(t)
					folder := filepath.Join(parent, "folder")
					if err := os.Mkdir(folder, 0o755); err != nil {
						t.Fatal(err)
					}
					for _, file := range []string{filepath.Join(folder, "file"), filepath.Join(elsewhere, "file")} {
						if err := os.WriteFile(file, nil, 0o600); err != nil {
							t.Fatal(err)
						}
					}
					path := filepath.Join(parent, filepath.FromSlash(name))
					grant, err := PrepareGrant(fileProfile([]string{path}, []string{path}))
					if err != nil {
						t.Fatal(err)
					}
					if err := os.RemoveAll(folder); err != nil {
						t.Fatal(err)
					}
					if change == "link" {
						if err := os.Symlink(elsewhere, folder); err != nil {
							t.Skipf("symlinks are not available: %v", err)
						}
					}
					engine := turnEngine(workspace)
					if _, err := engine.GrantPrepared(grant, scope); err == nil {
						t.Fatal("the changed path was granted")
					}
					if roots := append(engine.Scope().Roots(), engine.Scope().ReadRoots()...); len(roots) != 2 {
						t.Errorf("scope has %v", roots)
					}
					if policy := engine.effectivePolicy(engine.policy); len(policy.AllowRead)+len(policy.AllowWrite) != 0 {
						t.Errorf("policy allows %v %v", policy.AllowRead, policy.AllowWrite)
					}
				})
			}
		}
	}
}

// Scope roots are directories, so an approved file opens its folder. That holds for
// the turn it was approved in, and the next turn must not differ.
func TestSessionApprovalOfAFileOpensItsFolder(t *testing.T) {
	workspace, folder := resolvedTempDir(t), resolvedTempDir(t)
	grants := NewSessionGrants()
	first := turnEngine(workspace).WithSessionGrants(grants)
	if _, err := first.GrantRequestPermissions(fileProfile(nil, []string{filepath.Join(folder, "a.txt")}), PermissionGrantScopeSession); err != nil {
		t.Fatal(err)
	}
	for name, engine := range map[string]*Engine{"same turn": first, "next turn": turnEngine(workspace).WithSessionGrants(grants)} {
		if !engine.CoversRequestPermissions(fileProfile(nil, []string{filepath.Join(folder, "b.txt")})) {
			t.Errorf("%s: a file next to the approved one is not covered", name)
		}
		if engine.CoversRequestPermissions(fileProfile(nil, []string{filepath.Join(filepath.Dir(folder), "c.txt")})) {
			t.Errorf("%s: the folder above was opened", name)
		}
	}
}

func TestFolderRemovedBeforeItIsPreparedDoesNotOpenItsParent(t *testing.T) {
	for _, access := range []string{"read", "write"} {
		t.Run(access, func(t *testing.T) {
			folder := filepath.Join(resolvedTempDir(t), "client")
			if err := os.Mkdir(folder, 0o755); err != nil {
				t.Fatal(err)
			}
			request := fileProfile([]string{folder}, nil)
			if access == "write" {
				request = fileProfile(nil, []string{folder})
			}
			settled, err := RequestPermissionGrantProfile(request)
			if err != nil {
				t.Fatal(err)
			}
			if err := os.Remove(folder); err != nil {
				t.Fatal(err)
			}
			engine := turnEngine(resolvedTempDir(t))
			grant := PrepareGrantRoots(settled)
			if _, err := engine.GrantPrepared(grant, PermissionGrantScopeSession); err == nil {
				t.Error("the removed folder was granted")
			}
			for _, root := range append(append([]string{}, grant.read...), grant.write...) {
				if root != folder {
					t.Errorf("prepared to open %s, want only %s", root, folder)
				}
			}
		})
	}
}

// The folder is replaced by a link within the turn. What the link leads to was never
// approved, whether it is named through the link or directly.
func TestRedirectedRootOpensNothingWithinTheTurn(t *testing.T) {
	for name, write := range map[string]bool{"read": false, "write": true} {
		t.Run(name, func(t *testing.T) {
			workspace, parent, elsewhere := resolvedTempDir(t), resolvedTempDir(t), resolvedTempDir(t)
			folder := filepath.Join(parent, "folder")
			if err := os.Mkdir(folder, 0o755); err != nil {
				t.Fatal(err)
			}
			profile := fileProfile([]string{folder}, nil)
			if write {
				profile = fileProfile(nil, []string{folder})
			}
			grants := NewSessionGrants()
			if _, err := turnEngine(workspace).WithSessionGrants(grants).GrantRequestPermissions(profile, PermissionGrantScopeSession); err != nil {
				t.Fatal(err)
			}
			engine := turnEngine(workspace).WithSessionGrants(grants)
			allowed := func(path string) bool {
				if write {
					return engine.CoversRequestPermissions(fileProfile(nil, []string{path}))
				}
				return engine.CoversRequestPermissions(fileProfile([]string{path}, nil))
			}
			if !allowed(filepath.Join(folder, "x")) {
				t.Fatal("the approved folder is blocked")
			}
			if err := os.Remove(folder); err != nil {
				t.Fatal(err)
			}
			if err := os.Symlink(elsewhere, folder); err != nil {
				t.Skipf("cannot make a link: %v", err)
			}
			for _, path := range []string{filepath.Join(folder, "x"), filepath.Join(elsewhere, "x")} {
				if allowed(path) {
					t.Errorf("%s is allowed", path)
				}
			}
			for _, root := range engine.Scope().ReadRoots() {
				if root == folder {
					t.Error("the scope still hands out the redirected root")
				}
			}
			if !allowed(filepath.Join(workspace, "x")) {
				t.Error("the workspace is blocked")
			}
		})
	}
}
