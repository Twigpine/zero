package config

import (
	"fmt"
	"maps"
	"os"
	"slices"
	"strings"
	"time"

	"github.com/Twigpine/zero/internal/modelregistry"
)

var now = time.Now

// modelVendors are the providers whose own endpoint Zero has the end of the models for.
var modelVendors = map[ProviderKind]struct {
	name    string
	current func(model string, at time.Time) (current, ended string, ok bool)
}{
	ProviderKindOpenAI:    {"OpenAI", modelregistry.CurrentOpenAIModel},
	ProviderKindAnthropic: {"Anthropic", modelregistry.CurrentAnthropicModel},
	ProviderKindGoogle:    {"Google", modelregistry.CurrentGoogleModel},
}

// CompactionModelEnv overrides the compaction summarization model.
const CompactionModelEnv = "ZERO_COMPACTION_MODEL"

// CompactionModelSetting returns the model that the user chose for compaction, "" without
// a choice. preference is preferences.compactionModel.
func CompactionModelSetting(preference string) string {
	if value := strings.TrimSpace(os.Getenv(CompactionModelEnv)); value != "" {
		return value
	}
	return strings.TrimSpace(preference)
}

// WithCurrentModel replaces the model of the profile when its vendor has shut it down, and
// returns a notice for the user then. Only a profile for the own endpoint of one of
// modelVendors changes.
func WithCurrentModel(profile ProviderProfile) (ProviderProfile, string) {
	return withCurrentModelAt(profile, now())
}

func withCurrentModelAt(profile ProviderProfile, at time.Time) (ProviderProfile, string) {
	current, gone := currentModelAt(profile, at)
	if gone == "" {
		return profile, ""
	}
	profile.Model = current
	return profile, gone + " instead. You can choose another one with /model, with --model or in your editor."
}

// currentModelAt returns the start of the notice, which is empty when the model stays.
func currentModelAt(profile ProviderProfile, at time.Time) (current, gone string) {
	vendor, ok := modelVendors[profile.ProviderKind]
	if !ok {
		return "", ""
	}
	current, ended, ok := vendor.current(profile.Model, at)
	if !ok {
		return "", ""
	}
	return current, fmt.Sprintf("%s shut down %s on %s, so Zero uses %s", vendor.name, strings.TrimSpace(profile.Model), ended, current)
}

// WithCurrentModels does the same for all profiles of the resolved settings. The saved
// files stay as they are.
func WithCurrentModels(resolved ResolvedConfig) ResolvedConfig {
	at := now() // one day for all of them
	kinds := map[ProviderKind]bool{resolved.Provider.ProviderKind: true}
	resolved.Providers = slices.Clone(resolved.Providers)
	resolved.modelNotices = make(map[string]string)
	if resolved.savedModelRPM == nil {
		resolved.savedModelRPM = resolved.ModelRPM
	}
	for index, profile := range resolved.Providers {
		kinds[profile.ProviderKind] = true
		resolved.Providers[index], resolved.modelNotices[profile.Name] = withCurrentModelAt(profile, at)
	}
	// A project can lower a limit of the user for the old model. It cannot lift it with an
	// entry for the new one.
	limits, all := maps.Clone(resolved.userModelRPM), resolved.savedModelRPM
	for kind := range kinds {
		limits = withCurrentLimits(limits, kind, at)
		all = withCurrentLimits(all, kind, at)
	}
	mergeModelRPM(&limits, all, true)
	resolved.ModelRPM = limits
	resolved.Provider, resolved.ModelNotice = withCurrentModelAt(resolved.Provider, at)
	resolved.CompactionNotice = compactionNotice(resolved, at)
	return resolved
}

// CurrentModelRPM returns the limits of today for a session that uses the profile now. It
// can have been added after the settings were read, and another model can have ended.
func (resolved ResolvedConfig) CurrentModelRPM(profile ProviderProfile) map[string]int {
	resolved.Providers = append(slices.Clone(resolved.Providers), profile)
	return WithCurrentModels(resolved).ModelRPM
}

// WithProvider makes one of the profiles the active one, with the notice that belongs to it.
func (resolved ResolvedConfig) WithProvider(profile ProviderProfile) ResolvedConfig {
	resolved.Provider, resolved.ActiveProvider = profile, profile.Name
	resolved.ModelNotice = resolved.modelNotices[profile.Name]
	resolved.CompactionNotice = compactionNotice(resolved, now())
	return resolved
}

// compactionNotice is about the model that the user chose for compaction. The
// replacement itself is in providers.CompactionModelID.
func compactionNotice(resolved ResolvedConfig, at time.Time) string {
	profile := resolved.Provider
	profile.Model = CompactionModelSetting(resolved.Preferences.CompactionModel)
	_, gone := currentModelAt(profile, at)
	if gone == "" {
		return ""
	}
	return gone + " for compaction. You can choose another one with preferences.compactionModel or " + CompactionModelEnv + "."
}

// withCurrentLimits lets the limit of a model that is gone count for the one that Zero uses
// in its place, unless that has one, and 0 is one too. Several models can have the same
// replacement, the lowest limit counts then. It does not look at the models in the
// profiles, because /model can replace one too and saves only the new name.
func withCurrentLimits(limits map[string]int, kind ProviderKind, at time.Time) map[string]int {
	moved := make(map[string]int)
	vendor, ok := modelVendors[kind]
	if !ok {
		return limits
	}
	for model, limit := range limits {
		current, _, ok := vendor.current(model, at)
		if !ok || limit == 0 {
			continue
		}
		if lowest := moved[current]; lowest == 0 || limit < lowest {
			moved[current] = limit
		}
	}
	if len(moved) == 0 {
		return limits
	}
	maps.Copy(moved, limits) // an entry for the new model itself goes first
	return moved
}
