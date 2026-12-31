package tui

import (
	"context"
	"strings"
	"testing"

	"github.com/Twigpine/zero/internal/config"
	"github.com/Twigpine/zero/internal/modelregistry"
	"github.com/Twigpine/zero/internal/providermodeldiscovery"
	"github.com/Twigpine/zero/internal/sessions"
	"github.com/Twigpine/zero/internal/zeroruntime"
)

// The ChatGPT login has models with the names of the API's. Their window, their effort
// levels and their price are not the API's.
func TestLoginDoesNotShowTheModelsOfTheAPI(t *testing.T) {
	registry, err := modelregistry.DefaultRegistry()
	if err != nil {
		t.Fatal(err)
	}
	const id = "gpt-6.2-sol"
	for _, test := range []struct {
		catalogID string
		window    int
		effort    string
		unpriced  int
		label     string
	}{
		{"openai", 922_000, "effort medium", 0, "GPT-6.2 Sol"},
		{"chatgpt", 200_000, "", 1, "GPT 6.2 Sol"},
	} {
		profile := config.ProviderProfile{Name: test.catalogID, CatalogID: test.catalogID, APIKey: "test-key", Model: id}
		m := newModel(context.Background(), Options{
			ProviderName: test.catalogID, ModelName: id, ProviderProfile: profile, SavedProviders: []config.ProviderProfile{profile},
			Provider:    &fakeProvider{},
			NewProvider: func(config.ProviderProfile) (zeroruntime.Provider, error) { return &fakeProvider{}, nil },
		})
		t.Setenv(config.ActiveProviderEnv, "")
		m.modelPickerLiveByProvider = map[string][]providermodeldiscovery.Model{"chatgpt": {{ID: id, ContextWindow: 200_000}}}

		if got := m.modelContextWindow(id); got != test.window {
			t.Errorf("%s: window of %d tokens, want %d", test.catalogID, got, test.window)
		}
		if item := m.modelPickerRecentItem(registry, test.catalogID, id); item.Label != test.label {
			t.Errorf("%s: the list of recent models shows %+v, want the label %q", test.catalogID, item, test.label)
		}
		next, text, err := m.handleModelCommand(id)
		if err != nil || !strings.Contains(text, id) || strings.Contains(text, "effort") != (test.effort != "") || !strings.Contains(text, test.effort) {
			t.Errorf("%s: /model says %q, want %q in it, err = %v", test.catalogID, text, test.effort, err)
		}
		next, _ = next.recordUsageEvent(id, zeroruntime.Usage{InputTokens: 100, OutputTokens: 20})
		if next.unpricedRequests != test.unpriced {
			t.Errorf("%s: %d requests without a price, want %d", test.catalogID, next.unpricedRequests, test.unpriced)
		}
	}
}

func TestUsageRecordNamesTheProvider(t *testing.T) {
	m := newModel(context.Background(), Options{
		ProviderName: "chatgpt", ModelName: "gpt-6.2-sol", ProviderProfile: config.ProviderProfile{Name: "chatgpt", CatalogID: "chatgpt", Model: "gpt-6.2-sol"},
		Provider: &scriptedProvider{scripts: [][]zeroruntime.StreamEvent{{
			{Type: zeroruntime.StreamEventText, Content: "Done."},
			{Type: zeroruntime.StreamEventUsage, Usage: zeroruntime.Usage{InputTokens: 10, OutputTokens: 1}},
			{Type: zeroruntime.StreamEventDone},
		}}},
	})
	response, ok := execCmd(m.runAgentWithOptions(1, context.Background(), "hello", nil, tuiAgentRunOptions{})).(agentResponseMsg)
	if !ok || response.err != nil {
		t.Fatalf("the run ended with %v", response.err)
	}
	for _, event := range response.sessionEvents {
		if payload, isMap := event.Payload.(map[string]any); isMap && event.Type == sessions.EventUsage {
			if payload["provider"] != "chatgpt" {
				t.Errorf("the record names the provider %v", payload["provider"])
			}
			return
		}
	}
	t.Errorf("no usage record in %+v", response.sessionEvents)
}
