package specialist

import (
	"context"
	"os"
	"slices"
	"strings"
	"testing"

	"github.com/Twigpine/zero/internal/background"
	"github.com/Twigpine/zero/internal/sessions"
	"github.com/Twigpine/zero/internal/streamjson"
	"github.com/Twigpine/zero/internal/tools"
)

// taskChildArgs runs the Task tool against a "worker" specialist and returns the
// arguments its child was started with, or nil if no child was started.
func taskChildArgs(t *testing.T, workerTools []string, args map[string]any, disabled []string) ([]string, tools.Result) {
	t.Helper()
	store := sessions.NewStore(sessions.StoreOptions{RootDir: t.TempDir()})
	parent, err := store.Create(sessions.CreateInput{SessionID: "parent"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.Create(sessions.CreateInput{
		SessionID:       "old_child",
		SessionKind:     sessions.SessionKindChild,
		Tag:             SessionTagSpecialist,
		Depth:           1,
		ParentSessionID: parent.SessionID,
		AgentName:       "worker",
	}); err != nil {
		t.Fatal(err)
	}
	manager, err := background.NewManagerWithOptions(background.ManagerOptions{RootDir: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	var childArgs []string
	zero := 0
	tool := NewTaskTool(Executor{
		BinaryPath: "/usr/local/bin/zero",
		Load: func(LoadOptions) (LoadResult, error) {
			return LoadResult{Specialists: []Manifest{{
				Metadata:      Metadata{Name: "worker", Description: "Worker", Tools: workerTools},
				SystemPrompt:  "Work.",
				ResolvedTools: slices.Clone(workerTools),
			}}}, nil
		},
		SessionStore:      store,
		BackgroundManager: manager,
		NewSessionID:      func() (string, error) { return "new_child", nil },
		LaunchBackground: func(_ string, args []string, outputFile string, _ func(int)) (int, error) {
			childArgs = slices.Clone(args)
			return 9876, os.WriteFile(outputFile, nil, 0o600)
		},
		RunChild: func(_ context.Context, _ string, args []string, _ func(streamjson.Event)) (ChildRunResult, error) {
			childArgs = slices.Clone(args)
			return ChildRunResult{Events: []streamjson.Event{
				{Type: streamjson.EventFinal, Text: "done"},
				{Type: streamjson.EventRunEnd, Status: "success", ExitCode: &zero},
			}}, nil
		},
	})
	result := tool.RunWithOptions(context.Background(), args, tools.RunOptions{
		PermissionGranted: true,
		SessionID:         parent.SessionID,
		DisabledTools:     disabled,
	})
	return childArgs, result
}

func TestTaskWithholdsDisabledToolsFromItsChild(t *testing.T) {
	for name, args := range map[string]map[string]any{
		"fresh":      {"name": "worker", "prompt": "look"},
		"background": {"name": "worker", "prompt": "look", "run_in_background": true},
		"resume":     {"resume": "old_child", "prompt": "look"},
	} {
		t.Run(name, func(t *testing.T) {
			childArgs, result := taskChildArgs(t, []string{"read_file", "bash", "grep"}, args, []string{"bash", "write_file", "tool_search"})
			if result.Status != tools.StatusOK {
				t.Fatalf("Task failed: %s", result.Output)
			}
			if !containsSequence(childArgs, []string{"--enabled-tools", "read_file,grep"}) {
				t.Fatalf("child args = %q, want read_file and grep only", childArgs)
			}
			if !containsSequence(childArgs, []string{"--disabled-tools", "tool_search"}) {
				t.Fatalf("child args = %q, want tool_search disabled", childArgs)
			}
		})
	}
}

func TestTaskStartsNoChildWhenEveryToolIsDisabled(t *testing.T) {
	for name, args := range map[string]map[string]any{
		"fresh":  {"name": "worker", "prompt": "look"},
		"resume": {"resume": "old_child", "prompt": "look"},
	} {
		t.Run(name, func(t *testing.T) {
			childArgs, result := taskChildArgs(t, []string{"bash"}, args, []string{"bash"})
			if childArgs != nil {
				t.Fatalf("a child was started: %q", childArgs)
			}
			if result.Status != tools.StatusError || !strings.Contains(result.Output, "--disabled-tools") {
				t.Fatalf("result = %s %q, want an error naming --disabled-tools", result.Status, result.Output)
			}
		})
	}
}
