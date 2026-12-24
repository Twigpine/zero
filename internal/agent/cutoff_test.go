package agent

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Twigpine/zero/internal/tools"
	"github.com/Twigpine/zero/internal/zeroruntime"
)

// cutOffAnswer is an answer that hit the output limit after these calls.
func cutOffAnswer(calls ...ToolCall) []zeroruntime.StreamEvent {
	var events []zeroruntime.StreamEvent
	for index, call := range calls {
		id := fmt.Sprintf("call-%d", index)
		events = append(events,
			zeroruntime.StreamEvent{Type: zeroruntime.StreamEventToolCallStart, ToolCallID: id, ToolName: call.Name, ToolCallFreeform: call.Freeform},
			zeroruntime.StreamEvent{Type: zeroruntime.StreamEventToolCallDelta, ToolCallID: id, ArgumentsFragment: call.Arguments},
			zeroruntime.StreamEvent{Type: zeroruntime.StreamEventToolCallEnd, ToolCallID: id})
	}
	return append(events, zeroruntime.StreamEvent{Type: zeroruntime.StreamEventDone, FinishReason: zeroruntime.FinishReasonLength})
}

// runCutOff plays the answers against the real file tools. After the last one
// the model says that it is done.
func runCutOff(t *testing.T, workspace string, maxTurns int, answers ...[]zeroruntime.StreamEvent) (Result, *mockProvider) {
	t.Helper()
	registry := tools.NewRegistry()
	for _, tool := range append(tools.CoreReadOnlyToolsScoped(workspace, nil), tools.CoreWriteToolsScoped(workspace, nil)...) {
		registry.Register(tool)
	}
	provider := &mockProvider{turns: append(answers, []zeroruntime.StreamEvent{
		{Type: zeroruntime.StreamEventText, Content: "All done."},
		{Type: zeroruntime.StreamEventDone},
	})}
	result, err := Run(context.Background(), "write it", provider, Options{
		Registry:       registry,
		Cwd:            workspace,
		PermissionMode: PermissionModeFullAuto,
		MaxTurns:       maxTurns,
	})
	if err != nil {
		t.Fatal(err)
	}
	return result, provider
}

func writeCall(path string, rest string) ToolCall {
	return ToolCall{Name: "write_file", Arguments: `{"path":"` + path + `","content":"line 1\nli` + rest}
}

func TestCutOffToolCallIsNotRun(t *testing.T) {
	list := ToolCall{Name: "list_directory", Arguments: "{}"}
	for name, tc := range map[string]struct {
		before []ToolCall
		cut    ToolCall
	}{
		"arguments stop in the middle": {cut: writeCall("big.txt", "")},
		"arguments were closed":        {cut: writeCall("big.txt", `"}`)},
		"no arguments yet":             {cut: ToolCall{Name: "list_directory"}},
		"patch stops between files": {cut: ToolCall{Name: "apply_patch", Freeform: true,
			Arguments: "--- a/old.txt\n+++ b/old.txt\n@@ -1 +1 @@\n-old\n+new\n"}},
		"after a complete write": {before: []ToolCall{writeCall("small.txt", `"}`)}, cut: writeCall("big.txt", `"}`)},
		"after parallel reads":   {before: []ToolCall{list, list}, cut: list},
	} {
		t.Run(name, func(t *testing.T) {
			workspace := t.TempDir()
			if err := os.WriteFile(filepath.Join(workspace, "old.txt"), []byte("old\n"), 0o600); err != nil {
				t.Fatal(err)
			}
			_, provider := runCutOff(t, workspace, 10, cutOffAnswer(append(tc.before, tc.cut)...))

			if _, err := os.Stat(filepath.Join(workspace, "big.txt")); err == nil {
				t.Error("half of big.txt was written")
			}
			if old, _ := os.ReadFile(filepath.Join(workspace, "old.txt")); string(old) != "old\n" {
				t.Errorf("half of the patch was applied: old.txt = %q", old)
			}
			messages := provider.requests[1].Messages
			results := messages[len(messages)-len(tc.before)-1:]
			for _, result := range results[:len(tc.before)] {
				if result.Role != zeroruntime.MessageRoleTool || result.IsError {
					t.Errorf("a complete call was not run: %+v", result)
				}
			}
			last := results[len(tc.before)]
			if last.Role != zeroruntime.MessageRoleTool || !last.IsError || !strings.Contains(last.Content, "cut off by the output limit") {
				t.Errorf("the model reads (error=%v) %q", last.IsError, last.Content)
			}
		})
	}
}

// Some providers send only whole calls, so the cut one is missing. Others can
// lose its name.
func TestCutOffAnswerWithoutUsableCallNamesTheLimit(t *testing.T) {
	withText := append([]zeroruntime.StreamEvent{{Type: zeroruntime.StreamEventText, Content: "Writing it now."}},
		cutOffAnswer(ToolCall{Arguments: `{"path":"big.txt"`})...)
	for name, answer := range map[string][]zeroruntime.StreamEvent{
		"no call":          cutOffAnswer(),
		"no name":          cutOffAnswer(ToolCall{Arguments: `{"path":"big.txt"`}),
		"text and no name": withText,
	} {
		t.Run(name, func(t *testing.T) {
			_, provider := runCutOff(t, t.TempDir(), 10, answer)
			messages := provider.requests[1].Messages
			if last := messages[len(messages)-1].Content; !strings.Contains(last, "cut off by the output limit") {
				t.Errorf("the model reads %q", last)
			}

			answers := make([][]zeroruntime.StreamEvent, 20)
			for index := range answers {
				answers[index] = answer
			}
			if _, provider = runCutOff(t, t.TempDir(), 20, answers...); len(provider.requests) != maxEmptyTurns {
				t.Errorf("the model was asked %d times, want %d", len(provider.requests), maxEmptyTurns)
			}
		})
	}

	if result, _ := runCutOff(t, t.TempDir(), 10, withText); result.FinalAnswer != "All done." {
		t.Errorf("text before a lost call ended the run with %q", result.FinalAnswer)
	}
}

// A full context window cuts an answer off in the same way.
func TestAnswerCutOffByAFullWindowIsNotRun(t *testing.T) {
	workspace := t.TempDir()
	full := func(calls ...ToolCall) []zeroruntime.StreamEvent {
		events := cutOffAnswer(calls...)
		events[len(events)-1].FinishReason = zeroruntime.FinishReasonContextWindow
		return events
	}
	_, provider := runCutOff(t, workspace, 10, full(writeCall("big.txt", `"}`)), full())
	if _, err := os.Stat(filepath.Join(workspace, "big.txt")); err == nil {
		t.Error("half of big.txt was written")
	}
	for _, request := range provider.requests[1:] {
		if last := request.Messages[len(request.Messages)-1].Content; !strings.Contains(last, "cut off because the context window was full") {
			t.Errorf("the model reads %q", last)
		}
	}
}

// The model must not read that it should send the lost call again next to the
// advice to send less.
func TestCutOffAnswerWithALostCallGivesOneAdvice(t *testing.T) {
	_, provider := runCutOff(t, t.TempDir(), 10, cutOffAnswer(writeCall("small.txt", `"}`), ToolCall{Arguments: `{"path":"big.txt"`}))
	messages := provider.requests[1].Messages
	if last := messages[len(messages)-1]; last.Role != zeroruntime.MessageRoleTool || !strings.Contains(last.Content, "cut off by the output limit") {
		t.Fatalf("after the cut-off call the model reads %q", last.Content)
	}
}

func TestRepeatedCutOffCallsStopTheRun(t *testing.T) {
	var answers [][]zeroruntime.StreamEvent
	for index := range 20 {
		answers = append(answers, cutOffAnswer(writeCall(fmt.Sprintf("big%d.txt", index), `"}`)))
	}
	result, provider := runCutOff(t, t.TempDir(), 20, answers...)
	if len(provider.requests) != toolFailureStopAt || !strings.Contains(result.FinalAnswer, "Agent stopped") {
		t.Fatalf("the model was asked %d times, want %d; final answer %q", len(provider.requests), toolFailureStopAt, result.FinalAnswer)
	}
	for _, message := range result.Messages {
		if strings.Contains(message.Content, toolFailureHintMarker) {
			t.Errorf("a call that was only too long gets the schema hint: %q", message.Content)
		}
	}
}

// A low limit can end every answer in a cut-off call. The complete calls before
// it are progress, so such a run goes on.
func TestCutOffCallsAfterCompleteOnesDoNotStopTheRun(t *testing.T) {
	workspace := t.TempDir()
	var answers [][]zeroruntime.StreamEvent
	for index := range toolFailureAnyErrorStopAt + 1 {
		answers = append(answers, cutOffAnswer(writeCall(fmt.Sprintf("%d.txt", index), `"}`), writeCall(fmt.Sprintf("%d.txt", index+1), "")))
	}
	result, _ := runCutOff(t, workspace, 30, answers...)
	files, err := filepath.Glob(filepath.Join(workspace, "*.txt"))
	if err != nil {
		t.Fatal(err)
	}
	if result.FinalAnswer != "All done." || len(files) != len(answers) {
		t.Fatalf("%d of %d files written, final answer %q", len(files), len(answers), result.FinalAnswer)
	}
}

// The model reads that its new plan was not set, so the run must not decide by it
// whether the work is done.
func TestCutOffPlanDoesNotDecideAboutCompletion(t *testing.T) {
	plan := func(status string) ToolCall {
		return ToolCall{Name: planToolName, Arguments: `{"plan":[{"content":"write it","status":"` + status + `"}]}`}
	}
	for name, tc := range map[string]struct {
		before, cut ToolCall
		askedAgain  bool
	}{
		"open plan was cut off":     {before: plan("completed"), cut: plan("pending")},
		"finished plan was cut off": {before: plan("pending"), cut: plan("completed"), askedAgain: true},
	} {
		t.Run(name, func(t *testing.T) {
			registry := tools.NewRegistry()
			registry.Register(tools.NewUpdatePlanTool())
			answers := [][]zeroruntime.StreamEvent{cutOffAnswer(tc.before, tc.cut)}
			for range 10 {
				answers = append(answers, []zeroruntime.StreamEvent{
					{Type: zeroruntime.StreamEventText, Content: "All done."},
					{Type: zeroruntime.StreamEventDone},
				})
			}
			provider := &mockProvider{turns: answers}
			_, err := Run(context.Background(), "write it", provider, Options{
				Registry:                registry,
				PermissionMode:          PermissionModeFullAuto,
				MaxTurns:                11,
				RequireCompletionSignal: true,
			})
			if err != nil {
				t.Fatal(err)
			}
			if askedAgain := len(provider.requests) > 2; askedAgain != tc.askedAgain {
				t.Errorf("asked again after \"All done.\": %v, want %v", askedAgain, tc.askedAgain)
			}
		})
	}
}
