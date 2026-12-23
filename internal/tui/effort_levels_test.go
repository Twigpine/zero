package tui

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	tea "charm.land/bubbletea/v2"

	"github.com/Twigpine/zero/internal/config"
	"github.com/Twigpine/zero/internal/modelregistry"
	"github.com/Twigpine/zero/internal/providercatalog"
	"github.com/Twigpine/zero/internal/testutil"
	"github.com/Twigpine/zero/internal/zeroruntime"
)

// None of these models is in the registry, and /model was never opened, so the
// levels can only come from the list on disk.
func TestEffortLevelsComeFromTheListOnDisk(t *testing.T) {
	if !testutil.RunWithModelList(t, `{"openrouter":{"models":{
		"openai/gpt-5.5":{"reasoning":true,"reasoning_options":[{"type":"effort","values":["none","low","medium","high","xhigh"]}]},
		"moonshotai/kimi-k3":{"reasoning":true,"reasoning_options":[{"type":"effort","values":["low","high","max"]}]},
		"openai/gpt-4o":{"reasoning":false}}}}`) {
		return
	}
	modelregistry.EnableModelsDevOverlay()
	profile := config.ProviderProfile{Name: "router", CatalogID: "openrouter", Model: "moonshotai/kimi-k3", APIKey: "k"}
	m := newModel(context.Background(), Options{
		ProviderName:    profile.Name,
		ModelName:       profile.Model,
		Provider:        &fakeProvider{},
		ProviderProfile: profile,
		SavedProviders:  []config.ProviderProfile{profile},
		NewProvider:     func(config.ProviderProfile) (zeroruntime.Provider, error) { return &fakeProvider{}, nil },
	})
	effort := func(level string) string {
		m.input.SetValue("/effort " + level)
		updated, _ := m.Update(testKey(tea.KeyEnter))
		m = updated.(model)
		return m.transientNotice.text
	}
	switchTo := func(model string) string {
		next, text, ok, _, _ := m.switchProviderModel("router", model)
		if !ok {
			t.Fatalf("switch to %s: %s", model, text)
		}
		m = next
		return text
	}

	labels := []string{}
	for _, item := range m.newEffortPicker().items {
		labels = append(labels, item.Value)
	}
	if got := strings.Join(labels, " "); got != "auto low high max" {
		t.Errorf("/effort offers %q for kimi-k3, want auto low high max", got)
	}
	if notice := effort("max"); m.reasoningEffort != "max" || notice != "Reasoning effort: max" {
		t.Errorf("after /effort max the level is %q, notice %q", m.reasoningEffort, notice)
	}
	if effort("medium"); m.reasoningEffort != "max" || !transcriptContains(m.transcript, `"medium" is not supported by moonshotai/kimi-k3`) {
		t.Errorf("kimi-k3 has no medium, the level is now %q", m.reasoningEffort)
	}

	for _, refused := range []string{"medium", "banana"} {
		if _, card := m.handleEffortCommand(refused); !strings.Contains(card, "active effort: max") {
			t.Errorf("/effort %s is refused, but the card does not show max:\n%s", refused, card)
		}
	}

	// A level does not follow the session to a model without it.
	if text := switchTo("openai/gpt-5.5"); m.reasoningEffort != "" || !strings.Contains(text, "effort auto (reset)") {
		t.Errorf("max is still set on gpt-5.5: level %q, %q", m.reasoningEffort, text)
	}
	if effort("xhigh"); m.reasoningEffort != "xhigh" {
		t.Errorf("after /effort xhigh the level is %q", m.reasoningEffort)
	}
	if switchTo("openai/gpt-4o"); m.reasoningEffort != "" {
		t.Errorf("%s is still set on a model without reasoning", m.reasoningEffort)
	}

	// Nobody knows this one, so the user decides, as with zero exec.
	switchTo("acme/new")
	if card := m.effortText(); !strings.Contains(card, "not known for active model") {
		t.Errorf("/effort list says %q", card)
	}
	if notice := effort("high"); m.reasoningEffort != "high" || notice != "Reasoning effort: high · not known whether acme/new has it" {
		t.Errorf("after /effort high the level is %q, notice %q", m.reasoningEffort, notice)
	}
	if effort("none"); m.reasoningEffort != "high" {
		t.Errorf("none is not a level that can be sent, got %q", m.reasoningEffort)
	}
	if _, card := m.handleEffortCommand("none"); !strings.Contains(card, "active effort: high") || !strings.Contains(card, "Use /effort auto") {
		t.Errorf("/effort none does not say that high is still set and how to clear it:\n%s", card)
	}
}

// The provider wizard and the first setup choose a model too.
func TestNewProviderDropsAnEffortItsModelLacks(t *testing.T) {
	t.Setenv(config.ActiveProviderEnv, "")
	t.Setenv("ZERO_CRED_STORAGE", "encrypted-file") // the wizard stores the key
	setup := newModel(context.Background(), Options{ReasoningEffort: "high", Setup: SetupOptions{
		Visible:   true,
		Providers: []SetupProviderOption{{ID: "openai", Name: "OpenAI", DefaultModel: "gpt-4.1"}},
		Save: func(SetupSelection) (SetupResult, error) {
			return SetupResult{Provider: config.ProviderProfile{Name: "openai", CatalogID: "openai", Model: "gpt-4.1"}}, nil
		},
	}})
	setup.setup.stage = setupStageReady
	updated, _ := setup.completeSetup()
	if got := updated.(model); got.modelName != "gpt-4.1" || got.reasoningEffort != "" {
		t.Errorf("after the setup: model %q, effort %q, want gpt-4.1 without effort", got.modelName, got.reasoningEffort)
	}

	openAI, err := providercatalog.Require("openai")
	if err != nil {
		t.Fatal(err)
	}
	configPath := filepath.Join(t.TempDir(), "config.json")
	if err := os.WriteFile(configPath, []byte(`{"providers":[]}`), 0o600); err != nil {
		t.Fatal(err)
	}
	wizard := newModel(context.Background(), Options{ReasoningEffort: "high", UserConfigPath: configPath})
	wizard.providerWizard = &providerWizardState{
		step:        providerWizardStepDone,
		providers:   []providercatalog.Descriptor{openAI},
		models:      []providerWizardModel{{ID: "gpt-4.1"}},
		modelSource: "live",
		apiKey:      "k",
	}
	got, _ := wizard.applyProviderWizard()
	if got.modelName != "gpt-4.1" || got.reasoningEffort != "" {
		t.Errorf("after the wizard: model %q, effort %q, want gpt-4.1 without effort", got.modelName, got.reasoningEffort)
	}
}
