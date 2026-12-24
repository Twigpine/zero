package providers

import (
	"bytes"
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

// echoProfiles has one profile for each way to read an answer.
var echoProfiles = map[string]config.ProviderProfile{
	"openai":            {ProviderKind: config.ProviderKindOpenAI, Model: "gpt-4.1"},
	"openai-compatible": {ProviderKind: config.ProviderKindOpenAICompatible, Model: "custom"},
	"anthropic":         {ProviderKind: config.ProviderKindAnthropicCompat, Model: "custom"},
	"google":            {ProviderKind: config.ProviderKindGoogle, Model: "gemini-2.5-pro"},
	"chatgpt":           {CatalogID: "chatgpt", Model: "gpt-5"},
}

// TestProvidersRedactEchoedCredentials has the server or the connection error
// quote each configured credential back, whole and split by a control byte.
// Neither the shown message nor the stored cause may keep one.
func TestProvidersRedactEchoedCredentials(t *testing.T) {
	t.Cleanup(providerio.ShrinkBackoffForTest())
	t.Setenv("ZERO_OAUTH_STORAGE", "file")
	t.Setenv("ZERO_OAUTH_TOKENS_PATH", filepath.Join(t.TempDir(), "oauth-tokens.json"))

	const authToken, headerKey, opaque, short = "tok-5f0c1ab2", "gw-77d1e9c4", "tenant-pass-phrase", "pin4"
	// JSON can escape characters of the first one. The second one is not configured, so
	// only the word before it gives it away.
	const escaped, oauthToken = "gw/&9e3b", "oat-2c4d6e8f0a1b3c5d"
	split := func(value string) string { return value[:5] + "\x00" + value[5:] }
	message := strings.Join([]string{
		"zero sent token", authToken, split(authToken),
		"and headers", headerKey, split(headerKey), opaque, split(opaque), short, escaped,
		"to the gateway with Authorization: Bearer", oauthToken,
	}, " ")

	for name, profile := range echoProfiles {
		for _, status := range []int{0, http.StatusOK, http.StatusBadRequest, http.StatusUnauthorized, http.StatusTooManyRequests} {
			t.Run(fmt.Sprintf("%s/%d", name, status), func(t *testing.T) {
				server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
					body, _ := json.Marshal(map[string]any{"error": map[string]string{"message": message}})
					w.WriteHeader(status)
					_, _ = w.Write(bytes.ReplaceAll(body, []byte("/"), []byte(`\/`)))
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
					"X-Gateway-Key": escaped,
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
					for _, secret := range []string{authToken, headerKey, opaque, short, "9e3b", oauthToken} {
						if strings.Contains(visible, secret) {
							t.Errorf("credential %q survived in %q", secret, text)
						}
					}
				}
			})
		}
	}
}

// A server can send an error as plain JSON with status 200. Every provider has to handle
// it like the same error inside a stream.
func TestProvidersTakeAPlainJSONError(t *testing.T) {
	t.Cleanup(providerio.ShrinkBackoffForTest())
	t.Setenv("ZERO_OAUTH_STORAGE", "file")
	t.Setenv("ZERO_OAUTH_TOKENS_PATH", filepath.Join(t.TempDir(), "oauth-tokens.json"))
	for name, profile := range echoProfiles {
		for _, tc := range []struct {
			body, want string
			requests   int
		}{
			{`{"error":{"code":429,"type":"rate_limit_error","message":"refused"}}`, "rate limit error: refused", 6},
			{`{"error":{"code":"no_balance","message":"refused"}}`, "refused", 1},
			{`{"error":"refused"}`, "provider error: refused", 1},
		} {
			t.Run(name+"/"+tc.body, func(t *testing.T) {
				requests := 0
				server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
					requests++
					_, _ = w.Write([]byte(tc.body))
				}))
				defer server.Close()
				profile.Name, profile.BaseURL, profile.APIKey = "test", server.URL, "gateway-key"
				got := streamError(t, profile, server.Client())
				if !strings.HasSuffix(got, tc.want) || !strings.Contains(got, "error: ") || strings.Contains(got, "JSON") || requests != tc.requests {
					t.Errorf("error = %q after %d requests, want %q after %d", got, requests, tc.want, tc.requests)
				}
			})
		}
	}
}

func streamError(t *testing.T, profile config.ProviderProfile, client *http.Client) string {
	t.Helper()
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
	return zeroruntime.CollectStream(context.Background(), stream).Error
}

// An answer with status 200 that is not an event stream is shown, but only its beginning
// unless it is an error. A credential must not show because a control character splits
// it, because it is escaped or next to punctuation, or because the quote ends inside it.
func TestQuotedAnswerShowsNoPartOfACredential(t *testing.T) {
	const key = "gateway/key&5f0c1ab2"
	for name, tc := range map[string]struct{ body, want string }{
		"split token":                 {"\x1b[2J Bearer abcdefgh\x00ijkl\u200b12345 is not known", "Bearer [REDACTED] is not known"},
		"key at the end of the quote": {strings.Repeat("a", 285) + " " + key + strings.Repeat(" b", 5000), "a [REDACTED] b b…"},
		"escaped key in JSON":         {`{"detail":"\"gateway\/key\u00265f0c\u200b1ab2\" is not known"}`, `{"detail":""[REDACTED]" is not known"}`},
		"key in cut JSON":             {`{"detail":"gateway\/key\u00265f0c1ab2 is not known`, `{"detail":"[REDACTED] is not known`},
		"token in JSON":               {`[{"detail":"Bearer abcdefghijkl12345"}]`, `[{"detail":"Bearer [REDACTED]"}]`},
		"split token in an error":     {`{"error":"Bearer abcdefgh\u200bijkl12345 is not known"}`, "provider error: Bearer [REDACTED] is not known"},
		"error without a message":     {`{"error":{"detail":"gateway\/key\u00265f0c1ab2"}}`, `provider error: {"error":{"detail":"[REDACTED]"}}`},
		"Windows path":                {`cannot open C:\temp\new`, `cannot open C:\temp\new`},
		"token and key in a page":     {"<p>Bearer abcdefghijkl12345</p><p>gateway/key&amp;5f0c1ab2</p>", "<p>Bearer [REDACTED]</p><p>[REDACTED]</p>"},
	} {
		t.Run(name, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				_, _ = w.Write([]byte(tc.body))
			}))
			defer server.Close()
			got := streamError(t, config.ProviderProfile{
				Name: "test", ProviderKind: config.ProviderKindOpenAICompatible, Model: "custom", BaseURL: server.URL, APIKey: key,
			}, server.Client())
			if !strings.HasSuffix(got, tc.want) || strings.ContainsAny(got, "\x00\x1b\u200b") {
				t.Errorf("error = %q, want it to end with %q and without control characters", got, tc.want)
			}
		})
	}
}
