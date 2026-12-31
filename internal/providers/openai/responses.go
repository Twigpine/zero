package openai

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"

	"github.com/Twigpine/zero/internal/providers/providerio"
	"github.com/Twigpine/zero/internal/zeroruntime"
)

// responsesClient sends Responses API requests and reads the answers. The ChatGPT
// login (CodexProvider) and API keys (ResponsesProvider) share it. inner supplies the
// endpoint, the credentials and the timeouts.
type responsesClient struct {
	inner *Provider
	// apiKey is set for the public API. The zero value is the ChatGPT login.
	apiKey bool
}

// ResponsesProvider streams completions from the public Responses API.
type ResponsesProvider struct {
	responsesClient
}

// NewResponsesProvider creates a provider for `{BaseURL}/responses`.
func NewResponsesProvider(options Options) (*ResponsesProvider, error) {
	baseURL := strings.TrimRight(strings.TrimSpace(options.BaseURL), "/")
	if baseURL == "" {
		baseURL = defaultBaseURL
	}
	options.Endpoint = baseURL + "/responses"
	inner, err := New(options)
	if err != nil {
		return nil, err
	}
	return &ResponsesProvider{responsesClient{inner: inner, apiKey: true}}, nil
}

// NeedsResponses reports whether an OpenAI model has to be used through the Responses
// API. From GPT-5.4 on, Chat Completions has no tool calls while the model reasons, and
// some of these models have no tool calls there at all. Zero always sends tools. The codex
// and pro models were never available there. A name that is not known here is more likely
// to be a new model than an old one.
func NeedsResponses(model string) bool {
	// A fine-tuned model is named "ft:<model>:<organization>:<name>:<id>".
	model, _, _ = strings.Cut(strings.TrimPrefix(strings.ToLower(strings.TrimSpace(model)), "ft:"), ":")
	for _, family := range []string{"o1", "o3", "o4", "chatgpt-4"} {
		if strings.HasPrefix(model, family) {
			return false
		}
	}
	version, ok := strings.CutPrefix(model, "gpt-")
	if !ok || strings.Contains(version, "-codex") || strings.Contains(version+"-", "-pro-") {
		return true
	}
	var major, minor int
	if n, _ := fmt.Sscanf(version, "%d.%d", &major, &minor); n == 0 {
		return true
	}
	return major > 5 || major == 5 && minor >= 4
}

// StreamCompletion sends one streaming Responses request.
func (p *responsesClient) StreamCompletion(ctx context.Context, request zeroruntime.CompletionRequest) (<-chan zeroruntime.StreamEvent, error) {
	responsesReq, err := p.buildResponsesRequest(request)
	if err != nil {
		return nil, fmt.Errorf("encode %s request: %w", p.name(), err)
	}
	body, err := json.Marshal(responsesReq)
	if err != nil {
		return nil, fmt.Errorf("encode %s request: %w", p.name(), err)
	}
	events := make(chan zeroruntime.StreamEvent, 16)
	go func() {
		defer close(events)
		providerio.RetryRefused(ctx, events, func(ctx context.Context) *zeroruntime.StreamEvent {
			return p.streamResponses(ctx, body, events)
		})
	}()
	return events, nil
}

// name is what error messages call the provider.
func (p *responsesClient) name() string {
	if p.apiKey {
		return "openai"
	}
	return "codex"
}

// replaySource names who can read the reasoning of this client's responses.
func (p *responsesClient) replaySource() string {
	if p.apiKey {
		return apiKeyReplaySource
	}
	return loginReplaySource
}

// functionTool describes a tool the way Chat Completions requests do. Without strict set
// to false, the API would hold the model to schemas that were not written for that.
func functionTool(tool zeroruntime.ToolDefinition) responsesTool {
	strict := false
	return responsesTool{
		Type:        string(zeroruntime.ToolDefinitionFunction),
		Name:        tool.Name,
		Description: tool.Description,
		Parameters:  normalizeToolParameters(tool.Parameters),
		Strict:      &strict,
	}
}

// usePublicFields leaves out what the login needs and an API key does not, or may not
// use.
func (p *responsesClient) usePublicFields(req *responsesRequest) {
	// Encrypted reasoning is returned without asking when nothing is stored.
	req.Include = nil
	// Parallel calls are the default.
	req.ParallelToolCalls = false
	if p.inner.disablePromptCacheKey {
		req.PromptCacheKey = ""
	}
	if req.Reasoning != nil {
		// Summaries can need a verified organization.
		req.Reasoning.Summary = ""
	}
	// After a change of the model during a run, a call can come from another provider.
	for index := range req.Input {
		item := &req.Input[index]
		if item.Type != "reasoning" && !strings.HasPrefix(item.ID, "fc_") {
			// Only an id of this API is worth sending. The call_id is what connects a
			// call to its result.
			item.ID = ""
		}
		if item.Type == "function_call" && item.Arguments == "" {
			// The field is required.
			item.Arguments = "{}"
		}
	}
}
