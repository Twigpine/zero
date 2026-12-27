package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/Twigpine/zero/internal/config"
	"github.com/Twigpine/zero/internal/specialist"
	"github.com/Twigpine/zero/internal/tools"
	"github.com/Twigpine/zero/internal/workspacetrust"
	"github.com/Twigpine/zero/internal/zeroruntime"
)

// recordChildArgsEnv names a directory. While it is set, a specialist child
// started from a test writes its arguments there and exits (see TestMain).
const recordChildArgsEnv = "ZERO_TEST_CLI_RECORD_CHILD_ARGS"

func recordChildArgs(dir string) int {
	data, err := json.Marshal(os.Args[1:])
	if err == nil {
		// Renamed into place so the waiting test never reads half a file.
		partial := filepath.Join(dir, fmt.Sprintf("%d.partial", os.Getpid()))
		if err = os.WriteFile(partial, data, 0o600); err == nil {
			err = os.Rename(partial, filepath.Join(dir, "args.json"))
		}
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	return 0
}

// TestUnavailableSpecialistKeepsDelegation covers an untrusted workspace and a
// user specialist that extends one of the project's.
func TestUnavailableSpecialistKeepsDelegation(t *testing.T) {
	root := setTrustConfigRoot(t)
	repo := t.TempDir()
	writeSpecialistManifest(t, filepath.Join(repo, ".zero", "specialists", "base.md"), "---\nname: base\ndescription: Team base\n---\nTeam.")
	writeSpecialistManifest(t, filepath.Join(root, "zero", "specialists", "custom.md"), "---\nname: custom\nextends: base\ndescription: Mine\n---\nMine.")

	registry := tools.NewRegistry()
	runtime, err := registerSpecialistTools(registry, repo, repo, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer closeSpecialistRuntime(io.Discard, runtime)
	var names []string
	for _, info := range runtime.specialistInfos() {
		names = append(names, info.Name)
	}
	if !slices.Contains(names, "explorer") || slices.Contains(names, "custom") {
		t.Errorf("delegation prompt lists %q, want the built-ins without custom", names)
	}
	task, ok := registry.Get(specialist.TaskToolName)
	if !ok {
		t.Fatal("missing Task tool")
	}
	if got := task.(tools.ArgsPermissioner).PermissionForArgs(map[string]any{"name": "explorer", "prompt": "look"}); got != tools.PermissionAllow {
		t.Errorf("explorer permission = %q, want %q", got, tools.PermissionAllow)
	}

	var out, errOut bytes.Buffer
	runWithDeps([]string{"exec", "--auto", "medium", "--max-turns", "2", "go"}, &out, &errOut, appDeps{
		getwd:         func() (string, error) { return repo, nil },
		resolveConfig: func(string, config.Overrides) (config.ResolvedConfig, error) { return execResolvedConfig(), nil },
		newProvider: func(config.ProviderProfile) (zeroruntime.Provider, error) {
			return toolThenTextProvider{toolName: "glob"}, nil
		},
	})
	if !strings.Contains(errOut.String(), `specialist "custom" is unavailable: its base "base"`) {
		t.Errorf("run does not report the missing specialist: %q", errOut.String())
	}
}

// TestSpecialistLaunchesPassTrustRoot starts real children the three ways Zero
// does and reads back what each one was given.
func TestSpecialistLaunchesPassTrustRoot(t *testing.T) {
	setTrustConfigRoot(t)
	source, checkout := t.TempDir(), t.TempDir()
	options := tools.RunOptions{PermissionGranted: true, PermissionMode: "auto", Cwd: checkout}
	launches := []struct {
		name, tool string
		args       map[string]any
	}{
		{"foreground", specialist.TaskToolName, map[string]any{"name": "explorer", "prompt": "look"}},
		{"background", specialist.TaskToolName, map[string]any{"name": "explorer", "prompt": "look", "run_in_background": true}},
		{"swarm", "swarm_spawn", map[string]any{"agent_type": "teammate", "task": "look"}},
	}
	for _, launch := range launches {
		for _, trustRoot := range []string{source, checkout} {
			t.Run(fmt.Sprintf("%s/separate=%t", launch.name, trustRoot != checkout), func(t *testing.T) {
				dir := t.TempDir()
				t.Setenv(recordChildArgsEnv, dir)
				registry := tools.NewRegistry()
				runtime, err := registerSpecialistTools(registry, checkout, trustRoot, 0)
				if err != nil {
					t.Fatal(err)
				}
				defer closeSpecialistRuntime(io.Discard, runtime)
				result := registry.RunWithOptions(context.Background(), launch.tool, launch.args, options)

				args := waitForChildArgs(t, dir, result)
				if got := flagValue(args, "--cwd"); got != checkout {
					t.Errorf("child workspace = %q, want %q", got, checkout)
				}
				want := ""
				if trustRoot != checkout {
					want = trustRoot
				}
				if got := flagValue(args, "--trust-root"); got != want {
					t.Errorf("child trust root = %q, want %q", got, want)
				}
				if _, _, err := parseExecArgs(args[1:]); err != nil {
					t.Errorf("child would reject its arguments: %v", err)
				}
			})
		}
	}
}

func waitForChildArgs(t *testing.T, dir string, result tools.Result) []string {
	t.Helper()
	deadline := time.Now().Add(30 * time.Second)
	for {
		data, err := os.ReadFile(filepath.Join(dir, "args.json"))
		if err == nil {
			var args []string
			if err := json.Unmarshal(data, &args); err != nil {
				t.Fatal(err)
			}
			return args
		}
		if time.Now().After(deadline) {
			t.Fatalf("no child recorded its arguments; the launch returned %q", result.Output)
		}
		time.Sleep(20 * time.Millisecond)
	}
}

func flagValue(args []string, flag string) string {
	if index := slices.Index(args, flag); index >= 0 && index+1 < len(args) {
		return args[index+1]
	}
	return ""
}

// TestSpecialistChildChecksTrustRoot runs the child side: the provider comes from the
// project in the directory named by --trust-root, and only when that is trusted.
func TestSpecialistChildChecksTrustRoot(t *testing.T) {
	root := setTrustConfigRoot(t)
	clearProviderEnv(t)
	source, checkout := t.TempDir(), t.TempDir()
	provider := func(name string) string {
		return fmt.Sprintf(`{"activeProvider":%q,"providers":[{"name":%q,"provider":"openai-compatible","baseURL":"http://127.0.0.1:1/v1","model":"m"}]}`, name, name)
	}
	writeMCPCommandRawConfig(t, filepath.Join(root, "zero", "config.json"), provider("home"))
	writeMCPCommandRawConfig(t, filepath.Join(source, ".zero", "config.json"), provider("team"))
	writeMCPCommandRawConfig(t, filepath.Join(checkout, ".zero", "config.json"), provider("copy"))

	check := func(want string, extra ...string) {
		t.Helper()
		got := ""
		var out, errOut bytes.Buffer
		args := append([]string{"exec", "--tag", "specialist", "--cwd", checkout}, extra...)
		runWithDeps(append(args, "go"), &out, &errOut, appDeps{
			getwd:         func() (string, error) { return source, nil },
			resolveConfig: defaultAppDeps().resolveConfig,
			newProvider: func(profile config.ProviderProfile) (zeroruntime.Provider, error) {
				got = profile.Name
				return nil, errors.New("only the choice of provider matters here")
			},
		})
		if got != want {
			t.Errorf("args %q ran on provider %q, want %q (stderr %q)", extra, got, want, errOut.String())
		}
	}

	check("home")
	check("home", "--trust-root", source)
	if err := workspacetrust.Trust(source); err != nil {
		t.Fatal(err)
	}
	check("home")
	check("team", "--trust-root", source)
	check("team", "--trust-root="+source)
	check("home", "--trust-root", t.TempDir())
	if err := os.WriteFile(filepath.Join(root, "zero", "trust.json"), []byte("{"), 0o600); err != nil {
		t.Fatal(err)
	}
	check("home", "--trust-root", source)
}

func TestExecTrustRootArguments(t *testing.T) {
	dir := t.TempDir()
	for name, test := range map[string]struct {
		args []string
		want string
	}{
		"not a specialist": {[]string{"--trust-root", dir, "go"}, "--tag specialist"},
		"with a new copy":  {[]string{"--tag", "specialist", "--worktree", "--trust-root", dir, "go"}, "--worktree"},
		"relative":         {[]string{"--tag", "specialist", "--trust-root", "repo", "go"}, "absolute"},
		"empty":            {[]string{"--tag", "specialist", "--trust-root=", "go"}, "requires a value"},
	} {
		if _, _, err := parseExecArgs(test.args); err == nil || !strings.Contains(err.Error(), test.want) {
			t.Errorf("%s: got error %v, want one naming %q", name, err, test.want)
		}
	}
}
