package openai

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"sync"
	"testing"

	"github.com/coder/websocket"

	"github.com/Twigpine/zero/internal/trace"
	"github.com/Twigpine/zero/internal/zeroruntime"
)

// interleavedResponse thinks, says what it is about to do, thinks again and
// then calls a tool.
var interleavedResponse = []string{
	`{"type":"response.output_item.done","item":{"type":"reasoning","id":"rs-1","summary":[{"type":"summary_text","text":"Plan <it>"}],"encrypted_content":"secret-1"}}`,
	`{"type":"response.output_text.delta","delta":"Reading "}`,
	`{"type":"response.output_text.delta","delta":"the file."}`,
	`{"type":"response.output_item.done","item":{"type":"message","id":"msg-1","phase":"commentary"}}`,
	`{"type":"response.output_item.done","item":{"type":"reasoning","id":"rs-2","summary":[],"encrypted_content":"secret-2"}}`,
	`{"type":"response.output_item.added","item":{"type":"function_call","id":"fc-1","call_id":"call-1","name":"read_file"}}`,
	`{"type":"response.function_call_arguments.delta","item_id":"fc-1","delta":"{}"}`,
	`{"type":"response.output_item.done","item":{"type":"function_call","id":"fc-1","call_id":"call-1","name":"read_file","arguments":"{}"}}`,
	`{"type":"response.completed","response":{"id":"resp-1","status":"completed"}}`,
}

const finalResponse = `{"type":"response.completed","response":{"id":"resp-end","status":"completed"}}`

// codexReplayServer answers the n-th request with the n-th response and records
// every request body. With upgrade it serves the WebSocket transport as well.
type codexReplayServer struct {
	mu        sync.Mutex
	upgrade   bool
	responses [][]string
	bodies    []map[string]any
}

func (server *codexReplayServer) next(body []byte) []string {
	server.mu.Lock()
	defer server.mu.Unlock()
	var payload map[string]any
	_ = json.Unmarshal(body, &payload)
	server.bodies = append(server.bodies, payload)
	if index := len(server.bodies) - 1; index < len(server.responses) {
		return server.responses[index]
	}
	return []string{finalResponse}
}

func (server *codexReplayServer) ServeHTTP(writer http.ResponseWriter, request *http.Request) {
	if strings.EqualFold(request.Header.Get("Upgrade"), "websocket") {
		if !server.upgrade {
			http.Error(writer, "no websocket here", http.StatusNotFound)
			return
		}
		connection, err := websocket.Accept(writer, request, nil)
		if err != nil {
			return
		}
		defer connection.CloseNow()
		for {
			_, body, err := connection.Read(request.Context())
			if err != nil {
				return
			}
			writeWebSocketEvents(request.Context(), connection, server.next(body)...)
		}
	}
	body, _ := io.ReadAll(request.Body)
	writer.Header().Set("Content-Type", "text/event-stream")
	for _, event := range server.next(body) {
		_, _ = io.WriteString(writer, "data: "+event+"\n\n")
	}
}

// input returns the input items of the n-th request as "type:detail" strings.
func (server *codexReplayServer) input(t *testing.T, index int) []string {
	t.Helper()
	server.mu.Lock()
	defer server.mu.Unlock()
	if index >= len(server.bodies) {
		t.Fatalf("server saw %d requests, want at least %d", len(server.bodies), index+1)
	}
	items, _ := server.bodies[index]["input"].([]any)
	described := make([]string, 0, len(items))
	for _, raw := range items {
		item, _ := raw.(map[string]any)
		kind, _ := item["type"].(string)
		switch kind {
		case "message":
			content, _ := item["content"].([]any)
			part, _ := content[0].(map[string]any)
			phase, _ := item["phase"].(string)
			described = append(described, strings.TrimSuffix(item["role"].(string)+"/"+phase, "/")+":"+part["text"].(string))
		case "reasoning":
			summary, err := json.Marshal(item["summary"])
			if err != nil {
				t.Fatal(err)
			}
			described = append(described, "reasoning:"+item["id"].(string)+":"+item["encrypted_content"].(string)+":"+string(summary))
		default:
			described = append(described, kind+":"+item["call_id"].(string))
		}
	}
	return described
}

func startCodexReplayServer(t *testing.T, upgrade bool, responses ...[]string) (*codexReplayServer, zeroruntime.TurnSession) {
	t.Helper()
	handler := &codexReplayServer{upgrade: upgrade, responses: responses}
	server := httptest.NewServer(handler)
	t.Cleanup(server.Close)
	session := openCodexSession(t, newCodexSessionTestProvider(t, server))
	t.Cleanup(func() { _ = session.Close() })
	return handler, session
}

func codexReplayRequest() zeroruntime.CompletionRequest {
	return zeroruntime.CompletionRequest{
		Messages: []zeroruntime.Message{{Role: zeroruntime.MessageRoleUser, Content: "Read it."}},
		Tools:    []zeroruntime.ToolDefinition{{Name: "read_file", Parameters: map[string]any{"type": "object"}}},
	}
}

// codexTurn sends the request and returns it extended the way the run loop does:
// with the assistant message and one result for every tool call.
func codexTurn(t *testing.T, ctx context.Context, session zeroruntime.TurnSession, request zeroruntime.CompletionRequest) zeroruntime.CompletionRequest {
	t.Helper()
	stream, err := session.Stream(ctx, request)
	if err != nil {
		t.Fatalf("Stream: %v", err)
	}
	collected := zeroruntime.CollectStream(ctx, stream)
	if collected.Error != "" {
		t.Fatalf("stream error: %s", collected.Error)
	}
	for range stream {
	}
	next := request
	next.Messages = append(append([]zeroruntime.Message(nil), request.Messages...), zeroruntime.Message{
		Role:      zeroruntime.MessageRoleAssistant,
		Content:   collected.Text,
		ToolCalls: collected.ToolCalls,
		Reasoning: collected.ReasoningBlocks,
	})
	for _, call := range collected.ToolCalls {
		next.Messages = append(next.Messages, zeroruntime.Message{
			Role:               zeroruntime.MessageRoleTool,
			ToolCallID:         call.ID,
			ToolCallProviderID: call.ProviderCallID,
			Content:            "contents",
		})
	}
	return next
}

func assertInput(t *testing.T, got []string, want ...string) {
	t.Helper()
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("request input:\n  %s\nwant:\n  %s", strings.Join(got, "\n  "), strings.Join(want, "\n  "))
	}
}

func TestCodexSendsReasoningBackOverHTTP(t *testing.T) {
	server, session := startCodexReplayServer(t, false, interleavedResponse)
	request := codexTurn(t, t.Context(), session, codexReplayRequest())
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
		if include, _ := body["include"].([]any); len(include) != 1 || include[0] != "reasoning.encrypted_content" {
			t.Fatalf("request %d include = %#v, want the encrypted reasoning", index, body["include"])
		}
	}
}

func TestCodexReasoningKeepsTheResponseChain(t *testing.T) {
	server, session := startCodexReplayServer(t, true, interleavedResponse)
	recorder := trace.NewRecorder("session-replay", "run-replay", "test")
	recorder.Start()
	ctx := trace.WithContext(t.Context(), recorder)

	request := codexTurn(t, ctx, session, codexReplayRequest())
	request = codexTurn(t, ctx, session, request)
	// The backend already has everything up to its last response.
	assertInput(t, server.input(t, 1), "function_call_output:call-1")

	// A new tool starts a new chain, which has to bring the reasoning itself.
	request.Tools = append(request.Tools, zeroruntime.ToolDefinition{Name: "grep", Parameters: map[string]any{"type": "object"}})
	request.Messages = append(request.Messages, zeroruntime.Message{Role: zeroruntime.MessageRoleUser, Content: "Go on."})
	codexTurn(t, ctx, session, request)
	assertInput(t, server.input(t, 2),
		"user:Read it.",
		`reasoning:rs-1:secret-1:[{"text":"Plan \u003cit\u003e","type":"summary_text"}]`,
		"assistant/commentary:Reading the file.",
		"reasoning:rs-2:secret-2:[]",
		"function_call:call-1",
		"function_call_output:call-1",
		"user:Go on.",
	)

	finished := recorder.Finish()
	if reused, reset := finished.Counter(trace.CounterResponseChainReused), finished.Counter(trace.CounterResponseChainReset); reused != 1 || reset != 1 {
		t.Fatalf("response chain reused %d and reset %d times, want 1 and 1", reused, reset)
	}
	if fallbacks := finished.Counter(trace.CounterResponsesHTTPFallback); fallbacks != 0 {
		t.Fatalf("%d requests went over plain HTTP, want 0", fallbacks)
	}
}

func TestCodexReplayLeavesOutUnusableReasoning(t *testing.T) {
	reasoning := func(id, content string) string {
		return `{"type":"response.output_item.done","item":{"type":"reasoning","id":"` + id + `","summary":null,"encrypted_content":"` + content + `"}}`
	}
	text := []string{
		`{"type":"response.output_text.delta","delta":"Hi."}`,
		`{"type":"response.output_item.done","item":{"type":"message","id":"msg-1"}}`,
	}
	call := []string{
		`{"type":"response.output_item.added","item":{"type":"function_call","id":"fc-1","call_id":"call-1","name":"read_file"}}`,
		`{"type":"response.output_item.done","item":{"type":"function_call","id":"fc-1","call_id":"call-1","name":"read_file","arguments":"{}"}}`,
	}
	for name, test := range map[string]struct {
		events []string
		want   []string
	}{
		"summary field missing":          {append([]string{`{"type":"response.output_item.done","item":{"type":"reasoning","id":"rs-1","encrypted_content":"secret"}}`}, text...), []string{"reasoning:rs-1:secret:[]", "assistant:Hi."}},
		"call without text":              {append([]string{reasoning("rs-1", "secret")}, call...), []string{"reasoning:rs-1:secret:[]", "function_call:call-1", "function_call_output:call-1"}},
		"call reported done twice":       {append(append([]string{reasoning("rs-1", "secret")}, call...), call[1]), []string{"reasoning:rs-1:secret:[]", "function_call:call-1", "function_call_output:call-1"}},
		"call after an unclosed message": {append([]string{reasoning("rs-1", "secret"), text[0]}, call...), []string{"reasoning:rs-1:secret:[]", "assistant:Hi.", "function_call:call-1", "function_call_output:call-1"}},
		"phase without reasoning":        {[]string{text[0], `{"type":"response.output_item.done","item":{"type":"message","id":"msg-1","phase":"final_answer"}}`}, []string{"assistant/final_answer:Hi."}},
		"two reasoning items at the end": {append(append([]string{}, text...), reasoning("rs-1", "a"), reasoning("rs-2", "b")), []string{"assistant:Hi."}},
		"no summary":                     {append([]string{reasoning("rs-1", "secret")}, text...), []string{"reasoning:rs-1:secret:[]", "assistant:Hi."}},
		"no encrypted content":           {append([]string{reasoning("rs-1", "")}, text...), []string{"assistant:Hi."}},
		"nothing after the reasoning":    {append(append([]string{}, text...), reasoning("rs-1", "secret")), []string{"assistant:Hi."}},
		"trailing reasoning only":        {append(append([]string{reasoning("rs-1", "a")}, text...), reasoning("rs-2", "b")), []string{"reasoning:rs-1:a:[]", "assistant:Hi."}},
		"message item was never closed":  {[]string{reasoning("rs-1", "a"), text[0], reasoning("rs-2", "b"), text[0]}, []string{"reasoning:rs-1:a:[]", "assistant:Hi.", "reasoning:rs-2:b:[]", "assistant:Hi."}},
		"reasoning without any output":   {[]string{reasoning("rs-1", "secret")}, nil},
		"reasoning before blank output":  {[]string{reasoning("rs-1", "secret"), `{"type":"response.output_text.delta","delta":"\n"}`}, []string{"assistant:\n"}},
		"plain answer without reasoning": {text, []string{"assistant:Hi."}},
	} {
		t.Run(name, func(t *testing.T) {
			server, session := startCodexReplayServer(t, false, append(test.events, finalResponse))
			request := codexTurn(t, t.Context(), session, codexReplayRequest())
			codexTurn(t, t.Context(), session, request)
			assertInput(t, server.input(t, 1), append([]string{"user:Read it."}, test.want...)...)
		})
	}
}

// The no-progress guard counts a turn with a reasoning block as progress, so a
// response without text or calls must not carry one. A plain answer has no use
// for one.
func TestCodexResponseCarriesNoNeedlessBlock(t *testing.T) {
	for name, events := range map[string][]string{
		"reasoning only": interleavedResponse[:1],
		"plain answer":   {interleavedResponse[1]},
		"blank text":     {interleavedResponse[0], `{"type":"response.output_text.delta","delta":" \n"}`},
	} {
		_, session := startCodexReplayServer(t, false, append(append([]string{}, events...), finalResponse))
		request := codexTurn(t, t.Context(), session, codexReplayRequest())
		if blocks := request.Messages[1].Reasoning; len(blocks) != 0 {
			t.Fatalf("%s: got blocks %#v, want none", name, blocks)
		}
	}
}

// A message that no longer matches the response it came from is sent without
// reasoning, in the order used before orders were recorded.
func TestCodexReplayIgnoresOrderOfAnotherMessage(t *testing.T) {
	_, session := startCodexReplayServer(t, false, interleavedResponse)
	original := codexTurn(t, t.Context(), session, codexReplayRequest()).Messages[1]
	plain := []string{"message", "function_call"}
	for name, test := range map[string]struct {
		change func(*zeroruntime.Message)
		want   []string
	}{
		"unchanged":    {func(*zeroruntime.Message) {}, []string{"reasoning", "message", "reasoning", "function_call"}},
		"call dropped": {func(message *zeroruntime.Message) { message.ToolCalls = nil }, []string{"message"}},
		"call added": {func(message *zeroruntime.Message) {
			message.ToolCalls = append(message.ToolCalls, zeroruntime.ToolCall{ID: "fc-2", Name: "grep"})
		}, []string{"message", "function_call", "function_call"}},
		"text shortened": {func(message *zeroruntime.Message) { message.Content = message.Content[:4] }, plain},
		"text extended":  {func(message *zeroruntime.Message) { message.Content += " And more." }, plain},
		"text removed":   {func(message *zeroruntime.Message) { message.Content = "" }, []string{"function_call"}},
		"other source":   {func(message *zeroruntime.Message) { message.Reasoning[0].Provider = apiKeyReplaySource }, plain},
		"other provider": {func(message *zeroruntime.Message) { message.Reasoning[0].Provider = "other" }, plain},
		"other type":     {func(message *zeroruntime.Message) { message.Reasoning[0].Type = "thinking" }, plain},
		"unreadable":     {func(message *zeroruntime.Message) { message.Reasoning[0].Data = "{" }, plain},
	} {
		t.Run(name, func(t *testing.T) {
			message := original
			message.ToolCalls = append([]zeroruntime.ToolCall(nil), original.ToolCalls...)
			message.Reasoning = append([]zeroruntime.ReasoningBlock(nil), original.Reasoning...)
			test.change(&message)
			items, err := assistantInputItems(message, loginReplaySource)
			if err != nil {
				t.Fatal(err)
			}
			got := []string{}
			for _, item := range items {
				got = append(got, item.Type)
			}
			if !reflect.DeepEqual(got, test.want) {
				t.Fatalf("items = %q, want %q", got, test.want)
			}
		})
	}
}
