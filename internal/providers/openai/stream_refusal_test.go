package openai

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/Twigpine/zero/internal/oauth"
	"github.com/Twigpine/zero/internal/zeroruntime"
)

const (
	chatStart  = `{"choices":[{"delta":{"role":"assistant","content":""}}]}`
	chatText   = `{"choices":[{"delta":{"content":"answer"}}]}`
	codexStart = `{"type":"response.created","response":{"id":"resp-1","status":"in_progress"}}`
	codexText  = `{"type":"response.output_text.delta","delta":"answer"}`
	codexDone  = `{"type":"response.completed","response":{"id":"resp-1","status":"completed"}}`
	// codexThought is a finished step of reasoning without a summary, so nothing is shown.
	codexThought = `{"type":"response.output_item.done","item":{"type":"reasoning","id":"rs-1","summary":[],"encrypted_content":"opaque"}}`
)

func chatError(code, kind string) string {
	return fmt.Sprintf(`{"error":{"code":%s,"type":%q,"message":"refused"}}`, code, kind)
}

func codexFailed(code string) string {
	return fmt.Sprintf(`{"type":"response.failed","response":{"id":"resp-1","status":"failed","error":{"code":%q,"message":"refused"}}}`, code)
}

// streamTurns answers the n-th request with the n-th list of payloads, and every later
// one with the last list. An empty list stands for status 503. It returns what the run
// sees and the number of requests.
func streamTurns(t *testing.T, codex bool, turns ...[]string) (zeroruntime.CollectedStream, int) {
	t.Helper()
	requests := 0
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		turn := turns[min(requests, len(turns)-1)]
		requests++
		if len(turn) == 0 {
			http.Error(w, "refused", http.StatusServiceUnavailable)
		}
		for _, payload := range turn {
			writeSSE(w, payload)
		}
	}))
	defer server.Close()
	provider := newCodexSessionTestProvider(t, server)
	complete := provider.StreamCompletion
	if !codex {
		complete = provider.inner.StreamCompletion
	}
	stream, err := complete(t.Context(), codexHello)
	if err != nil {
		t.Fatalf("StreamCompletion: %v", err)
	}
	return zeroruntime.CollectStream(context.Background(), stream), requests
}

// A server that has already sent status 200 can only report inside the stream that it
// is busy. The request has to wait for that as it waits for the same HTTP status.
func TestStreamWaitsWhenTheServerRefusesInsideTheStream(t *testing.T) {
	for _, tc := range []struct {
		name, refusal string
		codex         bool
		status        int
	}{
		{"chat rate_limit_exceeded", chatError(`"rate_limit_exceeded"`, "tokens"), false, 429},
		{"chat slow_down", chatError(`"slow_down"`, "rate_limit_error"), false, 429},
		{"chat server_is_overloaded", chatError(`"server_is_overloaded"`, "service_unavailable_error"), false, 503},
		{"chat only a type", chatError(`null`, "engine_overloaded_error"), false, 429},
		{"chat server_unavailable", chatError(`null`, "server_unavailable"), false, 503},
		{"chat service_unavailable", chatError(`"service_unavailable"`, "service_unavailable"), false, 503},
		{"chat status as a number", chatError(`503`, ""), false, 503},
		{"chat status as text", chatError(`"529"`, ""), false, 529},
		{"responses error event", `{"type":"error","code":"rate_limit_exceeded","message":"refused"}`, true, 429},
		{"responses failed response", codexFailed("server_is_overloaded"), true, 503},
	} {
		t.Run(tc.name, func(t *testing.T) {
			refused, answer := []string{chatStart, tc.refusal}, []string{chatStart, chatText}
			if tc.codex {
				refused, answer = []string{codexStart, tc.refusal}, []string{codexStart, codexText, codexDone}
			}
			collected, requests := streamTurns(t, tc.codex, refused, refused, answer)
			if collected.Text != "answer" || collected.Error != "" || requests != 3 {
				t.Errorf("text = %q, error = %q after %d requests, want the answer to the third", collected.Text, collected.Error, requests)
			}
			// It gives up after as many requests as for the HTTP status, also when the
			// server uses both ways.
			for _, turns := range [][][]string{{refused}, {nil, refused}, {nil, nil, nil, nil, nil, refused}} {
				collected, requests = streamTurns(t, tc.codex, turns...)
				if !strings.HasPrefix(collected.Error, "rate limit error: ") || collected.ErrorStatusCode != tc.status || requests != 6 {
					t.Errorf("error = %q with status %d after %d requests, want a rate limit with status %d after 6", collected.Error, collected.ErrorStatusCode, requests, tc.status)
				}
			}
		})
	}
}

func TestStreamIsNotRepeatedAfterAnError(t *testing.T) {
	const limit = `"rate_limit_exceeded"`
	for _, tc := range []struct {
		name  string
		codex bool
		turn  []string
	}{
		{"chat after text", false, []string{chatText, chatError(limit, "tokens")}},
		{"chat after reasoning", false, []string{`{"choices":[{"delta":{"reasoning_content":"hm"}}]}`, chatError(limit, "tokens")}},
		{"chat after a part of a tool call", false, []string{`{"choices":[{"delta":{"tool_calls":[{"index":0,"function":{"arguments":"{"}}]}}]}`, chatError(limit, "tokens")}},
		{"chat after usage", false, []string{`{"choices":[],"usage":{"prompt_tokens":10,"completion_tokens":1}}`, chatError(limit, "tokens")}},
		{"chat server_error", false, []string{chatError(`"server_error"`, "server_error")}},
		{"chat status 502", false, []string{chatError(`502`, "")}},
		{"chat insufficient_quota", false, []string{chatError(`"insufficient_quota"`, "insufficient_quota")}},
		{"chat credit_balance_exhausted", false, []string{chatError(`"credit_balance_exhausted"`, "insufficient_quota")}},
		{"chat status 429 for a quota", false, []string{chatError(`429`, "insufficient_quota")}},
		{"responses after text", true, []string{codexText, codexFailed("rate_limit_exceeded")}},
		{"responses after a tool call", true, []string{`{"type":"response.output_item.added","item":{"type":"function_call","id":"call-1","call_id":"call-1","name":"read_file"}}`, codexFailed("rate_limit_exceeded")}},
		{"responses after hidden reasoning", true, []string{codexStart, codexThought, codexFailed("rate_limit_exceeded")}},
		{"responses with usage", true, []string{`{"type":"response.failed","response":{"id":"resp-1","status":"failed","usage":{"input_tokens":10,"output_tokens":1},"error":{"code":"rate_limit_exceeded","message":"refused"}}}`}},
		{"responses server_error", true, []string{codexFailed("server_error")}},
		{"responses insufficient_quota", true, []string{codexFailed("insufficient_quota")}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			collected, requests := streamTurns(t, tc.codex, tc.turn)
			if collected.Error == "" || requests != 1 {
				t.Errorf("error = %q after %d requests, want an error after the first", collected.Error, requests)
			}
		})
	}
}

// Alibaba reports its limit of tokens per minute as insufficient_quota, and that one
// is worth waiting for.
func TestQuotaDependsOnTheServer(t *testing.T) {
	for endpoint, want := range map[string]bool{
		"https://dashscope-intl.aliyuncs.com/compatible-mode/v1": true,
		"https://api.openai.com/v1":                              false,
	} {
		provider, err := New(Options{BaseURL: endpoint, Model: "test"})
		if err != nil {
			t.Fatal(err)
		}
		status := provider.streamErrorStatus("insufficient_quota", "insufficient_quota")
		wait := provider.refused(status, "insufficient_quota", "insufficient_quota")
		if status != http.StatusTooManyRequests || wait != want {
			t.Errorf("%s: status = %d, wait = %v, want 429 and %v", endpoint, status, wait, want)
		}
	}
}

// The run compacts its history only when the text says that the context is full.
func TestStreamedContextErrorKeepsItsCode(t *testing.T) {
	collected, requests := streamTurns(t, false, []string{chatError(`"context_length_exceeded"`, "invalid_request_error")})
	if !strings.Contains(collected.Error, "context_length_exceeded") || requests != 1 {
		t.Errorf("error = %q after %d requests, want one that names the full context", collected.Error, requests)
	}
}

// An event that cannot be read ends the turn. What the server still sends for it must
// not become the answer to the next request.
func TestCodexTurnSessionDropsEventsAfterAnUnreadableOne(t *testing.T) {
	for name, unreadable := range map[string]string{
		"cut off":        `{"type":"response.output_text.del`,
		"wrong type":     `{"type":"response.output_text.delta","delta":5}`,
		"without a type": `{"delta":"part"}`,
	} {
		t.Run(name, func(t *testing.T) {
			server := newCodexWebSocketServer(t, unreadable, codexText, codexDone)
			defer server.Close()
			session := openCodexSession(t, newCodexSessionTestProvider(t, server.Server))
			defer session.Close()
			for _, want := range []string{"", "http"} {
				stream, err := session.Stream(t.Context(), codexHello)
				if err != nil {
					t.Fatalf("Stream: %v", err)
				}
				collected := zeroruntime.CollectStream(t.Context(), stream)
				if collected.Text != want || (collected.Error == "") != (want != "") {
					t.Fatalf("text = %q, error = %q, want text %q from a new connection", collected.Text, collected.Error, want)
				}
			}
		})
	}
}

func TestCodexTurnSessionSendsARefusedResponseOverHTTP(t *testing.T) {
	const usage = `{"type":"response.failed","response":{"id":"resp-1","status":"failed","usage":{"input_tokens":10,"output_tokens":1},"error":{"code":"rate_limit_exceeded","message":"refused"}}}`
	for name, tc := range map[string]struct {
		payloads []string
		http     int32
	}{
		"rate limit":                        {[]string{codexFailed("rate_limit_exceeded")}, 1},
		"overloaded":                        {[]string{codexFailed("server_is_overloaded")}, 1},
		"rate limit with usage":             {[]string{usage}, 0},
		"rate limit after hidden reasoning": {[]string{codexThought, codexFailed("rate_limit_exceeded")}, 0},
		"server error":                      {[]string{codexFailed("server_error")}, 0},
		"used up plan":                      {[]string{`{"type":"error","status":429,"error":{"type":"usage_limit_reached","message":"refused"}}`}, 0},
	} {
		t.Run(name, func(t *testing.T) {
			server := newCodexWebSocketServer(t, tc.payloads...)
			defer server.Close()
			session := openCodexSession(t, newCodexSessionTestProvider(t, server.Server))
			defer session.Close()
			stream, err := session.Stream(t.Context(), codexHello)
			if err != nil {
				t.Fatalf("Stream: %v", err)
			}
			collected := zeroruntime.CollectStream(t.Context(), stream)
			if requests := server.httpRequests.Load(); requests != tc.http || (collected.Error == "") != (tc.http == 1) {
				t.Fatalf("%d HTTP requests, text = %q, error = %q, want %d requests", requests, collected.Text, collected.Error, tc.http)
			}
		})
	}
}

// Someone who signed in with a ChatGPT account has no API key to check.
func TestCodexLoginErrorNamesTheSignIn(t *testing.T) {
	const secret = "gateway-secret-1"
	refusedLogin := func(status int) func() (string, error) {
		return func() (string, error) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				w.WriteHeader(status)
				_, _ = fmt.Fprint(w, `{"error":"invalid_grant"}`)
			}))
			defer server.Close()
			_, err := oauth.Refresh(context.Background(), server.Client(), oauth.Config{TokenEndpoint: server.URL}, oauth.Token{RefreshToken: "old"}, nil)
			return "", err
		}
	}
	works := func() (string, error) { return "Bearer token", nil }
	for _, tc := range []struct {
		name    string
		status  int
		resolve func() (string, error)
		own     string
		header  string
		signIn  bool
	}{
		{"refused token", 401, works, "", "X-Gateway-Key", true},
		{"forbidden", 403, works, "", "X-Gateway-Key", true},
		{"expired login", 200, refusedLogin(400), "", "X-Gateway-Key", true},
		{"login used elsewhere", 200, refusedLogin(401), "", "X-Gateway-Key", true},
		{"login without a refresh token", 200, func() (string, error) { return "", oauth.ErrNoRefreshToken }, "", "X-Gateway-Key", true},
		{"broken login server", 200, refusedLogin(503), "", "X-Gateway-Key", false},
		{"no login", 401, nil, "", "X-Trace-Name", true},
		{"credential of the profile", 401, nil, "Token own-credential", "X-Trace-Name", false},
		{"credential in a custom header", 401, nil, "", "X-Gateway-Key", false},
		// The login takes the place of the auth header.
		{"login and a credential of the profile", 401, works, "Token own-credential", "X-Trace-Name", true},
		{"other error", 400, works, "", "X-Gateway-Key", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				http.Error(w, `{"error":{"message":"refused `+secret+`"}}`, tc.status)
			}))
			defer server.Close()
			provider := newCodexSessionTestProvider(t, server)
			provider.inner.customHeaders = map[string]string{tc.header: secret}
			provider.inner.apiKey, provider.inner.authHeaderValue = "", tc.own
			if tc.resolve != nil {
				provider.inner.oauthResolver = func(context.Context, bool) (string, string, bool, error) {
					value, err := tc.resolve()
					return "", value, err == nil, err
				}
			}
			stream, err := provider.StreamCompletion(t.Context(), codexHello)
			if err != nil {
				t.Fatalf("StreamCompletion: %v", err)
			}
			message := zeroruntime.CollectStream(t.Context(), stream).Error
			if message == "" || strings.Contains(message, "zero auth chatgpt") != tc.signIn || tc.signIn && strings.Contains(message, "API key") {
				t.Errorf("error = %q, want it to name the sign-in: %v", message, tc.signIn)
			}
			if strings.Contains(message, secret) {
				t.Errorf("error leaked a credential: %q", message)
			}
		})
	}
}
