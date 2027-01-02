package config

import (
	"maps"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/Twigpine/zero/internal/providercatalog"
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

// The limit of a model that is gone counts for the one in its place.
func TestLimitsOfReplacedModels(t *testing.T) {
	t.Cleanup(func() { now = time.Now })
	now = func() time.Time { return time.Date(2026, 12, 31, 12, 0, 0, 0, time.UTC) }
	openAI := []ProviderProfile{{Name: "openai", ProviderKind: ProviderKindOpenAI, Model: "gpt-6.2-sol"}}
	azure := []ProviderProfile{{Name: "azure", ProviderKind: ProviderKindOpenAICompatible, Model: "gpt-5"}}
	for _, tc := range []struct {
		name     string
		profiles []ProviderProfile
		limits   map[string]int
		want     map[string]int // of the new models
	}{
		// No profile names gpt-5-mini: /model replaces it too, and saves the new name.
		{"one", openAI, map[string]int{"gpt-5-mini": 5}, map[string]int{"gpt-6.1-terra": 5}},
		{"the lowest of several", openAI, map[string]int{"gpt-5-mini": 30, "o4-mini": 5, "gpt-3.5-turbo": 9}, map[string]int{"gpt-6.1-terra": 5}},
		{"one of them is unlimited", openAI, map[string]int{"gpt-5-mini": 0, "o4-mini": 5}, map[string]int{"gpt-6.1-terra": 5}},
		{"the new one has a limit", openAI, map[string]int{"gpt-5-mini": 5, "gpt-6.1-terra": 50}, map[string]int{"gpt-6.1-terra": 50}},
		{"the new one is unlimited", openAI, map[string]int{"gpt-5-mini": 5, "gpt-6.1-terra": 0}, map[string]int{}},
		{"not gone yet", openAI, map[string]int{"gpt-4.1": 5}, map[string]int{}},
		{"another endpoint", azure, map[string]int{"gpt-5": 5}, map[string]int{}},
		{"none", openAI, nil, map[string]int{}},
	} {
		// The order of a map changes from run to run.
		for range 20 {
			before := maps.Clone(tc.limits)
			got := WithCurrentModels(ResolvedConfig{Providers: tc.profiles, ModelRPM: tc.limits}).ModelRPM
			for _, model := range []string{"gpt-6.2-sol", "gpt-6.1-terra", "gpt-6-luna"} {
				if got[model] != tc.want[model] {
					t.Fatalf("%s: %s has %d, want %d: %v", tc.name, model, got[model], tc.want[model], got)
				}
			}
			for model, limit := range before {
				if got[model] != limit || tc.limits[model] != limit {
					t.Fatalf("%s: the limit of %s changed from %d to %d", tc.name, model, limit, got[model])
				}
			}
			if len(tc.limits) != len(before) {
				t.Fatalf("%s: the settings that came in changed: %v", tc.name, tc.limits)
			}
		}
	}
	// A provider from the environment is not in the list.
	if got := WithCurrentModels(ResolvedConfig{Provider: openAI[0], ModelRPM: map[string]int{"gpt-5": 5}}).ModelRPM; got["gpt-6.2-sol"] != 5 {
		t.Errorf("without saved profiles: %v", got)
	}

	// The name in the profile can have another spelling than the one in the limits.
	resolved, err := Resolve(ResolveOptions{UserConfigPath: writeConfig(t, `{"activeProvider": "openai", "modelRPM": {"openai:gpt-4-turbo": 2},
		"providers": [{"name": "openai", "catalogID": "openai", "apiKey": "k", "model": "GPT-4-Turbo-2024-04-09"}]}`), Env: map[string]string{}})
	if err != nil {
		t.Fatal(err)
	}
	if resolved = WithCurrentModels(resolved); resolved.Provider.Model != "gpt-6.2-sol" || resolved.ModelRPM["gpt-6.2-sol"] != 2 {
		t.Errorf("model %s, limits %v", resolved.Provider.Model, resolved.ModelRPM)
	}
}

// A project can lower a limit of the user, also with an entry for the new model.
func TestProjectCannotLiftTheLimitOfAReplacedModel(t *testing.T) {
	t.Cleanup(func() { now = time.Now })
	now = func() time.Time { return time.Date(2026, 12, 31, 12, 0, 0, 0, time.UTC) }
	for _, tc := range []struct {
		user, project string
		want          int // of gpt-6.2-sol, which replaces gpt-5
	}{
		{`{"gpt-5": 5}`, `{"gpt-6.2-sol": 0}`, 5},
		{`{"gpt-5": 5}`, `{"gpt-6.2-sol": 50}`, 5},
		{`{"gpt-5": 5}`, `{"gpt-6.2-sol": 2}`, 2},
		{`{"gpt-5": 5}`, `{"gpt-5": 2}`, 2},
		{`{"gpt-5": 5}`, `{"gpt-5": 50}`, 5},
		{`{"gpt-5": 5, "gpt-6.2-sol": 30}`, `{"gpt-6.2-sol": 0}`, 30},
		{`{"gpt-5": 5, "gpt-6.2-sol": 0}`, `{}`, 0},
		{`{"gpt-5": 5, "gpt-6.2-sol": 0}`, `{"gpt-6.2-sol": 50}`, 50},
		{`{"gpt-6.2-sol": 30}`, `{"gpt-5": 5}`, 30},
		{`{"gpt-5": 15}`, `{"gpt-5": 5, "gpt-6.2-sol": 0}`, 15}, // the project takes back its own limit only
		{`{}`, `{"gpt-5": 5, "gpt-6.2-sol": 0}`, 0},
		{`{}`, `{"gpt-5": 5}`, 5},
	} {
		// An active provider that does not exist ends in an error with part of the settings.
		for _, active := range []string{"openai", "none"} {
			resolved, err := Resolve(ResolveOptions{
				UserConfigPath: writeConfig(t, `{"activeProvider": "`+active+`", "modelRPM": `+tc.user+`,
					"providers": [{"name": "openai", "catalogID": "openai", "apiKey": "k", "model": "gpt-5"}]}`),
				ProjectConfigPath: writeConfig(t, `{"modelRPM": `+tc.project+`}`), Env: map[string]string{}})
			if (err != nil) != (active == "none") {
				t.Fatalf("active %s: %v", active, err)
			}
			own := maps.Clone(resolved.userModelRPM)
			got := WithCurrentModels(WithCurrentModels(resolved)).ModelRPM
			if got["gpt-6.2-sol"] != tc.want || !maps.Equal(own, resolved.userModelRPM) {
				t.Errorf("user %s, project %s, active %s: limit %d, want %d", tc.user, tc.project, active, got["gpt-6.2-sol"], tc.want)
			}
		}
	}
}

// A session reads the settings once, and then another model ends or another profile is used.
func TestLimitsOfAnOpenSession(t *testing.T) {
	t.Cleanup(func() { now = time.Now })
	openAI := ProviderProfile{Name: "openai", ProviderKind: ProviderKindOpenAI, Model: "gpt-6.2-sol"}
	azure := ProviderProfile{Name: "azure", ProviderKind: ProviderKindOpenAICompatible, Model: "gpt-5"}
	for _, tc := range []struct {
		name          string
		start, use    ProviderProfile
		limits        map[string]int
		before, after int // of gpt-6.2-sol, around the end of gpt-4.1
	}{
		{"a lower limit comes later", openAI, openAI, map[string]int{"gpt-5": 7, "gpt-4.1": 3}, 7, 3},
		{"a higher one does too", openAI, openAI, map[string]int{"gpt-5": 7, "gpt-4.1": 30}, 7, 7},
		{"the new model has its own", openAI, openAI, map[string]int{"gpt-5": 7, "gpt-4.1": 3, "gpt-6.2-sol": 50}, 50, 50},
		{"OpenAI was added", azure, openAI, map[string]int{"gpt-5": 7, "gpt-4.1": 3}, 7, 3},
		{"another endpoint was added", azure, azure, map[string]int{"gpt-5": 7, "gpt-4.1": 3}, 0, 0},
		{"none", azure, openAI, nil, 0, 0},
	} {
		now = func() time.Time { return time.Date(2026, 12, 31, 12, 0, 0, 0, time.UTC) }
		session := WithCurrentModels(ResolvedConfig{Provider: tc.start, Providers: []ProviderProfile{tc.start}, ModelRPM: tc.limits})
		for index, want := range []int{tc.before, tc.after} {
			now = func() time.Time { return time.Date(2027, 1, 13+index, 12, 0, 0, 0, time.UTC) }
			if got := session.CurrentModelRPM(tc.use)["gpt-6.2-sol"]; got != want {
				t.Errorf("%s: limit %d on the %dth, want %d", tc.name, got, 13+index, want)
			}
		}
		if len(session.Providers) != 1 {
			t.Errorf("%s: %d profiles", tc.name, len(session.Providers))
		}
	}
}

// The day changes while the settings are read.
func TestAllProfilesGetTheModelsOfOneDay(t *testing.T) {
	t.Cleanup(func() { now = time.Now })
	for first := range 2 {
		reads := first
		now = func() time.Time {
			reads++
			return time.Date(2026, 12, 9+min(reads, 2), 23, 59, 59, 0, time.UTC)
		}
		profile := ProviderProfile{Name: "openai", ProviderKind: ProviderKindOpenAI, Model: "gpt-5"}
		t.Setenv(CompactionModelEnv, "gpt-5-nano")
		resolved := WithCurrentModels(ResolvedConfig{Provider: profile, Providers: []ProviderProfile{profile, profile}, ModelRPM: map[string]int{"gpt-5": 7}})
		want := []string{"gpt-5", "gpt-6.2-sol"}[first]
		changed := first == 1
		if resolved.Provider.Model != want || resolved.Providers[0].Model != want || resolved.Providers[1].Model != want ||
			(resolved.ModelRPM["gpt-6.2-sol"] == 7) != changed || (resolved.ModelNotice != "") != changed || (resolved.CompactionNotice != "") != changed {
			t.Errorf("starting on the %dth: %+v", 10+first, resolved)
		}
	}
}

// Another profile becomes the active one when the settings name none that exists.
func TestNoticesOfAnotherProfile(t *testing.T) {
	t.Cleanup(func() { now = time.Now })
	now = func() time.Time { return time.Date(2026, 12, 31, 12, 0, 0, 0, time.UTC) }
	t.Setenv(CompactionModelEnv, "")
	resolved := WithCurrentModels(ResolvedConfig{
		ActiveProvider: "gone",
		Providers: []ProviderProfile{
			{Name: "old", ProviderKind: ProviderKindOpenAI, Model: "gpt-5"},
			{Name: "new", ProviderKind: ProviderKindOpenAI, Model: "gpt-6.2-sol"},
			{Name: "azure", ProviderKind: ProviderKindOpenAICompatible, Model: "gpt-5"},
		},
		Preferences: PreferencesConfig{CompactionModel: "gpt-4.1-nano"},
	})
	if resolved.ModelNotice != "" || resolved.CompactionNotice != "" {
		t.Errorf("without an active one: %q, %q", resolved.ModelNotice, resolved.CompactionNotice)
	}
	const model = "OpenAI shut down gpt-5 on 2026-12-11, so Zero uses gpt-6.2-sol instead."
	const compaction = "OpenAI shut down gpt-4.1-nano on 2026-10-23, so Zero uses gpt-6-luna for compaction. You can choose another one with preferences.compactionModel or ZERO_COMPACTION_MODEL."
	// One after the other, so that nothing of the one before stays.
	for index, want := range []struct{ model, compaction string }{{model, compaction}, {"", compaction}, {"", ""}} {
		resolved = resolved.WithProvider(resolved.Providers[index])
		if resolved.Provider.Name != resolved.ActiveProvider || resolved.Provider.Name != resolved.Providers[index].Name {
			t.Errorf("active %s, profile %s", resolved.ActiveProvider, resolved.Provider.Name)
		}
		if !strings.HasPrefix(resolved.ModelNotice, want.model) || (want.model == "") != (resolved.ModelNotice == "") || resolved.CompactionNotice != want.compaction {
			t.Errorf("%s: %q, %q", resolved.ActiveProvider, resolved.ModelNotice, resolved.CompactionNotice)
		}
	}
	// The environment wins over the settings, here with a model that is still there.
	t.Setenv(CompactionModelEnv, "gpt-6-luna")
	if resolved = resolved.WithProvider(resolved.Providers[1]); resolved.CompactionNotice != "" {
		t.Errorf("with a current one in the environment: %q", resolved.CompactionNotice)
	}
}

func TestCurrentModelOfAnAnthropicProfile(t *testing.T) {
	now = func() time.Time { return time.Date(2026, 11, 30, 12, 0, 0, 0, time.UTC) }
	t.Cleanup(func() { now = time.Now })
	project := writeConfig(t, `{"modelRPM": {"claude-sonnet-5-6": 0}}`) // which cannot lift the limit of the user
	resolved, err := Resolve(ResolveOptions{Env: map[string]string{}, ProjectConfigPath: project, UserConfigPath: writeConfig(t, `{
		"activeProvider": "own",
		"modelRPM": {"claude-sonnet-4.5": 15, "gpt-5": 3},
		"providers": [
			{"name": "own", "catalogID": "anthropic", "apiKey": "k", "model": "claude-sonnet-4.5"},
			{"name": "gateway", "catalogID": "custom-anthropic-compatible", "baseURL": "https://proxy.example", "apiKey": "k", "model": "claude-sonnet-4.5"}
		]
	}`)})
	if err != nil {
		t.Fatal(err)
	}
	resolved = WithCurrentModels(resolved)
	if own, gateway := resolved.Provider.Model, resolved.Providers[1].Model; own != "claude-sonnet-5-6" || gateway != "claude-sonnet-4.5" {
		t.Errorf("own endpoint %s, gateway %s", own, gateway)
	}
	if limits := resolved.ModelRPM; limits["claude-sonnet-5-6"] != 15 || limits["gpt-6.2-sol"] != 0 {
		t.Errorf("limits %v", limits)
	}
	if want := "Anthropic shut down claude-sonnet-4.5 on 2026-11-30, so Zero uses claude-sonnet-5-6 instead."; !strings.HasPrefix(resolved.ModelNotice, want) {
		t.Errorf("notice %q, want %q", resolved.ModelNotice, want)
	}
}

// Google answers for these with the replacement. The profile has to name that one too, or
// Zero asks for the thinking in a way that the replacement does not take.
func TestCurrentModelOfAGoogleProfile(t *testing.T) {
	now = func() time.Time { return time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC) }
	t.Cleanup(func() { now = time.Now })
	resolved, err := Resolve(ResolveOptions{Env: map[string]string{}, UserConfigPath: writeConfig(t, `{
		"activeProvider": "own",
		"modelRPM": {"gemini-2.5-pro": 15, "gpt-5": 3},
		"providers": [
			{"name": "own", "catalogID": "google", "apiKey": "k", "model": "gemini-2.5-pro"},
			{"name": "gateway", "provider_kind": "openai-compatible", "baseURL": "https://proxy.example/v1", "apiKey": "k", "model": "gemini-2.5-pro"}
		]
	}`)})
	if err != nil {
		t.Fatal(err)
	}
	resolved = WithCurrentModels(resolved)
	if own, gateway := resolved.Provider.Model, resolved.Providers[1].Model; own != "gemini-3.8-flash" || gateway != "gemini-2.5-pro" {
		t.Errorf("own endpoint %s, gateway %s", own, gateway)
	}
	if limits := resolved.ModelRPM; limits["gemini-3.8-flash"] != 15 || limits["gpt-6.2-sol"] != 0 {
		t.Errorf("limits %v", limits)
	}
	if want := "Google shut down gemini-2.5-pro on 2026-12-01, so Zero uses gemini-3.8-flash instead."; !strings.HasPrefix(resolved.ModelNotice, want) {
		t.Errorf("notice %q, want %q", resolved.ModelNotice, want)
	}
}

// New users start with these models.
func TestDefaultModelsAreStillServed(t *testing.T) {
	now = func() time.Time { return time.Date(2100, 1, 1, 0, 0, 0, 0, time.UTC) }
	t.Cleanup(func() { now = time.Now })
	for id, kind := range map[string]ProviderKind{"openai": ProviderKindOpenAI, "anthropic": ProviderKindAnthropic, "google": ProviderKindGoogle} {
		descriptor, err := providercatalog.Require(id)
		if err != nil {
			t.Fatal(err)
		}
		if _, notice := WithCurrentModel(ProviderProfile{ProviderKind: kind, Model: descriptor.DefaultModel}); notice != "" {
			t.Errorf("%s starts with %s: %s", id, descriptor.DefaultModel, notice)
		}
	}
}
