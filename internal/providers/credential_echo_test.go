package providers

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Twigpine/zero/internal/config"
	"github.com/Twigpine/zero/internal/providers/providerio"
	"github.com/Twigpine/zero/internal/zeroruntime"
)

type failingTransport struct{ err error }

func (transport failingTransport) RoundTrip(*http.Request) (*http.Response, error) {
	return nil, transport.err
}

// TestProvidersRedactEchoedCredentials has the server or the connection error
// quote each configured credential back, whole and split by a control byte.
// Neither the shown message nor the stored cause may keep one.
func TestProvidersRedactEchoedCredentials(t *testing.T) {
	t.Cleanup(providerio.ShrinkBackoffForTest())
	t.Setenv("ZERO_OAUTH_STORAGE", "file")
	t.Setenv("ZERO_OAUTH_TOKENS_PATH", filepath.Join(t.TempDir(), "oauth-tokens.json"))

	const authToken, headerKey, opaque, short = "tok-5f0c1ab2", "gw-77d1e9c4", "tenant-pass-phrase", "pin4"
	split := func(value string) string { return value[:5] + "\x00" + value[5:] }
	message := strings.Join([]string{
		"zero sent token", authToken, split(authToken),
		"and headers", headerKey, split(headerKey), opaque, split(opaque), short, "to the gateway",
	}, " ")

	for name, profile := range map[string]config.ProviderProfile{
		"openai":            {ProviderKind: config.ProviderKindOpenAI, Model: "gpt-4.1"},
		"openai-compatible": {ProviderKind: config.ProviderKindOpenAICompatible, Model: "custom"},
		"anthropic":         {ProviderKind: config.ProviderKindAnthropicCompat, Model: "custom"},
		"google":            {ProviderKind: config.ProviderKindGoogle, Model: "gemini-2.5-pro"},
		"chatgpt":           {CatalogID: "chatgpt", Model: "gpt-5"},
	} {
		for _, status := range []int{0, http.StatusBadRequest, http.StatusUnauthorized, http.StatusTooManyRequests} {
			t.Run(fmt.Sprintf("%s/%d", name, status), func(t *testing.T) {
				server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
					body, _ := json.Marshal(map[string]any{"error": map[string]string{"message": message}})
					w.WriteHeader(status)
					_, _ = w.Write(body)
				}))
				defer server.Close()
				profile.Name = "test"
				profile.BaseURL = server.URL
				profile.AuthHeader = "X-Gateway-Auth"
				profile.AuthHeaderValue = "Token " + authToken
				profile.CustomHeaders = map[string]string{
					"X-Api-Key":     "Key " + headerKey,
					"X-Tenant":      opaque,
					"X-Access-Key":  short,
					"X-Integration": "zero",
				}
				client := server.Client()
				if status == 0 {
					client = &http.Client{Transport: failingTransport{errors.New(message)}}
				}
				provider, err := New(profile, Options{HTTPClient: client})
				if err != nil {
					t.Fatal(err)
				}
				stream, err := provider.StreamCompletion(context.Background(), zeroruntime.CompletionRequest{
					Messages: []zeroruntime.Message{{Role: zeroruntime.MessageRoleUser, Content: "hi"}},
				})
				if err != nil {
					t.Fatal(err)
				}
				var failure zeroruntime.StreamEvent
				for event := range stream {
					if event.Type == zeroruntime.StreamEventError {
						failure = event
					}
				}
				if !strings.Contains(failure.Error, "zero sent token") {
					t.Fatalf("error = %q, want the server's message without its ordinary words masked", failure.Error)
				}
				for _, text := range []string{failure.Error, failure.Cause} {
					visible := strings.ReplaceAll(text, "\x00", "")
					for _, secret := range []string{authToken, headerKey, opaque, short} {
						if strings.Contains(visible, secret) {
							t.Errorf("credential %q survived in %q", secret, text)
						}
					}
				}
			})
		}
	}
}
