package cli

import (
	"bytes"
	"context"
	"errors"
	"os"
	"testing/synctest"
	"time"

	"github.com/Twigpine/zero/internal/config"
	"github.com/Twigpine/zero/internal/mcp"
	"github.com/Twigpine/zero/internal/tools"
	"github.com/Twigpine/zero/internal/tui"
	"github.com/Twigpine/zero/internal/zeroruntime"
	"strings"
	"testing"
)

type rpmExecProvider struct{ calls int }

func (p *rpmExecProvider) StreamCompletion(context.Context, zeroruntime.CompletionRequest) (<-chan zeroruntime.StreamEvent, error) {
	p.calls++
	ch := make(chan zeroruntime.StreamEvent, 4)
	if p.calls == 1 {
		ch <- zeroruntime.StreamEvent{Type: zeroruntime.StreamEventToolCallStart, ToolCallID: "fixture", ToolName: "read_file"}
		ch <- zeroruntime.StreamEvent{Type: zeroruntime.StreamEventToolCallDelta, ToolCallID: "fixture", ArgumentsFragment: `{"path":"missing-fixture.txt"}`}
		ch <- zeroruntime.StreamEvent{Type: zeroruntime.StreamEventToolCallEnd, ToolCallID: "fixture"}
	} else {
		ch <- zeroruntime.StreamEvent{Type: zeroruntime.StreamEventText, Content: "unexpected second completion"}
	}
	ch <- zeroruntime.StreamEvent{Type: zeroruntime.StreamEventDone}
	close(ch)
	return ch, nil
}
func rpmTestDeps(t *testing.T, p *rpmExecProvider) appDeps {
	t.Helper()
	// isolateCLIUserState also disables the models.dev refresh. runWithDeps
	// starts that refresh before the injected TUI runs, and it writes
	// $XDG_CACHE_HOME/zero while the test's TempDir is being removed. The
	// cleanup then fails with "directory not empty" on that zero directory.
	isolateCLIUserState(t)
	root := os.Getenv("HOME")
	return appDeps{getwd: func() (string, error) { return root, nil }, resolveConfig: func(string, config.Overrides) (config.ResolvedConfig, error) {
		c := execResolvedConfig()
		c.ModelRPM = map[string]int{c.Provider.Model: 1}
		return c, nil
	}, newProvider: func(config.ProviderProfile) (zeroruntime.Provider, error) { return p, nil }, registerMCPTools: func(context.Context, *tools.Registry, config.MCPConfig, mcp.RegisterOptions) (mcpToolRuntime, error) {
		return noopMCPRuntime{}, nil
	}}
}
func TestRunExecRPMRefusesSecondCompletion(t *testing.T) {
	p := &rpmExecProvider{}
	deps := rpmTestDeps(t, p)
	var out, err bytes.Buffer
	code := runWithDeps([]string{"exec", "fixture"}, &out, &err, deps)
	if code != exitProvider || p.calls != 1 || !strings.Contains(err.String(), "Local modelRPM cap reached") {
		t.Fatalf("exit=%d calls=%d stdout=%s stderr=%s", code, p.calls, out.String(), err.String())
	}
}

// A session stays open over the day on which a model with a limit ends. After that day
// /model takes the new model when the user picks the old one.
func TestOpenSessionKeepsTheLimitOfAModelThatEnds(t *testing.T) {
	p := &rpmExecProvider{}
	deps := rpmTestDeps(t, p)
	deps.resolveConfig = func(string, config.Overrides) (config.ResolvedConfig, error) {
		c := execResolvedConfig()
		c.Provider.ProviderKind = config.ProviderKindOpenAICompatible // OpenAI itself is added later
		c.ModelRPM = map[string]int{"gpt-4.1-mini": 1}
		return c, nil
	}
	launched := false
	deps.runTUI = func(ctx context.Context, o tui.Options) int {
		launched = true
		synctest.Test(t, func(t *testing.T) { // starts in the year 2000
			next := config.ProviderProfile{Name: "added", ProviderKind: config.ProviderKindOpenAI, Model: "gpt-6-luna"}
			for _, tc := range []struct {
				at      time.Time
				limited bool
			}{
				{time.Date(2027, 1, 13, 23, 59, 0, 0, time.UTC), false},
				{time.Date(2027, 1, 14, 0, 0, 0, 0, time.UTC), true},
			} {
				time.Sleep(time.Until(tc.at))
				plain := struct {
					zeroruntime.TurnSessionProvider
				}{}
				if limited := o.ModelRPM(next).Wrap(next.Model, plain) != plain; limited != tc.limited {
					t.Errorf("%s: limited after a change of the model in a turn: %t", tc.at, limited)
				}
				var last error
				for range 2 {
					turn, err := o.NewTurnSessionProvider(next, p).OpenTurnSession(ctx)
					if err != nil {
						t.Fatal(err)
					}
					_, last = turn.Stream(ctx, zeroruntime.CompletionRequest{})
				}
				var hit *zeroruntime.RPMLimitError
				if errors.As(last, &hit) != tc.limited {
					t.Errorf("%s: second request: %v", tc.at, last)
				}
			}
		})
		return exitSuccess
	}
	var out, err bytes.Buffer
	if code := runWithDeps(nil, &out, &err, deps); !launched || code != exitSuccess {
		t.Fatalf("launched=%v exit=%d stderr=%s", launched, code, err.String())
	}
}

func TestInteractiveRPMFactorySharesWindow(t *testing.T) {
	p := &rpmExecProvider{}
	deps := rpmTestDeps(t, p)
	launched := false
	deps.runTUI = func(ctx context.Context, o tui.Options) int {
		launched = true
		if o.ModelRPM(o.ProviderProfile) == nil {
			t.Fatal("TUI escalation lacks limiter")
		}
		for i := range 2 {
			ss := o.NewTurnSessionProvider(o.ProviderProfile, p)
			s, e := ss.OpenTurnSession(ctx)
			if e != nil {
				t.Fatal(e)
			}
			_, e = s.Stream(ctx, zeroruntime.CompletionRequest{})
			var hit *zeroruntime.RPMLimitError
			if (i == 0 && e != nil) || (i == 1 && !errors.As(e, &hit)) {
				t.Fatalf("run=%d err=%v", i, e)
			}
		}
		return exitSuccess
	}
	var out, err bytes.Buffer
	code := runWithDeps(nil, &out, &err, deps)
	if !launched || code != exitSuccess || p.calls != 1 {
		t.Fatalf("launched=%v exit=%d calls=%d stderr=%s", launched, code, p.calls, err.String())
	}
}
