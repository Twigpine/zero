package modelregistry

import (
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"
)

const sampleModelsDev = `{
  "anthropic": {
    "id": "anthropic",
    "models": {
      "claude-sonnet-4-5-20250929": {
        "limit": {"context": 1000000, "output": 64000},
        "cost": {"input": 3.5, "output": 17.5, "cache_read": 0.35, "cache_write": 4.4}
      }
    }
  },
  "google": {
    "id": "google",
    "models": {
      "gemini-2.5-pro": {
        "limit": {"context": 2097152, "output": 65536},
        "cost": {"input": 9.99, "output": 9.99}
      }
    }
  }
}`

func TestParseModelsDev(t *testing.T) {
	providers, err := parseModelsDev([]byte(sampleModelsDev))
	if err != nil {
		t.Fatal(err)
	}
	record, ok := providers["anthropic"]["claude-sonnet-4-5-20250929"]
	if !ok {
		t.Fatal("expected anthropic sonnet record")
	}
	if record.Limit.Context != 1_000_000 || record.Cost.Input != 3.5 {
		t.Fatalf("unexpected record: %+v", record)
	}
	if _, err := parseModelsDev([]byte(`{}`)); err == nil {
		t.Fatal("empty document must be rejected")
	}
	if _, err := parseModelsDev([]byte(`not json`)); err == nil {
		t.Fatal("malformed document must be rejected")
	}
}

func TestApplyModelsDevOverrides(t *testing.T) {
	// Point the cache at a non-existent file so DefaultModelEntries returns the
	// pure curated catalog, then apply the sample snapshot explicitly.
	t.Setenv("ZERO_MODELS_CACHE_PATH", filepath.Join(t.TempDir(), "absent.json"))
	resetModelsDevCacheForTest()
	t.Cleanup(resetModelsDevCacheForTest)

	entries := applyModelsDevOverrides(DefaultModelEntries(), openModelsDev([]byte(sampleModelsDev)))

	var sonnet, geminiPro, opus ModelEntry
	for _, entry := range entries {
		switch entry.ID {
		case "claude-sonnet-4.5":
			sonnet = entry
		case "gemini-2.5-pro":
			geminiPro = entry
		case "claude-opus-4.1":
			opus = entry
		}
	}

	// Known model: limits and base pricing refreshed from the snapshot.
	if sonnet.ContextLimits.ContextWindow != 1_000_000 || sonnet.ContextLimits.MaxOutputTokens != 64_000 {
		t.Fatalf("sonnet limits not overridden: %+v", sonnet.ContextLimits)
	}
	if sonnet.Cost.InputPerMillion != 3.5 || sonnet.Cost.OutputPerMillion != 17.5 || sonnet.Cost.CacheWritePerMillion != 4.4 {
		t.Fatalf("sonnet cost not overridden: %+v", sonnet.Cost)
	}
	if sonnet.Cost.Source != "models.dev/api.json (cached)" {
		t.Fatalf("sonnet cost source not marked: %q", sonnet.Cost.Source)
	}

	// Tiered pricing is curated: limits refresh, cost must NOT (gemini-2.5-pro
	// has curated tiers and the snapshot's flat 9.99 would misprice them).
	if geminiPro.ContextLimits.ContextWindow != 2_097_152 {
		t.Fatalf("gemini limits not overridden: %+v", geminiPro.ContextLimits)
	}
	if geminiPro.Cost.InputPerMillion == 9.99 || len(geminiPro.Cost.Tiers) == 0 {
		t.Fatalf("tiered cost must stay curated: %+v", geminiPro.Cost)
	}

	// Model absent from the snapshot: untouched.
	if opus.ContextLimits.ContextWindow != 200_000 || opus.Cost.InputPerMillion != 15 {
		t.Fatalf("opus must be untouched: %+v %+v", opus.ContextLimits, opus.Cost)
	}
}

func TestInputLimitFromTheModelsDevSnapshot(t *testing.T) {
	const snapshot = `{
		"openai": {"models": {
			"gpt-4.1": {"limit": {"context": 400000, "input": 272000, "output": 128000}},
			"gpt-4o": {"limit": {"context": 128000, "output": 16384}}
		}},
		"openrouter": {"models": {
			"openai/gpt-5.2": {"limit": {"context": 400000, "input": 272000, "output": 128000}},
			"openai/gpt-4o": {"limit": {"context": 128000, "output": 16384}}
		}}
	}`
	cachePath := filepath.Join(t.TempDir(), "modelsdev.json")
	if err := os.WriteFile(cachePath, []byte(snapshot), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("ZERO_MODELS_CACHE_PATH", cachePath)
	t.Setenv("ZERO_DISABLE_MODELS_FETCH", "")
	resetModelsDevCacheForTest()
	t.Cleanup(resetModelsDevCacheForTest)
	EnableModelsDevOverlay()

	registry, err := DefaultRegistry()
	if err != nil {
		t.Fatal(err)
	}
	for id, want := range map[string]ContextLimits{
		"gpt-4.1": {ContextWindow: 400_000, MaxOutputTokens: 128_000, MaxInputTokens: 272_000},
		"gpt-4o":  {ContextWindow: 128_000, MaxOutputTokens: 16_384},
	} {
		if entry, ok := registry.Get(id); !ok || entry.ContextLimits != want {
			t.Errorf("%s has limits %+v, want %+v", id, entry.ContextLimits, want)
		}
	}

	for _, tc := range []struct {
		name, provider, model string
		window, want          int
	}{
		{"same total", "openrouter", " openai/gpt-5.2 ", 400_000, 272_000},
		{"the provider reports another total", "openrouter", "openai/gpt-5.2", 1_050_000, 0},
		{"no input limit", "openrouter", "openai/gpt-4o", 128_000, 0},
		{"unknown model", "openrouter", "openai/gpt-9", 400_000, 0},
		{"unknown provider", "elsewhere", "openai/gpt-5.2", 400_000, 0},
	} {
		if got := ListedInputLimit(tc.provider, tc.model, tc.window); got != tc.want {
			t.Errorf("%s: input limit %d, want %d", tc.name, got, tc.want)
		}
	}
}

const twoProvidersModelsDev = `{
	"openai": {"id": "openai", "models": {"gpt-4.1": {"limit": {"context": 1000}}}},
	"google": {"id": "google", "models": {"gemini-2.5-pro": {"limit": {"context": 2000}}}}
}`

// contextWindowOf returns the window that the default catalog has for a model.
func contextWindowOf(t *testing.T, id string) int {
	t.Helper()
	for _, entry := range DefaultModelEntries() {
		if entry.ID == id {
			return entry.ContextLimits.ContextWindow
		}
	}
	t.Fatalf("%s is not in the catalog", id)
	return 0
}

// The first request waits for these lookups, and the real list has more than 300
// other providers. Allocations are counted because they do not depend on how busy
// the machine is.
func TestModelsDevLookupsDoNotDecodeOtherProviders(t *testing.T) {
	path := useModelsDevCache(t)
	allocations := func(otherModels int) float64 {
		list := `{"router": {"models": {"other": {}`
		for i := range otherModels {
			list += fmt.Sprintf(`, "other-%d": {"limit": {"context": 128000, "output": 16384}}`, i)
		}
		list += `}},` + strings.TrimPrefix(twoProvidersModelsDev, "{")
		if err := os.WriteFile(path, []byte(list), 0o600); err != nil {
			t.Fatal(err)
		}
		return testing.AllocsPerRun(5, func() {
			resetModelsDevCacheForTest()
			EnableModelsDevOverlay()
			if window := contextWindowOf(t, "gpt-4.1"); window != 1000 {
				t.Fatalf("the list was not used: window %d", window)
			}
		})
	}
	few, many := allocations(0), allocations(1000)
	if extra := many - few; extra > 100 {
		t.Fatalf("1,000 models of a provider that is not looked up cost %.0f more allocations, so they were all decoded", extra)
	}
}

func TestModelsDevLookupsInADamagedList(t *testing.T) {
	const list = twoProvidersModelsDev
	path := useModelsDevCache(t)
	curatedGPT, curatedGemini := contextWindowOf(t, "gpt-4.1"), contextWindowOf(t, "gemini-2.5-pro")

	for _, tc := range []struct {
		name, list          string
		wantGPT, wantGemini int
	}{
		{"nothing wrong", list, 1000, 2000},
		{"cut off", strings.TrimSuffix(list, "\n}"), curatedGPT, curatedGemini},
		{"wrong bracket at the end", strings.TrimSuffix(list, "}") + "]", curatedGPT, curatedGemini},
		{"more after the end", list + "}", curatedGPT, curatedGemini},
		{"inside brackets", "[" + list + "]", curatedGPT, curatedGemini},
		{"zero bytes in a part that is not used", strings.Replace(list, `"id": "google"`, "\"id\": \"\x00\x00\x00\"", 1), curatedGPT, curatedGemini},
		{"empty file", "", curatedGPT, curatedGemini},
		// One entry that cannot be read does not cost the others.
		{"odd entry", strings.Replace(list, `{"context": 1000}`, `"unlimited"`, 1), curatedGPT, 2000},
		{"odd entry of another provider", `{"router": {"models": {"other": {"limit": "unlimited"}}},` + strings.TrimPrefix(list, "{"), 1000, 2000},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if err := os.WriteFile(path, []byte(tc.list), 0o600); err != nil {
				t.Fatal(err)
			}
			resetModelsDevCacheForTest()
			EnableModelsDevOverlay()
			if got := contextWindowOf(t, "gpt-4.1"); got != tc.wantGPT {
				t.Errorf("gpt-4.1 has a window of %d, want %d", got, tc.wantGPT)
			}
			if got := contextWindowOf(t, "gemini-2.5-pro"); got != tc.wantGemini {
				t.Errorf("gemini-2.5-pro has a window of %d, want %d", got, tc.wantGemini)
			}
		})
	}
}

// A lookup finds every record that decoding the whole list finds, also with
// quotes, brackets and escapes in odd places.
func TestModelsDevLookupsMatchTheDecodedList(t *testing.T) {
	const list = ` {
		"plain": {"id": "plain", "env": ["{", "]"], "doc": "} , \" { \\", "other": {"models": {"wrong": {}}}, "models": {
			"a": {"name": "say \"}\" \\", "limit": {"context": 3, "input": 2, "output": 1}},
			"b": {"cost": {"input": 0.5, "output": 1e1, "cache_read": 0.05, "cache_write": 0.6}},
			"empty": {}
		}},
		"with \"quotes\" and \u0061 {": {"models": {
			"vendor\/model\u002d1": {"reasoning": true, "reasoning_options": [{"type": "effort", "values": ["low", "}"]}]},
			"v\\": {"reasoning": {"supported": [true]}, "modalities": {"input": ["text"]}}
		}},
		"no models": {"id": "no models"}, "nothing": null
	}
`
	decoded, err := parseModelsDev([]byte(list))
	if err != nil {
		t.Fatal(err)
	}
	snapshot := openModelsDev([]byte(list))
	found := 0
	for slug, models := range snapshot {
		found += len(models())
		for id := range models() {
			want, listed := decoded[slug][id]
			if got, ok := snapshot.model(slug, id); !ok || !listed || !reflect.DeepEqual(got, want) {
				t.Errorf("%s/%s is %+v (%t), want %+v (%t)", slug, id, got, ok, want, listed)
			}
		}
	}
	if found != 5 {
		t.Errorf("found %d models, want 5", found)
	}
}

func TestApplyModelsDevOverridesTriesTheProvidersInOrder(t *testing.T) {
	t.Setenv("ZERO_MODELS_CACHE_PATH", filepath.Join(t.TempDir(), "absent.json"))
	resetModelsDevCacheForTest()
	t.Cleanup(resetModelsDevCacheForTest)

	windows := map[string]int{}
	for _, entry := range applyModelsDevOverrides(DefaultModelEntries(), openModelsDev([]byte(`{
		"google-vertex": {"models": {"gemini-2.5-pro": {"limit": {"context": 1}}, "gemini-2.5-flash": {"limit": {"context": 2}}}},
		"google": {"models": {"gemini-2.5-pro": {"limit": {"context": 3}}}}
	}`))) {
		windows[entry.ID] = entry.ContextLimits.ContextWindow
	}
	if windows["gemini-2.5-pro"] != 3 || windows["gemini-2.5-flash"] != 2 {
		t.Fatalf("windows %d and %d, want 3 from google and 2 from google-vertex", windows["gemini-2.5-pro"], windows["gemini-2.5-flash"])
	}
}

func TestRefreshModelsDevCacheFetchesAndCaches(t *testing.T) {
	hits := 0
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits++
		_, _ = w.Write([]byte(sampleModelsDev))
	}))
	defer server.Close()

	cachePath := filepath.Join(t.TempDir(), "modelsdev.json")
	t.Setenv("ZERO_MODELS_CACHE_PATH", cachePath)
	t.Setenv("ZERO_MODELS_URL", server.URL)
	t.Setenv("ZERO_DISABLE_MODELS_FETCH", "")

	if err := RefreshModelsDevCache(t.Context()); err != nil {
		t.Fatal(err)
	}
	if hits != 1 {
		t.Fatalf("expected 1 fetch, got %d", hits)
	}
	if _, err := os.Stat(cachePath); err != nil {
		t.Fatalf("cache file missing: %v", err)
	}
	// Fresh cache: second call must not re-fetch.
	if err := RefreshModelsDevCache(t.Context()); err != nil {
		t.Fatal(err)
	}
	if hits != 1 {
		t.Fatalf("fresh cache must skip the fetch, got %d hits", hits)
	}
}

func TestRefreshModelsDevCacheRejectsBadBodyWithoutClobbering(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte("not json"))
	}))
	defer server.Close()

	cachePath := filepath.Join(t.TempDir(), "modelsdev.json")
	if err := os.WriteFile(cachePath, []byte(sampleModelsDev), 0o644); err != nil {
		t.Fatal(err)
	}
	stale := time.Now().Add(-48 * time.Hour)
	if err := os.Chtimes(cachePath, stale, stale); err != nil {
		t.Fatal(err)
	}
	t.Setenv("ZERO_MODELS_CACHE_PATH", cachePath)
	t.Setenv("ZERO_MODELS_URL", server.URL)
	t.Setenv("ZERO_DISABLE_MODELS_FETCH", "")

	if err := RefreshModelsDevCache(t.Context()); err == nil {
		t.Fatal("bad body must return an error")
	}
	content, err := os.ReadFile(cachePath)
	if err != nil || string(content) != sampleModelsDev {
		t.Fatal("bad fetch must not clobber the existing cache")
	}
}

func TestRefreshModelsDevCacheRejectsOversizedResponse(t *testing.T) {
	// Repro: valid JSON + padding up to the limit + one extra byte.
	oversized := sampleModelsDev + strings.Repeat(" ", modelsDevFetchLimit-len(sampleModelsDev)+1)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(oversized))
	}))
	defer server.Close()

	cachePath := filepath.Join(t.TempDir(), "modelsdev.json")
	if err := os.WriteFile(cachePath, []byte(sampleModelsDev), 0o644); err != nil {
		t.Fatal(err)
	}
	stale := time.Now().Add(-48 * time.Hour)
	if err := os.Chtimes(cachePath, stale, stale); err != nil {
		t.Fatal(err)
	}
	t.Setenv("ZERO_MODELS_CACHE_PATH", cachePath)
	t.Setenv("ZERO_MODELS_URL", server.URL)
	t.Setenv("ZERO_DISABLE_MODELS_FETCH", "")

	if err := RefreshModelsDevCache(t.Context()); err == nil {
		t.Fatal("oversized response must return an error")
	}
	content, err := os.ReadFile(cachePath)
	if err != nil || string(content) != sampleModelsDev {
		t.Fatal("oversized fetch must not clobber the existing cache")
	}
}

// Force a refresh of an existing path using a valid local response.
func staleModelsDevRefresh(t *testing.T, cachePath string) {
	t.Helper()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(sampleModelsDev))
	}))
	t.Cleanup(server.Close)
	stale := time.Now().Add(-48 * time.Hour)
	if err := os.Chtimes(cachePath, stale, stale); err != nil {
		t.Fatal(err)
	}
	t.Setenv("ZERO_MODELS_CACHE_PATH", cachePath)
	t.Setenv("ZERO_MODELS_URL", server.URL)
	t.Setenv("ZERO_DISABLE_MODELS_FETCH", "")
}

func requireFailedRefreshCleanup(t *testing.T, err error) {
	t.Helper()
	var rename *os.LinkError
	if !errors.As(err, &rename) || rename.Op != "rename" {
		t.Fatalf("expected a rename error, got %v", err)
	}
	if _, err := os.Lstat(rename.Old); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("expected refresh temp file %q to be gone, Lstat returned %v", rename.Old, err)
	}
}

func TestRefreshModelsDevCacheCleansUpFailedRename(t *testing.T) {
	// A non-empty directory forces the rename to fail on every platform.
	cachePath := filepath.Join(t.TempDir(), "modelsdev.json")
	if err := os.MkdirAll(filepath.Join(cachePath, "occupied"), 0o755); err != nil {
		t.Fatal(err)
	}
	staleModelsDevRefresh(t, cachePath)

	requireFailedRefreshCleanup(t, RefreshModelsDevCache(t.Context()))
	if _, err := os.Stat(filepath.Join(cachePath, "occupied")); err != nil {
		t.Fatalf("the refresh disturbed what was at the cache path: %v", err)
	}
}

func TestRefreshModelsDevCacheWithOpenReader(t *testing.T) {
	cachePath := filepath.Join(t.TempDir(), "modelsdev.json")
	const old = sampleModelsDev + "\n"
	if err := os.WriteFile(cachePath, []byte(old), 0o644); err != nil {
		t.Fatal(err)
	}
	staleModelsDevRefresh(t, cachePath)
	reader, err := os.Open(cachePath)
	if err != nil {
		t.Fatal(err)
	}
	refreshErr := RefreshModelsDevCache(t.Context())
	if err := reader.Close(); err != nil {
		t.Fatal(err)
	}
	// Systems that permit replacement with an open reader must publish the
	// new document. Otherwise the previous cache must survive unchanged.
	want := sampleModelsDev
	if refreshErr != nil {
		requireFailedRefreshCleanup(t, refreshErr)
		want = old
	}
	content, err := os.ReadFile(cachePath)
	if err != nil || string(content) != want {
		t.Fatalf("unexpected cache after refresh (refresh error %v, read error %v)", refreshErr, err)
	}
}

func TestRefreshModelsDevCacheDisabledByEnv(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		t.Fatal("fetch must not happen when disabled")
	}))
	defer server.Close()
	t.Setenv("ZERO_MODELS_CACHE_PATH", filepath.Join(t.TempDir(), "modelsdev.json"))
	t.Setenv("ZERO_MODELS_URL", server.URL)
	t.Setenv("ZERO_DISABLE_MODELS_FETCH", "1")
	if err := RefreshModelsDevCache(t.Context()); err != nil {
		t.Fatal(err)
	}
}

func TestCachedModelsDevProvidersIgnoresStaleCache(t *testing.T) {
	cachePath := filepath.Join(t.TempDir(), "modelsdev.json")
	if err := os.WriteFile(cachePath, []byte(sampleModelsDev), 0o644); err != nil {
		t.Fatal(err)
	}
	stale := time.Now().Add(-modelsDevMaxAge - time.Hour)
	if err := os.Chtimes(cachePath, stale, stale); err != nil {
		t.Fatal(err)
	}
	t.Setenv("ZERO_MODELS_CACHE_PATH", cachePath)
	// The variable turns the overlay off too, which would pass this test
	// without the staleness check ever running.
	t.Setenv("ZERO_DISABLE_MODELS_FETCH", "")
	resetModelsDevCacheForTest()
	t.Cleanup(resetModelsDevCacheForTest)
	EnableModelsDevOverlay()

	if providers := cachedModelsDevProviders(); providers != nil {
		t.Fatal("stale cache must be ignored")
	}
}

func TestCachedModelsDevProvidersRequiresOptIn(t *testing.T) {
	cachePath := filepath.Join(t.TempDir(), "modelsdev.json")
	if err := os.WriteFile(cachePath, []byte(sampleModelsDev), 0o644); err != nil {
		t.Fatal(err)
	}
	t.Setenv("ZERO_MODELS_CACHE_PATH", cachePath)
	// As above: with the variable set, a nil result says nothing about the
	// opt-in.
	t.Setenv("ZERO_DISABLE_MODELS_FETCH", "")
	resetModelsDevCacheForTest()
	t.Cleanup(resetModelsDevCacheForTest)

	// Without EnableModelsDevOverlay a fresh, valid cache must still be ignored:
	// library consumers and hermetic tests get the pure curated catalog.
	if providers := cachedModelsDevProviders(); providers != nil {
		t.Fatal("overlay must be opt-in")
	}
}

func TestDefaultModelEntriesAppliesFreshCache(t *testing.T) {
	cachePath := filepath.Join(t.TempDir(), "modelsdev.json")
	if err := os.WriteFile(cachePath, []byte(sampleModelsDev), 0o644); err != nil {
		t.Fatal(err)
	}
	t.Setenv("ZERO_MODELS_CACHE_PATH", cachePath)
	t.Setenv("ZERO_DISABLE_MODELS_FETCH", "")
	resetModelsDevCacheForTest()
	t.Cleanup(resetModelsDevCacheForTest)
	EnableModelsDevOverlay()

	for _, entry := range DefaultModelEntries() {
		if entry.ID == "claude-sonnet-4.5" {
			if entry.ContextLimits.ContextWindow != 1_000_000 {
				t.Fatalf("fresh cache must overlay the registry: %+v", entry.ContextLimits)
			}
			return
		}
	}
	t.Fatal("claude-sonnet-4.5 not found")
}

// With the fetch off, no refresh is started at all, so none is left running to
// read the environment after a test has restored it and fetch into the real
// cache.
func TestStartModelsDevRefreshStartsNothingWhenTheFetchIsOff(t *testing.T) {
	started := 0
	previous := startModelsDevRefresh
	startModelsDevRefresh = func() { started++ }
	t.Cleanup(func() { startModelsDevRefresh = previous })

	t.Setenv("ZERO_DISABLE_MODELS_FETCH", "1")
	StartModelsDevRefresh()
	if started != 0 {
		t.Fatalf("started %d refreshes with the fetch off, want none", started)
	}

	t.Setenv("ZERO_DISABLE_MODELS_FETCH", "")
	StartModelsDevRefresh()
	if started != 1 {
		t.Fatalf("started %d refreshes with the fetch on, want 1", started)
	}
}

// The list has thousands of entries by many providers. When one of them has an
// odd value, a fresh list still has to be saved and used.
func TestModelsDevListKeepsTheModelsNextToAnOddEntry(t *testing.T) {
	const list = `{"odd": {"models": {"a": {"limit": {"context": "a lot"}}, "b": null, "c": 7}}, "wrong": 7,
		"groq": {"models": {"coder-1": {"limit": {"context": 131072, "input": 100000}, "cost": "free"}}}}`
	path := filepath.Join(t.TempDir(), "modelsdev.json")
	downloads := serveModelsDev(t, path, func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(list))
	})

	data, err := ModelsDevList(t.Context())
	if err != nil || string(data) != list || downloads.Load() != 1 {
		t.Fatalf("list = %q after %d downloads, error: %v", data, downloads.Load(), err)
	}
	if saved, ok := readModelsDevCache(modelsDevMaxAge).model("groq", "coder-1"); !ok || saved.Limit.Context != 131072 || saved.Limit.Input != 100000 {
		t.Fatalf("limits of the model from disk = %+v", saved.Limit)
	}
	if _, err := parseModelsDev([]byte(`["groq"]`)); err == nil || !strings.Contains(err.Error(), "cannot unmarshal array") {
		t.Fatalf("error = %v, want one that says what the answer is", err)
	}
}
