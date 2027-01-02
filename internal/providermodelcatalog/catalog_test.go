package providermodelcatalog

import (
	"reflect"
	"testing"

	"github.com/Twigpine/zero/internal/providercatalog"
)

// TestModelsAreProviderScoped checks that each provider's offline model list
// holds its own models and none borrowed from another provider.
func TestModelsAreProviderScoped(t *testing.T) {
	tests := []struct {
		provider string
		want     []string
		notWant  []string
	}{
		{
			provider: "ollama-cloud",
			want:     []string{"deepseek-v4.1-flash", "gpt-oss:120b"},
			notWant:  []string{"llama3.1", "gpt-4.1", "openai/gpt-4.1"},
		},
		{
			provider: "ollama",
			want:     []string{"llama3.1", "qwen2.5-coder:32b"},
			notWant:  []string{"deepseek-v4.1-flash", "gpt-4.1", "gpt-5", "openai/gpt-4.1"},
		},
		{
			provider: "groq",
			want:     []string{"openai/gpt-oss-120b", "openai/gpt-oss-20b"},
			notWant:  []string{"gpt-4.1", "claude-sonnet-4.5"},
		},
		{
			provider: "fireworks",
			want:     []string{"accounts/fireworks/models/glm-5p4", "accounts/fireworks/models/deepseek-v4p1-flash-1214"},
			notWant:  []string{"gpt-4.1", "openai/gpt-oss-120b"},
		},
		{
			provider: "chatgpt",
			want:     []string{"gpt-6.1-sol", "gpt-6.1-terra", "gpt-6-astra", "gpt-6-luna"},
			notWant:  []string{"gpt-5.5", "gpt-5.4", "gpt-5.4-mini", "gpt-5.3-codex-spark", "openai/gpt-4.1"},
		},
		{
			provider: "aimlapi",
			want:     []string{"anthropic/claude-sonnet-5", "google/gemini-3.5-flash", "openai/gpt-5.5-2026-04-23", "qwen/qwen-3.7-max", "deepseek/deepseek-v4-pro"},
			notWant:  []string{"gpt-4o", "openai/gpt-4o", "anthropic/claude-opus-4.8", "x-ai/grok-4-5"},
		},
		{
			provider: "atlascloud",
			want:     []string{"qwen/qwen3.5-flash", "deepseek-ai/deepseek-v4-pro"},
			notWant:  []string{"gpt-4.1", "claude-sonnet-4.5", "openai/gpt-4.1"},
		},
		{
			provider: "gmicloud",
			want:     []string{"Qwen/Qwen3.8-Max", "Qwen/Qwen3.8-Flash", "deepseek-ai/DeepSeek-V4-Pro", "deepseek-ai/DeepSeek-V4-Flash"},
			notWant:  []string{"gpt-4.1", "claude-sonnet-4.5", "deepseek-ai/deepseek-v4-pro"},
		},
		{
			provider: "concentrate",
			want:     []string{"deepseek-v4-flash-0731", "deepseek-v4-pro", "kimi-k3", "glm-5.3"},
			notWant:  []string{"gpt-4.1", "claude-sonnet-4.5", "deepseek-ai/DeepSeek-V4-Pro"},
		},
		{
			provider: "mistral",
			want:     []string{"mistral-large-latest", "codestral-latest"},
			notWant:  []string{"gpt-4.1", "claude-sonnet-4.5"},
		},
		{
			provider: "minimaxi-cn",
			want:     []string{"MiniMax-M3", "MiniMax-M3.1-Flash", "MiniMax-M2.7", "MiniMax-M2.1"},
			notWant:  []string{"gpt-4.1", "claude-sonnet-4.5"},
		},
		{
			provider: "zai-cn",
			want:     []string{"glm-4.5", "glm-4.6", "glm-4.5-air", "glm-z1-air"},
			notWant:  []string{"gpt-4.1", "claude-sonnet-4.5"},
		},
		{
			// Offline fallback only; the live /v1/models list is shown when reachable.
			provider: "gitlawb-opengateway",
			want:     []string{"auto", "xiaomi/mimo-v2.6-pro", "xiaomi/mimo-v2.6-flash"},
			notWant: []string{
				"openai/gpt-4.1", "claude-sonnet-4.5",
				"mimo-v2.5-pro", "xiaomi/mimo-v2.5-pro", "qwen-plus", "glm-4.6", "gemini-2.5-pro",
				"MiniMax-M3", "nvidia/llama-3.1-nemotron-70b-instruct",
				"qwen/qwen3.8-max", "qwen/qwen3.8-flash",
			},
		},
		{
			provider: "opencode-go-anthropic-compatible",
			want:     []string{"minimax-m3", "minimax-m2.7", "qwen3.7-plus", "qwen3.7-max"},
			notWant:  []string{"gpt-4.1", "claude-sonnet-4.5", "deepseek-chat"},
		},
	}

	for _, tt := range tests {
		t.Run(tt.provider, func(t *testing.T) {
			descriptor, ok := providercatalog.Get(tt.provider)
			if !ok {
				t.Fatalf("provider %q missing from catalog", tt.provider)
			}
			models := Models(descriptor)
			got := map[string]bool{}
			for _, model := range models {
				got[model.ID] = true
			}
			for _, want := range tt.want {
				if !got[want] {
					t.Fatalf("%s models missing %q; got %#v", tt.provider, want, modelIDs(models))
				}
			}
			for _, notWant := range tt.notWant {
				if got[notWant] {
					t.Fatalf("%s models should not include %q; got %#v", tt.provider, notWant, modelIDs(models))
				}
			}
		})
	}
}

// A new setup starts with the default, and the offline list is all there is to choose
// from when the provider's own list cannot be loaded. Both must name served models.
func TestPresetsOfferServedModelsDefaultFirst(t *testing.T) {
	tests := map[string][]string{
		"ollama-cloud":  {"deepseek-v4.1-flash", "glm-5.4", "kimi-k3.1-pro", "minimax-m3.1-flash", "gpt-oss:120b"},
		"openrouter":    {"openai/gpt-6.2-sol", "anthropic/claude-sonnet-5.6", "google/gemini-3.8-flash", "z-ai/glm-5.4", "deepseek/deepseek-v4.1-flash-1214"},
		"groq":          {"openai/gpt-oss-120b", "openai/gpt-oss-20b", "qwen/qwen3.8-27b"},
		"deepseek":      {"deepseek-flash", "deepseek-v4-pro"},
		"together":      {"deepseek-ai/DeepSeek-V4.1-Flash-1214", "zai-org/GLM-5.3", "moonshotai/Kimi-K3.1-Pro", "MiniMaxAI/MiniMax-M3.1-Flash"},
		"fireworks":     {"accounts/fireworks/models/glm-5p4", "accounts/fireworks/models/deepseek-v4p1-flash-1214", "accounts/fireworks/models/kimi-k3p2-flash", "accounts/fireworks/models/kimi-k3p1-pro"},
		"dashscope":     {"qwen3.7-plus", "qwen4-max", "qwen3.8-flash"},
		"moonshot":      {"kimi-k3.2-flash", "kimi-k3.1-pro"},
		"nvidia-nim":    {"nvidia/nemotron-3-ultra-550b-a55b", "nvidia/nemotron-3.5-lightning-30b-a3b", "moonshotai/kimi-k3.1-pro", "z-ai/glm-5.3-flash", "minimaxai/minimax-m3.1-flash"},
		"xai":           {"grok-4.7", "grok-4.3"},
		"venice":        {"z-ai-glm-5-4", "qwen-4-max", "kimi-k3-1-pro", "deepseek-v4-1-flash-1214"},
		"xiaomi-mimo":   {"mimo-v2.6-pro", "mimo-v2.6-flash"},
		"opencode":      {"deepseek-v4.1-flash"},
		"chatgpt-proxy": {"gpt-6.1-sol"},
	}
	for provider, want := range tests {
		t.Run(provider, func(t *testing.T) {
			descriptor, ok := providercatalog.Get(provider)
			if !ok {
				t.Fatalf("provider %q missing from catalog", provider)
			}
			if descriptor.DefaultModel != want[0] {
				t.Errorf("default model = %q, want %q", descriptor.DefaultModel, want[0])
			}
			if got := modelIDs(Models(descriptor)); !reflect.DeepEqual(got, want) {
				t.Errorf("models = %#v, want %#v", got, want)
			}
			// Models moves the default to the front and drops duplicates, which would
			// hide a mistake in the list itself.
			if curated, ok := curatedModels[provider]; ok {
				if got := modelIDs(curated); !reflect.DeepEqual(got, want) || curated[0].Description != "catalog default" {
					t.Errorf("curated list = %#v, want %#v with the catalog default first", curated, want)
				}
			}
			for _, id := range want {
				if !LooksLikeCodingModelID(id) {
					t.Errorf("%q does not pass the coding model filter", id)
				}
			}
		})
	}
}

// The offline OpenGateway list leads with the smart router, the catalog
// default. The gateway reports no context window for it (the serving model
// varies per request), so the curated entry must not invent one: an unknown
// window sizes compaction from modelregistry.FallbackContextWindow.
func TestOpenGatewayModelsLeadWithAutoDefault(t *testing.T) {
	descriptor, ok := providercatalog.Get("gitlawb-opengateway")
	if !ok {
		t.Fatal("provider gitlawb-opengateway missing from catalog")
	}
	models := Models(descriptor)
	if len(models) == 0 || models[0].ID != "auto" || models[0].ID != descriptor.DefaultModel {
		t.Fatalf("OpenGateway models = %#v, want the auto default first", modelIDs(models))
	}
	if models[0].ContextWindow != 0 {
		t.Fatalf("auto context window = %d, want unknown (0)", models[0].ContextWindow)
	}
}

func TestModelsDoNotAliasMutableCatalogState(t *testing.T) {
	descriptor, ok := providercatalog.Get("minimax")
	if !ok {
		t.Fatal("provider minimax missing from catalog")
	}
	first := Models(descriptor)
	if len(first) == 0 || len(first[0].InputModalities) == 0 {
		t.Fatal("expected MiniMax models with input modalities")
	}
	first[0].ID = "mutated"
	first[0].InputModalities[0] = "mutated"

	second := Models(descriptor)
	if second[0].ID == "mutated" || second[0].InputModalities[0] == "mutated" {
		t.Fatal("Models returned aliased mutable catalog state")
	}
}

func TestDedupeModelsDoesNotAliasCapabilitySlices(t *testing.T) {
	models := []Model{{
		ID:               "reasoner",
		ReasoningEfforts: []string{"low", "high"},
		ServiceTiers:     []string{"priority"},
	}}
	first := dedupeModels("reasoner", models)
	first[0].ReasoningEfforts[0] = "mutated"
	first[0].ServiceTiers[0] = "mutated"

	second := dedupeModels("reasoner", models)
	if got, want := second[0].ReasoningEfforts[0], "low"; got != want {
		t.Fatalf("reasoning efforts alias source state: got %q, want %q", got, want)
	}
	if got, want := second[0].ServiceTiers[0], "priority"; got != want {
		t.Fatalf("service tiers alias source state: got %q, want %q", got, want)
	}
}

func modelIDs(models []Model) []string {
	ids := make([]string, 0, len(models))
	for _, model := range models {
		ids = append(ids, model.ID)
	}
	return ids
}

func TestMiniMaxModelsExposeCurrentCapabilities(t *testing.T) {
	descriptor, ok := providercatalog.Get("minimax")
	if !ok {
		t.Fatal("provider minimax missing from catalog")
	}
	models := Models(descriptor)
	if len(models) < 3 || models[0].ID != "MiniMax-M3" || models[1].ID != "MiniMax-M3.1-Flash" || models[2].ID != "MiniMax-M2.7" {
		t.Fatalf("MiniMax current models = %#v, want MiniMax-M3, MiniMax-M3.1-Flash, then MiniMax-M2.7", modelIDs(models))
	}

	m3 := models[0]
	if m3.ContextWindow != 1_000_000 || !m3.ToolCall || !m3.Reasoning {
		t.Fatalf("MiniMax-M3 capabilities = %#v, want 1M context with tools and reasoning", m3)
	}
	if !reflect.DeepEqual(m3.InputModalities, []string{"text", "image", "video"}) ||
		!reflect.DeepEqual(m3.OutputModalities, []string{"text"}) {
		t.Fatalf("MiniMax-M3 modalities = input:%#v output:%#v", m3.InputModalities, m3.OutputModalities)
	}

	m31Flash := models[1]
	if m31Flash.ContextWindow != 1_000_000 || !m31Flash.ToolCall || !m31Flash.Reasoning {
		t.Fatalf("MiniMax-M3.1-Flash capabilities = %#v, want 1M context with tools and reasoning", m31Flash)
	}
	if !reflect.DeepEqual(m31Flash.ReasoningEfforts, []string{"low", "medium", "high", "xhigh", "max"}) ||
		m31Flash.DefaultReasoningEffort != "max" {
		t.Fatalf("MiniMax-M3.1-Flash reasoning efforts = %#v default %q", m31Flash.ReasoningEfforts, m31Flash.DefaultReasoningEffort)
	}
	if !reflect.DeepEqual(m31Flash.InputModalities, []string{"text", "image", "video"}) ||
		!reflect.DeepEqual(m31Flash.OutputModalities, []string{"text"}) {
		t.Fatalf("MiniMax-M3.1-Flash modalities = input:%#v output:%#v", m31Flash.InputModalities, m31Flash.OutputModalities)
	}
	if m31Flash.InputCost != 0.15 || m31Flash.OutputCost != 0.60 {
		t.Fatalf("MiniMax-M3.1-Flash costs = %f/%f, want 0.15/0.60", m31Flash.InputCost, m31Flash.OutputCost)
	}

	m27 := models[2]
	if m27.ContextWindow != 204_800 || !m27.ToolCall || !m27.Reasoning {
		t.Fatalf("MiniMax-M2.7 capabilities = %#v, want 204.8K context with tools and reasoning", m27)
	}
	if !reflect.DeepEqual(m27.InputModalities, []string{"text"}) ||
		!reflect.DeepEqual(m27.OutputModalities, []string{"text"}) {
		t.Fatalf("MiniMax-M2.7 modalities = input:%#v output:%#v", m27.InputModalities, m27.OutputModalities)
	}
}

func TestConcentrateModelsExposeCatalogLimits(t *testing.T) {
	descriptor, ok := providercatalog.Get("concentrate")
	if !ok {
		t.Fatal("provider concentrate missing from catalog")
	}
	models := Models(descriptor)
	if got, want := modelIDs(models), []string{"deepseek-v4-flash-0731", "deepseek-v4-pro", "kimi-k3", "glm-5.3"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("Concentrate models = %#v, want %#v", got, want)
	}
	if models[0].Description != "catalog default" {
		t.Fatalf("first Concentrate model description = %q, want catalog default", models[0].Description)
	}
	for _, model := range models {
		if model.ContextWindow != 1_048_576 || !model.ToolCall || !model.Reasoning {
			t.Fatalf("%s capabilities = %#v, want 1,048,576 context with tools and reasoning", model.ID, model)
		}
		if model.Source != concentrateModelSource {
			t.Fatalf("%s source = %q, want %q", model.ID, model.Source, concentrateModelSource)
		}
	}
}

// Pins the contract that MiniMax CN exposes exactly the same model IDs as the
// international provider; a divergence here is almost always a mistake.
func TestMiniMaxCNModelsMirrorInternational(t *testing.T) {
	intl, ok := providercatalog.Get("minimax")
	if !ok {
		t.Fatal("provider minimax missing from catalog")
	}
	cn, ok := providercatalog.Get("minimaxi-cn")
	if !ok {
		t.Fatal("provider minimaxi-cn missing from catalog")
	}
	intlModels := Models(intl)
	cnModels := Models(cn)
	if len(intlModels) != len(cnModels) {
		t.Fatalf("model count mismatch: international=%d china=%d", len(intlModels), len(cnModels))
	}
	intlIDs := map[string]string{}
	for _, m := range intlModels {
		intlIDs[m.ID] = m.Description
	}
	for _, m := range cnModels {
		wantDesc, ok := intlIDs[m.ID]
		if !ok {
			t.Fatalf("china provider exposes %q which is not in the international catalog", m.ID)
		}
		if m.Description != wantDesc {
			t.Fatalf("model %q description diverged: international=%q china=%q", m.ID, wantDesc, m.Description)
		}
	}
}

// Same contract as TestMiniMaxCNModelsMirrorInternational, for Z.ai: the
// international (api.z.ai) and China (open.bigmodel.cn) endpoints expose the
// same model lineup.
func TestZaiCNModelsMirrorInternational(t *testing.T) {
	intl, ok := providercatalog.Get("zai")
	if !ok {
		t.Fatal("provider zai missing from catalog")
	}
	cn, ok := providercatalog.Get("zai-cn")
	if !ok {
		t.Fatal("provider zai-cn missing from catalog")
	}
	intlModels := Models(intl)
	cnModels := Models(cn)
	if len(intlModels) != len(cnModels) {
		t.Fatalf("model count mismatch: international=%d china=%d", len(intlModels), len(cnModels))
	}
	intlIDs := map[string]string{}
	for _, m := range intlModels {
		intlIDs[m.ID] = m.Description
	}
	for _, m := range cnModels {
		wantDesc, ok := intlIDs[m.ID]
		if !ok {
			t.Fatalf("china provider exposes %q which is not in the international catalog", m.ID)
		}
		if m.Description != wantDesc {
			t.Fatalf("model %q description diverged: international=%q china=%q", m.ID, wantDesc, m.Description)
		}
	}
}
