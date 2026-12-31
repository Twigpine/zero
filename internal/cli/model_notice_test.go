package cli

import (
	"bytes"
	"context"
	"path/filepath"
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
}
