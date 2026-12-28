package cli

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Twigpine/zero/internal/config"
	"github.com/Twigpine/zero/internal/hooks"
	"github.com/Twigpine/zero/internal/plugins"
)

// With hooks turned off a broken hook stops no tool, but the lists still say
// that it was left out.
func TestBrokenHookIsReportedWhileHooksAreOff(t *testing.T) {
	setTrustConfigRoot(t)
	workspace := t.TempDir()
	user := filepath.Join(t.TempDir(), "hooks.json")
	if err := os.WriteFile(user, []byte(`{"enabled":false,"hooks":[{"id":"check","event":"beforeTool"}]}`), 0o600); err != nil {
		t.Fatal(err)
	}
	deps := appDeps{
		getwd:            func() (string, error) { return workspace, nil },
		resolveMCPConfig: func(string, bool) (config.MCPConfig, error) { return config.MCPConfig{}, nil },
		loadPlugins:      func(plugins.LoadOptions) (plugins.LoadResult, error) { return plugins.LoadResult{}, nil },
		loadHooks: func(options hooks.LoadOptions) (hooks.LoadResult, error) {
			options.UserConfigPath = user
			return hooks.LoadConfig(options)
		},
	}

	snapshot, err := backendLifecycleSnapshot(deps)
	if err != nil {
		t.Fatal(err)
	}
	if !snapshot.HooksIncomplete || len(snapshot.HooksDiagnostics) != 1 {
		t.Errorf("backends: incomplete = %v, diagnostics = %v", snapshot.HooksIncomplete, snapshot.HooksDiagnostics)
	}

	var stdout, stderr bytes.Buffer
	if code := runHooks([]string{"list", "--json"}, &stdout, &stderr, deps); code != exitSuccess {
		t.Fatalf("exit %d: %s", code, stderr.String())
	}
	var listed struct {
		Incomplete  bool               `json:"incomplete"`
		Diagnostics []hooks.Diagnostic `json:"diagnostics"`
	}
	if err := json.Unmarshal(stdout.Bytes(), &listed); err != nil {
		t.Fatal(err)
	}
	if !listed.Incomplete || len(listed.Diagnostics) != 1 {
		t.Errorf("hooks list --json: %s", stdout.String())
	}

	stdout.Reset()
	if code := runHooks([]string{"list"}, &stdout, &stderr, deps); code != exitSuccess {
		t.Fatalf("exit %d: %s", code, stderr.String())
	}
	for _, want := range []string{"Zero Hooks: disabled", user + ": hooks.0.command: Expected a non-empty string.", "Hook policy is incomplete."} {
		if !strings.Contains(stdout.String(), want) {
			t.Errorf("hooks list lacks %q:\n%s", want, stdout.String())
		}
	}
}
