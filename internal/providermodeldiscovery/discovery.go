package providermodeldiscovery

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/Twigpine/zero/internal/config"
	"github.com/Twigpine/zero/internal/modelregistry"
	"github.com/Twigpine/zero/internal/providercatalog"
	"github.com/Twigpine/zero/internal/providermodelcatalog"
	"github.com/Twigpine/zero/internal/providers/openai"
	"github.com/Twigpine/zero/internal/providers/providerio"
)

const (
	anthropicVersion = "2023-06-01"
	// GPT-6.1 Terra's documented Codex client floor: https://learn.chatgpt.com/docs/models.
	chatGPTModelsProtocolVersion = "0.159.0"
	chatGPTMetadataTimeout       = time.Second
)

type Model struct {
	ID                     string
	Description            string
	ContextWindow          int
	MaxInputTokens         int // 0 when no separate input limit is known
	ToolCall               bool
	Reasoning              bool
	ReasoningEfforts       []string
	DefaultReasoningEffort string
	ServiceTiers           []string
	DefaultServiceTier     string
	InputModalities        []string
	OutputModalities       []string
	InputCost              float64
	OutputCost             float64
	Tags                   []string
	Source                 string
}

// PromptLimit returns the longest prompt the provider accepts for the model, or
// 0 when its window is not known. See modelregistry.ContextLimits.
func (model Model) PromptLimit() int {
	return modelregistry.ContextLimits{ContextWindow: model.ContextWindow, MaxInputTokens: model.MaxInputTokens}.PromptLimit()
}

type Options struct {
	HTTPClient           *http.Client
	ModelsDevURL         string
	OpenGatewayURL       string
	OpenRouterURL        string
	OAuthResolver        providerio.TokenResolver
	CodexAccountResolver openai.CodexAccountResolver
	UserAgent            string
	ClientVersion        string
}

func DiscoverCatalog(ctx context.Context, provider providercatalog.Descriptor, profile config.ProviderProfile, options Options) ([]Model, error) {
	models, err := discoverCatalog(ctx, provider, profile, options)
	for i := range models {
		models[i] = withInputLimit(provider, models[i])
	}
	return models, err
}

// withInputLimit fills in the input limit of a model whose source names only the
// total window, as the live list of OpenRouter does.
func withInputLimit(provider providercatalog.Descriptor, model Model) Model {
	if model.MaxInputTokens == 0 {
		model.MaxInputTokens = modelregistry.ListedInputLimit(providermodelcatalog.ModelsDevProviderID(provider), model.ID, model.ContextWindow)
	}
	return model
}

func discoverCatalog(ctx context.Context, provider providercatalog.Descriptor, profile config.ProviderProfile, options Options) ([]Model, error) {
	if providercatalog.NormalizeID(provider.ID) == "chatgpt" {
		// Public OpenAI metadata cannot establish subscription entitlements. Probe
		// the account first and surface failures instead of calling metadata live.
		liveModels, err := Discover(ctx, profile, options)
		if err != nil {
			return nil, err
		}
		// Enrichment is optional and must not consume the caller's entire discovery
		// budget, leaving a working subscription looking unavailable.
		metadataCtx, cancel := context.WithTimeout(ctx, chatGPTMetadataTimeout)
		defer cancel()
		catalogModels, _ := fetchCatalogModels(metadataCtx, provider, options)
		models := mergeLiveModels(provider, liveModels, catalogModels)
		if len(models) == 0 {
			return nil, fmt.Errorf("ChatGPT models endpoint returned no visible coding models")
		}
		return models, nil
	}
	// Both are asked at the same time. Either can stay without an answer until the
	// time is up, and what the other one lists has to arrive anyway.
	canProbe := canProbeProvider(provider, profile, options)
	var liveModels []Model
	var liveErr error
	var probe sync.WaitGroup
	if canProbe {
		probe.Go(func() { liveModels, liveErr = Discover(ctx, profile, options) })
	}
	catalogModels, catalogErr := fetchCatalogModels(ctx, provider, options)
	probe.Wait()
	if canProbe {
		if liveErr == nil {
			if merged := mergeLiveModels(provider, liveModels, catalogModels); len(merged) > 0 {
				return merged, nil
			}
			// Live probe returned 200 but its model ids didn't match the catalog, so
			// the merge is empty. Fall through to the curated catalog below instead of
			// returning an empty list that collapses the picker to the bare built-in
			// set (and shows a misleading "no model ids" error) (M11).
		} else if len(catalogModels) == 0 || provider.Local {
			return nil, liveErr
		}
	}
	// A local server only has the models that were installed on it, so a list
	// from elsewhere cannot stand in for its answer.
	if len(catalogModels) > 0 && !provider.Local {
		return withBuiltInModels(provider, catalogModels), nil
	}
	if catalogErr != nil {
		return nil, catalogErr
	}
	return nil, fmt.Errorf("no provider models discovered")
}

// withBuiltInModels adds the built-in models that models.dev does not list. The
// picker offers them when it has no list at all, so one that lacks them must not
// take them away. A list that comes from the provider itself is complete.
func withBuiltInModels(provider providercatalog.Descriptor, models []Model) []Model {
	if models[0].Source != providermodelcatalog.ModelsDevSource {
		return models
	}
	listed := map[string]bool{}
	for _, model := range models {
		listed[model.ID] = true
	}
	for _, model := range modelsFromCatalog(providermodelcatalog.Models(provider)) {
		if !listed[model.ID] {
			models = append(models, model)
		}
	}
	return models
}

// canProbeProvider reports whether the provider can be asked for its models.
// OpenRouter and OpenGateway publish public live model lists. They are probed
// even without credentials so the picker stays current before a key is entered.
func canProbeProvider(provider providercatalog.Descriptor, profile config.ProviderProfile, options Options) bool {
	return modelDiscoveryAllowed(profile) && (!provider.RequiresAuth ||
		discoveryHasCredential(profile) ||
		options.OAuthResolver != nil ||
		publicLiveCatalogProvider(provider, profile))
}

// contextWindowProbeTimeout leaves time for the catalog when the provider does
// not answer.
const contextWindowProbeTimeout = 3 * time.Second

// DiscoverContextWindow returns the longest prompt the profile's model accepts, or 0
// when neither the provider nor the remote catalog knows it. The provider is
// asked first: it is what serves the model and its list is small. The catalog is
// several megabytes, which a headless run waits for when none is on disk.
// For ChatGPT, the catalog can only fill in a window for a model the account lists.
func DiscoverContextWindow(ctx context.Context, provider providercatalog.Descriptor, profile config.ProviderProfile, options Options) int {
	return discoverContextWindow(ctx, provider, profile, options, contextWindowProbeTimeout)
}

func discoverContextWindow(ctx context.Context, provider providercatalog.Descriptor, profile config.ProviderProfile, options Options, probeTimeout time.Duration) int {
	var listed bool
	if canProbeProvider(provider, profile, options) {
		probeCtx, cancel := context.WithTimeout(ctx, probeTimeout)
		defer cancel()
		if models, err := Discover(probeCtx, profile, options); err == nil {
			var window int
			window, listed = contextWindowOf(provider, models, profile.Model)
			if window > 0 {
				return window
			}
		}
	}
	if providercatalog.NormalizeID(provider.ID) == "chatgpt" {
		if !listed {
			return 0
		}
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, chatGPTMetadataTimeout)
		defer cancel()
	}
	models, err := fetchCatalogModels(ctx, provider, options)
	if err != nil {
		return 0
	}
	window, _ := contextWindowOf(provider, models, profile.Model)
	return window
}

// A provider can list a model without reporting its window.
func contextWindowOf(provider providercatalog.Descriptor, models []Model, id string) (window int, listed bool) {
	id = strings.TrimSpace(id)
	for _, model := range models {
		if strings.EqualFold(strings.TrimSpace(model.ID), id) {
			listed = true
			if model.ContextWindow > 0 {
				return withInputLimit(provider, model).PromptLimit(), true
			}
		}
	}
	return 0, listed
}

func publicLiveCatalogProvider(provider providercatalog.Descriptor, profile config.ProviderProfile) bool {
	return providermodelcatalog.PublicLiveCatalog(provider.ID) ||
		providermodelcatalog.PublicLiveCatalog(profile.CatalogID)
}

// discoveryHasCredential reports whether the profile carries a usable credential
// for an authenticated /models probe. A profile may authenticate via a raw
// auth-header value instead of APIKey, so treat either as present — consistent
// with config credential checks and zerocommands ProviderSnapshot.APIKeySet.
func discoveryHasCredential(profile config.ProviderProfile) bool {
	return strings.TrimSpace(profile.APIKey) != "" || strings.TrimSpace(profile.AuthHeaderValue) != ""
}

func Discover(ctx context.Context, profile config.ProviderProfile, options Options) ([]Model, error) {
	switch discoveryProviderKind(profile) {
	case config.ProviderKindOpenAI, config.ProviderKindOpenAICompatible:
		return discoverOpenAIModels(ctx, profile, options)
	case config.ProviderKindAnthropic, config.ProviderKindAnthropicCompat:
		return discoverAnthropicModels(ctx, profile, options)
	default:
		return nil, fmt.Errorf("provider %s does not expose model discovery", displayProviderName(profile))
	}
}

// DiscoverOllamaContextWindow asks a local Ollama daemon for a model's context
// length via its native /api/show endpoint. The generic /v1/models probe
// (parseModelsResponse) only ever returns id/description — OpenAI-compatible
// listings don't carry context-window metadata, and a custom/local model tag
// (e.g. a user's own Ollama pull, including a ":cloud"-tagged model proxied
// through the local daemon) has no curated-catalog entry to borrow one from
// either, so modelContextWindow has nothing to show for it without this. Only
// meaningful for the local Ollama provider (baseURL like
// http://localhost:11434/v1) — Ollama Cloud's hosted API is a different
// service and isn't assumed to expose the same endpoint.
func DiscoverOllamaContextWindow(ctx context.Context, baseURL string, model string, options Options) (int, error) {
	model = strings.TrimSpace(model)
	if model == "" {
		return 0, fmt.Errorf("model name is required")
	}
	endpoint, err := ollamaShowEndpoint(baseURL)
	if err != nil {
		return 0, err
	}
	payload, err := json.Marshal(struct {
		Model string `json:"model"`
	}{Model: model})
	if err != nil {
		return 0, err
	}
	request, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, strings.NewReader(string(payload)))
	if err != nil {
		return 0, err
	}
	request.Header.Set("Content-Type", "application/json")
	request.Header.Set("Accept", "application/json")

	client := options.HTTPClient
	if client == nil {
		client = &http.Client{Timeout: 10 * time.Second}
	}
	response, err := client.Do(request)
	if err != nil {
		return 0, err
	}
	defer response.Body.Close()

	body, err := io.ReadAll(io.LimitReader(response.Body, 1<<20))
	if err != nil {
		return 0, err
	}
	if response.StatusCode < 200 || response.StatusCode >= 300 {
		return 0, fmt.Errorf("ollama show endpoint returned %s: %s", response.Status, strings.TrimSpace(string(body)))
	}
	return parseOllamaShowContextWindow(body)
}

// ollamaShowEndpoint derives the native Ollama API root from the
// OpenAI-compatible base URL Zero stores for the provider (".../v1") and
// appends /api/show.
func ollamaShowEndpoint(baseURL string) (string, error) {
	baseURL = strings.TrimSpace(baseURL)
	if baseURL == "" {
		return "", fmt.Errorf("provider base URL is required for ollama model discovery")
	}
	parsed, err := url.Parse(baseURL)
	if err != nil || parsed.Scheme == "" || parsed.Host == "" {
		return "", fmt.Errorf("invalid provider base URL %q", baseURL)
	}
	path := strings.TrimRight(parsed.Path, "/")
	path = strings.TrimSuffix(path, "/v1")
	parsed.Path = strings.TrimRight(path, "/") + "/api/show"
	parsed.RawQuery = ""
	parsed.Fragment = ""
	return parsed.String(), nil
}

// parseOllamaShowContextWindow extracts the context length from an
// /api/show response. Ollama reports it under model_info with an
// architecture-prefixed key (e.g. "llama.context_length",
// "qwen2.context_length") — the prefix varies by model family, so this scans
// for any key ending in ".context_length" rather than hardcoding one.
func parseOllamaShowContextWindow(body []byte) (int, error) {
	// model_info mixes value types (strings like "general.architecture", numbers
	// like "*.context_length"), so decode values generically and only try to
	// read a number out of the one key we actually care about.
	var payload struct {
		ModelInfo map[string]any `json:"model_info"`
	}
	if err := json.Unmarshal(body, &payload); err != nil {
		return 0, fmt.Errorf("decode ollama show response: %w", err)
	}
	for key, value := range payload.ModelInfo {
		if !strings.HasSuffix(key, ".context_length") {
			continue
		}
		if window, ok := value.(float64); ok && window > 0 {
			return int(window), nil
		}
	}
	return 0, fmt.Errorf("ollama show response did not report a context length")
}

func discoverOpenAIModels(ctx context.Context, profile config.ProviderProfile, options Options) ([]Model, error) {
	endpoint, err := modelsEndpoint(profile.BaseURL)
	if err != nil {
		return nil, err
	}
	var configure func(*http.Request)
	if providercatalog.NormalizeID(profile.CatalogID) == "chatgpt" {
		parsed, parseErr := url.Parse(endpoint)
		if parseErr != nil {
			return nil, fmt.Errorf("parse ChatGPT models endpoint: %w", parseErr)
		}
		clientVersion := strings.TrimSpace(options.ClientVersion)
		if clientVersion == "" {
			clientVersion = chatGPTModelsProtocolVersion
		}
		query := parsed.Query()
		query.Set("client_version", clientVersion)
		parsed.RawQuery = query.Encode()
		endpoint = parsed.String()
		configure = func(request *http.Request) {
			account := ""
			if options.CodexAccountResolver != nil {
				if resolved, ok, resolveErr := options.CodexAccountResolver(request.Context()); resolveErr == nil && ok {
					account = resolved
				}
			}
			openai.ApplyCodexHeaders(request, account, options.UserAgent)
		}
	}
	return fetchProviderModels(ctx, endpoint, profile, options, providerio.AuthHeaders{
		APIKey:            profile.APIKey,
		DefaultAuthHeader: "Authorization",
		DefaultAuthScheme: "Bearer",
		AuthHeader:        profile.AuthHeader,
		AuthScheme:        profile.AuthScheme,
		AuthHeaderValue:   profile.AuthHeaderValue,
		CustomHeaders:     providerio.CopyHeaders(profile.CustomHeaders),
	}, configure)
}

func discoverAnthropicModels(ctx context.Context, profile config.ProviderProfile, options Options) ([]Model, error) {
	endpoint, err := anthropicModelsEndpoint(profile.BaseURL)
	if err != nil {
		return nil, err
	}
	return fetchProviderModels(ctx, endpoint, profile, options, providerio.AuthHeaders{
		APIKey:            profile.APIKey,
		DefaultAuthHeader: "x-api-key",
		AuthHeader:        profile.AuthHeader,
		AuthScheme:        profile.AuthScheme,
		AuthHeaderValue:   profile.AuthHeaderValue,
		CustomHeaders:     profile.CustomHeaders,
	}, func(request *http.Request) {
		request.Header.Set("anthropic-version", anthropicVersion)
	})
}

func fetchProviderModels(ctx context.Context, endpoint string, profile config.ProviderProfile, options Options, auth providerio.AuthHeaders, configure func(*http.Request)) ([]Model, error) {
	client := options.HTTPClient
	if client == nil {
		client = &http.Client{Timeout: 10 * time.Second}
	}
	resolver := options.OAuthResolver
	var resolvedSecrets []string
	if resolver != nil {
		resolver = func(ctx context.Context, force bool) (string, string, bool, error) {
			header, value, ok, err := options.OAuthResolver(ctx, force)
			if ok {
				// Include both attempts: an upstream may echo either the rejected
				// bearer or its replacement in a failure response.
				resolvedSecrets = append(resolvedSecrets, value, strings.TrimSpace(strings.TrimPrefix(value, "Bearer ")))
			}
			return header, value, ok, err
		}
	}
	redact := func(err error) error { return redactDiscoveryError(err, profile, resolvedSecrets...) }
	response, err := providerio.SendWithAuthRetry(ctx, client, http.MethodGet, endpoint, nil, auth, resolver, func(request *http.Request) {
		request.Header.Set("Accept", "application/json")
		if configure != nil {
			configure(request)
		}
	}, 1)
	if err != nil {
		return nil, redact(err)
	}
	defer response.Body.Close()

	body, err := io.ReadAll(io.LimitReader(response.Body, providermodelcatalog.ListReadLimit(response.StatusCode)))
	if err != nil {
		return nil, redact(err)
	}
	if response.StatusCode < 200 || response.StatusCode >= 300 {
		return nil, redact(fmt.Errorf("models endpoint returned %s: %s", response.Status, strings.TrimSpace(string(body))))
	}
	if len(body) > providermodelcatalog.ListSizeLimit {
		return nil, fmt.Errorf("the list of models is larger than the limit of %d MiB", providermodelcatalog.ListSizeLimit>>20)
	}

	models, err := parseModelsResponse(body)
	if err != nil {
		return nil, redact(err)
	}
	return models, nil
}

func modelDiscoveryAllowed(profile config.ProviderProfile) bool {
	switch discoveryProviderKind(profile) {
	case config.ProviderKindOpenAI, config.ProviderKindOpenAICompatible, config.ProviderKindAnthropic, config.ProviderKindAnthropicCompat:
		return true
	default:
		return false
	}
}

func discoveryProviderKind(profile config.ProviderProfile) config.ProviderKind {
	kind := config.ProviderKind(strings.TrimSpace(strings.ToLower(string(profile.ProviderKind))))
	if kind == "" {
		kind = config.ProviderKind(strings.TrimSpace(strings.ToLower(profile.Provider)))
	}
	return kind
}

func modelsEndpoint(baseURL string) (string, error) {
	baseURL = strings.TrimSpace(baseURL)
	if baseURL == "" {
		return "", fmt.Errorf("provider base URL is required for model discovery")
	}
	parsed, err := url.Parse(baseURL)
	if err != nil || parsed.Scheme == "" || parsed.Host == "" {
		return "", fmt.Errorf("invalid provider base URL %q", baseURL)
	}
	parsed.Path = strings.TrimRight(parsed.Path, "/") + "/models"
	parsed.RawQuery = ""
	parsed.Fragment = ""
	return parsed.String(), nil
}

func anthropicModelsEndpoint(baseURL string) (string, error) {
	baseURL = strings.TrimSpace(baseURL)
	if baseURL == "" {
		return "", fmt.Errorf("provider base URL is required for model discovery")
	}
	parsed, err := url.Parse(baseURL)
	if err != nil || parsed.Scheme == "" || parsed.Host == "" {
		return "", fmt.Errorf("invalid provider base URL %q", baseURL)
	}
	path := strings.TrimRight(parsed.Path, "/")
	if strings.HasSuffix(strings.ToLower(path), "/v1") {
		parsed.Path = path + "/models"
	} else {
		parsed.Path = path + "/v1/models"
	}
	parsed.RawQuery = ""
	parsed.Fragment = ""
	return parsed.String(), nil
}

type modelsResponseItem struct {
	ID                 string   `json:"id"`
	Slug               string   `json:"slug"`
	DisplayName        string   `json:"display_name"`
	Name               string   `json:"name"`
	Description        string   `json:"description"`
	Visibility         string   `json:"visibility"`
	Status             string   `json:"status"`
	ContextWindow      int      `json:"context_window"`
	ContextWindowAlt   int      `json:"contextWindow"`
	ContextLength      int      `json:"context_length"`
	MaxContextLength   int      `json:"max_context_length"`
	Free               bool     `json:"free"`
	IsFree             bool     `json:"is_free"`
	ToolCall           bool     `json:"tool_call"`
	ToolCallCamel      bool     `json:"toolCall"`
	Tools              bool     `json:"tools"`
	ReasoningEfforts   []string `json:"reasoning_efforts"`
	DefaultReasoning   string   `json:"default_reasoning_level"`
	SupportedReasoning []struct {
		Effort string `json:"effort"`
	} `json:"supported_reasoning_levels"`
	ServiceTiers []struct {
		ID string `json:"id"`
	} `json:"service_tiers"`
	AdditionalSpeedTiers []string `json:"additional_speed_tiers"`
	DefaultServiceTier   string   `json:"default_service_tier"`
	SupportedParameters  []string `json:"supported_parameters"`
	Modalities           struct {
		Input  []string `json:"input"`
		Output []string `json:"output"`
	} `json:"modalities"`
	Architecture struct {
		InputModalities  []string `json:"input_modalities"`
		OutputModalities []string `json:"output_modalities"`
	} `json:"architecture"`
	// A boolean or an object, see providermodelcatalog.ParseReasoning.
	Reasoning json.RawMessage `json:"reasoning"`
}

type modelsResponse struct {
	Data   []modelsResponseItem `json:"data"`
	Models []modelsResponseItem `json:"models"`
}

func parseModelsResponse(body []byte) ([]Model, error) {
	var payload modelsResponse
	if err := modelregistry.DecodeModelList(body, &payload); err != nil {
		return nil, fmt.Errorf("decode models response: %w", err)
	}
	seen := map[string]bool{}
	items := payload.Data
	if len(items) == 0 {
		items = payload.Models
	}
	models := make([]Model, 0, len(items))
	for _, item := range items {
		id := firstNonEmptyDiscovery(item.ID, item.Slug)
		if id == "" || seen[id] {
			continue
		}
		// The ChatGPT catalog includes hidden/internal entries alongside picker
		// models. Generic OpenAI-compatible responses omit visibility entirely.
		if visibility := strings.ToLower(strings.TrimSpace(item.Visibility)); visibility != "" && visibility != "list" {
			continue
		}
		// OpenGateway marks lifecycle with status "active" | "retired" (retired
		// entries only appear with ?status=all). Never offer a retired model.
		if strings.EqualFold(strings.TrimSpace(item.Status), "retired") {
			continue
		}
		seen[id] = true
		description := firstNonEmptyDiscovery(
			item.DisplayName,
			item.Name,
			item.Description,
		)
		if (item.Free || item.IsFree || strings.HasSuffix(strings.ToLower(id), ":free")) &&
			description != "" &&
			!strings.Contains(strings.ToLower(description), "free") {
			description = description + " (free)"
		}
		contextWindow := firstPositiveDiscovery(
			item.ContextWindow,
			item.ContextWindowAlt,
			item.ContextLength,
			item.MaxContextLength,
		)
		toolCall := item.ToolCall || item.ToolCallCamel || item.Tools ||
			discoveryContainsFold(item.SupportedParameters, "tools")
		reasoning, listedEfforts := providermodelcatalog.ParseReasoning(item.Reasoning)
		reasoning = reasoning ||
			discoveryContainsFold(item.SupportedParameters, "reasoning") ||
			discoveryContainsFold(item.SupportedParameters, "reasoning_effort") ||
			discoveryContainsFold(item.SupportedParameters, "include_reasoning")
		efforts := reasoningEfforts(item, listedEfforts)
		serviceTiers := modelServiceTiers(item)
		inputModalities := providermodelcatalog.CleanModalities(item.Modalities.Input)
		if len(inputModalities) == 0 {
			inputModalities = providermodelcatalog.CleanModalities(item.Architecture.InputModalities)
		}
		outputModalities := providermodelcatalog.CleanModalities(item.Modalities.Output)
		if len(outputModalities) == 0 {
			outputModalities = providermodelcatalog.CleanModalities(item.Architecture.OutputModalities)
		}
		models = append(models, Model{
			ID:                     id,
			Description:            description,
			ContextWindow:          contextWindow,
			ToolCall:               toolCall,
			Reasoning:              reasoning || len(efforts) > 0,
			ReasoningEfforts:       efforts,
			DefaultReasoningEffort: strings.TrimSpace(item.DefaultReasoning),
			ServiceTiers:           serviceTiers,
			DefaultServiceTier:     normalizeServiceTier(item.DefaultServiceTier),
			InputModalities:        inputModalities,
			OutputModalities:       outputModalities,
			Source:                 "live",
		})
	}
	sort.SliceStable(models, func(i, j int) bool {
		return models[i].ID < models[j].ID
	})
	if len(models) == 0 {
		return nil, fmt.Errorf("models endpoint returned no model ids")
	}
	return models, nil
}

func modelServiceTiers(item modelsResponseItem) []string {
	values := append([]string{}, item.AdditionalSpeedTiers...)
	for _, tier := range item.ServiceTiers {
		values = append(values, tier.ID)
	}
	seen := map[string]bool{}
	result := make([]string, 0, len(values))
	for _, value := range values {
		value = normalizeServiceTier(value)
		if value == "" || seen[value] {
			continue
		}
		seen[value] = true
		result = append(result, value)
	}
	return result
}

func normalizeServiceTier(value string) string {
	value = strings.ToLower(strings.TrimSpace(value))
	if value == "fast" {
		return "priority"
	}
	return value
}

func reasoningEfforts(item modelsResponseItem, listed []string) []string {
	efforts := append(append([]string{}, item.ReasoningEfforts...), listed...)
	for _, level := range item.SupportedReasoning {
		efforts = append(efforts, level.Effort)
	}
	seen := map[string]bool{}
	result := make([]string, 0, len(efforts))
	for _, effort := range efforts {
		effort = strings.ToLower(strings.TrimSpace(effort))
		if effort == "" || seen[effort] {
			continue
		}
		seen[effort] = true
		result = append(result, effort)
	}
	return result
}

func fetchCatalogModels(ctx context.Context, provider providercatalog.Descriptor, options Options) ([]Model, error) {
	models, err := providermodelcatalog.FetchRemote(ctx, provider, providermodelcatalog.FetchOptions{
		HTTPClient:     options.HTTPClient,
		ModelsDevURL:   options.ModelsDevURL,
		OpenGatewayURL: options.OpenGatewayURL,
		OpenRouterURL:  options.OpenRouterURL,
	})
	if err != nil {
		return nil, err
	}
	return modelsFromCatalog(models), nil
}

func modelsFromCatalog(models []providermodelcatalog.Model) []Model {
	result := make([]Model, 0, len(models))
	for _, model := range models {
		result = append(result, Model{
			ID:                     model.ID,
			Description:            model.Description,
			ContextWindow:          model.ContextWindow,
			MaxInputTokens:         model.MaxInputTokens,
			ToolCall:               model.ToolCall,
			Reasoning:              model.Reasoning,
			ReasoningEfforts:       append([]string{}, model.ReasoningEfforts...),
			DefaultReasoningEffort: model.DefaultReasoningEffort,
			ServiceTiers:           append([]string{}, model.ServiceTiers...),
			DefaultServiceTier:     model.DefaultServiceTier,
			InputModalities:        append([]string{}, model.InputModalities...),
			OutputModalities:       append([]string{}, model.OutputModalities...),
			InputCost:              model.InputCost,
			OutputCost:             model.OutputCost,
			Tags:                   append([]string{}, model.Tags...),
			Source:                 model.Source,
		})
	}
	return result
}

func mergeLiveModels(provider providercatalog.Descriptor, liveModels []Model, catalogModels []Model) []Model {
	byID := map[string]Model{}
	for _, model := range catalogModels {
		byID[model.ID] = model
	}
	// Aggregators publish the live list as the source of truth. Elsewhere an id
	// that only the live list has must look like a coding model.
	preferLive := provider.Local ||
		providermodelcatalog.PublicLiveCatalog(provider.ID) ||
		providercatalog.NormalizeID(provider.ID) == "chatgpt"
	result := make([]Model, 0, len(liveModels))
	for _, live := range liveModels {
		if catalog, ok := byID[live.ID]; ok {
			if preferLive {
				if providermodelcatalog.IsKnownNonCodingModelID(catalog.ID) {
					continue
				}
			} else if !providermodelcatalog.IsCodingModel(catalogModelFromDiscovery(catalog)) {
				continue
			}
			// Prefer catalog metadata (tools, cost) but fill gaps from live. The
			// provider knows best how long a window it serves, and an input limit
			// that is listed for another window does not apply to it.
			if live.ContextWindow > 0 && live.ContextWindow != catalog.ContextWindow {
				catalog.ContextWindow, catalog.MaxInputTokens = live.ContextWindow, live.MaxInputTokens
			}
			if strings.TrimSpace(catalog.Description) == "" && strings.TrimSpace(live.Description) != "" {
				catalog.Description = live.Description
			}
			if live.ToolCall {
				catalog.ToolCall = true
			}
			if len(live.ReasoningEfforts) > 0 {
				catalog.ReasoningEfforts = append([]string{}, live.ReasoningEfforts...)
			}
			if live.DefaultReasoningEffort != "" {
				catalog.DefaultReasoningEffort = live.DefaultReasoningEffort
			}
			if live.Reasoning || len(live.ReasoningEfforts) > 0 || live.DefaultReasoningEffort != "" {
				catalog.Reasoning = true
			}
			if len(live.ServiceTiers) > 0 {
				catalog.ServiceTiers = append([]string{}, live.ServiceTiers...)
			}
			if live.DefaultServiceTier != "" {
				catalog.DefaultServiceTier = live.DefaultServiceTier
			}
			if len(catalog.InputModalities) == 0 && len(live.InputModalities) > 0 {
				catalog.InputModalities = append([]string{}, live.InputModalities...)
			}
			if len(catalog.OutputModalities) == 0 && len(live.OutputModalities) > 0 {
				catalog.OutputModalities = append([]string{}, live.OutputModalities...)
			}
			catalog.Source = firstDiscoverySource(catalog.Source, "live")
			result = append(result, catalog)
			continue
		}
		if preferLive {
			if providermodelcatalog.IsKnownNonCodingModelID(live.ID) {
				continue
			}
			// OpenRouter keeps coding-capable live-only models (tools/reasoning
			// or coding-like ids). OpenGateway trusts the gateway list.
			if providercatalog.NormalizeID(provider.ID) == "openrouter" &&
				!providermodelcatalog.IsCodingModel(catalogModelFromDiscovery(live)) {
				continue
			}
		} else if !liveModelAllowedWithoutCatalog(provider, live.ID) {
			continue
		}
		live.Source = firstDiscoverySource(live.Source, "live")
		result = append(result, live)
	}
	return result
}

func discoveryContainsFold(values []string, want string) bool {
	for _, value := range values {
		if strings.EqualFold(strings.TrimSpace(value), want) {
			return true
		}
	}
	return false
}

func firstNonEmptyDiscovery(values ...string) string {
	for _, value := range values {
		if value = strings.TrimSpace(value); value != "" {
			return value
		}
	}
	return ""
}

func firstPositiveDiscovery(values ...int) int {
	for _, value := range values {
		if value > 0 {
			return value
		}
	}
	return 0
}

func liveModelAllowedWithoutCatalog(provider providercatalog.Descriptor, id string) bool {
	if !providermodelcatalog.ModelIDAllowedForProvider(provider.ID, id) {
		return false
	}
	if providermodelcatalog.IsKnownNonCodingModelID(id) {
		return false
	}
	if provider.Local || strings.HasPrefix(provider.ID, "custom-") {
		return true
	}
	return providermodelcatalog.LooksLikeCodingModelID(id)
}

func catalogModelFromDiscovery(model Model) providermodelcatalog.Model {
	return providermodelcatalog.Model{
		ID:                     model.ID,
		Description:            model.Description,
		ContextWindow:          model.ContextWindow,
		ToolCall:               model.ToolCall,
		Reasoning:              model.Reasoning,
		ReasoningEfforts:       append([]string{}, model.ReasoningEfforts...),
		DefaultReasoningEffort: model.DefaultReasoningEffort,
		ServiceTiers:           append([]string{}, model.ServiceTiers...),
		DefaultServiceTier:     model.DefaultServiceTier,
		InputModalities:        append([]string{}, model.InputModalities...),
		OutputModalities:       append([]string{}, model.OutputModalities...),
		InputCost:              model.InputCost,
		OutputCost:             model.OutputCost,
		Tags:                   append([]string{}, model.Tags...),
		Source:                 model.Source,
	}
}

func firstDiscoverySource(values ...string) string {
	for _, value := range values {
		if value = strings.TrimSpace(value); value != "" {
			return value
		}
	}
	return ""
}

func redactDiscoveryError(err error, profile config.ProviderProfile, secrets ...string) error {
	if err == nil {
		return nil
	}
	secrets = append(secrets, providerio.CredentialValues(profile.APIKey, profile.AuthHeaderValue, profile.CustomHeaders)...)
	return RedactError(err, secrets...)
}

func displayProviderName(profile config.ProviderProfile) string {
	for _, value := range []string{profile.Name, profile.CatalogID, string(profile.ProviderKind), profile.Provider} {
		if value = strings.TrimSpace(value); value != "" {
			return value
		}
	}
	return "provider"
}
