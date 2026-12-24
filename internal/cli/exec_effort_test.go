package cli

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/Twigpine/zero/internal/config"
	"github.com/Twigpine/zero/internal/modelregistry"
	"github.com/Twigpine/zero/internal/specialist"
	"github.com/Twigpine/zero/internal/testutil"
	"github.com/Twigpine/zero/internal/tools"
	"github.com/Twigpine/zero/internal/zeroruntime"
)

func TestExecEffortFlagsTakeEveryLevelInEveryForm(t *testing.T) {
	forms := []func(level string) []string{
		func(level string) []string { return []string{"-r", level} },
		func(level string) []string { return []string{"--reasoning-effort", level} },
		func(level string) []string { return []string{"--reasoning-effort=" + level} },
		func(level string) []string { return []string{"--use-spec", "--spec-reasoning-effort", level} },
		func(level string) []string { return []string{"--use-spec", "--spec-reasoning-effort=" + level} },
	}
	for _, form := range forms {
		for _, level := range []string{"none", "minimal", "low", "medium", "high", "xhigh", "max", "ultra", "XHigh"} {
			args := form(level)
			options, _, err := parseExecArgs(append(args, "go"))
			if err != nil || options.reasoningEffort+options.specReasoningEffort != level {
				t.Errorf("%q: got %q%q, %v", args, options.reasoningEffort, options.specReasoningEffort, err)
			}
		}
		args := form("hihg")
		_, _, err := parseExecArgs(append(args, "go"))
		var usage execUsageError
		if !errors.As(err, &usage) || !strings.Contains(usage.message, `"hihg". Expected none, minimal, low, medium, high, xhigh, max, or ultra.`) {
			t.Errorf("%q: got %v, want a usage error with the levels", args, err)
		}
	}
	// Scripts pass an empty variable this way.
	if options, _, err := parseExecArgs([]string{"--reasoning-effort=", "go"}); err != nil || options.reasoningEffort != "" {
		t.Errorf("empty value: got %q, %v", options.reasoningEffort, err)
	}
}

// A child gets the level of the run that starts it.
func TestSpecialistChildTakesTheEffortOfItsParent(t *testing.T) {
	setTrustConfigRoot(t)
	workspace, dir := t.TempDir(), t.TempDir()
	t.Setenv(recordChildArgsEnv, dir)
	registry := tools.NewRegistry()
	runtime, err := registerSpecialistTools(registry, workspace, workspace, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer closeSpecialistRuntime(io.Discard, runtime)
	result := registry.RunWithOptions(context.Background(), specialist.TaskToolName, map[string]any{"name": "explorer", "prompt": "look"},
		tools.RunOptions{PermissionGranted: true, PermissionMode: "auto", Cwd: workspace, Model: "openai/gpt-5.5", ReasoningEffort: "xhigh"})

	args := waitForChildArgs(t, dir, result)
	options, _, err := parseExecArgs(args[1:])
	if err != nil {
		t.Fatalf("child would reject its arguments: %v", err)
	}
	if options.reasoningEffort != "xhigh" {
		t.Fatalf("child effort = %q, want xhigh", options.reasoningEffort)
	}
}

type effortProvider struct{ sent []string }

func (provider *effortProvider) StreamCompletion(_ context.Context, request zeroruntime.CompletionRequest) (<-chan zeroruntime.StreamEvent, error) {
	provider.sent = append(provider.sent, request.ReasoningEffort)
	stream := make(chan zeroruntime.StreamEvent, 2)
	stream <- zeroruntime.StreamEvent{Type: zeroruntime.StreamEventText, Content: "done"}
	stream <- zeroruntime.StreamEvent{Type: zeroruntime.StreamEventDone}
	close(stream)
	return stream, nil
}

// The level is checked against the list on disk when the registry does not have
// the model. A level that the model lacks is replaced, and the run says so.
func TestExecSendsAnEffortThatTheModelHas(t *testing.T) {
	if !testutil.RunWithModelList(t, `{"openrouter":{"models":{
		"openai/gpt-5.5":{"reasoning":true,"reasoning_options":[{"type":"effort","values":["none","low","medium","high","xhigh"]}]},
		"moonshotai/kimi-k3":{"reasoning":true,"reasoning_options":[{"type":"effort","values":["low","high","max"]}]},
		"z-ai/glm-4.6":{"reasoning":true,"reasoning_options":[{"type":"toggle"}]},
		"openai/gpt-4o":{"reasoning":false}}}}`) {
		return
	}
	modelregistry.EnableModelsDevOverlay()
	for _, tc := range []struct {
		model  string
		args   []string
		want   string
		notice string
	}{
		{"openai/gpt-5.5", []string{"-r", "xhigh"}, "xhigh", ""},
		{"openai/gpt-5.5", []string{"-r", "max"}, "xhigh", `reasoning effort "max" is not supported by openai/gpt-5.5; using xhigh instead`},
		{"openai/gpt-5.5", []string{"--reasoning-effort=minimal"}, "low", `reasoning effort "minimal" is not supported by openai/gpt-5.5; using low instead`},
		{"openai/gpt-5.5", []string{"-r", "none"}, "", `reasoning effort "none" sends no level, so openai/gpt-5.5 uses its own default`},
		{"openai/gpt-5.5", nil, "", ""},
		{"moonshotai/kimi-k3", []string{"-r", "MEDIUM"}, "low", `reasoning effort "medium" is not supported by moonshotai/kimi-k3; using low instead`},
		{"moonshotai/kimi-k3", []string{"--exec-profile", "thorough"}, "high", ""},
		{"openai/gpt-4o", []string{"-r", "high"}, "", "openai/gpt-4o does not support reasoning effort; ignoring --reasoning-effort high"},
		{"z-ai/glm-4.6", []string{"-r", "xhigh"}, "xhigh", ""},
		{"acme/new", []string{"-r", "max"}, "max", ""},
		{"gpt-4.1", []string{"-r", "high"}, "", "gpt-4.1 does not support reasoning effort; ignoring --reasoning-effort high"},
	} {
		// A run asks the provider for the context window of the model. Without an
		// answer it would go on to the public list on the internet.
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			fmt.Fprintf(w, `{"data":[{"id":%q,"context_length":200000}]}`, tc.model)
		}))
		t.Cleanup(server.Close)
		cwd := t.TempDir()
		provider := &effortProvider{}
		var stdout, stderr bytes.Buffer
		code := runWithDeps(append(append([]string{"exec"}, tc.args...), "go"), &stdout, &stderr, appDeps{
			stdin: strings.NewReader(""),
			getwd: func() (string, error) { return cwd, nil },
			resolveConfig: func(string, config.Overrides) (config.ResolvedConfig, error) {
				resolved := execResolvedConfig()
				resolved.Provider.CatalogID = "openrouter"
				resolved.Provider.BaseURL = server.URL
				resolved.Provider.Model = tc.model
				return resolved, nil
			},
			newProvider: func(config.ProviderProfile) (zeroruntime.Provider, error) { return provider, nil },
		})
		if code != exitSuccess || len(provider.sent) == 0 || provider.sent[0] != tc.want {
			t.Errorf("%s %q: exit code %d, sent %q, want %q\n%s", tc.model, tc.args, code, provider.sent, tc.want, stderr.String())
		}
		if got := stderr.String(); !strings.Contains(got, tc.notice) || (tc.notice == "" && strings.Contains(got, "effort")) {
			t.Errorf("%s %q: stderr is %q, want the notice %q", tc.model, tc.args, got, tc.notice)
		}
	}
}
