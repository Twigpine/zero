package anthropic

import (
	"bytes"
	"io"
	"net/http"
	"regexp"
	"strconv"
	"strings"
)

// versionPattern finds the version in ids such as claude-opus-4-5-20251101,
// claude-4.5-sonnet and us.anthropic.claude-sonnet-4-5-20250929-v1:0. A date is
// not a minor version.
var versionPattern = regexp.MustCompile(`claude-(?:[a-z]+-?)?(\d+)(?:[.-](\d{1,2}))?(?:\D|$)`)

// modelVersion returns the version in the id of a model the Messages API was
// made for, or 0 when the id has none (claude-opus-latest). native is false for
// the models of other vendors.
func modelVersion(model string) (major, minor int, native bool) {
	model = strings.ToLower(model)
	if match := versionPattern.FindStringSubmatch(model); match != nil {
		major, _ = strconv.Atoi(match[1])
		minor, _ = strconv.Atoi(match[2])
	}
	return major, minor, strings.Contains(model, "claude")
}

// expectsAdaptiveThinking reports how a model wants to be asked to think. Up to
// version 4.5 it takes a token budget (type "enabled"). From 4.7 on it refuses
// that and takes type "adaptive" with an effort. 4.6 takes both. The list of old
// versions is closed, so an id without a known version counts as a new model.
// Other vendors copied the budget, so their models get that one.
func expectsAdaptiveThinking(baseURL, model string) bool {
	major, minor, native := modelVersion(model)
	if !native {
		return baseURL == defaultBaseURL
	}
	return major == 0 || major > 4 || (major == 4 && minor >= 6)
}

// adaptiveEffort returns the nearest effort the API has. Version 4.6 and Mythos
// Preview have max but not xhigh.
func adaptiveEffort(model, effort string) string {
	switch effort {
	case "minimal":
		return "low"
	case "ultra":
		return "max"
	case "xhigh":
		major, minor, _ := modelVersion(model)
		if major == 4 && minor == 6 || strings.Contains(strings.ToLower(model), "claude-mythos-preview") {
			return "high"
		}
	}
	return effort
}

// setThinking asks for thinking at the given effort, or for none when there is no
// effort. Both kinds of request count the thinking tokens against max_tokens, so
// both get the same room for them.
func (provider *Provider) setThinking(request *messagesRequest, effort string, adaptive bool) {
	request.MaxTokens = provider.maxTokens
	request.Thinking, request.OutputConfig = nil, nil
	request.effort, request.thinkingRoom = "", 0

	effort = strings.ToLower(strings.TrimSpace(effort))
	roomFor := effort
	switch effort {
	case "xhigh", "max", "ultra":
		// There is no larger budget than the one for high. For other vendors'
		// models these levels are left out, as before. The official endpoint has
		// none of those, only aliases.
		if _, _, native := modelVersion(provider.model); native || adaptive || provider.baseURL == defaultBaseURL {
			roomFor = "high"
		}
	}
	budget, effectiveMax, enabled := resolveThinking(roomFor, provider.maxTokens)
	if !enabled {
		return
	}
	request.MaxTokens = effectiveMax
	request.effort, request.thinkingRoom = effort, budget
	if adaptive {
		request.Thinking = &thinkingConfig{Type: "adaptive"}
		request.OutputConfig = &outputConfig{Effort: adaptiveEffort(provider.model, effort)}
		return
	}
	request.Thinking = &thinkingConfig{Type: "enabled", BudgetTokens: budget}
}

// refusesThinkingType reports whether the server refused the request because of
// the thinking type or because it has no effort at all, for example:
//
//	"thinking.type.enabled" is not supported for this model.
//	adaptive thinking is not supported on this model
//	This model does not support the effort parameter.
//	output_config.effort: Extra inputs are not permitted
//
// Only the adaptive type is sent with an effort, so the last two ask for the
// budget. Errors about other parts of the thinking, such as a changed signature,
// or about the level stay errors. The body can still be read afterwards.
func refusesThinkingType(response *http.Response) bool {
	if response.StatusCode != http.StatusBadRequest {
		return false
	}
	body, _ := io.ReadAll(io.LimitReader(response.Body, maxErrorBody))
	_ = response.Body.Close()
	response.Body = io.NopCloser(bytes.NewReader(body))
	message := strings.ToLower(string(body))
	return strings.Contains(message, "thinking.type") ||
		(strings.Contains(message, "adaptive") && strings.Contains(message, "thinking")) ||
		strings.Contains(message, "not support the effort parameter") ||
		(strings.Contains(message, "output_config") && strings.Contains(message, "extra inputs"))
}
