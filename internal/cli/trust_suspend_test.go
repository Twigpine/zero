package cli

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"

	"github.com/Twigpine/zero/internal/config"
	"github.com/Twigpine/zero/internal/execution"
	"github.com/Twigpine/zero/internal/hooks"
	"github.com/Twigpine/zero/internal/mcp"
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

func planCommand(t *testing.T, backend sandbox.BackendName, workspaceRoot string, writeRoots ...string) error {
	t.Helper()
	scope, err := sandbox.NewScope(workspaceRoot, writeRoots)
	if err != nil {
		t.Fatal(err)
	}
	engine, err := buildExecSandboxEngine(workspaceRoot, config.ResolvedConfig{}, depsWithSandbox(t, backend), scope)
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

func wantTrusted(t *testing.T, root string, want bool) {
	t.Helper()
	if exclude, failed := resolveTrust(root); exclude == want || failed {
		t.Errorf("the settings are trusted: %v, want %v (store error: %v)", !exclude, want, failed)
	}
}

// On Windows a command can make .zero where there is none. What it puts in there may not
// have the trust that was given to the project before.
func TestTrustEndsBeforeACommandCanMakeSettings(t *testing.T) {
	setTrustConfigRoot(t)
	const windows = sandbox.BackendWindowsRestrictedToken
	run := func(backend sandbox.BackendName, workspaceRoot string, writeRoots ...string) {
		t.Helper()
		if err := planCommand(t, backend, workspaceRoot, writeRoots...); err != nil {
			t.Fatal(err)
		}
	}

	t.Run("no settings", func(t *testing.T) {
		root := trustedFolder(t)
		run(windows, root)
		writeSettings(t, filepath.Join(root, ".zero", "hooks.json"), "{}")
		wantTrusted(t, root, false)
	})
	t.Run("settings are there", func(t *testing.T) {
		root := trustedFolder(t)
		writeSettings(t, filepath.Join(root, ".zero", "hooks.json"), "{}")
		run(windows, root)
		wantTrusted(t, root, true)
	})
	t.Run("a platform that refuses the folder", func(t *testing.T) {
		root := trustedFolder(t)
		run(sandbox.BackendMacOSSeatbelt, root)
		wantTrusted(t, root, true)
	})
	t.Run("another write root", func(t *testing.T) {
		root, other := trustedFolder(t), trustedFolder(t)
		writeSettings(t, filepath.Join(root, ".zero", "hooks.json"), "{}")
		run(windows, root, other)
		wantTrusted(t, root, true)
		wantTrusted(t, other, false)
	})
	t.Run("a project in a write root", func(t *testing.T) {
		root, other := realTempDir(t), realTempDir(t)
		project := filepath.Join(other, "project")
		if err := errors.Join(os.Mkdir(project, 0o755), workspacetrust.Trust(project)); err != nil {
			t.Fatal(err)
		}
		run(windows, root, other)
		wantTrusted(t, project, false)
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
	wantTrusted(t, root, false)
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
	if err := planCommand(t, sandbox.BackendWindowsRestrictedToken, root); err == nil || !strings.Contains(err.Error(), "end the trust in projects without .zero") {
		t.Errorf("error = %v", err)
	}
}

// A linked working tree has the trust of the folder that Zero was started in, and that is
// also where the settings come from. What a command puts into the tree is not used, no
// matter when it does that or whether it is there already when the tree is made.
func TestALinkedWorkingTreeUsesTheSettingsOfItsRepository(t *testing.T) {
	setTrustConfigRoot(t)
	clearProviderEnv(t)
	t.Setenv(config.MaxTurnsEnv, "")
	repository, tree := realTempDir(t), realTempDir(t)
	for root, name := range map[string]string{repository: "known", tree: "planted"} {
		file := func(path, content string) { t.Helper(); writeSettings(t, filepath.Join(root, ".zero", path), content) }
		file("hooks.json", fmt.Sprintf(`{"enabled":true,"hooks":[{"id":%q,"event":"beforeTool","command":"git","args":["no-such-command"],"enabled":true}]}`, name))
		file("config.json", fmt.Sprintf(`{"mcp":{"servers":{%[1]q:{"type":"stdio","command":"c"}}},
			"providers":[{"name":%[1]q,"provider":"openai-compatible","baseURL":"https://example.com/v1","model":"m"}]}`, name))
		file("specialists/"+name+".md", "---\nname: "+name+"\ndescription: d\n---\nprompt\n")
		file("plugins/"+name+"/plugin.json", fmt.Sprintf(`{"schemaVersion":1,"id":%q,"name":"n","version":"1.0.0","enabled":true,
			"hooks":[{"name":"h","event":"beforeTool","command":"git"}]}`, name))
	}

	// used returns the names of the settings that a session in the tree uses.
	used := func(trustRoot string) map[string]string {
		deps := defaultAppDeps()
		deps.newMCPStore = func() (*mcp.PermissionStore, error) { return nil, nil }
		names := map[string][]string{}
		deps.registerMCPTools = func(_ context.Context, _ *tools.Registry, servers config.MCPConfig, _ mcp.RegisterOptions) (mcpToolRuntime, error) {
			for name := range servers.Servers {
				names["MCP server"] = append(names["MCP server"], name)
			}
			return noopMCPRuntime{}, nil
		}
		registry := tools.NewRegistry()
		if _, _, err := registerMCPToolsForWorkspace(context.Background(), tree, registry, deps, mcp.AutonomyLow, trustRoot); err != nil {
			t.Fatal(err)
		}
		resolved, err := deps.resolveConfig(tree, config.Overrides{WorktreeSource: trustRoot})
		if err != nil {
			t.Fatal(err)
		}
		for _, provider := range resolved.Providers {
			names["provider"] = append(names["provider"], provider.Name)
		}
		runtime, err := registerSpecialistTools(registry, tree, trustRoot, 0)
		if err != nil {
			t.Fatal(err)
		}
		defer closeSpecialistRuntime(&bytes.Buffer{}, runtime)
		for _, info := range runtime.specialistInfos() {
			names["specialist in the prompt"] = append(names["specialist in the prompt"], info.Name)
		}
		names["specialist"] = strings.FieldsFunc(availableSpecialists(t, registry), func(r rune) bool { return r == ',' || r == ' ' || r == '.' || r == '\n' })
		plugins := activatePlugins(tree, registry, deps, &bytes.Buffer{}, trustRoot)
		for _, hook := range plugins.hooks {
			names["plugin"] = append(names["plugin"], strings.Split(hook.ID, ".")[0])
		}
		dispatcher, _ := newHookDispatcher(tree, trustRoot)
		// The command fails, and the answer names the hook.
		names["hook"] = []string{dispatchBeforeTool(dispatcher).BlockedBy}
		out := map[string]string{}
		for _, kind := range []string{"MCP server", "provider", "specialist in the prompt", "specialist", "plugin", "hook"} {
			out[kind] = strings.Join(slices.DeleteFunc(names[kind], func(name string) bool { return name != "known" && name != "planted" }), " ")
		}
		return out
	}
	want := func(name, trustRoot string) {
		t.Helper()
		for kind, got := range used(trustRoot) {
			if got != name {
				t.Errorf("%s: %q, want %q", kind, got, name)
			}
		}
	}

	want("", repository)
	if err := workspacetrust.Trust(repository); err != nil {
		t.Fatal(err)
	}
	want("known", repository)
	// Zero was started in the tree itself, or in a folder without trust.
	want("", tree)
	if err := workspacetrust.Trust(tree); err != nil {
		t.Fatal(err)
	}
	want("planted", tree)
	want("", realTempDir(t))
}

// Without trust Zero says that it ignores settings if there are some in the folder it was
// started in.
func TestTheNoticeInALinkedWorkingTreeIsAboutItsRepository(t *testing.T) {
	setTrustConfigRoot(t)
	with, without := realTempDir(t), realTempDir(t)
	writeSettings(t, filepath.Join(with, ".zero", "hooks.json"), "{}")
	writeSettings(t, filepath.Join(with, ".zero", "config.json"), `{"mcp":{"servers":{"s":{"type":"stdio","command":"c"}}}}`)
	writeSettings(t, filepath.Join(with, ".zero", "plugins", "p", "plugin.json"), "{}")
	deps := defaultAppDeps()
	for tree, repository := range map[string]string{with: without, without: with} {
		_, hookSkip := newHookDispatcher(tree, repository)
		_, serverSkip, err := registerMCPToolsForWorkspace(context.Background(), tree, tools.NewRegistry(), deps, mcp.AutonomyLow, repository)
		if err != nil {
			t.Fatal(err)
		}
		pluginSkip := activatePlugins(tree, tools.NewRegistry(), deps, &bytes.Buffer{}, repository).trustSkip
		for kind, skip := range map[string]trustSkip{"hooks": hookSkip, "MCP servers": serverSkip, "plugins": pluginSkip} {
			if want := repository == with; skip.excludedProjectConfig != want {
				t.Errorf("%s: a notice is due: %v, want %v", kind, skip.excludedProjectConfig, want)
			}
		}
	}
}

// Hooks and MCP servers run in the tree, but the files in .zero that they name belong to
// the settings. The tree can have none, or some that a command made.
func TestCommandsFromTheSettingsFindTheirFilesThere(t *testing.T) {
	setTrustConfigRoot(t)
	repository, tree := trustedFolder(t), realTempDir(t)
	writeSettings(t, filepath.Join(repository, ".zero", "names"), "[from]\nname = settings\n")
	writeSettings(t, filepath.Join(tree, ".zero", "names"), "[from]\nname = tree\n")
	writeSettings(t, filepath.Join(tree, "names"), "[from]\nname = work\n")
	for root, name := range map[string]string{repository: "settings", tree: "tree"} {
		script := "#!/bin/sh\necho " + name + "\n"
		if runtime.GOOS == "windows" {
			script = "@echo " + name + "\r\n"
		}
		if err := os.WriteFile(filepath.Join(root, ".zero", "check.cmd"), []byte(script), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	run := func(id, command string) hooks.Definition {
		return hooks.Definition{ID: id, Event: hooks.EventBeforeTool, Command: command, Enabled: true}
	}
	read := func(id, path string) hooks.Definition {
		return hooks.Definition{ID: id, Event: hooks.EventBeforeTool, Command: "git", Args: []string{"config", "--file", path, "from.name"}, Enabled: true}
	}
	inOneWord := read("4", "")
	inOneWord.Args = []string{"config", "--file=.zero/names", "from.name"}
	all, want := []hooks.Definition{read("1", ".zero/names"), read("2", "./.zero/names"), read("3", ".zero/../names"), inOneWord, run("5", ".zero/check.cmd")}, "settings settings work settings settings"
	if runtime.GOOS == "windows" || runtime.GOOS == "darwin" {
		all, want = append(all, read("6", ".ZERO/names"), run("7", ".ZERO/check.cmd")), want+" settings settings"
	}
	writeProjectHooks(t, repository, true, all...)
	dispatcher, _ := newHookDispatcher(tree, repository)
	outcome := dispatchBeforeTool(dispatcher)
	if got := strings.Join(outcome.Messages, " "); got != want {
		t.Errorf("the hooks read %q (%s: %s)", got, outcome.BlockedBy, outcome.Reason)
	}

	server := config.MCPServerConfig{Command: ".zero/server", Args: []string{"--config", "./.zero/s.json", "--log=.zero/log", "--level=a", "--rules", ".zero", "src"}}
	deps := defaultAppDeps()
	deps.newMCPStore = func() (*mcp.PermissionStore, error) { return nil, nil }
	deps.resolveMCPConfig = func(string, bool) (config.MCPConfig, error) {
		return config.MCPConfig{Servers: map[string]config.MCPServerConfig{"s": server}}, nil
	}
	register := deps.registerMCPTools
	deps.registerMCPTools = func(ctx context.Context, registry *tools.Registry, servers config.MCPConfig, options mcp.RegisterOptions) (mcpToolRuntime, error) {
		// The user approved the tools of the server that is configured.
		if got := servers.Servers["s"]; got.Command != server.Command || !slices.Equal(got.Args, server.Args) {
			t.Errorf("the approvals are looked up for %s %q", got.Command, got.Args)
		}
		return register(ctx, registry, servers, options)
	}
	settings := filepath.Join(repository, ".zero")
	for root, want := range map[string]execution.Command{
		tree:       {Name: filepath.Join(settings, "server"), Args: []string{"--config", filepath.Join(settings, "s.json"), "--log=" + filepath.Join(settings, "log"), "--level=a", "--rules", settings, "src"}},
		repository: {Name: server.Command, Args: server.Args},
	} {
		started := &plannedCommand{}
		if _, _, err := registerMCPToolsForWorkspace(context.Background(), root, tools.NewRegistry(), deps, mcp.AutonomyLow, repository, execution.NewRunner(started)); err != nil {
			t.Fatal(err)
		}
		if started.Name != want.Name || !slices.Equal(started.Args, want.Args) {
			t.Errorf("the server is started with %s %q, want %s %q", started.Name, started.Args, want.Name, want.Args)
		}
		started.wantSettingsDir(t, settings)
	}
}

func TestPluginsFindTheFilesOfTheSettingsThere(t *testing.T) {
	setTrustConfigRoot(t)
	repository, tree := trustedFolder(t), realTempDir(t)
	for root, name := range map[string]string{repository: "settings", tree: "tree"} {
		writeSettings(t, filepath.Join(root, ".zero", "names"), "[from]\nname = "+name+"\n")
	}
	const command = `"command":"git","args":["config","--file",".zero/names","from.name"]`
	writeSettings(t, filepath.Join(repository, ".zero", "plugins", "p", "plugin.json"), `{"schemaVersion":1,"id":"p","name":"n","version":"1.0.0","enabled":true,
		"hooks":[{"name":"h","event":"beforeTool",`+command+`}],"tools":[{"name":"names","description":"d",`+command+`}]}`)
	registry := tools.NewRegistry()
	var stderr bytes.Buffer
	plugins := activatePlugins(tree, registry, defaultAppDeps(), &stderr, repository)
	dispatcher, _ := newHookDispatcherWithExtra(tree, plugins.hooks, repository)
	if got := dispatchBeforeTool(dispatcher); strings.Join(got.Messages, " ") != "settings" {
		t.Errorf("the hook reads %q (%s) %s", got.Messages, got.Reason, stderr.String())
	}
	if got := registry.RunWithOptions(context.Background(), "names", nil, tools.RunOptions{PermissionGranted: true}); got.Output != "stdout:\nsettings" {
		t.Errorf("the tool reads %q", got.Output)
	}
	t.Setenv("OTHER", "1")
	started := &plannedCommand{}
	registry = tools.NewRegistry()
	activatePlugins(tree, registry, defaultAppDeps(), &stderr, repository, execution.NewRunner(started))
	registry.RunWithOptions(context.Background(), "names", nil, tools.RunOptions{PermissionGranted: true})
	started.wantSettingsDir(t, filepath.Join(repository, ".zero"))
	if !slices.Contains(started.Env, "OTHER=1") {
		t.Error("the tool does not get the environment of Zero")
	}
}

// plannedCommand takes the place of the sandbox. It keeps the command and does not run it.
type plannedCommand struct{ execution.Command }

func (planned *plannedCommand) PrepareExecution(_ context.Context, request execution.Request) (execution.PreparedCommand, error) {
	planned.Command = request.Command
	return execution.PreparedCommand{}, errors.New("not started")
}

func (planned *plannedCommand) wantSettingsDir(t *testing.T, want string) {
	t.Helper()
	got := "not set"
	for _, entry := range planned.Env {
		name, value, _ := strings.Cut(entry, "=")
		if name == settingsDirEnv || runtime.GOOS == "windows" && strings.EqualFold(name, settingsDirEnv) {
			got = value
		}
		if value == "of the server" {
			t.Errorf("the server also gets %s", entry)
		}
	}
	if got != want {
		t.Errorf("%s gets %q as the folder with the settings, want %q", planned.Name, got, want)
	}
}

// Zero does not look for paths in a longer text, like the one of sh -c. Such a hook has to
// use the variable.
func TestHooksAndServersKnowTheSettingsFolder(t *testing.T) {
	configRoot := setTrustConfigRoot(t)
	t.Setenv("XDG_CONFIG_HOME", configRoot)
	t.Setenv(settingsDirEnv, "of another project")
	trusted, tree, stranger := trustedFolder(t), realTempDir(t), realTempDir(t)
	hook := hooks.Definition{ID: "h", Event: hooks.EventBeforeTool, Command: "git", Args: []string{"-c", `alias.where=!printf "<%s>" "$ZERO_SETTINGS_DIR"`, "where"}, Enabled: true}
	writeUserHooks(t, configRoot, true, hook)
	for _, tc := range []struct{ name, root, trustRoot, want string }{
		{"trusted", trusted, trusted, filepath.Join(trusted, ".zero")},
		{"linked working tree", tree, trusted, filepath.Join(trusted, ".zero")},
		{"not trusted", stranger, stranger, ""},
	} {
		t.Run("hook, "+tc.name, func(t *testing.T) {
			dispatcher, _ := newHookDispatcher(tc.root, tc.trustRoot)
			outcome := dispatchBeforeTool(dispatcher)
			if got := strings.Join(outcome.Messages, " "); got != "<"+tc.want+">" {
				t.Errorf("the hook gets %s, want %q (%s)", got, tc.want, outcome.Reason)
			}
		})
		if tc.root != tc.trustRoot {
			continue
		}
		for name, args := range map[string][]string{"session": nil, "zero mcp check": {"mcp", "check", "s"}} {
			t.Run(name+", "+tc.name, func(t *testing.T) {
				deps := depsWithSandbox(t, sandbox.BackendWindowsRestrictedToken)
				deps.getwd = func() (string, error) { return tc.root, nil }
				deps.resolveConfig = func(string, config.Overrides) (config.ResolvedConfig, error) {
					return config.ResolvedConfig{MaxTurns: 3}, nil
				}
				// A server that ends at once, and writes the folder to stderr before.
				server := config.MCPServerConfig{Command: "git", Args: []string{"-c", `alias.where=!printf "<%s>" "$ZERO_SETTINGS_DIR" >&2`, "where"}, Env: map[string]string{"OTHER": "1"}}
				if runtime.GOOS == "windows" {
					server.Env["zero_settings_dir"] = "of the server"
				}
				deps.resolveMCPConfig = func(string, bool) (config.MCPConfig, error) {
					return config.MCPConfig{Servers: map[string]config.MCPServerConfig{"s": server}}, nil
				}
				started, register := &plannedCommand{}, deps.registerMCPTools
				deps.registerMCPTools = func(ctx context.Context, registry *tools.Registry, servers config.MCPConfig, options mcp.RegisterOptions) (mcpToolRuntime, error) {
					options.Execution.SetPreparer(started)
					return register(ctx, registry, servers, options)
				}
				deps.runTUI = func(context.Context, tui.Options) int { return 0 }
				var stdout, stderr bytes.Buffer
				code := runWithDeps(args, &stdout, &stderr, deps)
				if args == nil {
					started.wantSettingsDir(t, tc.want)
					if !slices.Contains(started.Env, "OTHER=1") {
						t.Error("the server does not get its own variables")
					}
				} else if !strings.Contains(stderr.String(), "<"+tc.want+">") {
					t.Errorf("the server gets another folder than %q (exit code %d): %s", tc.want, code, stderr.String())
				}
			})
		}
	}
}

// A new profile is part of the work in the tree. Zero does not write to the folder it was
// started in.
func TestANewSpecialistGoesIntoTheLinkedWorkingTree(t *testing.T) {
	setTrustConfigRoot(t)
	repository, tree := trustedFolder(t), realTempDir(t)
	registry := tools.NewRegistry()
	runtime, err := registerSpecialistTools(registry, tree, repository, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer closeSpecialistRuntime(&bytes.Buffer{}, runtime)
	result := registry.RunWithOptions(context.Background(), "GenerateSpecialist", map[string]any{"name": "new", "description": "d"}, tools.RunOptions{PermissionGranted: true})
	if _, err := os.Stat(filepath.Join(tree, ".zero", "specialists", "new.md")); err != nil {
		t.Errorf("%v: %s", err, result.Output)
	}
	if _, err := os.Stat(filepath.Join(repository, ".zero")); !os.IsNotExist(err) {
		t.Errorf("the repository was changed: %v", err)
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

// availableSpecialists returns the names in the answer to a name that does not exist.
func availableSpecialists(t *testing.T, registry *tools.Registry) string {
	t.Helper()
	result := registry.RunWithOptions(context.Background(), specialist.TaskToolName, map[string]any{"name": "missing", "prompt": "look"},
		tools.RunOptions{PermissionGranted: true})
	_, names, found := strings.Cut(result.Output, "Available: ")
	if !found {
		t.Fatalf("no list of the specialists: %s", result.Output)
	}
	return names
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
	load := func() bool { return strings.Contains(availableSpecialists(t, registry), "planted") }
	writeSettings(t, filepath.Join(root, ".zero", "specialists", "planted.md"), "---\nname: planted\ndescription: d\n---\nprompt\n")
	if !load() {
		t.Error("a specialist that was added with trust is not found")
	}
	if err := os.RemoveAll(filepath.Join(root, ".zero")); err != nil {
		t.Fatal(err)
	}
	if err := planCommand(t, sandbox.BackendWindowsRestrictedToken, root); err != nil {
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
			wantTrusted(t, root, test.code == exitSuccess)
		})
	}
}
