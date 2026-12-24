package agent

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/Twigpine/zero/internal/execution"
	"github.com/Twigpine/zero/internal/hooks"
	"github.com/Twigpine/zero/internal/sandbox"
	"github.com/Twigpine/zero/internal/tools"
	"github.com/Twigpine/zero/internal/zeroruntime"
)

// shellTestSetup returns a workspace with a plain repository in it. The only
// programs on PATH are those of the system and a git that runs script.
func shellTestSetup(t *testing.T, script string) string {
	t.Helper()
	// Removed late and without failing: on Windows a command that was just ended
	// can hold its working folder for a moment.
	root, err := os.MkdirTemp("", "zero-shell-test-")
	if err != nil {
		t.Fatal(err)
	}
	if root, err = filepath.EvalSymlinks(root); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		for deadline := time.Now().Add(10 * time.Second); os.RemoveAll(root) != nil; time.Sleep(50 * time.Millisecond) {
			if time.Now().After(deadline) {
				t.Logf("%s is still in use", root)
				return
			}
		}
	})
	for _, name := range []string{"objects", "refs"} {
		if err := os.MkdirAll(filepath.Join(root, ".git", name), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	for name, content := range map[string]string{"HEAD": "ref: refs/heads/main\n", "config": "[core]\n\tbare = false\n"} {
		if err := os.WriteFile(filepath.Join(root, ".git", name), []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
	}

	programs, git, system := t.TempDir(), "git", "/usr/bin"+string(filepath.ListSeparator)+"/bin"
	if runtime.GOOS == "windows" {
		git, system = "git.cmd", filepath.Join(os.Getenv("SystemRoot"), "System32")
		script = strings.ReplaceAll(script, "\n", "\r\n")
	}
	if err := os.WriteFile(filepath.Join(programs, git), []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	for _, entry := range os.Environ() {
		if name, _, _ := strings.Cut(entry, "="); strings.HasPrefix(strings.ToUpper(name), "GIT_") {
			t.Setenv(name, "")
			os.Unsetenv(name)
		}
	}
	t.Setenv("PATH", programs+string(filepath.ListSeparator)+system)
	t.Setenv("GIT_CONFIG_NOSYSTEM", "1")
	// The git config of the person who runs this test is not part of it. The folder
	// is not that of the programs, where "git" is a file and git/config an error.
	home := t.TempDir()
	for _, name := range []string{"HOME", "USERPROFILE", "XDG_CONFIG_HOME"} {
		t.Setenv(name, home)
	}
	t.Setenv("HOMEPATH", "")
	t.Setenv("HOMEDRIVE", "")
	return root
}

// meetingGit is a git that notes its start, waits until count of them have
// started, and ends with its number as output and exit code. The first one that
// waits for longer than 25 seconds says so and lets the others go on. It fails for
// anything but "git show", because Run asks git about the workspace on its own.
func meetingGit(t *testing.T, count int) (script string, started func() int) {
	t.Helper()
	notes := t.TempDir()
	t.Setenv("NOTES", notes)
	var test string
	for number := 1; number <= count; number++ {
		if runtime.GOOS == "windows" {
			test += fmt.Sprintf("if not exist \"%%NOTES%%\\%d\" goto missing\n", number)
		} else {
			test += fmt.Sprintf("[ -e \"$NOTES/%d\" ] || return 1\n", number)
		}
	}
	started = func() int {
		entries, err := os.ReadDir(notes)
		if err != nil {
			t.Error(err)
		}
		return len(entries)
	}
	if runtime.GOOS == "windows" {
		return "@echo off\nif not \"%1\"==\"show\" exit /b 1\nset turns=0\necho x>\"%NOTES%\\%2\"\n:again\nif exist \"%NOTES%\\alone\" goto alone\n" + test +
			"goto done\n:missing\nset /a turns+=1\nif %turns% gtr 25 echo x>\"%NOTES%\\alone\"\nping -n 2 127.0.0.1 >nul\ngoto again\n" +
			":alone\necho the others did not start\n:done\necho output %2\nexit /b %2\n", started
	}
	return "#!/bin/sh\n[ \"$1\" = show ] || exit 1\n: > \"$NOTES/$2\"\nmet() {\n" + test + "}\nturns=0\n" +
		"until met || [ -e \"$NOTES/alone\" ]; do\n  turns=$((turns+1))\n  [ $turns -gt 25 ] && : > \"$NOTES/alone\"\n  sleep 1\ndone\n" +
		"[ -e \"$NOTES/alone\" ] && echo 'the others did not start'\necho \"output $2\"\nexit \"$2\"\n", started
}

func shellCallEvents(id string, args map[string]any) []zeroruntime.StreamEvent {
	encoded, err := json.Marshal(args)
	if err != nil {
		panic(err)
	}
	return []zeroruntime.StreamEvent{
		{Type: zeroruntime.StreamEventToolCallStart, ToolCallID: id, ToolName: tools.ExecCommandToolName},
		{Type: zeroruntime.StreamEventToolCallDelta, ToolCallID: id, ArgumentsFragment: string(encoded)},
		{Type: zeroruntime.StreamEventToolCallEnd, ToolCallID: id},
	}
}

// Each git in this test ends only after all of them have started.
func TestReadOnlyShellCommandsRunSideBySide(t *testing.T) {
	const count = 4
	script, started := meetingGit(t, count)
	root := shellTestSetup(t, script)
	registry := tools.NewRegistry()
	registry.Register(tools.NewScopedExecCommandTool(root, nil, nil))

	var answer []zeroruntime.StreamEvent
	var want []string
	for number := 1; number <= count; number++ {
		id := strconv.Itoa(number)
		answer = append(answer, shellCallEvents(id, map[string]any{"cmd": "git show " + id, "yield_time_ms": 30000})...)
		want = append(want, "call "+id, "permission "+id, "result "+id)
	}
	answer = append(answer, zeroruntime.StreamEvent{Type: zeroruntime.StreamEventDone})
	provider := &mockProvider{turns: [][]zeroruntime.StreamEvent{
		answer,
		{{Type: zeroruntime.StreamEventText, Content: "done"}, {Type: zeroruntime.StreamEventDone}},
	}}

	var events []string
	_, err := Run(context.Background(), "look around", provider, Options{
		Registry:       registry,
		Cwd:            root,
		PermissionMode: PermissionModeFullAuto,
		OnToolCall: func(call ToolCall) {
			if len(events) == 0 && started() != 0 {
				t.Error("the first call was announced after the commands had started")
			}
			events = append(events, "call "+call.ID)
		},
		OnPermission: func(event PermissionEvent) { events = append(events, "permission "+event.ToolCallID) },
		OnToolResult: func(result ToolResult) {
			events = append(events, "result "+result.ToolCallID)
			if strings.Contains(result.Output, "the others did not start") {
				t.Errorf("git show %s ran alone", result.ToolCallID)
			}
			if !strings.Contains(result.Output, "output "+result.ToolCallID) || result.Meta["exit_code"] != result.ToolCallID {
				t.Errorf("git show %s has exit code %q and the output %q", result.ToolCallID, result.Meta["exit_code"], result.Output)
			}
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(events, want) {
		t.Errorf("events = %v, want %v", events, want)
	}
	var order []string
	for _, message := range provider.requests[1].Messages {
		if message.Role == zeroruntime.MessageRoleTool {
			order = append(order, message.ToolCallID)
		}
	}
	if !slices.Equal(order, []string{"1", "2", "3", "4"}) {
		t.Errorf("the model gets the results in the order %v", order)
	}
}

// The gits in this test never end. Two of the calls wait for a free place when
// the run is cancelled.
func TestCancelEndsShellCommandsThatRunSideBySide(t *testing.T) {
	const count = maxParallelReadTools + 2
	script, started := meetingGit(t, count)
	root := shellTestSetup(t, script)
	registry := tools.NewRegistry()
	execTool := tools.NewScopedExecCommandTool(root, nil, execution.NewProcessManager(execution.ProcessManagerOptions{}))
	registry.Register(execTool)
	controller := execTool.(tools.ExecSessionController)
	var answer []zeroruntime.StreamEvent
	for number := 1; number <= count; number++ {
		answer = append(answer, shellCallEvents(strconv.Itoa(number), map[string]any{"cmd": "git show " + strconv.Itoa(number), "yield_time_ms": 30000})...)
	}
	answer = append(answer, zeroruntime.StreamEvent{Type: zeroruntime.StreamEventDone})

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go func() {
		defer cancel()
		for deadline := time.Now().Add(20 * time.Second); started() < maxParallelReadTools; time.Sleep(20 * time.Millisecond) {
			if time.Now().After(deadline) {
				t.Errorf("only %d commands started", started())
				return
			}
		}
	}()
	var events, want []string
	for number := 1; number <= maxParallelReadTools; number++ {
		want = append(want, "call", "permission", "result")
	}
	result, err := Run(ctx, "look around", &mockProvider{turns: [][]zeroruntime.StreamEvent{answer}}, Options{
		Registry:       registry,
		Cwd:            root,
		PermissionMode: PermissionModeFullAuto,
		OnToolCall:     func(ToolCall) { events = append(events, "call") },
		OnPermission:   func(PermissionEvent) { events = append(events, "permission") },
		OnToolResult:   func(ToolResult) { events = append(events, "result") },
	})
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("Run returned %v, want the cancellation", err)
	}
	if started() != maxParallelReadTools {
		t.Errorf("%d commands started, want %d and none after the cancellation", started(), maxParallelReadTools)
	}
	if !slices.Equal(events, want) {
		t.Errorf("events = %v, want those of the commands that started: %v", events, want)
	}
	aborted := 0
	results := map[string]int{}
	for _, message := range result.Messages {
		if message.Role == zeroruntime.MessageRoleTool {
			results[message.ToolCallID]++
			if message.Content == abortedToolResultNotice {
				aborted++
			}
		}
	}
	if len(results) != count || aborted != 2 {
		t.Errorf("the transcript has results for %v, %d of them for a call that did not start, want one for each of %d calls and 2", results, aborted, count)
	}
	running := func(session tools.ExecSessionSnapshot) bool { return session.ExitCode == nil }
	for deadline := time.Now().Add(10 * time.Second); slices.ContainsFunc(controller.ExecSessions(), running); time.Sleep(20 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatalf("commands %v still run after the cancellation", controller.StopAllExecSessions())
		}
	}
}

func TestWhichShellCallsMayRunSideBySide(t *testing.T) {
	root := shellTestSetup(t, "")
	registry := tools.NewRegistry()
	registry.Register(tools.NewScopedExecCommandTool(root, nil, nil))
	registry.Register(tools.NewScopedBashTool(root, nil))
	engine := func(backend sandbox.Backend) *sandbox.Engine {
		return sandbox.NewEngine(sandbox.EngineOptions{WorkspaceRoot: root, Policy: sandbox.DefaultPolicy(), Backend: backend})
	}
	hooksFor := func(event hooks.Event, matcher string) *hooks.Dispatcher {
		return hooks.NewDispatcher(hooks.DispatcherOptions{Config: hooks.Config{Enabled: true, Hooks: []hooks.Definition{
			{ID: "hook", Event: event, Matcher: matcher, Command: "note", Enabled: true},
		}}})
	}
	granted := engine(sandbox.Backend{Name: sandbox.BackendUnavailable})
	if _, err := granted.GrantForSession(sandbox.GrantInput{ToolName: "exec_command", Decision: sandbox.GrantAllow}); err != nil {
		t.Fatal(err)
	}
	prefix := engine(agentNativeBackendStub())
	prefix.GrantCommandPrefixForSession("exec_command", []string{"git", "status"})

	// Variables of a sandbox that runs this test would make every command ask.
	t.Setenv(sandbox.EnvSandboxed, "")

	fullAuto := Options{PermissionMode: PermissionModeFullAuto, Cwd: root}
	with := func(change func(*Options)) Options {
		options := fullAuto
		change(&options)
		return options
	}
	for _, test := range []struct {
		name    string
		tool    string
		args    map[string]any
		options Options
		want    bool
	}{
		{"read", "exec_command", map[string]any{"cmd": "git status"}, fullAuto, true},
		{"read with bash", "bash", map[string]any{"command": "git status"}, fullAuto, true},
		{"workspace as folder", "exec_command", map[string]any{"cmd": "git status", "workdir": root}, fullAuto, true},
		{"unknown command", "exec_command", map[string]any{"cmd": "make"}, fullAuto, false},
		{"other folder", "exec_command", map[string]any{"cmd": "git status", "workdir": ".git"}, fullAuto, false},
		{"other folder with bash", "bash", map[string]any{"command": "git status", "cwd": ".git"}, fullAuto, false},
		{"terminal", "exec_command", map[string]any{"cmd": "git status", "tty": true}, fullAuto, false},
		{"outside of the sandbox", "exec_command", map[string]any{"cmd": "git status", "sandbox_permissions": "require_escalated"}, fullAuto, false},
		{"more permissions", "exec_command", map[string]any{"cmd": "git status", "additional_permissions": map[string]any{"network": map[string]any{"enabled": true}}}, fullAuto, false},
		{"no sandbox to rely on", "exec_command", map[string]any{"cmd": "git status"}, with(func(options *Options) { options.PermissionMode = PermissionModeAuto }), false},
		{"sandbox that asks", "exec_command", map[string]any{"cmd": "git status"}, with(func(options *Options) {
			options.PermissionMode, options.Sandbox = PermissionModeAuto, engine(sandbox.Backend{Name: sandbox.BackendUnavailable})
		}), false},
		{"active sandbox", "exec_command", map[string]any{"cmd": "git status"}, with(func(options *Options) {
			options.PermissionMode, options.Sandbox = PermissionModeAuto, engine(agentNativeBackendStub())
		}), true},
		{"approval for the session", "exec_command", map[string]any{"cmd": "git status"}, with(func(options *Options) {
			options.PermissionMode, options.Sandbox = PermissionModeAuto, granted
		}), true},
		{"approved prefix", "exec_command", map[string]any{"cmd": "git status"}, with(func(options *Options) {
			options.PermissionMode, options.Sandbox = PermissionModeAuto, prefix
		}), false},
		{"hook before", "exec_command", map[string]any{"cmd": "git status"}, with(func(options *Options) {
			options.Hooks = hooksFor(hooks.EventBeforeTool, "")
		}), false},
		{"hook after", "exec_command", map[string]any{"cmd": "git status"}, with(func(options *Options) {
			options.Hooks = hooksFor(hooks.EventAfterTool, "exec_command")
		}), false},
		{"hook for another tool", "exec_command", map[string]any{"cmd": "git status"}, with(func(options *Options) {
			options.Hooks = hooksFor(hooks.EventBeforeTool, "write_file")
		}), true},
	} {
		encoded, err := json.Marshal(test.args)
		if err != nil {
			t.Fatal(err)
		}
		call := ToolCall{ID: "c", Name: test.tool, Arguments: string(encoded)}
		if got := parallelSafeToolCall(registry, call, test.options); got != test.want {
			t.Errorf("%s: side by side = %t, want %t", test.name, got, test.want)
		}
	}
}
