package cli

import (
	"bytes"
	"context"
	"strings"
	"testing"

	"github.com/Twigpine/zero/internal/agent"
	"github.com/Twigpine/zero/internal/config"
	"github.com/Twigpine/zero/internal/sessions"
	"github.com/Twigpine/zero/internal/zeroruntime"
)

// outageExecProvider calls a tool, then cannot connect once, then answers.
type outageExecProvider struct{ calls *int }

func (provider outageExecProvider) StreamCompletion(context.Context, zeroruntime.CompletionRequest) (<-chan zeroruntime.StreamEvent, error) {
	*provider.calls++
	var events []zeroruntime.StreamEvent
	switch *provider.calls {
	case 1:
		events = []zeroruntime.StreamEvent{
			{Type: zeroruntime.StreamEventToolCallStart, ToolCallID: "c1", ToolName: "list_directory"},
			{Type: zeroruntime.StreamEventToolCallDelta, ToolCallID: "c1", ArgumentsFragment: `{"path":"."}`},
			{Type: zeroruntime.StreamEventToolCallEnd, ToolCallID: "c1"},
			{Type: zeroruntime.StreamEventDone},
		}
	case 2:
		events = []zeroruntime.StreamEvent{{Type: zeroruntime.StreamEventError, Error: "lookup api.example.com: no such host", NotSent: true}}
	default:
		events = []zeroruntime.StreamEvent{{Type: zeroruntime.StreamEventText, Content: "done"}, {Type: zeroruntime.StreamEventDone}}
	}
	ch := make(chan zeroruntime.StreamEvent, len(events))
	for _, event := range events {
		ch <- event
	}
	close(ch)
	return ch, nil
}

// Plain text output has no channel for reasoning, so without a warning the
// command would sit silent for as long as the network is down.
func TestRunExecTextOutputSaysItIsWaitingForTheNetwork(t *testing.T) {
	defer agent.ShrinkOutageWaitsForTest()()
	cwd := t.TempDir()
	store := sessions.NewStore(sessions.StoreOptions{RootDir: t.TempDir()})
	deps := providerErrorExecDeps(t, store, cwd)
	calls := 0
	deps.newProvider = func(config.ProviderProfile) (zeroruntime.Provider, error) { return outageExecProvider{&calls}, nil }

	var stdout, stderr bytes.Buffer
	exitCode := runWithDeps([]string{"exec", "--no-completion-gate", "hello"}, &stdout, &stderr, deps)
	if exitCode != exitSuccess {
		t.Fatalf("exit code = %d, stderr = %q", exitCode, stderr.String())
	}
	if got := strings.TrimSpace(stdout.String()); got != "done" {
		t.Fatalf("stdout = %q, want only the answer", got)
	}
	if !strings.Contains(stderr.String(), "WARNING: cannot reach the model provider, trying again in ") {
		t.Fatalf("stderr = %q, want the outage warning", stderr.String())
	}
}
