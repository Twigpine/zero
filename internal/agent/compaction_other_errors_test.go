package agent

import (
	"context"
	"strings"
	"testing"

	"github.com/Twigpine/zero/internal/tools"
	"github.com/Twigpine/zero/internal/zeroruntime"
)

// refusingProvider answers the first request with a tool call and refuses every
// request after that with the same error.
type refusingProvider struct {
	message  string
	requests int
	summary  int
}

func (provider *refusingProvider) StreamCompletion(_ context.Context, request zeroruntime.CompletionRequest) (<-chan zeroruntime.StreamEvent, error) {
	if len(request.Tools) == 0 {
		provider.summary++
	} else if provider.requests++; provider.requests == 1 {
		return streamEvents(toolTurnWithText(strings.Repeat("b", 6000), "1", "read_file", `{"path":"x"}`)), nil
	}
	return streamEvents([]zeroruntime.StreamEvent{{Type: zeroruntime.StreamEventError, Error: provider.message}}), nil
}

// A shorter conversation does not help with any of these, so a run must not pay
// for a summary and give up its history.
func TestRunDoesNotCompactOnOtherErrors(t *testing.T) {
	for _, message := range []string{
		"rate limit error: Too many tokens, please wait before trying again.",
		"provider error: Too many tokens per day, please wait before trying again.",
		"provider error: Upstream error 429: too many tokens",
		"auth error: your API key is missing or invalid (provider said: the 1M context window is not part of your plan)",
		"provider request error: The image size exceeds the maximum of 5242880 bytes",
		"provider request error: The number of tools exceeds the maximum of 128",
		"provider request error: max_tokens 100000 exceeds the maximum number of output tokens (64000)",
	} {
		t.Run(message, func(t *testing.T) {
			provider := &refusingProvider{message: message}
			registry := tools.NewRegistry()
			registry.Register(tools.NewScopedReadFileTool(t.TempDir(), nil))
			request := strings.Repeat("z", 6000)
			result, err := Run(context.Background(), request, provider, Options{
				Registry:               registry,
				PermissionMode:         PermissionModeFullAuto,
				ContextWindow:          10_000_000,
				CompactionPreserveLast: 2,
			})
			if err == nil || err.Error() != message {
				t.Errorf("the run reported %v", err)
			}
			if provider.requests != 2 || provider.summary != 0 {
				t.Errorf("%d requests and %d requests for a summary, want 2 and none", provider.requests, provider.summary)
			}
			if len(result.Messages) < 2 || !strings.Contains(result.Messages[1].Content, request) {
				t.Error("the run lost its history")
			}
		})
	}
}

// A summary that is refused because of a rate limit must not be tried again in
// smaller and smaller pieces.
func TestThrottledSummaryIsNotSplit(t *testing.T) {
	provider := &refusingProvider{message: "rate limit error: Too many tokens, please wait before trying again."}
	messages := make([]zeroruntime.Message, 16)
	for i := range messages {
		messages[i] = zeroruntime.Message{Role: zeroruntime.MessageRoleUser, Content: "text"}
	}
	if _, err := summarizeWithFallback(context.Background(), provider, messages, nil); err == nil || err.Error() != provider.message {
		t.Errorf("the summary reported %v", err)
	}
	if provider.summary != 1 {
		t.Errorf("%d requests for a throttled summary, want 1", provider.summary)
	}
}
