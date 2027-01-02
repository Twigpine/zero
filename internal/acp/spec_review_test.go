package acp

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/Twigpine/zero/internal/agent"
	"github.com/Twigpine/zero/internal/config"
	"github.com/Twigpine/zero/internal/specmode"
	"github.com/Twigpine/zero/internal/tools"
	"github.com/Twigpine/zero/internal/zeroruntime"
)

// specProvider plays a model that submits a spec whenever it is offered the tool,
// and answers with text otherwise.
type specProvider struct {
	arguments string
	requests  []zeroruntime.CompletionRequest
}

func (p *specProvider) StreamCompletion(_ context.Context, request zeroruntime.CompletionRequest) (<-chan zeroruntime.StreamEvent, error) {
	p.requests = append(p.requests, request)
	events := []zeroruntime.StreamEvent{{Type: zeroruntime.StreamEventText, Content: "done"}}
	if len(p.requests) == 1 && offers(request, specmode.SubmitToolName) {
		events = []zeroruntime.StreamEvent{
			{Type: zeroruntime.StreamEventToolCallStart, ToolCallID: "call", ToolName: specmode.SubmitToolName},
			{Type: zeroruntime.StreamEventToolCallDelta, ToolCallID: "call", ArgumentsFragment: p.arguments},
			{Type: zeroruntime.StreamEventToolCallEnd, ToolCallID: "call"},
		}
	}
	ch := make(chan zeroruntime.StreamEvent, len(events)+1)
	for _, event := range append(events, zeroruntime.StreamEvent{Type: zeroruntime.StreamEventDone}) {
		ch <- event
	}
	close(ch)
	return ch, nil
}

func offers(request zeroruntime.CompletionRequest, name string) bool {
	return slices.ContainsFunc(request.Tools, func(tool zeroruntime.ToolDefinition) bool { return tool.Name == name })
}

func systemText(request zeroruntime.CompletionRequest) string {
	var text strings.Builder
	for _, message := range request.Messages {
		if message.Role == zeroruntime.MessageRoleSystem {
			text.WriteString(message.Content)
		}
	}
	return text.String()
}

// newSpecSession opens a session in spec-draft mode whose workspace has a tool that
// writes files.
func newSpecSession(ctx context.Context, t *testing.T, provider *specProvider) (h *clientHarness, sessionID, workspace string) {
	t.Helper()
	deps := testDeps(t)
	deps.BuildWorkspace = func(_ context.Context, root string, _ config.ResolvedConfig, _ agent.PermissionMode) (*Workspace, error) {
		registry := tools.NewRegistry()
		registry.Register(tools.NewScopedWriteFileTool(root, nil))
		return &Workspace{Registry: registry}, nil
	}
	deps.NewProvider = func(config.ProviderProfile) (zeroruntime.Provider, error) { return provider, nil }
	h = newHarness(t, deps)
	t.Cleanup(h.stop)
	workspace = t.TempDir()
	var created NewSessionResult
	if err := h.client.Call(ctx, MethodSessionNew, NewSessionParams{Cwd: workspace, McpServers: []McpServer{}}, &created); err != nil {
		t.Fatalf("session/new: %v", err)
	}
	setMode(ctx, t, h, created.SessionID, agent.PermissionModeSpecDraft)
	return h, created.SessionID, workspace
}

func setMode(ctx context.Context, t *testing.T, h *clientHarness, sessionID string, mode agent.PermissionMode) {
	t.Helper()
	if err := h.client.Call(ctx, MethodSessionSetMode, SetSessionModeParams{SessionID: sessionID, ModeID: string(mode)}, &SetSessionModeResult{}); err != nil {
		t.Fatalf("set_mode %s: %v", mode, err)
	}
}

func prompt(ctx context.Context, t *testing.T, h *clientHarness, sessionID, text string) PromptResult {
	t.Helper()
	var result PromptResult
	if err := h.client.Call(ctx, MethodSessionPrompt, PromptParams{SessionID: sessionID, Prompt: []ContentBlock{TextBlock(text)}}, &result); err != nil {
		t.Fatalf("session/prompt: %v", err)
	}
	return result
}

func TestACPSpecDraftEndsWithASpecToReview(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	provider := &specProvider{arguments: `{"title":"Add a cache","plan":"# Plan\n\nKeep it small."}`}
	h, sessionID, workspace := newSpecSession(ctx, t, provider)

	if result := prompt(ctx, t, h, sessionID, "plan a cache"); result.StopReason != StopEndTurn {
		t.Errorf("stop reason = %q, want %q", result.StopReason, StopEndTurn)
	}
	if len(provider.requests) != 1 {
		t.Fatalf("requests = %d, want the turn to end with the spec", len(provider.requests))
	}
	if !strings.Contains(systemText(provider.requests[0]), strings.TrimSpace(specmode.DraftSystemPrompt)) {
		t.Error("the model did not get the instructions for drafting a spec")
	}
	if offers(provider.requests[0], "write_file") {
		t.Error("write_file was offered in spec-draft mode")
	}

	var review SpecReviewUpdate
	select {
	case review = <-h.specReviews:
	case <-ctx.Done():
		t.Fatal("the client was not told about the spec")
	}
	if review.SpecTitle != "Add a cache" || review.SpecID == "" || filepath.ToSlash(review.RelativePath) != ".zero/specs/"+review.SpecID+".md" {
		t.Errorf("review = %+v, want the saved spec", review)
	}
	want, err := os.ReadFile(filepath.Join(workspace, filepath.FromSlash(review.RelativePath)))
	if err != nil {
		t.Fatal(err)
	}
	if got, err := os.ReadFile(review.SpecFilePath); err != nil || string(got) != string(want) || !strings.Contains(string(got), "Keep it small.") {
		t.Errorf("spec at %q = %q, %v, want the plan", review.SpecFilePath, got, err)
	}

	// The client approves by leaving the mode, and what belongs to it is gone.
	setMode(ctx, t, h, sessionID, agent.PermissionModeAsk)
	prompt(ctx, t, h, sessionID, "implement it")
	last := provider.requests[len(provider.requests)-1]
	if offers(last, specmode.SubmitToolName) || !offers(last, "write_file") || strings.Contains(systemText(last), strings.TrimSpace(specmode.DraftSystemPrompt)) {
		t.Error("the turn after the review still ran as a spec draft")
	}
}

func TestACPSpecDraftDoesNotAnnounceARefusedSpec(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	provider := &specProvider{arguments: `{"title":"Add a cache"}`}
	h, sessionID, _ := newSpecSession(ctx, t, provider)

	prompt(ctx, t, h, sessionID, "plan a cache")
	if len(provider.requests) != 2 {
		t.Fatalf("requests = %d, want the model to get another try", len(provider.requests))
	}
	// Updates arrive in order, so the answer comes after everything before it.
	for {
		select {
		case text := <-h.updates:
			if !strings.Contains(text, "done") {
				continue
			}
		case <-ctx.Done():
			t.Fatal("no answer")
		}
		break
	}
	select {
	case review := <-h.specReviews:
		t.Fatalf("review = %+v for a spec that was not saved", review)
	default:
	}
}

func TestACPAdvertisesAndRestoresSpecDraft(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	want := string(agent.PermissionModeSpecDraft)
	deps := testDeps(t)
	workspace := t.TempDir()
	h := newHarness(t, deps)
	var created NewSessionResult
	if err := h.client.Call(ctx, MethodSessionNew, NewSessionParams{Cwd: workspace, McpServers: []McpServer{}}, &created); err != nil {
		t.Fatalf("session/new: %v", err)
	}
	if !slices.ContainsFunc(created.Modes.AvailableModes, func(mode SessionMode) bool { return mode.ID == want }) {
		t.Errorf("modes = %+v, want %s", created.Modes.AvailableModes, want)
	}
	var configured SetSessionConfigOptionResult
	if err := h.client.Call(ctx, MethodSessionSetConfigOption, SetSessionConfigOptionParams{SessionID: created.SessionID, ConfigID: configIDMode, Value: want}, &configured); err != nil {
		t.Fatalf("set_config_option: %v", err)
	}
	mode := configOptionByID(t, configured.ConfigOptions, configIDMode)
	if mode.CurrentValue != want || !slices.ContainsFunc(mode.Options, func(option SessionConfigOptionValue) bool { return option.Value == want }) {
		t.Errorf("mode option = %+v, want %s offered and selected", mode, want)
	}
	h.stop()

	// Another process that opens the session keeps the mode.
	again := newHarness(t, deps)
	defer again.stop()
	var loaded LoadSessionResult
	if err := again.client.Call(ctx, MethodSessionLoad, LoadSessionParams{SessionID: created.SessionID, Cwd: workspace, McpServers: []McpServer{}}, &loaded); err != nil {
		t.Fatalf("session/load: %v", err)
	}
	if loaded.Modes.CurrentModeID != want {
		t.Errorf("restored mode = %q, want %s", loaded.Modes.CurrentModeID, want)
	}
}
