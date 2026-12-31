package config

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/Twigpine/zero/internal/fsutil"
)

func TestConfigWithByteOrderMark(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.json")
	content := fsutil.ByteOrderMark + `{"maxTurns":7,"providers":[{"name":"one","provider":"openai-compatible","baseURL":"https://example.com/v1","model":"m"}],"activeProvider":"one"}`
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	resolved, err := Resolve(ResolveOptions{UserConfigPath: path, Env: map[string]string{}})
	if err != nil || resolved.MaxTurns != 7 || resolved.Provider.Name != "one" {
		t.Fatalf("Resolve = %d turns, provider %q, %v", resolved.MaxTurns, resolved.Provider.Name, err)
	}

	// A change from Zero keeps what is in the file.
	profile := ProviderProfile{Name: "two", ProviderKind: ProviderKindOpenAICompatible, BaseURL: "https://example.org/v1", Model: "n"}
	if _, err := UpsertProvider(path, profile, false); err != nil {
		t.Fatal(err)
	}
	if _, err := SetTheme(path, "dark"); err != nil {
		t.Fatal(err)
	}
	cfg, err := loadConfigFile(path)
	if err != nil || cfg.MaxTurns != 7 || len(cfg.Providers) != 2 {
		t.Fatalf("after the change: %d turns, %d providers, %v", cfg.MaxTurns, len(cfg.Providers), err)
	}
}
