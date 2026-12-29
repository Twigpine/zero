package tui

import (
	"strings"
	"testing"

	"github.com/Twigpine/zero/internal/modelregistry"
	"github.com/Twigpine/zero/internal/providermodeldiscovery"
)

func TestModelContextWindowUsesCachedCatalog(t *testing.T) {
	registry := mustTestModelRegistry(t, testModelEntry("custom-long-context", 12345, []modelregistry.ModelCapability{
		modelregistry.ModelCapabilityChat,
	}))
	m := model{modelCatalog: registry}

	if got := m.modelContextWindow("custom-long-context"); got != 12345 {
		t.Fatalf("modelContextWindow = %d, want 12345", got)
	}
}

// The gauge, /compact and the compaction trigger all read modelContextWindow, so
// it has to be the longest prompt the provider accepts. The picker goes on
// showing the total window of a model.
func TestModelContextWindowIsTheInputLimit(t *testing.T) {
	entry := testModelEntry("listed", 400_000, []modelregistry.ModelCapability{modelregistry.ModelCapabilityChat})
	entry.ContextLimits.MaxInputTokens = 272_000
	discovered := providermodeldiscovery.Model{ID: "discovered", ContextWindow: 400_000, MaxInputTokens: 272_000}
	m := model{
		modelCatalog:              mustTestModelRegistry(t, entry),
		modelPickerLiveByProvider: map[string][]providermodeldiscovery.Model{"openrouter": {discovered}},
	}

	for _, name := range []string{"listed", "discovered"} {
		if got := m.modelContextWindow(name); got != 272_000 {
			t.Errorf("modelContextWindow(%q) = %d, want 272000", name, got)
		}
	}
	if items := providerWizardModelsFromDiscovery([]providermodeldiscovery.Model{discovered}); len(items) != 1 || !strings.Contains(items[0].Meta, "400K") {
		t.Errorf("the model list shows %+v, want the 400K window", items)
	}
}

func TestModelSupportsVisionTUITrustsCachedCatalog(t *testing.T) {
	registry := mustTestModelRegistry(t, testModelEntry("gpt-5-text-only", 12345, []modelregistry.ModelCapability{
		modelregistry.ModelCapabilityChat,
	}))
	m := model{modelName: "gpt-5-text-only", modelCatalog: registry}

	if m.modelSupportsVisionTUI() {
		t.Fatal("catalog-known text-only model must not fall through to vision name heuristic")
	}
}

func TestModelSupportsVisionTUIChecksDiscoveredBeforeHeuristic(t *testing.T) {
	registry := mustTestModelRegistry(t, testModelEntry("custom-known", 12345, []modelregistry.ModelCapability{
		modelregistry.ModelCapabilityChat,
	}))
	m := model{
		modelName:    "gpt-5-text-only",
		modelCatalog: registry,
		modelPickerLiveByProvider: map[string][]providermodeldiscovery.Model{
			"custom": {{ID: "gpt-5-text-only", InputModalities: []string{"text"}}},
		},
	}

	if m.modelSupportsVisionTUI() {
		t.Fatal("discovered text-only model must not fall through to vision name heuristic")
	}
}

func TestModelSupportsVisionTUIFallsBackWhenLiveMetadataOmitsModalities(t *testing.T) {
	registry := mustTestModelRegistry(t, testModelEntry("custom-known", 12345, []modelregistry.ModelCapability{
		modelregistry.ModelCapabilityChat,
	}))
	m := model{
		modelName:    "gpt-5.6-sol",
		modelCatalog: registry,
		modelPickerLiveByProvider: map[string][]providermodeldiscovery.Model{
			"chatgpt": {{ID: "gpt-5.6-sol"}},
		},
	}

	if !m.modelSupportsVisionTUI() {
		t.Fatal("live discovery without modality metadata must fall back to the model capability heuristic")
	}
}

func BenchmarkModelContextWindowLookup(b *testing.B) {
	cachedRegistry, err := modelregistry.DefaultRegistry()
	if err != nil {
		b.Fatalf("load default registry: %v", err)
	}

	b.Run("default_registry_each_call", func(b *testing.B) {
		b.ReportAllocs()
		for b.Loop() {
			registry, err := modelregistry.DefaultRegistry()
			if err != nil {
				b.Fatalf("load default registry: %v", err)
			}
			entry, ok := registry.Resolve("gpt-4.1")
			if !ok || entry.ContextLimits.ContextWindow <= 0 {
				b.Fatal("expected gpt-4.1 context window")
			}
		}
	})

	b.Run("cached_registry", func(b *testing.B) {
		m := model{modelName: "gpt-4.1", modelCatalog: cachedRegistry}
		b.ReportAllocs()
		for b.Loop() {
			if got := m.modelContextWindow(m.modelName); got <= 0 {
				b.Fatal("expected gpt-4.1 context window")
			}
		}
	})
}

func mustTestModelRegistry(t *testing.T, entries ...modelregistry.ModelEntry) modelregistry.Registry {
	t.Helper()
	registry, err := modelregistry.NewRegistry(entries)
	if err != nil {
		t.Fatalf("create test model registry: %v", err)
	}
	return registry
}

func testModelEntry(id string, contextWindow int, capabilities []modelregistry.ModelCapability) modelregistry.ModelEntry {
	return modelregistry.ModelEntry{
		ID:            id,
		DisplayName:   id,
		APIModel:      id,
		Provider:      modelregistry.ProviderOpenAI,
		APIProviders:  []modelregistry.ProviderKind{modelregistry.ProviderOpenAI},
		ContextLimits: modelregistry.ContextLimits{ContextWindow: contextWindow, MaxOutputTokens: 1024},
		Capabilities:  capabilities,
		Cost: modelregistry.ModelCost{
			Currency:           "USD",
			Unit:               "per_1m_tokens",
			InputPerMillion:    1,
			OutputPerMillion:   1,
			Source:             "test",
			SourceLastVerified: "2026-01-01",
		},
		Status:  modelregistry.ModelStatusActive,
		Aliases: []string{id},
	}
}
