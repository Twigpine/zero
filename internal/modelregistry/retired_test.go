package modelregistry

import (
	"maps"
	"testing"
	"time"
)

func TestCurrentOpenAIModel(t *testing.T) {
	before := time.Date(2027, 1, 13, 23, 59, 59, 0, time.UTC)
	after := time.Date(2027, 1, 14, 0, 0, 0, 0, time.UTC)
	for _, tc := range []struct {
		model string
		now   time.Time
		want  string
		ended string
	}{
		{"gpt-4.1-mini", before, "", ""},
		{"gpt-4.1-mini", after, "gpt-6-luna", "2027-01-14"},
		// Still the 13th in UTC, although the clock on the wall says the 14th.
		{"gpt-4.1-mini", time.Date(2027, 1, 14, 5, 0, 0, 0, time.FixedZone("IST", 5*3600+1800)), "", ""},
		{" OpenAI:GPT-4.1-Mini ", after, "gpt-6-luna", "2027-01-14"},
		{"gpt-4o-mini-2024-07-18", after, "gpt-6-luna", "2027-01-14"},
		{"o4-mini-2025-04-16", before, "gpt-6.1-terra", "2026-10-23"},
		{"gpt-5", before, "gpt-6.2-sol", "2026-12-11"},
		{"gpt-4.1", before, "", ""},
		{"gpt-4.1", after, "gpt-6.2-sol", "2027-01-14"},
		{"gpt-4o-2024-08-06", before, "", ""},
		{"gpt-4o-2024-08-06", after, "gpt-6.2-sol", "2027-01-14"},
		// This snapshot ended before its model.
		{"gpt-4o-2024-05-13", before, "gpt-6.2-sol", "2026-10-23"},
		{"gpt-4o-2024-05-13", after, "gpt-6.2-sol", "2026-10-23"},
		{"gpt-4o-2024-05-13", time.Date(2026, 10, 22, 23, 59, 59, 0, time.UTC), "", ""},
		{"gpt-3.5-turbo-0125", before, "gpt-6.1-terra", "2026-10-23"},
		{"gpt-3.5-turbo-1106", before, "gpt-6.1-terra", "2026-09-28"},
		{"gpt-4-0613", before, "gpt-6.2-sol", "2026-10-23"},
		{"gpt-4-0314", before, "gpt-6.2-sol", "2026-03-26"},
		{"gpt-4-1106-preview", before, "gpt-6.2-sol", "2026-10-23"},
		{"gpt-4-0125-preview", before, "gpt-6.2-sol", "2026-03-26"},
		{"openai:gpt-4-turbo-preview", before, "gpt-6.2-sol", "2026-03-26"},
		{"o1-mini-2024-09-12", before, "gpt-6.1-terra", "2025-10-27"},
		{"o3-deep-research", before, "gpt-6.2-sol", "2026-07-23"},
		{"o4-mini-deep-research-2025-06-26", before, "gpt-6.2-sol", "2026-07-23"},
		{"gpt-4-9999", after, "", ""},
		{"gpt-5.1", after, "", ""},
		{"gpt-4o-2024-08-06-mini", after, "", ""},
		{"gpt-5.6-sol", after, "", ""},
		{"gpt-6.2-sol", after, "", ""},
		{"openai/gpt-4.1-mini", after, "", ""},
		{"ft:gpt-4.1-mini-2025-04-14:acme::abc", after, "", ""},
		{"", after, "", ""},
	} {
		current, ended, ok := CurrentOpenAIModel(tc.model, tc.now)
		if current != tc.want || ended != tc.ended || ok != (tc.want != "") {
			t.Errorf("%q at %s = %q, %q, %t, want %q, %q", tc.model, tc.now, current, ended, ok, tc.want, tc.ended)
		}
	}
}

func TestCurrentAnthropicModel(t *testing.T) {
	now := time.Date(2026, 11, 30, 0, 0, 0, 0, time.UTC)
	for model, want := range map[string]string{
		"claude-sonnet-4.5":             "claude-sonnet-5-6 2026-11-30",
		"claude-sonnet-4-5":             "claude-sonnet-5-6 2026-11-30",
		"claude-sonnet-4-5-20250929":    "claude-sonnet-5-6 2026-11-30",
		" Anthropic:Claude-Sonnet-4.5 ": "claude-sonnet-5-6 2026-11-30",
		"sonnet-4.5":                    "claude-sonnet-5-6 2026-11-30",
		"claude-sonnet-4-20250514":      "claude-sonnet-5-6 2026-06-15",
		"claude-opus-4.1":               "claude-opus-5-5 2026-08-05",
		"claude-3-7-sonnet-latest":      "claude-sonnet-5-6 2026-02-19",
		"claude-3-5-haiku-20241022":     "claude-haiku-5-5 2026-02-19",
		"claude-haiku-3.5":              "claude-haiku-5-5 2026-02-19",
		"claude-opus-4-5-20251101":      " ", // until 2027-01-22
		"claude-haiku-4.5":              " ",
		"claude-sonnet-4-6":             " ",
		"claude-sonnet-5-6":             " ",
		"anthropic/claude-sonnet-4.5":   " ",
		"claude-sonnet-4-5-v1:0":        " ",
		"":                              " ",
	} {
		current, ended, ok := CurrentAnthropicModel(model, now)
		if got := current + " " + ended; got != want || ok != (want != " ") {
			t.Errorf("%q = %q, %t, want %q", model, got, ok, want)
		}
	}
	if current, ended, _ := CurrentAnthropicModel("claude-opus-4-5-20251101", time.Date(2027, 1, 22, 0, 0, 0, 0, time.UTC)); current != "claude-opus-5-5" || ended != "2027-01-22" {
		t.Errorf("claude-opus-4-5 on its last day: %q, %q", current, ended)
	}
	if current, _, ok := CurrentAnthropicModel("claude-sonnet-4.5", now.Add(-time.Second)); ok {
		t.Errorf("replaced by %s on the day before", current)
	}
}

func TestCurrentGoogleModel(t *testing.T) {
	now := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	for model, want := range map[string]string{
		"gemini-2.5-pro":                  "gemini-3.8-flash 2026-12-01",
		" Google:Gemini-2.5-Pro ":         "gemini-3.8-flash 2026-12-01",
		"models/gemini-2.5-pro":           "gemini-3.8-flash 2026-12-01",
		"gemini-pro":                      "gemini-3.8-flash 2026-12-01",
		"gemini-2.5-flash":                "gemini-3.5-flash-lite 2026-12-01",
		"gemini-flash":                    "gemini-3.5-flash-lite 2026-12-01",
		"gemini-2.5-pro-preview-05-06":    "gemini-3.8-flash 2025-12-02",
		"gemini-2.0-flash-001":            "gemini-3.5-flash-lite 2026-06-01",
		"gemini-2.0-flash-lite":           "gemini-3.5-flash-lite 2026-06-01",
		"gemini-4-argon":                  " ", // until 2026-12-15
		"gemini-3.1-flash-lite":           " ", // until 2027-05-07
		"gemini-2.5-flash-lite":           " ", // still served to those who use it
		"gemini-3.1-pro-preview":          " ",
		"gemini-3.5-flash":                " ",
		"gemini-3.8-flash":                " ",
		"google/gemini-2.5-pro":           " ",
		"gemini-2.5-flash-native-audio-1": " ",
		"":                                " ",
	} {
		current, ended, ok := CurrentGoogleModel(model, now)
		if got := current + " " + ended; got != want || ok != (want != " ") {
			t.Errorf("%q = %q, %t, want %q", model, got, ok, want)
		}
	}
	if current, _, ok := CurrentGoogleModel("gemini-2.5-pro", now.Add(-time.Second)); ok {
		t.Errorf("replaced by %s on the day before", current)
	}
	if current, _, _ := CurrentGoogleModel("gemini-4-argon", now.AddDate(0, 0, 14)); current != "gemini-4-carbon" {
		t.Errorf("gemini-4-argon becomes %q", current)
	}
}

// What replaces a model must be one that Zero offers, and what is replaced must not be.
func TestRetiredModelsAndTheRegistry(t *testing.T) {
	registry, err := DefaultRegistry()
	if err != nil {
		t.Fatal(err)
	}
	table := maps.Clone(retiredOpenAIModels)
	maps.Copy(table, retiredAnthropicModels)
	maps.Copy(table, retiredGoogleModels)
	for id, retired := range table {
		if _, err := time.Parse(time.DateOnly, retired.day); err != nil {
			t.Errorf("%s: %v", id, err)
		}
		if current, err := registry.Require(retired.current); err != nil || current.Status != ModelStatusActive {
			t.Errorf("%s becomes %s: status %q, %v", id, retired.current, current.Status, err)
		}
		if entry, ok := registry.Get(id); ok && entry.Status != ModelStatusDeprecated {
			t.Errorf("%s is still offered, its status is %q", id, entry.Status)
		}
	}
	later := time.Date(2100, 1, 1, 0, 0, 0, 0, time.UTC)
	for _, entry := range registry.List(ListOptions{}) {
		_, _, openAI := CurrentOpenAIModel(entry.ID, later)
		_, _, anthropic := CurrentAnthropicModel(entry.ID, later)
		_, _, google := CurrentGoogleModel(entry.ID, later)
		if openAI || anthropic || google {
			t.Errorf("%s is offered and in the table", entry.ID)
		}
	}
	for _, mode := range Modes() {
		if entry, err := registry.Require(mode.Model); err != nil || entry.Status != ModelStatusActive {
			t.Errorf("mode %s uses %s: status %q, %v", mode.Name, mode.Model, entry.Status, err)
		}
	}
}
