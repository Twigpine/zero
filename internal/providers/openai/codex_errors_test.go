package openai

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/coder/websocket"

	"github.com/Twigpine/zero/internal/zeroruntime"
)

var codexHello = zeroruntime.CompletionRequest{
	Messages: []zeroruntime.Message{{Role: zeroruntime.MessageRoleUser, Content: "Hello"}},
}

// streamCodexPayloads returns the runtime events for one HTTP stream with the
// given payloads. The provider's key is "sk-test-secret".
func streamCodexPayloads(t *testing.T, payloads ...string) []zeroruntime.StreamEvent {
	t.Helper()
	var rec codexRequest
	server := newCodexResponsesServer(t, &rec, payloads...)
	defer server.Close()
	return readCodexStream(t, server)
}

func readCodexStream(t *testing.T, server *httptest.Server) []zeroruntime.StreamEvent {
	t.Helper()
	provider := newCodexSessionTestProvider(t, server)
	provider.inner.apiKey = "sk-test-secret"
	stream, err := provider.StreamCompletion(t.Context(), codexHello)
	if err != nil {
		t.Fatalf("StreamCompletion: %v", err)
	}
	return readAll(stream)
}

// An error inside the stream has to end it as an error. When it is missed, the
// stream looks like an empty reply that was cut off, and the run asks again.
func TestCodexStreamReportsProviderErrors(t *testing.T) {
	for _, tc := range []struct {
		name, payload, want string
		status              int
	}{
		{
			"documented error event",
			`{"type":"error","code":"rate_limit_exceeded","message":"Too many requests","param":null,"sequence_number":1}`,
			"rate limit error: rate_limit_exceeded Too many requests", http.StatusTooManyRequests,
		},
		{
			"error event without a code",
			`{"type":"error","code":null,"message":"Something went wrong","param":null,"sequence_number":1}`,
			"provider error: Something went wrong", 0,
		},
		{
			"nested error with a status",
			`{"type":"error","status":400,"error":{"type":"invalid_request_error","code":"unsupported_value","message":"Unsupported value"}}`,
			"provider request error: unsupported_value Unsupported value", http.StatusBadRequest,
		},
		{
			"nested error without code and message",
			`{"type":"error","status":429,"error":{"type":"usage_limit_reached"}}`,
			"rate limit error: usage_limit_reached", http.StatusTooManyRequests,
		},
		{
			"error event without any detail",
			`{"type":"error"}`,
			"provider error: no error detail", 0,
		},
		{
			"undocumented event name",
			`{"type":"response.error","code":"rate_limit_exceeded","message":"Too many requests"}`,
			"rate limit error: rate_limit_exceeded Too many requests", http.StatusTooManyRequests,
		},
		{
			// The run compacts its history when it finds this code in the text.
			"failed response for a full context",
			`{"type":"response.failed","response":{"id":"resp-1","status":"failed","error":{"code":"context_length_exceeded","message":"Your input is too large"}}}`,
			"provider error: context_length_exceeded Your input is too large", 0,
		},
		{
			"failed response with only a code",
			`{"type":"response.failed","response":{"id":"resp-1","status":"failed","error":{"code":"server_error","message":""}}}`,
			"provider error: server_error", 0,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			events := streamCodexPayloads(t, `{"type":"response.created","response":{"id":"resp-1","status":"in_progress"}}`, tc.payload)
			if len(events) != 1 || events[0].Type != zeroruntime.StreamEventError {
				t.Fatalf("events = %+v, want one error", events)
			}
			if events[0].Error != tc.want || events[0].StatusCode != tc.status {
				t.Fatalf("error = %q with status %d, want %q with status %d", events[0].Error, events[0].StatusCode, tc.want, tc.status)
			}
			if _, cause, _ := strings.Cut(tc.want, "error: "); events[0].Cause != cause {
				t.Fatalf("cause = %q, want %q", events[0].Cause, cause)
			}
		})
	}
}

func TestCodexStreamErrorsAreRedacted(t *testing.T) {
	for _, payload := range []string{
		`{"type":"error","code":"invalid_api_key","message":"Incorrect API key provided: sk-test-secret"}`,
		`{"type":"error","status":401,"error":{"code":"invalid_api_key","message":"Incorrect API key provided: sk-test-secret"}}`,
		`{"type":"response.failed","response":{"id":"resp-1","error":{"code":"server_error","message":"Failed for sk-test-secret"}}}`,
	} {
		events := streamCodexPayloads(t, payload)
		if len(events) != 1 || !strings.Contains(events[0].Error, "[REDACTED]") || !strings.Contains(events[0].Cause, "[REDACTED]") {
			t.Fatalf("events = %+v, want one error with the key masked in both texts", events)
		}
		if strings.Contains(events[0].Error+events[0].Cause, "sk-test-secret") {
			t.Fatalf("error leaked the key: %+v", events[0])
		}
	}
}

// Other events may use the names of the error fields for something else.
func TestCodexStreamIgnoresUnknownEventsWithErrorFields(t *testing.T) {
	events := streamCodexPayloads(t,
		`{"type":"response.some_tool.failed","error":"tool failed","status":"failed"}`,
		`{"type":"response.output_text.delta","delta":"answer"}`,
		`{"type":"response.completed","response":{"id":"resp-1","status":"completed"}}`,
	)
	if len(events) != 2 || joinedText(events) != "answer" || events[1].Type != zeroruntime.StreamEventDone || events[1].FinishReason != "" {
		t.Fatalf("events = %+v, want the answer and a normal end", events)
	}
}

const incompleteUsage = `"usage":{"input_tokens":1200,"output_tokens":34,"input_tokens_details":{"cached_tokens":1000},"output_tokens_details":{"reasoning_tokens":20}}`

func TestCodexIncompleteResponseKeepsUsageAndReason(t *testing.T) {
	usage := zeroruntime.Usage{InputTokens: 1200, OutputTokens: 34, PromptTokens: 1200, CompletionTokens: 34, CachedInputTokens: 1000, ReasoningTokens: 20}
	for _, tc := range []struct {
		name, response, reason string
		usage                  zeroruntime.Usage
	}{
		{"content filter", `,"response":{"id":"resp-1","status":"incomplete","incomplete_details":{"reason":"content_filter"},` + incompleteUsage + `}`, zeroruntime.FinishReasonContentFilter, usage},
		{"output limit", `,"response":{"id":"resp-1","status":"incomplete","incomplete_details":{"reason":"max_output_tokens"},` + incompleteUsage + `}`, zeroruntime.FinishReasonLength, usage},
		{"no reason", `,"response":{"id":"resp-1","status":"incomplete","incomplete_details":null,"usage":null}`, zeroruntime.FinishReasonLength, zeroruntime.Usage{}},
		{"no response", ``, zeroruntime.FinishReasonLength, zeroruntime.Usage{}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			payloads := []string{
				`{"type":"response.output_text.delta","delta":"Partial"}`,
				`{"type":"response.incomplete"` + tc.response + `}`,
			}
			server := newCodexWebSocketServer(t, payloads...)
			defer server.Close()
			session := openCodexSession(t, newCodexSessionTestProvider(t, server.Server))
			defer session.Close()
			for path, events := range map[string][]zeroruntime.StreamEvent{
				"http":      streamCodexPayloads(t, payloads...),
				"websocket": collectCodexSessionEvents(t, session, codexHello),
			} {
				collected := zeroruntime.CollectStream(t.Context(), replay(events))
				if collected.Text != "Partial" || collected.Error != "" || collected.FinishReason != tc.reason || collected.Usage != tc.usage {
					t.Fatalf("%s: collected = %+v, want finish reason %q and usage %+v", path, collected, tc.reason, tc.usage)
				}
			}
			if requests := server.httpRequests.Load(); requests != 0 {
				t.Fatalf("the session sent %d HTTP requests, want the WebSocket to answer", requests)
			}
		})
	}
}

func TestCodexHTTPErrorCarriesStatusCodeAndCause(t *testing.T) {
	for _, tc := range []struct {
		name, body, prefix, cause string
		status                    int
	}{
		{"nested message", `{"error":{"message":"Unsupported value for sk-test-secret","code":"unsupported_value"}}`, "provider request error: ", "Unsupported value for [REDACTED]", http.StatusBadRequest},
		{"plain message", `{"message":"Broken for sk-test-secret"}`, "provider error: ", "Broken for [REDACTED]", http.StatusInternalServerError},
		{"upstream unreachable", `dial tcp upstream.example:443: i/o timeout for sk-test-secret`, "upstream unreachable: ", "dial tcp upstream.example:443: i/o timeout for [REDACTED]", http.StatusBadGateway},
	} {
		t.Run(tc.name, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, _ *http.Request) {
				http.Error(writer, tc.body, tc.status)
			}))
			defer server.Close()
			events := readCodexStream(t, server)
			if len(events) != 1 || !strings.HasPrefix(events[0].Error, tc.prefix) || strings.Contains(events[0].Error, "sk-test-secret") {
				t.Fatalf("events = %+v, want one redacted error starting with %q", events, tc.prefix)
			}
			if events[0].StatusCode != tc.status || events[0].Cause != tc.cause {
				t.Fatalf("status = %d, cause = %q, want %d and %q", events[0].StatusCode, events[0].Cause, tc.status, tc.cause)
			}
		})
	}
}

func TestCodexRequestHonorsPromptCacheKeySwitch(t *testing.T) {
	provider, err := NewCodexProvider(CodexOptions{Options: Options{BaseURL: "https://chatgpt.example/backend-api/codex", Model: "gpt-test"}})
	if err != nil {
		t.Fatalf("NewCodexProvider: %v", err)
	}
	request := codexHello
	request.PromptCacheKey = "sess_123"
	for value, want := range map[string]string{"": "sess_123", "0": "sess_123", "false": "sess_123", "1": "", "true": ""} {
		t.Setenv("ZERO_DISABLE_PROMPT_CACHE_KEY", value)
		body, err := provider.buildResponsesRequest(request)
		if err != nil {
			t.Fatalf("buildResponsesRequest: %v", err)
		}
		if body.PromptCacheKey != want {
			t.Fatalf("ZERO_DISABLE_PROMPT_CACHE_KEY=%q: prompt cache key = %q, want %q", value, body.PromptCacheKey, want)
		}
	}
}

type codexWebSocketServer struct {
	*httptest.Server
	httpRequests atomic.Int32
}

// newCodexWebSocketServer answers the first WebSocket request with the given
// payloads and every plain HTTP request with the text "http".
func newCodexWebSocketServer(t *testing.T, payloads ...string) *codexWebSocketServer {
	t.Helper()
	server := &codexWebSocketServer{}
	server.Server = httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		if strings.EqualFold(request.Header.Get("Upgrade"), "websocket") {
			connection, err := websocket.Accept(writer, request, nil)
			if err != nil {
				return
			}
			defer connection.CloseNow()
			if _, _, err := connection.Read(request.Context()); err != nil {
				return
			}
			writeWebSocketEvents(request.Context(), connection, payloads...)
			_, _, _ = connection.Read(request.Context())
			return
		}
		server.httpRequests.Add(1)
		writer.Header().Set("Content-Type", "text/event-stream")
		_, _ = fmt.Fprint(writer, "data: {\"type\":\"response.output_text.delta\",\"delta\":\"http\"}\n\n")
		_, _ = fmt.Fprint(writer, "data: {\"type\":\"response.completed\",\"response\":{\"id\":\"resp-http\",\"status\":\"completed\"}}\n\n")
	}))
	return server
}

// The server keeps the socket open after a refused request. The answer it sends
// after each refusal here is only there to show whether the refusal was missed.
func TestCodexTurnSessionHandlesRefusedRequests(t *testing.T) {
	const text = `{"type":"response.output_text.delta","delta":"websocket"}`
	const reasoning = `{"type":"response.output_item.done","output_index":0,"item":{"type":"reasoning","id":"rs-1","summary":[],"encrypted_content":"x"}}`
	refusal := func(status int, code string) string {
		return fmt.Sprintf(`{"type":"error","status":%d,"error":{"type":"invalid_request_error","code":%q,"message":"refused"}}`, status, code)
	}
	for _, tc := range []struct {
		name     string
		payloads []string
		text     string
		status   int
		requests int32
	}{
		{"lost response chain", []string{refusal(400, previousResponseNotFoundCode)}, "http", 0, 1},
		{"connection too old", []string{refusal(400, webSocketConnectionLimitCode)}, "http", 0, 1},
		{"expired login", []string{refusal(401, "token_expired")}, "http", 0, 1},
		{"rate limit", []string{refusal(429, "rate_limit_exceeded")}, "http", 0, 1},
		{"rate limit without a status", []string{`{"type":"error","code":"rate_limit_exceeded","message":"refused"}`}, "http", 0, 1},
		{"bad request", []string{refusal(400, "unsupported_value")}, "", 400, 0},
		// The request may have been processed, so it must not be sent twice.
		{"server error", []string{refusal(500, "server_error")}, "", 500, 0},
		{"rate limit after output", []string{text, refusal(429, "rate_limit_exceeded")}, "websocket", 429, 0},
		{"rate limit after a finished step", []string{reasoning, refusal(429, "rate_limit_exceeded")}, "", 429, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			server := newCodexWebSocketServer(t, append(tc.payloads, text, `{"type":"response.completed","response":{"id":"resp-1","status":"completed"}}`)...)
			defer server.Close()
			session := openCodexSession(t, newCodexSessionTestProvider(t, server.Server))
			defer session.Close()
			stream, err := session.Stream(t.Context(), codexHello)
			if err != nil {
				t.Fatalf("Stream: %v", err)
			}
			collected := zeroruntime.CollectStream(context.Background(), stream)
			if collected.Text != tc.text || collected.ErrorStatusCode != tc.status || (collected.Error != "") != (tc.status != 0) {
				t.Fatalf("text = %q, error = %q with status %d, want text %q and status %d", collected.Text, collected.Error, collected.ErrorStatusCode, tc.text, tc.status)
			}
			if requests := server.httpRequests.Load(); requests != tc.requests {
				t.Fatalf("HTTP requests = %d, want %d", requests, tc.requests)
			}
		})
	}
}

// The run compacts its history and asks again in the same session when the
// context is full, so what the server still sends for the refused request must
// not become the answer to the next one.
func TestCodexTurnSessionDropsEventsAfterAnError(t *testing.T) {
	server := newCodexWebSocketServer(t,
		`{"type":"error","status":400,"error":{"type":"invalid_request_error","code":"context_length_exceeded","message":"Your input is too large"}}`,
		`{"type":"response.failed","response":{"id":"resp-1","status":"failed","error":{"code":"context_length_exceeded","message":"Your input is too large"}}}`,
	)
	defer server.Close()
	session := openCodexSession(t, newCodexSessionTestProvider(t, server.Server))
	defer session.Close()
	stream, err := session.Stream(t.Context(), codexHello)
	if err != nil {
		t.Fatalf("Stream: %v", err)
	}
	if events := readAll(stream); len(events) != 1 || events[0].StatusCode != http.StatusBadRequest {
		t.Fatalf("first request: events = %+v, want one error with status 400", events)
	}
	stream, err = session.Stream(t.Context(), codexHello)
	if err != nil {
		t.Fatalf("second Stream: %v", err)
	}
	if collected := zeroruntime.CollectStream(t.Context(), stream); collected.Error != "" || collected.Text != "http" {
		t.Fatalf("second request: text = %q, error = %q, want its own answer", collected.Text, collected.Error)
	}
}
