package tui

import (
	"context"
	"strings"
	"testing"

	"github.com/Twigpine/zero/internal/config"
	"github.com/Twigpine/zero/internal/specialist"
	"github.com/Twigpine/zero/internal/streamjson"
	"github.com/Twigpine/zero/internal/zeroruntime"
)

func TestOrchestrateIsOfferedOnlyUnderZeromaxing(t *testing.T) {
	t.Setenv("XDG_DATA_HOME", t.TempDir())
	t.Setenv(config.MaxTurnsEnv, "")
	for profile, want := range map[string]bool{"balanced": false, "thorough": false, "zeromaxing": true} {
		provider := &fakeProvider{events: []zeroruntime.StreamEvent{
			{Type: zeroruntime.StreamEventText, Content: "done"},
			{Type: zeroruntime.StreamEventDone},
		}}
		m := newModel(context.Background(), Options{
			Cwd: t.TempDir(), ProviderName: "test", ModelName: "test-model", Provider: provider,
			OrchestrateTool: specialist.NewOrchestrateTool(specialist.Executor{}),
		})
		m, _ = m.handleProfileCommand(profile)
		_ = execCmd(m.runAgentWithOptions(1, context.Background(), "hello", nil, tuiAgentRunOptions{}))
		if len(provider.requests) == 0 {
			t.Fatalf("%s: no request was sent", profile)
		}
		offered := false
		for _, tool := range provider.requests[0].Tools {
			offered = offered || tool.Name == specialist.OrchestrateToolName
		}
		told := false
		for _, message := range provider.requests[0].Messages {
			told = told || strings.Contains(message.Content, "zeromaxing profile is active")
		}
		if offered != want || told != want {
			t.Errorf("%s: tool offered = %v, guidance = %v, want both %v", profile, offered, told, want)
		}
	}
}

func TestOrchestrateTasksGetTheirOwnCards(t *testing.T) {
	m := newModel(context.Background(), Options{Cwd: t.TempDir()})
	m.activeRunID = 1
	send := func(session, task string, event streamjson.Event) {
		event.SessionID = session
		event.Meta = map[string]string{specialist.PlanTaskMetaKey: task}
		updated, _ := m.Update(planTaskMsg(1, event))
		m = updated.(model)
	}
	send("s1", "callers", streamjson.Event{Type: streamjson.EventRunStart, Name: "explorer"})
	send("s2", "fix", streamjson.Event{Type: streamjson.EventRunStart, Name: "worker"})
	send("s1", "callers", streamjson.Event{Type: streamjson.EventToolCall, Name: "grep", Args: map[string]any{"pattern": "parsePlan"}})
	first, second := 1200, 640
	send("s1", "callers", streamjson.Event{Type: streamjson.EventUsage, TotalTokens: &first})
	send("s1", "callers", streamjson.Event{Type: streamjson.EventUsage, TotalTokens: &second})
	send("s2", "fix", streamjson.Event{Type: streamjson.EventRunEnd, Status: "error", Message: "tests failed"})

	callers, _ := m.specialists.getBySessionID("s1")
	if callers.status != specialistRunning || callers.description != "callers" || callers.toolCount != 1 || callers.tokenCount != 1840 || callers.currentDetail != "parsePlan" {
		t.Errorf("callers card = %+v", callers)
	}
	fix, _ := m.specialists.getBySessionID("s2")
	if fix.status != specialistError || fix.errorMsg != "tests failed" || fix.toolCount != 0 || fix.tokenCount != 0 {
		t.Errorf("fix card = %+v", fix)
	}
	if msg := planTaskMsg(1, streamjson.Event{Type: streamjson.EventToolCall, Name: "grep"}); msg != nil {
		t.Errorf("an ordinary Task event became %T", msg)
	}
}
