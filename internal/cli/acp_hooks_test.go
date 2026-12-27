package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/Twigpine/zero/internal/acp"
	"github.com/Twigpine/zero/internal/agent"
	"github.com/Twigpine/zero/internal/config"
	"github.com/Twigpine/zero/internal/hooks"
	"github.com/Twigpine/zero/internal/workspacetrust"
	"github.com/Twigpine/zero/internal/zeroruntime"
)

const (
	hookLogEnv = "ZERO_TEST_HOOK_LOG"
	// hookKeyEnv holds the key of the configured provider. Its name does not look
	// like one, so only the sandbox of the session knows to keep it from a command.
	hookKeyEnv = "ZERO_TEST_PROVIDER_LOGIN"
)

// TestHookCommand is the program behind loggingHook, not a test of its own. It
// writes down that it ran, and refuses the tool call when it is told to.
func TestHookCommand(t *testing.T) {
	log := os.Getenv(hookLogEnv)
	if log == "" || flag.NArg() != 2 {
		t.Skip("only runs as the hook of another test")
	}
	var payload struct{ Event, Tool string }
	if err := json.NewDecoder(os.Stdin).Decode(&payload); err != nil {
		t.Fatal(err)
	}
	folder, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	file, err := os.OpenFile(log, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	line := strings.TrimSpace(fmt.Sprintf("%s: %s %s", flag.Arg(0), payload.Event, payload.Tool)) + " in " + filepath.Base(folder)
	if os.Getenv(hookKeyEnv) != "" {
		line += " with the provider's key"
	}
	_, err = fmt.Fprintln(file, line)
	if err := errors.Join(err, file.Close()); err != nil {
		t.Fatal(err)
	}
	if flag.Arg(1) == "refuse" {
		fmt.Fprintln(os.Stderr, "not allowed here")
		os.Exit(1)
	}
}

func loggingHook(id string, event hooks.Event, tool, verdict string) hooks.Definition {
	return hooks.Definition{
		ID: id, Event: event, Matcher: tool, Enabled: true,
		Command: os.Args[0], Args: []string{"-test.run=^TestHookCommand$", id, verdict},
	}
}

func writeHookConfig(t *testing.T, path string, definitions ...hooks.Definition) {
	t.Helper()
	if err := hooks.WriteConfig(path, hooks.Config{Enabled: true, Hooks: definitions}); err != nil {
		t.Fatal(err)
	}
}

// scriptedModel answers with the next tool call of its script, and with a sentence
// when there is none. It keeps the tool results it was sent.
type scriptedModel struct {
	calls   []zeroruntime.ToolCall
	results []string
}

func (m *scriptedModel) StreamCompletion(_ context.Context, request zeroruntime.CompletionRequest) (<-chan zeroruntime.StreamEvent, error) {
	if last := request.Messages[len(request.Messages)-1]; last.Role == zeroruntime.MessageRoleTool {
		m.results = append(m.results, last.Content)
	}
	events := make(chan zeroruntime.StreamEvent, 4)
	defer close(events)
	if len(m.calls) == 0 {
		events <- zeroruntime.StreamEvent{Type: zeroruntime.StreamEventText, Content: "done"}
	} else {
		call := m.calls[0]
		m.calls = m.calls[1:]
		id := fmt.Sprintf("call-%d", len(m.results))
		events <- zeroruntime.StreamEvent{Type: zeroruntime.StreamEventToolCallStart, ToolCallID: id, ToolName: call.Name}
		events <- zeroruntime.StreamEvent{Type: zeroruntime.StreamEventToolCallDelta, ToolCallID: id, ArgumentsFragment: call.Arguments}
		events <- zeroruntime.StreamEvent{Type: zeroruntime.StreamEventToolCallEnd, ToolCallID: id}
	}
	events <- zeroruntime.StreamEvent{Type: zeroruntime.StreamEventDone}
	return events, nil
}

// hookSurface runs zero with a scripted model and logs the hooks it starts.
type hookSurface struct {
	model scriptedModel
	deps  appDeps
	log   string
}

func newHookSurface(t *testing.T, sandboxed bool) *hookSurface {
	t.Helper()
	isolateCLIUserState(t)
	surface := &hookSurface{log: filepath.Join(t.TempDir(), "hooks.log")}
	t.Setenv(hookLogEnv, surface.log)
	t.Setenv(hookKeyEnv, "secret")
	surface.deps = appDeps{
		stdin: strings.NewReader(""),
		resolveConfig: func(string, config.Overrides) (config.ResolvedConfig, error) {
			resolved := execResolvedConfig()
			resolved.MaxTurns = 10
			resolved.Provider.APIKeyEnv = hookKeyEnv
			resolved.Sandbox.Enabled = &sandboxed
			return resolved, nil
		},
		resolveMCPConfig: func(string, bool) (config.MCPConfig, error) { return config.MCPConfig{}, nil },
		newProvider: func(config.ProviderProfile) (zeroruntime.Provider, error) {
			return &surface.model, nil
		},
	}
	return surface
}

// ran returns the hooks that were started since the last call.
func (s *hookSurface) ran(t *testing.T) []string {
	t.Helper()
	data, err := os.ReadFile(s.log)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err := errors.Join(err, os.Remove(s.log)); err != nil {
		t.Fatal(err)
	}
	return strings.Split(strings.TrimSpace(string(data)), "\n")
}

// acpEditor is the client of one zero acp process.
type acpEditor struct {
	surface *hookSurface
	client  *acp.Conn
	mu      sync.Mutex
	sent    bytes.Buffer // everything zero sent
}

func (e *acpEditor) Write(p []byte) (int, error) {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.sent.Write(p)
}

func (s *hookSurface) startEditor(t *testing.T) *acpEditor {
	t.Helper()
	installACPTestContext(t)
	serverIn, clientOut := io.Pipe()
	clientIn, serverOut := io.Pipe()
	e := &acpEditor{surface: s}
	deps := s.deps
	deps.stdin = serverIn
	exited := make(chan int, 1)
	go func() {
		exited <- runWithDeps([]string{"acp"}, io.MultiWriter(e, serverOut), io.Discard, deps)
		_ = serverOut.Close()
	}()
	e.client = acp.NewConn(clientIn, clientOut)
	go func() { _ = e.client.Serve(t.Context()) }()
	t.Cleanup(func() {
		_ = clientOut.Close()
		if code := <-exited; code != exitSuccess {
			t.Errorf("zero acp ended with exit code %d", code)
		}
	})
	return e
}

func (e *acpEditor) open(t *testing.T, folder string, mode agent.PermissionMode) (sessionID string) {
	t.Helper()
	var session acp.NewSessionResult
	if err := e.client.Call(t.Context(), acp.MethodSessionNew, acp.NewSessionParams{Cwd: folder}, &session); err != nil {
		t.Fatal(err)
	}
	e.setMode(t, session.SessionID, mode)
	return session.SessionID
}

func (e *acpEditor) setMode(t *testing.T, sessionID string, mode agent.PermissionMode) {
	t.Helper()
	if err := e.client.Call(t.Context(), acp.MethodSessionSetMode, acp.SetSessionModeParams{SessionID: sessionID, ModeID: string(mode)}, nil); err != nil {
		t.Fatal(err)
	}
}

// prompt lets the model make calls in one turn. It returns their results and what
// the editor was sent for the turn.
func (e *acpEditor) prompt(t *testing.T, sessionID string, calls ...zeroruntime.ToolCall) (results []string, sent string) {
	t.Helper()
	e.surface.model = scriptedModel{calls: calls}
	e.mu.Lock()
	e.sent.Reset()
	e.mu.Unlock()
	if err := e.client.Call(t.Context(), acp.MethodSessionPrompt, acp.PromptParams{
		SessionID: sessionID, Prompt: []acp.ContentBlock{{Type: "text", Text: "go"}},
	}, nil); err != nil {
		t.Fatal(err)
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.surface.model.results, e.sent.String()
}

func scriptedCall(name string, args map[string]any) zeroruntime.ToolCall {
	encoded, _ := json.Marshal(args)
	return zeroruntime.ToolCall{Name: name, Arguments: string(encoded)}
}

// An editor session starts the same hooks as zero exec, in the same order, in the
// folder of the session and through its sandbox, and a hook that refuses a tool
// keeps it from running.
func TestACPRunsTheSameHooksAsExec(t *testing.T) {
	for _, name := range []string{"exec", "acp"} {
		t.Run(name, func(t *testing.T) {
			surface := newHookSurface(t, false)
			folder := filepath.Join(t.TempDir(), "project")
			if err := os.Mkdir(folder, 0o700); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(folder, "secret.txt"), []byte("the secret"), 0o600); err != nil {
				t.Fatal(err)
			}
			if err := workspacetrust.Trust(folder); err != nil {
				t.Fatal(err)
			}
			paths, err := hooks.ResolvePaths(hooks.ResolvePathOptions{Cwd: folder})
			if err != nil {
				t.Fatal(err)
			}
			writeHookConfig(t, paths.UserConfigPath,
				loggingHook("user-start", hooks.EventSessionStart, "", "allow"),
				loggingHook("user-guard", hooks.EventBeforeTool, "read_file", "refuse"),
				loggingHook("user-end", hooks.EventSessionEnd, "", "allow"))
			writeHookConfig(t, paths.ProjectConfigPath,
				loggingHook("project-before", hooks.EventBeforeTool, "", "allow"),
				loggingHook("project-after", hooks.EventAfterTool, "", "allow"))

			calls := []zeroruntime.ToolCall{
				scriptedCall("read_file", map[string]any{"path": "secret.txt"}),
				scriptedCall("list_directory", map[string]any{"path": "."}),
			}
			var results []string
			if name == "exec" {
				surface.model.calls = calls
				var stdout, stderr bytes.Buffer
				if code := runWithDeps([]string{"exec", "-C", folder, "go"}, &stdout, &stderr, surface.deps); code != exitSuccess {
					t.Fatalf("exit code %d: %s", code, stderr.String())
				}
				results = surface.model.results
			} else {
				editor := surface.startEditor(t)
				results, _ = editor.prompt(t, editor.open(t, folder, agent.PermissionModeAuto), calls...)
			}

			if len(results) != 2 || !strings.Contains(results[0], `blocked by hook "user-guard": not allowed here`) {
				t.Errorf("the model was sent %q, want the first call refused by the hook", results)
			}
			want := []string{
				"user-start: sessionStart in project",
				"project-before: beforeTool read_file in project",
				"user-guard: beforeTool read_file in project",
				"project-before: beforeTool list_directory in project",
				"project-after: afterTool list_directory in project",
				"user-end: sessionEnd in project",
			}
			if got := surface.ran(t); !slices.Equal(got, want) {
				t.Errorf("hooks that ran:\n%s\nwant:\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
			}
		})
	}
}

// The hooks of a project run only while its folder is trusted, and the editor is
// told when they are left out. One zero acp process serves several folders, so the
// trust in one says nothing about another.
func TestACPRunsProjectHooksOnlyInATrustedFolder(t *testing.T) {
	surface := newHookSurface(t, false)
	folders := map[string]string{}
	for _, name := range []string{"first", "second"} {
		folders[name] = filepath.Join(t.TempDir(), name)
		writeHookConfig(t, filepath.Join(folders[name], ".zero", "hooks.json"),
			loggingHook("guard", hooks.EventBeforeTool, "list_directory", "refuse"))
	}
	editor := surface.startEditor(t)
	first := editor.open(t, folders["first"], agent.PermissionModeAuto)
	second := editor.open(t, folders["second"], agent.PermissionModeAuto)

	check := func(when, sessionID, folder string, trusted bool) {
		t.Helper()
		results, sent := editor.prompt(t, sessionID, scriptedCall("list_directory", map[string]any{"path": "."}))
		var want []string
		if trusted {
			want = []string{"guard: beforeTool list_directory in " + folder}
		}
		if got := surface.ran(t); !slices.Equal(got, want) {
			t.Errorf("%s: hooks that ran: %q, want %q", when, got, want)
		}
		if refused := len(results) == 1 && strings.Contains(results[0], "blocked by hook"); refused != trusted {
			t.Errorf("%s: the model was sent %q", when, results)
		}
		if told := strings.Contains(sent, "Project hooks were ignored in this untrusted workspace."); told == trusted {
			t.Errorf("%s: the editor was told that hooks were ignored: %v, want %v", when, told, !trusted)
		}
	}
	check("before anything is trusted", first, "first", false)
	if err := workspacetrust.Trust(folders["first"]); err != nil {
		t.Fatal(err)
	}
	check("after the first folder is trusted", first, "first", true)
	check("in the second folder", second, "second", false)
	editor.setMode(t, first, agent.PermissionModePlan)
	check("in plan mode", first, "first", true)
	if _, err := workspacetrust.Untrust(folders["first"]); err != nil {
		t.Fatal(err)
	}
	check("after the trust is taken back", first, "first", false)
}

// A file the user changed in the editor after the model read it is not overwritten,
// also when the read and the write are in different turns. Another session did not
// read the file at all.
func TestACPKeepsAChangeMadeInTheEditor(t *testing.T) {
	surface := newHookSurface(t, true)
	folder := t.TempDir()
	notes := filepath.Join(folder, "notes.txt")
	save := func(content string) {
		t.Helper()
		if err := os.WriteFile(notes, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	expect := func(when, want string) {
		t.Helper()
		if got, err := os.ReadFile(notes); err != nil || string(got) != want {
			t.Fatalf("%s the file is %q (%v), want %q", when, got, err, want)
		}
	}
	read := scriptedCall("read_file", map[string]any{"path": "notes.txt"})
	write := scriptedCall("write_file", map[string]any{"path": "notes.txt", "content": "from the model\n", "overwrite": true})

	save("one\n")
	editor := surface.startEditor(t)
	session := editor.open(t, folder, agent.PermissionModeAsk)
	editor.prompt(t, session, read)
	save("one\ntwo, from the user\n")
	results, _ := editor.prompt(t, session, write)
	expect("after a write based on the old content", "one\ntwo, from the user\n")
	if len(results) != 1 || !strings.Contains(results[0], "changed on disk since you last read it") {
		t.Fatalf("the model was sent %q, want it told to read the file again", results)
	}

	editor.prompt(t, session, read)
	results, _ = editor.prompt(t, editor.open(t, folder, agent.PermissionModeAsk), write)
	expect("after a write from a session that did not read the file", "one\ntwo, from the user\n")
	if len(results) != 1 || !strings.Contains(results[0], "has not been read exactly in this session") {
		t.Fatalf("the model was sent %q, want it told to read the file", results)
	}

	results, _ = editor.prompt(t, session, write)
	expect(fmt.Sprintf("after a write based on the current content (%q)", results), "from the model\n")
}
