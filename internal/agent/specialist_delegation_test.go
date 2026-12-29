package agent

import (
	"strings"
	"testing"

	"github.com/Twigpine/zero/internal/specialist"
)

func TestProjectSpecialistPermissionOrigin(t *testing.T) {
	for _, location := range []specialist.Location{specialist.LocationProject, specialist.LocationUser, specialist.LocationBuiltin} {
		tool := specialist.NewTaskTool(specialist.Executor{Load: func(specialist.LoadOptions) (specialist.LoadResult, error) {
			return specialist.LoadResult{Specialists: []specialist.Manifest{{
				Metadata: specialist.Metadata{Name: "worker"}, Location: location,
			}}}, nil
		}})
		args := map[string]any{"name": "worker", "prompt": "Review this change"}
		event, ok := buildPermissionEvent(ToolCall{Name: tool.Name()}, tool, args, false, PermissionModeAsk, Options{}, nil)
		if !ok || event.Action != PermissionActionPrompt {
			t.Fatal("expected a delegation prompt")
		}
		request := permissionRequestFromEvent(event, args, Options{})
		if strings.Contains(request.Reason, ".zero/specialists") != (location == specialist.LocationProject) {
			t.Errorf("%s delegation prompt has wrong origin: %q", location, request.Reason)
		}
	}
}

func TestSpecialistDelegationContext(t *testing.T) {
	if got := specialistDelegationContext(Options{}); got != "" {
		t.Fatalf("no specialists should yield an empty section, got %q", got)
	}
	got := specialistDelegationContext(Options{Specialists: []SpecialistInfo{
		{Name: "explorer", WhenToUse: "Read-only codebase exploration."},
		{Name: "  ", WhenToUse: "nameless, should be skipped"},
		{Name: "worker"},
	}})
	if !strings.Contains(got, "<specialists>") || !strings.Contains(got, "</specialists>") {
		t.Fatalf("missing specialists block: %q", got)
	}
	if !strings.Contains(got, "- explorer: Read-only codebase exploration.") {
		t.Fatalf("missing explorer line: %q", got)
	}
	if !strings.Contains(got, "- worker\n") {
		t.Fatalf("worker (no description) line missing: %q", got)
	}
	if strings.Contains(got, "nameless") {
		t.Fatalf("nameless entry should be skipped: %q", got)
	}
	for _, want := range []string{"reduce total context", "Do not delegate small direct work", "bounded assignment"} {
		if !strings.Contains(got, want) {
			t.Fatalf("missing evidence-driven delegation guidance %q: %q", want, got)
		}
	}
	for _, unwanted := range []string{"delegate to it proactively", "launch several specialists in parallel"} {
		if strings.Contains(got, unwanted) {
			t.Fatalf("retained broad delegation guidance %q: %q", unwanted, got)
		}
	}
}

func TestSystemPromptIncludesDelegationOnlyWithSpecialists(t *testing.T) {
	with := buildSystemPrompt(Options{Specialists: []SpecialistInfo{
		{Name: "explorer", WhenToUse: "Explore."},
	}})
	if !strings.Contains(with, "<specialists>") || !strings.Contains(with, "Task tool") {
		t.Fatalf("expected delegation guidance in system prompt: %q", with)
	}
	// Default (no specialists) must reproduce the prior prompt: no delegation block.
	without := buildSystemPrompt(Options{})
	if strings.Contains(without, "<specialists>") {
		t.Fatalf("delegation block must not appear without specialists")
	}
}
