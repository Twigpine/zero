package anthropic

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/Twigpine/zero/internal/agent"
	"github.com/Twigpine/zero/internal/tools"
	"github.com/Twigpine/zero/internal/zeroruntime"
)

const staleMessage = "messages.1.content.0: Invalid `signature` in `thinking` block. The block is bound to a different conversation. " +
	"Remove the block, or set `thinking.block_binding.prefix_mismatch_behavior` to \"drop_block\"."

// historyServer thinks before every answer and checks replayed thinking as
// documented: a block is stale when the system prompt, the tools or a message
// before it is not what it was when the server sent the block. A request with
// stale blocks is refused, unless it asks to have them dropped.
type historyServer struct {
	// calls are the tools to use, by the number of answers so far. The answer
	// after the last one is text.
	calls []zeroruntime.ToolCall
	// refuse answers every request with this status and message.
	refuse        int
	refuseMessage string
	stripBeta     bool // a proxy in front of the server removes the beta header
	unknownBeta   bool // the server does not know the beta value
	maxTokens     int  // the largest output limit it takes, or 0 for any
	budgetOnly    bool // the server does not know adaptive thinking

	mu      sync.Mutex
	history map[string]string // signature to the history before that block
	sent    []historyRequest
}

type historyRequest struct {
	Status    int
	Beta      string
	Thinking  string // as sent
	MaxTokens int
	Replayed  int // thinking blocks in the request
	Stale     int // the ones whose history changed
}

func (server *historyServer) RoundTrip(request *http.Request) (*http.Response, error) {
	var body struct {
		MaxTokens int             `json:"max_tokens"`
		System    any             `json:"system"`
		Tools     []any           `json:"tools"`
		Thinking  json.RawMessage `json:"thinking"`
		Messages  []struct {
			Role    string `json:"role"`
			Content any    `json:"content"`
		} `json:"messages"`
	}
	if err := json.NewDecoder(request.Body).Decode(&body); err != nil {
		return nil, err
	}
	server.mu.Lock()
	defer server.mu.Unlock()

	sent := historyRequest{Status: http.StatusOK, Beta: request.Header.Get("anthropic-beta"), Thinking: string(body.Thinking), MaxTokens: body.MaxTokens}
	history, answers := withoutCacheControl(body.System)+withoutCacheControl(body.Tools), 0
	for _, message := range body.Messages {
		if message.Role == "assistant" {
			answers++
		}
		blocks, ok := message.Content.([]any)
		if !ok {
			blocks = []any{map[string]any{"type": "text", "text": message.Content}}
		}
		for _, block := range blocks {
			if fields := block.(map[string]any); fields["type"] == "thinking" {
				sent.Replayed++
				if server.history[fields["signature"].(string)] != history {
					sent.Stale++
				}
				continue
			}
			history += message.Role + withoutCacheControl(block)
		}
	}

	failure := ""
	switch asksToDrop := strings.Contains(sent.Thinking, `"block_binding":{"prefix_mismatch_behavior":"drop_block"}`); {
	case server.refuseMessage != "":
		sent.Status, failure = server.refuse, server.refuseMessage
	case server.unknownBeta && sent.Beta != "":
		sent.Status, failure = http.StatusBadRequest, "Unexpected value(s) `thinking-binding-controls-2026-08-01` for the `anthropic-beta` header."
	case asksToDrop && (server.stripBeta || !strings.Contains(sent.Beta, "thinking-binding-controls-2026-08-01")):
		sent.Status, failure = http.StatusBadRequest, "thinking.adaptive.block_binding: Extra inputs are not permitted"
	case sent.Stale > 0 && !asksToDrop:
		sent.Status, failure = http.StatusBadRequest, staleMessage
	case server.maxTokens > 0 && sent.MaxTokens > server.maxTokens:
		sent.Status, failure = http.StatusBadRequest, "max_tokens is too large"
	case server.budgetOnly && strings.Contains(sent.Thinking, `"adaptive"`):
		sent.Status, failure = http.StatusBadRequest, "adaptive thinking is not supported on this model"
	}
	server.sent = append(server.sent, sent)

	var reply strings.Builder
	if failure != "" {
		_ = json.NewEncoder(&reply).Encode(map[string]any{"error": map[string]string{"type": "invalid_request_error", "message": failure}})
	} else {
		if server.history == nil {
			server.history = map[string]string{}
		}
		signature := fmt.Sprintf("signature-%d", len(server.history))
		server.history[signature] = history
		event := func(payload string, args ...any) { fmt.Fprintf(&reply, "data: "+payload+"\n\n", args...) }
		event(`{"type":"content_block_start","index":0,"content_block":{"type":"thinking"}}`)
		event(`{"type":"content_block_delta","index":0,"delta":{"type":"signature_delta","signature":%q}}`, signature)
		event(`{"type":"content_block_stop","index":0}`)
		if answers < len(server.calls) {
			call := server.calls[answers]
			event(`{"type":"content_block_start","index":1,"content_block":{"type":"tool_use","id":"call-%d","name":%q,"input":%s}}`, answers, call.Name, call.Arguments)
		} else {
			event(`{"type":"content_block_start","index":1,"content_block":{"type":"text"}}`)
			event(`{"type":"content_block_delta","index":1,"delta":{"type":"text_delta","text":"done"}}`)
		}
		event(`{"type":"content_block_stop","index":1}`)
		event(`{"type":"message_stop"}`)
	}
	return &http.Response{StatusCode: sent.Status, Header: http.Header{}, Body: io.NopCloser(strings.NewReader(reply.String())), Request: request}, nil
}

// withoutCacheControl returns value as JSON. Moving a cache breakpoint does not
// count as a change.
func withoutCacheControl(value any) string {
	switch value := value.(type) {
	case []any:
		parts := make([]string, len(value))
		for i, item := range value {
			parts[i] = withoutCacheControl(item)
		}
		return strings.Join(parts, "\n")
	case map[string]any:
		delete(value, "cache_control")
	}
	encoded, _ := json.Marshal(value)
	return string(encoded)
}

func (server *historyServer) provider(t *testing.T, options Options) *Provider {
	t.Helper()
	options.APIKey, options.HTTPClient = "test-key", &http.Client{Transport: server}
	provider, err := New(options)
	if err != nil {
		t.Fatalf("New() error = %v", err)
	}
	return provider
}

func (server *historyServer) statuses() []int {
	statuses := []int{}
	for _, sent := range server.sent {
		statuses = append(statuses, sent.Status)
	}
	return statuses
}

// fiveSteps lets the model use a tool five times in one run. The history is
// edited before the fourth request, when it consists of the system prompt, the
// task and three steps of two messages each.
func fiveSteps(provider *Provider, effort string, edit func(*zeroruntime.CompletionRequest)) error {
	request := zeroruntime.CompletionRequest{
		Messages:        zeroruntime.SeedMessages("system prompt", "task"),
		Tools:           []zeroruntime.ToolDefinition{{Name: "look"}},
		ReasoningEffort: effort,
	}
	for step := range 5 {
		if step == 3 {
			edit(&request)
		}
		stream, err := provider.StreamCompletion(context.Background(), request)
		if err != nil {
			return err
		}
		answer := zeroruntime.CollectStream(context.Background(), stream)
		if answer.Error != "" {
			return fmt.Errorf("step %d of 5: %s", step+1, answer.Error)
		}
		request.Messages = append(request.Messages,
			zeroruntime.Message{Role: zeroruntime.MessageRoleAssistant, ToolCalls: answer.ToolCalls, Reasoning: answer.ReasoningBlocks},
			zeroruntime.Message{Role: zeroruntime.MessageRoleTool, ToolCallID: answer.ToolCalls[0].ID, Content: "a long result"})
	}
	return nil
}

func loadTool(request *zeroruntime.CompletionRequest) {
	request.Tools = append(request.Tools, zeroruntime.ToolDefinition{Name: "late"})
}

func lookFiveTimes() []zeroruntime.ToolCall {
	return slices.Repeat([]zeroruntime.ToolCall{{Name: "look", Arguments: "{}"}}, 5)
}

func TestRunGoesOnAfterItsHistoryChanged(t *testing.T) {
	t.Parallel()
	const drop = `"block_binding":{"prefix_mismatch_behavior":"drop_block"}`
	for _, test := range []struct {
		name                   string
		edit                   func(*zeroruntime.CompletionRequest)
		replayed, stale, after int // blocks in the request after the edit, and in the last one
	}{
		{name: "tool loaded", edit: loadTool, replayed: 3, stale: 3, after: 4},
		{
			name:     "old result pruned",
			edit:     func(request *zeroruntime.CompletionRequest) { request.Messages[5].Content = "[pruned]" },
			replayed: 3, stale: 1, after: 4,
		},
		{
			name: "first step summarized",
			edit: func(request *zeroruntime.CompletionRequest) {
				request.Messages = append(zeroruntime.SeedMessages("system prompt", "summary"), request.Messages[4:]...)
			},
			replayed: 2, stale: 2, after: 3,
		},
	} {
		for effort, thinking := range map[string]string{"high": `{"type":"adaptive"}`, "": ""} {
			t.Run(test.name+", effort "+effort, func(t *testing.T) {
				t.Parallel()
				server := &historyServer{calls: lookFiveTimes()}
				// The limit is not confirmed, so another refusal would lower it.
				provider := server.provider(t, Options{BaseURL: customURL, Model: "claude-opus-5-6", MaxTokens: 32_000, MaxTokensListed: true})
				if err := fiveSteps(provider, effort, test.edit); err != nil {
					t.Fatal(err)
				}
				before := historyRequest{Status: http.StatusOK, Thinking: thinking, MaxTokens: 32_000}
				after := before
				after.Beta, after.Thinking = "thinking-binding-controls-2026-08-01", `{"type":"adaptive",`+drop+`}`
				with := func(request historyRequest, status, replayed, stale int) historyRequest {
					request.Status, request.Replayed, request.Stale = status, replayed, stale
					return request
				}
				want := []historyRequest{
					with(before, http.StatusOK, 0, 0), with(before, http.StatusOK, 1, 0), with(before, http.StatusOK, 2, 0),
					with(before, http.StatusBadRequest, test.replayed, test.stale),
					with(after, http.StatusOK, test.replayed, test.stale),
					with(after, http.StatusOK, test.after, test.stale),
				}
				if !slices.Equal(server.sent, want) {
					t.Errorf("requests:\n%+v\nwant:\n%+v", server.sent, want)
				}
			})
		}
	}
}

// deferredTool is only offered to the model after tool_search has loaded it, like
// the tools of an MCP server.
type deferredTool struct{ tools.Tool }

func (deferredTool) Name() string        { return "late" }
func (deferredTool) Description() string { return "a tool that is loaded on demand" }
func (deferredTool) Parameters() tools.Schema {
	return tools.Schema{Type: "object", AdditionalProperties: false}
}
func (deferredTool) Safety() tools.Safety {
	return tools.Safety{SideEffect: tools.SideEffectRead, Permission: tools.PermissionAllow}
}
func (deferredTool) Run(context.Context, map[string]any) tools.Result {
	return tools.Result{Status: tools.StatusOK, Output: "ok"}
}
func (deferredTool) Deferred() bool { return true }

func TestRunGoesOnAfterToolSearch(t *testing.T) {
	t.Parallel()
	registry := tools.NewRegistry()
	registry.Register(deferredTool{})
	registry.Register(tools.NewToolSearchTool(registry))
	server := &historyServer{calls: []zeroruntime.ToolCall{
		{Name: tools.ToolSearchToolName, Arguments: `{"query":"select:late"}`},
		{Name: "late", Arguments: "{}"},
	}}
	result, err := agent.Run(context.Background(), "go", server.provider(t, Options{Model: "claude-opus-5-6"}), agent.Options{
		Registry: registry, DeferThreshold: 1, ReasoningEffort: "high",
	})
	if err != nil {
		t.Fatalf("run failed: %v", err)
	}
	if result.FinalAnswer != "done" {
		t.Errorf("answer = %q, want done", result.FinalAnswer)
	}
	if want := []int{200, 400, 200, 200}; !slices.Equal(server.statuses(), want) {
		t.Errorf("answers of the server = %v, want %v", server.statuses(), want)
	}
	if last := server.sent[len(server.sent)-1]; last.Replayed != 2 || last.Stale != 1 {
		t.Errorf("last request = %+v, want the old and the new thinking block", last)
	}
}

func TestConfiguredBetaIsKept(t *testing.T) {
	t.Parallel()
	const binding = "thinking-binding-controls-2026-08-01"
	for _, test := range []struct {
		options       Options
		before, after string
	}{
		{options: Options{}, after: binding},
		{options: Options{Beta: "one"}, before: "one", after: "one," + binding},
		{options: Options{CustomHeaders: map[string]string{" Anthropic-Beta ": " two, three "}}, before: "two, three", after: "two, three," + binding},
		{options: Options{Beta: "one", CustomHeaders: map[string]string{"anthropic-beta": "two"}}, before: "two", after: "two," + binding},
		{options: Options{CustomHeaders: map[string]string{"ANTHROPIC-BETA": binding + ",two"}}, before: binding + ",two", after: binding + ",two"},
	} {
		server := &historyServer{calls: lookFiveTimes()}
		test.options.Model = "claude-opus-5-6"
		if err := fiveSteps(server.provider(t, test.options), "high", loadTool); err != nil {
			t.Errorf("%+v: %v", test.options, err)
		}
		betas := []string{}
		for _, sent := range server.sent {
			betas = append(betas, sent.Beta)
		}
		if want := []string{test.before, test.before, test.before, test.before, test.after, test.after}; !slices.Equal(betas, want) {
			t.Errorf("beta headers = %q, want %q", betas, want)
		}
	}
}

func TestOnlyStaleThinkingIsDropped(t *testing.T) {
	t.Parallel()
	for _, test := range []struct {
		model   string
		status  int
		message string
	}{
		{model: "claude-opus-5-6", status: http.StatusBadRequest, message: "messages.1.content.0: Invalid `signature` in `thinking` block"},
		{model: "claude-opus-5-6", status: http.StatusBadRequest, message: "messages.1.content.0: `thinking` blocks in the latest assistant message cannot be modified."},
		{model: "MiniMax-M3", status: http.StatusBadRequest, message: "invalid thinking signature"},
		{model: "private-model", status: http.StatusForbidden, message: staleMessage},
	} {
		server := &historyServer{refuse: test.status, refuseMessage: test.message}
		provider := server.provider(t, Options{BaseURL: customURL, Model: test.model})
		if failure := ask(t, provider, "high"); !strings.Contains(failure, test.message) {
			t.Errorf("%s: error = %q, want %q", test.model, failure, test.message)
		}
		if len(server.sent) != 1 || server.sent[0].Beta != "" || strings.Contains(server.sent[0].Thinking, "block_binding") {
			t.Errorf("%s: requests = %+v, want one without the setting", test.model, server.sent)
		}
	}
}

// A setting that did not help is tried once per request and not kept: a server
// that does not know it would refuse every later request.
func TestRefusedDropIsNotKept(t *testing.T) {
	t.Parallel()
	for _, test := range []struct {
		name   string
		server *historyServer
		asked  []bool // which requests of the run had the setting
	}{
		{
			name:   "beta header removed on the way",
			server: &historyServer{calls: lookFiveTimes(), stripBeta: true},
			asked:  []bool{false, false, false, false, true},
		},
		{
			name:   "refused all the same",
			server: &historyServer{refuse: http.StatusBadRequest, refuseMessage: staleMessage},
			asked:  []bool{false, true},
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			provider := test.server.provider(t, Options{BaseURL: customURL, Model: "claude-opus-5-6"})
			if err := fiveSteps(provider, "high", loadTool); err == nil {
				t.Error("the run succeeded, want the error of the server")
			}
			asked := []bool{}
			for _, sent := range test.server.sent {
				asked = append(asked, strings.Contains(sent.Thinking, "block_binding"))
			}
			if !slices.Equal(asked, test.asked) {
				t.Errorf("requests with the setting = %v, want %v", asked, test.asked)
			}
			test.server.sent = nil
			ask(t, provider, "high")
			if first := test.server.sent[0]; first.Beta != "" || first.Thinking != `{"type":"adaptive"}` {
				t.Errorf("next request = %+v, want it without the setting", first)
			}
		})
	}
}

// A gateway can send a later conversation to a server that does not know the
// setting. That conversation does not need it when its history is unchanged.
func TestKeptDropIsTakenBackWhenRefused(t *testing.T) {
	t.Parallel()
	const kept = `{"type":"adaptive","block_binding":{"prefix_mismatch_behavior":"drop_block"}}`
	for name, change := range map[string]func(*historyServer){
		"setting not known": func(server *historyServer) { server.stripBeta = true },
		"beta not known":    func(server *historyServer) { server.unknownBeta = true },
	} {
		for effort, thinking := range map[string]string{"high": `{"type":"adaptive"}`, "": ""} {
			t.Run(name+", effort "+effort, func(t *testing.T) {
				t.Parallel()
				server := &historyServer{calls: lookFiveTimes()}
				provider := server.provider(t, Options{BaseURL: customURL, Model: "claude-opus-5-6"})
				if err := fiveSteps(provider, effort, loadTool); err != nil {
					t.Fatal(err)
				}
				change(server)
				server.sent = nil
				for range 2 {
					if failure := ask(t, provider, effort); failure != "" {
						t.Errorf("error = %q", failure)
					}
				}
				sent := []string{}
				for _, request := range server.sent {
					sent = append(sent, fmt.Sprint(request.Status, " ", request.Thinking))
				}
				if want := []string{"400 " + kept, "200 " + thinking, "200 " + thinking}; !slices.Equal(sent, want) {
					t.Errorf("requests = %q, want %q", sent, want)
				}
			})
		}
	}
}

// The setting needs a thinking type. A server that only knows the type with a
// budget accepts the setting, but refuses the type a request without an effort
// gets for it.
func TestKeptDropIsTakenBackWhenItsTypeIsRefused(t *testing.T) {
	t.Parallel()
	server := &historyServer{calls: lookFiveTimes(), budgetOnly: true}
	provider := server.provider(t, Options{BaseURL: customURL, Model: "claude-opus-5-6"})
	if err := fiveSteps(provider, "high", loadTool); err != nil {
		t.Fatal(err)
	}
	server.sent = nil
	for range 2 {
		if failure := ask(t, provider, ""); failure != "" {
			t.Errorf("error = %q", failure)
		}
	}
	if want := []int{400, 200, 200}; !slices.Equal(server.statuses(), want) {
		t.Errorf("answers = %v, want %v", server.statuses(), want)
	}
}

// A server that also refuses the output limit and the thinking type may name the
// changed history first.
func TestStaleThinkingIsCorrectedWithOtherProblems(t *testing.T) {
	t.Parallel()
	server := &historyServer{calls: lookFiveTimes()}
	provider := server.provider(t, Options{BaseURL: customURL, Model: "claude-opus-5-6", MaxTokens: 64_000, MaxTokensListed: true})
	if err := fiveSteps(provider, "high", func(request *zeroruntime.CompletionRequest) {
		loadTool(request)
		server.maxTokens, server.budgetOnly = 30_000, true
	}); err != nil {
		t.Error(err)
	}
	if want := []int{200, 200, 200, 400, 400, 400, 200, 400, 200}; !slices.Equal(server.statuses(), want) {
		t.Errorf("answers = %v, want %v", server.statuses(), want)
	}
	if last := server.sent[len(server.sent)-1]; last.MaxTokens != 28_096 || last.Thinking != `{"type":"enabled","budget_tokens":24000,"block_binding":{"prefix_mismatch_behavior":"drop_block"}}` {
		t.Errorf("last request = %+v, want all three corrections", last)
	}
}

// The error about stale thinking names the setting as well. It does not say that
// the server does not know it.
func TestStaleThinkingIsNotARefusedSetting(t *testing.T) {
	t.Parallel()
	server := &historyServer{calls: lookFiveTimes()}
	provider := server.provider(t, Options{Model: "claude-opus-5-6"})
	if err := fiveSteps(provider, "high", loadTool); err != nil {
		t.Fatal(err)
	}
	server.sent, server.refuse, server.refuseMessage = nil, http.StatusBadRequest, staleMessage
	if failure := ask(t, provider, "high"); !strings.Contains(failure, staleMessage) {
		t.Errorf("error = %q, want %q", failure, staleMessage)
	}
	if len(server.sent) != 1 {
		t.Errorf("requests = %+v, want one", server.sent)
	}
}

// One provider serves several conversations at a time.
func TestParallelRunsGoOnAfterTheirHistoryChanged(t *testing.T) {
	t.Parallel()
	server := &historyServer{calls: lookFiveTimes()}
	provider := server.provider(t, Options{Model: "claude-opus-5-6"})
	var group sync.WaitGroup
	for range 8 {
		group.Add(1)
		go func() {
			defer group.Done()
			if err := fiveSteps(provider, "high", loadTool); err != nil {
				t.Error(err)
			}
		}()
	}
	group.Wait()

	server.sent = nil
	if err := fiveSteps(provider, "high", loadTool); err != nil {
		t.Error(err)
	}
	if want := []int{200, 200, 200, 200, 200}; !slices.Equal(server.statuses(), want) {
		t.Errorf("answers in a later run = %v, want %v", server.statuses(), want)
	}
}
