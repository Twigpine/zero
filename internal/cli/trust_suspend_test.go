package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/Twigpine/zero/internal/config"
	"github.com/Twigpine/zero/internal/sandbox"
	"github.com/Twigpine/zero/internal/specialist"
	"github.com/Twigpine/zero/internal/tools"
	"github.com/Twigpine/zero/internal/tui"
	"github.com/Twigpine/zero/internal/workspacetrust"
	"github.com/Twigpine/zero/internal/worktrees"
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
	configRoot := setTrustConfigRoot(t)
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
		// The store writes the path as a JSON string.
		name, err := json.Marshal(untrusted)
		if err != nil {
			t.Fatal(err)
		}
		stored, err := os.ReadFile(filepath.Join(configRoot, "zero", "trust.json"))
		if err != nil || bytes.Contains(stored, name) {
			t.Errorf("a folder that was not trusted is in the store: %s, %v", stored, err)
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
	var panels []bool
	deps.resolveMCPConfig = func(_ string, excludeProject bool) (config.MCPConfig, error) {
		panels = append(panels, excludeProject)
		return config.MCPConfig{}, nil
	}
	deps.runTUI = func(ctx context.Context, options tui.Options) int {
		if err := planIn(options.AgentOptions.Sandbox, root); err != nil {
			t.Error(err)
		}
		// The panel no longer lists the servers of the project.
		panels = nil
		options.MCPCommand(ctx, []string{"help"})
		if len(panels) == 0 || slices.Contains(panels, false) {
			t.Errorf("project servers left out of /mcp: %v", panels)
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
	store := filepath.Join(configRoot, "zero", "trust.json")
	if err := os.Remove(store); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(store, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := planCommand(t, sandbox.BackendWindowsRestrictedToken, root, root); err == nil || !strings.Contains(err.Error(), "end the trust in "+root) {
		t.Errorf("error = %v", err)
	}
}

// The trust in a linked working tree ends for what a command made there, not for a new
// tree that Zero makes in the same place later.
func TestANewLinkedWorkingTreeHasTheTrustOfItsRepository(t *testing.T) {
	setTrustConfigRoot(t)
	repository, base := trustedFolder(t), t.TempDir()
	git := func(args ...string) {
		t.Helper()
		args = append([]string{"-C", repository, "-c", "user.name=test", "-c", "user.email=test@example.com", "-c", "commit.gpgsign=false"}, args...)
		if output, err := exec.Command("git", args...).CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, output)
		}
	}
	git("init", "-q")
	git("commit", "-q", "--allow-empty", "-m", "first")
	prepare := func() string {
		t.Helper()
		options := worktrees.Options{Cwd: repository, Name: "review", BaseDir: base}
		result, err := defaultAppDeps().prepareWorktree(context.Background(), options)
		if err != nil {
			t.Fatal(err)
		}
		if err := worktrees.Release(context.Background(), options, result.Path); err != nil {
			t.Fatal(err)
		}
		return result.Path
	}
	notice := func(tree string) string {
		var output bytes.Buffer
		_, skip := newHookDispatcher(tree, repository)
		emitTrustNotice(&output, skip, treeSkip(tree, repository))
		return output.String()
	}

	tree := prepare()
	if err := planCommand(t, sandbox.BackendWindowsRestrictedToken, tree, repository); err != nil {
		t.Fatal(err)
	}
	writeSettings(t, filepath.Join(tree, ".zero", "hooks.json"), "{}")
	prepare() // uses the tree again
	wantTrusted(t, tree, repository, false)
	if got := notice(tree); !strings.Contains(got, "Run 'zero trust' in "+tree+" to enable") {
		t.Errorf("the notice does not name the tree: %s", got)
	}

	git("worktree", "remove", "--force", tree)
	writeSettings(t, filepath.Join(repository, ".zero", "hooks.json"), "{}")
	git("add", ".zero")
	git("commit", "-q", "-m", "settings")
	prepare()
	wantTrusted(t, tree, repository, true)
	if got := notice(tree); got != "" {
		t.Errorf("notice for a trusted tree: %s", got)
	}
	if _, err := workspacetrust.Untrust(repository); err != nil {
		t.Fatal(err)
	}
	if got := notice(tree); !strings.Contains(got, "Run 'zero trust' to enable") {
		t.Errorf("the repository is the one without trust: %s", got)
	}
}

func TestExecNamesTheTreeWithoutTrust(t *testing.T) {
	setTrustConfigRoot(t)
	repository, tree := trustedFolder(t), realTempDir(t)
	if err := planCommand(t, sandbox.BackendWindowsRestrictedToken, tree, repository); err != nil {
		t.Fatal(err)
	}
	writeSettings(t, filepath.Join(tree, ".zero", "hooks.json"), "{}")
	for _, args := range [][]string{nil, {"--use-spec"}} {
		if _, output := runExecInTree(t, args, repository, tree); !strings.Contains(output, "Run 'zero trust' in "+tree+" to enable") {
			t.Errorf("exec %v does not name the tree: %s", args, output)
		}
	}
}

func TestRemovingTrustThatIsNotThere(t *testing.T) {
	setTrustConfigRoot(t)
	var output bytes.Buffer
	root := t.TempDir()
	if code := runTrust([]string{"remove", root}, &output, &output, trustDeps(root)); code != exitSuccess || !strings.HasPrefix(output.String(), root+" was not trusted.") {
		t.Errorf("exit code %d: %s", code, output.String())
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

// A command that still runs could fill .zero after `zero trust`, so there has to be one.
func TestTrustCommandNeedsSettingsOnWindows(t *testing.T) {
	setTrustConfigRoot(t)
	const advice = "Look at .zero"
	for _, test := range []struct {
		name         string
		backend      sandbox.BackendName
		settings     bool
		code         int
		answer, note string
	}{
		{"Windows", sandbox.BackendWindowsRestrictedToken, true, exitSuccess, "Trusted ", advice},
		{"Windows without settings", sandbox.BackendWindowsRestrictedToken, false, exitUsage, "there is no .zero in ", ""},
		{"macOS", sandbox.BackendMacOSSeatbelt, true, exitSuccess, "Trusted ", ""},
		{"macOS without settings", sandbox.BackendMacOSSeatbelt, false, exitSuccess, "Trusted ", ""},
	} {
		t.Run(test.name, func(t *testing.T) {
			root := realTempDir(t)
			if test.settings {
				writeSettings(t, filepath.Join(root, ".zero", "hooks.json"), "{}")
			}
			deps := depsWithSandbox(t, test.backend)
			deps.getwd = func() (string, error) { return root, nil }
			var output bytes.Buffer
			if code := runTrust(nil, &output, &output, deps); code != test.code {
				t.Errorf("exit code %d, want %d", code, test.code)
			}
			if got := output.String(); !strings.Contains(got, test.answer+root) || strings.Contains(got, advice) != (test.note != "") {
				t.Errorf("answer = %q", got)
			}
			wantTrusted(t, root, root, test.code == exitSuccess)
		})
	}
}
