package providermodelcatalog

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"math"
	"net/http"
	"net/url"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/Twigpine/zero/internal/modelregistry"
	"github.com/Twigpine/zero/internal/providercatalog"
)

const (
	defaultOpenGatewayURL = "https://api.twigpine.com/v1/models"
	defaultOpenRouterURL  = "https://openrouter.ai/api/v1/models"
	ModelsDevSource       = "models.dev"
	openGatewaySource     = "opengateway"
	openRouterSource      = "openrouter"
	// ListSizeLimit is the most that Zero reads of a provider's own model list.
	// OpenRouter's is about 1 MB today. A list of some hundred models needs a
	// multiple of that when each one has a long description.
	ListSizeLimit = 16 << 20
)

// ListReadLimit returns how many bytes to read of the answer to a request for a
// model list. One more than ListSizeLimit shows that a list is too long. The text
// of a failed request goes into an error message, so that is kept shorter.
func ListReadLimit(statusCode int) int64 {
	if statusCode < 200 || statusCode >= 300 {
		return 4 << 20
	}
	return ListSizeLimit + 1
}

type FetchOptions struct {
	HTTPClient     *http.Client
	ModelsDevURL   string // empty for the list that modelregistry keeps on disk
	OpenGatewayURL string
	OpenRouterURL  string
}

func FetchRemote(ctx context.Context, provider providercatalog.Descriptor, options FetchOptions) ([]Model, error) {
	switch providercatalog.NormalizeID(provider.ID) {
	case "gitlawb-opengateway":
		return FetchOpenGateway(ctx, defaultedOpenGatewayURL(provider, options.OpenGatewayURL), options)
	case "openrouter":
		return FetchOpenRouter(ctx, defaultedOpenRouterURL(provider, options.OpenRouterURL), options)
	}

	providerID := ModelsDevProviderID(provider)
	if providerID == "" {
		return nil, fmt.Errorf("provider %s does not have a models.dev catalog mapping", provider.ID)
	}
	return FetchModelsDev(ctx, providerID, options)
}

func FetchModelsDev(ctx context.Context, providerID string, options FetchOptions) ([]Model, error) {
	var body []byte
	var err error
	if endpoint := strings.TrimSpace(options.ModelsDevURL); endpoint != "" {
		body, err = fetchJSON(ctx, endpoint, options.HTTPClient)
	} else {
		body, err = modelregistry.ModelsDevList(ctx)
	}
	if err != nil {
		return nil, err
	}
	return ParseModelsDevProvider(body, providerID)
}

func FetchOpenGateway(ctx context.Context, endpoint string, options FetchOptions) ([]Model, error) {
	body, err := fetchJSON(ctx, endpoint, options.HTTPClient)
	if err != nil {
		return nil, err
	}
	return ParseOpenGatewayCatalog(body)
}

// FetchOpenRouter loads OpenRouter's public live model list (GET /api/v1/models).
// Auth is optional for listing; callers may still attach a key for account-scoped
// probes via the live discovery path. When the live host is unreachable or
// returns an unparseable body, fall back to models.dev so the picker still
// degrades instead of failing entirely (both catalog and live probe hit
// openrouter.ai otherwise).
func FetchOpenRouter(ctx context.Context, endpoint string, options FetchOptions) ([]Model, error) {
	body, err := fetchJSON(ctx, endpoint, options.HTTPClient)
	if err == nil {
		models, parseErr := ParseOpenRouterCatalog(body)
		if parseErr == nil {
			return models, nil
		}
		err = parseErr
	}
	fallback, fallbackErr := FetchModelsDev(ctx, "openrouter", options)
	if fallbackErr == nil {
		return fallback, nil
	}
	return nil, fmt.Errorf("%w (models.dev fallback: %v)", err, fallbackErr)
}

func ParseModelsDevProvider(body []byte, providerID string) ([]Model, error) {
	// The list has more than 300 providers. Only the wanted one is decoded in
	// full, which saves time and keeps an odd entry elsewhere from failing it.
	var payload map[string]json.RawMessage
	if err := json.Unmarshal(body, &payload); err != nil {
		return nil, fmt.Errorf("decode models.dev catalog: %w", err)
	}
	providerID = strings.TrimSpace(providerID)
	entry, ok := payload[providerID]
	if !ok {
		return nil, fmt.Errorf("models.dev provider %q not found", providerID)
	}
	var provider struct {
		Models map[string]remoteModel `json:"models"`
	}
	if err := modelregistry.DecodeModelList(entry, &provider); err != nil {
		return nil, fmt.Errorf("decode models.dev provider %q: %w", providerID, err)
	}
	models := make([]Model, 0, len(provider.Models))
	for key, item := range provider.Models {
		model := item.toModel(key, ModelsDevSource)
		if model.ID == "" || !IsCodingModel(model) {
			continue
		}
		models = append(models, model)
	}
	sortModels(models)
	if len(models) == 0 {
		return nil, fmt.Errorf("models.dev provider %q returned no models", providerID)
	}
	return models, nil
}

// ParseOpenGatewayCatalog parses OpenGateway's live GET /v1/models payload (or the
// older {models:[...]} shape). The gateway already curates what it exposes, so
// every non-empty id is accepted rather than applying the coding-model heuristic.
// Retired entries (status "retired", listed by ?status=all) are skipped so a
// picker never offers a model the gateway no longer serves.
func ParseOpenGatewayCatalog(body []byte) ([]Model, error) {
	items, err := parseOpenAIStyleModelList(body)
	if err != nil {
		return nil, fmt.Errorf("decode OpenGateway catalog: %w", err)
	}
	models := make([]Model, 0, len(items))
	for _, item := range items {
		if item.retired() {
			continue
		}
		model := item.toModel("", openGatewaySource)
		if model.ID == "" {
			continue
		}
		// Drop only clearly non-coding ids if a gateway ever lists them.
		if IsKnownNonCodingModelID(model.ID) {
			continue
		}
		model = annotateFreeModel(model, item)
		models = append(models, model)
	}
	sortModels(models)
	if len(models) == 0 {
		return nil, fmt.Errorf("OpenGateway catalog returned no models")
	}
	return models, nil
}

// ParseOpenRouterCatalog parses OpenRouter's public GET /api/v1/models list and
// keeps coding-capable entries (tools, reasoning, or coding-like ids).
func ParseOpenRouterCatalog(body []byte) ([]Model, error) {
	items, err := parseOpenAIStyleModelList(body)
	if err != nil {
		return nil, fmt.Errorf("decode OpenRouter catalog: %w", err)
	}
	models := make([]Model, 0, len(items))
	for _, item := range items {
		model := item.toModel("", openRouterSource)
		if model.ID == "" || !IsCodingModel(model) {
			continue
		}
		model = annotateFreeModel(model, item)
		models = append(models, model)
	}
	sortModels(models)
	if len(models) == 0 {
		return nil, fmt.Errorf("OpenRouter catalog returned no models")
	}
	return models, nil
}

func parseOpenAIStyleModelList(body []byte) ([]remoteModel, error) {
	var payload struct {
		Models []remoteModel `json:"models"`
		Data   []remoteModel `json:"data"`
	}
	if err := modelregistry.DecodeModelList(body, &payload); err != nil {
		return nil, err
	}
	if len(payload.Models) > 0 {
		return payload.Models, nil
	}
	return payload.Data, nil
}

func ModelsDevProviderID(provider providercatalog.Descriptor) string {
	switch strings.TrimSpace(provider.ID) {
	case "chatgpt":
		// ChatGPT authenticates against the Codex backend, while its public
		// model metadata is published under the OpenAI provider on models.dev.
		return "openai"
	case "dashscope":
		return "alibaba"
	case "github":
		return "github-models"
	case "moonshot":
		return "moonshotai"
	case "nvidia-nim":
		return "nvidia"
	case "xiaomi-mimo":
		return "xiaomi"
	case "zai-cn":
		return "zai"
	case "minimaxi-cn":
		return "minimax"
	case "fireworks":
		return "fireworks-ai"
	case "kilocode":
		return "kilo"
	default:
		return strings.TrimSpace(provider.ID)
	}
}

// PublicLiveCatalog reports whether the provider publishes a public live model
// list that Zero should prefer over third-party catalogs (models.dev) and that
// can be fetched without credentials.
func PublicLiveCatalog(providerID string) bool {
	switch providercatalog.NormalizeID(providerID) {
	case "openrouter", "gitlawb-opengateway":
		return true
	default:
		return false
	}
}

type remoteModel struct {
	ID                 string `json:"id"`
	Name               string `json:"name"`
	Status             string `json:"status"` // OpenGateway: "active" | "retired"; absent means active
	Description        string `json:"description"`
	ContextWindow      int    `json:"context_window"`
	ContextWindowCamel int    `json:"contextWindow"`
	ContextLength      int    `json:"context_length"`
	MaxContextLength   int    `json:"max_context_length"`
	ToolCall           bool   `json:"tool_call"`
	ToolCallCamel      bool   `json:"toolCall"`
	Tools              bool   `json:"tools"`
	// ReasoningRaw accepts both a boolean (models.dev) and OpenRouter's object form.
	ReasoningRaw        json.RawMessage    `json:"reasoning"`
	ReasoningEfforts    []string           `json:"reasoning_efforts"`
	DefaultReasoning    string             `json:"default_reasoning_effort"`
	ServiceTiers        []string           `json:"service_tiers"`
	AdditionalSpeed     []string           `json:"additional_speed_tiers"`
	DefaultServiceTier  string             `json:"default_service_tier"`
	Free                bool               `json:"free"`
	IsFree              bool               `json:"is_free"`
	InputCost           float64            `json:"input_cost"`
	OutputCost          float64            `json:"output_cost"`
	Tags                []string           `json:"tags"`
	SupportedParameters []string           `json:"supported_parameters"`
	Limit               remoteLimit        `json:"limit"`
	Cost                remoteCost         `json:"cost"`
	Pricing             remotePricing      `json:"pricing"`
	Modalities          remoteModalities   `json:"modalities"`
	Architecture        remoteArchitecture `json:"architecture"`
}

type remotePricing struct {
	Prompt     string `json:"prompt"`
	Completion string `json:"completion"`
}

type remoteLimit struct {
	Context int `json:"context"`
	Input   int `json:"input"`
	Output  int `json:"output"`
}

type remoteCost struct {
	Input      float64 `json:"input"`
	Output     float64 `json:"output"`
	CacheRead  float64 `json:"cache_read"`
	CacheWrite float64 `json:"cache_write"`
}

type remoteModalities struct {
	Input  []string `json:"input"`
	Output []string `json:"output"`
}

// OpenRouter nests modalities under architecture; OpenGateway uses flat fields.
type remoteArchitecture struct {
	InputModalities  []string `json:"input_modalities"`
	OutputModalities []string `json:"output_modalities"`
}

type remoteReasoningInfo struct {
	Mandatory      bool     `json:"mandatory"`
	DefaultEnabled bool     `json:"default_enabled"`
	Supported      []string `json:"supported_efforts"`
}

func (model remoteModel) toModel(key string, source string) Model {
	id := firstNonEmpty(model.ID, key)
	contextWindow := firstPositive(
		model.ContextWindow,
		model.ContextWindowCamel,
		model.ContextLength,
		model.MaxContextLength,
		model.Limit.Context,
	)
	inputCost := firstPositiveFloat(
		model.InputCost,
		parsePricingString(model.Pricing.Prompt),
		model.Cost.Input,
	)
	outputCost := firstPositiveFloat(
		model.OutputCost,
		parsePricingString(model.Pricing.Completion),
		model.Cost.Output,
	)
	inputModalities := CleanModalities(model.Modalities.Input)
	if len(inputModalities) == 0 {
		inputModalities = CleanModalities(model.Architecture.InputModalities)
	}
	outputModalities := CleanModalities(model.Modalities.Output)
	if len(outputModalities) == 0 {
		outputModalities = CleanModalities(model.Architecture.OutputModalities)
	}
	toolCall := model.ToolCall || model.ToolCallCamel || model.Tools || containsFold(model.SupportedParameters, "tools")
	reasoning, listedEfforts := ParseReasoning(model.ReasoningRaw)
	reasoning = reasoning ||
		containsFold(model.SupportedParameters, "reasoning") ||
		containsFold(model.SupportedParameters, "reasoning_effort") ||
		containsFold(model.SupportedParameters, "include_reasoning")
	reasoningEfforts := cleanStrings(append(append([]string{}, model.ReasoningEfforts...), listedEfforts...))
	serviceTiers := normalizedServiceTiers(model.ServiceTiers, model.AdditionalSpeed)

	// Prefer the short display name for aggregator catalogs (OpenRouter's
	// description field is multi-sentence marketing copy). models.dev and
	// OpenGateway still prefer an explicit description when present.
	description := firstNonEmpty(model.Description, model.Name)
	if source == openRouterSource {
		description = firstNonEmpty(model.Name, model.Description)
	}

	return Model{
		ID:                     strings.TrimSpace(id),
		Description:            description,
		ContextWindow:          contextWindow,
		MaxInputTokens:         model.Limit.Input,
		ToolCall:               toolCall,
		Reasoning:              reasoning,
		ReasoningEfforts:       reasoningEfforts,
		DefaultReasoningEffort: strings.TrimSpace(model.DefaultReasoning),
		ServiceTiers:           serviceTiers,
		DefaultServiceTier:     normalizeServiceTier(model.DefaultServiceTier),
		InputModalities:        inputModalities,
		OutputModalities:       outputModalities,
		InputCost:              inputCost,
		OutputCost:             outputCost,
		Tags:                   cleanStrings(model.Tags),
		Source:                 source,
	}
}

// retired reports whether the catalog marks this entry as retired.
func (model remoteModel) retired() bool {
	return strings.EqualFold(strings.TrimSpace(model.Status), "retired")
}

func normalizedServiceTiers(tiers []string, legacy []string) []string {
	values := append(append([]string{}, tiers...), legacy...)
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

// ParseReasoning reads the "reasoning" field of a listed model. That is either a
// boolean or an object that can name the levels the model has. An odd value in the
// object does not cost the others.
func ParseReasoning(raw json.RawMessage) (supported bool, efforts []string) {
	raw = bytes.TrimSpace(raw)
	if len(raw) == 0 || string(raw) == "null" {
		return false, nil
	}
	if err := json.Unmarshal(raw, &supported); err == nil {
		return supported, nil
	}
	var info remoteReasoningInfo
	if err := modelregistry.DecodeModelList(raw, &info); err != nil {
		return false, nil
	}
	efforts = cleanStrings(info.Supported)
	return info.Mandatory || info.DefaultEnabled || len(efforts) > 0, efforts
}

func annotateFreeModel(model Model, raw remoteModel) Model {
	if !raw.Free && !raw.IsFree && !strings.HasSuffix(strings.ToLower(model.ID), ":free") {
		return model
	}
	if !containsFold(model.Tags, "free") {
		model.Tags = append(append([]string{}, model.Tags...), "free")
	}
	if model.Description != "" && !strings.Contains(strings.ToLower(model.Description), "free") {
		model.Description = model.Description + " (free)"
	}
	return model
}

func fetchJSON(ctx context.Context, endpoint string, client *http.Client) ([]byte, error) {
	endpoint = strings.TrimSpace(endpoint)
	if endpoint == "" {
		return nil, fmt.Errorf("model catalog URL is required")
	}
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
	if err != nil {
		return nil, err
	}
	request.Header.Set("Accept", "application/json")
	request.Header.Set("User-Agent", "zero-cli")
	if client == nil {
		client = &http.Client{Timeout: 10 * time.Second}
	}
	response, err := client.Do(request)
	if err != nil {
		return nil, err
	}
	defer response.Body.Close()
	body, err := io.ReadAll(io.LimitReader(response.Body, ListReadLimit(response.StatusCode)))
	if err != nil {
		return nil, err
	}
	if response.StatusCode < 200 || response.StatusCode >= 300 {
		return nil, fmt.Errorf("model catalog returned %s: %s", response.Status, strings.TrimSpace(string(body)))
	}
	if len(body) > ListSizeLimit {
		return nil, fmt.Errorf("model catalog is larger than the limit of %d MiB", ListSizeLimit>>20)
	}
	return body, nil
}

func defaultedOpenGatewayURL(provider providercatalog.Descriptor, override string) string {
	if override = strings.TrimSpace(override); override != "" {
		return override
	}
	return defaultedOpenAIModelsURL(provider.DefaultBaseURL, defaultOpenGatewayURL)
}

func defaultedOpenRouterURL(provider providercatalog.Descriptor, override string) string {
	if override = strings.TrimSpace(override); override != "" {
		return override
	}
	return defaultedOpenAIModelsURL(provider.DefaultBaseURL, defaultOpenRouterURL)
}

// defaultedOpenAIModelsURL appends /models to an OpenAI-compatible base URL
// (e.g. https://host/v1 → https://host/v1/models).
func defaultedOpenAIModelsURL(baseURL string, fallback string) string {
	parsed, err := url.Parse(strings.TrimSpace(baseURL))
	if err != nil || parsed.Scheme == "" || parsed.Host == "" {
		return fallback
	}
	parsed.Path = strings.TrimRight(parsed.Path, "/") + "/models"
	parsed.RawQuery = ""
	parsed.Fragment = ""
	return parsed.String()
}

func sortModels(models []Model) {
	sort.SliceStable(models, func(i, j int) bool {
		left := modelSortLabel(models[i])
		right := modelSortLabel(models[j])
		if left == right {
			return models[i].ID < models[j].ID
		}
		return left < right
	})
}

func modelSortLabel(model Model) string {
	if label := strings.ToLower(strings.TrimSpace(model.Description)); label != "" {
		return label
	}
	return strings.ToLower(strings.TrimSpace(model.ID))
}

func firstNonEmpty(values ...string) string {
	for _, value := range values {
		if value = strings.TrimSpace(value); value != "" {
			return value
		}
	}
	return ""
}

func firstPositive(values ...int) int {
	for _, value := range values {
		if value > 0 {
			return value
		}
	}
	return 0
}

func firstPositiveFloat(values ...float64) float64 {
	for _, value := range values {
		if value > 0 {
			return value
		}
	}
	return 0
}

// parsePricingString converts OpenRouter/OpenGateway pricing.prompt and
// pricing.completion values (USD per token) into the Model.InputCost/OutputCost
// unit used everywhere else (USD per million tokens, matching models.dev
// cost.input / cost.output). Values <= 0, including OpenRouter's "-1"
// variable/BYOK marker, and non-finite values (NaN/Inf), map to 0 so the
// picker shows no price rather than a bogus number.
func parsePricingString(s string) float64 {
	val, err := strconv.ParseFloat(strings.TrimSpace(s), 64)
	if err != nil || val <= 0 || math.IsNaN(val) || math.IsInf(val, 0) {
		return 0
	}
	return val * 1e6
}

// CleanModalities returns the kinds of input or output that a list names for a
// model. Some lists name them as media types, "image/png" or "image/*". All that
// Zero asks is whether a model takes images at all, so those become "image".
func CleanModalities(values []string) []string {
	kinds := make([]string, 0, len(values))
	for _, value := range values {
		kind, _, _ := strings.Cut(strings.ToLower(strings.TrimSpace(value)), "/")
		switch kind {
		case "text", "image", "audio", "video":
			value = kind
		}
		kinds = append(kinds, value)
	}
	return cleanStrings(kinds)
}

func cleanStrings(values []string) []string {
	result := make([]string, 0, len(values))
	seen := map[string]bool{}
	for _, value := range values {
		value = strings.TrimSpace(value)
		if value == "" || seen[value] {
			continue
		}
		seen[value] = true
		result = append(result, value)
	}
	return result
}
