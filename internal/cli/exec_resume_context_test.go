package cli

import (
	"bytes"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/Twigpine/zero/internal/config"
	"github.com/Twigpine/zero/internal/sessions"
	"github.com/Twigpine/zero/internal/zeroruntime"
)

// A resumed exec carries whole earlier messages, as far as the window the
// provider reports for the model has room for them.
func TestExecResumeFitsEarlierMessagesToTheModelWindow(t *testing.T) {
	answer := strings.Repeat("The retry loop doubles its wait. ", 60) + "It has to run on Python 3.8."
	for _, tc := range []struct {
		name, window string
		whole        int
	}{
		{name: "large window", window: "128000", whole: 12},
		{name: "small window", window: "8000", whole: 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			isolateCLIUserState(t)
			cwd := t.TempDir()
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				_, _ = w.Write([]byte(`{"data":[{"id":"local-model","context_length":` + tc.window + `}]}`))
			}))
			defer server.Close()

			store := sessions.NewStore(sessions.StoreOptions{})
			if _, err := store.Create(sessions.CreateInput{SessionID: "earlier", Cwd: cwd}); err != nil {
				t.Fatal(err)
			}
			for range 12 {
				if _, err := store.AppendEvent("earlier", sessions.AppendEventInput{
					Type: sessions.EventMessage, Payload: map[string]any{"role": "assistant", "content": answer},
				}); err != nil {
					t.Fatal(err)
				}
			}

			provider := &capturingImageProvider{}
			deps := appDeps{
				stdin: strings.NewReader(""),
				getwd: func() (string, error) { return cwd, nil },
				resolveConfig: func(string, config.Overrides) (config.ResolvedConfig, error) {
					resolved := execResolvedConfig()
					resolved.Provider.CatalogID = "custom-openai-compatible"
					resolved.Provider.BaseURL = server.URL + "/v1"
					resolved.Provider.APIKey = "test-key"
					resolved.Provider.Model = "local-model"
					return resolved, nil
				},
				newProvider: func(config.ProviderProfile) (zeroruntime.Provider, error) { return provider, nil },
			}
			var stdout, stderr bytes.Buffer
			if code := runWithDeps([]string{"exec", "--resume", "earlier", "go on"}, &stdout, &stderr, deps); code != exitSuccess {
				t.Fatalf("exit = %d, stderr = %s", code, stderr.String())
			}
			if got := strings.Count(provider.prompt, answer); got != tc.whole {
				t.Fatalf("%d of 12 earlier answers arrived whole, want %d (prompt is %d bytes)", got, tc.whole, len(provider.prompt))
			}
			if !strings.HasSuffix(provider.prompt, "\ngo on") {
				t.Fatalf("the prompt does not end with the new request: %q", provider.prompt[max(0, len(provider.prompt)-80):])
			}
		})
	}
}
