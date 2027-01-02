package modelregistry

import (
	"regexp"
	"strings"
	"time"
)

// retiredModel is a model that the API of its vendor stops serving.
type retiredModel struct {
	day     string // the first day without it, in UTC
	current string // what Zero uses from that day on
}

// retiredOpenAIModels follows https://developers.openai.com/api/docs/deprecations as of
// 2027-01-02. Models that ended before July 2025 are left out. The dated snapshots of a
// model end with it, those with another day or a short date have a row. The page names
// models of the GPT-5.6 generation and older ones in places, here it is the current one
// of the same size. That is also why gpt-4.1 and gpt-4o do not become gpt-6-luna, as the
// page says: it is a much smaller model, gpt-6.2-sol costs about what they did.
var retiredOpenAIModels = map[string]retiredModel{
	"gpt-4.5-preview":       {"2025-07-14", "gpt-6.2-sol"},
	"o1-preview":            {"2025-07-28", "gpt-6.2-sol"},
	"o1-mini":               {"2025-10-27", "gpt-6.1-terra"},
	"codex-mini-latest":     {"2026-02-12", "gpt-6.1-terra"},
	"chatgpt-4o-latest":     {"2026-02-17", "gpt-6.2-sol"},
	"gpt-4-0125-preview":    {"2026-03-26", "gpt-6.2-sol"},
	"gpt-4-0314":            {"2026-03-26", "gpt-6.2-sol"},
	"gpt-4-turbo-preview":   {"2026-03-26", "gpt-6.2-sol"},
	"gpt-5-chat-latest":     {"2026-07-23", "gpt-6.2-sol"},
	"gpt-5-codex":           {"2026-07-23", "gpt-6.2-sol"},
	"gpt-5.1-chat-latest":   {"2026-07-23", "gpt-6.2-sol"},
	"gpt-5.1-codex":         {"2026-07-23", "gpt-6.2-sol"},
	"gpt-5.1-codex-max":     {"2026-07-23", "gpt-6.2-sol"},
	"gpt-5.1-codex-mini":    {"2026-07-23", "gpt-6.1-terra"},
	"gpt-5.2-codex":         {"2026-07-23", "gpt-6.2-sol"},
	"o3-deep-research":      {"2026-07-23", "gpt-6.2-sol"},
	"o4-mini-deep-research": {"2026-07-23", "gpt-6.2-sol"},
	"gpt-5.2-chat-latest":   {"2026-08-10", "gpt-6.2-sol"},
	"gpt-5.3-chat-latest":   {"2026-08-10", "gpt-6.2-sol"},
	"gpt-3.5-turbo-1106":    {"2026-09-28", "gpt-6.1-terra"},
	"gpt-3.5-turbo":         {"2026-10-23", "gpt-6.1-terra"},
	"gpt-3.5-turbo-0125":    {"2026-10-23", "gpt-6.1-terra"},
	"gpt-4":                 {"2026-10-23", "gpt-6.2-sol"},
	"gpt-4-0613":            {"2026-10-23", "gpt-6.2-sol"},
	"gpt-4-1106-preview":    {"2026-10-23", "gpt-6.2-sol"},
	"gpt-4-turbo":           {"2026-10-23", "gpt-6.2-sol"},
	"gpt-4.1-nano":          {"2026-10-23", "gpt-6-luna"},
	"gpt-4o-2024-05-13":     {"2026-10-23", "gpt-6.2-sol"},
	"o1":                    {"2026-10-23", "gpt-6.2-sol"},
	"o1-pro":                {"2026-10-23", "gpt-6.2-sol"},
	"o3-mini":               {"2026-10-23", "gpt-6.2-sol"},
	"o4-mini":               {"2026-10-23", "gpt-6.1-terra"},
	"gpt-5":                 {"2026-12-11", "gpt-6.2-sol"},
	"gpt-5-mini":            {"2026-12-11", "gpt-6.1-terra"},
	"gpt-5-nano":            {"2026-12-11", "gpt-6-luna"},
	"gpt-5-pro":             {"2026-12-11", "gpt-6.2-sol"},
	"o3":                    {"2026-12-11", "gpt-6.2-sol"},
	"o3-pro":                {"2026-12-11", "gpt-6.2-sol"},
	"gpt-4.1":               {"2027-01-14", "gpt-6.2-sol"},
	"gpt-4.1-mini":          {"2027-01-14", "gpt-6-luna"},
	"gpt-4o":                {"2027-01-14", "gpt-6.2-sol"},
	"gpt-4o-mini":           {"2027-01-14", "gpt-6-luna"},
}

// retiredAnthropicModels follows the table of retired models in the vendor's public
// documentation as of 2026-12-31. Opus 5.6 costs the same as 5.5, but it refuses
// organizations with zero data retention, so it does not stand in for another one.
var retiredAnthropicModels = map[string]retiredModel{
	"claude-3-sonnet":   {"2025-07-21", "claude-sonnet-5-6"},
	"claude-3-5-sonnet": {"2025-10-28", "claude-sonnet-5-6"},
	"claude-3-opus":     {"2026-01-05", "claude-opus-5-5"},
	"claude-3-7-sonnet": {"2026-02-19", "claude-sonnet-5-6"},
	"claude-3-5-haiku":  {"2026-02-19", "claude-haiku-5-5"},
	"claude-haiku-3-5":  {"2026-02-19", "claude-haiku-5-5"}, // how Zero names it
	"claude-3-haiku":    {"2026-04-20", "claude-haiku-5-5"},
	"claude-sonnet-4":   {"2026-06-15", "claude-sonnet-5-6"},
	"claude-sonnet-4-0": {"2026-06-15", "claude-sonnet-5-6"},
	"claude-opus-4":     {"2026-06-15", "claude-opus-5-5"},
	"claude-opus-4-0":   {"2026-06-15", "claude-opus-5-5"},
	"claude-opus-4-1":   {"2026-08-05", "claude-opus-5-5"},
	"claude-sonnet-4-5": {"2026-11-30", "claude-sonnet-5-6"},
	"claude-opus-4-5":   {"2027-01-22", "claude-opus-5-5"},
}

// retiredGoogleModels follows https://ai.google.dev/gemini-api/docs/deprecations as of
// 2027-01-02, with the current model of the same size where the page names an older one.
// Google answers for some of them with the replacement. They are here too, because limits,
// prices and the way to ask for thinking are those of the replacement then.
var retiredGoogleModels = map[string]retiredModel{
	"gemini-2.5-flash-preview-05-20":        {"2025-11-18", "gemini-3.5-flash-lite"},
	"gemini-2.5-pro-preview-03-25":          {"2025-12-02", "gemini-3.8-flash"},
	"gemini-2.5-pro-preview-05-06":          {"2025-12-02", "gemini-3.8-flash"},
	"gemini-2.5-pro-preview-06-05":          {"2025-12-02", "gemini-3.8-flash"},
	"gemini-2.5-flash-preview-09-2025":      {"2026-02-17", "gemini-3.5-flash-lite"},
	"gemini-3-pro-preview":                  {"2026-03-09", "gemini-3.8-flash"},
	"gemini-2.5-flash-lite-preview-09-2025": {"2026-03-31", "gemini-3.5-flash-lite"},
	"gemini-3.1-flash-lite-preview":         {"2026-05-25", "gemini-3.5-flash-lite"},
	"gemini-2.0-flash":                      {"2026-06-01", "gemini-3.5-flash-lite"},
	"gemini-2.0-flash-lite":                 {"2026-06-01", "gemini-3.5-flash-lite"},
	"gemini-2.5-pro":                        {"2026-12-01", "gemini-3.8-flash"},
	"gemini-pro":                            {"2026-12-01", "gemini-3.8-flash"}, // how Zero also names it
	"gemini-2.5-flash":                      {"2026-12-01", "gemini-3.5-flash-lite"},
	"gemini-flash":                          {"2026-12-01", "gemini-3.5-flash-lite"}, // the same
	"gemini-4-argon":                        {"2026-12-15", "gemini-4-carbon"},
	"gemini-3.1-flash-lite":                 {"2027-05-07", "gemini-3.5-flash-lite"},
}

var (
	openAISnapshot    = regexp.MustCompile(`-20\d\d-\d\d-\d\d$`)
	anthropicSnapshot = regexp.MustCompile(`-(?:20\d{6}|latest)$`)
	googleSnapshot    = regexp.MustCompile(`-00\d$`)
)

// CurrentOpenAIModel returns the model to use in place of one that OpenAI's own API no
// longer serves at the given time, and the day it ended. ok is false for all others. It
// says nothing about other endpoints, Azure and proxies have days of their own.
func CurrentOpenAIModel(model string, now time.Time) (current, ended string, ok bool) {
	name := strings.TrimPrefix(strings.ToLower(strings.TrimSpace(model)), "openai:")
	return currentModel(retiredOpenAIModels, name, openAISnapshot, now)
}

// CurrentAnthropicModel does the same for Anthropic's own API. The version may have a dot,
// and the first word may be missing.
func CurrentAnthropicModel(model string, now time.Time) (current, ended string, ok bool) {
	name := strings.TrimPrefix(strings.ToLower(strings.TrimSpace(model)), "anthropic:")
	name = "claude-" + strings.TrimPrefix(strings.ReplaceAll(name, ".", "-"), "claude-")
	return currentModel(retiredAnthropicModels, name, anthropicSnapshot, now)
}

// CurrentGoogleModel does the same for the Gemini API.
func CurrentGoogleModel(model string, now time.Time) (current, ended string, ok bool) {
	name := strings.TrimPrefix(strings.ToLower(strings.TrimSpace(model)), "google:")
	return currentModel(retiredGoogleModels, strings.TrimPrefix(name, "models/"), googleSnapshot, now)
}

func currentModel(table map[string]retiredModel, name string, snapshot *regexp.Regexp, now time.Time) (current, ended string, ok bool) {
	retired, found := table[name]
	if !found {
		retired, found = table[snapshot.ReplaceAllString(name, "")]
	}
	if !found || now.UTC().Format(time.DateOnly) < retired.day {
		return "", "", false
	}
	return retired.current, retired.day, true
}
