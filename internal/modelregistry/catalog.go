package modelregistry

import (
	"fmt"
	"strings"
)

const DefaultModelID = "gpt-6.2-sol"

// FallbackContextWindow is the assumed context window (max input tokens) for a
// model that isn't in the curated registry and wasn't resolved from live provider
// discovery — e.g. proxy/custom models like the GPT-5 Codex, xAI, or Ollama-cloud
// variants. A positive value here is what enables agent-loop compaction (both the
// proactive 70% trigger and the reactive post-overflow recovery) for those models;
// without it compaction stays disabled and long sessions overflow. It is only a
// backstop: an exact window from the registry or live discovery always wins.
const FallbackContextWindow = 200_000

// AgentContextWindow turns a resolved context window into the value used to enable
// agent-loop compaction: the resolved window when known, else FallbackContextWindow
// so compaction is enabled even for uncatalogued models. Kept separate from the
// raw resolver so display gauges still show nothing (not a guessed denominator)
// when the real window is unknown.
func AgentContextWindow(resolved int) int {
	if resolved <= 0 {
		return FallbackContextWindow
	}
	return resolved
}

const sourceLastVerified = "2026-06-04"

const (
	openAIPricingSource    = "https://platform.openai.com/docs/pricing/"
	anthropicPricingSource = "https://platform.claude.com/docs/en/about-claude/pricing"
	googlePricingSource    = "https://ai.google.dev/gemini-api/docs/pricing"
)

type ListOptions struct {
	IncludeDeprecated bool
	Provider          ProviderKind
	Capability        ModelCapability
}

func DefaultRegistry() (Registry, error) {
	return NewRegistry(DefaultModelEntries())
}

func DefaultModelEntries() []ModelEntry {
	entries := []ModelEntry{
		openAIReasoningModel("gpt-6.2-sol", "GPT-6.2 Sol", 2, 0.1, 10, "OpenAI model for everyday coding sessions."),
		openAIReasoningModel("gpt-6.3-astra", "GPT-6.3 Astra", 8, 0.4, 40, "OpenAI high-capability model for the hardest coding and planning."),
		openAIReasoningModel("gpt-6.1-terra", "GPT-6.1 Terra", 1, 0.05, 5, "OpenAI lower-cost model for frequent edit loops."),
		openAIReasoningModel("gpt-6-luna", "GPT-6 Luna", 0.1, 0.01, 0.5, "OpenAI smallest GPT-6 model for routing, summaries, and light checks."),
		openAIModel("gpt-4.1", "GPT-4.1", "gpt-4.1", ModelStatusDeprecated, []string{"openai:gpt-4.1"}, ContextLimits{ContextWindow: 1_047_576, MaxOutputTokens: 32_768}, ModelCost{InputPerMillion: 2, CachedInputPerMillion: 0.5, OutputPerMillion: 8}, []ModelCapability{ModelCapabilityVision, ModelCapabilityJSONMode, ModelCapabilityLongContext}, "OpenAI stable long-context model for general coding sessions."),
		openAIModel("gpt-4.1-mini", "GPT-4.1 mini", "gpt-4.1-mini", ModelStatusDeprecated, []string{"openai:gpt-4.1-mini"}, ContextLimits{ContextWindow: 1_047_576, MaxOutputTokens: 32_768}, ModelCost{InputPerMillion: 0.4, CachedInputPerMillion: 0.1, OutputPerMillion: 1.6}, []ModelCapability{ModelCapabilityVision, ModelCapabilityJSONMode, ModelCapabilityLongContext}, "OpenAI lower-cost long-context model for frequent edit loops."),
		openAIModel("gpt-4.1-nano", "GPT-4.1 nano", "gpt-4.1-nano", ModelStatusDeprecated, []string{"openai:gpt-4.1-nano"}, ContextLimits{ContextWindow: 1_047_576, MaxOutputTokens: 32_768}, ModelCost{InputPerMillion: 0.1, CachedInputPerMillion: 0.025, OutputPerMillion: 0.4}, []ModelCapability{ModelCapabilityVision, ModelCapabilityJSONMode, ModelCapabilityLongContext}, "OpenAI smallest GPT-4.1 model for routing, summaries, and light checks."),
		openAIModel("gpt-4o", "GPT-4o", "gpt-4o", ModelStatusDeprecated, []string{"openai:gpt-4o"}, ContextLimits{ContextWindow: 128_000, MaxOutputTokens: 16_384}, ModelCost{InputPerMillion: 2.5, CachedInputPerMillion: 1.25, OutputPerMillion: 10}, []ModelCapability{ModelCapabilityVision, ModelCapabilityJSONMode}, "OpenAI multimodal model kept for compatibility with existing configs."),
		openAIModel("gpt-4o-mini", "GPT-4o mini", "gpt-4o-mini", ModelStatusDeprecated, []string{"openai:gpt-4o-mini"}, ContextLimits{ContextWindow: 128_000, MaxOutputTokens: 16_384}, ModelCost{InputPerMillion: 0.15, CachedInputPerMillion: 0.075, OutputPerMillion: 0.6}, []ModelCapability{ModelCapabilityVision, ModelCapabilityJSONMode}, "OpenAI low-cost multimodal model for lightweight sessions."),
		openAIModel("gpt-4-turbo", "GPT-4 Turbo", "gpt-4-turbo", ModelStatusDeprecated, []string{"openai:gpt-4-turbo"}, ContextLimits{ContextWindow: 128_000, MaxOutputTokens: 4_096}, ModelCost{InputPerMillion: 10, OutputPerMillion: 30}, []ModelCapability{ModelCapabilityVision, ModelCapabilityJSONMode}, "Deprecated OpenAI model retained for config migration and historical usage display."),
		currentAnthropicModel("claude-sonnet-5-6", "Claude Sonnet 5.6", "sonnet-5.6", ModelCost{InputPerMillion: 2, CachedInputPerMillion: 0.1, OutputPerMillion: 10}, "Anthropic balanced coding model for high-quality daily agent work."),
		currentAnthropicModel("claude-opus-5-6", "Claude Opus 5.6", "opus-5.6", ModelCost{InputPerMillion: 4, CachedInputPerMillion: 0.2, OutputPerMillion: 20}, "Anthropic high-capability Opus model for deep coding and planning. Not for organizations with zero data retention."),
		currentAnthropicModel("claude-opus-5-5", "Claude Opus 5.5", "opus-5.5", ModelCost{InputPerMillion: 4, CachedInputPerMillion: 0.2, OutputPerMillion: 20}, "Anthropic high-capability Opus model, also for organizations with zero data retention."),
		currentAnthropicModel("claude-haiku-5-5", "Claude Haiku 5.5", "haiku-5.5", ModelCost{Tiers: []ModelCostTier{{UpToInputTokens: 100_000, InputPerMillion: 0.1, CachedInputPerMillion: 0.01, CacheWritePerMillion: 0.125, OutputPerMillion: 0.5, Note: "Prompts up to 100k tokens."}, {InputPerMillion: 0.5, CachedInputPerMillion: 0.05, CacheWritePerMillion: 0.625, OutputPerMillion: 2.5, Note: "Prompts above 100k tokens."}}}, "Anthropic fast model for lightweight coding support and summaries."),
		anthropicModel("claude-opus-4.1", "Claude Opus 4.1", "claude-opus-4-1-20250805", ModelStatusDeprecated, []string{"anthropic:claude-opus-4.1", "opus-4.1"}, ContextLimits{ContextWindow: 200_000, MaxOutputTokens: 32_000}, ModelCost{InputPerMillion: 15, CachedInputPerMillion: 1.5, OutputPerMillion: 75}, []ModelCapability{ModelCapabilityVision, ModelCapabilityReasoning, ModelCapabilityPromptCache}, standardReasoningEfforts(), "Retired Anthropic Opus model retained for migration and historical usage display."),
		anthropicModel("claude-sonnet-4.5", "Claude Sonnet 4.5", "claude-sonnet-4-5-20250929", ModelStatusDeprecated, []string{"anthropic:claude-sonnet-4.5", "sonnet-4.5"}, ContextLimits{ContextWindow: 200_000, MaxOutputTokens: 64_000}, ModelCost{InputPerMillion: 3, CachedInputPerMillion: 0.3, OutputPerMillion: 15}, []ModelCapability{ModelCapabilityVision, ModelCapabilityReasoning, ModelCapabilityPromptCache}, standardReasoningEfforts(), "Retired Anthropic Sonnet model retained for migration and historical usage display."),
		anthropicModel("claude-haiku-4.5", "Claude Haiku 4.5", "claude-haiku-4-5-20251001", ModelStatusActive, []string{"anthropic:claude-haiku-4.5", "haiku-4.5"}, ContextLimits{ContextWindow: 200_000, MaxOutputTokens: 64_000}, ModelCost{InputPerMillion: 1, CachedInputPerMillion: 0.1, OutputPerMillion: 5}, []ModelCapability{ModelCapabilityVision, ModelCapabilityReasoning, ModelCapabilityPromptCache}, standardReasoningEfforts(), "Anthropic fast model for lightweight coding support and summaries."),
		anthropicModel("claude-haiku-3.5", "Claude Haiku 3.5", "claude-3-5-haiku-20241022", ModelStatusDeprecated, []string{"anthropic:claude-haiku-3.5", "haiku-3.5"}, ContextLimits{ContextWindow: 200_000, MaxOutputTokens: 8_192}, ModelCost{InputPerMillion: 0.8, CachedInputPerMillion: 0.08, OutputPerMillion: 4}, []ModelCapability{ModelCapabilityPromptCache}, nil, "Retired Anthropic Haiku model retained for migration and historical usage display."),
		currentGoogleModel("gemini-3.8-flash", "Gemini 3.8 Flash", ModelCost{InputPerMillion: 1.5, CachedInputPerMillion: 0.15, OutputPerMillion: 7.5}, standardReasoningEfforts(), ReasoningEffortMedium, "Google model for everyday coding sessions and long inputs."),
		currentGoogleModel("gemini-4-carbon", "Gemini 4 Carbon", ModelCost{InputPerMillion: 4, CachedInputPerMillion: 0.2, OutputPerMillion: 20}, standardReasoningEfforts(), ReasoningEffortMedium, "Google high-capability model for the hardest coding and planning."),
		currentGoogleModel("gemini-3.5-flash-lite", "Gemini 3.5 Flash-Lite", ModelCost{InputPerMillion: 0.3, CachedInputPerMillion: 0.03, OutputPerMillion: 2.5}, append([]ReasoningEffort{ReasoningEffortMinimal}, standardReasoningEfforts()...), ReasoningEffortMinimal, "Google low-cost Flash model for background routing and summaries."),
		googleModel("gemini-2.5-pro", "Gemini 2.5 Pro", "gemini-2.5-pro", ModelStatusDeprecated, []string{"google:gemini-2.5-pro", "gemini-pro"}, ContextLimits{ContextWindow: 1_048_576, MaxOutputTokens: 65_536}, ModelCost{Tiers: []ModelCostTier{{UpToInputTokens: 200_000, InputPerMillion: 1.25, CachedInputPerMillion: 0.125, OutputPerMillion: 10, Note: "Prompts up to 200k tokens."}, {InputPerMillion: 2.5, CachedInputPerMillion: 0.25, OutputPerMillion: 15, Note: "Prompts above 200k tokens."}}}, []ModelCapability{ModelCapabilityVision, ModelCapabilityJSONMode, ModelCapabilityReasoning, ModelCapabilityLongContext}, standardReasoningEfforts(), "Google general-purpose Pro model with tiered long-context pricing."),
		googleModel("gemini-2.5-flash", "Gemini 2.5 Flash", "gemini-2.5-flash", ModelStatusDeprecated, []string{"google:gemini-2.5-flash", "gemini-flash"}, ContextLimits{ContextWindow: 1_048_576, MaxOutputTokens: 65_536}, ModelCost{InputPerMillion: 0.3, CachedInputPerMillion: 0.03, OutputPerMillion: 2.5}, []ModelCapability{ModelCapabilityVision, ModelCapabilityJSONMode, ModelCapabilityReasoning, ModelCapabilityLongContext}, standardReasoningEfforts(), "Google Flash model for low-latency coding interactions."),
		googleModel("gemini-2.5-flash-lite", "Gemini 2.5 Flash-Lite", "gemini-2.5-flash-lite", ModelStatusDeprecated, []string{"google:gemini-2.5-flash-lite", "gemini-flash-lite"}, ContextLimits{ContextWindow: 1_048_576, MaxOutputTokens: 65_536}, ModelCost{InputPerMillion: 0.1, CachedInputPerMillion: 0.01, OutputPerMillion: 0.4}, []ModelCapability{ModelCapabilityVision, ModelCapabilityJSONMode, ModelCapabilityReasoning, ModelCapabilityLongContext}, standardReasoningEfforts(), "Google low-cost Flash model for background routing and summaries."),
	}
	decorateModelDepth(entries)
	// Overlay volatile facts (context limits, base pricing) from a cached
	// models.dev snapshot when one is present and fresh — see modelsdev.go.
	// Identity fields (ids, aliases, patterns, deprecations) stay curated.
	entries = applyModelsDevOverrides(entries, cachedModelsDevProviders())
	return cloneModelEntries(entries)
}

// decorateModelDepth layers slice-3 registry-depth metadata (fuzzy match
// patterns, default reasoning efforts, and deprecation fallbacks) onto the base
// catalog entries. Kept separate from the constructor helpers so the core
// catalog stays terse and the depth wiring is easy to audit.
func decorateModelDepth(entries []ModelEntry) {
	depth := map[string]struct {
		defaultEffort ReasoningEffort
		patterns      []string
		deprecation   *DeprecationRule
		upgradeTarget string
	}{
		// Opus 5.6 refuses organizations with zero data retention, so Zero itself only
		// moves on to 5.5.
		"claude-sonnet-5-6": {
			patterns:      []string{`(?i)^sonnet[^a-z0-9]*5[.\s]?6$`},
			upgradeTarget: "claude-opus-5-5",
		},
		"claude-opus-5-6": {
			patterns: []string{`(?i)^opus[^a-z0-9]*5[.\s]?6$`},
		},
		"claude-opus-5-5": {
			patterns: []string{`(?i)^opus[^a-z0-9]*5[.\s]?5$`},
		},
		"claude-haiku-5-5": {
			patterns:      []string{`(?i)^haiku[^a-z0-9]*5[.\s]?5$`},
			upgradeTarget: "claude-sonnet-5-6",
		},
		"claude-sonnet-4.5": {
			defaultEffort: ReasoningEffortMedium,
			patterns:      []string{`(?i)^sonnet[^a-z0-9]*4[.\s]?5$`},
			upgradeTarget: "claude-opus-5-5",
		},
		"claude-opus-4.1": {
			defaultEffort: ReasoningEffortHigh,
			patterns:      []string{`(?i)^opus[^a-z0-9]*4[.\s]?1$`},
		},
		"claude-haiku-4.5": {
			defaultEffort: ReasoningEffortLow,
			patterns:      []string{`(?i)^haiku[^a-z0-9]*4[.\s]?5$`},
			upgradeTarget: "claude-sonnet-5-6",
		},
		"gemini-2.5-pro": {
			defaultEffort: ReasoningEffortMedium,
			patterns:      []string{`(?i)^gemini[^a-z0-9]*pro$`},
		},
		"gemini-2.5-flash": {
			defaultEffort: ReasoningEffortLow,
			upgradeTarget: "gemini-3.8-flash",
		},
		"gemini-2.5-flash-lite": {
			upgradeTarget: "gemini-3.8-flash",
		},
		"gemini-3.5-flash-lite": {
			upgradeTarget: "gemini-3.8-flash",
		},
		"gemini-3.8-flash": {
			upgradeTarget: "gemini-4-carbon",
		},
		"gpt-6-luna": {
			upgradeTarget: "gpt-6.1-terra",
		},
		"gpt-6.1-terra": {
			upgradeTarget: "gpt-6.2-sol",
		},
		"claude-haiku-3.5": {
			deprecation: &DeprecationRule{
				FallbackID: "claude-haiku-5-5",
				SoftDate:   "2025-10-01",
				WarningMsg: "claude-haiku-3.5 is deprecated; using claude-haiku-5-5 instead",
			},
		},
	}
	for index := range entries {
		extra, ok := depth[entries[index].ID]
		if !ok {
			continue
		}
		if extra.defaultEffort != "" {
			entries[index].DefaultReasoningEffort = extra.defaultEffort
		}
		if len(extra.patterns) > 0 {
			entries[index].MatchPatterns = append(entries[index].MatchPatterns, extra.patterns...)
		}
		if extra.deprecation != nil {
			entries[index].Deprecation = extra.deprecation.Clone()
		}
		if extra.upgradeTarget != "" {
			entries[index].UpgradeTargetID = extra.upgradeTarget
		}
	}
}

func (registry Registry) List(options ListOptions) []ModelEntry {
	models := make([]ModelEntry, 0, len(registry.models))
	for _, model := range registry.models {
		if model.Provider == registry.without || !options.IncludeDeprecated && model.Status == ModelStatusDeprecated {
			continue
		}
		if options.Provider != "" && model.Provider != options.Provider {
			continue
		}
		if options.Capability != "" && !model.Supports(options.Capability) {
			continue
		}
		models = append(models, cloneModelEntry(model))
	}
	return models
}

func (registry Registry) ListByProvider(provider ProviderKind) []ModelEntry {
	return registry.List(ListOptions{Provider: provider})
}

func (registry Registry) ListByCapability(capability ModelCapability) []ModelEntry {
	return registry.List(ListOptions{Capability: capability})
}

func (registry Registry) ResolveID(pattern string) (string, bool) {
	model, ok := registry.Get(pattern)
	if !ok {
		return "", false
	}
	return model.ID, true
}

func (registry Registry) Require(pattern string) (ModelEntry, error) {
	model, ok := registry.Get(pattern)
	if !ok {
		return ModelEntry{}, fmt.Errorf("unknown Zero model %q", pattern)
	}
	return model, nil
}

func (registry Registry) SupportsCapability(pattern string, capability ModelCapability) bool {
	model, ok := registry.Get(pattern)
	return ok && model.Supports(capability)
}

func (registry Registry) ReasoningEfforts(pattern string) []ReasoningEffort {
	if model, ok := registry.Get(pattern); ok {
		return append([]ReasoningEffort{}, effectiveReasoningEfforts(model)...)
	}
	// Unknown model not in the curated catalog — e.g. a GPT-5 / Codex / o-series
	// variant served via the ChatGPT proxy or a custom OpenAI-compatible endpoint.
	// Infer from the name so /effort still shows controls for it.
	return reasoningEffortsForModelName(pattern)
}

// reasoningEffortsForModelName infers reasoning-effort controls from a model name
// for known reasoning families not present in the catalog. It returns nil for
// non-reasoning models (e.g. GPT-4.1 / GPT-4o), so /effort stays empty there.
func reasoningEffortsForModelName(name string) []ReasoningEffort {
	n := strings.ToLower(strings.TrimSpace(name))
	if i := strings.IndexByte(n, ':'); i >= 0 { // drop a "provider:" qualifier
		n = n[i+1:]
	}
	// Gateway ids also carry a slash-form "vendor/" qualifier (e.g. the
	// OpenGateway's tencent/hy3, github's openai/o3-mini) — match on the bare name.
	if i := strings.LastIndexByte(n, '/'); i >= 0 {
		n = n[i+1:]
	}
	switch {
	case strings.HasPrefix(n, "gpt-5") || strings.HasPrefix(n, "gpt5"):
		// GPT-5 / Codex (gpt-5.x) add a "minimal" tier below low.
		return []ReasoningEffort{ReasoningEffortMinimal, ReasoningEffortLow, ReasoningEffortMedium, ReasoningEffortHigh}
	case strings.Contains(n, "codex") || isOSeriesModelName(n):
		return []ReasoningEffort{ReasoningEffortLow, ReasoningEffortMedium, ReasoningEffortHigh}
	case strings.HasPrefix(n, "hy3") || strings.Contains(n, "hunyuan"):
		// Tencent Hunyuan reasoning models (served via OpenAI-compatible gateways).
		// The client forwards reasoning_effort; whether the upstream honors it is
		// the gateway's translation concern — unknown fields are ignored, so the
		// worst case is a silent no-op rather than a 400.
		return []ReasoningEffort{ReasoningEffortLow, ReasoningEffortMedium, ReasoningEffortHigh}
	case strings.Contains(n, "deepseek"):
		// DeepSeek V4 (deepseek-v4-flash / deepseek-v4-pro) exposes thinking-mode
		// effort control through the OpenAI-compatible reasoning_effort parameter.
		// The API accepts low/high/max and maps medium/xhigh onto high, so only
		// the three distinct tiers are advertised.
		return []ReasoningEffort{ReasoningEffortLow, ReasoningEffortHigh, ReasoningEffortMax}
	default:
		return nil
	}
}

// isOSeriesModelName reports whether name is an OpenAI o-series reasoning model
// (o1/o3/o4, optionally with a -mini/-pro suffix), without matching unrelated
// names that merely start with the same letters.
func isOSeriesModelName(n string) bool {
	for _, prefix := range []string{"o1", "o3", "o4"} {
		if n == prefix || strings.HasPrefix(n, prefix+"-") || strings.HasPrefix(n, prefix+"mini") {
			return true
		}
	}
	return false
}

func (registry Registry) RequireProvider(pattern string, provider ProviderKind) (ModelEntry, error) {
	model, err := registry.Require(pattern)
	if err != nil {
		return ModelEntry{}, err
	}
	if model.Provider != provider {
		return ModelEntry{}, fmt.Errorf("zero model %s belongs to %s, not %s", model.ID, model.Provider, provider)
	}
	return model, nil
}

func openAIModel(id string, displayName string, apiModel string, status ModelStatus, aliases []string, limits ContextLimits, cost ModelCost, extraCapabilities []ModelCapability, description string) ModelEntry {
	cost.Currency = "USD"
	cost.Unit = "per_1m_tokens"
	cost.Source = openAIPricingSource
	cost.SourceLastVerified = sourceLastVerified
	return ModelEntry{
		ID:            id,
		DisplayName:   displayName,
		APIModel:      apiModel,
		Provider:      ProviderOpenAI,
		APIProviders:  []ProviderKind{ProviderOpenAI, ProviderOpenAICompatible},
		ContextLimits: limits,
		Capabilities:  withBaseCapabilities(extraCapabilities...),
		Cost:          cost,
		Status:        status,
		Aliases:       aliases,
		Description:   description,
	}
}

// openAIReasoningModel describes a GPT-6 model. They all have the same limits. A prompt
// above 272,000 tokens doubles the input prices and raises the output price by half.
func openAIReasoningModel(id string, displayName string, input float64, cachedInput float64, output float64, description string) ModelEntry {
	entry := openAIModel(id, displayName, id, ModelStatusActive, []string{"openai:" + id},
		ContextLimits{ContextWindow: 1_050_000, MaxInputTokens: 922_000, MaxOutputTokens: 128_000},
		ModelCost{Tiers: []ModelCostTier{
			{UpToInputTokens: 272_000, InputPerMillion: input, CachedInputPerMillion: cachedInput, CacheWritePerMillion: 1.25 * input, OutputPerMillion: output, Note: "Prompts up to 272k tokens."},
			{InputPerMillion: 2 * input, CachedInputPerMillion: 2 * cachedInput, CacheWritePerMillion: 2.5 * input, OutputPerMillion: 1.5 * output, Note: "Prompts above 272k tokens."},
		}},
		[]ModelCapability{ModelCapabilityVision, ModelCapabilityJSONMode, ModelCapabilityReasoning, ModelCapabilityLongContext, ModelCapabilityPromptCache}, description)
	entry.Cost.SourceLastVerified = "2026-12-31"
	entry.ReasoningEfforts = append(standardReasoningEfforts(), ReasoningEffortXHigh, ReasoningEffortMax)
	entry.DefaultReasoningEffort = ReasoningEffortMedium
	return entry
}

func anthropicModel(id string, displayName string, apiModel string, status ModelStatus, aliases []string, limits ContextLimits, cost ModelCost, extraCapabilities []ModelCapability, efforts []ReasoningEffort, description string) ModelEntry {
	cost.Currency = "USD"
	cost.Unit = "per_1m_tokens"
	cost.Source = anthropicPricingSource
	cost.SourceLastVerified = sourceLastVerified
	// Anthropic bills cache writes (5-minute TTL) at 1.25x the base input rate.
	// Derive it from the input rate so every cacheable Claude model is priced
	// without restating it per entry; explicit values still win if ever set.
	if cost.CacheWritePerMillion == 0 && cost.InputPerMillion > 0 {
		cost.CacheWritePerMillion = cost.InputPerMillion * 1.25
	}
	cost.Notes = append(cost.Notes, "Claude cached input pricing models cache hits and refreshes; cache writes bill at 1.25x input.")
	return ModelEntry{
		ID:               id,
		DisplayName:      displayName,
		APIModel:         apiModel,
		Provider:         ProviderAnthropic,
		ContextLimits:    limits,
		ReasoningEfforts: efforts,
		Capabilities:     withBaseCapabilities(extraCapabilities...),
		Cost:             cost,
		Status:           status,
		Aliases:          aliases,
		Description:      description,
	}
}

// currentAnthropicModel describes a model of the 5.5 and 5.6 generations. They all have
// the same limits and think at medium effort unless told otherwise.
func currentAnthropicModel(id string, displayName string, alias string, cost ModelCost, description string) ModelEntry {
	entry := anthropicModel(id, displayName, id, ModelStatusActive, []string{"anthropic:" + id, "claude-" + alias, alias},
		ContextLimits{ContextWindow: 1_000_000, MaxOutputTokens: 128_000},
		cost,
		[]ModelCapability{ModelCapabilityVision, ModelCapabilityReasoning, ModelCapabilityLongContext, ModelCapabilityPromptCache},
		append(standardReasoningEfforts(), ReasoningEffortXHigh, ReasoningEffortMax), description)
	entry.Cost.SourceLastVerified = "2026-12-31"
	entry.DefaultReasoningEffort = ReasoningEffortMedium
	return entry
}

// currentGoogleModel is a model that thinks by itself, as much as effort says without a level
// in the request.
func currentGoogleModel(id, displayName string, cost ModelCost, efforts []ReasoningEffort, effort ReasoningEffort, description string) ModelEntry {
	entry := googleModel(id, displayName, id, ModelStatusActive, []string{"google:" + id}, ContextLimits{ContextWindow: 1_048_576, MaxOutputTokens: 65_536}, cost,
		[]ModelCapability{ModelCapabilityVision, ModelCapabilityJSONMode, ModelCapabilityReasoning, ModelCapabilityLongContext}, efforts, description)
	entry.Cost.SourceLastVerified = "2027-01-02"
	entry.DefaultReasoningEffort = effort
	return entry
}

func googleModel(id string, displayName string, apiModel string, status ModelStatus, aliases []string, limits ContextLimits, cost ModelCost, extraCapabilities []ModelCapability, efforts []ReasoningEffort, description string) ModelEntry {
	cost.Currency = "USD"
	cost.Unit = "per_1m_tokens"
	cost.Source = googlePricingSource
	cost.SourceLastVerified = sourceLastVerified
	return ModelEntry{
		ID:               id,
		DisplayName:      displayName,
		APIModel:         apiModel,
		Provider:         ProviderGoogle,
		ContextLimits:    limits,
		ReasoningEfforts: efforts,
		Capabilities:     withBaseCapabilities(extraCapabilities...),
		Cost:             cost,
		Status:           status,
		Aliases:          aliases,
		Description:      description,
	}
}

func withBaseCapabilities(extra ...ModelCapability) []ModelCapability {
	capabilities := []ModelCapability{
		ModelCapabilityChat,
		ModelCapabilityStreaming,
		ModelCapabilityToolCalling,
		ModelCapabilitySystemPrompt,
	}
	return append(capabilities, extra...)
}

func standardReasoningEfforts() []ReasoningEffort {
	return []ReasoningEffort{
		ReasoningEffortLow,
		ReasoningEffortMedium,
		ReasoningEffortHigh,
	}
}

func cloneModelEntries(entries []ModelEntry) []ModelEntry {
	cloned := make([]ModelEntry, len(entries))
	for index, entry := range entries {
		cloned[index] = cloneModelEntry(entry)
	}
	return cloned
}

func cloneModelEntry(entry ModelEntry) ModelEntry {
	entry.APIProviders = append([]ProviderKind{}, entry.APIProviders...)
	entry.ReasoningEfforts = append([]ReasoningEffort{}, entry.ReasoningEfforts...)
	entry.Capabilities = append([]ModelCapability{}, entry.Capabilities...)
	entry.Aliases = append([]string{}, entry.Aliases...)
	entry.MatchPatterns = append([]string{}, entry.MatchPatterns...)
	entry.Deprecation = entry.Deprecation.Clone()
	entry.Cost.Tiers = append([]ModelCostTier{}, entry.Cost.Tiers...)
	entry.Cost.Notes = append([]string{}, entry.Cost.Notes...)
	return entry
}
