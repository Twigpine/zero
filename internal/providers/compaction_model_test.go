package providers

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"testing"

	"github.com/Twigpine/zero/internal/config"
	"github.com/Twigpine/zero/internal/modelregistry"
	"github.com/Twigpine/zero/internal/zeroruntime"
)

func TestCompactionModelIDResolutionOrder(t *testing.T) {
	anthropic := config.ProviderProfile{
		Name:         "anthropic",
		ProviderKind: config.ProviderKindAnthropic,
		Model:        "claude-sonnet-4.5",
	}

	t.Setenv(config.CompactionModelEnv, "my-env-model")
	if got := CompactionModelID(anthropic, "my-config-model"); got != "my-env-model" {
		t.Fatalf("env must win, got %q", got)
	}

	t.Setenv(config.CompactionModelEnv, "main")
	if got := CompactionModelID(anthropic, "my-config-model"); got != "" {
		t.Fatalf("env 'main' must force the main model, got %q", got)
	}

	t.Setenv(config.CompactionModelEnv, "")
	if got := CompactionModelID(anthropic, "my-config-model"); got != "my-config-model" {
		t.Fatalf("config preference must apply when env unset, got %q", got)
	}
	if got := CompactionModelID(anthropic, "main"); got != "" {
		t.Fatalf("config 'main' must force the main model, got %q", got)
	}
}

func TestCompactionModelIDCuratedDefaults(t *testing.T) {
	t.Setenv(config.CompactionModelEnv, "")

	anthropic := config.ProviderProfile{Name: "anthropic", ProviderKind: config.ProviderKindAnthropic, Model: "claude-sonnet-4.5"}
	if got := CompactionModelID(anthropic, ""); got != "claude-haiku-5-5" {
		t.Fatalf("anthropic default = %q, want claude-haiku-5-5", got)
	}

	registry, err := modelregistry.DefaultRegistry()
	if err != nil {
		t.Fatal(err)
	}
	for _, model := range []string{defaultAnthropicCompactionModel, defaultGoogleCompactionModel} {
		if entry, _ := registry.Get(model); entry.Status != modelregistry.ModelStatusActive {
			t.Errorf("%s has status %q", model, entry.Status)
		}
	}

	google := config.ProviderProfile{Name: "google", ProviderKind: config.ProviderKindGoogle, Model: "gemini-2.5-pro"}
	if got := CompactionModelID(google, ""); got != defaultGoogleCompactionModel {
		t.Fatalf("google default = %q, want %q", got, defaultGoogleCompactionModel)
	}

	openai := config.ProviderProfile{Name: "openai", ProviderKind: config.ProviderKindOpenAI, Model: "gpt-4.1"}
	if got := CompactionModelID(openai, ""); got != defaultOpenAICompactionModel {
		t.Fatalf("openai default = %q, want %q", got, defaultOpenAICompactionModel)
	}

	// Custom/compatible endpoints: catalog unknowable, no default.
	compatible := config.ProviderProfile{
		Name:         "opengateway",
		ProviderKind: config.ProviderKindOpenAICompatible,
		BaseURL:      "https://opengateway.gitlawb.com/v1",
		Model:        "some-model",
	}
	if got := CompactionModelID(compatible, ""); got != "" {
		t.Fatalf("openai-compatible must have no default, got %q", got)
	}
}

// OpenAI shuts the gpt-4.1 family down on 2027-01-14, so the summarizer must ask
// for a model that outlives it.
func TestOpenAICompactionDefaultSurvivesTheGPT41Shutdown(t *testing.T) {
	t.Setenv(config.CompactionModelEnv, "")
	t.Setenv(openaiResponsesEnv, "")
	transport := &captureTransport{responseBody: `data: {"type":"response.output_text.delta","delta":"summary"}` + "\n\n" + `data: {"type":"response.completed","response":{"id":"r","status":"completed"}}` + "\n\n"}
	base := config.ProviderProfile{Name: "openai", ProviderKind: config.ProviderKindOpenAI, APIKey: "test-key", Model: "gpt-4.1"}
	factory := CompactionSummarizerFactory(base, "", func(profile config.ProviderProfile) (zeroruntime.Provider, error) {
		return New(profile, Options{HTTPClient: &http.Client{Transport: transport}})
	})
	summarizer, err := factory(context.Background(), "gpt-4.1")
	if err != nil || summarizer == nil {
		t.Fatalf("summarizer = %v, err = %v", summarizer, err)
	}
	stream, err := summarizer.StreamCompletion(context.Background(), zeroruntime.CompletionRequest{
		Messages: []zeroruntime.Message{{Role: zeroruntime.MessageRoleUser, Content: "Summarize this conversation"}},
	})
	if err != nil {
		t.Fatal(err)
	}
	if collected := zeroruntime.CollectStreamWithOptions(context.Background(), stream, zeroruntime.CollectOptions{}); collected.Error != "" || collected.Text != "summary" {
		t.Fatalf("summary = %q, error = %q", collected.Text, collected.Error)
	}

	var body map[string]any
	if err := json.NewDecoder(transport.body()).Decode(&body); err != nil {
		t.Fatal(err)
	}
	if body["model"] != "gpt-6-luna" {
		t.Errorf("summarizer model = %v, want gpt-6-luna", body["model"])
	}
}

func TestCompactionModelIDSkipsWhenMainIsAlreadyCheap(t *testing.T) {
	t.Setenv(config.CompactionModelEnv, "")
	haiku := config.ProviderProfile{
		Name:         "anthropic",
		ProviderKind: config.ProviderKindAnthropic,
		Model:        defaultAnthropicCompactionModel,
	}
	if got := CompactionModelID(haiku, ""); got != "" {
		t.Fatalf("already-cheap session must not get a dedicated summarizer, got %q", got)
	}
}

func TestCompactionSummarizerFactoryTracksMainModel(t *testing.T) {
	t.Setenv(config.CompactionModelEnv, "")
	base := config.ProviderProfile{Name: "anthropic", ProviderKind: config.ProviderKindAnthropic, Model: defaultAnthropicCompactionModel}
	var built []string
	newProvider := func(profile config.ProviderProfile) (zeroruntime.Provider, error) {
		built = append(built, profile.Model)
		return nil, errors.New("not needed")
	}
	factory := CompactionSummarizerFactory(base, "", newProvider)
	if factory == nil {
		t.Fatal("factory must exist when a provider builder exists")
	}
	// Main model is the cheap default: no dedicated summarizer, nothing built.
	if provider, err := factory(context.Background(), defaultAnthropicCompactionModel); provider != nil || err != nil || len(built) != 0 {
		t.Fatalf("cheap main model must yield (nil, nil) without building, got %v %v built=%v", provider, err, built)
	}
	// After escalating to an expensive model the cheap default is built.
	if _, err := factory(context.Background(), "claude-sonnet-4-5"); err == nil || len(built) != 1 || built[0] != defaultAnthropicCompactionModel {
		t.Fatalf("escalated main model must build the cheap summarizer, built=%v err=%v", built, err)
	}
	// An empty main model falls back to the base profile's model — the cheap
	// default here, so again nothing is built.
	built = nil
	if provider, err := factory(context.Background(), ""); provider != nil || err != nil || len(built) != 0 {
		t.Fatalf("empty main model must use the base profile, got %v %v built=%v", provider, err, built)
	}
	// The explicit "main" preference disables the dedicated summarizer.
	if provider, err := CompactionSummarizerFactory(base, "main", newProvider)(context.Background(), "claude-sonnet-4-5"); provider != nil || err != nil {
		t.Fatalf("preference main must disable the summarizer, got %v %v", provider, err)
	}
	if CompactionSummarizerFactory(base, "", nil) != nil {
		t.Fatal("no provider builder means no factory")
	}
}

func TestSavedCompactionModelThatOpenAIShutDown(t *testing.T) {
	profile := config.ProviderProfile{Name: "openai", ProviderKind: config.ProviderKindOpenAI, Model: "gpt-6.2-sol"}
	proxy := config.ProviderProfile{Name: "proxy", ProviderKind: config.ProviderKindOpenAICompatible, BaseURL: "https://proxy.example/v1", Model: "gpt-6.2-sol"}
	t.Setenv(config.CompactionModelEnv, "")
	if got := CompactionModelID(profile, "gpt-4.1-nano"); got != "gpt-6-luna" {
		t.Errorf("OpenAI: %q, want gpt-6-luna", got)
	}
	if got := CompactionModelID(proxy, "gpt-4.1-nano"); got != "gpt-4.1-nano" {
		t.Errorf("proxy: %q, want gpt-4.1-nano", got)
	}
	t.Setenv(config.CompactionModelEnv, "gpt-5-mini")
	if got := CompactionModelID(profile, ""); got != "gpt-6.1-terra" {
		t.Errorf("environment: %q, want gpt-6.1-terra", got)
	}
}
