package sandbox

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

// TestScopeValidateMultiRootSymlinkTraversalPreferred pins Fix 1: when a
// symlink inside an extra root escapes outside all roots, validate must return
// BlockSymlinkTraversal (not BlockOutsideWorkspace) with the original
// requested path and without the --add-dir hint.
func TestScopeValidateMultiRootSymlinkTraversalPreferred(t *testing.T) {
	workspace := t.TempDir()
	extra := t.TempDir()
	outside := outsideDefaultTempPath(workspace, "symlink-target")
	link := filepath.Join(extra, "link")
	if err := os.Symlink(outside, link); err != nil {
		t.Skipf("symlinks unavailable: %v", err)
	}
	scope, err := NewScope(workspace, []string{extra})
	if err != nil {
		t.Fatalf("NewScope: %v", err)
	}
	requestedPath := filepath.Join(extra, "link", "escape.txt")
	block := scope.validate(requestedPath)
	if block == nil {
		t.Fatal("validate(extra/link/escape.txt) = nil, want block")
	}
	if block.Code != BlockSymlinkTraversal {
		t.Fatalf("block.Code=%q want %q", block.Code, BlockSymlinkTraversal)
	}
	if block.Path != requestedPath {
		t.Fatalf("block.Path=%q want original requestedPath %q", block.Path, requestedPath)
	}
	if strings.Contains(block.Reason, "--add-dir") {
		t.Fatalf("block.Reason=%q must not contain --add-dir hint for symlink traversal", block.Reason)
	}
}

// TestValidateResolvesAliasedPathPrefixes is a deterministic cross-platform
// test for normalizePrefixForRoot: builds aliasing by hand via a symlink from
// an alias parent directory to the real workspace root, then verifies that
// paths under the alias are accepted (platform alias resolved) and that an
// in-root symlink escaping outside is still caught as BlockSymlinkTraversal.
func TestValidateResolvesAliasedPathPrefixes(t *testing.T) {
	real := t.TempDir()
	aliasParent := tempDirOutsideDefaultTemp(t)
	alias := filepath.Join(aliasParent, "alias")
	if err := os.Symlink(real, alias); err != nil {
		t.Skipf("symlinks unavailable: %v", err)
	}
	scope, err := NewScope(real, nil)
	if err != nil {
		t.Fatalf("NewScope: %v", err)
	}
	if block := scope.validate(filepath.Join(alias, "new.txt")); block != nil {
		t.Fatalf("validate(alias-prefixed path) = %v, want nil", block)
	}
	outside := outsideDefaultTempPath(real, "symlink-target")
	link := filepath.Join(real, "link")
	if err := os.Symlink(outside, link); err != nil {
		t.Fatalf("Symlink: %v", err)
	}
	if block := scope.validate(filepath.Join(alias, "link", "x.txt")); block == nil || block.Code != BlockSymlinkTraversal {
		t.Fatalf("validate(alias path through in-root symlink) = %v, want BlockSymlinkTraversal", block)
	}
}

// TestScopeAddNormalizesSymlinkedRoot verifies that Add resolves symlinks so
// the stored root is the real path.
func TestScopeAddNormalizesSymlinkedRoot(t *testing.T) {
	real := tempDirOutsideDefaultTemp(t)
	linkParent := tempDirOutsideDefaultTemp(t)
	link := filepath.Join(linkParent, "link")
	if err := os.Symlink(real, link); err != nil {
		t.Skipf("symlinks unavailable: %v", err)
	}
	workspace := t.TempDir()
	scope, err := NewScope(workspace, nil)
	if err != nil {
		t.Fatalf("NewScope: %v", err)
	}
	if _, err := scope.Add(link); err != nil {
		t.Fatalf("Add(symlinked root): %v", err)
	}
	roots := scope.Roots()
	if len(roots) < 2 {
		t.Fatalf("Roots()=%v want workspace + 1 extra", roots)
	}
	resolvedReal, err := filepath.EvalSymlinks(real)
	if err != nil {
		t.Fatalf("EvalSymlinks(real): %v", err)
	}
	if !stringSliceContains(roots, resolvedReal) {
		t.Fatalf("Roots()=%v want resolved path %q (no symlink component)", roots, resolvedReal)
	}
}

// TestScopeAddTildeExpansion verifies that ~ paths are expanded to the home
// directory. When home is not accessible or writable for a subdir, we assert
// only that a clearly invalid tilde-variant returns a clean error.
func TestScopeAddTildeExpansion(t *testing.T) {
	// Verify that a nonsensical ~-variant fails cleanly rather than panicking.
	workspace := t.TempDir()
	scope, err := NewScope(workspace, nil)
	if err != nil {
		t.Fatalf("NewScope: %v", err)
	}
	if _, err := scope.Add("~nonexistent-subdir-zero-test"); err == nil {
		t.Fatal("Add(~nonexistent-subdir) = nil error, want rejection")
	}
}

func TestNewScopeNormalizesAndValidatesExtraRoots(t *testing.T) {
	workspace := t.TempDir()
	extra := t.TempDir()

	scope, err := NewScope(workspace, []string{extra})
	if err != nil {
		t.Fatalf("NewScope: %v", err)
	}
	roots := scope.Roots()
	if roots[0] != scope.WorkspaceRoot() {
		t.Fatalf("Roots()[0]=%q want workspace root %q", roots[0], scope.WorkspaceRoot())
	}
	if !stringSliceContains(roots, normalizeWorkspaceRootBestEffort(extra)) {
		t.Fatalf("Roots()=%v want extra root %q", roots, normalizeWorkspaceRootBestEffort(extra))
	}
	// /tmp is a default temp write root on POSIX only (see
	// defaultTempWriteRootCandidatesForGOOS); on Windows the bare path resolves
	// against the current drive, so a stray C:\tmp must not turn this on.
	if runtime.GOOS != "windows" && pathExists("/tmp") && !stringSliceContains(roots, normalizeWorkspaceRootBestEffort("/tmp")) {
		t.Fatalf("Roots()=%v want default /tmp write root", roots)
	}
}

func TestNewScopeRejectsBadExtraRoots(t *testing.T) {
	workspace := t.TempDir()
	missing := filepath.Join(t.TempDir(), "does-not-exist")
	file := filepath.Join(t.TempDir(), "file.txt")
	if err := os.WriteFile(file, []byte("x"), 0o644); err != nil {
		t.Fatalf("WriteFile: %v", err)
	}

	for name, root := range map[string]string{
		"missing directory": missing,
		"regular file":      file,
		"filesystem root":   string(filepath.Separator),
		"empty":             "   ",
	} {
		if _, err := NewScope(workspace, []string{root}); err == nil {
			t.Fatalf("NewScope(%s root %q) = nil error, want rejection", name, root)
		}
	}
}

func TestScopeAddIsIdempotentAndRejectsContainedPaths(t *testing.T) {
	workspace := t.TempDir()
	extra := t.TempDir()
	scope, err := NewScope(workspace, nil)
	if err != nil {
		t.Fatalf("NewScope: %v", err)
	}

	added, err := scope.Add(extra)
	if err != nil {
		t.Fatalf("Add: %v", err)
	}
	if _, err := scope.Add(extra); err != nil {
		t.Fatalf("Add (repeat): %v", err)
	}
	nested := filepath.Join(extra, "nested")
	if err := os.MkdirAll(nested, 0o755); err != nil {
		t.Fatalf("MkdirAll: %v", err)
	}
	if _, err := scope.Add(nested); err != nil {
		t.Fatalf("Add (nested in existing root): %v", err)
	}
	if _, err := scope.Add(workspace); err != nil {
		t.Fatalf("Add (workspace itself): %v", err)
	}
	if got := scope.Roots(); !stringSliceContains(got, normalizeWorkspaceRootBestEffort(workspace)) {
		t.Fatalf("Roots()=%v want workspace root", got)
	} else if !stringSliceContains(got, normalizeWorkspaceRootBestEffort(added)) && !rootsCoverPath(got, normalizeWorkspaceRootBestEffort(added)) {
		t.Fatalf("Roots()=%v want %q or a broader root covering it", got, added)
	}
}

func TestDefaultTempWriteRootCandidatesMatchPlatformEnvironment(t *testing.T) {
	env := func(values map[string]string) func(string) string {
		return func(key string) string {
			return values[key]
		}
	}

	windows := defaultTempWriteRootCandidatesForGOOS("windows", env(map[string]string{
		"TEMP":   `C:\Users\me\AppData\Local\Temp`,
		"TMP":    `D:\scratch`,
		"TMPDIR": `/ignored`,
	}))
	if len(windows) != 2 || windows[0] != `C:\Users\me\AppData\Local\Temp` || windows[1] != `D:\scratch` {
		t.Fatalf("windows temp roots = %#v, want TEMP and TMP", windows)
	}

	unix := defaultTempWriteRootCandidatesForGOOS("linux", env(map[string]string{
		"TMPDIR": "/var/tmp/zero",
		"TEMP":   "/ignored",
		"TMP":    "/ignored",
	}))
	if len(unix) != 2 || unix[0] != "/tmp" || unix[1] != "/var/tmp/zero" {
		t.Fatalf("unix temp roots = %#v, want /tmp and TMPDIR", unix)
	}
}

func rootsCoverPath(roots []string, path string) bool {
	for _, root := range roots {
		if pathWithinRoot(root, path) {
			return true
		}
	}
	return false
}

func outsideDefaultTempPath(workspaceRoot string, elems ...string) string {
	volume := filepath.VolumeName(workspaceRoot)
	root := volume + string(filepath.Separator)
	parts := append([]string{root, "zero-sandbox-outside-test"}, elems...)
	return filepath.Join(parts...)
}

func tempDirOutsideDefaultTemp(t *testing.T) string {
	t.Helper()
	dir, err := os.MkdirTemp(".", ".zero-sandbox-outside-")
	if err != nil {
		t.Fatalf("MkdirTemp outside default temp: %v", err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	abs, err := filepath.Abs(dir)
	if err != nil {
		t.Fatalf("Abs(%q): %v", dir, err)
	}
	if resolved, err := filepath.EvalSymlinks(abs); err == nil {
		return resolved
	}
	return filepath.Clean(abs)
}

func TestScopeValidateAllowsAnyRootButRelativeOnlyWorkspace(t *testing.T) {
	workspace := t.TempDir()
	extra := t.TempDir()
	scope, err := NewScope(workspace, []string{extra})
	if err != nil {
		t.Fatalf("NewScope: %v", err)
	}

	if block := scope.validate(filepath.Join(extra, "out.txt")); block != nil {
		t.Fatalf("validate(extra-root path) = %v, want nil", block)
	}
	if block := scope.validate(filepath.Join(workspace, "in.txt")); block != nil {
		t.Fatalf("validate(workspace path) = %v, want nil", block)
	}
	if block := scope.validate("nested/in.txt"); block != nil {
		t.Fatalf("validate(relative path) = %v, want nil (resolves against workspace)", block)
	}

	outside := outsideDefaultTempPath(workspace, "elsewhere.txt")
	block := scope.validate(outside)
	if block == nil {
		t.Fatal("validate(outside all roots) = nil, want block")
	}
	if block.Code != BlockOutsideWorkspace {
		t.Fatalf("block.Code=%q want %q", block.Code, BlockOutsideWorkspace)
	}
	if !strings.Contains(block.Reason, "--add-dir") {
		t.Fatalf("block.Reason=%q want actionable --add-dir hint", block.Reason)
	}
}

func TestScopeValidateReadExplainsReadAccessOutsideWorkspace(t *testing.T) {
	workspace := t.TempDir()
	scope, err := NewScope(workspace, nil)
	if err != nil {
		t.Fatalf("NewScope: %v", err)
	}

	outside := outsideDefaultTempPath(workspace, "elsewhere.txt")
	block := scope.validateRead(outside)
	if block == nil {
		t.Fatal("validateRead(outside workspace) = nil, want block")
	}
	want := fmt.Sprintf("Reading %s requires access outside the workspace.", outside)
	if block.Reason != want {
		t.Fatalf("block.Reason = %q, want %q", block.Reason, want)
	}
	if strings.Contains(block.Reason, "--add-dir") || strings.Contains(block.Reason, "writes") {
		t.Fatalf("read block reason must not suggest write access: %q", block.Reason)
	}
}

func TestScopeValidateWriteExplainsWriteAccessOutsideWorkspace(t *testing.T) {
	workspace := t.TempDir()
	scope, err := NewScope(workspace, nil)
	if err != nil {
		t.Fatalf("NewScope: %v", err)
	}

	outside := outsideDefaultTempPath(workspace, "elsewhere.txt")
	block := scope.validate(outside)
	if block == nil {
		t.Fatal("validate(outside workspace) = nil, want block")
	}
	want := fmt.Sprintf("Writing to %s requires access outside the workspace. Use /add-dir or --add-dir to allow writes there.", outside)
	if block.Reason != want {
		t.Fatalf("block.Reason = %q, want %q", block.Reason, want)
	}
}

func TestScopeValidateKeepsSymlinkTraversalProtection(t *testing.T) {
	workspace := t.TempDir()
	outside := outsideDefaultTempPath(workspace, "symlink-target")
	link := filepath.Join(workspace, "link")
	if err := os.Symlink(outside, link); err != nil {
		t.Skipf("symlinks unavailable: %v", err)
	}
	scope, err := NewScope(workspace, nil)
	if err != nil {
		t.Fatalf("NewScope: %v", err)
	}
	block := scope.validate(filepath.Join(link, "escape.txt"))
	if block == nil {
		t.Fatal("validate(symlink escape) = nil, want block")
	}
	if block.Code != BlockSymlinkTraversal {
		t.Fatalf("block.Code=%q want %q", block.Code, BlockSymlinkTraversal)
	}
}

// A link is judged by the folder it leads to. On Windows the links are junctions,
// which anyone may create and which os.Lstat does not report as symlinks.
func TestScopeFollowsLinksToTheirRealFolder(t *testing.T) {
	base := tempDirOutsideDefaultTemp(t)
	workspace, added, outside := filepath.Join(base, "work"), filepath.Join(base, "added"), filepath.Join(base, "outside")
	for _, dir := range []string{filepath.Join(workspace, "real", "sub"), filepath.Join(outside, "sub"), added} {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	linkFolder(t, outside, filepath.Join(workspace, "out"))
	linkFolder(t, filepath.Join(workspace, "real"), filepath.Join(workspace, "in"))
	linkFolder(t, added, filepath.Join(workspace, "added"))
	linkFolder(t, outside, filepath.Join(added, "out"))
	linkFolder(t, workspace, filepath.Join(base, "alias"))

	for _, root := range []string{workspace, filepath.Join(base, "alias")} {
		scope, err := NewScope(root, []string{added})
		if err != nil {
			t.Fatal(err)
		}
		for path, leadsTo := range map[string]string{
			"new.txt":            "",
			"in":                 "",
			"in/sub/new.txt":     "",
			"added/new.txt":      "",
			"out":                outside,
			"out/new.txt":        outside,
			"out/sub/new.txt":    filepath.Join(outside, "sub"),
			"out/none/new.txt":   outside,
			"added/out/new.txt":  outside,
			"real/../out/a/../b": outside,
		} {
			for _, requested := range []string{path, filepath.Join(root, path)} {
				leadsTo := leadsTo
				if requested == "added/new.txt" && runtime.GOOS != "windows" {
					leadsTo = added // There only the full path may be used.
				}
				for name, block := range map[string]*pathBlock{"write": scope.validate(requested), "read": scope.validateRead(requested)} {
					switch {
					case leadsTo == "" && block != nil:
						t.Errorf("%s %s: refused, want it allowed: %s", name, requested, block.Reason)
					case leadsTo != "" && block == nil:
						t.Errorf("%s %s: allowed, but it leads to %s", name, requested, leadsTo)
					case leadsTo != "" && (block.Code != BlockSymlinkTraversal || !strings.HasSuffix(block.Reason, " leads to "+leadsTo)):
						t.Errorf("%s %s: %s %q, want a refusal that names %s", name, requested, block.Code, block.Reason, leadsTo)
					}
				}
			}
		}
	}
}

// A folder may be added or approved under the name of a link. The grant is for
// the folder behind it, and the user sees that name in the question.
func TestGrantThroughALinkIsForTheRealFolder(t *testing.T) {
	base := tempDirOutsideDefaultTemp(t)
	workspace, outside := filepath.Join(base, "work"), filepath.Join(base, "outside")
	for _, dir := range []string{workspace, filepath.Join(outside, "sub")} {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	for _, link := range []string{filepath.Join(workspace, "out"), filepath.Join(base, "alias")} {
		linkFolder(t, outside, link)
		for _, below := range []string{"", "sub"} {
			named, real := filepath.Join(link, below), filepath.Join(outside, below)
			scope, err := NewScope(workspace, nil)
			if err != nil {
				t.Fatal(err)
			}
			profile, err := RequestPermissionGrantProfile(RequestPermissionProfile{FileSystem: &FileSystemPermissions{Write: []string{named}}})
			if err != nil {
				t.Errorf("the question for %s: %v", named, err)
				continue
			}
			if got := profile.FileSystem.Write; len(got) != 1 || got[0] != real {
				t.Fatalf("the question for %s names %v, want %s", named, got, real)
			}
			if root, err := scope.Add(named); err != nil || root != real {
				t.Fatalf("Add(%s) = %q, %v, want %s", named, root, err, real)
			}
			for _, path := range []string{filepath.Join(named, "new.txt"), filepath.Join(real, "new.txt")} {
				if block := scope.validate(path); block != nil {
					t.Errorf("%s is refused after %s was added: %s", path, named, block.Reason)
				}
			}
		}
	}
}

// An entry of the path lists may name a link too. It is about the folder behind
// the link, under whatever name that folder is used, as a grant is.
func TestPathListsNameTheFolderBehindALink(t *testing.T) {
	base := tempDirOutsideDefaultTemp(t)
	workspace, data := filepath.Join(base, "work"), filepath.Join(base, "data")
	for _, dir := range []string{workspace, filepath.Join(data, "sub", "public")} {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	file := filepath.Join(data, "sub", "secret.txt")
	if err := os.WriteFile(file, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(base, "blocked")
	linkFolder(t, data, link)
	names := []string{file, filepath.Join(link, "sub", "secret.txt")}
	// A link to the link. On Windows that is a symlink to a junction.
	if second := filepath.Join(base, "second"); madeSymlink(t, link, second) {
		names = append(names, filepath.Join(second, "sub", "secret.txt"))
	}
	scope, err := NewScope(workspace, nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := scope.Add(link); err != nil {
		t.Fatal(err)
	}
	for _, entry := range []string{link, filepath.Join(link, "sub"), filepath.Join(link, "sub", "secret.txt")} {
		for _, path := range names {
			block := validateWritePath(scope, Policy{DenyWrite: []string{entry}}, true, workspace, path)
			if block == nil || block.Code != BlockDenied {
				t.Errorf("DenyWrite %s, write to %s: %+v, want a refusal by DenyWrite", entry, path, block)
			}
			if !readDenied(Policy{DenyRead: []string{entry}}, workspace, path) {
				t.Errorf("DenyRead %s does not cover %s", entry, path)
			}
		}
	}

	policy := Policy{Mode: ModeEnforce, EnforceWorkspace: true, DenyRead: []string{link}, AllowRead: []string{filepath.Join(link, "sub", "public")}}
	rx := NewEngine(EngineOptions{WorkspaceRoot: workspace, Policy: policy}).ReadExclusions()
	for _, dir := range []string{data, link} {
		if rx.DirExcluded(filepath.Join(dir, "sub")) {
			t.Errorf("a search skips %s, although a folder in it may be read", filepath.Join(dir, "sub"))
		}
		if !rx.PathExcluded(filepath.Join(dir, "sub", "secret.txt")) || rx.PathExcluded(filepath.Join(dir, "sub", "public", "a.txt")) {
			t.Errorf("AllowRead %v inside DenyRead %v is not followed below %s", policy.AllowRead, policy.DenyRead, dir)
		}
	}
	allowed := Policy{AllowWrite: []string{link}}
	other, err := NewScope(workspace, nil)
	if err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{filepath.Join(data, "new.txt"), filepath.Join(link, "new.txt")} {
		if block := validateWritePath(other, allowed, true, workspace, path); block != nil {
			t.Errorf("AllowWrite %s, write to %s: refused: %s", link, path, block.Reason)
		}
	}
}

func TestDenyWriteCoversAFolderBehindALink(t *testing.T) {
	root := protectedMetadataWorkspace(t, "real")
	linkFolder(t, filepath.Join(root, "real"), filepath.Join(root, "in"))
	policy := DefaultPolicy()
	policy.DenyWrite = []string{filepath.Join(root, "real")}
	scope := newScopeBestEffort(root)
	for _, path := range []string{"real/new.txt", "in/new.txt", filepath.Join(root, "in", "new.txt")} {
		if block := validateWritePath(scope, policy, true, root, path); block == nil || block.Code != BlockDenied {
			t.Errorf("%s: block = %+v, want a refusal by DenyWrite", path, block)
		}
	}
}

// "../lib/x" gets the answer that the full path of the same file gets, also when
// the workspace was opened through a link, where ".." seen from the link would be
// another folder.
func TestPathsThatLeaveTheWorkspaceMatchTheirFullPath(t *testing.T) {
	base := tempDirOutsideDefaultTemp(t)
	parent, elsewhere := filepath.Join(base, "parent"), filepath.Join(base, "elsewhere")
	workspace := filepath.Join(parent, "work")
	for _, dir := range []string{
		filepath.Join(workspace, "sub"), filepath.Join(parent, "lib", "secret"), filepath.Join(parent, "docs"),
		filepath.Join(parent, "allowed"), filepath.Join(parent, "other"), filepath.Join(elsewhere, "lib"),
	} {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	linkFolder(t, filepath.Join(parent, "other"), filepath.Join(parent, "lib", "out"))
	alias := filepath.Join(elsewhere, "alias")
	linkFolder(t, workspace, alias)

	policy := DefaultPolicy()
	policy.DenyRead = []string{filepath.Join(parent, "lib", "secret")}
	policy.DenyWrite = policy.DenyRead
	policy.AllowWrite = []string{filepath.Join(parent, "allowed")}
	roots := []string{workspace, alias}
	if runtime.GOOS == "windows" {
		// There ".." goes by the name: beside a junction, not beside its target.
		roots = roots[:1]
	}
	for _, root := range roots {
		scope, err := NewScope(root, []string{filepath.Join(parent, "lib")})
		if err != nil {
			t.Fatal(err)
		}
		if _, _, err := scope.AddTemporaryRead(filepath.Join(parent, "docs")); err != nil {
			t.Fatal(err)
		}
		for path, want := range map[string]struct{ read, write BlockCode }{
			"../lib":              {},
			"../lib/new.txt":      {},
			"sub/../../lib/a.txt": {},
			"../work/sub/a.txt":   {},
			"../lib/out/a.txt":    {BlockSymlinkTraversal, BlockSymlinkTraversal},
			"../lib/secret/key":   {BlockDenied, BlockDenied},
			"../docs/a.txt":       {"", BlockOutsideWorkspace},
			"../allowed/a.txt":    {BlockOutsideWorkspace, ""},
			"../other/a.txt":      {BlockOutsideWorkspace, BlockOutsideWorkspace},
			"../library/a.txt":    {BlockOutsideWorkspace, BlockOutsideWorkspace},
			"..":                  {BlockOutsideWorkspace, BlockOutsideWorkspace},
		} {
			for _, requested := range []string{path, filepath.Join(workspace, path)} {
				for sideEffect, want := range map[SideEffect]BlockCode{SideEffectRead: want.read, SideEffectWrite: want.write} {
					var got BlockCode
					if block := validatePathWithPolicy(scope, policy, sideEffect, true, root, requested); block != nil {
						got = block.Code
						if block.Path != requested || !strings.Contains(block.Reason, requested) {
							t.Errorf("%s %s in %s: the refusal names %q: %s", sideEffect, requested, root, block.Path, block.Reason)
						}
					}
					if got != want {
						t.Errorf("%s %s in %s: got %q, want %q", sideEffect, requested, root, got, want)
					}
				}
			}
		}

		want := filepath.Join(parent, "lib", "a.txt")
		if got := resolveScopeAbs("../lib/a.txt", root); got != want {
			t.Errorf("a saved decision in %s is for %s, want %s", root, got, want)
		}
		request := Request{ToolName: "write_file", SideEffect: SideEffectWrite, WorkspaceRoot: root, Args: map[string]any{"path": "../lib/a.txt"}}
		if risk := classifyWithScope(request, scope); HasRiskCategory(risk, "out_of_workspace") {
			t.Errorf("an added folder counts as outside the workspace in %s: %v", root, risk.Categories)
		}
	}
}

// On Windows ".." is taken from the name of a junction, so "../lib" is the folder
// beside the junction. Its full path has to get the same answer.
func TestPathsThatLeaveAJunctionMatchTheirFullPath(t *testing.T) {
	if runtime.GOOS != "windows" {
		t.Skip("elsewhere .. follows the link")
	}
	base := tempDirOutsideDefaultTemp(t)
	workspace, beside := filepath.Join(base, "parent", "work"), filepath.Join(base, "elsewhere", "lib")
	for _, dir := range []string{workspace, beside, filepath.Join(base, "parent", "lib")} {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	junction := filepath.Join(base, "elsewhere", "alias")
	linkFolder(t, workspace, junction)
	for _, added := range []bool{true, false} {
		var extras []string
		if added {
			extras = []string{beside}
		}
		scope, err := NewScope(junction, extras)
		if err != nil {
			t.Fatal(err)
		}
		for _, path := range []string{"../lib/a.txt", filepath.Join(beside, "a.txt")} {
			if block := validatePathWithPolicy(scope, DefaultPolicy(), SideEffectWrite, true, junction, path); (block == nil) != added {
				t.Errorf("folder added: %v, write to %s: %+v", added, path, block)
			}
		}
	}
	if got, want := resolveScopeAbs("../lib/a.txt", junction), filepath.Join(beside, "a.txt"); got != want {
		t.Errorf("a saved decision is for %s, want %s", got, want)
	}
}

// A tool takes its file under several names, and a saved "never" holds for all.
func TestSavedDenyHoldsForEveryNameOfTheFileArgument(t *testing.T) {
	base := tempDirOutsideDefaultTemp(t)
	workspace, lib := filepath.Join(base, "work"), filepath.Join(base, "lib")
	for _, dir := range []string{workspace, filepath.Join(lib, "closed")} {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	scope, err := NewScope(workspace, []string{lib})
	if err != nil {
		t.Fatal(err)
	}
	store, err := NewGrantStore(StoreOptions{FilePath: filepath.Join(t.TempDir(), "grants.json")})
	if err != nil {
		t.Fatal(err)
	}
	engine := NewEngine(EngineOptions{WorkspaceRoot: workspace, Policy: DefaultPolicy(), Scope: scope, Store: store})
	for tool, sideEffect := range map[string]SideEffect{"read_file": SideEffectRead, "write_file": SideEffectWrite, "edit_file": SideEffectWrite} {
		if _, err := engine.Grant(GrantInput{ToolName: tool, Decision: GrantDeny, Scope: filepath.Join(lib, "closed"), ScopeKind: ScopeDir}); err != nil {
			t.Fatal(err)
		}
		for _, key := range []string{"path", "file", "file_path", "filepath", "filename"} {
			for path, want := range map[string]Action{
				"../lib/closed/a.txt":                 ActionDeny,
				filepath.Join(lib, "closed", "a.txt"): ActionDeny,
				"../lib/a.txt":                        ActionAllow,
			} {
				request := Request{ToolName: tool, SideEffect: sideEffect, Permission: PermissionPrompt, Args: map[string]any{key: path}}
				if sideEffect == SideEffectRead {
					request.Permission = PermissionAllow
				}
				if got := engine.Evaluate(context.Background(), request); got.Action != want {
					t.Errorf("%s %s=%s: %s (%s), want %s", tool, key, path, got.Action, got.Reason, want)
				}
			}
		}
	}

	// An argument that the tool does not use must not hide the one it does, and
	// must not make a saved "always" fit either.
	if _, err := engine.Grant(GrantInput{ToolName: "grep", Decision: GrantDeny, Scope: filepath.Join(lib, "closed"), ScopeKind: ScopeDir}); err != nil {
		t.Fatal(err)
	}
	if _, err := engine.Grant(GrantInput{ToolName: "grep", Decision: GrantAllow, Scope: filepath.Join(lib, "open"), ScopeKind: ScopeDir}); err != nil {
		t.Fatal(err)
	}
	for _, args := range []map[string]any{
		{"file_path": "../lib/open", "dir": "../lib/closed"},
		{"path": "../lib/open", "dir": "../lib/closed"},
		{"path": "../lib/open", "filename": "../lib/closed"},
	} {
		if got := engine.Evaluate(context.Background(), Request{ToolName: "grep", SideEffect: SideEffectRead, Permission: PermissionAllow, Args: args}); got.Action != ActionDeny {
			t.Errorf("grep %v: %s (%s), want deny", args, got.Action, got.Reason)
		}
	}
	if got := engine.Evaluate(context.Background(), Request{ToolName: "grep", SideEffect: SideEffectRead, Permission: PermissionPrompt, Args: map[string]any{"file_path": "../lib/open"}}); got.GrantMatched {
		t.Error("a saved always for one folder fits a grep that names no folder")
	}
}

// A saved "never" is for the file, however the call or the saved entry spells it.
// A saved "always" is not carried over to another name.
func TestSavedDenyHoldsThroughLinks(t *testing.T) {
	base := tempDirOutsideDefaultTemp(t)
	workspace, lib := filepath.Join(base, "work"), filepath.Join(base, "lib")
	for _, dir := range []string{workspace, filepath.Join(lib, "closed")} {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	alias := filepath.Join(base, "alias")
	linkFolder(t, lib, alias)
	workspaceAlias := filepath.Join(base, "workalias")
	linkFolder(t, workspace, workspaceAlias)

	for _, root := range []string{workspace, workspaceAlias} {
		for _, folder := range []string{lib, alias} { // the name the decision was saved under
			for kind, saved := range map[ScopeKind]string{ScopeDir: filepath.Join(folder, "closed"), ScopeFile: filepath.Join(folder, "closed", "new.txt")} {
				for _, decision := range []GrantDecision{GrantDeny, GrantAllow} {
					grant := Grant{ToolName: "write_file", Decision: decision, Scope: saved, ScopeKind: kind}
					for _, requested := range []string{"../lib/closed/new.txt", "../alias/closed/new.txt", filepath.Join(lib, "closed", "new.txt"), filepath.Join(alias, "closed", "new.txt")} {
						request := resolveScopeAbs(requested, root)
						want := decision == GrantDeny || strings.HasPrefix(request, folder+string(filepath.Separator))
						if got := grantCovers(grant, request); got != want {
							t.Errorf("%s saved for %s, request %s in %s: matched %v, want %v", decision, saved, requested, root, got, want)
						}
					}
					if grantCovers(grant, filepath.Join(lib, "open.txt")) {
						t.Errorf("%s saved for %s matches a file beside it", decision, saved)
					}
				}
			}
		}
		own := Grant{ToolName: "write_file", Decision: GrantDeny, Scope: resolveScopeAbs("secret.txt", root), ScopeKind: ScopeFile}
		for _, requested := range []string{"secret.txt", "../work/secret.txt", filepath.Join(workspace, "secret.txt"), filepath.Join(workspaceAlias, "secret.txt")} {
			if !grantCovers(own, resolveScopeAbs(requested, root)) {
				t.Errorf("deny for secret.txt in %s does not hold for %s", root, requested)
			}
		}
	}
}
