package openai

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/Twigpine/zero/internal/zeroruntime"
)

const callDelta = `{"choices":[{"delta":{"tool_calls":[{"index":0,"id":"call-1","function":{"name":"look","arguments":"{}"}}]},"finish_reason":"tool_calls"}]}`

// thinkingServer answers every request with answer and refuses tool calls that come
// back without reasoning, like DeepSeek and Kimi, when strict is set.
type thinkingServer struct {
	strict bool
	answer []string
	last   []map[string]any // the messages of the last request
}

func (server *thinkingServer) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Messages []map[string]any `json:"messages"`
	}
	_ = json.NewDecoder(r.Body).Decode(&body)
	server.last = body.Messages
	for index, message := range body.Messages {
		if server.strict && message["tool_calls"] != nil && message["reasoning_content"] == nil {
			w.WriteHeader(http.StatusBadRequest)
			fmt.Fprintf(w, `{"error":{"message":"reasoning_content is missing in assistant tool call message at index %d"}}`, index)
			return
		}
	}
	for _, payload := range server.answer {
		writeSSE(w, payload)
	}
	writeSSE(w, "[DONE]")
}

// chatTurn sends the messages and returns them with the answer and a tool result.
func chatTurn(t *testing.T, url string, model string, messages []zeroruntime.Message) []zeroruntime.Message {
	t.Helper()
	provider, err := New(Options{BaseURL: url, Model: model})
	if err != nil {
		t.Fatal(err)
	}
	stream, err := provider.StreamCompletion(t.Context(), zeroruntime.CompletionRequest{Messages: messages})
	if err != nil {
		t.Fatal(err)
	}
	answer := zeroruntime.CollectStream(t.Context(), stream)
	if answer.Error != "" {
		t.Fatalf("request with %d messages: %s", len(messages), answer.Error)
	}
	return append(messages,
		zeroruntime.Message{Role: zeroruntime.MessageRoleAssistant, Content: answer.Text, ToolCalls: answer.ToolCalls, Reasoning: answer.ReasoningBlocks},
		zeroruntime.Message{Role: zeroruntime.MessageRoleTool, ToolCallID: "call-1", Content: "found"})
}

func TestReasoningGoesBackWithToolCalls(t *testing.T) {
	t.Parallel()
	handler := &thinkingServer{strict: true}
	server := httptest.NewServer(handler)
	defer server.Close()

	messages := zeroruntime.SeedMessages("system", "task")
	for _, thought := range []string{"First ", "Then "} {
		handler.answer = []string{
			fmt.Sprintf(`{"choices":[{"delta":{"reasoning_content":%q}}]}`, thought),
			`{"choices":[{"delta":{"reasoning_content":"I look."}}]}`,
			callDelta,
		}
		messages = chatTurn(t, server.URL, "thinker", messages)
	}
	chatTurn(t, server.URL, "thinker", messages)
	for index, want := range map[int]string{2: "First I look.", 4: "Then I look."} {
		if got := handler.last[index]["reasoning_content"]; got != want {
			t.Errorf("reasoning_content of message %d = %v, want %q", index, got, want)
		}
	}
}

func TestReasoningGoesBackOnlyToItsSource(t *testing.T) {
	t.Parallel()
	const thought = `{"choices":[{"delta":{"reasoning_content":"I look."}}]}`
	for name, test := range map[string]struct {
		answer []string
		path   string // of the server for the second request
		model  string
		want   any
	}{
		"same server and model": {answer: []string{thought, callDelta}, model: "thinker", want: "I look."},
		"other model":           {answer: []string{thought, callDelta}, model: "other"},
		"other server":          {answer: []string{thought, callDelta}, path: "/other", model: "thinker"},
		"other field":           {answer: []string{`{"choices":[{"delta":{"reasoning":"I look."}}]}`, callDelta}, model: "thinker"},
		"empty field":           {answer: []string{`{"choices":[{"delta":{"reasoning_content":""}}]}`, callDelta}, model: "thinker"},
		"no tool call":          {answer: []string{thought, `{"choices":[{"delta":{"content":"Done."}}]}`}, model: "thinker"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			handler := &thinkingServer{answer: test.answer}
			server := httptest.NewServer(handler)
			defer server.Close()

			messages := chatTurn(t, server.URL, "thinker", zeroruntime.SeedMessages("system", "task"))
			if answer := messages[2]; len(answer.ToolCalls) == 0 && answer.Reasoning != nil {
				t.Errorf("kept reasoning that never goes back: %+v", answer.Reasoning)
			}
			chatTurn(t, server.URL+test.path, test.model, messages)
			got, sent := handler.last[2]["reasoning_content"]
			if got != test.want || sent != (test.want != nil) {
				t.Errorf("sent back %#v, want %#v", handler.last[2], test.want)
			}
		})
	}
}

func TestReasoningOfAnotherProviderIsNotSent(t *testing.T) {
	t.Parallel()
	handler := &thinkingServer{}
	server := httptest.NewServer(handler)
	defer server.Close()

	chatTurn(t, server.URL, "thinker", append(zeroruntime.SeedMessages("system", "task"), zeroruntime.Message{
		Role:      zeroruntime.MessageRoleAssistant,
		ToolCalls: []zeroruntime.ToolCall{{ID: "call-1", Name: "look", Arguments: "{}"}},
		Reasoning: []zeroruntime.ReasoningBlock{
			{Provider: "other", Type: "thinking", Text: "private", Signature: "signature"},
			{Provider: responsesReplayProvider, Type: responsesReplayType, Data: "[]"},
		},
	}))
	if got, sent := handler.last[2]["reasoning_content"]; sent {
		t.Errorf("sent the reasoning of another provider: %v", got)
	}
}
