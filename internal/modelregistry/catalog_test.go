package modelregistry

import (
	"math"
	"slices"
	"strings"
	"testing"

	"github.com/Twigpine/zero/internal/zeroruntime"
)

func TestDefaultRegistryCoversM1ModelCatalog(t *testing.T) {
	registry, err := DefaultRegistry()
	if err != nil {
		t.Fatalf("DefaultRegistry returned error: %v", err)
	}

	models := registry.List(ListOptions{})
	if len(models) < 10 {
		t.Fatalf("default registry has %d active/preview models, want at least 10", len(models))
	}
	for _, model := range models {
		if model.Status == ModelStatusDeprecated {
			t.Fatalf("List without include deprecated returned deprecated model %q", model.ID)
		}
		if model.ID == "" || model.DisplayName == "" || model.APIModel == "" {
			t.Fatalf("model should expose complete identity metadata: %#v", model)
		}
		if model.ContextLimits.ContextWindow <= 0 || model.ContextLimits.MaxOutputTokens <= 0 {
			t.Fatalf("model should expose context limits: %#v", model)
		}
		if !model.Supports(ModelCapabilityChat) || !model.Supports(ModelCapabilityStreaming) {
			t.Fatalf("model %q should expose chat and streaming capabilities", model.ID)
		}
		if model.Cost.Currency != "USD" || model.Cost.Unit != "per_1m_tokens" {
			t.Fatalf("model %q should expose USD token pricing: %#v", model.ID, model.Cost)
		}
		if !strings.HasPrefix(model.Cost.Source, "https://") {
			t.Fatalf("model %q should expose source URL: %#v", model.ID, model.Cost)
		}
	}

	providers := map[ProviderKind]bool{}
	for _, model := range models {
		providers[model.Provider] = true
	}
	for _, provider := range []ProviderKind{ProviderOpenAI, ProviderAnthropic, ProviderGoogle} {
		if !providers[provider] {
			t.Fatalf("default registry missing provider %q", provider)
		}
	}

	if _, err := registry.Require("gpt-4-turbo"); err != nil {
		t.Fatalf("deprecated models should remain resolvable for migration/history: %v", err)
	}
	if !containsModelID(registry.List(ListOptions{IncludeDeprecated: true}), "gpt-4-turbo") {
		t.Fatal("include deprecated list should retain migration metadata")
	}
	if DefaultModelID != "gpt-6.2-sol" {
		t.Fatalf("DefaultModelID = %q, want gpt-6.2-sol", DefaultModelID)
	}

	haiku, err := registry.Require("claude-haiku-4.5")
	if err != nil {
		t.Fatalf("claude-haiku-4.5 should be resolvable: %v", err)
	}
	if haiku.APIModel != "claude-haiku-4-5-20251001" {
		t.Fatalf("claude-haiku-4.5 API model = %q, want claude-haiku-4-5-20251001", haiku.APIModel)
	}
	if haiku.ContextLimits.ContextWindow != 200_000 || haiku.ContextLimits.MaxOutputTokens != 64_000 {
		t.Fatalf("claude-haiku-4.5 limits = %#v, want 200k context and 64k max output", haiku.ContextLimits)
	}
}

func TestDefaultRegistryResolvesAliasesAndStableFilters(t *testing.T) {
	registry, err := DefaultRegistry()
	if err != nil {
		t.Fatalf("DefaultRegistry returned error: %v", err)
	}

	if id, ok := registry.ResolveID(" OPENAI:GPT-4.1 "); !ok || id != "gpt-4.1" {
		t.Fatalf("ResolveID(openai alias) = %q/%v, want gpt-4.1/true", id, ok)
	}
	if id, ok := registry.ResolveID("sonnet-4.5"); !ok || id != "claude-sonnet-4.5" {
		t.Fatalf("ResolveID(sonnet alias) = %q/%v, want claude-sonnet-4.5/true", id, ok)
	}
	if id, ok := registry.ResolveID("gemini-flash"); !ok || id != "gemini-2.5-flash" {
		t.Fatalf("ResolveID(gemini alias) = %q/%v, want gemini-2.5-flash/true", id, ok)
	}
	if _, ok := registry.ResolveID("gpt-latest"); ok {
		t.Fatal("registry should not expose speculative latest aliases")
	}

	for _, model := range registry.ListByProvider(ProviderOpenAI) {
		if model.Provider != ProviderOpenAI {
			t.Fatalf("ListByProvider(openai) returned %q", model.Provider)
		}
	}

	visionModels := registry.ListByCapability(ModelCapabilityVision)
	if len(visionModels) == 0 {
		t.Fatal("expected at least one vision model")
	}
	for _, model := range visionModels {
		if !model.Supports(ModelCapabilityVision) {
			t.Fatalf("ListByCapability(vision) returned model without vision: %#v", model)
		}
	}
	if !registry.SupportsCapability("gemini-2.5-pro", ModelCapabilityReasoning) {
		t.Fatal("gemini-2.5-pro should expose reasoning capability")
	}
}

func TestCurrentGoogleModels(t *testing.T) {
	registry, err := DefaultRegistry()
	if err != nil {
		t.Fatal(err)
	}
	for id, want := range map[string]struct {
		efforts               []ReasoningEffort
		effort                ReasoningEffort
		input, cached, output float64
	}{
		"gemini-3.8-flash":      {[]ReasoningEffort{"low", "medium", "high"}, "medium", 1.5, 0.15, 7.5},
		"gemini-4-carbon":       {[]ReasoningEffort{"low", "medium", "high"}, "medium", 4, 0.2, 20},
		"gemini-3.5-flash-lite": {[]ReasoningEffort{"minimal", "low", "medium", "high"}, "minimal", 0.3, 0.03, 2.5},
	} {
		entry, err := registry.Require("google:" + id)
		if err != nil {
			t.Fatal(err)
		}
		if !slices.Equal(entry.ReasoningEfforts, want.efforts) || entry.DefaultReasoningEffort != want.effort {
			t.Errorf("%s: efforts %v, default %q", id, entry.ReasoningEfforts, entry.DefaultReasoningEffort)
		}
		if cost := entry.Cost; cost.InputPerMillion != want.input || cost.CachedInputPerMillion != want.cached || cost.OutputPerMillion != want.output {
			t.Errorf("%s costs %+v", id, cost)
		}
		if entry.APIModel != id || entry.ContextLimits.ContextWindow != 1_048_576 || entry.ContextLimits.MaxOutputTokens != 65_536 {
			t.Errorf("%s: API name %q, limits %+v", id, entry.APIModel, entry.ContextLimits)
		}
		if !entry.Supports(ModelCapabilityVision) || !entry.Supports(ModelCapabilityToolCalling) {
			t.Errorf("%s: capabilities %v", id, entry.Capabilities)
		}
	}
}

func TestDefaultRegistryReasoningAndProviderAssertions(t *testing.T) {
	registry, err := DefaultRegistry()
	if err != nil {
		t.Fatalf("DefaultRegistry returned error: %v", err)
	}

	efforts := registry.ReasoningEfforts("gemini-2.5-pro")
	wantEfforts := []ReasoningEffort{ReasoningEffortLow, ReasoningEffortMedium, ReasoningEffortHigh}
	if len(efforts) != len(wantEfforts) {
		t.Fatalf("ReasoningEfforts length = %d, want %d: %#v", len(efforts), len(wantEfforts), efforts)
	}
	for index, effort := range wantEfforts {
		if efforts[index] != effort {
			t.Fatalf("ReasoningEfforts[%d] = %q, want %q", index, efforts[index], effort)
		}
	}
	if efforts := registry.ReasoningEfforts("gpt-4o"); len(efforts) != 0 {
		t.Fatalf("gpt-4o reasoning efforts = %#v, want empty", efforts)
	}

	model, err := registry.RequireProvider("gpt-4.1", ProviderOpenAI)
	if err != nil {
		t.Fatalf("RequireProvider(openai) returned error: %v", err)
	}
	if model.ID != "gpt-4.1" {
		t.Fatalf("RequireProvider returned %q, want gpt-4.1", model.ID)
	}
	if _, err := registry.RequireProvider("gpt-4.1", ProviderAnthropic); err == nil {
		t.Fatal("RequireProvider should reject provider mismatches")
	} else if !strings.Contains(err.Error(), "belongs to openai") {
		t.Fatalf("provider mismatch error = %q, want belongs to openai", err.Error())
	}
	if _, err := registry.Require("unknown-model"); err == nil {
		t.Fatal("Require should reject unknown models")
	} else if !strings.Contains(err.Error(), "unknown Zero model") {
		t.Fatalf("unknown model error = %q, want unknown Zero model", err.Error())
	}
}

func TestDefaultRegistryResolvesFuzzyMatchPatterns(t *testing.T) {
	registry, err := DefaultRegistry()
	if err != nil {
		t.Fatalf("DefaultRegistry returned error: %v", err)
	}
	cases := map[string]string{
		"sonnet 4.5": "claude-sonnet-4.5",
		"Sonnet 4.5": "claude-sonnet-4.5",
		"opus 4.1":   "claude-opus-4.1",
		"Sonnet 5.6": "claude-sonnet-5-6",
		"opus 5.6":   "claude-opus-5-6",
		"opus5.5":    "claude-opus-5-5",
		"haiku 5.5":  "claude-haiku-5-5",
		"gemini pro": "gemini-2.5-pro",
	}
	for input, want := range cases {
		model, ok := registry.Resolve(input)
		if !ok || model.ID != want {
			t.Fatalf("Resolve(%q) = %q/%v, want %q", input, model.ID, ok, want)
		}
	}
}

func TestDefaultRegistryDeprecatedModelsRedirect(t *testing.T) {
	registry, err := DefaultRegistry()
	if err != nil {
		t.Fatalf("DefaultRegistry returned error: %v", err)
	}
	cases := map[string]string{
		"claude-haiku-3.5": "claude-haiku-5-5",
	}
	for input, want := range cases {
		model, notice, ok := registry.ResolveWithFallback(input)
		if !ok {
			t.Fatalf("ResolveWithFallback(%q) failed", input)
		}
		if model.ID != want {
			t.Fatalf("ResolveWithFallback(%q) = %q, want fallback %q", input, model.ID, want)
		}
		if notice == "" {
			t.Fatalf("ResolveWithFallback(%q) should return a deprecation notice", input)
		}
	}
}

func TestDefaultRegistryReasoningModelsHaveDefaultEffort(t *testing.T) {
	registry, err := DefaultRegistry()
	if err != nil {
		t.Fatalf("DefaultRegistry returned error: %v", err)
	}
	for _, id := range []string{"claude-sonnet-4.5", "claude-opus-4.1", "gemini-2.5-pro", "gemini-3.8-flash", "gemini-3.5-flash-lite", "gemini-4-carbon"} {
		model, err := registry.Require(id)
		if err != nil {
			t.Fatalf("Require(%q) returned error: %v", id, err)
		}
		if model.DefaultReasoningEffort == "" {
			t.Fatalf("reasoning model %q should declare a default reasoning effort", id)
		}
		if !reasoningEffortAllowedIn(model.ReasoningEfforts, model.DefaultReasoningEffort) {
			t.Fatalf("model %q default effort %q is not among supported efforts %v", id, model.DefaultReasoningEffort, model.ReasoningEfforts)
		}
	}
}

func reasoningEffortAllowedIn(efforts []ReasoningEffort, want ReasoningEffort) bool {
	for _, effort := range efforts {
		if effort == want {
			return true
		}
	}
	return false
}

func TestDefaultRegistryUpgradeTargets(t *testing.T) {
	registry, err := DefaultRegistry()
	if err != nil {
		t.Fatalf("DefaultRegistry returned error: %v", err)
	}

	// Seeded escalation chains across the concrete catalog ids.
	chains := map[string]string{
		"claude-haiku-5-5":      "claude-sonnet-5-6",
		"claude-sonnet-5-6":     "claude-opus-5-5",
		"claude-haiku-4.5":      "claude-sonnet-5-6",
		"claude-sonnet-4.5":     "claude-opus-5-5",
		"gpt-6-luna":            "gpt-6.1-terra",
		"gpt-6.1-terra":         "gpt-6.2-sol",
		"gemini-2.5-flash-lite": "gemini-3.8-flash",
		"gemini-2.5-flash":      "gemini-3.8-flash",
		"gemini-3.5-flash-lite": "gemini-3.8-flash",
		"gemini-3.8-flash":      "gemini-4-carbon",
	}
	for source, want := range chains {
		target, ok := registry.UpgradeTarget(source)
		if !ok {
			t.Fatalf("UpgradeTarget(%q) returned no target, want %q", source, want)
		}
		if target.ID != want {
			t.Fatalf("UpgradeTarget(%q) = %q, want %q", source, target.ID, want)
		}
	}

	// Top-tier models declare no escalation target.
	for _, topTier := range []string{"claude-opus-5-6", "claude-opus-5-5", "gpt-6.2-sol", "gemini-4-carbon"} {
		if target, ok := registry.UpgradeTarget(topTier); ok {
			t.Fatalf("top-tier model %q should have no upgrade target, got %q", topTier, target.ID)
		}
	}

	// The seeded field is present on the decorated entry, not only via the method.
	haiku, err := registry.Require("claude-haiku-4.5")
	if err != nil {
		t.Fatalf("Require(claude-haiku-4.5) returned error: %v", err)
	}
	if haiku.UpgradeTargetID != "claude-sonnet-5-6" {
		t.Fatalf("claude-haiku-4.5 UpgradeTargetID = %q, want claude-sonnet-5-6", haiku.UpgradeTargetID)
	}
}

func containsModelID(models []ModelEntry, id string) bool {
	for _, model := range models {
		if model.ID == id {
			return true
		}
	}
	return false
}

func TestGPT6Models(t *testing.T) {
	registry, err := DefaultRegistry()
	if err != nil {
		t.Fatal(err)
	}
	for _, test := range []struct {
		id          string
		short, long float64 // 100,000 and 300,000 input tokens, 10,000 of them cached, and 10,000 output tokens
	}{
		{"gpt-6.3-astra", 0.09*8 + 0.01*0.4 + 0.01*40, 0.29*16 + 0.01*0.8 + 0.01*60},
		{"gpt-6.2-sol", 0.09*2 + 0.01*0.1 + 0.01*10, 0.29*4 + 0.01*0.2 + 0.01*15},
		{"gpt-6.1-terra", 0.09*1 + 0.01*0.05 + 0.01*5, 0.29*2 + 0.01*0.1 + 0.01*7.5},
		{"gpt-6-luna", 0.09*0.1 + 0.01*0.01 + 0.01*0.5, 0.29*0.2 + 0.01*0.02 + 0.01*0.75},
	} {
		entry, err := registry.Require(test.id)
		if err != nil {
			t.Error(err)
			continue
		}
		if limits := entry.ContextLimits; limits.ContextWindow != 1_050_000 || limits.MaxInputTokens != 922_000 || limits.MaxOutputTokens != 128_000 {
			t.Errorf("%s: limits %+v", test.id, limits)
		}
		if want := []ReasoningEffort{"low", "medium", "high", "xhigh", "max"}; !slices.Equal(entry.ReasoningEfforts, want) {
			t.Errorf("%s: efforts %v, want %v", test.id, entry.ReasoningEfforts, want)
		}
		if !SupportsVision(registry, test.id) || !SupportsVision(Registry{}, test.id) {
			t.Errorf("%s does not take images", test.id)
		}
		for input, want := range map[int]float64{100_000: test.short, 300_000: test.long} {
			cost, err := CalculateCost(entry, zeroruntime.Usage{InputTokens: input, CachedInputTokens: 10_000, OutputTokens: 10_000})
			if err != nil || math.Abs(cost.TotalCost-want) > 1e-9 {
				t.Errorf("%s: %d input tokens cost %v, want %v, err = %v", test.id, input, cost.TotalCost, want, err)
			}
		}
		written, err := CalculateCost(entry, zeroruntime.Usage{InputTokens: 100_000, CacheWriteTokens: 100_000})
		plain, _ := CalculateCost(entry, zeroruntime.Usage{InputTokens: 100_000})
		if err != nil || math.Abs(written.TotalCost-1.25*plain.TotalCost) > 1e-9 {
			t.Errorf("%s: writing the cache costs %v, want a quarter more than %v", test.id, written.TotalCost, plain.TotalCost)
		}
	}
}

func TestCurrentAnthropicModels(t *testing.T) {
	registry, err := DefaultRegistry()
	if err != nil {
		t.Fatal(err)
	}
	for _, test := range []struct {
		id          string
		short, long float64 // 100,000 and 300,000 input tokens, 10,000 of them cached, and 10,000 output tokens
	}{
		{"claude-sonnet-5-6", 0.09*2 + 0.01*0.1 + 0.01*10, 0.29*2 + 0.01*0.1 + 0.01*10},
		{"claude-opus-5-6", 0.09*4 + 0.01*0.2 + 0.01*20, 0.29*4 + 0.01*0.2 + 0.01*20},
		{"claude-opus-5-5", 0.09*4 + 0.01*0.2 + 0.01*20, 0.29*4 + 0.01*0.2 + 0.01*20},
		{"claude-haiku-5-5", 0.09*0.1 + 0.01*0.01 + 0.01*0.5, 0.29*0.5 + 0.01*0.05 + 0.01*2.5},
	} {
		entry, err := registry.Require(test.id)
		if err != nil {
			t.Error(err)
			continue
		}
		last := strings.LastIndexByte(test.id, '-')
		dotted, _ := registry.Get(test.id[:last] + "." + test.id[last+1:])
		if dotted.ID != test.id || entry.APIModel != test.id || entry.Status != ModelStatusActive {
			t.Errorf("%s: with a dot %q, sent as %q, status %q", test.id, dotted.ID, entry.APIModel, entry.Status)
		}
		if limits := entry.ContextLimits; limits.PromptLimit() != 1_000_000 || limits.MaxOutputTokens != 128_000 {
			t.Errorf("%s: limits %+v", test.id, limits)
		}
		if want := []ReasoningEffort{"low", "medium", "high", "xhigh", "max"}; !slices.Equal(entry.ReasoningEfforts, want) || entry.DefaultReasoningEffort != "medium" {
			t.Errorf("%s: efforts %v, default %q", test.id, entry.ReasoningEfforts, entry.DefaultReasoningEffort)
		}
		for input, want := range map[int]float64{100_000: test.short, 300_000: test.long} {
			cost, err := CalculateCost(entry, zeroruntime.Usage{InputTokens: input, CachedInputTokens: 10_000, OutputTokens: 10_000})
			if err != nil || math.Abs(cost.TotalCost-want) > 1e-9 {
				t.Errorf("%s: %d input tokens cost %v, want %v, err = %v", test.id, input, cost.TotalCost, want, err)
			}
			written, _ := CalculateCost(entry, zeroruntime.Usage{InputTokens: input, CacheWriteTokens: input})
			plain, _ := CalculateCost(entry, zeroruntime.Usage{InputTokens: input})
			if math.Abs(written.TotalCost-1.25*plain.TotalCost) > 1e-9 {
				t.Errorf("%s: writing the cache costs %v, want a quarter more than %v", test.id, written.TotalCost, plain.TotalCost)
			}
		}
	}
}

// The ChatGPT login has models of the same names with limits of its own.
func TestRegistryForProvider(t *testing.T) {
	registry, err := DefaultRegistry()
	if err != nil {
		t.Fatal(err)
	}
	for catalogID, want := range map[string]bool{"": true, "openai": true, "openrouter": true, "chatgpt": false, " ChatGPT ": false, "chatgpt-proxy": false} {
		scoped := registry.ForProvider(catalogID)
		if _, ok := scoped.Get("gpt-6.2-sol"); ok != want {
			t.Errorf("%q: Get found the entry = %t, want %t", catalogID, ok, want)
		}
		if _, ok := scoped.Resolve("openai:gpt-6.2-sol"); ok != want {
			t.Errorf("%q: Resolve found the entry = %t, want %t", catalogID, ok, want)
		}
		if got := containsModelID(scoped.List(ListOptions{IncludeDeprecated: true}), "gpt-6.2-sol"); got != want {
			t.Errorf("%q: List has the entry = %t, want %t", catalogID, got, want)
		}
		if _, ok := scoped.Get("claude-haiku-4.5"); !ok {
			t.Errorf("%q: the models of other vendors are gone", catalogID)
		}
	}
	if _, ok := registry.Get("gpt-6.2-sol"); !ok {
		t.Error("ForProvider changed the registry itself")
	}
}
