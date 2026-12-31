package config

import (
	"fmt"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/Twigpine/zero/internal/modelregistry"
)

var now = time.Now

// WithCurrentModel replaces the model of the profile when OpenAI has shut it down, and
// returns a notice for the user then. Only a profile for OpenAI's own endpoint changes.
func WithCurrentModel(profile ProviderProfile) (ProviderProfile, string) {
	if profile.ProviderKind != ProviderKindOpenAI {
		return profile, ""
	}
	current, ended, ok := modelregistry.CurrentOpenAIModel(profile.Model, now())
	if !ok {
		return profile, ""
	}
	notice := fmt.Sprintf("OpenAI shut down %s on %s, so Zero uses %s instead. You can choose another one with /model, with --model or in your editor.", strings.TrimSpace(profile.Model), ended, current)
	profile.Model = current
	return profile, notice
}

// WithCurrentModels does the same for all profiles of the resolved settings. The saved
// files stay as they are. A limit in ModelRPM goes along to the new model, unless that
// has one of its own.
func WithCurrentModels(resolved ResolvedConfig) ResolvedConfig {
	resolved.Providers = slices.Clone(resolved.Providers)
	for index, profile := range resolved.Providers {
		current, _ := WithCurrentModel(profile)
		resolved.Providers[index] = current
		limit := resolved.ModelRPM[profile.Model]
		if _, own := resolved.ModelRPM[current.Model]; limit > 0 && !own {
			resolved.ModelRPM = maps.Clone(resolved.ModelRPM)
			resolved.ModelRPM[current.Model] = limit
		}
	}
	resolved.Provider, resolved.ModelNotice = WithCurrentModel(resolved.Provider)
	return resolved
}
