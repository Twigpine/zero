package cli

import (
	"context"
	"fmt"
	"io"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/Twigpine/zero/internal/acp"
	"github.com/Twigpine/zero/internal/config"
	"github.com/Twigpine/zero/internal/zeroruntime"
)

type countingModel struct{ requests atomic.Int32 }

func (m *countingModel) StreamCompletion(context.Context, zeroruntime.CompletionRequest) (<-chan zeroruntime.StreamEvent, error) {
	m.requests.Add(1)
	stream := make(chan zeroruntime.StreamEvent, 2)
	stream <- zeroruntime.StreamEvent{Type: zeroruntime.StreamEventText, Content: "done"}
	stream <- zeroruntime.StreamEvent{Type: zeroruntime.StreamEventDone}
	close(stream)
	return stream, nil
}

// All sessions of one zero acp process share the modelRPM limit, and a limit that
// changes between two messages applies to what was sent before as well.
func TestACPSessionsShareTheModelRPM(t *testing.T) {
	isolateCLIUserState(t)
	installACPTestContext(t)
	model := &countingModel{}
	var limit atomic.Int32
	serverIn, clientOut := io.Pipe()
	clientIn, serverOut := io.Pipe()
	exited := make(chan int, 1)
	go func() {
		exited <- runWithDeps([]string{"acp"}, serverOut, io.Discard, appDeps{
			stdin: serverIn,
			resolveConfig: func(string, config.Overrides) (config.ResolvedConfig, error) {
				resolved := execResolvedConfig()
				resolved.Sandbox.Enabled = new(bool)
				resolved.ModelRPM = map[string]int{resolved.Provider.Model: int(limit.Load())}
				return resolved, nil
			},
			resolveMCPConfig: func(string, bool) (config.MCPConfig, error) { return config.MCPConfig{}, nil },
			newProvider:      func(config.ProviderProfile) (zeroruntime.Provider, error) { return model, nil },
		})
		_ = serverOut.Close()
	}()
	client := acp.NewConn(clientIn, clientOut)
	go func() { _ = client.Serve(t.Context()) }()
	defer func() {
		_ = clientOut.Close()
		if code := <-exited; code != exitSuccess {
			t.Errorf("zero acp ended with exit code %d", code)
		}
	}()
	var sessions [2]acp.NewSessionResult
	for i := range sessions {
		if err := client.Call(t.Context(), acp.MethodSessionNew, acp.NewSessionParams{Cwd: t.TempDir()}, &sessions[i]); err != nil {
			t.Fatal(err)
		}
	}
	for i, message := range []struct {
		session int
		limit   int32
		refused bool
	}{
		{session: 0, limit: 2},
		{session: 1, limit: 2},
		{session: 0, limit: 2, refused: true},
		{session: 1, limit: 2, refused: true},
		{session: 1, limit: 3},
		{session: 0, limit: 2, refused: true},
		{session: 0, limit: 0},
	} {
		limit.Store(message.limit)
		before := model.requests.Load()
		err := client.Call(t.Context(), acp.MethodSessionPrompt, acp.PromptParams{
			SessionID: sessions[message.session].SessionID, Prompt: []acp.ContentBlock{{Type: "text", Text: "go"}},
		}, nil)
		sent := model.requests.Load() - before
		if !message.refused && (err != nil || sent != 1) {
			t.Fatalf("message %d with a limit of %d: %d requests, error %v", i+1, message.limit, sent, err)
		}
		if want := fmt.Sprintf("(%d requests/60s)", message.limit); message.refused && (sent != 0 || err == nil || !strings.Contains(err.Error(), want)) {
			t.Fatalf("message %d with a limit of %d: %d requests and error %v, want none and an error with %q", i+1, message.limit, sent, err, want)
		}
	}
}
