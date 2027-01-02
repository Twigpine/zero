package mcp

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Twigpine/zero/internal/aimlapi"
	"github.com/Twigpine/zero/internal/tools"
)

// sessionServer is a streamable HTTP MCP server that keeps sessions in memory,
// so restart makes it refuse every session it gave out before.
type sessionServer struct {
	*httptest.Server
	mu sync.Mutex
	// refuse writes the answer for a session the server does not know.
	refuse func(http.ResponseWriter)
	// brokenInits is how many initialize requests fail before one works.
	brokenInits int
	started     int
	session     string
	inits       int
	initHeaders []string
	ready       bool
	calls       int
}

func newSessionServer(t *testing.T) *sessionServer {
	t.Helper()
	server := &sessionServer{refuse: func(w http.ResponseWriter) { http.Error(w, "session not found", http.StatusNotFound) }}
	server.Server = httptest.NewServer(http.HandlerFunc(server.handle))
	t.Cleanup(server.Close)
	return server
}

func (s *sessionServer) restart() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.session, s.ready = "", false
}

func (s *sessionServer) handle(w http.ResponseWriter, r *http.Request) {
	s.mu.Lock()
	defer s.mu.Unlock()
	var message rpcMessage
	if err := json.NewDecoder(r.Body).Decode(&message); err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	reply := func(result string) {
		w.Header().Set("Content-Type", "application/json")
		id, _ := json.Marshal(message.ID)
		fmt.Fprintf(w, `{"jsonrpc":"2.0","id":%s,"result":%s}`, id, result)
	}
	named := r.Header.Get("Mcp-Session-Id")
	if message.Method == "initialize" {
		s.inits++
		s.initHeaders = append(s.initHeaders, named)
		if s.brokenInits > 0 {
			s.brokenInits--
			http.Error(w, "starting up", http.StatusServiceUnavailable)
			return
		}
		s.started++
		s.session, s.ready = fmt.Sprintf("session-%d", s.started), false
		w.Header().Set("Mcp-Session-Id", s.session)
		reply(`{"protocolVersion":"2024-11-05","capabilities":{},"serverInfo":{"name":"fake","version":"1"}}`)
		return
	}
	if named != s.session || named == "" {
		s.refuse(w)
		return
	}
	if message.Method == "notifications/initialized" {
		s.ready = true
		w.WriteHeader(http.StatusAccepted)
		return
	}
	if !s.ready {
		http.Error(w, "session used before it was initialized", http.StatusConflict)
		return
	}
	s.calls++
	reply(`{"content":[{"type":"text","text":"pong"}]}`)
}

func (s *sessionServer) connect(t *testing.T) ToolClient {
	t.Helper()
	client, err := Connect(context.Background(), Server{Name: "fake", Type: ServerTypeHTTP, URL: s.URL})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = client.Close() })
	return client
}

func TestHTTPClientOpensANewSessionAfterAServerRestart(t *testing.T) {
	for name, refuse := range map[string]func(http.ResponseWriter){
		"404": func(w http.ResponseWriter) { http.Error(w, "session not found", http.StatusNotFound) },
		"400 naming the session": func(w http.ResponseWriter) {
			http.Error(w, `{"error":{"message":"Bad Request: No valid session ID provided"}}`, http.StatusBadRequest)
		},
	} {
		t.Run(name, func(t *testing.T) {
			server := newSessionServer(t)
			server.refuse = refuse
			client := server.connect(t)
			for restart := range 2 {
				server.restart()
				for call := range 3 {
					result, err := client.CallTool(context.Background(), "ping", nil)
					if err != nil {
						t.Fatalf("restart %d, call %d: %v", restart+1, call+1, err)
					}
					if got := TextContent(result.Content); got != "pong" {
						t.Fatalf("result = %q, want pong", got)
					}
				}
			}
			if server.calls != 6 {
				t.Fatalf("the server ran %d calls, want 6: a call must not run twice", server.calls)
			}
			if server.inits != 3 {
				t.Fatalf("initialize requests = %d, want 3: the first and one for each restart", server.inits)
			}
			for _, named := range server.initHeaders {
				if named != "" {
					t.Fatalf("an initialize request named session %q, want none", named)
				}
			}
		})
	}
}

type handlerTransport http.HandlerFunc

func (handle handlerTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	recorder := httptest.NewRecorder()
	handle(recorder, r)
	response := recorder.Result()
	response.Request = r
	return response, nil
}

// The server's text stays out of errors when the request carried the AI/ML API
// key, but it still has to be recognised as a refused session.
func TestHTTPClientOpensANewSessionWhenTheAnswerIsLeftOut(t *testing.T) {
	isolateAIMLAPIKeyLookup(t, "aiml-secret")
	fake := &sessionServer{refuse: func(w http.ResponseWriter) {
		http.Error(w, "No valid session ID provided for aiml-secret", http.StatusBadRequest)
	}}
	server := aimlapiTestServer("aimlapi", aimlapi.MCPServerURL)
	client := &networkClient{server: server, client: mcpHTTPClient(server, handlerTransport(fake.handle)), nextID: 1}
	if err := client.initialize(context.Background()); err != nil {
		t.Fatal(err)
	}

	fake.restart()
	// Refuse both proposals in the first renewal's bounded negotiation.
	fake.brokenInits = 2
	_, err := client.CallTool(context.Background(), "ping", nil)
	if err == nil || !strings.Contains(err.Error(), "response body omitted") {
		t.Fatalf("err = %v, want the refusal without the server's text", err)
	}
	if strings.Contains(err.Error(), "aiml-secret") || strings.Contains(err.Error(), "No valid session") {
		t.Fatalf("the error quotes the server: %v", err)
	}
	if _, err := client.CallTool(context.Background(), "ping", nil); err != nil {
		t.Fatalf("the call did not recover: %v", err)
	}
	if fake.inits != 4 || fake.calls != 1 {
		t.Fatalf("initialize requests = %d, calls = %d, want 4 and 1", fake.inits, fake.calls)
	}
}

// A server that is still starting up refuses the new session. The call fails,
// and the next one has to try again instead of going out without a session.
func TestHTTPClientRetriesTheNewSessionOnTheNextCall(t *testing.T) {
	server := newSessionServer(t)
	client := server.connect(t)
	server.restart()
	// Refuse both proposals so this tests a failed renewal, not a successful fallback.
	server.brokenInits = 2
	_, err := client.CallTool(context.Background(), "ping", nil)
	if err == nil || !strings.Contains(err.Error(), "session not found") || !strings.Contains(err.Error(), "starting up") {
		t.Fatalf("err = %v, want the refusal and why the new session failed", err)
	}
	if _, err := client.CallTool(context.Background(), "ping", nil); err != nil {
		t.Fatalf("the next call must open a new session, got %v", err)
	}
}

// Each of these is refused for a reason a new session does not change.
func TestHTTPClientKeepsTheSessionOnOtherErrors(t *testing.T) {
	for name, refuse := range map[string]func(http.ResponseWriter){
		"400 about something else": func(w http.ResponseWriter) { http.Error(w, "session_name must be a string", http.StatusBadRequest) },
		"400 about an argument": func(w http.ResponseWriter) {
			http.Error(w, "Invalid tool arguments: session id must be an integer", http.StatusBadRequest)
		},
		"500": func(w http.ResponseWriter) { http.Error(w, "session store crashed", http.StatusInternalServerError) },
	} {
		t.Run(name, func(t *testing.T) {
			server := newSessionServer(t)
			client := server.connect(t)
			server.restart()
			server.refuse = refuse
			if _, err := client.CallTool(context.Background(), "ping", nil); err == nil {
				t.Fatal("expected the server's error")
			}
			if server.inits != 1 {
				t.Fatalf("initialize requests = %d, want 1", server.inits)
			}
		})
	}
}

// A server that gives out no session has none to lose: its 404 is just a 404.
func TestHTTPClientWithoutASessionReportsA404(t *testing.T) {
	inits := 0
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var message rpcMessage
		_ = json.NewDecoder(r.Body).Decode(&message)
		switch message.Method {
		case "initialize":
			inits++
			fmt.Fprint(w, `{"jsonrpc":"2.0","id":1,"result":{"protocolVersion":"2024-11-05"}}`)
		case "notifications/initialized":
			w.WriteHeader(http.StatusAccepted)
		default:
			http.NotFound(w, r)
		}
	}))
	defer server.Close()
	client, err := Connect(context.Background(), Server{Name: "fake", Type: ServerTypeHTTP, URL: server.URL})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := client.CallTool(context.Background(), "ping", nil); err == nil || !strings.Contains(err.Error(), "HTTP 404") {
		t.Fatalf("err = %v, want the 404", err)
	}
	if inits != 1 {
		t.Fatalf("initialize requests = %d, want 1", inits)
	}
}

func TestHTTPClientConcurrentCallsShareOneNewSession(t *testing.T) {
	server := newSessionServer(t)
	client := server.connect(t)
	server.restart()
	const callers = 8
	errs := make(chan error, callers)
	for range callers {
		go func() {
			_, err := client.CallTool(context.Background(), "ping", nil)
			errs <- err
		}()
	}
	for range callers {
		if err := <-errs; err != nil {
			t.Error(err)
		}
	}
	if server.inits != 2 || server.calls != callers {
		t.Fatalf("initialize requests = %d, calls = %d, want 2 and %d", server.inits, server.calls, callers)
	}
}

// A call that slips out between the two messages that open a session is refused
// by strict servers, so calls wait until the new session is complete.
func TestHTTPClientHoldsCallsWhileTheSessionIsReplaced(t *testing.T) {
	client := newSessionServer(t).connect(t)
	replacing := &client.(*networkClient).turn
	if err := replacing.lock(context.Background()); err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() {
		_, err := client.CallTool(context.Background(), "ping", nil)
		done <- err
	}()
	select {
	case err := <-done:
		replacing.unlock()
		t.Fatalf("the call went out while the session was being replaced (err = %v)", err)
	case <-time.After(100 * time.Millisecond):
	}
	replacing.unlock()
	if err := <-done; err != nil {
		t.Fatal(err)
	}
}

// Calls to one server go out one at a time. Stopping a call that is waiting for
// its turn must not take as long as the call in front of it.
func TestHTTPClientCancelledCallDoesNotWaitForTheOneInFront(t *testing.T) {
	inFront, release := make(chan struct{}), make(chan struct{})
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var message rpcMessage
		_ = json.NewDecoder(r.Body).Decode(&message)
		if message.Method == "notifications/initialized" {
			w.WriteHeader(http.StatusAccepted)
			return
		}
		if message.Method == "tools/call" {
			close(inFront)
			<-release
		}
		id, _ := json.Marshal(message.ID)
		fmt.Fprintf(w, `{"jsonrpc":"2.0","id":%s,"result":{}}`, id)
	}))
	defer server.Close()
	client, err := Connect(context.Background(), Server{Name: "fake", Type: ServerTypeHTTP, URL: server.URL})
	if err != nil {
		t.Fatal(err)
	}
	first := make(chan error, 1)
	go func() {
		_, err := client.CallTool(context.Background(), "slow", nil)
		first <- err
	}()
	<-inFront

	ctx, cancel := context.WithCancel(context.Background())
	waiting := make(chan error, 1)
	go func() {
		_, err := client.CallTool(ctx, "ping", nil)
		waiting <- err
	}()
	time.Sleep(50 * time.Millisecond) // let it reach the lock
	cancel()
	select {
	case err := <-waiting:
		if !errors.Is(err, context.Canceled) {
			t.Errorf("err = %v, want the cancellation", err)
		}
	case <-time.After(10 * time.Second):
		t.Error("the cancelled call is still waiting for the one in front of it")
	}
	close(release)
	if err := <-first; err != nil {
		t.Fatal(err)
	}
}

// silentClient never answers a tool call.
type silentClient struct{ ToolClient }

func (silentClient) CallTool(ctx context.Context, _ string, _ map[string]any) (CallToolResult, error) {
	<-ctx.Done()
	return CallToolResult{}, fmt.Errorf("call MCP server: %w", ctx.Err())
}

func TestToolCallGivesUpOnASilentServer(t *testing.T) {
	tool := registryTool{client: silentClient{}, server: Server{Name: "slow", ToolTimeout: 20 * time.Millisecond}, remote: RemoteTool{Name: "wait"}}
	done := make(chan tools.Result, 1)
	go func() { done <- tool.Run(context.Background(), nil) }()
	select {
	case result := <-done:
		if result.Status != tools.StatusError {
			t.Fatalf("status = %v, want an error", result.Status)
		}
		for _, want := range []string{"slow/wait", "no answer within 20ms", "may still take effect", "toolTimeoutSeconds"} {
			if !strings.Contains(result.Output, want) {
				t.Errorf("output does not mention %q: %s", want, result.Output)
			}
		}
	case <-time.After(20 * time.Second):
		t.Fatal("the tool call did not end at its time limit")
	}
}

// The limit has to apply without any configuration.
func TestToolCallHasALimitByDefault(t *testing.T) {
	var deadline time.Time
	var limited bool
	client := deadlineClient{observe: func(ctx context.Context) { deadline, limited = ctx.Deadline() }}
	before := time.Now()
	registryTool{client: client, server: Server{Name: "a"}, remote: RemoteTool{Name: "b"}}.Run(context.Background(), nil)
	if !limited {
		t.Fatal("a tool call without a configured limit has no deadline")
	}
	if got := deadline.Sub(before).Round(time.Minute); got != 5*time.Minute {
		t.Fatalf("default limit = %v, want 5m", got)
	}
}

type deadlineClient struct {
	ToolClient
	observe func(context.Context)
}

func (c deadlineClient) CallTool(ctx context.Context, _ string, _ map[string]any) (CallToolResult, error) {
	c.observe(ctx)
	return CallToolResult{}, nil
}

// Stopping the run is not a slow server, so it must not suggest a longer limit.
func TestCancelledToolCallIsNotReportedAsATimeout(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	result := registryTool{client: silentClient{}, server: Server{Name: "slow"}, remote: RemoteTool{Name: "wait"}}.Run(ctx, nil)
	if !strings.Contains(result.Output, "context canceled") || strings.Contains(result.Output, "toolTimeoutSeconds") {
		t.Fatalf("output = %q, want the cancellation", result.Output)
	}
}
