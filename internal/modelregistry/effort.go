package modelregistry

import (
	"encoding/json"
	"regexp"
	"slices"
	"strings"
)

// effortOrder has every level that Zero can ask for, weakest first. "none" is
// missing because it asks for no level at all.
var effortOrder = []ReasoningEffort{
	ReasoningEffortMinimal,
	ReasoningEffortLow,
	ReasoningEffortMedium,
	ReasoningEffortHigh,
	ReasoningEffortXHigh,
	ReasoningEffortMax,
	ReasoningEffortUltra,
}

// ReasoningEffortLevels returns the levels that a model list names, weakest
// first. Names that Zero does not know are left out.
func ReasoningEffortLevels(names []string) []ReasoningEffort {
	levels := []ReasoningEffort{}
	for _, level := range effortOrder {
		if slices.ContainsFunc(names, func(name string) bool {
			return strings.EqualFold(strings.TrimSpace(name), string(level))
		}) {
			levels = append(levels, level)
		}
	}
	return levels
}

// NearestReasoningEffort returns the level to use for a model that has levels
// but not the requested one. It is the next lower one, so a run never spends
// more than it was asked to, or the lowest when there is none below.
func NearestReasoningEffort(levels []ReasoningEffort, requested ReasoningEffort) ReasoningEffort {
	nearest := levels[0]
	for _, level := range levels {
		if slices.Index(effortOrder, level) < slices.Index(effortOrder, requested) {
			nearest = level
		}
	}
	return nearest
}

// ListedReasoningEfforts returns the levels that the models.dev snapshot on disk
// has for a model, weakest first. known is false when the snapshot does not say:
// the model is missing, or its thinking can only be switched on and off. A model
// that does not think is known to have no levels. Nothing is fetched.
func ListedReasoningEfforts(provider, model string) (levels []ReasoningEffort, known bool) {
	record, _ := cachedModelsDevProviders().model(provider, strings.TrimSpace(model))
	var options []struct {
		Type   string   `json:"type"`
		Values []string `json:"values"`
	}
	_ = json.Unmarshal(record.ReasoningOptions, &options)
	for _, option := range options {
		if named := sentEfforts(provider, model, ReasoningEffortLevels(option.Values)); option.Type == "effort" && len(named) > 0 {
			return named, true
		}
		if option.Type == "budget_tokens" && (provider == "anthropic" || provider == "google") {
			// Zero turns a level into a budget for the older models of these two, as it
			// does for those in the registry.
			levels = standardReasoningEfforts()
		}
	}
	return levels, len(levels) > 0 || string(record.Reasoning) == "false"
}

// sentEfforts leaves out the levels for which Zero would send nothing. It asks Gemini 2
// and the models of MiniMax with a token budget, and there is none above high. Only
// MiniMax-M3.1-Flash and newer Gemini models are asked with the level itself, and for
// those of Google xhigh is the last one.
func sentEfforts(provider, model string, levels []ReasoningEffort) []ReasoningEffort {
	highest := ReasoningEffortHigh
	switch provider {
	case "google":
		if GeminiTakesLevel(model) {
			highest = ReasoningEffortXHigh
		}
	case "minimax":
		if strings.EqualFold(strings.TrimSpace(model), "MiniMax-M3.1-Flash") {
			return levels
		}
	default:
		return levels
	}
	return slices.DeleteFunc(levels, func(level ReasoningEffort) bool {
		return slices.Index(effortOrder, level) > slices.Index(effortOrder, highest)
	})
}

var geminiWithBudget = regexp.MustCompile(`^(?:models/)?gemini-[12]\b`)

// GeminiTakesLevel reports whether the Gemini API takes a level for the thinking of the
// model. Gemini 2 takes a number of tokens, and refuses a level. Some names have no
// version, those are newer models.
func GeminiTakesLevel(model string) bool {
	return !geminiWithBudget.MatchString(strings.ToLower(strings.TrimSpace(model)))
}
