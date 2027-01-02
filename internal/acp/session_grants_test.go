package acp

import (
	"context"
	"encoding/json"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Twigpine/zero/internal/agent"
	"github.com/Twigpine/zero/internal/config"
	"github.com/Twigpine/zero/internal/sandbox"
	"github.com/Twigpine/zero/internal/tools"
	"github.com/Twigpine/zero/internal/zeroruntime"
)

// toolThenTextProvider calls the prompt tool once per turn and then answers.
type toolThenTextProvider struct{ requests *atomic.Int64 }

func (p toolThenTextProvider) StreamCompletion(_ context.Context, _ zeroruntime.CompletionRequest) (<-chan zeroruntime.StreamEvent, error) {
	events := []zeroruntime.StreamEvent{{Type: zeroruntime.StreamEventText, Content: "done"}}
	if p.requests.Add(1)%2 == 1 {
		events = []zeroruntime.StreamEvent{
			{Type: zeroruntime.StreamEventToolCallStart, ToolCallID: "call", ToolName: "mcp_docs_alpha"},
			{Type: zeroruntime.StreamEventToolCallDelta, ToolCallID: "call", ArgumentsFragment: "{}"},
			{Type: zeroruntime.StreamEventToolCallEnd, ToolCallID: "call"},
		}
	}
	events = append(events, zeroruntime.StreamEvent{Type: zeroruntime.StreamEventDone})
	ch := make(chan zeroruntime.StreamEvent, len(events))
	for _, event := range events {
		ch <- event
	}
	close(ch)
	return ch, nil
}

func TestACPAllowForSessionLastsForTheSession(t *testing.T) {
	for _, tc := range []struct {
		option       agent.PermissionDecisionAction
		wantSecond   int64 // questions after the second prompt of the session
		wantOtherOne int64 // questions after a prompt in another session
	}{
		{agent.PermissionDecisionAllowForSession, 1, 2},
		{agent.PermissionDecisionAllow, 2, 3},
	} {
		t.Run(string(tc.option), func(t *testing.T) {
			deps := testDeps(t)
			requests := &atomic.Int64{}
			deps.NewProvider = func(config.ProviderProfile) (zeroruntime.Provider, error) {
				return toolThenTextProvider{requests: requests}, nil
			}
			deps.BuildWorkspace = func(_ context.Context, root string, _ config.ResolvedConfig, _ agent.PermissionMode) (*Workspace, error) {
				registry := tools.NewRegistry()
				registry.Register(acpDeferredPromptTool{name: "mcp_docs_alpha"})
				return &Workspace{Registry: registry, Sandbox: sandbox.NewEngine(sandbox.EngineOptions{WorkspaceRoot: root})}, nil
			}
			h := newHarness(t, deps)
			defer h.stop()
			var questions atomic.Int64
			h.client.Handle(MethodSessionRequestPerm, func(context.Context, json.RawMessage) (any, error) {
				questions.Add(1)
				return RequestPermissionResult{Outcome: RequestPermissionOutcome{Outcome: OutcomeSelected, OptionID: string(tc.option)}}, nil
			})
			ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
			defer cancel()
			cwd := t.TempDir()
			newSession := func() string {
				t.Helper()
				var created NewSessionResult
				if err := h.client.Call(ctx, MethodSessionNew, NewSessionParams{Cwd: cwd, McpServers: []McpServer{}}, &created); err != nil {
					t.Fatalf("session/new: %v", err)
				}
				return created.SessionID
			}
			prompt := func(sessionID string, want int64) {
				t.Helper()
				if err := h.client.Call(ctx, MethodSessionPrompt, PromptParams{SessionID: sessionID, Prompt: []ContentBlock{TextBlock("look it up")}}, &PromptResult{}); err != nil {
					t.Fatalf("session/prompt: %v", err)
				}
				if got := questions.Load(); got != want {
					t.Fatalf("questions so far = %d, want %d", got, want)
				}
			}
			session := newSession()
			prompt(session, 1)
			prompt(session, tc.wantSecond)
			prompt(newSession(), tc.wantOtherOne)
		})
	}
}
