package providermodeldiscovery

import (
	"slices"
	"strings"

	"github.com/Twigpine/zero/internal/config"
	"github.com/Twigpine/zero/internal/modelregistry"
	"github.com/Twigpine/zero/internal/providercatalog"
	"github.com/Twigpine/zero/internal/providermodelcatalog"
)

// ReasoningEfforts returns the effort levels of a model, weakest first. Every
// place that offers, accepts or sends a level takes them from here: from the
// registry, then from the provider's own list in models, which may be nil, then
// from the models.dev list on disk. Nothing is fetched.
//
// known is false when none of them has the answer. The levels are then a guess
// that is good enough to offer, but not to turn down a level the user asked for.
func ReasoningEfforts(registry modelregistry.Registry, profile config.ProviderProfile, model string, models []Model) (levels []modelregistry.ReasoningEffort, known bool) {
	model = strings.TrimSpace(model)
	registry = registry.ForProvider(profile.CatalogID)
	if _, ok := registry.Get(model); ok {
		return registry.ReasoningEfforts(model), true
	}
	for _, listed := range models {
		// A list with only "none" says that there are no levels. One with only names
		// that Zero does not know says nothing.
		if slices.ContainsFunc(listed.ReasoningEfforts, isLevel) && strings.EqualFold(strings.TrimSpace(listed.ID), model) {
			return modelregistry.ReasoningEffortLevels(listed.ReasoningEfforts), true
		}
	}
	if provider, ok := profileDescriptor(profile); ok {
		levels, known = modelregistry.ListedReasoningEfforts(providermodelcatalog.ModelsDevProviderID(provider), model)
		if provider.ID == "chatgpt" {
			// models.dev has the API's levels here. The subscription has more.
			known = false
		}
	}
	if len(levels) == 0 && !known {
		levels = registry.ReasoningEfforts(model) // by its name
	}
	return levels, known
}

func isLevel(name string) bool {
	return modelregistry.ValidReasoningEffort(modelregistry.ReasoningEffort(strings.ToLower(strings.TrimSpace(name))))
}

// profileDescriptor returns the catalog entry of the provider behind a profile: the
// one it names, the one whose address it has, or the vendor whose API it uses.
func profileDescriptor(profile config.ProviderProfile) (providercatalog.Descriptor, bool) {
	if provider, ok := providercatalog.Get(profile.CatalogID); ok && !provider.Custom {
		return provider, true
	}
	if provider, ok := providercatalog.Find(func(provider providercatalog.Descriptor) bool {
		return providercatalog.IsCatalogBaseURL(provider, profile.BaseURL)
	}); ok {
		return provider, true
	}
	return providercatalog.Get(string(profile.ProviderKind))
}
