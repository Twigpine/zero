package mcp

import (
	"context"
	"fmt"
	"sync"
	"sync/atomic"
)

const reconnectedNote = "[zero] The connection to this MCP server was lost earlier, so Zero opened a new one. " +
	"Anything the server kept in memory for the old connection may be gone."

// reconnectingClient keeps a server usable for the whole session. A local server
// can exit and an event stream can drop. Neither comes back by itself, so without
// this every later call fails. Here the next call opens a new connection first.
//
// It never sends a call twice: when the connection goes away during a call, the
// server may already have done the work.
type reconnectingClient struct {
	connect func(context.Context) (ToolClient, error)
	// session is the context a connection lives in. It outlasts any single call.
	session context.Context
	// closing ends when Close is called, which stops a connect in progress.
	closing context.Context
	stop    context.CancelFunc

	// turn guards the three fields below, and lets one call at a time reconnect.
	turn    turnLock
	current ToolClient
	release context.CancelFunc
	// unannounced is true until a result over current has told the model that
	// this connection replaced a lost one. Each connection has its own, so a
	// late answer over an old one cannot use it up.
	unannounced *atomic.Bool

	closeOnce sync.Once
	closeErr  error
}

func newReconnectingClient(session context.Context, current ToolClient, connect func(context.Context) (ToolClient, error)) *reconnectingClient {
	closing, stop := context.WithCancel(context.Background())
	return &reconnectingClient{
		connect: connect, session: session, closing: closing, stop: stop,
		current: current, release: func() {}, unannounced: new(atomic.Bool),
	}
}

// connectionLost reports whether a client can never answer again. A client that
// does not say so, like the one for plain HTTP, recovers by itself.
func connectionLost(client ToolClient) bool {
	reporter, ok := client.(interface{ connectionLost() bool })
	return ok && reporter.connectionLost()
}

func (client *Client) connectionLost() bool {
	client.dispatchMu.Lock()
	defer client.dispatchMu.Unlock()
	return client.readDone
}

func (client *remoteSSEClient) connectionLost() bool {
	client.mu.Lock()
	defer client.mu.Unlock()
	return client.streamErr != nil
}

// connected returns a client to send the next request with, opening a new
// connection first if the last one was lost. The flag is that connection's
// unannounced.
func (client *reconnectingClient) connected(ctx context.Context) (ToolClient, *atomic.Bool, error) {
	if err := client.turn.lock(ctx); err != nil {
		return nil, nil, err
	}
	defer client.turn.unlock()
	if client.closing.Err() != nil {
		return nil, nil, errMCPClientClosed
	}
	if !connectionLost(client.current) {
		return client.current, client.unannounced, nil
	}
	// Collects the process that exited and removes what was set up to run it.
	_ = client.current.Close()
	client.release()

	// The new connection belongs to the session. Ending this call, or closing the
	// client, only matters while the connection is still being made.
	live, release := context.WithCancel(client.session)
	callEnded := context.AfterFunc(ctx, release)
	closed := context.AfterFunc(client.closing, release)
	next, err := client.connect(live)
	callWasFine, stillOpen := callEnded(), closed()
	if err == nil && callWasFine && stillOpen {
		client.current, client.release, client.unannounced = next, release, new(atomic.Bool)
		client.unannounced.Store(true)
		return client.current, client.unannounced, nil
	}
	if err == nil {
		_ = next.Close()
	}
	release()
	client.release = func() {}
	switch {
	case !stillOpen:
		return nil, nil, errMCPClientClosed
	case ctx.Err() != nil:
		return nil, nil, ctx.Err()
	}
	return nil, nil, fmt.Errorf("the connection was lost and opening a new one failed: %w", err)
}

func (client *reconnectingClient) ListTools(ctx context.Context) ([]RemoteTool, error) {
	current, _, err := client.connected(ctx)
	if err != nil {
		return nil, err
	}
	return current.ListTools(ctx)
}

func (client *reconnectingClient) CallTool(ctx context.Context, name string, args map[string]any) (CallToolResult, error) {
	current, unannounced, err := client.connected(ctx)
	if err != nil {
		return CallToolResult{}, err
	}
	result, err := current.CallTool(ctx, name, args)
	if err != nil {
		if ctx.Err() == nil && client.closing.Err() == nil && connectionLost(current) {
			return CallToolResult{}, fmt.Errorf("the connection to the server was lost before it answered (%w). "+
				"The call may still have taken effect, so check before calling it again. The next call opens a new connection", err)
		}
		return CallToolResult{}, err
	}
	if unannounced.CompareAndSwap(true, false) {
		result.Content = append(result.Content, Content{Type: "text", Text: reconnectedNote})
	}
	return result, nil
}

func (client *reconnectingClient) Close() error {
	client.closeOnce.Do(func() {
		client.stop()
		_ = client.turn.lock(context.Background())
		defer client.turn.unlock()
		client.closeErr = client.current.Close()
		client.release()
	})
	return client.closeErr
}
