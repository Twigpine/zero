package providermodeldiscovery

import (
	"slices"
	"testing"

	"github.com/Twigpine/zero/internal/config"
	"github.com/Twigpine/zero/internal/modelregistry"
	"github.com/Twigpine/zero/internal/testutil"
)

// The registry comes first, then the provider's own list, then the list on disk.
// A name that looks familiar is only a guess.
func TestReasoningEffortsSources(t *testing.T) {
	const levels = `{"reasoning":true,"reasoning_options":[{"type":"effort","values":["none","low","medium","high","xhigh"]}]}`
	if !testutil.RunWithModelList(t, `{
		"openrouter":{"models":{"openai/gpt-5.5":`+levels+`,"deepseek/deepseek-chat":{"reasoning":false}}},
		"openai":{"models":{"gpt-5.5":`+levels+`,"gpt-4.1":`+levels+`}},
		"anthropic":{"models":{"next":`+levels+`}},
		"google":{"models":{"gemini-2-next":`+levels+`}}}`) {
		return
	}
	modelregistry.EnableModelsDevOverlay()
	registry, err := modelregistry.DefaultRegistry()
	if err != nil {
		t.Fatal(err)
	}
	live := []Model{{ID: "openai/gpt-5.5", ReasoningEfforts: []string{"Low", "ultra", "none"}}, {ID: "gpt-4.1", ReasoningEfforts: []string{"low"}}}
	silent := []Model{{ID: "openai/gpt-5.5", Reasoning: true}}
	none := []Model{{ID: "openai/gpt-5.5", ReasoningEfforts: []string{" None "}}}
	strange := []Model{{ID: "openai/gpt-5.5", ReasoningEfforts: []string{"turbo"}}, {ID: "acme/new", ReasoningEfforts: []string{"turbo"}}}
	openRouter := config.ProviderProfile{CatalogID: "openrouter"}
	custom := config.ProviderProfile{CatalogID: "custom-openai-compatible", ProviderKind: config.ProviderKindOpenAICompatible, BaseURL: "https://proxy.example/v1"}
	fromList := []modelregistry.ReasoningEffort{"low", "medium", "high", "xhigh"}
	guess := []modelregistry.ReasoningEffort{"minimal", "low", "medium", "high"}

	for _, tc := range []struct {
		name    string
		profile config.ProviderProfile
		model   string
		models  []Model
		want    []modelregistry.ReasoningEffort
		known   bool
	}{
		{"registry", config.ProviderProfile{CatalogID: "anthropic"}, "claude-sonnet-4.5", nil, []modelregistry.ReasoningEffort{"low", "medium", "high"}, true},
		{"registry before both lists", config.ProviderProfile{CatalogID: "openai"}, "gpt-4.1", live, nil, true},
		{"provider's list before the one on disk", openRouter, "openai/gpt-5.5", live, []modelregistry.ReasoningEffort{"low", "ultra"}, true},
		{"provider's list without levels", openRouter, "openai/gpt-5.5", silent, fromList, true},
		{"provider's list with none only", openRouter, "openai/gpt-5.5", none, nil, true},
		{"provider's list with strange levels only", openRouter, "openai/gpt-5.5", strange, fromList, true},
		{"strange levels and nothing else", openRouter, "acme/new", strange, nil, false},
		{"list on disk", openRouter, "openai/gpt-5.5", nil, fromList, true},
		{"listed without reasoning", openRouter, "deepseek/deepseek-chat", nil, nil, true},
		{"provider found by its address", config.ProviderProfile{CatalogID: "custom-openai-compatible", BaseURL: "https://openrouter.ai/api/v1/"}, "openai/gpt-5.5", nil, fromList, true},
		{"provider found by its kind", config.ProviderProfile{ProviderKind: config.ProviderKindAnthropic, BaseURL: "https://proxy.example"}, "next", nil, fromList, true},
		{"the same for another vendor", config.ProviderProfile{ProviderKind: config.ProviderKindGoogle, BaseURL: "https://proxy.example"}, "gemini-2-next", nil, fromList[:3], true},
		{"subscription has more than the public list", config.ProviderProfile{CatalogID: "chatgpt"}, "gpt-5.5", nil, fromList, false},
		{"subscription before the registry", config.ProviderProfile{CatalogID: "chatgpt"}, "gpt-6.2-sol", []Model{{ID: "gpt-6.2-sol", ReasoningEfforts: []string{"low", "ultra"}}}, []modelregistry.ReasoningEffort{"low", "ultra"}, true},
		{"custom endpoint", custom, "gpt-5.5", nil, guess, false},
		{"nobody knows it", openRouter, "acme/new", nil, nil, false},
	} {
		got, known := ReasoningEfforts(registry, tc.profile, tc.model, tc.models)
		if !slices.Equal(got, tc.want) || known != tc.known {
			t.Errorf("%s: %v, known %t, want %v, known %t", tc.name, got, known, tc.want, tc.known)
		}
	}
}
