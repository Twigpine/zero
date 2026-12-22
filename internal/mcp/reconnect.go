package mcp

import (
	"context"
	"fmt"
	"sync"
)

const reconnectedNote = "[zero] The connection to this MCP server was lost earlier, so Zero opened a new one for this call. " +
	"Anything the server kept in memory for the old connection is gone."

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

	// turn guards current and release, and lets one call at a time reconnect.
	turn    turnLock
	current ToolClient
	release context.CancelFunc

	closeOnce sync.Once
	closeErr  error
}

func newReconnectingClient(session context.Context, current ToolClient, connect func(context.Context) (ToolClient, error)) *reconnectingClient {
	closing, stop := context.WithCancel(context.Background())
	return &reconnectingClient{
		connect: connect, session: session, closing: closing, stop: stop,
		current: current, release: func() {},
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

// connected returns a client to send the next request with, and whether it had
// to open a new connection for it.
func (client *reconnectingClient) connected(ctx context.Context) (ToolClient, bool, error) {
	if err := client.turn.lock(ctx); err != nil {
		return nil, false, err
	}
	defer client.turn.unlock()
	if client.closing.Err() != nil {
		return nil, false, errMCPClientClosed
	}
	if !connectionLost(client.current) {
		return client.current, false, nil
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
		client.current, client.release = next, release
		return next, true, nil
	}
	if err == nil {
		_ = next.Close()
	}
	release()
	client.release = func() {}
	switch {
	case !stillOpen:
		return nil, false, errMCPClientClosed
	case ctx.Err() != nil:
		return nil, false, ctx.Err()
	}
	return nil, false, fmt.Errorf("the connection was lost and opening a new one failed: %w", err)
}

func (client *reconnectingClient) ListTools(ctx context.Context) ([]RemoteTool, error) {
	current, _, err := client.connected(ctx)
	if err != nil {
		return nil, err
	}
	return current.ListTools(ctx)
}

func (client *reconnectingClient) CallTool(ctx context.Context, name string, args map[string]any) (CallToolResult, error) {
	current, reconnected, err := client.connected(ctx)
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
	if reconnected {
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
