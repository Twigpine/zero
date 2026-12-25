package providermodeldiscovery

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/Twigpine/zero/internal/config"
	"github.com/Twigpine/zero/internal/providercatalog"
)

func TestDiscoverContextWindow(t *testing.T) {
	const catalog = `{"groq":{"models":{"coder-1":{"id":"coder-1","tool_call":true,"limit":{"context":131072}}}}}`
	const both, onlyProvider, onlyCatalog = "/v1/models /api.json", "/v1/models", "/api.json"
	for _, tt := range []struct {
		name     string
		live     string // the provider's answer; empty for an error, "hang" for none
		apiKey   string
		model    string
		want     int
		requests string
	}{
		{"the provider knows it", `{"data":[{"id":"coder-1","context_window":32768}]}`, "key", "coder-1", 32768, onlyProvider},
		{"the provider knows a model the catalog lacks", `{"data":[{"id":"Coder-2","context_window":8192}]}`, "key", " coder-2 ", 8192, onlyProvider},
		{"the provider lists it without a window", `{"data":[{"id":"coder-1"}]}`, "key", "coder-1", 131072, both},
		{"the provider does not list it", `{"data":[{"id":"other","context_window":4096}]}`, "key", "coder-1", 131072, both},
		{"the provider fails", "", "key", "coder-1", 131072, both},
		{"the provider does not answer", "hang", "key", "coder-1", 131072, both},
		{"there is no key to ask with", `{"data":[{"id":"coder-1","context_window":32768}]}`, "", "coder-1", 131072, onlyCatalog},
		{"nobody knows it", `{"data":[{"id":"other","context_window":4096}]}`, "key", "coder-3", 0, both},
	} {
		t.Run(tt.name, func(t *testing.T) {
			requests := make(chan string, 10)
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				requests <- r.URL.Path
				switch {
				case r.URL.Path == "/api.json":
					_, _ = w.Write([]byte(catalog))
				case tt.live == "hang":
					<-r.Context().Done()
				case tt.live == "":
					http.Error(w, "broken", http.StatusInternalServerError)
				default:
					_, _ = w.Write([]byte(tt.live))
				}
			}))
			defer server.Close()
			provider, ok := providercatalog.Get("groq")
			if !ok {
				t.Fatal("provider groq is missing from the catalog")
			}
			probeTimeout := time.Minute
			if tt.live == "hang" {
				probeTimeout = 200 * time.Millisecond
			}

			got := discoverContextWindow(context.Background(), provider, config.ProviderProfile{
				CatalogID: "groq", ProviderKind: config.ProviderKindOpenAICompatible, BaseURL: server.URL + "/v1", APIKey: tt.apiKey, Model: tt.model,
			}, Options{HTTPClient: server.Client(), ModelsDevURL: server.URL + "/api.json"}, probeTimeout)

			if got != tt.want {
				t.Errorf("window = %d, want %d", got, tt.want)
			}
			// Waits for the handlers. The one that did not answer may still be running.
			server.Close()
			close(requests)
			var paths []string
			for path := range requests {
				if len(paths) == 0 || paths[len(paths)-1] != path {
					paths = append(paths, path)
				}
			}
			if asked := strings.Join(paths, " "); asked != tt.requests {
				t.Errorf("asked %q, want %q", asked, tt.requests)
			}
		})
	}
}
