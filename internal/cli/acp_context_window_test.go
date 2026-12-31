package cli

import (
	"bytes"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Twigpine/zero/internal/acp"
	"github.com/Twigpine/zero/internal/config"
	"github.com/Twigpine/zero/internal/zeroruntime"
)

// startACP runs zero acp and returns the editor's end of the connection. stop ends
// the command and can be called twice.
func startACP(t *testing.T, deps appDeps) (client *acp.Conn, stop func()) {
	t.Helper()
	installACPTestContext(t)
	serverIn, clientOut := io.Pipe()
	clientIn, serverOut := io.Pipe()
	deps.stdin = serverIn
	exited := make(chan int, 1)
	go func() {
		exited <- runWithDeps([]string{"acp"}, serverOut, io.Discard, deps)
		_ = serverOut.Close()
	}()
	client = acp.NewConn(clientIn, clientOut)
	go func() { _ = client.Serve(t.Context()) }()
	return client, sync.OnceFunc(func() {
		_ = clientOut.Close()
		if code := <-exited; code != exitSuccess {
			t.Errorf("zero acp ended with exit code %d", code)
		}
	})
}

func promptACP(t *testing.T, client *acp.Conn, sessionID, text string) error {
	t.Helper()
	var result acp.PromptResult
	err := client.Call(t.Context(), acp.MethodSessionPrompt, acp.PromptParams{
		SessionID: sessionID, Prompt: []acp.ContentBlock{{Type: "text", Text: text}},
	}, &result)
	if err == nil && result.StopReason != acp.StopEndTurn {
		return fmt.Errorf("stop reason %q", result.StopReason)
	}
	return err
}

// localModelDeps serves provider as a model that only its own server knows. The
// server counts how often it is asked for its models.
func localModelDeps(t *testing.T, provider *longSessionProvider) (deps appDeps, cwd string, listed *atomic.Int32, built *[]string) {
	t.Helper()
	isolateCLIUserState(t)
	t.Setenv("ZERO_COMPACTION_MODEL", "")
	cwd = t.TempDir()
	listed, built = &atomic.Int32{}, &[]string{}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		listed.Add(1)
		w.Header().Set("Content-Type", "application/json")
		_, _ = fmt.Fprintf(w, `{"data":[{"id":"local-model","context_length":%d},{"id":"gpt-6.2-sol","context_length":%[1]d}]}`, provider.inputLimit)
	}))
	t.Cleanup(server.Close)
	return appDeps{
		stdin: strings.NewReader(""),
		getwd: func() (string, error) { return cwd, nil },
		resolveConfig: func(string, config.Overrides) (config.ResolvedConfig, error) {
			resolved := execResolvedConfig()
			resolved.MaxTurns = 200
			resolved.Sandbox.Enabled = new(bool) // setting it up for every prompt is slow
			resolved.Preferences.CompactionModel = "cheap-model"
			resolved.Provider.CatalogID = "custom-openai-compatible"
			resolved.Provider.BaseURL = server.URL + "/v1"
			resolved.Provider.APIKey = "test-key"
			resolved.Provider.Model = "local-model"
			return resolved, nil
		},
		resolveMCPConfig: func(string, bool) (config.MCPConfig, error) { return config.MCPConfig{}, nil },
		newProvider: func(profile config.ProviderProfile) (zeroruntime.Provider, error) {
			*built = append(*built, profile.Model)
			return provider, nil
		},
	}, cwd, listed, built
}

// One long turn is compacted in an editor as it is with zero exec, on the model
// configured for it, before the provider refuses a prompt.
func TestLongTurnIsCompacted(t *testing.T) {
	for _, surface := range []string{"exec", "acp", "exec with the ChatGPT login", "acp with the ChatGPT login"} {
		t.Run(surface, func(t *testing.T) {
			provider := &longSessionProvider{inputLimit: 60_000, steps: 40}
			deps, cwd, listed, built := localModelDeps(t, provider)
			surface, login, _ := strings.Cut(surface, " with ")
			if resolve := deps.resolveConfig; login != "" {
				// The API takes 922,000 tokens for this model, the login takes what it says.
				deps.resolveConfig = func(root string, overrides config.Overrides) (config.ResolvedConfig, error) {
					resolved, err := resolve(root, overrides)
					resolved.Provider.CatalogID, resolved.Provider.Model = "chatgpt", "gpt-6.2-sol"
					return resolved, err
				}
			}
			for step := range provider.steps {
				if err := os.WriteFile(filepath.Join(cwd, fmt.Sprintf("notes-%d.txt", step+1)), []byte("nothing new\n"), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			if surface == "exec" {
				var stdout, stderr bytes.Buffer
				if code := runWithDeps([]string{"exec", "go through the notes"}, &stdout, &stderr, deps); code != exitSuccess {
					t.Fatalf("exit code %d: %s", code, stderr.String())
				}
			} else {
				client, stop := startACP(t, deps)
				defer stop()
				var session acp.NewSessionResult
				if err := client.Call(t.Context(), acp.MethodSessionNew, acp.NewSessionParams{Cwd: cwd}, &session); err != nil {
					t.Fatal(err)
				}
				if err := promptACP(t, client, session.SessionID, "go through the notes"); err != nil {
					t.Fatalf("the turn ended after %d of %d steps and %d compactions: %v", provider.step, provider.steps, provider.compactions, err)
				}
				// session/new lists the models for the editor and the first prompt
				// asks for the window. A later prompt does not wait for either.
				before := listed.Load()
				if err := promptACP(t, client, session.SessionID, "thanks"); err != nil {
					t.Fatal(err)
				}
				if after := listed.Load(); before != 2 || after != before {
					t.Fatalf("the provider was asked for its models %d times by the end of the first prompt and %d by the end of the second, want 2 and 2", before, after)
				}
			}
			if provider.refused != 0 || provider.step != provider.steps || provider.compactions == 0 {
				t.Fatalf("%d of %d steps, %d compactions, %d refusals", provider.step, provider.steps, provider.compactions, provider.refused)
			}
			if !slices.Contains(*built, "cheap-model") {
				t.Fatalf("providers were built for %q, want the compaction model among them", *built)
			}
		})
	}
}

// A conversation of many short turns outgrows the window too. It has to go on,
// also after the editor was restarted, and also when nobody knows the window.
func TestACPLongConversationGoesOn(t *testing.T) {
	for _, window := range []string{"listed", "unknown"} {
		t.Run(window, func(t *testing.T) { testACPLongConversationGoesOn(t, window == "listed") })
	}
}

func testACPLongConversationGoesOn(t *testing.T, listed bool) {
	provider := &longSessionProvider{inputLimit: 40_000}
	deps, cwd, _, _ := localModelDeps(t, provider)
	if resolve := deps.resolveConfig; !listed {
		deps.resolveConfig = func(root string, overrides config.Overrides) (config.ResolvedConfig, error) {
			resolved, err := resolve(root, overrides)
			resolved.Provider.CatalogID = "" // such a provider is not asked
			return resolved, err
		}
	}
	client, stop := startACP(t, deps)
	defer stop()
	var session acp.NewSessionResult
	if err := client.Call(t.Context(), acp.MethodSessionNew, acp.NewSessionParams{Cwd: cwd}, &session); err != nil {
		t.Fatal(err)
	}
	const prompts = 12
	for i := range prompts {
		text := strings.Repeat(fmt.Sprintf("Note%04d.", i), 2_000) // 4,500 tokens
		if err := promptACP(t, client, session.SessionID, text); err != nil {
			t.Fatalf("prompt %d of %d: %v", i+1, prompts, err)
		}
	}
	stop()
	for _, method := range []string{acp.MethodSessionResume, acp.MethodSessionLoad} {
		t.Run(method, func(t *testing.T) {
			client, stop := startACP(t, deps)
			defer stop()
			if err := client.Call(t.Context(), method, acp.LoadSessionParams{SessionID: session.SessionID, Cwd: cwd}, nil); err != nil {
				t.Fatalf("%s: %v", method, err)
			}
			if err := promptACP(t, client, session.SessionID, "and now?"); err != nil {
				t.Fatalf("the first prompt after %s: %v", method, err)
			}
		})
	}
	if listed == (provider.refused > 0) {
		t.Fatalf("the provider refused %d prompts", provider.refused)
	}
}

// The list of models on disk ages for someone who only uses Zero in an editor,
// unless zero acp refreshes it as well.
func TestACPRefreshesTheModelList(t *testing.T) {
	isolateCLIUserState(t)
	asked := make(chan struct{}, 1)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		select {
		case asked <- struct{}{}:
		default:
		}
		http.Error(w, "not now", http.StatusServiceUnavailable)
	}))
	defer server.Close()
	t.Setenv("ZERO_MODELS_URL", server.URL)
	t.Setenv("ZERO_DISABLE_MODELS_FETCH", "")
	_, stop := startACP(t, appDeps{})
	defer stop()
	select {
	case <-asked:
	case <-time.After(10 * time.Second):
		t.Fatal("zero acp did not ask for a newer model list")
	}
}
