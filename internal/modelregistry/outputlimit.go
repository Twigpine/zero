package modelregistry

import (
	"math"
	"os"
	"strings"
	"sync"
	"time"
)

const (
	// Input and output share the window, and some servers reject a request whose
	// input plus requested output does not fit. History is compacted at 70% of the
	// window, so a quarter of it still fits. The list also has entries that give
	// the whole window as the output limit.
	outputWindowDivisor = 4
	// Bounds for a model whose provider is not known. Below the first the list is
	// no better than what is sent without it. The second keeps a wrong guess
	// small: a proxy may forward to a service with a lower limit than the list
	// has, or to one that counts the requested output against the rate limit
	// before the answer starts.
	minUnknownHostOutput = 4096
	maxUnknownHostOutput = 32_000
)

// ListedOutputLimit returns the output limit to request for a model without a
// curated entry, taken from the models.dev snapshot on disk. It never starts or
// waits for a download, and returns 0 when the snapshot does not help.
//
// providerID is the models.dev id of the provider that answers the request.
// Leave it empty when that is not known. A value above what the server allows is
// rejected, so the lowest limit any provider lists for this exact id is used then.
func ListedOutputLimit(providerID, model string) int {
	providers := modelsDevProvidersOfAnyAge()
	model = strings.TrimSpace(model)
	if record, _ := providers.model(providerID, model); record.outputLimit() > 0 {
		return record.outputLimit()
	}
	lowest := 0
	for slug := range providers {
		record, _ := providers.model(slug, model)
		if limit := record.outputLimit(); limit > 0 && (lowest == 0 || limit < lowest) {
			lowest = limit
		}
	}
	if lowest < minUnknownHostOutput {
		return 0
	}
	return min(lowest, maxUnknownHostOutput)
}

func (record modelsDevModel) outputLimit() int {
	if record.Limit.Context > 0 {
		return min(record.Limit.Output, record.Limit.Context/outputWindowDivisor)
	}
	return record.Limit.Output
}

// modelsDevLate holds a snapshot that the registry overlay did not take: one
// that is too old for it, or one that was downloaded after the process started.
var modelsDevLate struct {
	sync.Mutex
	providers modelsDevSnapshot
}

// modelsDevProvidersOfAnyAge is cachedModelsDevProviders without the age limit.
// That limit exists because the curated catalog may be newer than an old
// snapshot, and a model outside the catalog has nothing newer to fall back on.
func modelsDevProvidersOfAnyAge() modelsDevSnapshot {
	if providers := cachedModelsDevProviders(); providers != nil {
		return providers
	}
	if !modelsDevEnabled.Load() || strings.TrimSpace(os.Getenv("ZERO_DISABLE_MODELS_FETCH")) != "" {
		return nil
	}
	modelsDevLate.Lock()
	defer modelsDevLate.Unlock()
	if modelsDevLate.providers == nil {
		modelsDevLate.providers = readModelsDevCache(time.Duration(math.MaxInt64))
	}
	return modelsDevLate.providers
}
