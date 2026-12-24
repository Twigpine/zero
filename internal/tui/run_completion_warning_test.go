package tui

import (
	"context"
	"fmt"
	"slices"
	"testing"
	"testing/synctest"
	"time"

	tea "charm.land/bubbletea/v2"

	"github.com/Twigpine/zero/internal/agent"
	"github.com/Twigpine/zero/internal/hooks"
	"github.com/Twigpine/zero/internal/tools"
	"github.com/Twigpine/zero/internal/zeroruntime"
)

// writeProbeTool stands in for any tool that changes files.
type writeProbeTool struct {
	ran func()
}

func (writeProbeTool) Name() string             { return "write_probe" }
func (writeProbeTool) Description() string      { return "write a file" }
func (writeProbeTool) Parameters() tools.Schema { return tools.Schema{Type: "object"} }
func (writeProbeTool) Safety() tools.Safety {
	return tools.Safety{SideEffect: tools.SideEffectNone, Permission: tools.PermissionAllow}
}
func (tool writeProbeTool) Run(context.Context, map[string]any) tools.Result {
	tool.ran()
	return tools.Result{Status: tools.StatusOK, Output: "written"}
}

func submitPrompt(t *testing.T, m model, prompt string) (model, tea.Cmd) {
	t.Helper()
	m.input.SetValue(prompt)
	updated, cmd := m.Update(testKey(tea.KeyEnter))
	if cmd == nil {
		t.Fatalf("submitting %q started no run", prompt)
	}
	return updated.(model), cmd
}

func countRows(m model, text string) int {
	count := 0
	for _, row := range m.transcript {
		if row.text == text {
			count++
		}
	}
	return count
}

func TestSubmitReturnsWhileTheStartingStateIsStillBeingRecorded(t *testing.T) {
	recording := make(chan struct{})
	release := make(chan struct{})
	m := newModel(context.Background(), Options{
		Cwd:          t.TempDir(),
		Provider:     &fakeProvider{},
		Registry:     tools.NewRegistry(),
		SessionStore: testSessionStore(t),
		PrepareRunCompletionWarning: func(context.Context) func() string {
			close(recording)
			<-release
			return func() string { return "" }
		},
	})

	returned := make(chan struct{})
	go func() {
		defer close(returned)
		m.input.SetValue("hello")
		m.Update(testKey(tea.KeyEnter))
	}()
	select {
	case <-returned:
	case <-recording:
		t.Error("Update waits for the starting state, so the screen is frozen until it is recorded")
	}
	close(release)
	<-returned
}

// readProbeTool stands in for any tool that only reads.
type readProbeTool struct{ writeProbeTool }

func (readProbeTool) Name() string { return "read_probe" }
func (readProbeTool) Capabilities() tools.ToolCapabilities {
	return tools.ToolCapabilities{Effect: tools.EffectReadOnly}
}

func TestRunChangesNothingBeforeItsStartingStateIsRecorded(t *testing.T) {
	afterTool := func(enabled bool) *hooks.Dispatcher {
		return hooks.NewDispatcher(hooks.DispatcherOptions{Config: hooks.Config{Enabled: true, Hooks: []hooks.Definition{
			{ID: "other", Event: hooks.EventAfterTool, Matcher: "another_tool", Command: "true", Enabled: enabled},
		}}})
	}
	for _, test := range []struct {
		name  string
		tool  string
		hooks *hooks.Dispatcher
		early []string
		want  []string
	}{
		{"a tool that writes", "write_probe", nil, []string{"request"}, []string{"request", "recorded", "tool", "request", "checked"}},
		{"a tool that reads", "read_probe", nil, []string{"request", "tool", "request"}, []string{"request", "tool", "request", "recorded", "checked"}},
		{"a hook", "read_probe", afterTool(true), nil, []string{"recorded", "request", "tool", "request", "checked"}},
		{"a disabled hook", "read_probe", afterTool(false), []string{"request", "tool", "request"}, []string{"request", "tool", "request", "recorded", "checked"}},
	} {
		t.Run(test.name, func(t *testing.T) {
			testStartingStateOrder(t, test.tool, test.hooks, test.early, test.want)
		})
	}
}

func testStartingStateOrder(t *testing.T, tool string, dispatcher *hooks.Dispatcher, early, want []string) {
	synctest.Test(t, func(t *testing.T) {
		var steps []string
		release := make(chan struct{})
		provider := &scriptedProvider{
			scripts: [][]zeroruntime.StreamEvent{
				{
					{Type: zeroruntime.StreamEventToolCallStart, ToolCallID: "call", ToolName: tool},
					{Type: zeroruntime.StreamEventToolCallDelta, ToolCallID: "call", ArgumentsFragment: `{}`},
					{Type: zeroruntime.StreamEventToolCallEnd, ToolCallID: "call"},
					{Type: zeroruntime.StreamEventDone},
				},
				{
					{Type: zeroruntime.StreamEventText, Content: "done"},
					{Type: zeroruntime.StreamEventDone},
				},
			},
			beforeCall: func(int) { steps = append(steps, "request") },
		}
		registry := tools.NewRegistry()
		probe := writeProbeTool{ran: func() { steps = append(steps, "tool") }}
		registry.Register(probe)
		registry.Register(readProbeTool{probe})
		m := newModel(context.Background(), Options{
			Cwd:          t.TempDir(),
			Provider:     provider,
			AgentOptions: agent.Options{Hooks: dispatcher},
			Registry:     registry,
			SessionStore: testSessionStore(t),
			PrepareRunCompletionWarning: func(context.Context) func() string {
				<-release
				steps = append(steps, "recorded")
				return func() string {
					steps = append(steps, "checked")
					return "left debug.txt behind"
				}
			},
		})

		m, cmd := submitPrompt(t, m, "write it")
		finished := make(chan tea.Msg, 1)
		go func() { finished <- execCmd(cmd) }()
		// Everything the run could still do by itself has happened after this.
		synctest.Wait()
		if !slices.Equal(steps, early) {
			t.Errorf("steps before the starting state is recorded = %v, want %v", steps, early)
		}
		close(release)
		response := <-finished
		if !slices.Equal(steps, want) {
			t.Errorf("steps = %v, want %v", steps, want)
		}

		updated, _ := m.Update(response)
		if got := countRows(updated.(model), "left debug.txt behind"); got != 1 {
			t.Errorf("the notice is shown %d times, want once", got)
		}
	})
}

func TestCancelledRunLeavesTheNextRunItsOwnStartingState(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		warnings := []string{"from the cancelled run", "from the second run"}
		started := 0
		cancelledRunChecked := false
		release := make(chan struct{})
		m := newModel(context.Background(), Options{
			Cwd: t.TempDir(),
			Provider: &fakeProvider{events: []zeroruntime.StreamEvent{
				{Type: zeroruntime.StreamEventText, Content: "done"},
				{Type: zeroruntime.StreamEventDone},
			}},
			Registry:     tools.NewRegistry(),
			SessionStore: testSessionStore(t),
			PrepareRunCompletionWarning: func(ctx context.Context) func() string {
				run := started
				started++
				if run == 0 {
					<-ctx.Done()
					<-release
				}
				return func() string {
					cancelledRunChecked = cancelledRunChecked || run == 0
					return warnings[run]
				}
			},
		})

		m, cmd := submitPrompt(t, m, "first")
		cancelled := make(chan tea.Msg, 1)
		go func() { cancelled <- execCmd(cmd) }()
		synctest.Wait()
		m.cancelRun()

		// The second run starts and ends while the first is still recording.
		m, cmd = submitPrompt(t, m, "second")
		updated, _ := m.Update(execCmd(cmd))
		m = updated.(model)
		close(release)
		updated, _ = m.Update(<-cancelled)
		m = updated.(model)

		if got := countRows(m, warnings[1]); got != 1 {
			t.Errorf("the second run's notice is shown %d times, want once", got)
		}
		if cancelledRunChecked || countRows(m, warnings[0]) != 0 {
			t.Error("the cancelled run still checked for files it left behind")
		}
	})
}

// The run has its answer and only looks for files it left behind when it is
// cancelled. The answer has to stay on the screen, once, whether it was streamed
// or not.
func TestCancelDuringTheFinalCheckKeepsTheAnswer(t *testing.T) {
	for _, streamed := range []bool{true, false} {
		t.Run(fmt.Sprintf("streamed %v", streamed), func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				sent := make(chan tea.Msg, 100)
				m := newModel(context.Background(), Options{
					Cwd: t.TempDir(),
					Provider: &fakeProvider{events: []zeroruntime.StreamEvent{
						{Type: zeroruntime.StreamEventText, Content: "the answer"},
						{Type: zeroruntime.StreamEventDone},
					}},
					Registry:           tools.NewRegistry(),
					SessionStore:       testSessionStore(t),
					RuntimeMessageSink: func(msg tea.Msg) { sent <- msg },
					PrepareRunCompletionWarning: func(ctx context.Context) func() string {
						return func() string {
							<-ctx.Done()
							return "left debug.txt behind"
						}
					},
				})

				m, cmd := submitPrompt(t, m, "hello")
				finished := make(chan tea.Msg, 1)
				go func() { finished <- execCmd(cmd) }()
				synctest.Wait()
				for len(sent) > 0 {
					msg := <-sent
					if _, isText := msg.(agentTextMsg); isText && !streamed {
						continue
					}
					updated, _ := m.Update(msg)
					m = updated.(model)
				}
				m.cancelRun()
				updated, _ := m.Update(<-finished)
				m = updated.(model)

				var shown []string
				for _, row := range m.transcript {
					if row.kind == rowAssistant || row.kind == rowSystem {
						shown = append(shown, fmt.Sprintf("%s (final %v)", row.text, row.final))
					}
				}
				if want := []string{"the answer (final true)", "Run cancelled. (final false)"}; !slices.Equal(shown, want) {
					t.Errorf("the transcript shows %q, want %q", shown, want)
				}
			})
		})
	}
}

// The clock on the screen runs until the check is done. The time that stays there
// must not be shorter.
func TestSettledDurationIncludesTheFinalCheck(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		const check = 3 * time.Second
		m := newModel(context.Background(), Options{
			Cwd: t.TempDir(),
			Provider: &fakeProvider{events: []zeroruntime.StreamEvent{
				{Type: zeroruntime.StreamEventText, Content: "done"},
				{Type: zeroruntime.StreamEventDone},
			}},
			Registry:     tools.NewRegistry(),
			SessionStore: testSessionStore(t),
			PrepareRunCompletionWarning: func(context.Context) func() string {
				return func() string {
					time.Sleep(check)
					return ""
				}
			},
		})
		m, cmd := submitPrompt(t, m, "hello")
		response := execCmd(cmd)
		if got := response.(agentResponseMsg).turnElapsed; got != check {
			t.Errorf("the turn took %v, want %v", got, check)
		}
		updated, _ := m.Update(response)
		m = updated.(model)
		for _, row := range m.transcript {
			if row.final && row.turnElapsed != check {
				t.Errorf("the answer says it took %v, want %v", row.turnElapsed, check)
			}
		}
	})
}
