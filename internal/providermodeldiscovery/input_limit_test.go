package providermodeldiscovery

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"

	"github.com/Twigpine/zero/internal/config"
	"github.com/Twigpine/zero/internal/modelregistry"
	"github.com/Twigpine/zero/internal/providercatalog"
	"github.com/Twigpine/zero/internal/testutil"
)

// TestMain keeps the tests away from the developer's own cache, where the
// models.dev list is. A test that sets ZERO_MODELS_CACHE_PATH still gets its own.
func TestMain(m *testing.M) {
	dir, err := os.MkdirTemp("", "zero-discovery-tests-*")
	if err != nil {
		panic(err)
	}
	if _, err := testutil.IsolateUserDirs(dir); err != nil {
		panic(err)
	}
	code := m.Run()
	_ = os.RemoveAll(dir)
	os.Exit(code)
}

// useModelList puts a models.dev list on disk for the test. A process keeps the
// first list it reads, so every test in this package has to use this one.
func useModelList(t *testing.T) {
	t.Helper()
	path := filepath.Join(t.TempDir(), "modelsdev.json")
	models := `{"models":{"split":{"limit":{"context":400000,"input":272000}},"shared":{"limit":{"context":131072}}}}`
	if err := os.WriteFile(path, []byte(`{"groq":`+models+`,"openrouter":`+models+`,"kilo":`+models+`}`), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("ZERO_MODELS_CACHE_PATH", path)
	t.Setenv("ZERO_DISABLE_MODELS_FETCH", "")
	modelregistry.EnableModelsDevOverlay()
}

func TestDiscoverContextWindowIsTheInputLimit(t *testing.T) {
	useModelList(t)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api.json" {
			_, _ = w.Write([]byte(`{"groq":{"models":{
				"coder-1":{"tool_call":true,"limit":{"context":400000,"input":250000}},
				"coder-2":{"tool_call":true,"limit":{"context":131072}}}}}`))
			return
		}
		_, _ = w.Write([]byte(`{"data":[{"id":"split","context_window":400000},{"id":"shared","context_window":131072},{"id":"coder-1"},{"id":"coder-2"}]}`))
	}))
	defer server.Close()
	provider, ok := providercatalog.Get("groq")
	if !ok {
		t.Fatal("provider groq is missing from the catalog")
	}
	profile := config.ProviderProfile{CatalogID: "groq", ProviderKind: config.ProviderKindOpenAICompatible, BaseURL: server.URL + "/v1", APIKey: "key"}

	for model, want := range map[string]int{
		"split":   272_000, // the provider names the total, the list on disk the input limit
		"shared":  131_072, // no input limit is known
		"coder-1": 250_000, // the provider names nothing, the downloaded list both
		"coder-2": 131_072,
	} {
		profile.Model = model
		got := DiscoverContextWindow(context.Background(), provider, profile, Options{HTTPClient: server.Client(), ModelsDevURL: server.URL + "/api.json"})
		if got != want {
			t.Errorf("window of %s = %d, want %d", model, got, want)
		}
	}
}

func TestDiscoverCatalogAddsTheInputLimit(t *testing.T) {
	useModelList(t)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{"data":[
			{"id":"split","context_length":400000,"supported_parameters":["tools"]},
			{"id":"shared","context_length":131072,"supported_parameters":["tools"]}]}`))
	}))
	defer server.Close()
	provider, ok := providercatalog.Get("openrouter")
	if !ok {
		t.Fatal("provider openrouter is missing from the catalog")
	}

	models, err := DiscoverCatalog(context.Background(), provider, config.ProviderProfile{
		CatalogID: "openrouter", ProviderKind: config.ProviderKindOpenAICompatible, BaseURL: server.URL + "/v1", APIKey: "key",
	}, Options{HTTPClient: server.Client(), OpenRouterURL: server.URL + "/v1/models"})
	if err != nil || len(models) != 2 {
		t.Fatalf("models = %+v, error: %v", models, err)
	}
	for _, model := range models {
		wantWindow, wantPrompt := 131_072, 131_072
		if model.ID == "split" {
			wantWindow, wantPrompt = 400_000, 272_000
		}
		if model.ContextWindow != wantWindow || model.PromptLimit() != wantPrompt {
			t.Errorf("%s: window %d and prompt limit %d, want %d and %d", model.ID, model.ContextWindow, model.PromptLimit(), wantWindow, wantPrompt)
		}
	}
}

// models.dev lists KiloCode as "kilo".
func TestInputLimitOfAProviderListedUnderAnotherName(t *testing.T) {
	useModelList(t)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{"data":[{"id":"split","context_length":400000}]}`))
	}))
	defer server.Close()
	provider, ok := providercatalog.Get("kilocode")
	if !ok {
		t.Fatal("provider kilocode is missing from the catalog")
	}
	profile := config.ProviderProfile{CatalogID: "kilocode", ProviderKind: config.ProviderKindOpenAICompatible, BaseURL: server.URL + "/v1", APIKey: "key", Model: "split"}

	if got := DiscoverContextWindow(context.Background(), provider, profile, Options{HTTPClient: server.Client(), ModelsDevURL: server.URL}); got != 272_000 {
		t.Fatalf("window = %d, want 272000", got)
	}
}
