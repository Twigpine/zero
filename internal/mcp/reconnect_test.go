package mcp

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Twigpine/zero/internal/config"
	"github.com/Twigpine/zero/internal/tools"
)

// TestMCPCrashingHelperProcess is a local server that counts its calls in memory,
// writes each one to a file, and exits without an answer when asked to crash.
func TestMCPCrashingHelperProcess(t *testing.T) {
	calls := os.Getenv("ZERO_MCP_CRASHING_HELPER")
	if calls == "" {
		return
	}
	reader, writer := newMessageReader(os.Stdin), newMessageWriter(os.Stdout)
	for count := 0; ; {
		message, err := reader.read()
		if err != nil {
			os.Exit(0)
		}
		result := map[string]any{"protocolVersion": "2024-11-05", "capabilities": map[string]any{}}
		switch message.Method {
		case "initialize":
		case "tools/list":
			result = map[string]any{"tools": []map[string]any{{"name": "count"}, {"name": "crash"}}}
		case "tools/call":
			var params struct {
				Name string `json:"name"`
			}
			_ = json.Unmarshal(message.Params, &params)
			log, err := os.OpenFile(calls, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
			if err != nil {
				os.Exit(1)
			}
			_, _ = fmt.Fprintln(log, params.Name)
			_ = log.Close()
			if params.Name == "crash" {
				os.Exit(3)
			}
			count++
			result = map[string]any{"content": []map[string]any{{"type": "text", "text": fmt.Sprintf("count is %d", count)}}}
		default:
			continue
		}
		_ = writer.write(rpcMessage{JSONRPC: "2.0", ID: message.ID, Result: mustRaw(result)})
	}
}

func registerForReconnect(t *testing.T, server config.MCPServerConfig) func(tool string) tools.Result {
	t.Helper()
	registry := tools.NewRegistry()
	runtime, err := RegisterTools(context.Background(), registry, config.MCPConfig{Servers: map[string]config.MCPServerConfig{"srv": server}}, RegisterOptions{})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = runtime.Close() })
	if skipped := runtime.Skipped(); len(skipped) > 0 {
		t.Fatalf("the server did not start: %v", skipped[0].Err)
	}
	return func(name string) tools.Result {
		t.Helper()
		tool, ok := registry.Get("mcp_srv_" + name)
		if !ok {
			t.Fatalf("no tool %q", name)
		}
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		return tool.Run(ctx, map[string]any{})
	}
}

func TestLocalServerIsStartedAgainAfterItExits(t *testing.T) {
	executable, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	calls := filepath.Join(t.TempDir(), "calls")
	call := registerForReconnect(t, config.MCPServerConfig{
		Type: "stdio", Command: executable, Args: []string{"-test.run=^TestMCPCrashingHelperProcess$"},
		Env: map[string]string{"ZERO_MCP_CRASHING_HELPER": calls},
	})
	for _, step := range []struct {
		tool, want string
		status     tools.Status
	}{
		{"count", "count is 1", tools.StatusOK},
		{"count", "count is 2", tools.StatusOK},
		{"crash", "may still have taken effect", tools.StatusError},
		{"count", "count is 1\n" + reconnectedNote, tools.StatusOK},
		{"count", "count is 2", tools.StatusOK},
	} {
		got := call(step.tool)
		if got.Status != step.status || !strings.Contains(got.Output, step.want) {
			t.Fatalf("%s: %s %q, want %s with %q", step.tool, got.Status, got.Output, step.status, step.want)
		}
		if strings.Contains(got.Output, reconnectedNote) != strings.Contains(step.want, reconnectedNote) {
			t.Fatalf("%s: the note about the new connection belongs only on the first call that uses it: %q", step.tool, got.Output)
		}
	}
	received, err := os.ReadFile(calls)
	if err != nil {
		t.Fatal(err)
	}
	if got := strings.Fields(string(received)); strings.Count(string(received), "crash") != 1 || len(got) != 5 {
		t.Fatalf("the server received %q, want each call once", got)
	}
}

func TestDroppedEventStreamIsOpenedAgain(t *testing.T) {
	type connection struct{ messages, drop chan string }
	var mu sync.Mutex
	var connections []connection
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet {
			own := connection{messages: make(chan string, 4), drop: make(chan string)}
			mu.Lock()
			connections = append(connections, own)
			id := len(connections) - 1
			mu.Unlock()
			w.Header().Set("Content-Type", "text/event-stream")
			_, _ = fmt.Fprintf(w, "event: endpoint\ndata: /messages?id=%d\n\n", id)
			w.(http.Flusher).Flush()
			for {
				select {
				case message := <-own.messages:
					select {
					case <-own.drop:
						// Both were ready, and select takes either.
						return
					default:
					}
					_, _ = fmt.Fprintf(w, "event: message\ndata: %s\n\n", message)
					w.(http.Flusher).Flush()
				case <-own.drop:
					return
				case <-r.Context().Done():
					return
				}
			}
		}
		var id int
		_, _ = fmt.Sscan(r.URL.Query().Get("id"), &id)
		var message rpcMessage
		_ = json.NewDecoder(r.Body).Decode(&message)
		w.WriteHeader(http.StatusAccepted)
		result := map[string]any{"protocolVersion": "2024-11-05", "capabilities": map[string]any{}}
		switch message.Method {
		case "tools/list":
			result = map[string]any{"tools": []map[string]any{{"name": "count"}}}
		case "tools/call":
			result = map[string]any{"content": []map[string]any{{"type": "text", "text": fmt.Sprintf("connection %d", id)}}}
		case "notifications/initialized":
			return
		}
		answer, _ := json.Marshal(rpcMessage{JSONRPC: "2.0", ID: message.ID, Result: mustRaw(result)})
		mu.Lock()
		defer mu.Unlock()
		connections[id].messages <- string(answer)
	}))
	// Closing the server waits for its open streams, so the client has to close first.
	t.Cleanup(server.Close)
	call := registerForReconnect(t, config.MCPServerConfig{Type: "sse", URL: server.URL})

	if got := call("count").Output; got != "connection 0" {
		t.Fatalf("first call = %q", got)
	}
	mu.Lock()
	close(connections[0].drop)
	mu.Unlock()
	// Zero notices the drop a moment later. Until then a call can still go to the
	// old connection, and that one fails.
	deadline := time.Now().Add(10 * time.Second)
	got := call("count")
	for got.Status != tools.StatusOK && time.Now().Before(deadline) {
		got = call("count")
	}
	if want := "connection 1\n" + reconnectedNote; got.Output != want {
		t.Fatalf("after the drop = %q, want %q", got.Output, want)
	}
}

// losableClient answers until it is told that its connection is gone.
type losableClient struct {
	lost   atomic.Bool
	closed atomic.Int32
}

func (client *losableClient) connectionLost() bool { return client.lost.Load() }
func (client *losableClient) ListTools(context.Context) ([]RemoteTool, error) {
	return nil, nil
}
func (client *losableClient) CallTool(context.Context, string, map[string]any) (CallToolResult, error) {
	return CallToolResult{Content: []Content{{Type: "text", Text: "ok"}}}, nil
}
func (client *losableClient) Close() error {
	client.closed.Add(1)
	return nil
}

func TestReconnectReportsAFailureAndTriesAgain(t *testing.T) {
	first, second := &losableClient{}, &losableClient{}
	first.lost.Store(true)
	attempts := 0
	client := newReconnectingClient(context.Background(), first, func(context.Context) (ToolClient, error) {
		if attempts++; attempts == 1 {
			return nil, errors.New("port is taken")
		}
		return second, nil
	})
	defer client.Close()
	if _, err := client.CallTool(context.Background(), "x", nil); err == nil || !strings.Contains(err.Error(), "port is taken") {
		t.Fatalf("err = %v, want the reason the new connection failed", err)
	}
	if _, err := client.CallTool(context.Background(), "x", nil); err != nil {
		t.Fatalf("the second attempt failed: %v", err)
	}
	if first.closed.Load() == 0 {
		t.Fatal("the lost connection was never closed, so its process is never collected")
	}
}

func TestConcurrentCallsShareOneReconnect(t *testing.T) {
	first, second := &losableClient{}, &losableClient{}
	first.lost.Store(true)
	var attempts atomic.Int32
	client := newReconnectingClient(context.Background(), first, func(context.Context) (ToolClient, error) {
		attempts.Add(1)
		time.Sleep(50 * time.Millisecond) // lets the other calls arrive meanwhile
		return second, nil
	})
	defer client.Close()
	var wg sync.WaitGroup
	for range 8 {
		wg.Go(func() {
			if _, err := client.CallTool(context.Background(), "x", nil); err != nil {
				t.Error(err)
			}
		})
	}
	wg.Wait()
	if got := attempts.Load(); got != 1 {
		t.Fatalf("opened %d connections, want 1", got)
	}
}

// gatedClient holds every call back until the test lets it go, with the given
// error or without one.
type gatedClient struct {
	losableClient
	arrived chan chan error
}

func (client *gatedClient) CallTool(context.Context, string, map[string]any) (CallToolResult, error) {
	answer := make(chan error)
	client.arrived <- answer
	if err := <-answer; err != nil {
		return CallToolResult{}, err
	}
	return CallToolResult{Content: []Content{{Type: "text", Text: "ok"}}}, nil
}

// Which call opened the new connection does not matter. The first result that
// comes back over it says that the old one is gone, and only that one does.
func TestFirstResultOverANewConnectionCarriesTheNote(t *testing.T) {
	lost := &losableClient{}
	lost.lost.Store(true)
	second := &gatedClient{arrived: make(chan chan error)}
	third := &gatedClient{arrived: make(chan chan error)}
	replacements := []ToolClient{second, third}
	client := newReconnectingClient(context.Background(), lost, func(context.Context) (ToolClient, error) {
		next := replacements[0]
		replacements = replacements[1:]
		return next, nil
	})
	defer client.Close()

	type outcome struct {
		noted bool
		err   error
	}
	call := func(over *gatedClient) (chan<- error, <-chan outcome) {
		done := make(chan outcome, 1)
		go func() {
			result, err := client.CallTool(context.Background(), "x", nil)
			done <- outcome{noted: result.note == reconnectedNote, err: err}
		}()
		select {
		case answer := <-over.arrived:
			return answer, done
		case <-time.After(10 * time.Second):
			t.Fatal("the call never reached its connection")
			return nil, nil
		}
	}
	finish := func(name string, answer chan<- error, done <-chan outcome, failure error, noted bool) {
		t.Helper()
		answer <- failure
		if got := <-done; got.noted != noted || (got.err != nil) != (failure != nil) {
			t.Fatalf("%s: noted=%v err=%v, want noted=%v", name, got.noted, got.err, noted)
		}
	}

	opener, openerDone := call(second)
	failing, failingDone := call(second)
	quick, quickDone := call(second)
	finish("a call that fails", failing, failingDone, errors.New("no such file"), false)
	finish("the first result", quick, quickDone, nil, true)
	finish("the call that opened the connection", opener, openerDone, nil, false)

	// An answer that arrives late over one connection leaves the note of the next.
	late, lateDone := call(second)
	second.lost.Store(true)
	next, nextDone := call(third)
	finish("a late answer over the replaced connection", late, lateDone, nil, false)
	finish("the first result after it", next, nextDone, nil, true)
}

func TestNoteOfANewConnectionFollowsWhatTheServerSent(t *testing.T) {
	const blob = `{"type":"resource","resource":{"uri":"file:///a.zip","blob":"AA=="}}`
	for _, test := range []struct{ name, result, first, second string }{
		{"only structured content", `{"content":[],"structuredContent":{"total":3}}`, `{"total":3}` + "\n" + reconnectedNote, `{"total":3}`},
		{"a text", `{"content":[{"type":"text","text":"3 issues"}],"structuredContent":{"total":3}}`, "3 issues\n" + reconnectedNote, "3 issues"},
		{"a blob", `{"content":[` + blob + `],"structuredContent":{"total":3}}`,
			reconnectedNote + "\n\n[zero] this server also returned 1 resource block, which Zero cannot forward yet. Retrying cannot recover this payload.",
			"[zero] this server returned 1 resource block, which Zero cannot forward yet. Retrying cannot recover this payload."},
		{"nothing", `{"content":[]}`, reconnectedNote, "(empty MCP tool result)"},
	} {
		t.Run(test.name, func(t *testing.T) {
			lost := &losableClient{}
			lost.lost.Store(true)
			client := newReconnectingClient(context.Background(), lost, func(context.Context) (ToolClient, error) {
				return &wireClient{result: test.result}, nil
			})
			defer client.Close()
			tool := registryTool{client: client, server: Server{Name: "docs"}, remote: RemoteTool{Name: "read"}}
			for call, want := range []string{test.first, test.second} {
				if got := tool.Run(context.Background(), map[string]any{}); got.Output != want {
					t.Errorf("call %d: the model gets %q, want %q", call+1, got.Output, want)
				}
			}
		})
	}
}

// The process of a local server is tied to the context it was started with, so
// that must not be the context of the call that started it.
func TestReconnectStopsWithTheCallButOutlivesIt(t *testing.T) {
	first, second := &losableClient{}, &losableClient{}
	first.lost.Store(true)
	connecting, contexts := make(chan struct{}, 2), make(chan context.Context, 2)
	slow := true
	client := newReconnectingClient(context.Background(), first, func(ctx context.Context) (ToolClient, error) {
		contexts <- ctx
		if slow {
			slow = false
			connecting <- struct{}{}
			<-ctx.Done()
			return nil, ctx.Err()
		}
		return second, nil
	})
	defer client.Close()

	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() {
		_, err := client.CallTool(ctx, "x", nil)
		done <- err
	}()
	<-connecting
	cancel()
	select {
	case err := <-done:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("err = %v, want the cancellation", err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("a cancelled call kept waiting for the new connection")
	}
	<-contexts

	ctx, cancel = context.WithCancel(context.Background())
	if _, err := client.CallTool(ctx, "x", nil); err != nil {
		t.Fatal(err)
	}
	cancel()
	live := <-contexts
	select {
	case <-live.Done():
		t.Fatal("the connection ended together with the call that opened it")
	case <-time.After(50 * time.Millisecond):
	}
	if err := client.Close(); err != nil {
		t.Fatal(err)
	}
	if live.Err() == nil || second.closed.Load() != 1 {
		t.Fatal("closing left the new connection open")
	}
}

func TestCloseStopsAReconnectAndPreventsAnother(t *testing.T) {
	first := &losableClient{}
	first.lost.Store(true)
	connecting := make(chan struct{}, 1)
	var attempts atomic.Int32
	client := newReconnectingClient(context.Background(), first, func(ctx context.Context) (ToolClient, error) {
		attempts.Add(1)
		connecting <- struct{}{}
		<-ctx.Done()
		return nil, ctx.Err()
	})
	done := make(chan error, 1)
	go func() {
		_, err := client.CallTool(context.Background(), "x", nil)
		done <- err
	}()
	<-connecting
	closed := make(chan error, 1)
	go func() { closed <- client.Close() }()
	for name, result := range map[string]chan error{"the call": done, "Close": closed} {
		select {
		case err := <-result:
			if name == "the call" && !errors.Is(err, errMCPClientClosed) {
				t.Fatalf("the call ended with %v, want %v", err, errMCPClientClosed)
			}
		case <-time.After(10 * time.Second):
			t.Fatalf("%s kept waiting for the new connection", name)
		}
	}
	if _, err := client.CallTool(context.Background(), "x", nil); !errors.Is(err, errMCPClientClosed) {
		t.Fatalf("a call after Close = %v, want %v", err, errMCPClientClosed)
	}
	if got := attempts.Load(); got != 1 {
		t.Fatalf("opened %d connections, want none after Close", got-1)
	}
}
