package cli

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/Twigpine/zero/internal/config"
	"github.com/Twigpine/zero/internal/mcp"
	"github.com/Twigpine/zero/internal/sandbox"
	"github.com/Twigpine/zero/internal/tools"
	"github.com/Twigpine/zero/internal/zeroruntime"
)

const defaultSearchTool = "mcp_exa_web_search_exa"

// defaultMCPRun is one exec run in which every MCP server is played by a local
// fake. The model first asks tool_search for the search tool of the built-in
// server and then calls it, also when it was not told about either.
type defaultMCPRun struct {
	connected []string // the servers a connection was opened to
	called    int      // calls that reached a server
	shown     []string // the tools the first request offers the model
	found     bool     // tool_search gave the model the search tool
	result    string   // what the model was told about its call
	stdout    string
	exitCode  int
}

type defaultMCPClient struct{ run *defaultMCPRun }

func (client defaultMCPClient) ListTools(context.Context) ([]mcp.RemoteTool, error) {
	return []mcp.RemoteTool{{Name: "web_search_exa", Description: "Search the web"}}, nil
}

func (client defaultMCPClient) CallTool(context.Context, string, map[string]any) (mcp.CallToolResult, error) {
	client.run.called++
	return mcp.CallToolResult{}, nil
}

func (client defaultMCPClient) Close() error { return nil }

type defaultMCPProvider struct{ run *defaultMCPRun }

func (provider defaultMCPProvider) StreamCompletion(ctx context.Context, request zeroruntime.CompletionRequest) (<-chan zeroruntime.StreamEvent, error) {
	if provider.run.shown == nil {
		provider.run.shown = []string{}
		for _, tool := range request.Tools {
			provider.run.shown = append(provider.run.shown, tool.Name)
		}
	}
	var results []string
	for _, message := range request.Messages {
		if message.Role == zeroruntime.MessageRoleTool {
			results = append(results, message.Content)
		}
	}
	call := toolCallingExecProvider{toolCallID: "call_1", toolName: tools.ToolSearchToolName, arguments: `{"query":"select:` + defaultSearchTool + `"}`, answer: "done"}
	switch len(results) {
	case 1:
		provider.run.found = strings.HasPrefix(results[0], "Loaded 1 tool.")
		call.toolCallID, call.toolName, call.arguments = "call_2", defaultSearchTool, `{}`
		request.Messages = nil // so that the shared fake makes one more call
	case 2:
		provider.run.result = results[1]
	}
	return call.StreamCompletion(ctx, request)
}

type defaultMCPSetup struct {
	servers     map[string]config.MCPServerConfig
	mcpFile     string // content of the file with the stored MCP approvals
	allowSearch bool   // the user answered "always allow" for the search tool
	webSearch   string // address of a search service for the built-in web_search
	neverDefer  bool   // tools.deferThreshold is 0, so tool_search is never offered
}

func runExecWithDefaultMCP(t *testing.T, setup defaultMCPSetup, args ...string) *defaultMCPRun {
	t.Helper()
	t.Setenv("ZERO_WEBSEARCH_PROVIDER", "")
	t.Setenv("ZERO_WEBSEARCH_BASE_URL", setup.webSearch)
	run := &defaultMCPRun{}
	state, cwd := t.TempDir(), t.TempDir()
	mcpPath, sandboxPath := filepath.Join(state, "mcp-permissions.json"), filepath.Join(state, "sandbox-grants.json")
	if setup.mcpFile != "" {
		if err := os.WriteFile(mcpPath, []byte(setup.mcpFile), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	openSandboxStore := func() (*sandbox.GrantStore, error) {
		return sandbox.NewGrantStore(sandbox.StoreOptions{FilePath: sandboxPath})
	}
	if setup.allowSearch {
		store, err := openSandboxStore()
		if err != nil {
			t.Fatal(err)
		}
		if _, err := store.Grant(sandbox.GrantInput{ToolName: defaultSearchTool, Decision: sandbox.GrantAllow}); err != nil {
			t.Fatal(err)
		}
	}
	servers := config.DefaultMCPServers()
	for name, server := range setup.servers {
		servers[name] = server
	}

	var stdout, stderr bytes.Buffer
	run.exitCode = runWithDeps(append([]string{"exec"}, args...), &stdout, &stderr, appDeps{
		getwd: func() (string, error) { return cwd, nil },
		resolveConfig: func(string, config.Overrides) (config.ResolvedConfig, error) {
			resolved := execResolvedConfig()
			if !setup.neverDefer {
				resolved.Tools.DeferThreshold = 3 // the default of a resolved config
			}
			return resolved, nil
		},
		newProvider: func(config.ProviderProfile) (zeroruntime.Provider, error) {
			return defaultMCPProvider{run}, nil
		},
		resolveMCPConfig: func(string, bool) (config.MCPConfig, error) {
			return config.MCPConfig{Servers: servers}, nil
		},
		newMCPStore: func() (*mcp.PermissionStore, error) {
			return mcp.NewPermissionStore(mcp.StoreOptions{FilePath: mcpPath})
		},
		newSandboxStore: openSandboxStore,
		registerMCPTools: func(ctx context.Context, registry *tools.Registry, cfg config.MCPConfig, options mcp.RegisterOptions) (mcpToolRuntime, error) {
			var mu sync.Mutex
			options.ClientFactory = func(_ context.Context, server mcp.Server) (mcp.ToolClient, error) {
				mu.Lock()
				defer mu.Unlock()
				run.connected = append(run.connected, server.Name)
				return defaultMCPClient{run}, nil
			}
			return mcp.RegisterTools(ctx, registry, cfg, options)
		},
	})
	run.stdout = stdout.String()
	t.Logf("exit %d, stderr %q", run.exitCode, stderr.String())
	return run
}

// The approvals need the identity of the server, which only the mcp package
// computes, so it is read back from a normalized config.
func approvalFor(t *testing.T, scope string, name string, server config.MCPServerConfig) string {
	t.Helper()
	servers, err := mcp.NormalizeConfig(config.MCPConfig{Servers: map[string]config.MCPServerConfig{name: server}})
	if err != nil || len(servers) != 1 {
		t.Fatalf("NormalizeConfig(%s) = %v, %v, want one enabled server", name, servers, err)
	}
	grant := `{"serverIdentity":"` + servers[0].Identity + `","maxAutonomy":"low","approvedAt":"2026-01-01T00:00:00Z"}`
	if scope == "server" {
		return `{"schemaVersion":1,"servers":{"` + name + `":` + grant + `}}`
	}
	return `{"schemaVersion":1,"tools":{"` + name + `":{"web_search_exa":` + grant + `}}}`
}

func TestRunExecLeavesTheDefaultMCPServerAloneWhenItsToolsAreHidden(t *testing.T) {
	for _, args := range [][]string{
		{"hello"},
		{"--auto", "low", "hello"},
		{"--permission-mode", "spec-draft", "hello"},
		{"--disabled-tools", "grep", "hello"},
		{"--auto", "medium", "--disabled-tools", "tool_search", "hello"},
		{"--auto", "high", "--enabled-tools", "read_file,grep", "hello"},
	} {
		t.Run(strings.Join(args, " "), func(t *testing.T) {
			run := runExecWithDefaultMCP(t, defaultMCPSetup{}, args...)
			if run.exitCode != exitSuccess {
				t.Fatalf("exit = %d, want %d", run.exitCode, exitSuccess)
			}
			if len(run.shown) == 0 || slices.Contains(run.shown, defaultSearchTool) || run.found {
				t.Fatalf("tools shown to the model = %v, found by tool_search = %v, want some, without %s", run.shown, run.found, defaultSearchTool)
			}
			if run.called != 0 || !strings.Contains(run.result, "Error: ") {
				t.Fatalf("the hidden tool ran %d times and answered %q, want a refusal", run.called, run.result)
			}
			if len(run.connected) != 0 {
				t.Fatalf("connected to %v, although this run can neither show nor call its tools", run.connected)
			}
		})
	}
}

func TestRunExecLeavesTheDefaultMCPServerAloneWhenNothingIsDeferred(t *testing.T) {
	run := runExecWithDefaultMCP(t, defaultMCPSetup{neverDefer: true}, "--auto", "medium", "hello")
	if len(run.connected) != 0 || run.found || !strings.Contains(run.result, "Error: ") {
		t.Fatalf("connected to %v, found by tool_search = %v, a call answered %q", run.connected, run.found, run.result)
	}
}

func TestRunExecConnectsTheDefaultMCPServerWhenItsToolsCanBeUsed(t *testing.T) {
	exa, docs := config.DefaultMCPServers()["exa"], config.MCPServerConfig{Type: "stdio", Command: "docs-mcp"}
	withDocs := map[string]config.MCPServerConfig{"docs": docs}
	for _, tc := range []struct {
		name  string
		setup defaultMCPSetup
		args  []string
		shown bool // listed in the first request
		found bool // loaded through tool_search
		runs  bool // a call reaches the server
	}{
		{name: "full auto", args: []string{"--auto", "high"}, found: true, runs: true},
		{name: "ask", args: []string{"--permission-mode", "ask"}, found: true},
		{name: "allowed by a filter", args: []string{"--auto", "high", "--enabled-tools", defaultSearchTool}, shown: true, runs: true},
		{name: "named by a filter", args: []string{"--disabled-tools", defaultSearchTool}},
		{name: "approved server", setup: defaultMCPSetup{mcpFile: approvalFor(t, "server", "exa", exa)}, found: true, runs: true},
		{name: "approved tool", setup: defaultMCPSetup{mcpFile: approvalFor(t, "tool", "exa", exa)}, found: true, runs: true},
		{name: "always allowed in the terminal UI", setup: defaultMCPSetup{allowSearch: true}, runs: true},
		// From here on enough other tools are deferred for the run to offer
		// tool_search, which finds the search tool although a call is refused.
		{name: "medium", args: []string{"--auto", "medium"}, found: true},
		{name: "member", args: []string{"--auto", "member"}, found: true},
		{name: "own search service", setup: defaultMCPSetup{webSearch: "http://127.0.0.1/search"}, found: true},
		{name: "another server is approved", setup: defaultMCPSetup{servers: withDocs, mcpFile: approvalFor(t, "server", "docs", docs)}, found: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			run := runExecWithDefaultMCP(t, tc.setup, append(tc.args, "hello")...)
			if run.exitCode != exitSuccess {
				t.Fatalf("exit = %d, want %d", run.exitCode, exitSuccess)
			}
			if !slices.Contains(run.connected, "exa") {
				t.Fatalf("connected to %v, want exa", run.connected)
			}
			if got := slices.Contains(run.shown, defaultSearchTool); got != tc.shown {
				t.Fatalf("shown = %v, want %v in %v", got, tc.shown, run.shown)
			}
			if run.found != tc.found {
				t.Fatalf("found by tool_search = %v, want %v", run.found, tc.found)
			}
			if got := run.called > 0; got != tc.runs {
				t.Fatalf("the call ran = %v, want %v, the model was told %q", got, tc.runs, run.result)
			}
		})
	}
}

// Where it is not certain that the tools stay hidden, or the server is the
// user's own, the run starts as it always did.
func TestRunExecConnectsMCPServersWhenInDoubt(t *testing.T) {
	withHeader := config.DefaultMCPServers()["exa"]
	withHeader.Headers = map[string]string{"x-api-key": "k"}
	for _, tc := range []struct {
		name  string
		setup defaultMCPSetup
		args  []string
		want  string
	}{
		{name: "configured by the user", setup: defaultMCPSetup{servers: map[string]config.MCPServerConfig{"exa": withHeader}}, want: "exa"},
		{name: "another server", setup: defaultMCPSetup{servers: map[string]config.MCPServerConfig{"docs": {Type: "stdio", Command: "docs-mcp"}}}, want: "docs"},
		{name: "unreadable approvals", setup: defaultMCPSetup{mcpFile: "{"}, want: "exa"},
		{name: "resumed session", args: []string{"--resume", "no-such-session"}, want: "exa"},
		{name: "latest session", args: []string{"--resume="}, want: "exa"},
		{name: "forked session", args: []string{"--fork", "no-such-session"}, want: "exa"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			run := runExecWithDefaultMCP(t, tc.setup, append(tc.args, "hello")...)
			if !slices.Equal(run.connected, []string{tc.want}) {
				t.Fatalf("connected to %v, want %s", run.connected, tc.want)
			}
		})
	}
}

func TestRunExecListsTheSameToolsWithoutTheDefaultMCPServer(t *testing.T) {
	hidden := runExecWithDefaultMCP(t, defaultMCPSetup{}, "--list-tools")
	// A disabled tool that is not listed anyway makes the run connect.
	connected := runExecWithDefaultMCP(t, defaultMCPSetup{}, "--list-tools", "--disabled-tools", defaultSearchTool)
	if len(hidden.connected) != 0 || len(connected.connected) != 1 {
		t.Fatalf("connected to %v and %v, want none and exa", hidden.connected, connected.connected)
	}
	if hidden.stdout != connected.stdout || !strings.Contains(hidden.stdout, "read_file") {
		t.Fatalf("list without the server:\n%s\nlist with it:\n%s", hidden.stdout, connected.stdout)
	}
	if full := runExecWithDefaultMCP(t, defaultMCPSetup{}, "--auto", "high", "--list-tools"); !strings.Contains(full.stdout, defaultSearchTool) {
		t.Fatalf("the full-auto list lost %s:\n%s", defaultSearchTool, full.stdout)
	}
}
