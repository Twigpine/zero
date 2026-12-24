package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Twigpine/zero/internal/agent"
	"github.com/Twigpine/zero/internal/config"
	"github.com/Twigpine/zero/internal/modelregistry"
	"github.com/Twigpine/zero/internal/zeroruntime"
)

// longSessionProvider answers every step with 4,000 tokens of text and one more
// tool call. Like the real models it stands for, it refuses a request whose
// messages and tool definitions are longer than its input limit.
type longSessionProvider struct {
	inputLimit, steps          int
	step, refused, compactions int
	longestPrompt              int
}

func (provider *longSessionProvider) StreamCompletion(_ context.Context, request zeroruntime.CompletionRequest) (<-chan zeroruntime.StreamEvent, error) {
	events := []zeroruntime.StreamEvent{}
	toolDefinitions, err := json.Marshal(request.Tools)
	if err != nil {
		return nil, err
	}
	tokens := agent.ApproxTextTokens(string(toolDefinitions))
	for _, message := range request.Messages {
		tokens += agent.ApproxTextTokens(message.Content)
	}
	provider.longestPrompt = max(provider.longestPrompt, tokens)
	switch {
	case request.Messages[0].Content == agent.CompactionSummaryInstructions:
		provider.compactions++
		events = append(events, zeroruntime.StreamEvent{Type: zeroruntime.StreamEventText, Content: "The earlier steps are done."})
	case tokens > provider.inputLimit:
		provider.refused++
		events = append(events, zeroruntime.StreamEvent{Type: zeroruntime.StreamEventError, Error: "provider request error: Your input exceeds the context window of this model."})
	case provider.step == provider.steps:
		events = append(events, zeroruntime.StreamEvent{Type: zeroruntime.StreamEventText, Content: "All steps are done."})
	default:
		provider.step++
		id := fmt.Sprintf("call-%d", provider.step)
		events = append(events,
			zeroruntime.StreamEvent{Type: zeroruntime.StreamEventText, Content: strings.Repeat(fmt.Sprintf("Step %04d.", provider.step), 1_800)},
			zeroruntime.StreamEvent{Type: zeroruntime.StreamEventToolCallStart, ToolCallID: id, ToolName: "read_file"},
			zeroruntime.StreamEvent{Type: zeroruntime.StreamEventToolCallDelta, ToolCallID: id, ArgumentsFragment: fmt.Sprintf(`{"path":"notes-%d.txt"}`, provider.step)},
			zeroruntime.StreamEvent{Type: zeroruntime.StreamEventToolCallEnd, ToolCallID: id},
		)
	}
	events = append(events, zeroruntime.StreamEvent{Type: zeroruntime.StreamEventDone})
	stream := make(chan zeroruntime.StreamEvent, len(events))
	for _, event := range events {
		stream <- event
	}
	close(stream)
	return stream, nil
}

// A model can take much less input than its window. Its provider reports only
// the 400,000 tokens of the window here, as OpenRouter does, and refuses a
// prompt above 272,000. The model list on disk knows both numbers, so a long
// session has to be compacted before the provider refuses.
//
// The list is read once per process and most tests of this package run without
// one, so this test runs in a process of its own.
func TestExecCompactsBeforeTheInputLimit(t *testing.T) {
	const childEnv = "ZERO_TEST_INPUT_LIMIT_CHILD"
	if os.Getenv(childEnv) == "" {
		cmd := exec.Command(os.Args[0], "-test.run=^TestExecCompactsBeforeTheInputLimit$", "-test.v")
		// The list is new, so nothing is fetched. The address makes sure of it.
		cmd.Env = append(os.Environ(), childEnv+"=1", "ZERO_MODELS_URL=http://127.0.0.1:0")
		output, err := cmd.CombinedOutput()
		if err != nil || !bytes.Contains(output, []byte("--- PASS: TestExecCompactsBeforeTheInputLimit")) {
			t.Fatalf("the run in its own process failed: %v\n%s", err, output)
		}
		return
	}

	isolateCLIUserState(t)
	modelList := `{"openrouter":{"models":{"openai/gpt-5.2":{"limit":{"context":400000,"input":272000,"output":128000}}}}}`
	if err := os.WriteFile(os.Getenv("ZERO_MODELS_CACHE_PATH"), []byte(modelList), 0o600); err != nil {
		t.Fatal(err)
	}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"data":[{"id":"openai/gpt-5.2","context_length":400000}]}`))
	}))
	defer server.Close()
	t.Setenv("ZERO_DISABLE_MODELS_FETCH", "")

	cwd := t.TempDir()
	provider := &longSessionProvider{inputLimit: 272_000, steps: 150}
	for step := range provider.steps {
		if err := os.WriteFile(filepath.Join(cwd, fmt.Sprintf("notes-%d.txt", step+1)), []byte("nothing new\n"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	deps := appDeps{
		stdin: strings.NewReader(""),
		getwd: func() (string, error) { return cwd, nil },
		resolveConfig: func(string, config.Overrides) (config.ResolvedConfig, error) {
			resolved := execResolvedConfig()
			resolved.MaxTurns = 200
			resolved.Provider.CatalogID = "openrouter"
			resolved.Provider.BaseURL = server.URL + "/v1"
			resolved.Provider.APIKey = "test-key"
			resolved.Provider.Model = "openai/gpt-5.2"
			return resolved, nil
		},
		newProvider: func(config.ProviderProfile) (zeroruntime.Provider, error) { return provider, nil },
	}
	var stdout, stderr bytes.Buffer
	code := runWithDeps([]string{"exec", "go through the notes"}, &stdout, &stderr, deps)
	t.Logf("%d steps, %d compactions, %d refusals, longest prompt %d tokens", provider.step, provider.compactions, provider.refused, provider.longestPrompt)
	if provider.refused != 0 || code != exitSuccess {
		t.Fatalf("the provider refused %d prompts and the run ended with exit code %d after %d of %d steps",
			provider.refused, code, provider.step, provider.steps)
	}
	if provider.step != provider.steps || provider.compactions == 0 {
		t.Fatalf("%d of %d steps and %d compactions, want all steps and at least one compaction", provider.step, provider.steps, provider.compactions)
	}
}

// The same goes for a model of the built-in registry.
func TestModelContextWindowIsTheInputLimit(t *testing.T) {
	registry, err := modelregistry.NewRegistry([]modelregistry.ModelEntry{{
		ID: "listed", DisplayName: "Listed", APIModel: "listed", Provider: modelregistry.ProviderOpenAI,
		ContextLimits: modelregistry.ContextLimits{ContextWindow: 400_000, MaxInputTokens: 272_000, MaxOutputTokens: 128_000},
		Capabilities:  []modelregistry.ModelCapability{modelregistry.ModelCapabilityChat},
		Cost:          modelregistry.ModelCost{Currency: "USD", Unit: "per_1m_tokens", InputPerMillion: 1, OutputPerMillion: 1, Source: "test", SourceLastVerified: "2026-01-01"},
		Status:        modelregistry.ModelStatusActive,
		Aliases:       []string{"listed-alias"},
	}})
	if err != nil {
		t.Fatal(err)
	}
	if got := modelContextWindow(registry, "listed"); got != 272_000 {
		t.Fatalf("modelContextWindow = %d, want 272000", got)
	}
}

// Many providers list their models without a window. A run then takes it from
// the models.dev list on disk, which is larger than a list of a provider may be.
func TestContextWindowComesFromTheListOnDisk(t *testing.T) {
	isolateCLIUserState(t)
	t.Setenv("ZERO_DISABLE_MODELS_FETCH", "")
	t.Setenv("ZERO_MODELS_URL", "http://127.0.0.1:0")
	modelList := `{"groq":{"models":{"coder-1":{"tool_call":true,"limit":{"context":131072,"input":120000}}}},"padding":{"name":"` +
		strings.Repeat("x", 5<<20) + `"}}`
	if err := os.WriteFile(os.Getenv("ZERO_MODELS_CACHE_PATH"), []byte(modelList), 0o600); err != nil {
		t.Fatal(err)
	}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{"data":[{"id":"coder-1","object":"model"}]}`))
	}))
	defer server.Close()

	got := resolveAgentContextWindow(t.Context(), modelregistry.Registry{}, config.ProviderProfile{
		CatalogID: "groq", ProviderKind: config.ProviderKindOpenAICompatible, BaseURL: server.URL + "/v1", APIKey: "test-key", Model: "coder-1",
	})
	if got != 120_000 {
		t.Fatalf("the run is sized for %d tokens, want the 120000 of the list on disk", got)
	}
}
