package swarm

import (
	"context"
	"slices"
	"strings"
	"testing"

	"github.com/Twigpine/zero/internal/specialist"
	"github.com/Twigpine/zero/internal/streamjson"
	"github.com/Twigpine/zero/internal/tools"
)

// Every way to start a member must keep the orchestrator's disabled tools from it.
func TestMembersDoNotGetDisabledTools(t *testing.T) {
	children := make(chan []string, 4)
	launcher := NewSpecialistLauncher(specialist.Executor{
		BinaryPath: "/usr/local/bin/zero",
		RunChild: func(ctx context.Context, _ string, args []string, _ func(streamjson.Event)) (specialist.ChildRunResult, error) {
			children <- slices.Clone(args)
			<-ctx.Done() // stay running, so the member can be handed off
			return specialist.ChildRunResult{}, ctx.Err()
		},
	})
	reg, _ := newToolSwarm(t, launcher)
	run := func(name string, args map[string]any) string {
		t.Helper()
		result := reg.RunWithOptions(t.Context(), name, args, tools.RunOptions{
			PermissionGranted: true,
			DisabledTools:     []string{"bash", "write_file"},
		})
		if result.Status != tools.StatusOK {
			t.Fatalf("%s: %s", name, result.Output)
		}
		var childArgs []string
		select {
		case childArgs = <-children:
		case <-t.Context().Done():
			t.Fatalf("%s started no member", name)
		}
		at := slices.Index(childArgs, "--enabled-tools")
		if at < 0 {
			t.Fatalf("%s: no --enabled-tools in %q", name, childArgs)
		}
		allowed := strings.Split(childArgs[at+1], ",")
		if slices.Contains(allowed, "bash") || slices.Contains(allowed, "write_file") || !slices.Contains(allowed, "read_file") {
			t.Errorf("%s: member tools = %q, want no bash or write_file", name, allowed)
		}
		return result.Meta["task_id"]
	}

	taskID := run(SpawnToolName, map[string]any{"agent_type": "teammate", "task": "look"})
	run(HandoffToolName, map[string]any{"task_id": taskID, "to_agent_type": "subagent"})
	run(ScheduleToolName, map[string]any{"agent_type": "teammate", "task": "look", "every": "24h", "first_delay": "1ms"})
}
