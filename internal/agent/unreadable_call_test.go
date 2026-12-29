package agent

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/Twigpine/zero/internal/providers/gemini"
	"github.com/Twigpine/zero/internal/zeroruntime"
)

// runGemini answers the n-th request with the n-th candidate and every later one
// with the last. It also returns the requests.
func runGemini(t *testing.T, candidates ...string) (Result, []string) {
	t.Helper()
	var requests []string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		candidate := candidates[min(len(requests), len(candidates)-1)]
		requests = append(requests, string(body))
		w.Header().Set("Content-Type", "text/event-stream")
		fmt.Fprintf(w, "data: {\"candidates\":[%s]}\n\n", candidate)
	}))
	defer server.Close()
	provider, err := gemini.New(gemini.Options{APIKey: "test", BaseURL: server.URL, Model: "test-model"})
	if err != nil {
		t.Fatal(err)
	}
	result, err := Run(context.Background(), "go", provider, Options{Registry: outageRegistry(), MaxTurns: 9})
	if err != nil {
		t.Fatal(err)
	}
	return result, requests
}

const (
	geminiAnnounces = `{"content":{"parts":[{"text":"I will read the file first."}]},"finishReason":"%s"}`
	geminiEmpty     = `{"finishReason":"%s"}`
	geminiNameless  = `{"content":{"parts":[{"functionCall":{}}]},"finishReason":"%s"}`
	geminiCalls     = `{"content":{"parts":[{"functionCall":{"name":"escalate"}}]},"finishReason":"%s"}`
	geminiAnswers   = `{"content":{"parts":[{"text":"All done."}]},"finishReason":"STOP"}`
)

func TestRunAsksAgainWhenGeminiCouldNotReadACall(t *testing.T) {
	for _, tc := range []struct{ name, candidate, reason string }{
		{"text before the call", geminiAnnounces, "MALFORMED_FUNCTION_CALL"},
		{"text before an unexpected call", geminiAnnounces, "UNEXPECTED_TOOL_CALL"},
		{"nothing before the call", geminiEmpty, "MALFORMED_FUNCTION_CALL"},
		{"after a call that was run", geminiCalls, "MALFORMED_FUNCTION_CALL"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			result, requests := runGemini(t, fmt.Sprintf(tc.candidate, tc.reason), geminiAnswers)
			if len(requests) != 2 || result.FinalAnswer != "All done." || result.FinishReason != "" {
				t.Fatalf("the run ended after %d requests with %q (%s)", len(requests), result.FinalAnswer, result.FinishReason)
			}
			if !strings.Contains(requests[1], droppedToolCallNotice) {
				t.Error("the model does not read that its call was lost")
			}
		})
	}
}

// The model can fail in the same way every time.
func TestRunStopsWhenEveryCallIsLost(t *testing.T) {
	for _, tc := range []struct{ name, candidate, reason string }{
		{"text before the call", geminiAnnounces, "MALFORMED_FUNCTION_CALL"},
		{"nothing before the call", geminiEmpty, "MALFORMED_FUNCTION_CALL"},
		{"no name in a filtered answer", geminiNameless, "SAFETY"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			result, requests := runGemini(t, fmt.Sprintf(tc.candidate, tc.reason))
			if len(requests) != maxEmptyTurns || !IsNoProgressStop(result.FinalAnswer) {
				t.Errorf("the run ended after %d requests with %q, want a stop after %d", len(requests), result.FinalAnswer, maxEmptyTurns)
			}
		})
	}
}

func TestOtherGeminiFinishReasonsEndTheRun(t *testing.T) {
	for reason, want := range map[string]string{
		"STOP":       "",
		"OTHER":      "OTHER",
		"SAFETY":     zeroruntime.FinishReasonContentFilter,
		"MAX_TOKENS": zeroruntime.FinishReasonLength,
	} {
		t.Run(reason, func(t *testing.T) {
			result, requests := runGemini(t, fmt.Sprintf(geminiAnnounces, reason), geminiAnswers)
			if len(requests) != 1 || result.FinalAnswer != "I will read the file first." || result.FinishReason != want {
				t.Errorf("the run ended after %d requests with %q (%s)", len(requests), result.FinalAnswer, result.FinishReason)
			}
		})
	}
}
