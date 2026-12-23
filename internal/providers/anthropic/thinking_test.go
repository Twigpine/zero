package anthropic

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/Twigpine/zero/internal/zeroruntime"
)

const customURL = "https://proxy.example"

// sentRequest is the part of a request that depends on the reasoning effort.
type sentRequest struct {
	Thinking     string // thinking.type
	Budget       int
	Effort       string
	MaxOutTokens int
}

// thinkingServer records every request and answers with the status and message
// that refuse returns, or with an empty reply when the message is "".
type thinkingServer struct {
	refuse func(sentRequest) (int, string)

	mu   sync.Mutex
	sent []sentRequest
}

func (server *thinkingServer) RoundTrip(request *http.Request) (*http.Response, error) {
	var body struct {
		MaxTokens int `json:"max_tokens"`
		Thinking  struct {
			Type   string `json:"type"`
			Budget int    `json:"budget_tokens"`
		} `json:"thinking"`
		OutputConfig struct {
			Effort string `json:"effort"`
		} `json:"output_config"`
	}
	if err := json.NewDecoder(request.Body).Decode(&body); err != nil {
		return nil, err
	}
	sent := sentRequest{Thinking: body.Thinking.Type, Budget: body.Thinking.Budget, Effort: body.OutputConfig.Effort, MaxOutTokens: body.MaxTokens}
	server.mu.Lock()
	server.sent = append(server.sent, sent)
	server.mu.Unlock()

	status, reply := http.StatusOK, "data: {\"type\":\"message_stop\"}\n\n"
	if server.refuse != nil {
		if code, message := server.refuse(sent); message != "" {
			encoded, err := json.Marshal(map[string]any{"error": map[string]string{"type": "invalid_request_error", "message": message}})
			if err != nil {
				return nil, err
			}
			status, reply = code, string(encoded)
		}
	}
	return &http.Response{StatusCode: status, Header: http.Header{}, Body: io.NopCloser(strings.NewReader(reply)), Request: request}, nil
}

func (server *thinkingServer) provider(t *testing.T, options Options) *Provider {
	t.Helper()
	options.APIKey, options.HTTPClient = "test-key", &http.Client{Transport: server}
	provider, err := New(options)
	if err != nil {
		t.Fatalf("New() error = %v", err)
	}
	return provider
}

// ask sends one request and returns the error the user sees.
func ask(t *testing.T, provider *Provider, effort string) string {
	t.Helper()
	request := validRequest()
	request.ReasoningEffort = effort
	stream, err := provider.StreamCompletion(context.Background(), request)
	if err != nil {
		t.Errorf("StreamCompletion() error = %v", err)
		return ""
	}
	failure := ""
	for event := range stream {
		if event.Type == zeroruntime.StreamEventError {
			failure = event.Error
		}
	}
	return failure
}

func TestEffortIsSentTheWayTheModelAcceptsIt(t *testing.T) {
	t.Parallel()
	adaptive := func(effort string, maxTokens int) sentRequest {
		return sentRequest{Thinking: "adaptive", Effort: effort, MaxOutTokens: maxTokens}
	}
	budget := func(tokens, maxTokens int) sentRequest {
		return sentRequest{Thinking: "enabled", Budget: tokens, MaxOutTokens: maxTokens}
	}
	none := func(maxTokens int) sentRequest { return sentRequest{MaxOutTokens: maxTokens} }

	// No limit is configured, so the official endpoint gets 32000 and another one
	// 4096, raised to leave room for the thinking.
	for _, test := range []struct {
		baseURL string
		models  []string
		want    map[string]sentRequest
	}{
		{
			models: []string{
				"claude-opus-4-7", "claude-opus-5", "claude-opus-5-5", "claude-haiku-5-5", "claude-fable-5-1",
				"claude-sonnet-5-20270101", "CLAUDE-OPUS-5-5", "anthropic/claude-sonnet-5.5:thinking",
				"us.anthropic.claude-opus-5-5-v1:0", "claude-opus-5@default", "claude-4.7-opus", "claude-opus-4-10",
				"claude-opus-9", "claude-opus-latest", "next-model",
			},
			want: map[string]sentRequest{
				"": none(32_000), "none": none(32_000), "unheard-of": none(32_000),
				"minimal": adaptive("low", 32_000), "low": adaptive("low", 32_000), "medium": adaptive("medium", 32_000),
				" High ": adaptive("high", 32_000), "xhigh": adaptive("xhigh", 32_000),
				"max": adaptive("max", 32_000), "ultra": adaptive("max", 32_000),
			},
		},
		{
			// Accepts both, has max but not xhigh.
			models: []string{"claude-opus-4-6", "claude-sonnet-4.6", "anthropic.claude-opus-4-6-v1", "claude-mythos-preview"},
			want: map[string]sentRequest{
				"": none(32_000), "high": adaptive("high", 32_000), "xhigh": adaptive("high", 32_000), "max": adaptive("max", 32_000),
			},
		},
		{
			models: []string{
				"claude-opus-4-5", "claude-opus-4-5-20251101", "claude-haiku-4.5", "claude-sonnet-4-5@20250929",
				"us.anthropic.claude-sonnet-4-5-20250929-v1:0", "claude-4.5-sonnet", "claude-opus-4-1-20250805",
				"claude-sonnet-4-20250514", "claude-4-opus", "claude-3-7-sonnet-latest", "claude-opus4-5",
			},
			want: map[string]sentRequest{
				"": none(32_000), "none": none(32_000),
				"minimal": budget(1_024, 32_000), "low": budget(4_096, 32_000), "medium": budget(10_000, 32_000),
				"high": budget(24_000, 32_000), "xhigh": budget(24_000, 32_000), "max": budget(24_000, 32_000),
			},
		},
		{
			baseURL: customURL,
			models:  []string{"claude-opus-5-5", "anthropic/claude-sonnet-5"},
			want: map[string]sentRequest{
				"": none(4_096), "minimal": adaptive("low", 5_120), "high": adaptive("high", 28_096), "max": adaptive("max", 28_096),
			},
		},
		{
			// Models of other vendors keep the request they have always had.
			baseURL: customURL,
			models:  []string{"MiniMax-M3", "private-model"},
			want: map[string]sentRequest{
				"": none(4_096), "minimal": budget(1_024, 5_120), "low": budget(4_096, 8_192), "medium": budget(10_000, 14_096),
				"high": budget(24_000, 28_096), "xhigh": none(4_096), "max": none(4_096),
			},
		},
	} {
		for _, model := range test.models {
			for effort, want := range test.want {
				server := &thinkingServer{}
				if failure := ask(t, server.provider(t, Options{BaseURL: test.baseURL, Model: model}), effort); failure != "" {
					t.Errorf("%s with effort %q failed: %s", model, effort, failure)
				}
				if !slices.Equal(server.sent, []sentRequest{want}) {
					t.Errorf("%s with effort %q sent %+v, want %+v", model, effort, server.sent, want)
				}
			}
		}
	}
}

func TestRefusedThinkingTypeIsCorrectedOnce(t *testing.T) {
	t.Parallel()
	adaptiveOnly := func(sent sentRequest) (int, string) {
		if sent.Thinking == "enabled" {
			return http.StatusBadRequest, `"thinking.type.enabled" is not supported for this model. Use "thinking.type.adaptive" and "output_config.effort" to control thinking behavior.`
		}
		return 0, ""
	}
	budgetOnly := func(sent sentRequest) (int, string) {
		if sent.Thinking == "adaptive" {
			return http.StatusBadRequest, "adaptive thinking is not supported on this model"
		}
		return 0, ""
	}
	refuseAll := func(status int, message string) func(sentRequest) (int, string) {
		return func(sentRequest) (int, string) { return status, message }
	}

	for _, test := range []struct {
		name    string
		options Options
		effort  string
		refuse  func(sentRequest) (int, string)
		first   []string // thinking types sent for the first request
		second  []string // and for the next one
		last    sentRequest
		failure string
	}{
		{
			name:    "current model behind an alias",
			options: Options{BaseURL: customURL, Model: "team-default"}, effort: "high", refuse: adaptiveOnly,
			first: []string{"enabled", "adaptive"}, second: []string{"adaptive"},
			last: sentRequest{Thinking: "adaptive", Effort: "high", MaxOutTokens: 28_096},
		},
		{
			name:    "old model behind an alias",
			options: Options{Model: "team-default"}, effort: "high", refuse: budgetOnly,
			first: []string{"adaptive", "enabled"}, second: []string{"enabled"},
			last: sentRequest{Thinking: "enabled", Budget: 24_000, MaxOutTokens: 32_000},
		},
		{
			name:    "endpoint that only knows the budget",
			options: Options{BaseURL: customURL, Model: "claude-opus-5-5"}, effort: "max", refuse: budgetOnly,
			first: []string{"adaptive", "enabled"}, second: []string{"enabled"},
			last: sentRequest{Thinking: "enabled", Budget: 24_000, MaxOutTokens: 28_096},
		},
		{
			name:    "old model that refuses the effort first",
			options: Options{BaseURL: customURL, Model: "claude-latest"}, effort: "high",
			refuse: func(sent sentRequest) (int, string) {
				if sent.Effort != "" {
					return http.StatusBadRequest, "This model does not support the effort parameter."
				}
				return 0, ""
			},
			first: []string{"adaptive", "enabled"}, second: []string{"enabled"},
			last: sentRequest{Thinking: "enabled", Budget: 24_000, MaxOutTokens: 28_096},
		},
		{
			name:    "endpoint without output_config",
			options: Options{BaseURL: customURL, Model: "claude-opus-4-6"}, effort: "high",
			refuse: func(sent sentRequest) (int, string) {
				if sent.Effort != "" {
					return http.StatusBadRequest, "output_config.effort: Extra inputs are not permitted"
				}
				return 0, ""
			},
			first: []string{"adaptive", "enabled"}, second: []string{"enabled"},
			last: sentRequest{Thinking: "enabled", Budget: 24_000, MaxOutTokens: 28_096},
		},
		{
			name:    "level refused",
			options: Options{BaseURL: customURL, Model: "claude-latest"}, effort: "xhigh",
			refuse: refuseAll(http.StatusBadRequest, "output_config.effort: Input should be 'low', 'medium', 'high' or 'max'"),
			first:  []string{"adaptive"}, second: []string{"adaptive"},
			last:    sentRequest{Thinking: "adaptive", Effort: "xhigh", MaxOutTokens: 28_096},
			failure: "Input should be",
		},
		{
			name:    "limit refused as well",
			options: Options{BaseURL: customURL, Model: "team-default", MaxTokens: 32_000, MaxTokensListed: true}, effort: "high",
			refuse: func(sent sentRequest) (int, string) {
				if status, message := adaptiveOnly(sent); message != "" {
					return status, message
				}
				if sent.MaxOutTokens > 30_000 {
					return http.StatusBadRequest, "max_tokens is too large"
				}
				return 0, ""
			},
			first: []string{"enabled", "adaptive", "adaptive"}, second: []string{"adaptive", "adaptive"},
			last: sentRequest{Thinking: "adaptive", Effort: "high", MaxOutTokens: 28_096},
		},
		{
			name:    "limit refused first",
			options: Options{BaseURL: customURL, Model: "team-default", MaxTokens: 32_000, MaxTokensListed: true}, effort: "high",
			refuse: func(sent sentRequest) (int, string) {
				if sent.MaxOutTokens > 30_000 {
					return http.StatusBadRequest, "max_tokens is too large"
				}
				return adaptiveOnly(sent)
			},
			first: []string{"enabled", "enabled", "adaptive"}, second: []string{"adaptive", "adaptive"},
			last: sentRequest{Thinking: "adaptive", Effort: "high", MaxOutTokens: 28_096},
		},
		{
			name:    "old model behind an alias, highest level",
			options: Options{Model: "team-default"}, effort: "max", refuse: budgetOnly,
			first: []string{"adaptive", "enabled"}, second: []string{"enabled"},
			last: sentRequest{Thinking: "enabled", Budget: 24_000, MaxOutTokens: 32_000},
		},
		{
			name:    "both types refused",
			options: Options{BaseURL: customURL, Model: "claude-opus-5-5"}, effort: "high",
			refuse: refuseAll(http.StatusBadRequest, "thinking.type is not supported here"),
			first:  []string{"adaptive", "enabled"}, second: []string{"enabled", "adaptive"},
			last:    sentRequest{Thinking: "adaptive", Effort: "high", MaxOutTokens: 28_096},
			failure: "thinking.type is not supported here",
		},
		{
			name:    "other thinking error",
			options: Options{BaseURL: customURL, Model: "claude-opus-5-5"}, effort: "high",
			refuse: refuseAll(http.StatusBadRequest, "messages.1.content.0: `thinking` blocks in the latest assistant message cannot be modified."),
			first:  []string{"adaptive"}, second: []string{"adaptive"},
			last:    sentRequest{Thinking: "adaptive", Effort: "high", MaxOutTokens: 28_096},
			failure: "cannot be modified",
		},
		{
			name:    "other status",
			options: Options{BaseURL: customURL, Model: "claude-opus-5-5"}, effort: "high",
			refuse: refuseAll(http.StatusForbidden, "adaptive thinking is not in your plan"),
			first:  []string{"adaptive"}, second: []string{"adaptive"},
			last:    sentRequest{Thinking: "adaptive", Effort: "high", MaxOutTokens: 28_096},
			failure: "not in your plan",
		},
		{
			name:    "no effort",
			options: Options{BaseURL: customURL, Model: "claude-opus-5-5"},
			refuse:  refuseAll(http.StatusBadRequest, "thinking.type is not supported here"),
			first:   []string{""}, second: []string{""},
			last:    sentRequest{MaxOutTokens: 4_096},
			failure: "thinking.type is not supported here",
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			server := &thinkingServer{refuse: test.refuse}
			provider := server.provider(t, test.options)
			for _, want := range [][]string{test.first, test.second} {
				server.sent = nil
				failure := ask(t, provider, test.effort)
				if (failure != "") != (test.failure != "") || !strings.Contains(failure, test.failure) {
					t.Errorf("error = %q, want %q", failure, test.failure)
				}
				types := []string{}
				for _, sent := range server.sent {
					types = append(types, sent.Thinking)
				}
				if !slices.Equal(types, want) {
					t.Errorf("thinking types sent = %q, want %q", types, want)
				}
			}
			if last := server.sent[len(server.sent)-1]; last != test.last {
				t.Errorf("last request = %+v, want %+v", last, test.last)
			}
		})
	}
}

// One provider serves several requests at a time, for example when a tool asks
// the model while the main request runs.
func TestParallelRequestsLearnTheThinkingType(t *testing.T) {
	t.Parallel()
	server := &thinkingServer{refuse: func(sent sentRequest) (int, string) {
		if sent.Thinking == "enabled" {
			return http.StatusBadRequest, `"thinking.type.enabled" is not supported for this model.`
		}
		return 0, ""
	}}
	provider := server.provider(t, Options{BaseURL: customURL, Model: "team-default"})

	var group sync.WaitGroup
	for range 8 {
		group.Add(1)
		go func() {
			defer group.Done()
			if failure := ask(t, provider, "high"); failure != "" {
				t.Errorf("parallel request failed: %s", failure)
			}
		}()
	}
	group.Wait()

	server.sent = nil
	if failure := ask(t, provider, "high"); failure != "" || len(server.sent) != 1 {
		t.Errorf("later request took %d tries, error %q, want one try", len(server.sent), failure)
	}
}
