package mcp

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"net/http"
	"os"
	"os/exec"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/Twigpine/zero/internal/execution"
	"github.com/Twigpine/zero/internal/imageinput"
	"github.com/Twigpine/zero/internal/redaction"
	"github.com/Twigpine/zero/internal/sandbox"
	"github.com/Twigpine/zero/internal/zeroruntime"
)

type RemoteTool struct {
	Name        string         `json:"name"`
	Description string         `json:"description,omitempty"`
	InputSchema map[string]any `json:"inputSchema,omitempty"`
}

type Content struct {
	Type string `json:"type"`
	Text string `json:"text,omitempty"`
	// MimeType names what a non-text block holds. Additive and omitempty, so
	// servers that never send it decode exactly as before. Image blocks with
	// valid data are forwarded on Result.Images; MimeType is what lets a
	// remaining dropped block (audio, blob, failed decode) be described
	// instead of vanishing (#823).
	MimeType string `json:"mimeType,omitempty"`
	// Data is the MCP image block's base64 payload. Additive and omitempty so a
	// result that never sent it still unmarshals. Decoded only for type
	// "image"; other types leave it unread.
	Data string `json:"data,omitempty"`
	// URI and Name belong to a "resource_link" block, Resource to a "resource"
	// block. blockText decodes them, so that a value of an unexpected type costs
	// one block and not the whole result.
	URI      json.RawMessage `json:"uri,omitempty"`
	Name     json.RawMessage `json:"name,omitempty"`
	Resource json.RawMessage `json:"resource,omitempty"`
}

type CallToolResult struct {
	Content           []Content       `json:"content"`
	StructuredContent json.RawMessage `json:"structuredContent,omitempty"`
	IsError           bool            `json:"isError,omitempty"`
	// note is a text of Zero itself, shown after what the server sent.
	note string
}

type ToolClient interface {
	ListTools(context.Context) ([]RemoteTool, error)
	CallTool(context.Context, string, map[string]any) (CallToolResult, error)
	Close() error
}

// startupDisclosureError carries a launch disclosure out through a failure.
//
// A launched process is a fact about the past: once Start has succeeded the
// disclosure is true whatever the handshake does next. The client is the only
// thing that holds it, and the failure paths close and discard the client, so
// without this the fact dies with the connection it was attached to.
type startupDisclosureError struct {
	err     error
	notices []string
}

func (e *startupDisclosureError) Error() string { return e.err.Error() }
func (e *startupDisclosureError) Unwrap() error { return e.err }

// startupNoticesFromError recovers a launch disclosure from a failed connect.
func startupNoticesFromError(err error) []string {
	var disclosure *startupDisclosureError
	if errors.As(err, &disclosure) {
		return disclosure.notices
	}
	return nil
}

// startupDisclosing is the optional interface a client implements when its
// LAUNCH carried a least-privilege disclosure. A network server launches no
// local process, so it does not implement this and reports nothing, which is the
// correct answer rather than an empty one.
type startupDisclosing interface {
	StartupNotices() []string
}

// StartupNotices reports the disclosures that applied to this server's launch.
//
// GATED ON THE SAME DECISION AS EVERY OTHER CARRIER. connectAndList reads this on
// the success path and hands the result straight to the disclosure sources, so
// for a while a successfully connected wrapped server disclosed on the strength
// of cmd.Start returning: the HELPER starting, which is the one thing the report
// exists because it does not prove. It happened to be right, since a completed
// handshake does imply the child ran, but by coincidence rather than by rule, and
// the failure path next to it was already asking the adapter.
func (client *Client) StartupNotices() []string {
	if client == nil || len(client.startupNotices) == 0 {
		return nil
	}
	if client.launched != nil && !client.launched() {
		return nil
	}
	return append([]string(nil), client.startupNotices...)
}

type Client struct {
	server  Server
	cmd     *exec.Cmd
	stdin   io.WriteCloser
	reader  *messageReader
	writer  *messageWriter
	closeMu sync.Mutex
	idMu    sync.Mutex
	nextID  int
	cleanup func()
	// startupNotices are the least-privilege disclosures that applied to THIS
	// server's launch.
	//
	// THE FACT DESCRIBES STARTUP, SO IT CANNOT BE RECOVERED FROM A TOOL RESULT.
	// A stdio server prepared under the weakened token runs for the whole session,
	// and connectStdio used to keep only the command and its cleanup, so nothing
	// downstream could tell the operator that the process serving these tools had
	// reduced write confinement. Kept typed here and rendered exactly once at
	// registration rather than pasted onto every later tool result.
	startupNotices []string
	// launched is the launch decision this server's disclosures are gated on, nil
	// for a plan whose started process IS the server and where there is nothing to
	// decide. See internal/execution/child_launch.go.
	launched func() bool

	writeMu          sync.Mutex
	writeQueue       chan writeOp
	writeClosed      bool
	writeSenders     sync.WaitGroup
	writerStop       chan struct{}
	writerDone       chan struct{}
	courtesyOverflow []writeOp

	// dispatchMu guards the response-dispatch state shared with the single
	// reader goroutine. It is never held across a blocking read or write.
	dispatchMu sync.Mutex
	readerOnce sync.Once
	pending    map[int]chan dispatchResult
	readErr    error
	readDone   bool
}

type writeOp struct {
	ctx     context.Context
	message rpcMessage
	done    chan error
}

const writeQueueCapacity = 32
const courtesyOverflowCap = writeQueueCapacity

var errMCPClientClosed = errors.New("MCP client closed")

// dispatchResult carries one matched JSON-RPC response (or a terminal reader
// error) to a waiting caller.
type dispatchResult struct {
	message rpcMessage
	err     error
}

const stdioCloseWaitTimeout = 500 * time.Millisecond

const (
	// initializeTimeout bounds the MCP handshake so a non-responsive peer fails
	// fast instead of hanging startup.
	initializeTimeout = 30 * time.Second
)

func Connect(ctx context.Context, server Server) (ToolClient, error) {
	return ConnectWithOptions(ctx, server, ConnectOptions{})
}

type ConnectOptions struct {
	Execution     *execution.Runner
	WorkspaceRoot string
}

func ConnectWithOptions(ctx context.Context, server Server, options ConnectOptions) (ToolClient, error) {
	switch server.Type {
	case ServerTypeStdio:
		return connectStdio(ctx, server, options)
	case ServerTypeHTTP:
		return connectNetwork(ctx, server)
	case ServerTypeSSE:
		return connectRemoteSSE(ctx, server)
	default:
		return nil, fmt.Errorf("unsupported MCP transport %q for server %s", server.Type, server.Name)
	}
}

// maxStderrCapture bounds how much of an MCP server's stderr is retained. The
// buffer is only read when initialize fails (early in the process life), so a
// modest head is plenty; this stops a long-lived, chatty server from growing the
// buffer without bound for the whole process lifetime.
const maxStderrCapture = 64 * 1024

// boundedBuffer is a concurrency-safe io.Writer that retains at most cap bytes
// (the earliest ones) and silently discards the rest, so attaching it as
// cmd.Stderr can never leak unbounded memory. os/exec writes to it from its own
// copy goroutine, hence the mutex.
type boundedBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
	cap int
}

func (b *boundedBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if remaining := b.cap - b.buf.Len(); remaining > 0 {
		if len(p) > remaining {
			b.buf.Write(p[:remaining])
		} else {
			b.buf.Write(p)
		}
	}
	// Report the full length so the writer never sees a short write.
	return len(p), nil
}

func (b *boundedBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

func connectStdio(ctx context.Context, server Server, options ConnectOptions) (*Client, error) {
	var cmd *exec.Cmd
	var cleanup func()
	var plannedEnforcement execution.Enforcement
	// Retained from the prepared plan rather than dropped: for a wrapped plan the
	// adapter, not cmd.Start, owns whether the requested server process exists.
	var launchTracker *execution.ChildLaunchTracker
	var ownedLaunch bool
	cleanupTransferred := false
	defer func() {
		if cleanup != nil && !cleanupTransferred {
			cleanup()
		}
	}()
	if options.Execution != nil {
		workspaceRoot := strings.TrimSpace(options.WorkspaceRoot)
		if workspaceRoot == "" {
			return nil, fmt.Errorf("start MCP server %s: execution workspace root is required", server.Name)
		}
		prepared, err := options.Execution.Prepare(ctx, execution.Request{
			Origin:           execution.OriginMCPServer,
			Mode:             execution.ModeDurable,
			Command:          execution.Command{Name: server.Command, Args: append([]string(nil), server.Args...), Env: mergeProcessEnv(server.Env), ConfiguredEnv: envList(server.Env)},
			WorkingDirectory: workspaceRoot,
			WorkspaceRoots:   []string{workspaceRoot},
			Approval:         execution.ApprovalContext{PolicyVersion: execution.PolicyVersion},
		})
		if err != nil {
			return nil, fmt.Errorf("start MCP server %s: %w", server.Name, err)
		}
		cmd = prepared.Command
		plannedEnforcement = prepared.Enforcement
		ownedLaunch = prepared.ChildLaunchOwnedByAdapter
		// The tracker's cleanup, not the plan's: it settles the launch decision
		// before the report file it was read from is deleted.
		launchTracker, cleanup = execution.NewChildLaunchTracker(prepared)
	} else {
		cmd = exec.CommandContext(ctx, server.Command, server.Args...)
		cmd.Env = mergeProcessEnv(server.Env)
	}
	stdin, err := cmd.StdinPipe()
	if err != nil {
		return nil, fmt.Errorf("open MCP stdin for %s: %w", server.Name, err)
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return nil, fmt.Errorf("open MCP stdout for %s: %w", server.Name, err)
	}
	stderr := &boundedBuffer{cap: maxStderrCapture}
	cmd.Stderr = stderr
	if err := cmd.Start(); err != nil {
		return nil, fmt.Errorf("start MCP server %s: %w", server.Name, err)
	}

	// PUBLISHED AT START, not at return. Registration abandons a server that
	// exceeds the connect timeout, and everything below this line (initialize, and
	// tools/list above it in the caller) can hang past that. Announcing the launch
	// here is what lets an abandoned attempt still disclose the confinement its
	// process ran under.
	//
	// EXCEPT WHEN START IS NOT THE LAUNCH. For a wrapped plan the process started
	// above is the sandbox helper, which creates the MCP server only after marker,
	// ACL, network, SID and token setup, any of which can fail leaving no server at
	// all. Publishing here would make the durable delivery machinery reliably
	// announce a confinement nothing ever ran under. Those plans publish from
	// publishAdapterLaunch below, once the adapter has stated the fact.
	if !ownedLaunch {
		publishLaunch(ctx, plannedEnforcement.Notices)
	}
	// ONE ANSWER, AND IT IS ONLY CACHED ONCE IT CANNOT CHANGE.
	//
	// The adapter's report is a file the plan's cleanup deletes, so a decision made
	// after cleanup used to read an absent report and answer "no child" about a
	// server that really did run. Memoizing the first read fixed that ordering and
	// introduced another: the read can land while the adapter has created the child
	// and not yet recorded it, and "not yet" got frozen as "never".
	//
	// ChildLaunchTracker holds the three states apart. It caches a launch, never an
	// absence, until the adapter is terminal, and it settles from cleanup with the
	// report still on disk. See internal/execution/child_launch.go.
	//
	// It also gives the success, late and failed paths the same input. The failure
	// path used to carry client.StartupNotices() unconditionally while the sink was
	// gated on the adapter, which is two competing definitions of applied
	// enforcement: an operator was told a server ran without write confinement when
	// only the sandbox helper ran and the requested server never existed.
	launchedOnce := func() bool {
		if !ownedLaunch {
			return true
		}
		return launchTracker.Launched()
	}
	// publishAdapterLaunch announces a wrapped plan's launch, but only if the
	// adapter confirms the requested child was created. Called on both ways this
	// attempt can end, which is also where an attempt abandoned at the connect
	// timeout eventually arrives, so a late disclosure is still delivered once.
	publishAdapterLaunch := func() {
		if !ownedLaunch || !launchedOnce() {
			return
		}
		publishLaunch(ctx, plannedEnforcement.Notices)
	}

	stray, ok := ctx.Value(strayLineContextKey{}).(*strayLine)
	if !ok {
		stray = &strayLine{}
	}
	reader := newMessageReader(stdout)
	reader.stray = stray
	client := &Client{
		server:  server,
		cmd:     cmd,
		stdin:   stdin,
		reader:  reader,
		writer:  newMessageWriter(stdin),
		nextID:  1,
		cleanup: cleanup,
		// Recorded only now, AFTER Start returned. Everything above returns early,
		// so a prepare failure or an executable that could not be launched records
		// nothing: same launch-state rule hooks and plugins use, expressed by where
		// this assignment sits rather than by another outcome-kind switch.
		startupNotices: append([]string(nil), plannedEnforcement.Notices...),
		launched:       launchedOnce,
	}
	cleanupTransferred = true
	if err := client.initialize(ctx); err != nil {
		// THE LAUNCH ALREADY HAPPENED, so the fact has to leave through the error.
		// Start succeeded above, which means the process ran under the planned token
		// and may have done filesystem work before the handshake failed. Returning a
		// bare error discards the client, and with it the only carrier the notices
		// had, so the operator was told the server was unavailable and not that it
		// had already run without the write jail.
		// AFTER Close, which waits out the adapter and then settles the decision
		// with the report still on disk. Asking first would ask an adapter that may
		// be between creating the child and recording it, and read "not yet" as
		// "never": the connect timeout ends the attempt here while the helper is
		// still working.
		_ = client.Close()
		launched := launchedOnce()
		publishAdapterLaunch()
		err = stray.explain(err)
		message := strings.TrimSpace(stderr.String())
		failure := fmt.Errorf("initialize MCP server %s: %w", server.Name, err)
		if message != "" {
			failure = fmt.Errorf("initialize MCP server %s: %w: %s", server.Name, err, message)
		}
		// Same decision as the sink above. For a wrapped plan whose helper started
		// and then failed before creating the requested server, there is nothing to
		// disclose: no server ran, confined or otherwise.
		var carried []string
		if launched {
			carried = client.StartupNotices()
		}
		return nil, &startupDisclosureError{err: failure, notices: carried}
	}
	// THE HANDSHAKE IS THE OBSERVATION. A wrapped plan's adapter speaks no MCP and
	// creates the child suspended, so a well-formed initialize response can only
	// have come from the requested server, already running. That is terminal
	// evidence and does not depend on the report having been read yet, which is
	// what keeps a long-lived session from having to wait for an adapter that will
	// not exit until the session ends.
	launchTracker.Confirm()
	publishAdapterLaunch()
	return client, nil
}

// initialize performs the MCP handshake under a bounded timeout so a
// non-responsive peer fails fast instead of hanging startup.
func (client *Client) initialize(ctx context.Context) error {
	initCtx, cancel := context.WithTimeout(ctx, initializeTimeout)
	defer cancel()

	var result struct {
		ProtocolVersion string `json:"protocolVersion"`
	}
	if err := client.request(initCtx, "initialize", map[string]any{
		"protocolVersion": "2024-11-05",
		"capabilities":    map[string]any{},
		"clientInfo": map[string]any{
			"name":    "zero",
			"version": "dev",
		},
	}, &result); err != nil {
		return err
	}
	return client.notify("notifications/initialized", map[string]any{})
}

func (client *Client) ListTools(ctx context.Context) ([]RemoteTool, error) {
	var result struct {
		Tools []RemoteTool `json:"tools"`
	}
	if err := client.request(ctx, "tools/list", map[string]any{}, &result); err != nil {
		return nil, err
	}
	return result.Tools, nil
}

func (client *Client) CallTool(ctx context.Context, name string, args map[string]any) (CallToolResult, error) {
	var result CallToolResult
	if err := client.request(ctx, "tools/call", map[string]any{
		"name":      name,
		"arguments": args,
	}, &result); err != nil {
		return CallToolResult{}, err
	}
	return result, nil
}

func (client *Client) Close() error {
	client.closeMu.Lock()
	defer client.closeMu.Unlock()

	// Fail any callers still waiting on a response. The blocking read in the
	// reader goroutine is released below when stdin closes and the process
	// exits (or is killed), EOFing stdout.
	client.failAll(errMCPClientClosed)
	client.beginWriterShutdown()

	var err error
	stdin := client.stdin
	cmd := client.cmd
	client.stdin = nil
	client.cmd = nil

	if stdin != nil {
		err = stdin.Close()
	}
	if cmd != nil && cmd.Process != nil {
		waitErr := waitOrKill(cmd.Wait, cmd.Process.Kill, stdioCloseWaitTimeout)
		if err == nil {
			err = waitErr
		}
	}
	if client.cleanup != nil {
		client.cleanup()
		client.cleanup = nil
	}
	client.finishWriterShutdown()
	return err
}

// waitOrKill waits for a process to exit and kills it after timeout. It returns
// how the process ended, or nil if the kill ended it.
//
// A failed kill is not an error of its own. wait has returned by then, so the
// process is gone, and a process that exits just as the timeout fires makes the
// kill fail: Windows reports "Access is denied" until the exit is collected.
func waitOrKill(wait, kill func() error, timeout time.Duration) error {
	done := make(chan error, 1)
	go func() {
		done <- wait()
	}()

	select {
	case err := <-done:
		return err
	case <-time.After(timeout):
	}
	killed := kill() == nil
	if err := <-done; !killed {
		return err
	}
	return nil
}

func (client *Client) request(ctx context.Context, method string, params any, target any) error {
	if err := ctx.Err(); err != nil {
		return err
	}

	client.ensureReader()

	rawParams, err := json.Marshal(params)
	if err != nil {
		return err
	}

	// Allocate an id and register a response channel. ID allocation and dispatch
	// registrations are fast non-blocking operations. Message transmission is
	// handled via writeMessage so a caller with a canceled context can stop
	// waiting even when the peer is not draining its input.
	client.idMu.Lock()
	id := client.nextID
	client.nextID++
	client.idMu.Unlock()

	responses := make(chan dispatchResult, 1)
	client.dispatchMu.Lock()
	if client.readDone {
		readErr := client.readErr
		client.dispatchMu.Unlock()
		if readErr != nil {
			return readErr
		}
		return fmt.Errorf("MCP %s failed: connection closed", method)
	}
	client.pending[id] = responses
	client.dispatchMu.Unlock()

	if err := client.writeMessage(ctx, rpcMessage{
		ID:     id,
		Method: method,
		Params: rawParams,
	}); err != nil {
		client.removePending(id)
		return err
	}

	select {
	case <-ctx.Done():
		client.removePending(id)
		return ctx.Err()
	case result := <-responses:
		if result.err != nil {
			return result.err
		}
		message := result.message
		if message.Error != nil {
			return fmt.Errorf("MCP %s failed: %s", method, message.Error.Message)
		}
		if target != nil && len(message.Result) > 0 {
			if err := json.Unmarshal(message.Result, target); err != nil {
				return fmt.Errorf("decode MCP %s result: %w", method, err)
			}
		}
		return nil
	}
}

func (client *Client) startWriter() error {
	client.writeMu.Lock()
	defer client.writeMu.Unlock()
	if client.writeClosed {
		return errMCPClientClosed
	}
	if client.writeQueue != nil {
		return nil
	}
	queue := make(chan writeOp, writeQueueCapacity)
	client.writeQueue = queue
	client.writerStop = make(chan struct{})
	client.writerDone = make(chan struct{})
	go client.writeLoop(queue)
	return nil
}

func (client *Client) writerStopped() bool {
	if client.writerStop == nil {
		return false
	}
	select {
	case <-client.writerStop:
		return true
	default:
		return false
	}
}

func (client *Client) beginWriterShutdown() {
	client.writeMu.Lock()
	defer client.writeMu.Unlock()
	if client.writeClosed {
		return
	}
	client.writeClosed = true
	if client.writerStop != nil {
		close(client.writerStop)
	}
	for _, op := range client.courtesyOverflow {
		if op.done != nil {
			op.done <- errMCPClientClosed
		}
	}
	client.courtesyOverflow = nil
}

func (client *Client) finishWriterShutdown() {
	client.writeMu.Lock()
	queue := client.writeQueue
	done := client.writerDone
	client.writeQueue = nil
	client.writeMu.Unlock()
	if queue == nil {
		return
	}
	client.writeSenders.Wait()
	close(queue)
	if done != nil {
		<-done
	}
}

func (client *Client) writeLoop(queue <-chan writeOp) {
	defer close(client.writerDone)
	if queue == nil {
		return
	}
	for op := range queue {
		if client.writerStopped() {
			if op.done != nil {
				op.done <- errMCPClientClosed
			}
			continue
		}
		if op.ctx != nil {
			select {
			case <-op.ctx.Done():
				if op.done != nil {
					op.done <- op.ctx.Err()
				}
				continue
			default:
			}
		}
		err := client.writer.write(op.message)
		if op.done != nil {
			op.done <- err
		}
		client.drainCourtesyOverflow()
	}
}

func (client *Client) drainCourtesyOverflow() {
	client.writeMu.Lock()
	defer client.writeMu.Unlock()
	if client.writeClosed || client.writeQueue == nil {
		client.courtesyOverflow = nil
		return
	}
	for len(client.courtesyOverflow) > 0 {
		select {
		case client.writeQueue <- client.courtesyOverflow[0]:
			client.courtesyOverflow = client.courtesyOverflow[1:]
		default:
			return
		}
	}
}

func (client *Client) enqueueCourtesy(message rpcMessage) {
	if err := client.startWriter(); err != nil {
		return
	}
	op := writeOp{message: message}
	client.writeMu.Lock()
	defer client.writeMu.Unlock()
	if client.writeClosed || client.writeQueue == nil {
		return
	}
	select {
	case client.writeQueue <- op:
	default:
		if len(client.courtesyOverflow) >= courtesyOverflowCap {
			return
		}
		client.courtesyOverflow = append(client.courtesyOverflow, op)
	}
}

func (client *Client) writeMessage(ctx context.Context, message rpcMessage) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if err := client.startWriter(); err != nil {
		return err
	}
	done := make(chan error, 1)
	op := writeOp{ctx: ctx, message: message, done: done}

	client.writeMu.Lock()
	if client.writeClosed {
		client.writeMu.Unlock()
		return errMCPClientClosed
	}
	stop := client.writerStop
	queue := client.writeQueue
	client.writeSenders.Add(1)
	client.writeMu.Unlock()

	select {
	case <-ctx.Done():
		client.writeSenders.Done()
		return ctx.Err()
	case <-stop:
		client.writeSenders.Done()
		return errMCPClientClosed
	case queue <- op:
		client.writeSenders.Done()
	}

	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-stop:
		select {
		case err := <-done:
			if err != nil {
				return err
			}
			return errMCPClientClosed
		case <-ctx.Done():
			return ctx.Err()
		}
	case err := <-done:
		return err
	}
}

// ensureReader lazily starts the single reader goroutine. It runs once per
// client; subsequent calls are no-ops.
func (client *Client) ensureReader() {
	client.readerOnce.Do(func() {
		client.dispatchMu.Lock()
		if client.pending == nil {
			client.pending = make(map[int]chan dispatchResult)
		}
		client.dispatchMu.Unlock()
		go client.readLoop()
	})
}

// readLoop is the single consumer of the message reader. It dispatches each
// response to the waiting caller by id and, on a terminal read error (EOF,
// closed pipe, or a Close-triggered cancel), fails all pending callers so none
// block forever.
func (client *Client) readLoop() {
	for {
		message, err := client.reader.read()
		if err != nil {
			client.failAll(err)
			return
		}
		// A message with a Method is a server-initiated request or notification.
		// It must never be routed as a response to a pending client request.
		if message.isRequestOrNotification() {
			if message.ID != nil && jsonRPCIDEchoable(message.ID) {
				client.enqueueCourtesy(rpcMessage{
					ID: message.ID,
					Error: &rpcError{
						Code:    -32601,
						Message: fmt.Sprintf("Method %q not supported", message.Method),
					},
				})
			}
			continue
		}
		if message.ID == nil {
			continue
		}
		id, ok := rpcMessageID(message.ID)
		if !ok {
			continue
		}
		client.dispatchMu.Lock()
		responses := client.pending[id]
		if responses != nil {
			delete(client.pending, id)
		}
		client.dispatchMu.Unlock()
		if responses != nil {
			responses <- dispatchResult{message: message}
		}
	}
}

func (client *Client) removePending(id int) {
	client.dispatchMu.Lock()
	delete(client.pending, id)
	client.dispatchMu.Unlock()
}

func (client *Client) failAll(err error) {
	client.dispatchMu.Lock()
	if client.readDone {
		client.dispatchMu.Unlock()
		return
	}
	client.readDone = true
	client.readErr = err
	pending := client.pending
	client.pending = make(map[int]chan dispatchResult)
	client.dispatchMu.Unlock()
	for _, responses := range pending {
		responses <- dispatchResult{err: err}
	}
}

// rpcMessageID extracts the integer id from a JSON-RPC id value across the
// numeric/string encodings a server may use.
func jsonNumberAsInt(n json.Number) (int64, bool) {
	if parsed, err := n.Int64(); err == nil {
		return parsed, true
	}
	f, err := n.Float64()
	if err != nil || math.IsNaN(f) || math.IsInf(f, 0) || f != math.Trunc(f) {
		return 0, false
	}
	if f > float64(math.MaxInt64) || f < float64(math.MinInt64) {
		return 0, false
	}
	return int64(f), true
}

func rpcMessageID(value any) (int, bool) {
	switch typed := value.(type) {
	case int:
		return typed, true
	case int64:
		return int(typed), true
	case float64:
		if math.IsNaN(typed) || math.IsInf(typed, 0) || typed != math.Trunc(typed) {
			return 0, false
		}
		return int(typed), true
	case json.Number:
		parsed, ok := jsonNumberAsInt(typed)
		if !ok {
			return 0, false
		}
		return int(parsed), true
	case string:
		parsed, err := strconv.Atoi(typed)
		if err != nil {
			return 0, false
		}
		return parsed, true
	default:
		return 0, false
	}
}

func rpcIDMatches(value any, id int) bool {
	got, ok := rpcMessageID(value)
	return ok && got == id
}

// jsonRPCIDEchoable reports whether id is a valid JSON-RPC 2.0 identifier type
// (string or finite number) that is safe to echo back.
func jsonRPCIDEchoable(id any) bool {
	if id == nil {
		return false
	}
	switch v := id.(type) {
	case string:
		return true
	case int, int8, int16, int32, int64, uint, uint8, uint16, uint32, uint64:
		return true
	case float64:
		return !math.IsNaN(v) && !math.IsInf(v, 0)
	case json.Number:
		parsed, err := v.Float64()
		if err != nil || math.IsNaN(parsed) || math.IsInf(parsed, 0) {
			return false
		}
		_, err = json.Marshal(v)
		return err == nil
	default:
		return false
	}
}

func (client *Client) notify(method string, params any) error {
	rawParams, err := json.Marshal(params)
	if err != nil {
		return err
	}
	return client.writeMessage(context.Background(), rpcMessage{
		Method: method,
		Params: rawParams,
	})
}

func mergeProcessEnv(env map[string]string) []string {
	// Only inherit filtered host values. A server still receives the credentials
	// supplied explicitly for it.
	return append(sandbox.ScrubSensitiveEnv(os.Environ()), envList(env)...)
}

func envList(env map[string]string) []string {
	list := make([]string, 0, len(env))
	for key, value := range env {
		list = append(list, key+"="+value)
	}
	sort.Strings(list)
	return list
}

func TextContent(content []Content) string {
	parts := make([]string, 0, len(content))
	for _, item := range content {
		parts = append(parts, blockText(item)...)
	}
	return strings.TrimSpace(strings.Join(parts, "\n"))
}

// blockText returns the text of one block in one or two parts, or nil for a
// block that holds none.
func blockText(item Content) []string {
	switch item.Type {
	case "text":
		return []string{item.Text}
	case "resource":
		// Text is nil for a blob, and points to "" for an empty text file.
		var resource struct {
			URI  string  `json:"uri"`
			Text *string `json:"text"`
		}
		if json.Unmarshal(item.Resource, &resource) == nil && resource.Text != nil {
			return []string{"[resource] " + resource.URI, *resource.Text}
		}
	case "resource_link":
		var uri, name string
		if json.Unmarshal(item.URI, &uri) == nil && uri != "" &&
			(item.Name == nil || json.Unmarshal(item.Name, &name) == nil) {
			return []string{"[resource link] " + strings.TrimSpace(name+" "+uri)}
		}
	}
	return nil
}

// structuredText returns the structured content of a result as JSON text without
// secrets, or "" when there is none, and whether it removed one.
func structuredText(raw json.RawMessage) (text string, redacted bool) {
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.UseNumber()
	var value any
	if err := decoder.Decode(&value); err != nil || value == nil {
		return "", false
	}
	encoded := jsonText(value)
	text = redactJSONStrings(encoded)
	return text, text != encoded
}

var (
	jsonString = regexp.MustCompile(`"(?:[^"\\\x00-\x1f]|\\.)*"`)
	jsonColon  = regexp.MustCompile(`^\s*:\s*`)
	jsonNumber = regexp.MustCompile(`^-?[0-9][0-9.eE+-]*`)
)

// redactJSONStrings removes secrets from every string and key in JSON text, also
// from JSON inside a string, and the whole value under a key such as "password".
// Keys and patterns must be read without escapes: "pass\u0077ord" is the same key,
// and the n of \n hides the start of a token that follows a line break.
//
// A string can hold anything around its JSON, also a single quotation mark, so the
// quotation mark that ends one string is always tried as the start of the next.
func redactJSONStrings(text string) string {
	var clean strings.Builder
	for {
		at := jsonString.FindStringIndex(text)
		if at == nil {
			clean.WriteString(text)
			return clean.String()
		}
		clean.WriteString(text[:at[0]])
		quoted, rest := text[at[0]:at[1]], text[at[1]:]

		value := quoted[1 : len(quoted)-1]
		if json.Unmarshal([]byte(quoted), &value) == nil {
			if redacted := redaction.RedactString(redactJSONStrings(value), redaction.Options{}); redacted != value {
				quoted = jsonText(redacted)
			}
		}

		// A quotation mark in value can be a part of the key or stand before it.
		key := value[strings.LastIndexByte(value, '"')+1:]
		if colon := jsonColon.FindString(rest); colon != "" &&
			(redaction.IsSensitiveKey(value, redaction.Options{}) || redaction.IsSensitiveKey(key, redaction.Options{})) {
			if length := secretLength(rest[len(colon):]); length > 0 {
				clean.WriteString(quoted + colon + jsonText(redaction.RedactedSecret))
				text = rest[len(colon)+length:]
				continue
			}
		}
		clean.WriteString(quoted[:len(quoted)-1])
		text = text[at[1]-1:]
	}
}

// secretLength returns the length of the string, number, array or object at the
// start of text, up to the end of text for one that is cut off. It returns 0 for
// anything else, because true, false and null hold no secret.
func secretLength(text string) int {
	if number := jsonNumber.FindString(text); number != "" {
		return len(number)
	}
	if text == "" || !strings.ContainsRune("\"[{", rune(text[0])) {
		return 0
	}
	depth, quoted := 0, false
	for i := 0; i < len(text); i++ {
		switch c := text[i]; {
		case quoted && c == '\\':
			i++
		case c == '"':
			quoted = !quoted
		case quoted:
		case c == '[' || c == '{':
			depth++
		case c == ']' || c == '}':
			depth--
		}
		if depth == 0 && !quoted {
			return i + 1
		}
	}
	return len(text)
}

// jsonText returns value as JSON text, with & instead of \u0026.
func jsonText(value any) string {
	var text strings.Builder
	encoder := json.NewEncoder(&text)
	encoder.SetEscapeHTML(false)
	if err := encoder.Encode(value); err != nil {
		return ""
	}
	return strings.TrimSpace(text.String())
}

// itemDisp is the per-item forwarding/drop disposition produced by the
// single-pass conversion. DroppedContentSummary is built from this so a
// valid image is never base64-decoded a second time just to name what was
// kept versus dropped.
type itemDisp uint8

const (
	dispText itemDisp = iota
	dispForwarded
	dispDropped
	dispBudgetExceeded
	dispUninspected
)

// decodeImageBase64 is the MCP image payload decoder. Tests replace it to
// count decode attempts; production uses standard base64.
var decodeImageBase64 = base64.StdEncoding.DecodeString

// Bound provider content-block overhead independently of decoded image size.
const maxForwardedImages = 16

// Bound decode work even when invalid or oversized-for-the-residue candidates
// do not consume the forwarding budgets.
const maxInspectedImages = 32

type imageLimitReason int

const (
	imageLimitNone imageLimitReason = iota
	imageLimitBudget
	imageLimitForwardCount
	imageLimitInspectionCount
)

func forwardImages(content []Content) ([]zeroruntime.ImageBlock, []itemDisp, imageLimitReason) {
	disp := make([]itemDisp, len(content))
	var images []zeroruntime.ImageBlock
	remaining := imageinput.MaxImageBytes
	inspected := 0
	var limitReason imageLimitReason
	for i, item := range content {
		if blockText(item) != nil {
			disp[i] = dispText
			continue
		}
		if item.Type == "image" {
			if remaining == 0 {
				disp[i] = dispUninspected
				if limitReason == imageLimitNone {
					limitReason = imageLimitBudget
				}
				continue
			}
			if len(images) >= maxForwardedImages {
				disp[i] = dispUninspected
				if limitReason == imageLimitNone {
					limitReason = imageLimitForwardCount
				}
				continue
			}
			if inspected >= maxInspectedImages {
				disp[i] = dispUninspected
				if limitReason == imageLimitNone {
					limitReason = imageLimitInspectionCount
				}
				continue
			}
			inspected++
			if image, ok := imageBlockFromContent(item); ok {
				if len(image.Data) <= remaining {
					images = append(images, image)
					remaining -= len(image.Data)
					disp[i] = dispForwarded
					continue
				}
				disp[i] = dispBudgetExceeded
				continue
			}
		}
		disp[i] = dispDropped
	}
	return images, disp, limitReason
}

func droppedContentNote(content []Content, disp []itemDisp, kinds ...itemDisp) string {
	labels := make([]string, 0, len(content))
	counts := make(map[string]int, len(content))
	for i, item := range content {
		if i >= len(disp) || !dispKind(disp[i], kinds) {
			continue
		}
		// Prefer the mime type: "image/png" tells the reader more than "image".
		// A server may omit it, so fall back to the block type rather than
		// printing an empty label.
		label := strings.TrimSpace(item.MimeType)
		if label == "" {
			label = strings.TrimSpace(item.Type)
		}
		if label == "" {
			label = "unknown"
		}
		if _, seen := counts[label]; !seen {
			labels = append(labels, label)
		}
		counts[label]++
	}
	if len(labels) == 0 {
		return ""
	}
	parts := make([]string, 0, len(labels))
	for _, label := range labels {
		part := fmt.Sprintf("%d %s block", counts[label], label)
		if counts[label] != 1 {
			part += "s"
		}
		parts = append(parts, part)
	}
	return strings.Join(parts, ", ")
}

func dispKind(got itemDisp, kinds []itemDisp) bool {
	for _, kind := range kinds {
		if got == kind {
			return true
		}
	}
	return false
}

func dispCount(disp []itemDisp, kinds ...itemDisp) int {
	count := 0
	for _, d := range disp {
		if dispKind(d, kinds) {
			count++
		}
	}
	return count
}

func imageBlockFromContent(item Content) (zeroruntime.ImageBlock, bool) {
	if item.Type != "image" {
		return zeroruntime.ImageBlock{}, false
	}
	raw := strings.TrimSpace(item.Data)
	if raw == "" {
		return zeroruntime.ImageBlock{}, false
	}
	// EncodedLen(MaxImageBytes) is the encoded size of an image that decodes
	// to exactly the inclusive cap, including "==" padding. DecodedLen is an
	// upper bound and reports cap+2 for that input, so using it here would
	// reject a valid at-limit PNG. The post-decode len(data) check is the
	// exact backstop.
	if len(raw) > base64.StdEncoding.EncodedLen(imageinput.MaxImageBytes) {
		return zeroruntime.ImageBlock{}, false
	}
	data, err := decodeImageBase64(raw)
	if err != nil {
		return zeroruntime.ImageBlock{}, false
	}
	if len(data) == 0 || len(data) > imageinput.MaxImageBytes {
		return zeroruntime.ImageBlock{}, false
	}
	sniffLen := len(data)
	if sniffLen > 512 {
		sniffLen = 512
	}
	mediaType := zeroruntime.NormalizeImageMediaType(http.DetectContentType(data[:sniffLen]))
	if mediaType == "" {
		return zeroruntime.ImageBlock{}, false
	}
	return zeroruntime.ImageBlock{MediaType: mediaType, Data: data}, true
}
