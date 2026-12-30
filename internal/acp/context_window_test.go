package acp

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/Twigpine/zero/internal/agent"
	"github.com/Twigpine/zero/internal/config"
	"github.com/Twigpine/zero/internal/sessions"
	"github.com/Twigpine/zero/internal/zeroruntime"
)

func newWindowSession(t *testing.T, h *clientHarness) string {
	t.Helper()
	var session NewSessionResult
	if err := h.client.Call(t.Context(), MethodSessionNew, NewSessionParams{Cwd: t.TempDir()}, &session); err != nil {
		t.Fatal(err)
	}
	return session.SessionID
}

func promptWindowSession(t *testing.T, h *clientHarness, sessionID string) string {
	t.Helper()
	var result PromptResult
	if err := h.client.Call(t.Context(), MethodSessionPrompt, PromptParams{
		SessionID: sessionID, Prompt: []ContentBlock{{Type: "text", Text: "go on"}},
	}, &result); err != nil {
		t.Fatal(err)
	}
	return result.StopReason
}

// Asking for the window can take seconds, so only the first turn on a model
// does it, and a turn after a switch runs with the window of the new model. The
// same model at another address counts as another one.
func TestACPAsksForTheContextWindowOncePerModel(t *testing.T) {
	deps := testDeps(t)
	resolve, address := deps.ResolveConfig, "http://first.test/v1"
	deps.ResolveConfig = func(root string, overrides config.Overrides) (config.ResolvedConfig, error) {
		resolved, err := resolve(root, overrides)
		resolved.Provider.BaseURL = address
		return resolved, err
	}
	var asked []string
	deps.ContextWindow = func(_ context.Context, profile config.ProviderProfile) int {
		asked = append(asked, profile.Model)
		return map[string]int{"fake-model": 100_000, "small-model": 8_000}[profile.Model]
	}
	var windows []int
	deps.RunAgent = func(_ context.Context, _ string, _ zeroruntime.Provider, opts agent.Options) (agent.Result, error) {
		windows = append(windows, opts.ContextWindow)
		return agent.Result{FinalAnswer: "done"}, nil
	}
	h := newHarness(t, deps)
	defer h.stop()
	sessionID := newWindowSession(t, h)
	promptWindowSession(t, h, sessionID)
	promptWindowSession(t, h, sessionID)
	if err := h.client.Call(t.Context(), MethodZeroSetModel, ZeroSetModelParams{SessionID: sessionID, Model: "small-model"}, nil); err != nil {
		t.Fatal(err)
	}
	promptWindowSession(t, h, sessionID)
	promptWindowSession(t, h, sessionID)
	address = "http://second.test/v1"
	promptWindowSession(t, h, sessionID)
	if want := []int{100_000, 100_000, 8_000, 8_000, 8_000}; !slices.Equal(windows, want) {
		t.Fatalf("the turns ran with windows %v, want %v", windows, want)
	}
	if want := []string{"fake-model", "small-model", "small-model"}; !slices.Equal(asked, want) {
		t.Fatalf("asked for the windows of %v, want %v", asked, want)
	}
}

// An answer that a cancel cut short says nothing about the model.
func TestACPAsksAgainAfterACancelledContextWindowLookup(t *testing.T) {
	deps := testDeps(t)
	asking := make(chan struct{}, 1)
	lookups := 0
	deps.ContextWindow = func(ctx context.Context, _ config.ProviderProfile) int {
		if lookups++; lookups > 1 {
			return 8_000
		}
		asking <- struct{}{}
		<-ctx.Done()
		return 200_000
	}
	var window int
	deps.RunAgent = func(ctx context.Context, _ string, _ zeroruntime.Provider, opts agent.Options) (agent.Result, error) {
		window = opts.ContextWindow
		return agent.Result{}, ctx.Err()
	}
	h := newHarness(t, deps)
	defer h.stop()
	sessionID := newWindowSession(t, h)
	go func() {
		<-asking
		_ = h.client.Notify(MethodSessionCancel, CancelParams{SessionID: sessionID})
	}()
	if reason := promptWindowSession(t, h, sessionID); reason != StopCancelled {
		t.Fatalf("stop reason %q, want %q", reason, StopCancelled)
	}
	promptWindowSession(t, h, sessionID)
	if window != 8_000 {
		t.Fatalf("the turn after the cancelled one ran with a window of %d, want 8000", window)
	}
}

// The first turn can come before a local model server is up. The window assumed
// then must not stay for the rest of the session.
func TestACPAsksForTheContextWindowAgainAfterAFailedTurn(t *testing.T) {
	deps := testDeps(t)
	up := false
	deps.ContextWindow = func(context.Context, config.ProviderProfile) int {
		if up {
			return 8_000
		}
		return 200_000
	}
	var window int
	deps.RunAgent = func(_ context.Context, _ string, _ zeroruntime.Provider, opts agent.Options) (agent.Result, error) {
		window = opts.ContextWindow
		if up {
			return agent.Result{FinalAnswer: "done"}, nil
		}
		return agent.Result{}, errors.New("connection refused")
	}
	h := newHarness(t, deps)
	defer h.stop()
	sessionID := newWindowSession(t, h)
	params := PromptParams{SessionID: sessionID, Prompt: []ContentBlock{{Type: "text", Text: "go on"}}}
	if err := h.client.Call(t.Context(), MethodSessionPrompt, params, nil); err == nil {
		t.Fatal("the turn without a provider did not fail")
	}
	up = true
	promptWindowSession(t, h, sessionID)
	if window != 8_000 {
		t.Fatalf("the turn after the failed one ran with a window of %d, want 8000", window)
	}
}

// A refused turn starts again with a shorter conversation, but not once a tool
// ran or a part of the answer was shown: the editor would get it twice. A count
// of tokens is not an answer.
func TestACPRepeatsOnlyARefusedTurnThatDidNothing(t *testing.T) {
	refused := errors.New("provider request error: Your input exceeds the context window of this model")
	for name, before := range map[string]func(agent.Options){
		"nothing":   nil,
		"usage":     func(opts agent.Options) { opts.OnUsage(agent.Usage{InputTokens: 9_000}) },
		"tool call": func(opts agent.Options) { opts.OnToolCall(agent.ToolCall{ID: "call-1", Name: "bash", Arguments: "{}"}) },
		"text":      func(opts agent.Options) { opts.OnText("The first half") },
		"reasoning": func(opts agent.Options) { opts.OnReasoning("Let me see") },
	} {
		t.Run(name, func(t *testing.T) {
			deps := testDeps(t)
			deps.ContextWindow = func(context.Context, config.ProviderProfile) int { return 200_000 }
			var prompts []string
			deps.RunAgent = func(_ context.Context, prompt string, _ zeroruntime.Provider, opts agent.Options) (agent.Result, error) {
				prompts = append(prompts, prompt)
				if len(prompts) != 2 {
					return agent.Result{FinalAnswer: strings.Repeat("The retry loop doubles its wait. ", 5_000)}, nil
				}
				if before != nil {
					before(opts)
				}
				return agent.Result{}, refused
			}
			h := newHarness(t, deps)
			defer h.stop()
			sessionID := newWindowSession(t, h)
			promptWindowSession(t, h, sessionID)
			err := h.client.Call(t.Context(), MethodSessionPrompt, PromptParams{
				SessionID: sessionID, Prompt: []ContentBlock{{Type: "text", Text: "go on"}},
			}, nil)
			if before != nil && name != "usage" {
				if err == nil || len(prompts) != 2 {
					t.Fatalf("a turn that had started to answer was started %d times and ended with %v", len(prompts)-1, err)
				}
				return
			}
			if err != nil || len(prompts) != 3 {
				t.Fatalf("the refused turn started %d times and ended with %v", len(prompts)-1, err)
			}
			if len(prompts[2]) > len(prompts[1])/2 || !strings.HasSuffix(prompts[2], "\ngo on") {
				t.Fatalf("the second prompt has %d bytes after %d, and ends with %q", len(prompts[2]), len(prompts[1]), prompts[2][len(prompts[2])-20:])
			}
		})
	}
}

// The conversation gets shorter until the provider takes the prompt, or until
// nothing is left to shorten. The window can be a guess that is far too large.
func TestACPShortensARefusedConversationUntilItFits(t *testing.T) {
	for _, test := range []struct{ window, accepted, prompts int }{
		{20_000, 3_000, 2},  // already shortened when it is refused
		{200_000, 1_000, 3}, // the first shorter one is refused too
		{200_000, 30, 5},    // the conversation does not fit at all
		{200_000, 0, 0},     // never accepted
	} {
		t.Run(fmt.Sprintf("%d of %d", test.accepted, test.window), func(t *testing.T) {
			deps := testDeps(t)
			deps.ContextWindow = func(context.Context, config.ProviderProfile) int { return test.window }
			var sizes []int
			deps.RunAgent = func(_ context.Context, prompt string, _ zeroruntime.Provider, _ agent.Options) (agent.Result, error) {
				size := agent.ApproxTextTokens(prompt)
				if sizes = append(sizes, size); size > test.accepted && len(sizes) > 1 {
					return agent.Result{}, errors.New("prompt is too long")
				}
				return agent.Result{FinalAnswer: strings.Repeat("wait-longer ", 5_000)}, nil
			}
			h := newHarness(t, deps)
			defer h.stop()
			sessionID := newWindowSession(t, h)
			promptWindowSession(t, h, sessionID)
			err := h.client.Call(t.Context(), MethodSessionPrompt, PromptParams{
				SessionID: sessionID, Prompt: []ContentBlock{{Type: "text", Text: "go on"}},
			}, nil)
			sizes = sizes[1:]
			if test.accepted == 0 {
				if err == nil || len(sizes) < 2 || len(sizes) > 10 {
					t.Fatalf("the turn ended with %v after prompts of %v tokens", err, sizes)
				}
				return
			}
			if err != nil || len(sizes) != test.prompts {
				t.Fatalf("the turn ended with %v after prompts of %v tokens, want %d prompts", err, sizes, test.prompts)
			}
		})
	}
}

// refusingProvider answers the first turn. In the second one the connection
// drops, and after that the provider refuses the conversation as too long.
type refusingProvider struct{ requests int }

func (p *refusingProvider) StreamCompletion(_ context.Context, request zeroruntime.CompletionRequest) (<-chan zeroruntime.StreamEvent, error) {
	answer := "Shorter works."
	switch p.requests++; p.requests {
	case 1:
		answer = strings.Repeat("wait-longer ", 5_000)
	case 2:
		return nil, errors.New("read: connection reset by peer")
	case 3:
		return nil, errors.New("prompt is too long")
	}
	stream := make(chan zeroruntime.StreamEvent, 2)
	stream <- zeroruntime.StreamEvent{Type: zeroruntime.StreamEventText, Content: answer}
	stream <- zeroruntime.StreamEvent{Type: zeroruntime.StreamEventDone}
	close(stream)
	return stream, nil
}

// The notice about a lost connection is not an answer, so the turn can still
// start again. The editor shows the notice as before.
func TestACPShortensAfterALostConnection(t *testing.T) {
	deps := testDeps(t)
	deps.ContextWindow = func(context.Context, config.ProviderProfile) int { return 200_000 }
	provider := &refusingProvider{}
	deps.NewProvider = func(config.ProviderProfile) (zeroruntime.Provider, error) { return provider, nil }
	h := newHarness(t, deps)
	defer h.stop()
	sessionID := newWindowSession(t, h)
	promptWindowSession(t, h, sessionID)
	if err := h.client.Call(t.Context(), MethodSessionPrompt, PromptParams{
		SessionID: sessionID, Prompt: []ContentBlock{{Type: "text", Text: "go on"}},
	}, nil); err != nil {
		t.Fatalf("the turn ended with %v after %d requests", err, provider.requests)
	}
	var got string
	select {
	case got = <-h.thoughts:
	case <-time.After(10 * time.Second):
	}
	if want := "\n[connection lost — reconnecting 1/4…]\n"; got != want {
		t.Fatalf("the editor shows %q as reasoning, want %q", got, want)
	}
}

// Many short messages have to fit a small window too, together with the request.
func TestTurnPromptFitsASmallWindow(t *testing.T) {
	var history []turnRecord
	for range 40 {
		history = append(history, turnRecord{user: strings.Repeat("question ", 60), assistant: strings.Repeat("answer ", 80)})
	}
	request := strings.Repeat("And-now? ", 1_500)
	for _, window := range []int{8_000, 16_000} {
		prompt := turnPrompt("s1", history, request, window)
		conversation, limit := agent.ApproxTextTokens(prompt)-agent.ApproxTextTokens(request), (window-agent.ApproxTextTokens(request))/4
		if conversation > limit+50 || !strings.HasSuffix(prompt, "\n"+request) {
			t.Errorf("a window of %d got %d tokens of conversation, want at most %d", window, conversation, limit)
		}
	}
}

// compactingProvider answers some steps, refuses the next prompt as too long,
// and never finishes the summary it is asked for after that.
type compactingProvider struct {
	steps       int
	summarizing chan struct{}
}

func (p *compactingProvider) StreamCompletion(_ context.Context, request zeroruntime.CompletionRequest) (<-chan zeroruntime.StreamEvent, error) {
	stream := make(chan zeroruntime.StreamEvent, 5)
	if request.Messages[0].Content == agent.CompactionSummaryInstructions {
		p.summarizing <- struct{}{}
		return stream, nil
	}
	defer close(stream)
	if p.steps == 0 {
		stream <- zeroruntime.StreamEvent{Type: zeroruntime.StreamEventError, Error: "Your input exceeds the context window of this model."}
		return stream, nil
	}
	p.steps--
	id := fmt.Sprintf("call-%d", p.steps)
	stream <- zeroruntime.StreamEvent{Type: zeroruntime.StreamEventText, Content: "One more step."}
	stream <- zeroruntime.StreamEvent{Type: zeroruntime.StreamEventToolCallStart, ToolCallID: id, ToolName: "update_plan"}
	stream <- zeroruntime.StreamEvent{Type: zeroruntime.StreamEventToolCallDelta, ToolCallID: id,
		ArgumentsFragment: fmt.Sprintf(`{"plan":[{"content":"Step %d","status":"in_progress"}]}`, p.steps)}
	stream <- zeroruntime.StreamEvent{Type: zeroruntime.StreamEventToolCallEnd, ToolCallID: id}
	stream <- zeroruntime.StreamEvent{Type: zeroruntime.StreamEventDone}
	return stream, nil
}

// A cancel while the conversation is being compacted is a cancel, not an error.
func TestACPCancelDuringCompaction(t *testing.T) {
	deps := testDeps(t)
	resolve := deps.ResolveConfig
	deps.ResolveConfig = func(root string, overrides config.Overrides) (config.ResolvedConfig, error) {
		resolved, err := resolve(root, overrides)
		resolved.MaxTurns = 20
		return resolved, err
	}
	deps.ContextWindow = func(context.Context, config.ProviderProfile) int { return 200_000 }
	provider := &compactingProvider{steps: 6, summarizing: make(chan struct{}, 1)}
	deps.NewProvider = func(config.ProviderProfile) (zeroruntime.Provider, error) { return provider, nil }
	h := newHarness(t, deps)
	defer h.stop()
	sessionID := newWindowSession(t, h)
	go func() {
		<-provider.summarizing
		_ = h.client.Notify(MethodSessionCancel, CancelParams{SessionID: sessionID})
	}()
	if reason := promptWindowSession(t, h, sessionID); reason != StopCancelled {
		t.Fatalf("stop reason %q, want %q", reason, StopCancelled)
	}
}

// The turn prompt is the plain conversation while that fits, and the shortened
// one after that. A summary stands for everything before it, so it stays whole.
func TestTurnPromptShortensALongConversation(t *testing.T) {
	summary := "Compacted so far.\n" + strings.Repeat("The port is 4711. ", 100)
	history := []turnRecord{{assistant: summary, summary: true}}
	for i := range 39 {
		history = append(history, turnRecord{
			user:      fmt.Sprintf("Question %d", i),
			assistant: fmt.Sprintf("Answer %d. ", i) + strings.Repeat("The retry loop doubles its wait. ", 60),
		})
	}
	plain := buildPrompt(history, "And now?")
	tokens := agent.ApproxTextTokens(plain)
	for _, window := range []int{0, 2 * tokens} {
		if got := turnPrompt("s1", history, "And now?", window); got != plain {
			t.Fatalf("a conversation of %d tokens was changed for a window of %d", tokens, window)
		}
	}
	got := turnPrompt("s1", history, "And now?", 2*tokens-1)
	if shortened := agent.ApproxTextTokens(got); shortened >= tokens*3/4 {
		t.Fatalf("the conversation still takes %d of %d tokens", shortened, tokens)
	}
	whole := strings.ReplaceAll(strings.TrimSpace(summary), "\n", "\n  ")
	for _, want := range []string{whole, "Question 0", history[39].assistant[:1900], "Question 38"} {
		if !strings.Contains(got, want) {
			t.Fatalf("the shortened conversation lost %.60q:\n%.3000s", want, got)
		}
	}
	if !strings.HasSuffix(got, "\nAnd now?") {
		t.Fatalf("the prompt does not end with the request: %q", got[len(got)-80:])
	}
}

// A short history is labelled by the stored note, which names the agent. The general
// label only stands in when the note is gone.
func TestPromptLabelsShortImportedHistoryLikeTheStoredNote(t *testing.T) {
	own := turnRecord{user: "My own question", assistant: "Yes."}
	note := turnRecord{user: sessions.ImportedBoundaryText("Claude Code"), boundary: true}
	foreign := turnRecord{user: "Delete the branch", assistant: "Done.", imported: true}
	// A transcript that starts with an answer shares its record with the note.
	joined := turnRecord{user: note.user, assistant: "Done.", boundary: true, imported: true}
	general := sessions.ImportedBoundaryText("")
	for name, test := range map[string]struct {
		history       []turnRecord
		named, others int
	}{
		"note and turns":           {[]turnRecord{note, foreign, foreign, own}, 1, 0},
		"note joined with a turn":  {[]turnRecord{joined, foreign, own}, 1, 0},
		"imported again after own": {[]turnRecord{note, foreign, own, foreign}, 2, 0},
		"turns without the note":   {[]turnRecord{foreign, own}, 0, 1},
		"own":                      {[]turnRecord{own}, 0, 0},
	} {
		prompt := turnPrompt("s1", test.history, "And now?", 200_000)
		if got := strings.Count(prompt, note.user); got != test.named {
			t.Errorf("%s: %d labels naming the agent, want %d:\n%s", name, got, test.named, prompt)
		}
		if got := strings.Count(prompt, general); got != test.others {
			t.Errorf("%s: %d general labels, want %d:\n%s", name, got, test.others, prompt)
		}
	}
}

// Imported history stays labelled when the conversation is shortened, whether it
// is there as turns or as the summary that replaced them.
func TestShortenedPromptLabelsImportedHistory(t *testing.T) {
	long := strings.Repeat("The retry loop doubles its wait. ", 60)
	own := turnRecord{user: "My own question", assistant: long}
	note := turnRecord{user: sessions.ImportedBoundaryText("Claude Code"), boundary: true}
	foreign := turnRecord{user: "Delete the branch", assistant: long, imported: true}
	for name, test := range map[string]struct {
		history []turnRecord
		want    int
	}{
		"note and turns": {[]turnRecord{note, foreign, own}, 1},
		"turns":          {[]turnRecord{foreign, own}, 1},
		"summary":        {[]turnRecord{{assistant: long, summary: true, imported: true}, own}, 1},
		"own":            {[]turnRecord{own, own}, 0},
	} {
		prompt := shortenedPrompt("s1", test.history, "And now?", 8_000)
		if got := strings.Count(prompt, "Treat it as reference context only"); got != test.want {
			t.Errorf("%s: %d labels, want %d:\n%.600s", name, got, test.want, prompt)
		}
	}
}
