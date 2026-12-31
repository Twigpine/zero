package config

import (
	"os"
	"strings"
	"testing"
	"time"
)

func TestResolvedProfilesGetACurrentModel(t *testing.T) {
	const saved = `{
		"activeProvider": "openai",
		"modelRPM": {"gpt-5": 7, "gpt-5-mini": 5, "gpt-6.1-terra": 3},
		"providers": [
			{"name": "openai", "catalogID": "openai", "apiKey": "k", "model": "gpt-5"},
			{"name": "cheap", "provider": "openai", "apiKey": "k", "model": "gpt-5-mini"},
			{"name": "azure", "provider": "openai-compatible", "baseURL": "https://team.openai.azure.com/openai/v1", "apiKey": "k", "model": "gpt-5"},
			{"name": "login", "catalogID": "chatgpt", "model": "gpt-5"}
		]
	}`
	path := writeConfig(t, saved)
	at := func(day int) ResolvedConfig {
		t.Helper()
		now = func() time.Time { return time.Date(2026, 12, day, 12, 0, 0, 0, time.UTC) }
		t.Cleanup(func() { now = time.Now })
		resolved, err := Resolve(ResolveOptions{UserConfigPath: path, Env: map[string]string{}})
		if err != nil {
			t.Fatal(err)
		}
		return WithCurrentModels(resolved)
	}
	models := func(resolved ResolvedConfig) string {
		var names []string
		for _, profile := range resolved.Providers {
			names = append(names, profile.Name+"="+profile.Model)
		}
		return strings.Join(names, " ")
	}

	resolved := at(10)
	if got := models(resolved); got != "openai=gpt-5 cheap=gpt-5-mini azure=gpt-5 login=gpt-5" || resolved.Provider.Model != "gpt-5" || resolved.ModelNotice != "" {
		t.Errorf("on the day before: %s, active %s, notice %q", got, resolved.Provider.Model, resolved.ModelNotice)
	}
	if _, ok := resolved.ModelRPM["gpt-6.2-sol"]; ok {
		t.Errorf("on the day before: limits %v", resolved.ModelRPM)
	}

	resolved = at(11)
	if got := models(resolved); got != "openai=gpt-6.2-sol cheap=gpt-6.1-terra azure=gpt-5 login=gpt-5" || resolved.Provider.Model != "gpt-6.2-sol" {
		t.Errorf("on the day itself: %s, active %s", got, resolved.Provider.Model)
	}
	if want := "OpenAI shut down gpt-5 on 2026-12-11, so Zero uses gpt-6.2-sol instead. You can choose another one with /model, with --model or in your editor."; resolved.ModelNotice != want {
		t.Errorf("notice %q, want %q", resolved.ModelNotice, want)
	}
	// The limit goes along, but not over the one that the new model has.
	if limits := resolved.ModelRPM; limits["gpt-6.2-sol"] != 7 || limits["gpt-6.1-terra"] != 3 || limits["gpt-5"] != 7 {
		t.Errorf("limits %v", limits)
	}
	if data, err := os.ReadFile(path); err != nil || string(data) != saved {
		t.Errorf("the saved settings changed: %s, %v", data, err)
	}
}
