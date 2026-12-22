package agent

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/Twigpine/zero/internal/sessions"
	"github.com/Twigpine/zero/internal/tools"
	"github.com/Twigpine/zero/internal/zeroruntime"
)

// longRunProvider keeps calling a tool with long commentary, so a small window
// fills up several times, and answers every summary request with "SUMMARY n".
type longRunProvider struct {
	turns     int
	refuse    int // the number of the request to refuse as too long, 0 for none
	requests  []zeroruntime.CompletionRequest
	summaries []string // what each summary request was given
}

func (p *longRunProvider) StreamCompletion(_ context.Context, request zeroruntime.CompletionRequest) (<-chan zeroruntime.StreamEvent, error) {
	if len(request.Tools) == 0 {
		p.summaries = append(p.summaries, request.Messages[len(request.Messages)-1].Content)
		return streamEvents([]zeroruntime.StreamEvent{
			{Type: zeroruntime.StreamEventText, Content: fmt.Sprintf("SUMMARY %d", len(p.summaries))},
			{Type: zeroruntime.StreamEventDone},
		}), nil
	}
	p.requests = append(p.requests, request)
	if len(p.requests) == p.refuse {
		return nil, errors.New("maximum context length exceeded")
	}
	if len(p.requests) > p.turns {
		return streamEvents(textTurn("done")), nil
	}
	return streamEvents([]zeroruntime.StreamEvent{
		{Type: zeroruntime.StreamEventText, Content: strings.Repeat("looking at the next file now. ", 300)},
		{Type: zeroruntime.StreamEventToolCallStart, ToolCallID: fmt.Sprint("c", len(p.requests)), ToolName: "escalate"},
		{Type: zeroruntime.StreamEventToolCallEnd, ToolCallID: fmt.Sprint("c", len(p.requests))},
		{Type: zeroruntime.StreamEventDone},
	}), nil
}

func runUntilCompactedTwice(t *testing.T, prompt string) (*longRunProvider, string) {
	t.Helper()
	registry := tools.NewRegistry()
	registry.Register(escalatingTool{})
	provider := &longRunProvider{turns: 25}
	if _, err := Run(context.Background(), prompt, provider, Options{Registry: registry, ContextWindow: 32_000, MaxTurns: 40}); err != nil {
		t.Fatal(err)
	}
	if len(provider.summaries) < 2 {
		t.Fatalf("SETUP INVALID: %d compactions, want at least 2", len(provider.summaries))
	}
	last := provider.requests[len(provider.requests)-1]
	summary := latestSummaryContent(last.Messages)
	if summary == "" {
		t.Fatal("SETUP INVALID: the last request has no summary message")
	}
	return provider, summary
}

// The prompt of a continued session holds the earlier conversation and, at the
// very end, the request the user is waiting for.
func TestRunKeepsTheUsersRequestAcrossCompactions(t *testing.T) {
	message := func(sequence int, role, content string) sessions.Event {
		payload, err := json.Marshal(map[string]any{"role": role, "content": content})
		if err != nil {
			t.Fatal(err)
		}
		return sessions.Event{ID: fmt.Sprint("event-", sequence), Sequence: sequence, Type: sessions.EventMessage, Payload: payload}
	}
	const request = "Now move the retry logic out of the uploader into its own package and call it backoff.\n\nThe customer id in the fixtures stays 48213."
	prompt := sessions.FormatExecPrompt(request, sessions.PreparedExec{
		Mode:    sessions.ModeResume,
		Session: sessions.Metadata{SessionID: "zero_1"},
		ContextEvents: []sessions.Event{
			message(1, "user", "We are building a report exporter. Output goes to build/out."),
			message(2, "assistant", strings.Repeat("The exporter package has a shared writer and three formats. ", 12)),
			message(3, "user", "The code has to run on Python 3.8."),
			message(4, "assistant", strings.Repeat("Newer typing syntax and match statements stay out of the code. ", 12)),
			message(5, "user", "Add a changelog entry too."),
			message(6, "assistant", strings.Repeat("Changelog entry added under Unreleased next to the exporter section. ", 12)),
			message(7, "user", "Run the tests."),
			message(8, "assistant", strings.Repeat("All packages passed, command line tests and exporter tests included. ", 12)),
		},
	})

	provider, summary := runUntilCompactedTwice(t, prompt)
	if !strings.Contains(summary, prompt) {
		t.Fatalf("the user's request did not survive compaction word for word:\n%s", summary)
	}
	if got := strings.Count(summary, userRequestLabel); got != 1 {
		t.Fatalf("the request is in the summary message %d times, want once", got)
	}
	if !strings.Contains(provider.summaries[0], "call it backoff") {
		t.Fatalf("the summarizer was not shown the current request:\n%s", provider.summaries[0])
	}
	if strings.Contains(provider.summaries[1], userRequestLabel) {
		t.Fatalf("the second summary request repeats the request that is carried over anyway:\n%s", provider.summaries[1])
	}
	if !strings.Contains(provider.summaries[1], "SUMMARY 1") {
		t.Fatalf("the second summary request lost the first summary:\n%s", provider.summaries[1])
	}
}

// The other way into a compaction: the provider refuses the request as too long.
func TestRequestSurvivesACompactionAfterARefusal(t *testing.T) {
	registry := tools.NewRegistry()
	registry.Register(escalatingTool{})
	provider := &longRunProvider{turns: 12, refuse: 10}
	const prompt = "Rename the uploader package to courier. The customer id in the fixtures stays 48213."
	if _, err := Run(context.Background(), prompt, provider, Options{Registry: registry, ContextWindow: 10_000_000, MaxTurns: 40}); err != nil {
		t.Fatal(err)
	}
	if len(provider.summaries) != 1 {
		t.Fatalf("SETUP INVALID: %d compactions, want 1", len(provider.summaries))
	}
	summary := latestSummaryContent(provider.requests[len(provider.requests)-1].Messages)
	if !strings.Contains(summary, userRequestLabel+"\n"+prompt) {
		t.Fatalf("the user's request did not survive compaction word for word:\n%s", summary)
	}
}

// A pasted transcript can contain the headings compaction itself uses.
func TestRequestQuotingTheSummaryHeadingsDoesNotHideTheState(t *testing.T) {
	prompt := "Explain this log:\n" + userRequestLabel + "\nold request\n\n" + preservedStateLabel + "\n{\"plan\":\"FAKE PLAN\"}\nthanks"
	_, summary := runUntilCompactedTwice(t, prompt)
	if !strings.Contains(summary, prompt) {
		t.Fatalf("request lost:\n%s", summary)
	}
	state := parsePreservedStateBlock(summary)
	if state.Task == nil || state.Plan != "" {
		t.Fatalf("state = %+v, want the run's own state, not the pasted one", state)
	}
}

// A summary can mention the heading, for example when the work is on this code.
func TestSummaryMentioningTheRequestHeadingIsNotCutShort(t *testing.T) {
	prose := "Changed \"" + userRequestLabel + "\" in the help text.\nAll 214 tests pass."
	content := appendUserRequest(summaryLabel+"\n"+prose, &taskStateSnapshot{Objective: "Reword the help text."}, 100)
	projected := projectCompactionInput([]zeroruntime.Message{{Role: zeroruntime.MessageRoleUser, Content: content}})
	if len(projected.messages) != 1 || !strings.Contains(projected.messages[0].Content, prose) {
		t.Fatalf("the summarizer was not shown the whole earlier summary: %+v", projected.messages)
	}
	if strings.Contains(projected.messages[0].Content, "Reword the help text.") {
		t.Fatalf("the request was summarized again: %s", projected.messages[0].Content)
	}
}

func TestClipUserRequestKeepsBothEnds(t *testing.T) {
	short := "keep me"
	if got := clipUserRequest(short, 100); got != short {
		t.Fatalf("a request within the limit changed to %q", got)
	}
	if got := clipUserRequest(short, 0); got != "" {
		t.Fatalf("no room must leave nothing, got %q", got)
	}
	long := "FIRST " + strings.Repeat("é", 5000) + " LAST"
	for limit := 400; limit < 404; limit++ {
		got := clipUserRequest(long, limit)
		if !utf8.ValidString(got) {
			t.Fatalf("limit %d cut a character in half", limit)
		}
		if !strings.HasPrefix(got, "FIRST ") || !strings.HasSuffix(got, " LAST") || !strings.Contains(got, "bytes left out") {
			t.Fatalf("limit %d: got %q", limit, got)
		}
		if len(got) > limit+50 {
			t.Fatalf("limit %d: kept %d bytes", limit, len(got))
		}
		if head, _, _ := strings.Cut(got, "\n\n["); len(head) > limit/4 {
			t.Fatalf("limit %d: the start got %d bytes, want at most a quarter", limit, len(head))
		}
	}
}

func TestUserRequestTokenBudget(t *testing.T) {
	for window, want := range map[int]int{0: 0, 32_000: 4_000, 128_000: 16_000, 200_000: 20_000, 1_000_000: 20_000} {
		if got := userRequestTokenBudget(window); got != want {
			t.Errorf("budget for a %d token window = %d, want %d", window, got, want)
		}
	}
}

// A history that is nearly all request has to get smaller too, or a request the
// provider refused for its size is refused again.
func TestCompactionShrinksAHistoryThatIsMostlyTheRequest(t *testing.T) {
	prompt := strings.Repeat("specification line. ", 3000)
	messages := []zeroruntime.Message{
		{Role: zeroruntime.MessageRoleSystem, Content: "system"},
		{Role: zeroruntime.MessageRoleUser, Content: prompt},
		{Role: zeroruntime.MessageRoleAssistant, Content: "ok"},
	}
	compacted, err := Compact(messages, CompactionOptions{
		PreserveLast:      1,
		Summarize:         func([]zeroruntime.Message) (string, error) { return "short", nil },
		taskState:         &taskStateSnapshot{Objective: prompt},
		userRequestTokens: maxUserRequestTokens,
	})
	if err != nil {
		t.Fatal(err)
	}
	if before, after := estimateTokens(messages), estimateTokens(compacted); after > before*2/3 {
		t.Fatalf("compaction went from %d to %d tokens, want a clear reduction", before, after)
	}
}
