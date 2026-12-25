package cli

import (
	"bytes"
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/Twigpine/zero/internal/agent"
	"github.com/Twigpine/zero/internal/config"
	"github.com/Twigpine/zero/internal/mcp"
	"github.com/Twigpine/zero/internal/sessions"
	"github.com/Twigpine/zero/internal/tools"
	"github.com/Twigpine/zero/internal/tui"
	"github.com/Twigpine/zero/internal/zeroruntime"
)

type shellCheckProvider struct{ prompt string }

func (provider *shellCheckProvider) StreamCompletion(_ context.Context, request zeroruntime.CompletionRequest) (<-chan zeroruntime.StreamEvent, error) {
	provider.prompt = request.Messages[0].Content
	events := make(chan zeroruntime.StreamEvent, 2)
	events <- zeroruntime.StreamEvent{Type: zeroruntime.StreamEventText, Content: "done"}
	events <- zeroruntime.StreamEvent{Type: zeroruntime.StreamEventDone}
	close(events)
	return events, nil
}

// On Windows the shell is found by starting PowerShell, and everything else a
// start waits for used to come after that. The PowerShell here only ends once an
// MCP server is contacted, so a start that does the two one after the other
// finds it already killed by its time limit. It has to be gone when the start is
// over, also when the run ends early.
func TestStartFindsTheShellWhileMCPServersConnect(t *testing.T) {
	if runtime.GOOS != "windows" {
		t.Skip("only Windows starts PowerShell")
	}
	const dirEnv, surfaceEnv = "ZERO_TEST_POWERSHELL_DIR", "ZERO_TEST_POWERSHELL_SURFACE"
	dir := os.Getenv(dirEnv)
	if dir == "" {
		script := strings.Join([]string{
			"@echo off",
			`call :wait >"%~dp0running"`,
			"exit /b 0",
			":wait",
			`if not exist "%~dp0release" goto wait`,
			"for /l %%i in (1,1,20000) do rem",
			"",
		}, "\r\n")
		for _, surface := range []string{"exec", "exec without a provider", "acp", "tui", "tui that does not start"} {
			t.Run(surface, func(t *testing.T) {
				dir := t.TempDir()
				if err := os.WriteFile(filepath.Join(dir, "pwsh.bat"), []byte(script), 0o600); err != nil {
					t.Fatal(err)
				}
				// The shell is kept for the life of the process, and other tests ask
				// for it too, so each start needs a process of its own.
				command := exec.Command(os.Args[0], "-test.run=^TestStartFindsTheShellWhileMCPServersConnect$", "-test.v")
				command.Env = append(os.Environ(), dirEnv+"="+dir, surfaceEnv+"="+surface, "PATH="+dir, "PATHEXT=.COM;.EXE;.BAT")
				output, err := command.CombinedOutput()
				if err != nil || !strings.Contains(string(output), "--- PASS: ") {
					t.Fatalf("%v\n%s", err, output)
				}
			})
		}
		return
	}

	surface := os.Getenv(surfaceEnv)
	running := filepath.Join(dir, "running")
	// Windows does not remove a file that a process has open for writing.
	powerShellRuns := func() bool {
		err := os.Remove(running)
		return err != nil && !os.IsNotExist(err)
	}
	contacted := false
	root, off := t.TempDir(), false
	resolved := config.ResolvedConfig{Sandbox: config.SandboxConfig{Enabled: &off}, MaxTurns: 3}
	provider := &shellCheckProvider{}
	deps := appDeps{
		getwd:         func() (string, error) { return root, nil },
		resolveConfig: func(string, config.Overrides) (config.ResolvedConfig, error) { return resolved, nil },
		resolveMCPConfig: func(string, bool) (config.MCPConfig, error) {
			return config.MCPConfig{Servers: map[string]config.MCPServerConfig{"docs": {Type: "stdio", Command: "docs-mcp"}}}, nil
		},
		newMCPStore: func() (*mcp.PermissionStore, error) { return nil, nil },
		registerMCPTools: func(context.Context, *tools.Registry, config.MCPConfig, mcp.RegisterOptions) (mcpToolRuntime, error) {
			contacted = true
			for deadline := time.Now().Add(30 * time.Second); ; time.Sleep(time.Millisecond) {
				if _, err := os.Stat(running); err == nil {
					break
				}
				if time.Now().After(deadline) {
					t.Fatal("nothing looks for the shell while the MCP server connects")
				}
			}
			if !powerShellRuns() {
				t.Error("the shell check was over before the MCP server was contacted")
			}
			if err := os.WriteFile(filepath.Join(dir, "release"), nil, 0o600); err != nil {
				t.Error(err)
			}
			if surface == "tui that does not start" {
				return nil, errors.New("the MCP server is misconfigured")
			}
			return closeFunc(func() error { return nil }), nil
		},
		newProvider: func(config.ProviderProfile) (zeroruntime.Provider, error) { return provider, nil },
		newSessionStore: func() *sessions.Store {
			return sessions.NewStore(sessions.StoreOptions{RootDir: filepath.Join(dir, "sessions")})
		},
	}
	namesPowerShell := func(registry *tools.Registry) {
		t.Helper()
		if powerShellRuns() {
			t.Error("the shell check is still running")
		}
		tool, ok := registry.Get(tools.ExecCommandToolName)
		if !ok || !strings.Contains(tool.Description(), "Uses PowerShell syntax") {
			t.Errorf("exec_command does not name PowerShell: %v", tool)
		}
	}

	var stdout, stderr bytes.Buffer
	switch surface {
	case "exec", "exec without a provider":
		want := exitProvider
		if surface == "exec" {
			want = exitSuccess
			resolved.Provider = config.ProviderProfile{
				Name: "test", ProviderKind: config.ProviderKindOpenAICompatible, BaseURL: "http://127.0.0.1/v1", Model: "test-model",
			}
		}
		if code := runWithDeps([]string{"exec", "say done"}, &stdout, &stderr, deps); code != want {
			t.Errorf("exit code = %d, want %d: %s", code, want, stderr.String())
		}
		if powerShellRuns() {
			t.Error("the shell check is still running after the run")
		}
		if surface == "exec" && !strings.Contains(provider.prompt, "Shell syntax: PowerShell") {
			t.Errorf("the prompt does not name PowerShell: %q", provider.prompt)
		}
	case "acp":
		workspace, err := buildACPWorkspace(context.Background(), root, resolved, agent.PermissionModeAsk, fillAppDeps(deps))
		if err != nil {
			t.Fatal(err)
		}
		namesPowerShell(workspace.Registry)
	case "tui", "tui that does not start":
		want, starts, started := exitCrash, surface == "tui", false
		if starts {
			want = exitSuccess
		}
		deps.runTUI = func(_ context.Context, options tui.Options) int {
			started = true
			namesPowerShell(options.Registry)
			return exitSuccess
		}
		if code := runWithDeps(nil, &stdout, &stderr, deps); code != want || started != starts {
			t.Errorf("exit code = %d, UI started: %v: %s", code, started, stderr.String())
		}
		if powerShellRuns() {
			t.Error("the shell check is still running after the terminal UI ended")
		}
	}
	if !contacted {
		t.Error("no MCP server was contacted")
	}
}
