package cli

import (
	"bytes"
	"context"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/Twigpine/zero/internal/config"
	"github.com/Twigpine/zero/internal/mcp"
	"github.com/Twigpine/zero/internal/tools"
	"github.com/Twigpine/zero/internal/tui"
	"github.com/Twigpine/zero/internal/zeroruntime"
)

const gitHubModelsGone = "GitHub shut GitHub Models down on 2026-07-30; choose another provider with zero setup or /provider"

func gitHubModelsProfile() config.ProviderProfile {
	return config.ProviderProfile{
		Name:         "github",
		ProviderKind: config.ProviderKindOpenAICompatible,
		CatalogID:    "github",
		BaseURL:      "https://models.inference.ai.azure.com",
		APIKeyEnv:    "GITHUB_TOKEN",
		Model:        "openai/gpt-4.1",
	}
}

func retiredGitHubModelsDeps(t *testing.T, cfg config.FileConfig) appDeps {
	t.Helper()
	path := filepath.Join(t.TempDir(), "zero", "config.json")
	writeProviderOnboardingConfig(t, path, cfg)
	deps := providerEnvSetupDeps(t, path, map[string]string{"GITHUB_TOKEN": "ghp-secret"})
	deps.newProvider = func(profile config.ProviderProfile) (zeroruntime.Provider, error) {
		if profile.CatalogID == "github" {
			t.Fatal("a GitHub Models profile must not reach the provider")
		}
		return &cliFakeProvider{}, nil
	}
	deps.registerMCPTools = func(context.Context, *tools.Registry, config.MCPConfig, mcp.RegisterOptions) (mcpToolRuntime, error) {
		return noopMCPRuntime{}, nil
	}
	return deps
}

func TestCommandsExplainRetiredGitHubModelsProfile(t *testing.T) {
	work := config.ProviderProfile{Name: "work", ProviderKind: config.ProviderKindOpenAI, APIKey: "sk-test", Model: "gpt-6.2-sol"}
	for _, tt := range []struct {
		active   string
		args     []string
		wantCode int
		want     string
	}{
		{"github", []string{"exec", "hello"}, exitProvider, gitHubModelsGone},
		{"github", []string{"doctor"}, exitProvider, gitHubModelsGone},
		{"github", []string{"providers", "check"}, exitProvider, gitHubModelsGone},
		{"github", []string{"providers", "check", "github"}, exitProvider, gitHubModelsGone},
		{"github", []string{"providers", "list"}, exitSuccess, "work"},
		{"github", []string{"providers", "use", "work"}, exitSuccess, "Active provider set to work"},
		{"github", []string{"providers", "remove", "github"}, exitSuccess, "Active provider: work"},
		{"work", []string{"providers", "check", "work"}, exitSuccess, "status: ok"},
		{"work", []string{"providers", "remove", "github"}, exitSuccess, "Active provider: work"},
		{"work", []string{"providers", "add", "github"}, exitUsage, gitHubModelsGone},
		{"work", []string{"providers", "setup", "github"}, exitUsage, gitHubModelsGone},
		{"work", []string{"setup", "github"}, exitCrash, gitHubModelsGone},
	} {
		t.Run(tt.active+" active, "+strings.Join(tt.args, " "), func(t *testing.T) {
			isolateCLIUserState(t)
			deps := retiredGitHubModelsDeps(t, config.FileConfig{
				ActiveProvider: tt.active,
				Providers:      []config.ProviderProfile{gitHubModelsProfile(), work},
			})
			var stdout, stderr bytes.Buffer
			code := runWithDeps(tt.args, &stdout, &stderr, deps)
			if output := stdout.String() + stderr.String(); code != tt.wantCode || !strings.Contains(output, tt.want) {
				t.Fatalf("exit = %d, want %d with %q, output = %q", code, tt.wantCode, tt.want, output)
			}
		})
	}
}

func TestInteractiveStartWithRetiredGitHubModelsActive(t *testing.T) {
	work := config.ProviderProfile{Name: "work", ProviderKind: config.ProviderKindOpenAI, APIKey: "sk-test", Model: "gpt-6.2-sol"}
	for _, tt := range []struct {
		name      string
		args      []string
		providers []config.ProviderProfile
		wantSetup bool
		wantName  string
	}{
		{"another provider works", nil, []config.ProviderProfile{gitHubModelsProfile(), work}, false, "work"},
		{"no other provider", nil, []config.ProviderProfile{gitHubModelsProfile()}, true, ""},
		{"zero setup", []string{"setup"}, []config.ProviderProfile{gitHubModelsProfile()}, true, ""},
	} {
		t.Run(tt.name, func(t *testing.T) {
			isolateCLIUserState(t)
			deps := retiredGitHubModelsDeps(t, config.FileConfig{
				ActiveProvider: "github",
				Providers:      tt.providers,
				MaxTurns:       7,
				KeyBindings:    config.KeyBindingsConfig{TogglePlan: "ctrl+y"},
			})
			var got *tui.Options
			deps.runTUI = func(_ context.Context, options tui.Options) int {
				got = &options
				return exitSuccess
			}
			var stdout, stderr bytes.Buffer
			if code := runWithDeps(tt.args, &stdout, &stderr, deps); code != exitSuccess || got == nil {
				t.Fatalf("exit = %d, want the TUI to start, stderr = %q", code, stderr.String())
			}
			if got.Setup.Visible != tt.wantSetup || got.ProviderName != tt.wantName {
				t.Fatalf("setup = %v, provider = %q, want %v and %q", got.Setup.Visible, got.ProviderName, tt.wantSetup, tt.wantName)
			}
			if tt.wantSetup && got.Setup.Notice != gitHubModelsGone {
				t.Fatalf("setup notice = %q, want %q", got.Setup.Notice, gitHubModelsGone)
			}
			if inTranscript := slices.Contains(got.StartupNotices, gitHubModelsGone); inTranscript == tt.wantSetup {
				t.Fatalf("startup notices = %q, setup = %v", got.StartupNotices, tt.wantSetup)
			}
			if got.AgentOptions.MaxTurns != 7 || got.KeyBindings.TogglePlan != "ctrl+y" {
				t.Fatalf("max turns = %d, toggle plan = %q, want the saved settings", got.AgentOptions.MaxTurns, got.KeyBindings.TogglePlan)
			}
		})
	}
}
