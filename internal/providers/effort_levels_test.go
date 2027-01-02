package providers

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"testing"

	"github.com/Twigpine/zero/internal/config"
	"github.com/Twigpine/zero/internal/modelregistry"
	"github.com/Twigpine/zero/internal/providermodeldiscovery"
	"github.com/Twigpine/zero/internal/testutil"
	"github.com/Twigpine/zero/internal/zeroruntime"
)

// Every level that Zero offers for a listed model has to make a difference in the
// request. Gemini 2 and the models of MiniMax are asked with a token budget, which
// ends at high, and newer Gemini models with a level, which ends at xhigh. A higher one
// would ask for no thinking at all.
func TestListedEffortsReachTheRequest(t *testing.T) {
	const listed = `{"reasoning":true,"reasoning_options":[{"type":"effort","values":["low","medium","high","xhigh","max"]}]}`
	if !testutil.RunWithModelList(t, `{
		"google":{"models":{"gemini-2-next":`+listed+`,"next":`+listed+`}},
		"minimax":{"models":{"MiniMax-M4":`+listed+`,"MiniMax-M3.1-Flash":`+listed+`}},
		"openrouter":{"models":{"next":`+listed+`}}}`) {
		return
	}
	modelregistry.EnableModelsDevOverlay()
	registry, err := modelregistry.DefaultRegistry()
	if err != nil {
		t.Fatal(err)
	}
	var body string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		data, _ := io.ReadAll(r.Body)
		body = string(data)
		w.WriteHeader(http.StatusBadRequest)
	}))
	defer server.Close()

	toHigh := []modelregistry.ReasoningEffort{"low", "medium", "high"}
	toMax := []modelregistry.ReasoningEffort{"low", "medium", "high", "xhigh", "max"}
	for _, tc := range []struct {
		catalogID string
		kind      config.ProviderKind
		model     string
		want      []modelregistry.ReasoningEffort
	}{
		{"google", config.ProviderKindGoogle, "gemini-2-next", toHigh},
		{"google", config.ProviderKindGoogle, "next", toMax[:4]},
		{"minimax", config.ProviderKindAnthropicCompat, "MiniMax-M4", toHigh},
		{"minimaxi-cn", config.ProviderKindAnthropicCompat, "MiniMax-M4", toHigh},
		{"minimax", config.ProviderKindAnthropicCompat, "MiniMax-M3.1-Flash", toMax},
		{"openrouter", config.ProviderKindOpenAICompatible, "next", toMax},
	} {
		profile := config.ProviderProfile{Name: "test", CatalogID: tc.catalogID, ProviderKind: tc.kind, Model: tc.model, APIKey: "k", BaseURL: server.URL}
		levels, known := providermodeldiscovery.ReasoningEfforts(registry, profile, tc.model, nil)
		if !known || !slices.Equal(levels, tc.want) {
			t.Errorf("%s %s has %v, known %t, want %v", tc.catalogID, tc.model, levels, known, tc.want)
		}
		provider, err := New(profile, Options{})
		if err != nil {
			t.Fatal(err)
		}
		sentBy := map[string]string{}
		for _, level := range append([]modelregistry.ReasoningEffort{""}, levels...) {
			request := zeroruntime.CompletionRequest{Messages: zeroruntime.SeedMessages("system", "user"), ReasoningEffort: string(level)}
			body = ""
			if events, err := provider.StreamCompletion(context.Background(), request); err == nil {
				zeroruntime.CollectStream(context.Background(), events)
			}
			if body == "" {
				t.Fatalf("%s %s %q: no request", tc.catalogID, tc.model, level)
			}
			if same, ok := sentBy[body]; ok {
				t.Errorf("%s %s sends the same for %q and %q", tc.catalogID, tc.model, level, same)
			}
			sentBy[body] = string(level)
		}
	}
}
