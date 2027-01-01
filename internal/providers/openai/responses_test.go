package openai

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/Twigpine/zero/internal/zeroruntime"
)

func TestNeedsResponses(t *testing.T) {
	for model, want := range map[string]bool{
		"gpt-3.5-turbo": false, "gpt-4": false, "gpt-4-turbo": false, "gpt-4o": false, "gpt-4o-mini": false,
		"gpt-4.1": false, " GPT-4.1 ": false, "gpt-4.1-mini-2025-04-14": false, "chatgpt-4o-latest": false,
		"o1": false, "o3-mini": false, "o4-mini": false,
		"gpt-5": false, "gpt-5-2025-08-07": false, "gpt-5-mini": false, "gpt-5.1": false, "gpt-5.3": false,
		"ft:gpt-4.1-2025-04-14:team::abc": false, "ft:gpt-4.1-2025-04-14:team:my-codex-pro:abc": false,
		"gpt-5-proto": false,

		"gpt-5-codex": true, "gpt-5.3-codex": true, "gpt-5.2-pro": true, "gpt-5.2-pro-2025-12-11": true, "gpt-5.4": true, "gpt-5.4-2026-03-05": true, "gpt-5.4-nano": true,
		"gpt-5.10": true, "gpt-6-luna": true, "gpt-6.1-terra": true, "GPT-6.2-Sol": true, " gpt-6.3-astra ": true,
		"gpt-7": true, "gpt-next": true, "something-new": true,
	} {
		if got := NeedsResponses(model); got != want {
			t.Errorf("NeedsResponses(%q) = %v, want %v", model, got, want)
		}
	}
}

// startResponsesServer answers like codexReplayServer and keeps the request headers.
func startResponsesServer(t *testing.T, responses ...[]string) (*codexReplayServer, *[]*http.Request, *ResponsesProvider) {
	t.Helper()
	handler := &codexReplayServer{responses: responses}
	requests := &[]*http.Request{}
	var mu sync.Mutex
	server := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		mu.Lock()
		*requests = append(*requests, request)
		mu.Unlock()
		handler.ServeHTTP(writer, request)
	}))
	t.Cleanup(server.Close)
	provider, err := NewResponsesProvider(Options{
		APIKey: "test-key", BaseURL: server.URL + "/v1/", Model: "gpt-test", UserAgent: "zero/test", HTTPClient: server.Client(),
	})
	if err != nil {
		t.Fatal(err)
	}
	return handler, requests, provider
}

func openPlainSession(t *testing.T, provider zeroruntime.Provider) zeroruntime.TurnSession {
	t.Helper()
	session, err := zeroruntime.NewProviderTurnSessionProvider(provider, zeroruntime.ProviderCapabilities{}).OpenTurnSession(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = session.Close() })
	return session
}

func TestResponsesProviderSendsReasoningBack(t *testing.T) {
	t.Setenv("ZERO_DISABLE_PROMPT_CACHE_KEY", "")
	server, requests, provider := startResponsesServer(t, interleavedResponse)
	session := openPlainSession(t, provider)
	request := codexReplayRequest()
	request.ReasoningEffort = "high"
	request.PromptCacheKey = "session-1"
	request.Tools = append(request.Tools, zeroruntime.ToolDefinition{
		Name: "apply_patch", Description: "Edits files.", Type: zeroruntime.ToolDefinitionFreeform,
		Parameters: map[string]any{"type": "object", "properties": map[string]any{"patch": map[string]any{"type": "string"}}},
	})
	request = codexTurn(t, t.Context(), session, request)
	codexTurn(t, t.Context(), session, request)

	assertInput(t, server.input(t, 1),
		"user:Read it.",
		`reasoning:rs-1:secret-1:[{"text":"Plan \u003cit\u003e","type":"summary_text"}]`,
		"assistant/commentary:Reading the file.",
		"reasoning:rs-2:secret-2:[]",
		"function_call:call-1",
		"function_call_output:call-1",
	)
	for index, body := range server.bodies {
		delete(body, "input")
		got, err := json.Marshal(body)
		if err != nil {
			t.Fatal(err)
		}
		const want = `{"instructions":"","model":"gpt-test","prompt_cache_key":"session-1","reasoning":{"effort":"high"},"store":false,"stream":true,"tools":[` +
			`{"name":"read_file","parameters":{"properties":{},"type":"object"},"strict":false,"type":"function"},` +
			`{"description":"Edits files.","name":"apply_patch","parameters":{"properties":{"patch":{"type":"string"}},"type":"object"},"strict":false,"type":"function"}]}`
		if string(got) != want {
			t.Errorf("request %d without its input:\n%s\nwant:\n%s", index, got, want)
		}
	}
	for _, request := range *requests {
		if request.Method != http.MethodPost || request.URL.Path != "/v1/responses" {
			t.Errorf("request went to %s %s", request.Method, request.URL.Path)
		}
		if got := request.Header.Get("Authorization"); got != "Bearer test-key" {
			t.Errorf("Authorization = %q", got)
		}
		if got := request.Header.Get("User-Agent"); got != "zero/test" {
			t.Errorf("User-Agent = %q", got)
		}
		for _, header := range []string{codexOriginatorHeader, codexAccountHeader, "OpenAI-Beta"} {
			if got := request.Header.Values(header); len(got) != 0 {
				t.Errorf("%s = %q, only the login sends it", header, got)
			}
		}
	}
}

// When a model will not do what it was asked, OpenAI sends its answer in another place, and
// the response ends like any other.
func TestRefusalOfTheModelIsItsAnswer(t *testing.T) {
	const (
		filtered    = zeroruntime.FinishReasonContentFilter
		chatRefusal = `{"choices":[{"delta":{"refusal":"I cannot "}}]}`
		refusal     = `{"type":"response.refusal.delta","item_id":"msg-1","output_index":0,"content_index":0,"delta":"I cannot "}`
	)
	for _, tc := range []struct {
		name         string
		codex        bool
		payloads     []string
		want, reason string
	}{
		{"responses", true, []string{codexStart, refusal,
			`{"type":"response.refusal.delta","item_id":"msg-1","output_index":0,"content_index":0,"delta":"do that."}`,
			`{"type":"response.refusal.done","item_id":"msg-1","output_index":0,"content_index":0,"refusal":"I cannot do that."}`,
			codexDone}, "I cannot do that.", filtered},
		{"responses without a response at the end", true, []string{codexStart, refusal, `{"type":"response.completed"}`}, "I cannot ", filtered},
		{"responses cut off", true, []string{codexStart, refusal, `{"type":"response.incomplete"}`}, "I cannot ", zeroruntime.FinishReasonLength},
		{"responses without one", true, []string{codexStart, `{"type":"response.output_text.delta","delta":"answer"}`, codexDone}, "answer", ""},
		{"chat", false, []string{chatStart, chatRefusal,
			`{"choices":[{"delta":{"content":null,"refusal":"do that."}}]}`,
			`{"choices":[{"delta":{},"finish_reason":"stop"}]}`}, "I cannot do that.", filtered},
		{"chat cut off", false, []string{chatStart, chatRefusal, `{"choices":[{"delta":{},"finish_reason":"length"}]}`}, "I cannot ", zeroruntime.FinishReasonLength},
		{"chat without one", false, []string{chatStart, `{"choices":[{"delta":{"content":"answer","refusal":null}}]}`}, "answer", ""},
		{"chat with an empty one", false, []string{chatStart, `{"choices":[{"delta":{"content":"answer","refusal":""}}]}`}, "answer", ""},
		{"chat of another server", false, []string{chatStart, `{"choices":[{"delta":{"content":"answer","refusal":false}}]}`}, "answer", ""},
	} {
		got, requests := streamTurns(t, tc.codex, tc.payloads)
		if got.Text != tc.want || got.Error != "" || requests != 1 || got.FinishReason != tc.reason {
			t.Errorf("%s: text %q, error %q, %d requests, finish reason %q, want %q and %q", tc.name, got.Text, got.Error, requests, got.FinishReason, tc.want, tc.reason)
		}
	}
}

// A run can change to an API key after it started with a login or with another provider.
func TestResponsesProviderTakesOverARun(t *testing.T) {
	order, err := json.Marshal([]outputEntry{
		{Reasoning: &reasoningItem{ID: "rs-1", EncryptedContent: "of the login"}},
		{CallID: "fc_1"},
	})
	if err != nil {
		t.Fatal(err)
	}
	server, _, provider := startResponsesServer(t)
	request := zeroruntime.CompletionRequest{Messages: []zeroruntime.Message{
		{Role: zeroruntime.MessageRoleSystem, Content: "Be brief."},
		{Role: zeroruntime.MessageRoleUser, Content: "Read it."},
		{
			Role:      zeroruntime.MessageRoleAssistant,
			ToolCalls: []zeroruntime.ToolCall{{ID: "fc_1", ProviderCallID: "call_1", Name: "read_file", Arguments: `{"path":"a"}`}},
			Reasoning: []zeroruntime.ReasoningBlock{{Provider: loginReplaySource, Type: responsesReplayType, Data: string(order)}},
		},
		{Role: zeroruntime.MessageRoleTool, ToolCallID: "fc_1", ToolCallProviderID: "call_1", Content: "a"},
		{Role: zeroruntime.MessageRoleAssistant, Content: "Next.", ToolCalls: []zeroruntime.ToolCall{{ID: "toolu_2", Name: "list"}}},
		{Role: zeroruntime.MessageRoleTool, ToolCallID: "toolu_2"},
	}}
	codexTurn(t, t.Context(), openPlainSession(t, provider), request)

	got, err := json.Marshal(server.bodies[0]["input"])
	if err != nil {
		t.Fatal(err)
	}
	const want = `[{"content":[{"text":"Read it.","type":"input_text"}],"role":"user","type":"message"},` +
		`{"arguments":"{\"path\":\"a\"}","call_id":"call_1","id":"fc_1","name":"read_file","type":"function_call"},` +
		`{"call_id":"call_1","output":"a","type":"function_call_output"},` +
		`{"content":[{"text":"Next.","type":"output_text"}],"role":"assistant","type":"message"},` +
		`{"arguments":"{}","call_id":"toolu_2","name":"list","type":"function_call"},` +
		`{"call_id":"toolu_2","output":"","type":"function_call_output"}]`
	if string(got) != want {
		t.Errorf("input:\n%s\nwant:\n%s", got, want)
	}
	if got := server.bodies[0]["instructions"]; got != "Be brief." {
		t.Errorf("instructions = %q", got)
	}
}

func TestResponsesProviderNamesARefusedKey(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, _ *http.Request) {
		writer.WriteHeader(http.StatusUnauthorized)
		_, _ = io.WriteString(writer, `{"error":{"message":"Incorrect API key provided: test-key.","code":"invalid_api_key"}}`)
	}))
	defer server.Close()
	for _, key := range []string{"test-key", ""} {
		provider, err := NewResponsesProvider(Options{APIKey: key, BaseURL: server.URL, Model: "gpt-test", HTTPClient: server.Client()})
		if err != nil {
			t.Fatal(err)
		}
		stream, err := provider.StreamCompletion(t.Context(), codexReplayRequest())
		if err != nil {
			t.Fatal(err)
		}
		got := zeroruntime.CollectStream(t.Context(), stream).Error
		if !strings.HasPrefix(got, "auth error: your API key is missing or invalid") || !strings.Contains(got, "Incorrect API key provided") {
			t.Errorf("key %q: error = %q, want the refused key", key, got)
		}
		if strings.Contains(got, "ChatGPT") || key != "" && strings.Contains(got, key) {
			t.Errorf("key %q: error = %q", key, got)
		}
	}
}

// Delegated runs and the title of a session can use one provider at the same time.
func TestResponsesProviderServesTwoStreamsAtOnce(t *testing.T) {
	_, _, provider := startResponsesServer(t, interleavedResponse, interleavedResponse)
	var group sync.WaitGroup
	for range 2 {
		group.Go(func() {
			stream, err := provider.StreamCompletion(context.Background(), codexReplayRequest())
			if err != nil {
				t.Error(err)
				return
			}
			got := zeroruntime.CollectStream(context.Background(), stream)
			if got.Error != "" || got.Text != "Reading the file." || len(got.ToolCalls) != 1 || got.ToolCalls[0].Arguments != "{}" {
				t.Errorf("answer = %#v", got)
			}
		})
	}
	group.Wait()
}

// The login shares the code with API keys. Its requests must not change with it.
func TestCodexRequestIsUnchangedByTheSharedClient(t *testing.T) {
	t.Setenv("ZERO_DISABLE_PROMPT_CACHE_KEY", "")
	var got string
	var header http.Header
	server := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		body, _ := io.ReadAll(request.Body)
		got, header = string(body), request.Header
		writer.Header().Set("Content-Type", "text/event-stream")
		_, _ = io.WriteString(writer, "data: "+finalResponse+"\n\n")
	}))
	defer server.Close()
	request := codexReplayRequest()
	request.ReasoningEffort = "high"
	request.PromptCacheKey = "session-1"
	request.Messages = append(request.Messages,
		zeroruntime.Message{Role: zeroruntime.MessageRoleAssistant, ToolCalls: []zeroruntime.ToolCall{{ID: "toolu_1", Name: "read_file", Arguments: "{}"}}},
		zeroruntime.Message{Role: zeroruntime.MessageRoleTool, ToolCallID: "toolu_1", Content: "a"},
	)
	stream, err := newCodexSessionTestProvider(t, server).StreamCompletion(t.Context(), request)
	if err != nil {
		t.Fatal(err)
	}
	if collected := zeroruntime.CollectStream(t.Context(), stream); collected.Error != "" {
		t.Fatal(collected.Error)
	}
	const want = `{"model":"gpt-test","instructions":"","input":[{"type":"message","role":"user","content":[{"type":"input_text","text":"Read it."}]},` +
		`{"type":"function_call","id":"toolu_1","call_id":"toolu_1","name":"read_file","arguments":"{}"},` +
		`{"type":"function_call_output","call_id":"toolu_1","output":"a"}],"stream":true,"store":false,"parallel_tool_calls":true,` +
		`"tools":[{"type":"function","name":"read_file","parameters":{"type":"object"}}],"reasoning":{"effort":"high","summary":"auto"},` +
		`"prompt_cache_key":"session-1","include":["reasoning.encrypted_content"]}`
	if got != want {
		t.Errorf("request:\n%s\nwant:\n%s", got, want)
	}
	for name, want := range map[string]string{
		"Authorization": "Bearer test-token", "User-Agent": codexDefaultOriginator, "Content-Type": "application/json",
		codexOriginatorHeader: codexDefaultOriginator, codexAccountHeader: "account-test",
	} {
		if got := header.Get(name); got != want {
			t.Errorf("%s = %q, want %q", name, got, want)
		}
	}
}
