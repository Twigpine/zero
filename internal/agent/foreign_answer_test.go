package agent

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/Twigpine/zero/internal/providers/openai"
	"github.com/Twigpine/zero/internal/providers/providerio"
	"github.com/Twigpine/zero/internal/tools"
)

// runAgainst answers the first request with a tool call, the ones after it with bodies
// and every later one with the last body. It returns what the run ends with and the
// number of requests after the first.
func runAgainst(t *testing.T, bodies ...string) (Result, int, error) {
	t.Helper()
	defer providerio.ShrinkBackoffForTest()()
	defer func(base time.Duration) { streamReconnectBase = base }(streamReconnectBase)
	streamReconnectBase = time.Millisecond

	text, err := json.Marshal(strings.Repeat("b", 6000))
	if err != nil {
		t.Fatal(err)
	}
	requests := 0
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		if requests++; requests > 1 {
			fmt.Fprint(w, bodies[min(requests-2, len(bodies)-1)])
			return
		}
		fmt.Fprintf(w, `data: {"choices":[{"delta":{"content":%s,"tool_calls":[{"index":0,"id":"c1","function":{"name":"read_file","arguments":"{\"path\":\"x\"}"}}]}}]}`+"\n\n", text)
	}))
	defer server.Close()
	provider, err := openai.New(openai.Options{APIKey: "test", BaseURL: server.URL, Model: "test-model", HTTPClient: server.Client()})
	if err != nil {
		t.Fatal(err)
	}
	registry := tools.NewRegistry()
	registry.Register(tools.NewScopedReadFileTool(t.TempDir(), nil))
	result, err := Run(context.Background(), strings.Repeat("z", 6000), provider, Options{
		Registry:               registry,
		PermissionMode:         PermissionModeFullAuto,
		ContextWindow:          10_000_000,
		CompactionPreserveLast: 2,
	})
	return result, requests - 1, err
}

// A server can send a web page or foreign JSON with status 200. The run has to say so
// after one request. The words in these texts are the ones that start another request,
// a shorter history or the advice to take another model when Zero writes them itself.
func TestRunNamesAnAnswerThatIsNotAStream(t *testing.T) {
	const start = "provider stream error: the server did not answer with an event stream"
	page := func(words string) string {
		return "<!doctype html>\n<html>\n<style>\n:root { color: red }\n</style>\n<title>" + words + "</title>\n</html>\n"
	}
	for _, tc := range []struct{ name, body, want string }{
		{"page", page("Gateway"), ". Check the base URL. It sent: <!doctype html> <html>"},
		{"page about a lost connection", page("unexpected EOF, connection reset, server closed"), "unexpected EOF, connection reset, server closed"},
		{"page about a timeout", page("idle timeout after 30s, no output for 30s"), "idle timeout after 30s"},
		{"page about the context", page("maximum context length"), "maximum context length"},
		{"page with an image", page("400 image"), "400 image"},
		{"other JSON", `{"error":null,"detail":"timeout, unexpected EOF"}`, `. It sent: {"error":null,"detail":"timeout, unexpected EOF"}`},
		{"answer without a stream", `{"object":"chat.completion","choices":[{"message":{"content":"hello"}}]}`, `"content":"hello"`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			result, requests, err := runAgainst(t, tc.body)
			if err == nil {
				t.Fatalf("no error after %d requests, answer = %q", requests, result.FinalAnswer)
			}
			if !strings.HasPrefix(err.Error(), start) || !strings.Contains(err.Error(), tc.want) {
				t.Errorf("error = %q, want %q and %q", err, start, tc.want)
			}
			if requests != 1 {
				t.Errorf("%d requests, want 1", requests)
			}
		})
	}
}

// An error as plain JSON is handled like the same error inside a stream. A busy server
// is waited for, and every other error ends the run.
func TestRunTakesAPlainJSONErrorLikeOneInAStream(t *testing.T) {
	const (
		busy   = `{"error":{"message":"Rate limit reached","type":"rate_limit_error","code":"rate_limit_exceeded"}}`
		answer = `data: {"choices":[{"delta":{"content":"hello"}}]}` + "\n\n"
	)
	for _, tc := range []struct {
		name, body, want string
		requests         int
	}{
		{"balance", `{"error":{"message":"Insufficient balance","type":"billing"}}`, "provider error: Insufficient balance", 1},
		{"over several lines", "{\n  \"error\": {\n    \"message\": \"Insufficient balance\"\n  }\n}\n", "provider error: Insufficient balance", 1},
		{"text after a comment", ": waiting\n\n" + `{"error":"timeout, unexpected EOF"}`, "provider error: timeout, unexpected EOF", 1},
		{"without a message", `{"error":{"code":5},"detail":"No balance"}`, `provider error: {"error":{"code":5},"detail":"No balance"}`, 1},
		{"busy for too long", busy, "rate limit error: Rate limit reached", 6},
	} {
		t.Run(tc.name, func(t *testing.T) {
			result, requests, err := runAgainst(t, tc.body)
			if err == nil || err.Error() != tc.want || requests != tc.requests {
				t.Errorf("answer = %q, error = %v after %d requests, want %q after %d", result.FinalAnswer, err, requests, tc.want, tc.requests)
			}
		})
	}
	// More replies than the run has empty turns.
	result, requests, err := runAgainst(t, busy, busy, busy, busy, answer)
	if err != nil || requests != 5 || result.FinalAnswer != "hello" {
		t.Errorf("a busy server: answer = %q after %d requests, err = %v", result.FinalAnswer, requests, err)
	}
}

// These bodies are event streams or empty, so they stay what they were.
func TestRunStillTakesAStreamWithoutTextAsAnEmptyAnswer(t *testing.T) {
	for name, body := range map[string]string{
		"nothing":     "",
		"blank lines": "\r\n \n\n",
		"comments":    ": waiting\n\n: waiting\n\n",
		"fields":      "event: ping\nid: 1\nretry: 10\n\n",
		"end":         "data: [DONE]\n\n",
	} {
		t.Run(name, func(t *testing.T) {
			result, requests, err := runAgainst(t, body)
			if err != nil || requests != maxEmptyTurns || !strings.Contains(result.FinalAnswer, "no output") {
				t.Errorf("answer = %q after %d requests, err = %v", result.FinalAnswer, requests, err)
			}
		})
	}
	result, requests, err := runAgainst(t, "connected\n\n"+`data: {"choices":[{"delta":{"content":"hello"}}]}`+"\n\n")
	if err != nil || requests != 1 || result.FinalAnswer != "hello" {
		t.Errorf("a line of text before the stream: answer = %q after %d requests, err = %v", result.FinalAnswer, requests, err)
	}
}
