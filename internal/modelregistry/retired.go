package modelregistry

import (
	"regexp"
	"strings"
	"time"
)

// retiredModel is a model that OpenAI's API stops serving.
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

var snapshotDate = regexp.MustCompile(`-20\d\d-\d\d-\d\d$`)

// CurrentOpenAIModel returns the model to use in place of one that OpenAI's own API no
// longer serves at the given time, and the day it ended. ok is false for all others. It
// says nothing about other endpoints, Azure and proxies have days of their own.
func CurrentOpenAIModel(model string, now time.Time) (current, ended string, ok bool) {
	name := strings.TrimPrefix(strings.ToLower(strings.TrimSpace(model)), "openai:")
	retired, found := retiredOpenAIModels[name]
	if !found {
		retired, found = retiredOpenAIModels[snapshotDate.ReplaceAllString(name, "")]
	}
	if !found || now.UTC().Format(time.DateOnly) < retired.day {
		return "", "", false
	}
	return retired.current, retired.day, true
}
