package cli

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Twigpine/zero/internal/config"
	"github.com/Twigpine/zero/internal/sandbox"
	"github.com/Twigpine/zero/internal/specialist"
	"github.com/Twigpine/zero/internal/tools"
	"github.com/Twigpine/zero/internal/tui"
	"github.com/Twigpine/zero/internal/workspacetrust"
)

// depsWithSandbox returns dependencies that have the sandbox of a platform.
func depsWithSandbox(t *testing.T, backend sandbox.BackendName) appDeps {
	t.Helper()
	deps := defaultAppDeps()
	deps.newSandboxStore = func() (*sandbox.GrantStore, error) {
		return sandbox.NewGrantStore(sandbox.StoreOptions{FilePath: filepath.Join(t.TempDir(), "grants.json")})
	}
	platform := map[sandbox.BackendName]string{sandbox.BackendWindowsRestrictedToken: "windows", sandbox.BackendMacOSSeatbelt: "darwin"}[backend]
	deps.selectSandboxBackend = func(sandbox.BackendOptions) sandbox.Backend {
		return sandbox.Backend{Name: backend, Available: true, Executable: "sandbox", Platform: platform}
	}
	return deps
}

// planIn does what Zero does before it runs a command.
func planIn(engine *sandbox.Engine, dir string) error {
	plan, err := engine.BuildCommandPlan(sandbox.CommandSpec{Name: "command", Dir: dir})
	if err == nil {
		plan.Cleanup()
	}
	return err
}

func planCommand(t *testing.T, backend sandbox.BackendName, workspaceRoot, trustRoot string, writeRoots ...string) error {
	t.Helper()
	scope, err := sandbox.NewScope(workspaceRoot, writeRoots)
	if err != nil {
		t.Fatal(err)
	}
	engine, err := buildExecSandboxEngine(workspaceRoot, trustRoot, config.ResolvedConfig{}, depsWithSandbox(t, backend), scope)
	if err != nil {
		t.Fatal(err)
	}
	return planIn(engine, workspaceRoot)
}

func writeSettings(t *testing.T, path, content string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}

// realTempDir returns a temporary folder by the name that the sandbox uses for it.
func realTempDir(t *testing.T) string {
	t.Helper()
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	return root
}

func trustedFolder(t *testing.T) string {
	t.Helper()
	root := realTempDir(t)
	if err := workspacetrust.Trust(root); err != nil {
		t.Fatal(err)
	}
	return root
}

func wantTrusted(t *testing.T, workspaceRoot, trustRoot string, want bool) {
	t.Helper()
	if exclude, failed := resolveTrust(workspaceRoot, trustRoot); exclude == want || failed {
		t.Errorf("the settings are trusted: %v, want %v (store error: %v)", !exclude, want, failed)
	}
}

// On Windows a command can make .zero where there is none. What it puts in there may not
// have the trust that was given to the project before.
func TestTrustEndsBeforeACommandCanMakeSettings(t *testing.T) {
	setTrustConfigRoot(t)
	const windows = sandbox.BackendWindowsRestrictedToken
	run := func(backend sandbox.BackendName, workspaceRoot, trustRoot string, writeRoots ...string) {
		t.Helper()
		if err := planCommand(t, backend, workspaceRoot, trustRoot, writeRoots...); err != nil {
			t.Fatal(err)
		}
	}

	t.Run("no settings", func(t *testing.T) {
		root := trustedFolder(t)
		run(windows, root, root)
		writeSettings(t, filepath.Join(root, ".zero", "hooks.json"), "{}")
		wantTrusted(t, root, root, false)
	})
	t.Run("settings are there", func(t *testing.T) {
		root := trustedFolder(t)
		writeSettings(t, filepath.Join(root, ".zero", "hooks.json"), "{}")
		run(windows, root, root)
		wantTrusted(t, root, root, true)
	})
	t.Run("a platform that refuses the folder", func(t *testing.T) {
		root := trustedFolder(t)
		run(sandbox.BackendMacOSSeatbelt, root, root)
		wantTrusted(t, root, root, true)
	})
	t.Run("another write root", func(t *testing.T) {
		root, other, untrusted := trustedFolder(t), trustedFolder(t), realTempDir(t)
		writeSettings(t, filepath.Join(root, ".zero", "hooks.json"), "{}")
		run(windows, root, root, other, untrusted)
		wantTrusted(t, root, root, true)
		wantTrusted(t, other, other, false)
		if workspacetrust.IsSuspended(untrusted) {
			t.Error("a folder that was not trusted is in the store")
		}
	})
	t.Run("linked working tree", func(t *testing.T) {
		repository, tree := trustedFolder(t), realTempDir(t)
		writeSettings(t, filepath.Join(repository, ".zero", "hooks.json"), "{}")
		wantTrusted(t, tree, repository, true)
		// The sandbox has its own spelling of the path.
		run(windows, filepath.Dir(tree)+string(filepath.Separator)+"."+string(filepath.Separator)+filepath.Base(tree), repository)
		wantTrusted(t, tree, repository, false)
		wantTrusted(t, repository, repository, true)
	})
	t.Run("linked working tree with its own trust", func(t *testing.T) {
		repository, tree := realTempDir(t), trustedFolder(t)
		run(windows, tree, repository)
		wantTrusted(t, tree, tree, false)
	})
}

func TestTrustEndsInAnInteractiveSessionToo(t *testing.T) {
	setTrustConfigRoot(t)
	root := trustedFolder(t)
	deps := depsWithSandbox(t, sandbox.BackendWindowsRestrictedToken)
	deps.getwd = func() (string, error) { return root, nil }
	deps.resolveConfig = func(string, config.Overrides) (config.ResolvedConfig, error) {
		return config.ResolvedConfig{MaxTurns: 3}, nil
	}
	deps.runTUI = func(_ context.Context, options tui.Options) int {
		if err := planIn(options.AgentOptions.Sandbox, root); err != nil {
			t.Error(err)
		}
		return 0
	}
	var stdout, stderr bytes.Buffer
	if code := runWithDeps(nil, &stdout, &stderr, deps); code != 0 {
		t.Fatalf("exit code %d: %s", code, stderr.String())
	}
	wantTrusted(t, root, root, false)
}

func TestNoCommandRunsIfTrustCannotEnd(t *testing.T) {
	configRoot := setTrustConfigRoot(t)
	root := trustedFolder(t)
	writeSettings(t, filepath.Join(configRoot, "zero", "trust.json"), "{")
	if err := planCommand(t, sandbox.BackendWindowsRestrictedToken, root, root); err == nil || !strings.Contains(err.Error(), "end the trust in "+root) {
		t.Errorf("error = %v", err)
	}
}

// The specialists of a project are read each time one is started, not only at the start
// of the session.
func TestSpecialistsThatACommandMadeAreNotUsed(t *testing.T) {
	setTrustConfigRoot(t)
	root := trustedFolder(t)
	registry := tools.NewRegistry()
	runtime, err := registerSpecialistTools(registry, root, root, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer closeSpecialistRuntime(&bytes.Buffer{}, runtime)
	// The answer to a name that does not exist lists the others.
	load := func() bool {
		result := registry.RunWithOptions(context.Background(), specialist.TaskToolName, map[string]any{"name": "missing", "prompt": "look"},
			tools.RunOptions{PermissionGranted: true})
		if !strings.Contains(result.Output, "Available: ") {
			t.Fatalf("no list of the specialists: %s", result.Output)
		}
		return strings.Contains(result.Output, "planted")
	}
	writeSettings(t, filepath.Join(root, ".zero", "specialists", "planted.md"), "---\nname: planted\ndescription: d\n---\nprompt\n")
	if !load() {
		t.Error("a specialist that was added with trust is not found")
	}
	if err := os.RemoveAll(filepath.Join(root, ".zero")); err != nil {
		t.Fatal(err)
	}
	if err := planCommand(t, sandbox.BackendWindowsRestrictedToken, root, root); err != nil {
		t.Fatal(err)
	}
	writeSettings(t, filepath.Join(root, ".zero", "specialists", "planted.md"), "---\nname: planted\ndescription: d\n---\nprompt\n")
	if load() {
		t.Error("a specialist that a command can have made is used")
	}
}

func TestTrustCommandTellsAboutNewSettings(t *testing.T) {
	setTrustConfigRoot(t)
	root := trustedFolder(t)
	deps := defaultAppDeps()
	deps.getwd = func() (string, error) { return root, nil }
	trust := func() string {
		t.Helper()
		var stdout, stderr bytes.Buffer
		if code := runTrust(nil, &stdout, &stderr, deps); code != exitSuccess {
			t.Fatalf("exit code %d: %s", code, stderr.String())
		}
		return stdout.String()
	}
	if err := planCommand(t, sandbox.BackendWindowsRestrictedToken, root, root); err != nil {
		t.Fatal(err)
	}
	if got := trust(); strings.Contains(got, "Look at it") {
		t.Errorf("there is nothing to look at: %s", got)
	}
	if err := planCommand(t, sandbox.BackendWindowsRestrictedToken, root, root); err != nil {
		t.Fatal(err)
	}
	writeSettings(t, filepath.Join(root, ".zero", "hooks.json"), "{}")
	if got := trust(); !strings.Contains(got, "Look at it") {
		t.Errorf("no advice to look at the new settings: %s", got)
	}
	if got := trust(); strings.Contains(got, "Look at it") {
		t.Errorf("the same advice again: %s", got)
	}
}
