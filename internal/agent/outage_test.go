package agent

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Twigpine/zero/internal/providers/openai"
	"github.com/Twigpine/zero/internal/tools"
	"github.com/Twigpine/zero/internal/zeroruntime"
)

func shrinkOutageWaits(t *testing.T) {
	t.Helper()
	t.Cleanup(ShrinkOutageWaitsForTest())
	reconnect := streamReconnectBase
	t.Cleanup(func() { streamReconnectBase = reconnect })
	streamReconnectBase = time.Millisecond
}

// scriptedProvider answers call N with the Nth script and repeats the last one.
type scriptedProvider struct {
	scripts [][]zeroruntime.StreamEvent
	calls   int32
	onCall  func(n int)
}

func (p *scriptedProvider) StreamCompletion(context.Context, zeroruntime.CompletionRequest) (<-chan zeroruntime.StreamEvent, error) {
	n := int(atomic.AddInt32(&p.calls, 1))
	if p.onCall != nil {
		p.onCall(n)
	}
	script := p.scripts[min(n, len(p.scripts))-1]
	events := make(chan zeroruntime.StreamEvent, len(script))
	for _, event := range script {
		events <- event
	}
	close(events)
	return events, nil
}

const outageError = "provider stream error: lookup api.example.com: no such host"

func outageCallTool() []zeroruntime.StreamEvent {
	return []zeroruntime.StreamEvent{
		{Type: zeroruntime.StreamEventToolCallStart, ToolCallID: "c1", ToolName: "escalate"},
		{Type: zeroruntime.StreamEventToolCallEnd, ToolCallID: "c1"},
		{Type: zeroruntime.StreamEventDone},
	}
}

func outageNotSent() []zeroruntime.StreamEvent {
	return []zeroruntime.StreamEvent{{Type: zeroruntime.StreamEventError, Error: outageError, NotSent: true}}
}

func outageAnswer(text string) []zeroruntime.StreamEvent {
	return []zeroruntime.StreamEvent{
		{Type: zeroruntime.StreamEventText, Content: text},
		{Type: zeroruntime.StreamEventDone},
	}
}

func outageRegistry() *tools.Registry {
	registry := tools.NewRegistry()
	registry.Register(escalatingTool{})
	return registry
}

// The whole path, with a real provider: the network goes away between two model
// requests, every lookup answers "no such host", and then it comes back.
func TestRunWaitsOutANetworkDropBetweenRequests(t *testing.T) {
	shrinkOutageWaits(t)
	var served, failedDials int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body)
		w.Header().Set("Content-Type", "text/event-stream")
		if atomic.AddInt32(&served, 1) == 1 {
			fmt.Fprint(w, `data: {"choices":[{"delta":{"tool_calls":[{"index":0,"id":"c1","function":{"name":"escalate","arguments":"{}"}}]}}]}`+"\n\n")
			fmt.Fprint(w, `data: {"choices":[{"delta":{},"finish_reason":"tool_calls"}]}`+"\n\n")
		} else {
			fmt.Fprint(w, `data: {"choices":[{"delta":{"content":"done"}}]}`+"\n\n")
			fmt.Fprint(w, `data: {"choices":[{"delta":{},"finish_reason":"stop"}]}`+"\n\n")
		}
		fmt.Fprint(w, "data: [DONE]\n\n")
	}))
	defer server.Close()

	const dropped = 4
	var dialer net.Dialer
	client := &http.Client{Transport: &http.Transport{
		DisableKeepAlives: true,
		DialContext: func(ctx context.Context, network, addr string) (net.Conn, error) {
			if atomic.LoadInt32(&served) == 1 && atomic.LoadInt32(&failedDials) < dropped {
				atomic.AddInt32(&failedDials, 1)
				return nil, &net.OpError{Op: "dial", Net: network, Err: &net.DNSError{Err: "no such host", Name: "api.example.com", IsNotFound: true}}
			}
			return dialer.DialContext(ctx, network, addr)
		},
	}}
	provider, err := openai.New(openai.Options{APIKey: "test", BaseURL: server.URL, Model: "test-model", HTTPClient: client})
	if err != nil {
		t.Fatal(err)
	}

	var notices strings.Builder
	result, err := Run(context.Background(), "go", provider, Options{
		Registry:    outageRegistry(),
		OnReasoning: func(s string) { notices.WriteString(s) },
	})
	if err != nil {
		t.Fatalf("a network drop in the middle of a run must not end it, got %v", err)
	}
	if result.FinalAnswer != "done" {
		t.Fatalf("final answer = %q, want %q", result.FinalAnswer, "done")
	}
	if got := atomic.LoadInt32(&failedDials); got != dropped {
		t.Fatalf("failed dials = %d, want %d", got, dropped)
	}
	if got := atomic.LoadInt32(&served); got != 2 {
		t.Fatalf("the server got %d requests, want 2: nothing may be sent twice", got)
	}
	if result.Turns != 2 {
		t.Fatalf("turns = %d, want 2: waiting must not use up turns", result.Turns)
	}
	if got := strings.Count(notices.String(), "cannot reach the model provider"); got != dropped {
		t.Fatalf("got %d notices, want %d: %q", got, dropped, notices.String())
	}
}

// A host that never answered is more likely mistyped than offline.
func TestRunFailsFastWhenTheFirstRequestCannotConnect(t *testing.T) {
	shrinkOutageWaits(t)
	provider := &scriptedProvider{scripts: [][]zeroruntime.StreamEvent{outageNotSent(), outageAnswer("late")}}
	_, err := Run(context.Background(), "go", provider, Options{Registry: outageRegistry()})
	if err == nil || err.Error() != outageError {
		t.Fatalf("err = %v, want %q", err, outageError)
	}
	if provider.calls != 1 {
		t.Fatalf("calls = %d, want 1", provider.calls)
	}
}

// Only a request that was provably never sent may be sent again.
func TestRunDoesNotWaitWhenTheRequestMayHaveBeenSent(t *testing.T) {
	shrinkOutageWaits(t)
	unknown := []zeroruntime.StreamEvent{{Type: zeroruntime.StreamEventError, Error: "provider stream error: something broke"}}
	provider := &scriptedProvider{scripts: [][]zeroruntime.StreamEvent{outageCallTool(), unknown, outageAnswer("late")}}
	_, err := Run(context.Background(), "go", provider, Options{Registry: outageRegistry()})
	if err == nil || !strings.Contains(err.Error(), "something broke") {
		t.Fatalf("err = %v, want the provider's error", err)
	}
	if provider.calls != 2 {
		t.Fatalf("calls = %d, want 2", provider.calls)
	}
}

// Losing Wi-Fi usually breaks a response first; it is the retry of that request
// that then cannot connect.
func TestRunWaitsWhenTheRetryOfABrokenStreamCannotConnect(t *testing.T) {
	shrinkOutageWaits(t)
	aborted := []zeroruntime.StreamEvent{{Type: zeroruntime.StreamEventError, Error: "provider stream error: read: connection reset by peer"}}
	provider := &scriptedProvider{scripts: [][]zeroruntime.StreamEvent{aborted, outageNotSent(), outageNotSent(), outageAnswer("done")}}
	result, err := Run(context.Background(), "go", provider, Options{Registry: outageRegistry()})
	if err != nil || result.FinalAnswer != "done" {
		t.Fatalf("answer = %q, err = %v, want the run to finish", result.FinalAnswer, err)
	}
	if provider.calls != 4 {
		t.Fatalf("calls = %d, want 4", provider.calls)
	}
}

// The request that follows a compaction has its own stream handling.
func TestRunWaitsWhenTheRequestAfterACompactionCannotConnect(t *testing.T) {
	shrinkOutageWaits(t)
	tooLong := []zeroruntime.StreamEvent{{Type: zeroruntime.StreamEventError, Error: "prompt is too long: 250000 tokens > 200000 maximum"}}
	provider := &scriptedProvider{scripts: [][]zeroruntime.StreamEvent{outageCallTool(), tooLong, outageAnswer("SUMMARY"), outageNotSent(), outageAnswer("done")}}
	result, err := Run(context.Background(), strings.Repeat("work on this task. ", 2000), provider, Options{
		Registry:               outageRegistry(),
		ContextWindow:          1_000_000,
		CompactionPreserveLast: 2,
	})
	if err != nil || result.FinalAnswer != "done" {
		t.Fatalf("answer = %q, err = %v, want the run to finish", result.FinalAnswer, err)
	}
	if provider.calls != 5 {
		t.Fatalf("calls = %d, want 5", provider.calls)
	}
}

func TestRunSendsTheOutageMessageToOnNoticeWhenSet(t *testing.T) {
	shrinkOutageWaits(t)
	provider := &scriptedProvider{scripts: [][]zeroruntime.StreamEvent{outageCallTool(), outageNotSent(), outageAnswer("done")}}
	var notices []string
	var reasoning strings.Builder
	_, err := Run(context.Background(), "go", provider, Options{
		Registry:    outageRegistry(),
		OnNotice:    func(s string) { notices = append(notices, s) },
		OnReasoning: func(s string) { reasoning.WriteString(s) },
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(notices) != 1 || !strings.HasPrefix(notices[0], "cannot reach the model provider, trying again in ") {
		t.Fatalf("notices = %q, want one outage message", notices)
	}
	if reasoning.Len() != 0 {
		t.Fatalf("the message was also sent as reasoning: %q", reasoning.String())
	}
}

func TestRunWaitsForTheFinalAnswerAfterTheTurnLimit(t *testing.T) {
	shrinkOutageWaits(t)
	provider := &scriptedProvider{scripts: [][]zeroruntime.StreamEvent{outageCallTool(), outageNotSent(), outageAnswer("summary")}}
	result, err := Run(context.Background(), "go", provider, Options{Registry: outageRegistry(), MaxTurns: 1})
	if err != nil || result.FinalAnswer != "summary" {
		t.Fatalf("answer = %q, err = %v, want the final summary", result.FinalAnswer, err)
	}
}

func TestRunGivesUpOnALongOutageWithTheOriginalError(t *testing.T) {
	shrinkOutageWaits(t)
	outageWaitTotal = 10 * time.Millisecond
	// Later tries can fail in another way, for example while a VPN comes up.
	later := []zeroruntime.StreamEvent{{Type: zeroruntime.StreamEventError, Error: "provider stream error: connection refused", NotSent: true}}
	provider := &scriptedProvider{scripts: [][]zeroruntime.StreamEvent{outageCallTool(), outageNotSent(), later}}
	_, err := Run(context.Background(), "go", provider, Options{Registry: outageRegistry()})
	if err == nil || err.Error() != outageError {
		t.Fatalf("err = %v, want %q", err, outageError)
	}
	// Waits are 1 ms to 2.5 ms each, so 10 ms allows 4 to 9 of them.
	if provider.calls < 6 || provider.calls > 11 {
		t.Fatalf("calls = %d, want the tool call, the failure and 4 to 9 more tries", provider.calls)
	}
}

func TestRunCancelDuringAnOutageReturnsPromptly(t *testing.T) {
	shrinkOutageWaits(t)
	outageWaitBase, outageWaitMax, outageWaitTotal = time.Minute, time.Minute, time.Hour
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	provider := &scriptedProvider{scripts: [][]zeroruntime.StreamEvent{outageCallTool(), outageNotSent()}}
	done := make(chan error, 1)
	go func() {
		_, err := Run(ctx, "go", provider, Options{
			Registry: outageRegistry(),
			OnReasoning: func(s string) {
				if strings.Contains(s, "cannot reach the model provider") {
					cancel()
				}
			},
		})
		done <- err
	}()
	select {
	case err := <-done:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("err = %v, want context.Canceled", err)
		}
	case <-time.After(20 * time.Second):
		t.Fatal("cancelling during an outage did not end the run")
	}
}

// A model switch can move the run to a host that has never answered.
func TestRunFailsFastWhenTheSwitchedModelCannotConnect(t *testing.T) {
	shrinkOutageWaits(t)
	registry := tools.NewRegistry()
	registry.Register(escalatingTool{target: "other-model"})
	first := &scriptedProvider{scripts: [][]zeroruntime.StreamEvent{outageCallTool()}}
	second := &scriptedProvider{scripts: [][]zeroruntime.StreamEvent{outageNotSent(), outageAnswer("late")}}
	_, err := Run(context.Background(), "go", first, Options{
		Registry:      registry,
		Model:         "first-model",
		ModelSwitcher: func(context.Context, string) (Provider, error) { return second, nil },
	})
	if err == nil || err.Error() != outageError {
		t.Fatalf("err = %v, want %q", err, outageError)
	}
	if second.calls != 1 {
		t.Fatalf("calls to the new model = %d, want 1", second.calls)
	}
}

func TestOutageWaitSchedule(t *testing.T) {
	for attempt, base := range map[int]time.Duration{
		1: 5 * time.Second, 2: 10 * time.Second, 3: 20 * time.Second,
		4: 40 * time.Second, 5: time.Minute, 500: time.Minute,
	} {
		for range 50 {
			if got := outageWaitFor(attempt); got < base || got > base+base/4 {
				t.Fatalf("wait before attempt %d = %v, want %v to %v", attempt, got, base, base+base/4)
			}
		}
	}
}
