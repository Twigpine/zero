package modelregistry

import (
	"os"
	"path/filepath"
	"slices"
	"testing"
)

func TestListedReasoningEfforts(t *testing.T) {
	// "odd" has a shape that Zero does not expect. The other entries still count.
	const snapshot = `{
		"openai": {"models": {
			"levels": {"reasoning": true, "reasoning_options": [{"type": "toggle"}, {"type": "effort", "values": ["xhigh", "none", "low", "default", "high"]}]},
			"budget": {"reasoning": true, "reasoning_options": [{"type": "budget_tokens", "min": 1024}]},
			"toggle": {"reasoning": true, "reasoning_options": [{"type": "toggle"}]},
			"fixed": {"reasoning": true, "reasoning_options": []},
			"plain": {"reasoning": false},
			"silent": {"limit": {"context": 1000}},
			"new": {"reasoning": true, "reasoning_options": [{"type": "effort", "values": ["turbo"]}]},
			"odd": {"reasoning": "yes", "reasoning_options": {"effort": [1, 2]}}
		}},
		"anthropic": {"models": {
			"budget": {"reasoning": true, "reasoning_options": [{"type": "toggle"}, {"type": "budget_tokens", "min": 1024}]},
			"both": {"reasoning": true, "reasoning_options": [{"type": "budget_tokens"}, {"type": "effort", "values": ["low", "max"]}]}
		}}
	}`
	cachePath := filepath.Join(t.TempDir(), "modelsdev.json")
	if err := os.WriteFile(cachePath, []byte(snapshot), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("ZERO_MODELS_CACHE_PATH", cachePath)
	t.Setenv("ZERO_DISABLE_MODELS_FETCH", "")
	resetModelsDevCacheForTest()
	t.Cleanup(resetModelsDevCacheForTest)
	EnableModelsDevOverlay()

	for _, tc := range []struct {
		provider, model string
		want            []ReasoningEffort
		known           bool
	}{
		{"openai", "levels", []ReasoningEffort{"low", "high", "xhigh"}, true},
		{"openai", " levels ", []ReasoningEffort{"low", "high", "xhigh"}, true},
		{"openai", "budget", nil, false},
		{"openai", "toggle", nil, false},
		{"openai", "fixed", nil, false},
		{"openai", "plain", nil, true},
		{"openai", "silent", nil, false},
		{"openai", "new", nil, false},
		{"openai", "odd", nil, false},
		{"openai", "missing", nil, false},
		{"missing", "levels", nil, false},
		{"anthropic", "budget", []ReasoningEffort{"low", "medium", "high"}, true},
		{"anthropic", "both", []ReasoningEffort{"low", "max"}, true},
	} {
		got, known := ListedReasoningEfforts(tc.provider, tc.model)
		if !slices.Equal(got, tc.want) || known != tc.known {
			t.Errorf("%s/%s has %v, known %t, want %v, known %t", tc.provider, tc.model, got, known, tc.want, tc.known)
		}
	}
}

func TestNearestReasoningEffort(t *testing.T) {
	levels := []ReasoningEffort{"low", "high", "max"}
	for requested, want := range map[ReasoningEffort]ReasoningEffort{
		"minimal": "low", "medium": "low", "xhigh": "high", "ultra": "max",
	} {
		if got := NearestReasoningEffort(levels, requested); got != want {
			t.Errorf("%s becomes %s, want %s", requested, got, want)
		}
	}
}
