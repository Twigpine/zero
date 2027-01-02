package providers

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/Twigpine/zero/internal/config"
	"github.com/Twigpine/zero/internal/modelregistry"
	"github.com/Twigpine/zero/internal/zeroruntime"
)

// None of these models is in the curated registry, so the overlay, which stays
// on for the rest of the process, does not change it for other tests.
const outputLimitModelList = `{
  "anthropic": {"models": {"claude-opus-4-8": {"limit": {"context": 1000000, "output": 128000}}}},
  "minimax": {"models": {"MiniMax-M3": {"limit": {"context": 1000000, "output": 131072}}}},
  "reseller": {"models": {
    "claude-opus-4-8": {"limit": {"context": 1000000, "output": 64000}},
    "MiniMax-M3": {"limit": {"context": 1000000, "output": 16384}}
  }}
}`

func useOutputLimitModelList(t *testing.T) {
	t.Helper()
	path := filepath.Join(t.TempDir(), "modelsdev.json")
	if err := os.WriteFile(path, []byte(outputLimitModelList), 0o644); err != nil {
		t.Fatal(err)
	}
	t.Setenv("ZERO_MODELS_CACHE_PATH", path)
	t.Setenv("ZERO_DISABLE_MODELS_FETCH", "")
	modelregistry.EnableModelsDevOverlay()
}

func TestOutputLimitOfModelsOutsideTheRegistry(t *testing.T) {
	useOutputLimitModelList(t)

	official := config.ProviderProfile{ProviderKind: config.ProviderKindAnthropic, BaseURL: config.AnthropicBaseURL}
	proxy := config.ProviderProfile{ProviderKind: config.ProviderKindAnthropicCompat, BaseURL: "https://proxy.example/v1", CatalogID: "anthropic"}
	minimax := config.ProviderProfile{ProviderKind: config.ProviderKindAnthropicCompat, CatalogID: "minimax"}
	minimaxProxy := minimax
	minimaxProxy.BaseURL = "https://proxy.example/v1"

	for _, test := range []struct {
		name    string
		profile config.ProviderProfile
		model   string
		effort  string
		want    float64
		budget  float64
	}{
		{name: "listed", profile: official, model: "claude-opus-4-8", want: 128_000},
		{name: "listed with effort", profile: official, model: "claude-opus-4-8", effort: "high", want: 128_000},
		{name: "not listed", profile: official, model: "claude-opus-9", want: 32_000},
		{name: "in the registry", profile: official, model: "claude-opus-5-5", want: 128_000},
		{name: "in the registry behind a proxy", profile: proxy, model: "claude-opus-5-5", want: 32_000},
		{name: "listed behind a proxy", profile: proxy, model: "claude-opus-4-8", want: 32_000},
		{name: "not listed behind a proxy", profile: proxy, model: "private-model", want: 4_096},
		{name: "of another vendor behind a proxy", profile: proxy, model: "gemini-3.8-flash", want: 4_096},
		{name: "effort raises an unknown limit", profile: proxy, model: "private-model", effort: "high", want: 28_096, budget: 24_000},
		{name: "catalog provider", profile: minimax, model: "MiniMax-M3", want: 131_072},
		{name: "catalog provider behind a proxy", profile: minimaxProxy, model: "MiniMax-M3", want: 16_384},
	} {
		t.Run(test.name, func(t *testing.T) {
			test.profile.Model = test.model
			body := requestBody(t, test.profile, test.effort)
			if body["max_tokens"] != test.want {
				t.Errorf("max_tokens = %v, want %v", body["max_tokens"], test.want)
			}
			thinking, _ := body["thinking"].(map[string]any)
			if got, _ := thinking["budget_tokens"].(float64); got != test.budget {
				t.Errorf("thinking budget = %v, want %v", got, test.budget)
			}
		})
	}
}

// The server behind a URL can allow less than the list says, for example a
// self-hosted model with a smaller window. A model that worked with the small
// limit must keep working there.
func TestRefusedOutputLimitIsLowered(t *testing.T) {
	useOutputLimitModelList(t)

	official := config.ProviderProfile{ProviderKind: config.ProviderKindAnthropic, BaseURL: config.AnthropicBaseURL}
	proxy := config.ProviderProfile{ProviderKind: config.ProviderKindAnthropicCompat, BaseURL: "https://proxy.example/v1"}

	for _, test := range []struct {
		name    string
		profile config.ProviderProfile
		model   string
		effort  string
		allowed int
		status  int
		want    []int
		wantErr bool
	}{
		{name: "in the registry behind a proxy", profile: proxy, model: "claude-opus-5-5", allowed: 8_192, status: 400, want: []int{32_000, 4_096}},
		{name: "listed", profile: proxy, model: "claude-opus-4-8", allowed: 8_192, status: 400, want: []int{32_000, 4_096}},
		{name: "not enough balance", profile: proxy, model: "claude-opus-4-8", allowed: 8_192, status: 402, want: []int{32_000, 4_096}},
		{name: "room for thinking", profile: proxy, model: "claude-opus-4-8", effort: "high", allowed: 30_000, status: 400, want: []int{32_000, 28_096}},
		{name: "default of the official endpoint", profile: official, model: "claude-opus-9", allowed: 8_192, status: 400, want: []int{32_000, 4_096}},
		{name: "small limit refused too", profile: proxy, model: "claude-opus-4-8", allowed: 1_024, status: 400, want: []int{32_000, 4_096}, wantErr: true},
		{name: "refused for another reason", profile: proxy, model: "claude-opus-4-8", allowed: 8_192, status: 403, want: []int{32_000}, wantErr: true},
		{name: "limit already small", profile: proxy, model: "private-model", allowed: 1_024, status: 400, want: []int{4_096}, wantErr: true},
		{name: "in the registry", profile: official, model: "claude-sonnet-4.5", allowed: 8_192, status: 400, want: []int{64_000}, wantErr: true},
	} {
		t.Run(test.name, func(t *testing.T) {
			transport := &limitedOutputTransport{allowed: test.allowed, status: test.status}
			test.profile.Name, test.profile.APIKey, test.profile.Model = "test", "test-key", test.model
			provider, err := New(test.profile, Options{HTTPClient: &http.Client{Transport: transport}})
			if err != nil {
				t.Fatalf("New() error = %v", err)
			}
			stream, err := provider.StreamCompletion(context.Background(), zeroruntime.CompletionRequest{
				Messages:        []zeroruntime.Message{{Role: zeroruntime.MessageRoleUser, Content: "hello"}},
				ReasoningEffort: test.effort,
			})
			if err != nil {
				t.Fatalf("StreamCompletion() error = %v", err)
			}
			failure := ""
			for event := range stream {
				if event.Type == zeroruntime.StreamEventError {
					failure = event.Error
				}
			}
			if !slices.Equal(transport.requested, test.want) {
				t.Errorf("requested limits = %v, want %v", transport.requested, test.want)
			}
			if (failure != "") != test.wantErr {
				t.Errorf("error = %q, want an error: %v", failure, test.wantErr)
			}
		})
	}
}

// limitedOutputTransport refuses every request for more output than allowed.
type limitedOutputTransport struct {
	allowed, status int
	requested       []int
}

func (transport *limitedOutputTransport) RoundTrip(request *http.Request) (*http.Response, error) {
	var body struct {
		MaxTokens int `json:"max_tokens"`
	}
	if err := json.NewDecoder(request.Body).Decode(&body); err != nil {
		return nil, err
	}
	transport.requested = append(transport.requested, body.MaxTokens)
	status, reply := http.StatusOK, "data: {\"type\":\"message_stop\"}\n\n"
	if body.MaxTokens > transport.allowed {
		status, reply = transport.status, `{"error":{"message":"too much output requested"}}`
	}
	return &http.Response{StatusCode: status, Header: http.Header{}, Body: io.NopCloser(strings.NewReader(reply)), Request: request}, nil
}

// A gateway decides how its models are called.
func TestGatewayGetsTheModelNameAsWritten(t *testing.T) {
	for _, model := range []string{"claude-opus-5-5", "claude-opus-5.5", "claude-haiku-4.5", "gemini-2.5-pro", "gemini-3.8-flash"} {
		body := requestBody(t, config.ProviderProfile{
			ProviderKind: config.ProviderKindOpenAICompatible,
			BaseURL:      "https://proxy.example/v1",
			Model:        model,
		}, "")
		if body["model"] != model {
			t.Errorf("%s is sent as %v", model, body["model"])
		}
	}
	for model, want := range map[string]string{
		"claude-opus-5-5": "claude-opus-5-5", "claude-opus-5.5": "claude-opus-5.5", "Claude-Haiku-5.5": "Claude-Haiku-5.5", "sonnet-5.6": "sonnet-5.6",
		"claude-sonnet-4.5": "claude-sonnet-4-5-20250929", // that is how Zero calls it, not the user
		"gemini-3.8-flash":  "gemini-3.8-flash", "gemini-pro": "gemini-pro", "gpt-6.2-sol": "gpt-6.2-sol",
	} {
		body := requestBody(t, config.ProviderProfile{ProviderKind: config.ProviderKindAnthropicCompat, BaseURL: "https://proxy.example", Model: model}, "")
		if body["model"] != want {
			t.Errorf("Messages API: %s is sent as %v", model, body["model"])
		}
	}
	official := requestBody(t, config.ProviderProfile{ProviderKind: config.ProviderKindAnthropic, Model: "claude-opus-5.5"}, "")
	if official["model"] != "claude-opus-5-5" {
		t.Errorf("the vendor's own endpoint gets %v", official["model"])
	}
}

// These APIs apply the model's own output limit when the request has none, so a
// model whose limit is not known must not get a guess.
func TestUnknownOutputLimitIsLeftOutWhereTheAPIAllowsIt(t *testing.T) {
	gemini := requestBody(t, config.ProviderProfile{ProviderKind: config.ProviderKindGoogle, Model: "gemini-3.6-flash"}, "high")
	generation, _ := gemini["generationConfig"].(map[string]any)
	if limit, ok := generation["maxOutputTokens"]; ok {
		t.Errorf("maxOutputTokens = %v, want it left out", limit)
	}
	if generation["thinkingConfig"] == nil {
		t.Errorf("generationConfig = %v, want the thinking level kept", generation)
	}

	compatible := requestBody(t, config.ProviderProfile{
		ProviderKind: config.ProviderKindOpenAICompatible,
		BaseURL:      "https://proxy.example/v1",
		Model:        "claude-opus-5-5",
	}, "")
	for _, field := range []string{"max_tokens", "max_completion_tokens"} {
		if limit, ok := compatible[field]; ok {
			t.Errorf("%s = %v, want it left out", field, limit)
		}
	}
}

func requestBody(t *testing.T, profile config.ProviderProfile, effort string) map[string]any {
	t.Helper()
	transport := &captureTransport{responseBody: "data: {}\n\n"}
	profile.Name, profile.APIKey = "test", "test-key"
	provider, err := New(profile, Options{HTTPClient: &http.Client{Transport: transport}})
	if err != nil {
		t.Fatalf("New() error = %v", err)
	}
	stream, err := provider.StreamCompletion(context.Background(), zeroruntime.CompletionRequest{
		Messages:        []zeroruntime.Message{{Role: zeroruntime.MessageRoleUser, Content: "hello"}},
		ReasoningEffort: effort,
	})
	if err != nil {
		t.Fatalf("StreamCompletion() error = %v", err)
	}
	for range stream {
	}
	var body map[string]any
	if err := json.NewDecoder(transport.body()).Decode(&body); err != nil {
		t.Fatalf("decode request body: %v", err)
	}
	return body
}
