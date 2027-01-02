package cli

import (
	"bytes"
	"context"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/Twigpine/zero/internal/config"
	"github.com/Twigpine/zero/internal/tui"
	"github.com/Twigpine/zero/internal/zerogit"
	"github.com/Twigpine/zero/internal/zeroruntime"
)

// A saved profile can name a model that OpenAI has shut down since. Everything that
// asks a model takes the current one then, and all that shows the model says so.
func TestSavedModelThatOpenAIShutDown(t *testing.T) {
	isolateCLIUserState(t)
	root := setTrustConfigRoot(t)
	clearProviderEnv(t)
	for _, key := range []string{"ANTHROPIC_API_KEY", "GEMINI_API_KEY", "GOOGLE_API_KEY"} {
		t.Setenv(key, "")
	}
	const saved = `{"activeProvider":"openai","providers":[{"name":"openai","catalogID":"openai","apiKey":"k","model":"gpt-5"}]}`
	writeMCPCommandRawConfig(t, filepath.Join(root, "zero", "config.json"), saved)
	project := t.TempDir()
	var asked []string
	var launched tui.Options
	deps := depsWithSandbox(t, "")
	deps.getwd = func() (string, error) { return project, nil }
	deps.resolveConfig = defaultAppDeps().resolveConfig
	deps.newProvider = func(profile config.ProviderProfile) (zeroruntime.Provider, error) {
		asked = append(asked, profile.Model)
		return echoExecProvider{}, nil
	}
	deps.runTUI = func(_ context.Context, options tui.Options) int {
		launched = options
		asked = append(asked, options.ModelName)
		return 0
	}
	deps.inspectChanges = func(context.Context, zerogit.InspectOptions) (zerogit.ChangeSummary, error) {
		return zerogit.ChangeSummary{Root: project, Files: []zerogit.FileChange{{Path: "a.md", Status: "modified"}}, Diff: "d"}, nil
	}
	deps.commitChanges = func(context.Context, zerogit.CommitOptions) (zerogit.CommitResult, error) {
		return zerogit.CommitResult{}, nil
	}
	for _, args := range [][]string{{"config"}, {"providers", "list"}, {"context"}, {"doctor"}} {
		var stdout, stderr bytes.Buffer
		runWithDeps(args, &stdout, &stderr, deps)
		if !strings.Contains(stdout.String(), "gpt-6.2-sol") || strings.Count(stderr.String(), "OpenAI shut down gpt-5 ") != 1 {
			t.Errorf("%s: %s\n%s", args, stdout.String(), stderr.String())
		}
	}
	for _, tc := range []struct {
		name  string
		args  []string
		model string
		gone  string
	}{
		{"a run", []string{"exec", "hi"}, "gpt-6.2-sol", "gpt-5 "},
		{"a run with a spec", []string{"exec", "--use-spec", "hi"}, "gpt-6.2-sol", "gpt-5 "},
		{"a run with --model", []string{"exec", "--model", "gpt-4-turbo", "hi"}, "gpt-6.2-sol", "gpt-4-turbo "},
		{"a run with a current --model", []string{"exec", "--model", "gpt-6.1-terra", "hi"}, "gpt-6.1-terra", ""},
		{"a commit message", []string{"changes", "commit", "--auto"}, "gpt-6.2-sol", "gpt-5 "},
		{"a session", nil, "gpt-6.2-sol", "gpt-5 "},
	} {
		asked, launched = nil, tui.Options{}
		var stdout, stderr bytes.Buffer
		runWithDeps(tc.args, &stdout, &stderr, deps)
		told := stderr.String() + strings.Join(launched.StartupNotices, "\n")
		if len(asked) == 0 || strings.Trim(strings.Join(asked, " "), " ") != strings.TrimSpace(strings.Repeat(tc.model+" ", len(asked))) {
			t.Errorf("%s asked %q, want %s: %s", tc.name, asked, tc.model, stderr.String())
		}
		want := 0
		if tc.gone != "" {
			want = 1
		}
		if got := strings.Count(told, "OpenAI shut down "+tc.gone); got != want {
			t.Errorf("%s said it %d times, want %d: %q", tc.name, got, want, told)
		}
	}

	// The name of a new branch comes from a model too. --json keeps its output as it is.
	branch := deps
	branch.inspectChanges = featureBranchInspect([]zerogit.FileChange{{Path: "a.md", Status: "modified"}}, "d")
	branch.isDefaultBranch = func(context.Context, zerogit.DefaultBranchOptions) (bool, string, string, error) {
		return true, "main", "origin", nil
	}
	branch.commitsAhead = func(context.Context, string, string, string) (int, error) { return 1, nil }
	branch.refreshTrackingRef = func(context.Context, string, string, string) error { return nil }
	branch.resolveRemoteBranchTip, branch.resetBranchRef, branch.deleteBranch = nil, nil, nil // no real git
	branch.currentGitUser = func(context.Context, string) string { return "someone" }
	branch.createBranch = func(_ context.Context, options zerogit.BranchOptions) (zerogit.BranchResult, error) {
		return zerogit.BranchResult{Branch: options.Name}, nil
	}
	branch.pushChanges = func(_ context.Context, options zerogit.PushOptions) (zerogit.PushResult, error) {
		return zerogit.PushResult{Remote: "origin", Branch: options.Branch}, nil
	}
	branch.createPR = func(context.Context, zerogit.PROptions) (zerogit.PRResult, error) { return zerogit.PRResult{}, nil }
	for _, args := range [][]string{{"changes", "push", "--auto"}, {"changes", "push", "--auto", "--json"}, {"changes", "pr", "--fill", "--auto"}} {
		asked = nil
		var stdout, stderr bytes.Buffer
		if code := runWithDeps(args, &stdout, &stderr, branch); code != exitSuccess || !slices.Equal(asked, []string{"gpt-6.2-sol"}) {
			t.Errorf("%s: exit code %d, asked %q: %s", args, code, asked, stderr.String())
		}
		if strings.Count(stderr.String(), "OpenAI shut down gpt-5 ") != 1 || strings.Contains(stdout.String(), "shut down") {
			t.Errorf("%s: %q, %q", args, stdout.String(), stderr.String())
		}
	}

	// The model for compaction has a notice of its own, and a session says both. It takes
	// the saved profile when the settings name one that does not exist, or one without a key.
	t.Setenv(config.CompactionModelEnv, "gpt-4.1-nano")
	for name, start := range map[string]string{
		"active":              `{"activeProvider":"openai",`,
		"unknown active one":  `{"activeProvider":"gone",`,
		"active one, no key":  `{"activeProvider":"keyless",`,
		"active one, limited": `{"activeProvider":"openai","modelRPM":{"gpt-4-turbo":1},`,
	} {
		t.Run(name, func(t *testing.T) {
			launched = tui.Options{}
			config.SetActiveProviderEnv("") // the runs above set it
			writeMCPCommandRawConfig(t, filepath.Join(root, "zero", "config.json"), start+`"providers":[{"name":"openai","catalogID":"openai","apiKey":"k","model":"gpt-5"},{"name":"keyless","catalogID":"anthropic","model":"claude-haiku-4.5"}]}`)
			var stdout, stderr bytes.Buffer
			runWithDeps(nil, &stdout, &stderr, deps)
			told := strings.Join(launched.StartupNotices, "\n")
			if launched.ModelName != "gpt-6.2-sol" || strings.Count(told, "OpenAI shut down gpt-5 ") != 1 || strings.Count(told, "OpenAI shut down gpt-4.1-nano ") != 1 {
				t.Errorf("model %q, notices %q: %s", launched.ModelName, told, stderr.String())
			}
			// No profile names gpt-4-turbo. It is what /model replaces that counts here.
			unlimited := struct {
				zeroruntime.TurnSessionProvider
			}{}
			if limited := launched.ModelRPM(launched.ProviderProfile).Wrap("gpt-6.2-sol", unlimited) != unlimited; limited != strings.Contains(start, "modelRPM") {
				t.Errorf("limited: %t", limited)
			}
		})
	}
	var stdout, stderr bytes.Buffer
	runWithDeps([]string{"exec", "hi"}, &stdout, &stderr, deps)
	if strings.Count(stderr.String(), "OpenAI shut down gpt-5 ") != 1 || strings.Count(stderr.String(), "OpenAI shut down gpt-4.1-nano ") != 1 {
		t.Errorf("a run: %s", stderr.String())
	}
}
