package providers

import (
	"net/http"
	"testing"

	"github.com/Twigpine/zero/internal/config"
	"github.com/Twigpine/zero/internal/zeroruntime"
)

func TestOpenAIProfileChoosesTheAPI(t *testing.T) {
	const (
		official  = "https://api.openai.com/v1"
		chat      = "https://api.openai.com/v1/chat/completions"
		responses = "https://api.openai.com/v1/responses"
	)
	for _, tc := range []struct {
		name    string
		kind    config.ProviderKind
		baseURL string
		model   string
		format  string
		env     string
		want    string
	}{
		{name: "older model", model: "gpt-4.1", want: chat},
		{name: "older model after setup", model: "gpt-4.1", format: "chat-completions", want: chat},
		{name: "current model", model: "gpt-6-luna", want: responses},
		{name: "current model after setup", model: "gpt-6-luna", format: "chat-completions", want: responses},
		{name: "no base URL", baseURL: "none", model: "gpt-6-luna", want: responses},
		{name: "base URL with a slash", baseURL: official + "/", model: "gpt-6-luna", want: responses},
		{name: "format chosen", model: "gpt-4.1", format: " Responses ", want: responses},
		{name: "switched on", model: "gpt-4.1", env: "1", want: responses},
		{name: "switched off", model: "gpt-6-luna", format: "responses", env: "0", want: chat},
		{name: "switched off by name", model: "gpt-6-luna", env: "OFF", want: chat},

		{name: "compatible", kind: config.ProviderKindOpenAICompatible, baseURL: "https://gateway.example/v1", model: "gpt-6-luna", format: "responses", env: "1", want: "https://gateway.example/v1/chat/completions"},
		{name: "compatible kind on the official address", kind: config.ProviderKindOpenAICompatible, model: "gpt-6-luna", format: "responses", env: "1", want: chat},
		{name: "other host", baseURL: "https://api.openai.com.example/v1", model: "gpt-6-luna", format: "responses", env: "1", want: "https://api.openai.com.example/v1/chat/completions"},
		{name: "other port", baseURL: "https://api.openai.com:8443/v1", model: "gpt-6-luna", env: "1", want: "https://api.openai.com:8443/v1/chat/completions"},
		{name: "plain http", baseURL: "http://api.openai.com/v1", model: "gpt-6-luna", env: "1", want: "http://api.openai.com/v1/chat/completions"},
		{name: "other path", baseURL: official + "/proxy", model: "gpt-6-luna", env: "1", want: official + "/proxy/chat/completions"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv(openaiResponsesEnv, tc.env)
			profile := config.ProviderProfile{Name: "test", ProviderKind: tc.kind, BaseURL: tc.baseURL, APIKey: "sk-test", Model: tc.model, APIFormat: tc.format}
			if profile.ProviderKind == "" {
				profile.ProviderKind = config.ProviderKindOpenAI
			}
			switch profile.BaseURL {
			case "":
				profile.BaseURL = official
			case "none":
				profile.BaseURL = ""
			}
			transport := &captureTransport{}
			provider, err := New(profile, Options{HTTPClient: &http.Client{Transport: transport}})
			if err != nil {
				t.Fatal(err)
			}
			stream, err := provider.StreamCompletion(t.Context(), zeroruntime.CompletionRequest{
				Messages: []zeroruntime.Message{{Role: zeroruntime.MessageRoleUser, Content: "hello"}},
			})
			if err != nil {
				t.Fatal(err)
			}
			drainStream(t, stream)
			if got := transport.request.URL.String(); got != tc.want {
				t.Errorf("request went to %s, want %s", got, tc.want)
			}
		})
	}
}

// The prewarm session was written for Chat Completions. A profile on the Responses API
// keeps the default session instead of failing.
func TestResponsesProfileHasNoChatTurnSession(t *testing.T) {
	t.Setenv(openaiResponsesEnv, "")
	t.Setenv(openaiTurnSessionEnv, "1")
	for model, want := range map[string]bool{"gpt-4.1": true, "gpt-6-luna": false} {
		profile := config.ProviderProfile{Name: "openai", ProviderKind: config.ProviderKindOpenAI, APIKey: "sk-test", Model: model}
		provider, err := New(profile, Options{})
		if err != nil {
			t.Fatal(err)
		}
		if _, got := OptimizedTurnSessions(profile, provider, Options{}); got != want {
			t.Errorf("%s: optimized turn session = %v, want %v", model, got, want)
		}
	}
}
