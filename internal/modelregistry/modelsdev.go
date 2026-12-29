package modelregistry

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

// Live models.dev overlay for the curated catalog. The hand-maintained
// DefaultModelEntries list is the source of truth for identity — ids, aliases,
// match patterns, deprecations, escalation targets — but its VOLATILE facts
// (context window, max output tokens, per-million pricing) go stale between
// releases. When a cached snapshot of https://models.dev/api.json is present,
// those fields are refreshed from it at registry construction; everything else
// stays curated. The overlay never adds models (an auto-added entry would lack
// aliases, match patterns, and provider wiring) and never touches the network
// on the registry hot path — fetching happens only in the explicit background
// refresh, cached to disk with a TTL, and in ModelsDevList when there is no
// usable cache.

const (
	modelsDevDefaultURL = "https://models.dev/api.json"
	// modelsDevRefreshAfter is how old the cache may get before a background
	// refresh re-fetches it.
	modelsDevRefreshAfter = 24 * time.Hour
	// modelsDevMaxAge is the oldest cache still applied as an overlay. Beyond
	// this the curated catalog (updated with the binary) is likely fresher than
	// the snapshot, so a stale file is ignored rather than trusted.
	modelsDevMaxAge      = 7 * 24 * time.Hour
	modelsDevFetchLimit  = 32 << 20 // 32MiB guard on the response body
	modelsDevFetchWindow = 15 * time.Second
)

// modelsDevModel is the subset of a models.dev model record the overlay uses.
type modelsDevModel struct {
	Limit struct {
		Context int `json:"context"`
		Input   int `json:"input"`
		Output  int `json:"output"`
	} `json:"limit"`
	Cost struct {
		Input      float64 `json:"input"`
		Output     float64 `json:"output"`
		CacheRead  float64 `json:"cache_read"`
		CacheWrite float64 `json:"cache_write"`
	} `json:"cost"`
	// Kept raw, so that an odd entry cannot make the whole document unreadable.
	Reasoning        json.RawMessage `json:"reasoning"`
	ReasoningOptions json.RawMessage `json:"reasoning_options"`
}

// modelsDevProvider matches one provider object in api.json.
type modelsDevProvider struct {
	Models map[string]modelsDevModel `json:"models"`
}

// DecodeModelList decodes a list of models that Zero did not write. A value of an
// unexpected type, such as a number for a name, is left out and everything around
// it is kept, so that one odd entry does not cost all the others. An answer that
// is not JSON, or something else as a whole, is an error.
func DecodeModelList(data []byte, list any) error {
	err := json.Unmarshal(data, list)
	var odd *json.UnmarshalTypeError
	if errors.As(err, &odd) && odd.Type != reflect.TypeOf(list).Elem() {
		// Unmarshal has gone on after it and only reports the first one.
		return nil
	}
	return err
}

// parseModelsDev decodes an api.json document into provider-slug -> api-model
// -> record. api.json is a top-level object keyed by provider id. It checks a
// download as a whole. Lookups in the saved copy go through openModelsDev.
func parseModelsDev(data []byte) (map[string]map[string]modelsDevModel, error) {
	var doc map[string]modelsDevProvider
	if err := DecodeModelList(data, &doc); err != nil {
		return nil, fmt.Errorf("modelregistry: parse models.dev: %w", err)
	}
	providers := make(map[string]map[string]modelsDevModel, len(doc))
	for slug, provider := range doc {
		if len(provider.Models) == 0 {
			continue
		}
		providers[slug] = provider.Models
	}
	if len(providers) == 0 {
		return nil, fmt.Errorf("modelregistry: models.dev document has no providers")
	}
	return providers, nil
}

// modelsDevSnapshot has a function for each provider of a saved api.json
// document. It returns the raw records of that provider's models.
type modelsDevSnapshot map[string]func() map[string][]byte

// openModelsDev prepares lookups in an api.json document. Zero needs the records
// of a few models, and decoding all of them would hold up the first request, so a
// record is decoded when it is looked up. The result is nil when a part of the
// document is missing. Zero bytes count as missing: a crash can leave them in a
// file, and JSON has none.
func openModelsDev(data []byte) modelsDevSnapshot {
	providers := splitJSONObject(data)
	if len(providers) == 0 || bytes.IndexByte(data, 0) >= 0 {
		return nil
	}
	snapshot := make(modelsDevSnapshot, len(providers))
	for slug, provider := range providers {
		snapshot[slug] = sync.OnceValue(func() map[string][]byte {
			return splitJSONObject(splitJSONObject(provider)["models"])
		})
	}
	return snapshot
}

// model looks up the record of a model. A record that cannot be decoded counts as
// missing.
func (snapshot modelsDevSnapshot) model(slug, id string) (modelsDevModel, bool) {
	models, ok := snapshot[slug]
	if !ok {
		return modelsDevModel{}, false
	}
	var record modelsDevModel
	if raw, ok := models()[id]; !ok || DecodeModelList(raw, &record) != nil {
		return modelsDevModel{}, false
	}
	return record, true
}

// splitJSONObject returns the objects and arrays in a JSON object by their key.
// It leaves out other values, and returns nil when data is not one complete
// object. It is fast because it only follows quotes and brackets, so the values
// it returns still have to be checked.
func splitJSONObject(data []byte) map[string][]byte {
	data = bytes.TrimSpace(data)
	if len(data) == 0 || data[0] != '{' {
		return nil
	}
	values := map[string][]byte{}
	var key []byte
	var open []byte // the brackets that are open, as the ones that close them
	start := 0
	for i := 0; i < len(data); i++ {
		switch data[i] {
		case '"':
			quote := i
			for i++; i < len(data) && data[i] != '"'; i++ {
				if data[i] == '\\' {
					i++
				}
			}
			if len(open) == 1 {
				key = data[quote:min(i+1, len(data))]
			}
		case '{', '[':
			if len(open) == 1 {
				start = i
			}
			open = append(open, data[i]+2) // in ASCII, } is { + 2 and ] is [ + 2
		case '}', ']':
			if open[len(open)-1] != data[i] {
				return nil
			}
			open = open[:len(open)-1]
			if len(open) == 1 {
				var name string
				if json.Unmarshal(key, &name) != nil {
					return nil
				}
				values[name] = data[start : i+1]
			}
			if len(open) == 0 {
				if i+1 < len(data) {
					return nil
				}
				return values
			}
		}
	}
	return nil
}

// modelsDevSlugs maps an entry's provider kind to the models.dev provider ids
// worth checking. Only first-party slugs are used: router entries on models.dev
// carry generic or stale numbers.
func modelsDevSlugs(kind ProviderKind) []string {
	switch kind {
	case ProviderAnthropic:
		return []string{"anthropic"}
	case ProviderOpenAI:
		return []string{"openai"}
	case ProviderGoogle:
		return []string{"google", "google-vertex"}
	default:
		return nil
	}
}

// applyModelsDevOverrides refreshes each curated entry's context limits and
// base pricing from the snapshot, when the snapshot knows the model. Tiered
// pricing is never touched: models.dev has no tier data, and mixing a live
// base rate with curated tiers would misprice the tier boundaries.
func applyModelsDevOverrides(entries []ModelEntry, providers modelsDevSnapshot) []ModelEntry {
	if len(providers) == 0 {
		return entries
	}
	for i := range entries {
		entry := &entries[i]
		var record modelsDevModel
		found := false
		for _, slug := range modelsDevSlugs(entry.Provider) {
			if record, found = providers.model(slug, strings.TrimSpace(entry.APIModel)); found {
				break
			}
		}
		if !found {
			continue
		}
		if record.Limit.Context > 0 {
			entry.ContextLimits.ContextWindow = record.Limit.Context
			entry.ContextLimits.MaxInputTokens = record.Limit.Input
		}
		if record.Limit.Output > 0 {
			entry.ContextLimits.MaxOutputTokens = record.Limit.Output
		}
		if len(entry.Cost.Tiers) == 0 && record.Cost.Input > 0 && record.Cost.Output > 0 {
			entry.Cost.InputPerMillion = record.Cost.Input
			entry.Cost.OutputPerMillion = record.Cost.Output
			if record.Cost.CacheRead > 0 {
				entry.Cost.CachedInputPerMillion = record.Cost.CacheRead
			}
			if record.Cost.CacheWrite > 0 {
				entry.Cost.CacheWritePerMillion = record.Cost.CacheWrite
			}
			entry.Cost.Source = "models.dev/api.json (cached)"
		}
	}
	return entries
}

// ListedInputLimit returns the input limit the cached models.dev snapshot has
// for a model, or 0. It is for models whose provider reports only the total
// window. The snapshot is trusted when it names the same total: any other
// number means that it describes a different version or deployment. Nothing is
// fetched, so without a usable cache the answer is 0.
func ListedInputLimit(provider string, model string, contextWindow int) int {
	record, _ := cachedModelsDevProviders().model(provider, strings.TrimSpace(model))
	if record.Limit.Context != contextWindow {
		return 0
	}
	return record.Limit.Input
}

// modelsDevCachePath returns the on-disk cache location. ZERO_MODELS_CACHE_PATH
// overrides it (used by tests and unusual setups).
func modelsDevCachePath() (string, error) {
	if override := strings.TrimSpace(os.Getenv("ZERO_MODELS_CACHE_PATH")); override != "" {
		return override, nil
	}
	base, err := os.UserCacheDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(base, "zero", "modelsdev.json"), nil
}

var (
	modelsDevOnce    sync.Once
	modelsDevCached  modelsDevSnapshot
	modelsDevEnabled atomic.Bool
)

// EnableModelsDevOverlay opts the process into applying the cached models.dev
// snapshot on top of the curated catalog. The CLI entrypoint calls it; library
// consumers and tests that never do get the curated catalog byte-identical to
// before, so hermetic tests can't be perturbed by a cache file on the machine.
// ZERO_DISABLE_MODELS_FETCH disables both the overlay and the fetch.
func EnableModelsDevOverlay() {
	modelsDevEnabled.Store(true)
}

// cachedModelsDevProviders loads the cached snapshot once per process. Not
// enabled, missing, stale (> modelsDevMaxAge), or incomplete all yield nil and
// the curated catalog is used untouched. A record that cannot be decoded leaves
// only its own model untouched. Read once deliberately:
// DefaultRegistry is called on hot paths (pickers, cost views) and must not
// re-stat the file every time; a background refresh benefits the NEXT process.
func cachedModelsDevProviders() modelsDevSnapshot {
	if !modelsDevEnabled.Load() || strings.TrimSpace(os.Getenv("ZERO_DISABLE_MODELS_FETCH")) != "" {
		return nil
	}
	modelsDevOnce.Do(func() { modelsDevCached = readModelsDevCache(modelsDevMaxAge) })
	return modelsDevCached
}

// readModelsDevCache reads the snapshot from disk. It returns nil when the file
// is missing, incomplete, or older than maxAge.
func readModelsDevCache(maxAge time.Duration) modelsDevSnapshot {
	path, err := modelsDevCachePath()
	if err != nil {
		return nil
	}
	info, err := os.Stat(path)
	if err != nil || time.Since(info.ModTime()) > maxAge {
		return nil
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return nil
	}
	return openModelsDev(data)
}

// startModelsDevRefresh starts a background RefreshModelsDevCache. Tests
// replace it to see whether a refresh was started.
var startModelsDevRefresh = func() {
	go func() { _ = RefreshModelsDevCache(context.Background()) }()
}

// StartModelsDevRefresh refreshes the models.dev cache in the background when
// the fetch is on. ZERO_DISABLE_MODELS_FETCH is read here, before anything is
// started: a refresh goroutine reads the environment when it runs, so one
// started by a caller that had turned the fetch off (a test, through t.Setenv)
// could run after that setting was restored and fetch into the real cache.
func StartModelsDevRefresh() {
	if strings.TrimSpace(os.Getenv("ZERO_DISABLE_MODELS_FETCH")) != "" {
		return
	}
	startModelsDevRefresh()
}

// RefreshModelsDevCache fetches models.dev/api.json into the on-disk cache
// when the cache is missing or older than modelsDevRefreshAfter. It is safe to
// call fire-and-forget from startup (use a goroutine); it never affects the
// current process's registry (see cachedModelsDevProviders). Disabled entirely
// by ZERO_DISABLE_MODELS_FETCH. The URL can be overridden with ZERO_MODELS_URL.
func RefreshModelsDevCache(ctx context.Context) error {
	if strings.TrimSpace(os.Getenv("ZERO_DISABLE_MODELS_FETCH")) != "" {
		return nil
	}
	path, err := modelsDevCachePath()
	if err != nil {
		return err
	}
	_, err = refreshModelsDev(ctx, path, modelsDevRefreshAfter)
	return err
}

// ModelsDevList returns the models.dev document for callers that need more of
// it than the overlay keeps. It comes from the on-disk cache. Only when there
// is none, or it is older than modelsDevMaxAge, is the list downloaded first,
// and an old one is still used when that fails.
func ModelsDevList(ctx context.Context) ([]byte, error) {
	if strings.TrimSpace(os.Getenv("ZERO_DISABLE_MODELS_FETCH")) != "" {
		return nil, errors.New("modelregistry: ZERO_DISABLE_MODELS_FETCH turns the models.dev list off")
	}
	path, err := modelsDevCachePath()
	if err != nil {
		return nil, err
	}
	var refreshErr error
	if !modelsDevCacheIsFresh(path, modelsDevMaxAge) {
		var data []byte
		if data, refreshErr = refreshModelsDev(ctx, path, modelsDevMaxAge); data != nil {
			return data, nil
		}
	}
	data, err := os.ReadFile(path)
	if err != nil && refreshErr != nil {
		return nil, refreshErr
	}
	return data, err
}

func modelsDevCacheIsFresh(path string, maxAge time.Duration) bool {
	info, err := os.Stat(path)
	return err == nil && time.Since(info.ModTime()) < maxAge
}

var (
	// modelsDevTurn is held during a download. Whoever needs the list meanwhile
	// waits for that copy and does not start a second download.
	modelsDevTurn = make(chan struct{}, 1)
	// modelsDevUnsaved keeps a list that could not be written to its cache
	// path, so that it is not downloaded again while it is recent. Guarded by
	// modelsDevTurn.
	modelsDevUnsaved = map[string]modelsDevCopy{}
)

type modelsDevCopy struct {
	data       []byte
	downloaded time.Time
}

// refreshModelsDev downloads the list and saves it, unless another caller has
// done so by the time it is this one's turn. The list is returned when it was
// downloaded, also when it could not be saved. When the download fails, that is
// the copy from the last time, if it is not on disk.
func refreshModelsDev(ctx context.Context, path string, maxAge time.Duration) ([]byte, error) {
	select {
	case modelsDevTurn <- struct{}{}:
		defer func() { <-modelsDevTurn }()
	case <-ctx.Done():
		return nil, ctx.Err()
	}
	if modelsDevCacheIsFresh(path, maxAge) {
		return nil, nil
	}
	unsaved := modelsDevUnsaved[path]
	if unsaved.data != nil && time.Since(unsaved.downloaded) < maxAge {
		return unsaved.data, nil
	}
	data, err := downloadModelsDev(ctx)
	if err != nil {
		return unsaved.data, err
	}
	if err := saveModelsDev(path, data); err != nil {
		modelsDevUnsaved[path] = modelsDevCopy{data: data, downloaded: time.Now()}
		return data, err
	}
	delete(modelsDevUnsaved, path)
	return data, nil
}

func downloadModelsDev(ctx context.Context) ([]byte, error) {
	url := strings.TrimSpace(os.Getenv("ZERO_MODELS_URL"))
	if url == "" {
		url = modelsDevDefaultURL
	}
	fetchCtx, cancel := context.WithTimeout(ctx, modelsDevFetchWindow)
	defer cancel()
	request, err := http.NewRequestWithContext(fetchCtx, http.MethodGet, url, nil)
	if err != nil {
		return nil, err
	}
	request.Header.Set("User-Agent", "zero-models-refresh/0.1")
	response, err := http.DefaultClient.Do(request)
	if err != nil {
		return nil, err
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("modelregistry: models.dev fetch: HTTP %d", response.StatusCode)
	}
	data, err := io.ReadAll(io.LimitReader(response.Body, modelsDevFetchLimit+1))
	if err != nil {
		return nil, err
	}
	if len(data) > modelsDevFetchLimit {
		return nil, fmt.Errorf("modelregistry: models.dev response is %d bytes, exceeds %d byte limit", len(data), modelsDevFetchLimit)
	}
	// Validate before persisting: a bad body must never clobber a good cache.
	if _, err := parseModelsDev(data); err != nil {
		return nil, err
	}
	return data, nil
}

// saveModelsDev replaces the cache with data in one step.
func saveModelsDev(path string, data []byte) error {
	if strings.TrimSpace(os.Getenv("ZERO_MODELS_CACHE_PATH")) == "" {
		removeModelsDevLeftovers(filepath.Dir(path))
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	temp, err := os.CreateTemp(filepath.Dir(path), "modelsdev-*.json")
	if err != nil {
		return err
	}
	if _, err := temp.Write(data); err != nil {
		_ = temp.Close()
		_ = os.Remove(temp.Name())
		return err
	}
	if err := temp.Close(); err != nil {
		_ = os.Remove(temp.Name())
		return err
	}
	// On Windows an open reader can prevent replacing the cache.
	if err := os.Rename(temp.Name(), path); err != nil {
		_ = os.Remove(temp.Name())
		return err
	}
	return nil
}

// removeModelsDevLeftovers deletes temporary files that a process killed during
// a save left in dir, or a version that kept them after a failed rename. Another
// process may be saving right now, so a file has to be a day old. Only names
// that os.CreateTemp makes in saveModelsDev count. dir has to be Zero's own
// cache folder: in a folder the user chose, a file such as modelsdev-2026.json
// may be theirs.
func removeModelsDevLeftovers(dir string) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return
	}
	for _, entry := range entries {
		random, isTemp := strings.CutPrefix(entry.Name(), "modelsdev-")
		random, isJSON := strings.CutSuffix(random, ".json")
		if !isTemp || !isJSON || random == "" || strings.Trim(random, "0123456789") != "" || !entry.Type().IsRegular() {
			continue
		}
		if info, err := entry.Info(); err == nil && time.Since(info.ModTime()) > modelsDevRefreshAfter {
			_ = os.Remove(filepath.Join(dir, entry.Name()))
		}
	}
}
