package tui

import (
	"context"
	"strings"
	"testing"

	tea "charm.land/bubbletea/v2"

	"github.com/Twigpine/zero/internal/sessions"
	"github.com/Twigpine/zero/internal/streamjson"
	"github.com/Twigpine/zero/internal/tools"
	"github.com/Twigpine/zero/internal/zeroruntime"
)

// childStreamTool stands for the Task tool: it passes on the events of a child.
type childStreamTool struct{ tools.Tool }

func (childStreamTool) Name() string { return "Task" }

func (childStreamTool) RunWithOptions(_ context.Context, _ map[string]any, options tools.RunOptions) tools.Result {
	first, second := 1200, 640
	options.Progress(streamjson.Event{Type: streamjson.EventUsage, TotalTokens: &first})
	options.Progress(streamjson.Event{Type: streamjson.EventToolCall, Name: "read_file"})
	options.Progress(streamjson.Event{Type: streamjson.EventUsage, TotalTokens: &second})
	return tools.Result{Status: tools.StatusOK, Output: "done", Meta: map[string]string{"session_id": "child"}}
}

func TestSpecialistCardShowsTheTokensOfTheChild(t *testing.T) {
	registry := tools.NewRegistry()
	registry.Register(childStreamTool{tools.NewReadFileTool(t.TempDir())})
	m := newModel(context.Background(), Options{Registry: registry, Provider: &scriptedProvider{scripts: [][]zeroruntime.StreamEvent{
		{
			{Type: zeroruntime.StreamEventToolCallStart, ToolCallID: "call", ToolName: "Task"},
			{Type: zeroruntime.StreamEventToolCallDelta, ToolCallID: "call", ArgumentsFragment: `{"name":"worker","description":"fix the parser","prompt":"go"}`},
			{Type: zeroruntime.StreamEventToolCallEnd, ToolCallID: "call"},
			{Type: zeroruntime.StreamEventDone},
		},
		{{Type: zeroruntime.StreamEventText, Content: "ok"}, {Type: zeroruntime.StreamEventDone}},
	}}})
	m.width, m.height, m.activeRunID = 100, 40, 1
	m.altScreen, m.headerPrinted = true, true
	var messages []tea.Msg
	m.runtimeMessageSink = func(msg tea.Msg) { messages = append(messages, msg) }
	execCmd(m.runAgentWithOptions(1, context.Background(), "go", nil, tuiAgentRunOptions{}))
	running := false
	for _, msg := range messages {
		updated, _ := m.Update(msg)
		m = updated.(model)
		if progress, ok := msg.(specialistProgressMsg); ok && progress.tokens == 640 {
			running = true
			if rows := plainRender(t, strings.Join(m.sidebarAgentLines(40), "\n")); !strings.Contains(rows, "worker · 1,840 tokens") {
				t.Errorf("running specialist in the run details:\n%s", rows)
			}
		}
	}
	if !running {
		t.Error("no usage arrived while the specialist was running")
	}
	m.transcript = append(m.transcript, transcriptRow{kind: rowUser, text: "go"}) // not the home screen
	view := plainRender(t, m.transcriptView())
	for _, want := range []string{"completed · 1 tool calls · 1,840 tokens", "1 done · 1,840 tokens"} {
		if !strings.Contains(view, want) {
			t.Errorf("view lacks %q:\n%s", want, view)
		}
	}
}

func TestStoredSpecialistCardShowsTheTokensOfItsRun(t *testing.T) {
	store := sessions.NewStore(sessions.StoreOptions{RootDir: t.TempDir()})
	if _, err := store.Create(sessions.CreateInput{SessionID: "parent"}); err != nil {
		t.Fatal(err)
	}
	add := func(kind sessions.EventType, payload map[string]any) {
		t.Helper()
		if _, err := store.AppendEvent("parent", sessions.AppendEventInput{Type: kind, Payload: payload}); err != nil {
			t.Fatal(err)
		}
	}
	add(sessions.EventUsage, map[string]any{"totalTokens": 99}) // Zero's own
	// The same specialist runs twice, then one that reports no usage.
	for _, run := range []struct {
		child, id string
		tokens    int
	}{{"child", "run-1", 1840}, {"child", "run-2", 700}, {"silent", "run-3", 0}} {
		add(sessions.EventSpecialistStart, map[string]any{"childSessionId": run.child, "specialist": "worker", "description": run.id})
		if run.tokens > 0 {
			add(sessions.EventUsage, map[string]any{"childSessionId": run.child, "runId": run.id, "totalTokens": run.tokens})
		}
		add(sessions.EventSpecialistStop, map[string]any{"childSessionId": run.child, "specialist": "worker", "description": run.id, "runId": run.id, "status": "success"})
	}
	events, err := store.ReadEvents("parent")
	if err != nil {
		t.Fatal(err)
	}
	cards, got := 0, map[string]int{}
	for _, row := range transcriptRowsFromSessionEvents(events) {
		if row.specialistInfo != nil {
			cards++
			got[row.specialistInfo.description] = row.specialistInfo.tokenCount
		}
	}
	if cards != 3 || got["run-1"] != 1840 || got["run-2"] != 700 || got["run-3"] != 0 {
		t.Errorf("%d cards, tokens = %v", cards, got)
	}
}

func TestSpecialistSummaryOmitsZeroTokens(t *testing.T) {
	if got := renderSpecialistSummary([]specialistInfo{{status: specialistRunning}}, "*"); strings.Contains(got, "tokens") {
		t.Errorf("summary = %q", got)
	}
}
