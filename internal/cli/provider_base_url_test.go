package cli

import (
	"bytes"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Twigpine/zero/internal/config"
)

// A base URL that no later command can use must be refused before it is saved:
// a saved profile the resolver rejects breaks every command that reads config.
func TestProviderCommandsRefuseUnusableBaseURL(t *testing.T) {
	commands := map[string][]string{
		"setup":           {"setup"},
		"providers add":   {"providers", "add"},
		"providers setup": {"providers", "setup"},
	}
	cases := []struct {
		name, provider, baseURL, want string
	}{
		{"openai proxy", "openai", "https://proxy.example/v1", "custom-openai-compatible"},
		{"anthropic proxy", "anthropic", "https://proxy.example", "custom-anthropic-compatible"},
		{"google proxy", "google", "https://proxy.example", "requires official baseURL"},
		{"official endpoint on a compatible provider", "mistral", config.OpenAIBaseURL, "requires custom baseURL"},
		{"no scheme", "ollama", "localhost:11434/v1", "want a full URL"},
		{"no scheme, IP address", "ollama", "127.0.0.1:11434/v1", "want a full URL"},
		{"not a URL", "mistral", "notaurl", "want a full URL"},
		{"other scheme", "ollama", "ftp://localhost/v1", "want a full URL"},
		{"no host", "custom-anthropic-compatible", "http:///v1", "want a full URL"},
		{"port without a host", "ollama", "http://:8080/v1", "want a full URL"},
		{"port out of range", "ollama", "http://127.0.0.1:65536/v1", "want a full URL"},
		{"port zero", "ollama", "http://127.0.0.1:0/v1", "want a full URL"},
		{"query", "ollama", "http://localhost:8080/v1?key=x", "without a query or fragment"},
		{"empty query", "custom-anthropic-compatible", "http://localhost:8080?", "without a query or fragment"},
		{"fragment", "mistral", "https://proxy.example/v1#main", "without a query or fragment"},
	}
	for command, prefix := range commands {
		for _, tc := range cases {
			t.Run(command+"/"+tc.name, func(t *testing.T) {
				isolateCLIUserState(t)
				configPath := filepath.Join(t.TempDir(), "config.json")
				args := append(append([]string{}, prefix...), tc.provider, "--base-url", tc.baseURL)
				var stdout, stderr bytes.Buffer

				if code := runWithDeps(args, &stdout, &stderr, providerSetupDeps(configPath)); code == exitSuccess {
					t.Fatalf("%v succeeded: %s", args, stdout.String())
				}
				if !strings.Contains(stderr.String(), tc.want) {
					t.Fatalf("stderr = %q, want it to contain %q", stderr.String(), tc.want)
				}
				if _, err := os.Stat(configPath); !errors.Is(err, fs.ErrNotExist) {
					t.Fatalf("config was written for a refused base URL (stat error %v)", err)
				}
			})
		}
	}
}

func TestSetupKeepsUsableBaseURL(t *testing.T) {
	for _, tc := range []struct{ provider, baseURL string }{
		{"openai", config.OpenAIBaseURL + "/"},
		{"anthropic", config.AnthropicBaseURL},
		{"google", config.GoogleBaseURL},
		{"ollama", "http://192.168.1.20:11434/v1"},
		{"mistral", "https://proxy.example/v1"},
		{"custom-openai-compatible", "HTTP://localhost:8080/v1"},
		{"custom-anthropic-compatible", "http://[::1]:8080"},
	} {
		t.Run(tc.provider, func(t *testing.T) {
			isolateCLIUserState(t)
			configPath := filepath.Join(t.TempDir(), "config.json")
			var stdout, stderr bytes.Buffer

			if code := runWithDeps([]string{"setup", tc.provider, "--base-url", tc.baseURL}, &stdout, &stderr, providerSetupDeps(configPath)); code != exitSuccess {
				t.Fatalf("exit code %d: %s", code, stderr.String())
			}
			cfg := readFileConfig(t, configPath)
			if len(cfg.Providers) != 1 || cfg.Providers[0].BaseURL != tc.baseURL {
				t.Fatalf("providers = %#v, want base URL %q saved", cfg.Providers, tc.baseURL)
			}
			if err := config.ValidateProviderProfile(cfg.Providers[0]); err != nil {
				t.Fatalf("saved profile does not resolve: %v", err)
			}
		})
	}
}
