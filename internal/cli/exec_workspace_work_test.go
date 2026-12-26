package cli

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/Twigpine/zero/internal/config"
	"github.com/Twigpine/zero/internal/hooks"
	"github.com/Twigpine/zero/internal/mcp"
	"github.com/Twigpine/zero/internal/sessions"
	"github.com/Twigpine/zero/internal/tools"
	"github.com/Twigpine/zero/internal/zeroruntime"
)

// promptRecordingProvider calls the named tool first, if there is one, and then
// answers.
type promptRecordingProvider struct {
	tool, arguments string
	requests        []zeroruntime.CompletionRequest
}

func (provider *promptRecordingProvider) StreamCompletion(_ context.Context, request zeroruntime.CompletionRequest) (<-chan zeroruntime.StreamEvent, error) {
	provider.requests = append(provider.requests, request)
	events := make(chan zeroruntime.StreamEvent, 4)
	if provider.tool != "" && len(provider.requests) == 1 {
		events <- zeroruntime.StreamEvent{Type: zeroruntime.StreamEventToolCallStart, ToolCallID: "call", ToolName: provider.tool}
		events <- zeroruntime.StreamEvent{Type: zeroruntime.StreamEventToolCallDelta, ToolCallID: "call", ArgumentsFragment: provider.arguments}
		events <- zeroruntime.StreamEvent{Type: zeroruntime.StreamEventToolCallEnd, ToolCallID: "call"}
	} else {
		events <- zeroruntime.StreamEvent{Type: zeroruntime.StreamEventText, Content: "done"}
	}
	events <- zeroruntime.StreamEvent{Type: zeroruntime.StreamEventDone}
	close(events)
	return events, nil
}

func writeWorkspaceFile(t *testing.T, root, name string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(root, name), []byte("x\n"), 0o600); err != nil {
		t.Fatal(err)
	}
}

// execWorkspaceWorkDeps runs exec in root with one MCP server that connect
// stands in for, and reports the workspace work the run started.
func execWorkspaceWorkDeps(t *testing.T, root string, provider zeroruntime.Provider, started chan<- *execWorkspaceWork, connect func() error) appDeps {
	t.Helper()
	return appDeps{
		getwd: func() (string, error) { return root, nil },
		resolveConfig: func(string, config.Overrides) (config.ResolvedConfig, error) {
			return config.ResolvedConfig{
				ActiveProvider: "test",
				Provider: config.ProviderProfile{
					Name:         "test",
					ProviderKind: config.ProviderKindOpenAICompatible,
					BaseURL:      "http://127.0.0.1/v1",
					Model:        "test-model",
				},
				MaxTurns: 3,
			}, nil
		},
		resolveMCPConfig: func(string, bool) (config.MCPConfig, error) {
			return config.MCPConfig{Servers: map[string]config.MCPServerConfig{
				"docs": {Type: "stdio", Command: "docs-mcp"},
			}}, nil
		},
		newMCPStore: func() (*mcp.PermissionStore, error) { return nil, nil },
		registerMCPTools: func(context.Context, *tools.Registry, config.MCPConfig, mcp.RegisterOptions) (mcpToolRuntime, error) {
			return closeFunc(func() error { return nil }), connect()
		},
		newProvider: func(config.ProviderProfile) (zeroruntime.Provider, error) { return provider, nil },
		newSessionStore: func() *sessions.Store {
			return sessions.NewStore(sessions.StoreOptions{RootDir: t.TempDir()})
		},
		startExecWorkspaceWork: func(workspaceRoot string) *execWorkspaceWork {
			work := startExecWorkspaceWork(workspaceRoot)
			started <- work
			return work
		},
	}
}

// Connecting an MCP server over the network took longer than every other step
// before the first request, and the git work waited for it to end. The server
// here only connects once that work is done, so a run that puts one after the
// other fails.
func TestExecDoesItsWorkspaceWorkWhileMCPServersConnect(t *testing.T) {
	for _, test := range []struct {
		name     string
		args     []string
		provider func() (zeroruntime.Provider, func() []zeroruntime.CompletionRequest)
	}{
		{"run", []string{"exec", "hello"}, func() (zeroruntime.Provider, func() []zeroruntime.CompletionRequest) {
			provider := &promptRecordingProvider{tool: "write_file", arguments: `{"path":"new.go","content":"x"}`}
			return provider, func() []zeroruntime.CompletionRequest { return provider.requests }
		}},
		{"spec draft", []string{"exec", "--use-spec", "hello"}, func() (zeroruntime.Provider, func() []zeroruntime.CompletionRequest) {
			provider := &submitSpecExecProvider{}
			return provider, func() []zeroruntime.CompletionRequest { return provider.requests }
		}},
	} {
		t.Run(test.name, func(t *testing.T) {
			root := t.TempDir()
			runGitForScratchTest(t, root, "init")
			writeWorkspaceFile(t, root, "early.go")
			writeWorkspaceFile(t, root, "_debug_early.py")

			started := make(chan *execWorkspaceWork, 1)
			provider, requests := test.provider()
			var stdout, stderr bytes.Buffer
			code := runWithDeps(test.args, &stdout, &stderr, execWorkspaceWorkDeps(t, root, provider, started, func() error {
				select {
				case work := <-started:
					work.scratchBaseline()
					<-work.scan.Done()
				case <-time.After(10 * time.Second):
					t.Error("the MCP servers are connected before the workspace work starts")
				}
				writeWorkspaceFile(t, root, "late.go")
				writeWorkspaceFile(t, root, "_debug_late.py")
				return nil
			}))
			if code != exitSuccess {
				t.Fatalf("exit code %d: %s", code, stderr.String())
			}

			// The first request carries what the early scan saw. Naming late.go would
			// mean the workspace was scanned a second time.
			if len(requests()) == 0 {
				t.Fatal("no request was sent")
			}
			prompt := requests()[0].Messages[0].Content
			if !strings.Contains(prompt, "early.go") {
				t.Errorf("the prompt does not list the workspace:\n%s", prompt)
			}
			if strings.Contains(prompt, "late.go") {
				t.Error("the workspace was scanned again after the servers connected")
			}
			if test.name != "run" {
				return
			}
			warning := stderr.String()
			if !strings.Contains(warning, "_debug_late.py") || strings.Contains(warning, "_debug_early.py") {
				t.Errorf("want a warning about _debug_late.py only, got: %s", warning)
			}
		})
	}
}

// Looking for files the run left behind takes a second git status, and the end of
// the run waits for it. A run that only read files has none to look for.
func TestExecLooksForScratchFilesOnlyWhenItCanHaveLeftSome(t *testing.T) {
	for _, test := range []struct {
		name     string
		provider promptRecordingProvider
		hooks    []hooks.Definition
		want     bool
	}{
		{name: "answer only"},
		{name: "reads a file", provider: promptRecordingProvider{tool: "read_file", arguments: `{"path":"early.go"}`}},
		{name: "writes a file", provider: promptRecordingProvider{tool: "write_file", arguments: `{"path":"new.go","content":"x"}`}, want: true},
		{name: "calls an unknown tool", provider: promptRecordingProvider{tool: "no_such_tool", arguments: `{}`}, want: true},
		{name: "has a hook", hooks: []hooks.Definition{{ID: "after", Event: hooks.EventAfterTool, Matcher: "other", Command: "true", Enabled: true}}, want: true},
		{name: "has a disabled hook", hooks: []hooks.Definition{{ID: "after", Event: hooks.EventAfterTool, Matcher: "other", Command: "true"}}},
	} {
		t.Run(test.name, func(t *testing.T) {
			configRoot := t.TempDir()
			t.Setenv("XDG_CONFIG_HOME", configRoot)
			writeUserHooks(t, configRoot, true, test.hooks...)
			root := t.TempDir()
			runGitForScratchTest(t, root, "init")
			writeWorkspaceFile(t, root, "early.go")

			// The file stands for whatever a second git status would find.
			started := make(chan *execWorkspaceWork, 1)
			var stdout, stderr bytes.Buffer
			code := runWithDeps([]string{"exec", "hello"}, &stdout, &stderr, execWorkspaceWorkDeps(t, root, &test.provider, started, func() error {
				(<-started).scratchBaseline()
				writeWorkspaceFile(t, root, "_debug_late.py")
				return nil
			}))
			if code != exitSuccess {
				t.Fatalf("exit code %d: %s", code, stderr.String())
			}
			if got := strings.Contains(stderr.String(), "_debug_late.py"); got != test.want {
				t.Errorf("looked for scratch files: %v, want %v; stderr: %s", got, test.want, stderr.String())
			}
		})
	}
}

// A run that fails after the work has started must not leave git running in the
// workspace: Windows then refuses to remove the folder.
func TestExecStopsItsWorkspaceWorkWhenARunEndsEarly(t *testing.T) {
	root := t.TempDir()
	runGitForScratchTest(t, root, "init")
	started := make(chan *execWorkspaceWork, 1)
	var stdout, stderr bytes.Buffer
	code := runWithDeps([]string{"exec", "hello"}, &stdout, &stderr, execWorkspaceWorkDeps(t, root, &promptRecordingProvider{}, started, func() error {
		return errors.New("no such server")
	}))
	if code == exitSuccess {
		t.Fatal("the run went ahead without its MCP server")
	}
	work := <-started
	for name, done := range map[string]<-chan struct{}{"scratch file check": work.baselineDone, "scan": work.scan.Done()} {
		select {
		case <-done:
		default:
			t.Errorf("the run returned while its %s was still going", name)
		}
	}
}

func TestExecListToolsLeavesTheWorkspaceAlone(t *testing.T) {
	started := make(chan *execWorkspaceWork, 1)
	var stdout, stderr bytes.Buffer
	code := runWithDeps([]string{"exec", "--list-tools"}, &stdout, &stderr, execWorkspaceWorkDeps(t, t.TempDir(), &promptRecordingProvider{}, started, func() error { return nil }))
	if code != exitSuccess {
		t.Fatalf("exit code %d: %s", code, stderr.String())
	}
	if len(started) != 0 {
		t.Error("listing the tools scanned the workspace")
	}
}
