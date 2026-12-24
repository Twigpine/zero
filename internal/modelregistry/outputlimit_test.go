package modelregistry

import (
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"time"
)

const outputLimitsModelsDev = `{
  "anthropic": {"models": {
    "claude-opus-5-5": {"limit": {"context": 1000000, "output": 128000}},
    "claude-opus-4-5": {"limit": {"context": 200000, "output": 64000}}
  }},
  "bedrock": {"models": {
    "us.anthropic.claude-opus-5-5": {"limit": {"context": 1000000, "output": 128000}}
  }},
  "router-a": {"models": {
    "claude-opus-5-5": {"limit": {"context": 1000000, "output": 64000}},
    "whole-window": {"limit": {"context": 262144, "output": 262144}},
    "small": {"limit": {"context": 128000, "output": 16384}},
    "tiny": {"limit": {"context": 128000, "output": 16384}}
  }},
  "router-b": {"models": {
    "small": {"limit": {"context": 128000, "output": 8192}},
    "tiny": {"limit": {"context": 128000, "output": 1024}},
    "no-output": {"limit": {"context": 128000}}
  }}
}`

// useModelsDevCache points the process at a cache path of its own and makes any
// request for the list fail the test.
func useModelsDevCache(t *testing.T) string {
	t.Helper()
	server := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {
		t.Error("looking up a limit must not download the list")
	}))
	t.Cleanup(server.Close)
	path := filepath.Join(t.TempDir(), "modelsdev.json")
	t.Setenv("ZERO_MODELS_CACHE_PATH", path)
	t.Setenv("ZERO_MODELS_URL", server.URL)
	t.Setenv("ZERO_DISABLE_MODELS_FETCH", "")
	resetModelsDevCacheForTest()
	t.Cleanup(resetModelsDevCacheForTest)
	return path
}

func writeModelsDevCache(t *testing.T, path string, age time.Duration) {
	t.Helper()
	if err := os.WriteFile(path, []byte(outputLimitsModelsDev), 0o644); err != nil {
		t.Fatal(err)
	}
	written := time.Now().Add(-age)
	if err := os.Chtimes(path, written, written); err != nil {
		t.Fatal(err)
	}
}

func TestListedOutputLimit(t *testing.T) {
	writeModelsDevCache(t, useModelsDevCache(t), 0)
	EnableModelsDevOverlay()

	for _, test := range []struct {
		name, provider, model string
		want                  int
	}{
		{"the provider's own limit", "anthropic", "claude-opus-5-5", 128_000},
		{"at most a quarter of the window", "anthropic", "claude-opus-4-5", 50_000},
		{"provider not known", "", "claude-opus-5-5", 32_000},
		{"provider not on the list", "my-proxy", "claude-opus-5-5", 32_000},
		{"provider does not list the model", "anthropic", "small", 8_192},
		{"another provider's spelling of the id", "", "us.anthropic.claude-opus-5-5", 32_000},
		{"output limit as large as the window", "router-a", "whole-window", 65_536},
		{"lowest limit is below the default", "", "tiny", 0},
		{"no output limit listed", "", "no-output", 0},
		{"model not on the list", "anthropic", "claude-opus-9", 0},
	} {
		t.Run(test.name, func(t *testing.T) {
			if got := ListedOutputLimit(test.provider, test.model); got != test.want {
				t.Fatalf("ListedOutputLimit(%q, %q) = %d, want %d", test.provider, test.model, got, test.want)
			}
		})
	}
}

func TestListedOutputLimitUsesAnOldSnapshot(t *testing.T) {
	writeModelsDevCache(t, useModelsDevCache(t), modelsDevMaxAge+24*time.Hour)
	EnableModelsDevOverlay()

	if got := ListedOutputLimit("anthropic", "claude-opus-5-5"); got != 128_000 {
		t.Fatalf("limit from an old snapshot = %d, want 128000", got)
	}
	if cachedModelsDevProviders() != nil {
		t.Fatal("an old snapshot must still not refresh the curated catalog")
	}
}

func TestListedOutputLimitFindsASnapshotDownloadedLater(t *testing.T) {
	path := useModelsDevCache(t)
	EnableModelsDevOverlay()

	if got := ListedOutputLimit("anthropic", "claude-opus-5-5"); got != 0 {
		t.Fatalf("limit without a snapshot = %d, want 0", got)
	}
	writeModelsDevCache(t, path, 0)
	if got := ListedOutputLimit("anthropic", "claude-opus-5-5"); got != 128_000 {
		t.Fatalf("limit after the download = %d, want 128000", got)
	}
}

func TestListedOutputLimitIsOffWithTheOverlay(t *testing.T) {
	writeModelsDevCache(t, useModelsDevCache(t), 0)
	if got := ListedOutputLimit("anthropic", "claude-opus-5-5"); got != 0 {
		t.Fatalf("limit without the opt-in = %d, want 0", got)
	}
	EnableModelsDevOverlay()
	t.Setenv("ZERO_DISABLE_MODELS_FETCH", "1")
	if got := ListedOutputLimit("anthropic", "claude-opus-5-5"); got != 0 {
		t.Fatalf("limit with the list turned off = %d, want 0", got)
	}
}
