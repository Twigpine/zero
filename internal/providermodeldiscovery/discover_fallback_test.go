package providermodeldiscovery

import (
	"context"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Twigpine/zero/internal/config"
	"github.com/Twigpine/zero/internal/providercatalog"
	"github.com/Twigpine/zero/internal/providermodelcatalog"
)

func TestDiscoverCatalogFallsBackWhenLiveIDsMismatch(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api.json":
			_, _ = w.Write([]byte(`{"openai":{"models":{"gpt-4.1":{"id":"gpt-4.1","name":"GPT-4.1","tool_call":true,"reasoning":true,"limit":{"context":1048576}}}}}`))
		case "/v1/models":
			// 200, but live model IDs don't match any curated coding model, so the
			// merge is empty (M11): the result must fall back to the curated catalog,
			// not collapse to an empty list.
			_, _ = w.Write([]byte(`{"data":[{"id":"gpt-image-1"},{"id":"text-embedding-3-large"}]}`))
		default:
			t.Fatalf("unexpected request path %q", r.URL.Path)
		}
	}))
	defer server.Close()

	provider := providercatalog.Descriptor{ID: "openai", Transport: providercatalog.TransportOpenAI, DefaultBaseURL: server.URL + "/v1", RequiresAuth: true}
	models, err := DiscoverCatalog(context.Background(), provider, config.ProviderProfile{
		CatalogID: "openai", ProviderKind: config.ProviderKindOpenAI, BaseURL: server.URL + "/v1", APIKey: "sk-live",
	}, Options{HTTPClient: server.Client(), ModelsDevURL: server.URL + "/api.json"})
	if err != nil {
		t.Fatalf("DiscoverCatalog returned error: %v", err)
	}
	if models[0].ID != "gpt-4.1" || models[0].ContextWindow != 1048576 {
		t.Fatalf("models = %q, want curated catalog fallback (gpt-4.1) instead of an empty list", modelIDs(models))
	}
}

// When only models.dev answers, its list replaces the built-in one in the
// picker. A built-in model that it does not have must stay selectable.
func TestDiscoverCatalogKeepsBuiltInModelsWithoutALiveList(t *testing.T) {
	provider, ok := providercatalog.Get("xai")
	if !ok {
		t.Fatal("provider xai is missing from the catalog")
	}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api.json" {
			http.Error(w, "no access", http.StatusUnauthorized)
			return
		}
		_, _ = w.Write([]byte(`{"xai":{"models":{
			"grok-next":{"tool_call":true,"limit":{"context":500000}},
			"` + provider.DefaultModel + `":{"tool_call":true,"limit":{"context":256000}}}}}`))
	}))
	defer server.Close()

	models, err := DiscoverCatalog(context.Background(), provider, config.ProviderProfile{
		CatalogID: "xai", ProviderKind: config.ProviderKindOpenAICompatible, BaseURL: server.URL + "/v1", APIKey: "key",
	}, Options{HTTPClient: server.Client(), ModelsDevURL: server.URL + "/api.json"})
	if err != nil {
		t.Fatal(err)
	}
	windows := map[string]int{}
	for _, model := range models {
		if _, twice := windows[model.ID]; twice {
			t.Errorf("%s is listed twice", model.ID)
		}
		windows[model.ID] = model.ContextWindow
	}
	for _, builtIn := range providermodelcatalog.Models(provider) {
		if _, listed := windows[builtIn.ID]; !listed {
			t.Errorf("built-in model %s is gone from %q", builtIn.ID, modelIDs(models))
		}
	}
	if windows["grok-next"] != 500_000 || windows[provider.DefaultModel] != 256_000 {
		t.Errorf("windows = %v, want those of models.dev", windows)
	}
}

// models.dev lists models for LM Studio. Without an answer from the local
// server nobody knows whether they are installed.
func TestDiscoverCatalogOffersNoLocalModelsWithoutALiveList(t *testing.T) {
	provider, ok := providercatalog.Get("lmstudio")
	if !ok {
		t.Fatal("provider lmstudio is missing from the catalog")
	}
	live := ""
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == "/api.json":
			_, _ = w.Write([]byte(`{"lmstudio":{"models":{"coder-1":{"tool_call":true}}}}`))
		case live == "":
			http.Error(w, "not running", http.StatusServiceUnavailable)
		default:
			_, _ = w.Write([]byte(live))
		}
	}))
	defer server.Close()

	for _, live = range []string{"", `{"data":[{"id":"text-embedding-local"}]}`} {
		models, err := DiscoverCatalog(context.Background(), provider, config.ProviderProfile{
			CatalogID: "lmstudio", ProviderKind: config.ProviderKindOpenAICompatible, BaseURL: server.URL + "/v1",
		}, Options{HTTPClient: server.Client(), ModelsDevURL: server.URL + "/api.json"})
		if err == nil {
			t.Errorf("live list %q: models = %q, want an error", live, modelIDs(models))
		}
	}
}

// Where models.dev is blocked, the request for its list hangs until the time is
// up, and a provider can hang as well. The list that arrives has to be enough.
func TestDiscoverCatalogNeedsOnlyOneAnswer(t *testing.T) {
	answers := map[string]string{
		"/v1/models": `{"data":[{"id":"qwen-local"}]}`,
		"/api.json":  `{"xai":{"models":{"grok-next":{"tool_call":true}}}}`,
	}
	for _, tt := range []struct {
		silent   string // hangs until the other one was asked
		provider string
		want     string
	}{
		{silent: "/api.json", provider: "lmstudio", want: "qwen-local"},
		{silent: "/v1/models", provider: "xai", want: "grok-next"},
	} {
		t.Run(tt.silent+" is silent", func(t *testing.T) {
			otherAsked := make(chan struct{})
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path != tt.silent {
					_, _ = w.Write([]byte(answers[r.URL.Path]))
					close(otherAsked)
					return
				}
				select {
				case <-otherAsked:
				case <-r.Context().Done():
				}
				http.Error(w, "unavailable", http.StatusServiceUnavailable)
			}))
			defer server.Close()
			t.Setenv("ZERO_MODELS_CACHE_PATH", filepath.Join(t.TempDir(), "modelsdev.json"))
			t.Setenv("ZERO_MODELS_URL", server.URL+"/api.json")
			t.Setenv("ZERO_DISABLE_MODELS_FETCH", "")
			provider, ok := providercatalog.Get(tt.provider)
			if !ok {
				t.Fatalf("provider %s is missing from the catalog", tt.provider)
			}
			ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
			defer cancel()

			models, err := DiscoverCatalog(ctx, provider, config.ProviderProfile{
				CatalogID: tt.provider, ProviderKind: config.ProviderKindOpenAICompatible, BaseURL: server.URL + "/v1", APIKey: "key",
			}, Options{})
			if err != nil || !slices.Contains(modelIDs(models), tt.want) {
				t.Fatalf("models = %q and error %v, want %s among them", modelIDs(models), err, tt.want)
			}
		})
	}
}

// Concentrate's /v1/models lists dated snapshots as ids and keeps rolling names
// such as deepseek-v4-flash only in "aliases", which discovery does not read.
// Onboarding keeps the default selected only when it matches a live id, so the
// preset's default must be an id, or setup lands on whatever model sorts first.
func TestDiscoverCatalogConcentrateKeepsDefaultModelInLiveList(t *testing.T) {
	var liveHits atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api.json":
			_, _ = w.Write([]byte(`{}`))
		case "/v1/models":
			liveHits.Add(1)
			_, _ = w.Write([]byte(`{"object":"list","data":[
				{"id":"claude-fable-5","slug":"claude-fable-5","max_input_tokens":1000000},
				{"id":"deepseek-v4-flash-0731","slug":"deepseek-v4-flash-0731","aliases":["deepseek-v4-flash"],"max_input_tokens":1048576},
				{"id":"deepseek-v4-pro","slug":"deepseek-v4-pro","max_input_tokens":1048576},
				{"id":"kimi-k3","slug":"kimi-k3","max_input_tokens":1048576},
				{"id":"glm-5.3","slug":"glm-5.3","max_input_tokens":1048576}
			]}`))
		default:
			t.Fatalf("unexpected request path %q", r.URL.Path)
		}
	}))
	defer server.Close()

	provider, ok := providercatalog.Get("concentrate")
	if !ok {
		t.Fatal("provider concentrate missing from catalog")
	}
	provider.DefaultBaseURL = server.URL + "/v1"
	models, err := DiscoverCatalog(context.Background(), provider, config.ProviderProfile{
		CatalogID: "concentrate", ProviderKind: config.ProviderKindOpenAICompatible, BaseURL: server.URL + "/v1", APIKey: "sk-test",
	}, Options{HTTPClient: server.Client(), ModelsDevURL: server.URL + "/api.json"})
	if err != nil {
		t.Fatalf("DiscoverCatalog returned error: %v", err)
	}
	if liveHits.Load() == 0 {
		t.Fatal("DiscoverCatalog never requested /v1/models")
	}
	// claude-fable-5 is only in the live response, never in the curated list:
	// finding it proves the result is the live list, not the curated fallback
	// (which also contains the default and would pass on its own).
	got := "," + strings.Join(modelIDs(models), ",") + ","
	if !strings.Contains(got, ",claude-fable-5,") {
		t.Fatalf("models = %q, want the live Concentrate list (with live-only claude-fable-5), not the curated fallback", strings.Trim(got, ","))
	}
	if !strings.Contains(got, ","+provider.DefaultModel+",") {
		t.Fatalf("default model %q missing from discovered models %q", provider.DefaultModel, strings.Trim(got, ","))
	}
}
