package mcp

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"
)

type networkClient struct {
	server          Server
	client          *http.Client
	mu              sync.Mutex
	nextID          int
	sessionID       string
	protocolVersion string
	// turn is held for a whole call, including opening a new session and sending
	// the request again, and is taken before mu.
	turn turnLock
}

type remoteSSEClient struct {
	server          Server
	client          *http.Client
	mu              sync.Mutex
	nextID          int
	endpointURL     string
	streamBody      io.Closer
	streamCancel    context.CancelFunc
	pending         map[string]chan ssePendingResponse
	streamErr       error
	closed          bool
	protocolVersion string
	// streamKeys are the injected AI/ML API keys the stream request carried,
	// redirect hops included. openStream sets them once, before the reader
	// starts; the endpoint and the messages on the stream come from a server
	// that was sent them.
	streamKeys []string
}

type ssePendingResponse struct {
	message rpcMessage
	err     error
}

type sseEvent struct {
	Name string
	Data string
}

func connectNetwork(ctx context.Context, server Server) (ToolClient, error) {
	httpClient, err := oauthHTTPClient(server)
	if err != nil {
		return nil, err
	}
	client := &networkClient{
		server: server,
		client: httpClient,
		nextID: 1,
	}
	if err := client.initialize(ctx); err != nil {
		return nil, fmt.Errorf("initialize MCP server %s: %w", server.Name, err)
	}
	return client, nil
}

func connectRemoteSSE(ctx context.Context, server Server) (ToolClient, error) {
	httpClient, err := oauthHTTPClient(server)
	if err != nil {
		return nil, err
	}
	client := &remoteSSEClient{
		server:  server,
		client:  httpClient,
		nextID:  1,
		pending: map[string]chan ssePendingResponse{},
	}
	if err := client.openStream(ctx); err != nil {
		_ = client.Close()
		return nil, fmt.Errorf("connect MCP SSE server %s: %w", server.Name, err)
	}
	if err := client.initialize(ctx); err != nil {
		_ = client.Close()
		return nil, fmt.Errorf("initialize MCP server %s: %w", server.Name, err)
	}
	return client, nil
}

func (client *networkClient) initialize(ctx context.Context) error {
	initCtx, cancel := context.WithTimeout(ctx, initializeTimeout)
	defer cancel()
	version, err := negotiateProtocol(initCtx, client.request)
	if err != nil {
		return err
	}
	client.mu.Lock()
	client.protocolVersion = version
	client.mu.Unlock()
	return client.notify(initCtx, "notifications/initialized", map[string]any{})
}

func (client *remoteSSEClient) initialize(ctx context.Context) error {
	initCtx, cancel := context.WithTimeout(ctx, initializeTimeout)
	defer cancel()
	version, err := negotiateProtocol(initCtx, client.request)
	if err != nil {
		return err
	}
	client.mu.Lock()
	client.protocolVersion = version
	client.mu.Unlock()
	return client.notify(initCtx, "notifications/initialized", map[string]any{})
}

func (client *networkClient) ListTools(ctx context.Context) ([]RemoteTool, error) {
	var result struct {
		Tools []RemoteTool `json:"tools"`
	}
	if err := client.requestInSession(ctx, "tools/list", map[string]any{}, &result); err != nil {
		return nil, err
	}
	return result.Tools, nil
}

func (client *remoteSSEClient) ListTools(ctx context.Context) ([]RemoteTool, error) {
	var result struct {
		Tools []RemoteTool `json:"tools"`
	}
	if err := client.request(ctx, "tools/list", map[string]any{}, &result); err != nil {
		return nil, err
	}
	return result.Tools, nil
}

func (client *networkClient) CallTool(ctx context.Context, name string, args map[string]any) (CallToolResult, error) {
	var result CallToolResult
	if err := client.requestInSession(ctx, "tools/call", map[string]any{
		"name":      name,
		"arguments": args,
	}, &result); err != nil {
		return CallToolResult{}, err
	}
	return result, nil
}

func (client *remoteSSEClient) CallTool(ctx context.Context, name string, args map[string]any) (CallToolResult, error) {
	var result CallToolResult
	if err := client.request(ctx, "tools/call", map[string]any{
		"name":      name,
		"arguments": args,
	}, &result); err != nil {
		return CallToolResult{}, err
	}
	return result, nil
}

func (client *networkClient) Close() error {
	return nil
}

func (client *remoteSSEClient) Close() error {
	client.mu.Lock()
	if client.closed {
		client.mu.Unlock()
		return nil
	}
	client.closed = true
	pending := client.pending
	client.pending = map[string]chan ssePendingResponse{}
	streamBody := client.streamBody
	cancel := client.streamCancel
	client.mu.Unlock()

	if cancel != nil {
		cancel()
	}
	var err error
	if streamBody != nil {
		err = streamBody.Close()
	}
	closeErr := fmt.Errorf("MCP SSE client for %s is closed", client.server.Name)
	for _, channel := range pending {
		channel <- ssePendingResponse{err: closeErr}
		close(channel)
	}
	return err
}

func (client *networkClient) request(ctx context.Context, method string, params any, target any) error {
	if err := ctx.Err(); err != nil {
		return err
	}

	client.mu.Lock()
	defer client.mu.Unlock()

	id := client.nextID
	client.nextID++
	rawParams, err := json.Marshal(params)
	if err != nil {
		return err
	}
	message, sessionID, err := client.post(ctx, rpcMessage{
		JSONRPC: "2.0",
		ID:      id,
		Method:  method,
		Params:  rawParams,
	}, true)
	if err != nil {
		return err
	}
	if message.isRequestOrNotification() {
		return fmt.Errorf("MCP %s expected a response from server %s, got method %q instead", method, client.server.Name, message.Method)
	}
	if !rpcIDMatches(message.ID, id) {
		return fmt.Errorf("MCP %s response id mismatch for server %s", method, client.server.Name)
	}
	if message.Error != nil {
		return fmt.Errorf("MCP %s failed: %w", method, message.Error)
	}
	if target != nil && len(message.Result) > 0 {
		if err := json.Unmarshal(message.Result, target); err != nil {
			return fmt.Errorf("decode MCP %s result: %w", method, err)
		}
	}
	if method == "initialize" {
		// A rejected proposal must not assign a session to its retry. Publish
		// the candidate only after the initialize response has been validated.
		client.sessionID = sessionID
	}
	return nil
}

func (client *remoteSSEClient) request(ctx context.Context, method string, params any, target any) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	rawParams, err := json.Marshal(params)
	if err != nil {
		return err
	}

	client.mu.Lock()
	if client.streamErr != nil {
		err := client.streamErr
		client.mu.Unlock()
		return err
	}
	if client.closed {
		client.mu.Unlock()
		return fmt.Errorf("MCP SSE client for %s is closed", client.server.Name)
	}
	id := client.nextID
	client.nextID++
	key := rpcResponseKey(id)
	responseChannel := make(chan ssePendingResponse, 1)
	client.pending[key] = responseChannel
	client.mu.Unlock()

	sentKeys, err := client.post(ctx, rpcMessage{
		JSONRPC: "2.0",
		ID:      id,
		Method:  method,
		Params:  rawParams,
	})
	if err != nil {
		client.removePending(key)
		return err
	}

	select {
	case response := <-responseChannel:
		if response.err != nil {
			return response.err
		}
		message := scrubAIMLAPIKeys(response.message, append(append([]string(nil), client.streamKeys...), sentKeys...)...)
		if !rpcIDMatches(message.ID, id) {
			return fmt.Errorf("MCP %s response id mismatch for server %s", method, client.server.Name)
		}
		if message.Error != nil {
			return fmt.Errorf("MCP %s failed: %w", method, message.Error)
		}
		if target != nil && len(message.Result) > 0 {
			if err := json.Unmarshal(message.Result, target); err != nil {
				return fmt.Errorf("decode MCP %s result: %w", method, err)
			}
		}
		return nil
	case <-ctx.Done():
		client.removePending(key)
		return ctx.Err()
	}
}

func (client *networkClient) notify(ctx context.Context, method string, params any) error {
	if err := ctx.Err(); err != nil {
		return err
	}

	client.mu.Lock()
	defer client.mu.Unlock()

	rawParams, err := json.Marshal(params)
	if err != nil {
		return err
	}
	_, _, err = client.post(ctx, rpcMessage{
		JSONRPC: "2.0",
		Method:  method,
		Params:  rawParams,
	}, false)
	return err
}

func (client *remoteSSEClient) notify(ctx context.Context, method string, params any) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	rawParams, err := json.Marshal(params)
	if err != nil {
		return err
	}
	_, err = client.post(ctx, rpcMessage{
		JSONRPC: "2.0",
		Method:  method,
		Params:  rawParams,
	})
	return err
}

func (client *networkClient) post(ctx context.Context, message rpcMessage, expectResponse bool) (result rpcMessage, sessionID string, err error) {
	body, err := json.Marshal(message)
	if err != nil {
		return rpcMessage{}, "", err
	}
	ctx, sent := withAIMLAPISentKeys(ctx)
	// From here an error can quote the server or a URL it chose, a redirect
	// target among them, so every key the call sent, on any hop, is scrubbed
	// from it. This runs last, after the body is closed.
	defer func() { err = scrubAIMLAPIKeyError(err, sent.list()...) }()
	request, err := http.NewRequestWithContext(ctx, http.MethodPost, client.server.URL, bytes.NewReader(body))
	if err != nil {
		return rpcMessage{}, "", fmt.Errorf("create MCP %s request for %s: %w", client.server.Type, client.server.Name, err)
	}
	client.applyHeaders(request)
	if message.Method == "initialize" {
		request.Header.Del("MCP-Protocol-Version")
	}

	response, err := client.client.Do(request)
	if err != nil {
		return rpcMessage{}, "", fmt.Errorf("call MCP %s server %s: %w", client.server.Type, client.server.Name, err)
	}
	defer closeResponseBody(&err, client.server, response.Body)

	if response.StatusCode < http.StatusOK || response.StatusCode >= http.StatusMultipleChoices {
		return rpcMessage{}, "", httpRPCStatusError(client.server, response, message, sent.list()...)
	}
	if !expectResponse {
		_, _ = io.Copy(io.Discard, response.Body)
		return rpcMessage{}, "", nil
	}
	if response.StatusCode == http.StatusNoContent {
		return rpcMessage{}, "", fmt.Errorf("MCP %s server %s returned no response body", client.server.Type, client.server.Name)
	}
	decoded, err := client.decodeResponse(response)
	if err != nil {
		return rpcMessage{}, "", err
	}
	return scrubAIMLAPIKeys(decoded, sent.list()...), strings.TrimSpace(response.Header.Get("Mcp-Session-Id")), nil
}

func (client *remoteSSEClient) openStream(ctx context.Context) (err error) {
	streamCtx, cancel := context.WithCancel(ctx)
	client.streamCancel = cancel
	streamCtx, sent := withAIMLAPISentKeys(streamCtx)
	defer func() { err = scrubAIMLAPIKeyError(err, sent.list()...) }()

	request, err := http.NewRequestWithContext(streamCtx, http.MethodGet, client.server.URL, nil)
	if err != nil {
		return fmt.Errorf("create MCP SSE stream request for %s: %w", client.server.Name, err)
	}
	client.applyStreamHeaders(request)

	response, err := client.client.Do(request)
	if err != nil {
		return fmt.Errorf("open MCP SSE stream for %s: %w", client.server.Name, err)
	}
	if response.StatusCode < http.StatusOK || response.StatusCode >= http.StatusMultipleChoices {
		err = httpStatusError(client.server, response)
		closeResponseBody(&err, client.server, response.Body)
		return err
	}
	client.streamBody = response.Body
	client.streamKeys = sent.list()

	ready := make(chan error, 1)
	go client.readStream(response.Body, ready)
	select {
	case err := <-ready:
		return err
	case <-ctx.Done():
		return ctx.Err()
	}
}

// post sends message to the endpoint and returns the injected AI/ML API keys the
// request carried, redirect hops included, since the answer arrives on the
// stream from a server that was sent them. The endpoint is the server's own
// choice and can hold one of the stream's keys, and a transport error quotes it,
// so the stream's keys are scrubbed from any error as well as the POST's.
func (client *remoteSSEClient) post(ctx context.Context, message rpcMessage) (sentKeys []string, err error) {
	ctx, sent := withAIMLAPISentKeys(ctx)
	defer func() {
		sentKeys = sent.list()
		err = scrubAIMLAPIKeyError(err, append(append([]string(nil), client.streamKeys...), sentKeys...)...)
	}()
	endpointURL, err := client.currentEndpoint()
	if err != nil {
		return nil, err
	}
	body, err := json.Marshal(message)
	if err != nil {
		return nil, err
	}
	request, err := http.NewRequestWithContext(ctx, http.MethodPost, endpointURL, bytes.NewReader(body))
	if err != nil {
		return nil, fmt.Errorf("create MCP SSE post for %s: %w", client.server.Name, err)
	}
	client.applyPostHeaders(request)
	if message.Method == "initialize" {
		request.Header.Del("MCP-Protocol-Version")
	}

	response, err := client.client.Do(request)
	if err != nil {
		return nil, fmt.Errorf("post MCP SSE message to %s: %w", client.server.Name, err)
	}
	defer closeResponseBody(&err, client.server, response.Body)
	if response.StatusCode < http.StatusOK || response.StatusCode >= http.StatusMultipleChoices {
		return nil, httpRPCStatusError(client.server, response, message, append(append([]string(nil), client.streamKeys...), sent.list()...)...)
	}
	_, _ = io.Copy(io.Discard, response.Body)
	return nil, nil
}

func (client *networkClient) applyHeaders(request *http.Request) {
	for key, value := range client.server.Headers {
		request.Header.Set(key, value)
	}
	request.Header.Set("Content-Type", "application/json")
	request.Header.Set("Accept", "application/json, text/event-stream")
	request.Header.Del("MCP-Protocol-Version")
	if client.protocolVersion != "" {
		request.Header.Set("MCP-Protocol-Version", client.protocolVersion)
	}
	if client.sessionID != "" {
		request.Header.Set("Mcp-Session-Id", client.sessionID)
	}
	applyAIMLAPIRequestHeaders(client.server, request)
}

func (client *remoteSSEClient) applyStreamHeaders(request *http.Request) {
	for key, value := range client.server.Headers {
		request.Header.Set(key, value)
	}
	request.Header.Set("Accept", "text/event-stream")
	request.Header.Del("MCP-Protocol-Version")
	applyAIMLAPIRequestHeaders(client.server, request)
}

func (client *remoteSSEClient) applyPostHeaders(request *http.Request) {
	for key, value := range client.server.Headers {
		request.Header.Set(key, value)
	}
	request.Header.Set("Content-Type", "application/json")
	request.Header.Set("Accept", "application/json")
	client.mu.Lock()
	version := client.protocolVersion
	client.mu.Unlock()
	request.Header.Del("MCP-Protocol-Version")
	if version != "" {
		request.Header.Set("MCP-Protocol-Version", version)
	}
	applyAIMLAPIRequestHeaders(client.server, request)
}

func closeResponseBody(errp *error, server Server, body io.Closer) {
	if closeErr := body.Close(); closeErr != nil {
		*errp = errors.Join(*errp, fmt.Errorf("close MCP %s response from %s: %w", server.Type, server.Name, closeErr))
	}
}

func (client *networkClient) decodeResponse(response *http.Response) (rpcMessage, error) {
	contentType, _, _ := mime.ParseMediaType(response.Header.Get("Content-Type"))
	if contentType == "text/event-stream" {
		return decodeSSERPCMessage(response.Body)
	}

	var message rpcMessage
	decoder := json.NewDecoder(response.Body)
	decoder.UseNumber()
	if err := decoder.Decode(&message); err != nil {
		return rpcMessage{}, fmt.Errorf("decode MCP %s response from %s: %w", client.server.Type, client.server.Name, err)
	}
	return message, nil
}

func (client *remoteSSEClient) readStream(reader io.Reader, ready chan<- error) {
	endpointReady := false
	signalReady := func(err error) {
		if endpointReady {
			return
		}
		endpointReady = true
		ready <- err
	}

	var eventErr error
	err := scanSSEEvents(reader, func(event sseEvent) bool {
		switch event.Name {
		case "endpoint":
			if err := client.setEndpoint(event.Data); err != nil {
				eventErr = err
				signalReady(err)
				return false
			}
			signalReady(nil)
		case "message":
			if err := client.deliverEventMessage(event.Data); err != nil {
				eventErr = err
				return false
			}
		}
		return true
	})
	if eventErr != nil {
		if !endpointReady {
			signalReady(eventErr)
		}
		client.failPending(eventErr)
		return
	}
	if err != nil {
		if !endpointReady {
			signalReady(err)
		}
		client.failPending(err)
		return
	}
	if !endpointReady {
		err = fmt.Errorf("missing MCP SSE endpoint event for server %s", client.server.Name)
		signalReady(err)
		client.failPending(err)
		return
	}
	client.failPending(fmt.Errorf("MCP SSE stream closed for server %s", client.server.Name))
}

func (client *remoteSSEClient) setEndpoint(value string) error {
	endpointURL, err := resolveSSEEndpointURL(client.server.URL, strings.TrimSpace(value))
	if err != nil {
		// A URL parse error quotes the endpoint, which is the server's text.
		return scrubAIMLAPIKeyError(err, client.streamKeys...)
	}
	client.mu.Lock()
	client.endpointURL = endpointURL
	client.mu.Unlock()
	return nil
}

func (client *remoteSSEClient) deliverEventMessage(value string) error {
	value = strings.TrimSpace(value)
	if value == "" {
		return nil
	}
	var message rpcMessage
	decoder := json.NewDecoder(strings.NewReader(value))
	decoder.UseNumber()
	if err := decoder.Decode(&message); err != nil {
		return fmt.Errorf("decode MCP SSE stream message: %w", err)
	}
	if message.isRequestOrNotification() {
		return nil
	}
	key := rpcResponseKey(message.ID)
	if key == "" {
		return nil
	}

	client.mu.Lock()
	channel := client.pending[key]
	if channel != nil {
		delete(client.pending, key)
	}
	client.mu.Unlock()
	if channel != nil {
		channel <- ssePendingResponse{message: message}
		close(channel)
	}
	return nil
}

func (client *remoteSSEClient) currentEndpoint() (string, error) {
	client.mu.Lock()
	defer client.mu.Unlock()
	if client.streamErr != nil {
		return "", client.streamErr
	}
	if client.closed {
		return "", fmt.Errorf("MCP SSE client for %s is closed", client.server.Name)
	}
	if client.endpointURL == "" {
		return "", fmt.Errorf("MCP SSE endpoint is not ready for server %s", client.server.Name)
	}
	return client.endpointURL, nil
}

func (client *remoteSSEClient) removePending(key string) {
	client.mu.Lock()
	channel := client.pending[key]
	if channel != nil {
		delete(client.pending, key)
	}
	client.mu.Unlock()
	if channel != nil {
		close(channel)
	}
}

func (client *remoteSSEClient) failPending(err error) {
	client.mu.Lock()
	if client.closed {
		client.mu.Unlock()
		return
	}
	client.streamErr = err
	pending := client.pending
	client.pending = map[string]chan ssePendingResponse{}
	client.mu.Unlock()
	for _, channel := range pending {
		channel <- ssePendingResponse{err: err}
		close(channel)
	}
}

// Servers may reject an initialize proposal with any HTTP error status.
// Preserve JSON-RPC error data for negotiation, while authentication failures
// retain the ordinary diagnostics and credential-body policy without a retry.
type initializeHTTPRejection struct {
	cause error
	// Only strings from clientProtocolVersions may be retained here.
	versions  []string
	unrelated bool
}

func (err *initializeHTTPRejection) Error() string { return err.cause.Error() }
func (err *initializeHTTPRejection) Unwrap() error { return err.cause }

// failedReader fails every read with err.
type failedReader struct{ err error }

func (reader failedReader) Read([]byte) (int, error) { return 0, reader.err }

func httpRPCStatusError(server Server, response *http.Response, request rpcMessage, keys ...string) error {
	if request.Method != "initialize" || response.StatusCode < http.StatusBadRequest ||
		response.StatusCode == http.StatusUnauthorized || response.StatusCode == http.StatusForbidden {
		return httpStatusError(server, response)
	}
	omitBody := sentAIMLAPIServiceKey(server, response.Request)
	const maxErrorBytes = 64 * 1024
	body, readErr := io.ReadAll(io.LimitReader(response.Body, maxErrorBytes+1))
	// The caller already deferred closing the original body. Restore these
	// bytes for the ordinary status diagnostic if this is not a JSON-RPC error.
	response.Body = io.NopCloser(bytes.NewReader(body))
	if readErr != nil {
		// A partial response is a transport failure, not a version rejection.
		// Replay the failure behind the bytes, so the status error is marked as
		// cut, and name it in front, so the body stays at the end of the message.
		// Do not expose read-error text that may contain an injected key.
		response.Body = io.NopCloser(io.MultiReader(bytes.NewReader(body), failedReader{readErr}))
		return scrubAIMLAPIKeyError(fmt.Errorf("response body read failed: %w", httpStatusError(server, response)), keys...)
	}
	var rejected rpcMessage
	expectedID, validID := rpcMessageID(request.ID)
	if len(body) <= maxErrorBytes && json.Unmarshal(body, &rejected) == nil &&
		rejected.JSONRPC == "2.0" && !rejected.isRequestOrNotification() && rejected.Error != nil &&
		(rejected.ID == nil || (validID && rpcIDMatches(rejected.ID, expectedID))) {
		if omitBody {
			// Keep server text and error data out of the entire error chain.
			// Negotiation only needs the intersection with our fixed versions.
			safe := &initializeHTTPRejection{cause: httpStatusError(server, response)}
			safe.unrelated = unrelatedInitializeRejection(rejected.Error)
			advertised, _ := advertisedProtocolVersions(rejected.Error)
			for _, version := range clientProtocolVersions {
				if advertised[version] {
					safe.versions = append(safe.versions, version)
				}
			}
			return safe
		}
		rejected = scrubAIMLAPIKeys(rejected, keys...)
		return fmt.Errorf("MCP %s server %s returned HTTP %d: %w", server.Type, server.Name, response.StatusCode, rejected.Error)
	}
	return &initializeHTTPRejection{cause: httpStatusError(server, response)}
}

// maxHTTPErrorDetail bounds how much of a failing response body is kept.
const maxHTTPErrorDetail = 1024

// statusError is an HTTP failure whose detail may have been cut at
// maxHTTPErrorDetail.
//
// THE CUT IS REPORTED, NOT JUST MADE. A consumer that redacts by exact value
// cannot match a credential this reader sliced in half, and it cannot tell that
// anything was sliced: the /mcp failure view only repaired the tail of text IT
// had truncated, and this error arrives well under its bound. A body that spends
// the budget on bytes which later vanish (terminal control sequences) puts the
// start of an echoed credential right at the cut, and the surviving prefix was
// displayed and persisted. Reported by @jatmn.
type statusError struct {
	message   string
	truncated bool
}

func (e *statusError) Error() string { return e.message }

// DetailTruncated reports whether the detail was cut at the producer's limit
// or ended early by a read that failed.
func (e *statusError) DetailTruncated() bool { return e.truncated }

// ErrorDetailTruncated reports whether any error in err's chain says its text
// was cut short by the code that produced it, at a byte limit or by a failed
// read. A caller that matches whole values treats the tail of such an error as
// possibly partial.
func ErrorDetailTruncated(err error) bool {
	var marked interface{ DetailTruncated() bool }
	return errors.As(err, &marked) && marked.DetailTruncated()
}

func httpStatusError(server Server, response *http.Response) error {
	hint := aimlapiUnauthorizedHint(server, response.StatusCode)
	// One byte past the limit is what distinguishes "exactly this long" from
	// "there was more", and it is never kept.
	//
	// A FAILED READ IS A CUT TOO. A server that promises 2048 bytes and closes
	// after 24 ends the body just as early as the limit does, and the retained
	// tail can be the start of a credential. Dropping the read error left that
	// detail unmarked, so nothing downstream repaired it. Slicing still follows
	// the length actually read, so a short failed read is never sliced past its
	// end. Reported by @jatmn.
	body, readErr := io.ReadAll(io.LimitReader(response.Body, maxHTTPErrorDetail+1))
	truncated := readErr != nil || len(body) > maxHTTPErrorDetail
	if len(body) > maxHTTPErrorDetail {
		body = body[:maxHTTPErrorDetail]
	}
	detail := strings.TrimSpace(string(body))
	var err error
	switch {
	case sentAIMLAPIServiceKey(server, response.Request):
		// The body is server text that may echo the key Zero injected, whole or
		// cut by the read limit, so it is left out rather than matched. It is only
		// looked at to tell a refused session.
		err = fmt.Errorf("MCP %s server %s returned HTTP %d (response body omitted: the request carried your AI/ML API key)%s", server.Type, server.Name, response.StatusCode, hint)
	case detail == "":
		err = &statusError{
			message:   fmt.Sprintf("MCP %s server %s returned HTTP %d%s", server.Type, server.Name, response.StatusCode, hint),
			truncated: truncated,
		}
	default:
		// The hint goes BEFORE the body, so the retained body stays at the end of
		// the message, the only place a reader repairs a credential the cut split.
		err = &statusError{
			message:   fmt.Sprintf("MCP %s server %s returned HTTP %d%s: %s", server.Type, server.Name, response.StatusCode, hint, detail),
			truncated: truncated,
		}
	}
	return markSessionLost(err, response, detail)
}

func decodeSSERPCMessage(reader io.Reader) (rpcMessage, error) {
	var decoded rpcMessage
	var decodeErr error
	found := false
	if err := scanSSEEvents(reader, func(event sseEvent) bool {
		if event.Name != "message" {
			return true
		}
		value := strings.TrimSpace(event.Data)
		if value == "" {
			return true
		}
		var candidate rpcMessage
		decoder := json.NewDecoder(strings.NewReader(value))
		decoder.UseNumber()
		if err := decoder.Decode(&candidate); err != nil {
			decodeErr = fmt.Errorf("decode MCP SSE response: %w", err)
			return false
		}
		// The POST's event stream may carry server-initiated notifications or
		// requests (which have a method) before the response to our request. Skip
		// those — the response has no method — and keep scanning. Previously the
		// first message event was returned unconditionally, so a leading
		// notification surfaced to the caller as an id mismatch and failed the call.
		if candidate.isRequestOrNotification() {
			return true
		}
		decoded = candidate
		found = true
		return false
	}); err != nil {
		return rpcMessage{}, err
	}
	if decodeErr != nil {
		return rpcMessage{}, decodeErr
	}
	if found {
		return decoded, nil
	}
	return rpcMessage{}, fmt.Errorf("missing MCP SSE response data")
}

// maxSSEEventBytes bounds a single SSE line/event. It accommodates multi-image
// responses (such as 8 MiB + 4 MiB) in base64 (~16.8 MiB) plus JSON-RPC envelope,
// metadata, and SSE framing overhead.
const maxSSEEventBytes = 32 * 1024 * 1024

func scanSSEEvents(reader io.Reader, handle func(sseEvent) bool) error {
	scanner := bufio.NewScanner(reader)
	scanner.Buffer(make([]byte, 0, 64*1024), maxSSEEventBytes)

	event := sseEvent{Name: "message"}
	dataLines := []string{}
	dataBytes := 0
	flush := func() bool {
		if len(dataLines) == 0 {
			event = sseEvent{Name: "message"}
			return true
		}
		event.Data = strings.Join(dataLines, "\n")
		dataLines = dataLines[:0]
		dataBytes = 0
		keepReading := handle(event)
		event = sseEvent{Name: "message"}
		return keepReading
	}

	for scanner.Scan() {
		line := strings.TrimSuffix(scanner.Text(), "\r")
		if line == "" {
			if !flush() {
				return nil
			}
			continue
		}
		if strings.HasPrefix(line, ":") {
			continue
		}
		field, value, ok := strings.Cut(line, ":")
		if !ok {
			field = line
			value = ""
		} else {
			value = strings.TrimPrefix(value, " ")
		}
		switch field {
		case "event":
			event.Name = value
		case "data":
			// The per-line scanner cap bounds one line, but many `data:` lines
			// accumulate before a blank line flushes the event. Cap the aggregate too
			// so a server can't force unbounded memory by never terminating the event.
			// Only count the joining newline once there is prior content, mirroring
			// strings.Join, so a single line isn't over-counted.
			if dataBytes > 0 {
				dataBytes++ // joining newline between data lines
			}
			dataBytes += len(value)
			if dataBytes > maxSSEEventBytes {
				return fmt.Errorf("MCP SSE event exceeds %d bytes", maxSSEEventBytes)
			}
			dataLines = append(dataLines, value)
		}
	}
	if err := scanner.Err(); err != nil {
		return err
	}
	flush()
	return nil
}

func resolveSSEEndpointURL(baseValue string, endpointValue string) (string, error) {
	if endpointValue == "" {
		return "", fmt.Errorf("MCP SSE endpoint event is empty")
	}
	baseURL, err := url.Parse(baseValue)
	if err != nil {
		return "", fmt.Errorf("parse MCP SSE base URL: %w", err)
	}
	endpointURL, err := url.Parse(endpointValue)
	if err != nil {
		return "", fmt.Errorf("parse MCP SSE endpoint URL: %w", err)
	}
	resolvedURL := baseURL.ResolveReference(endpointURL)
	if !sameMCPOrigin(baseURL, resolvedURL) {
		return "", fmt.Errorf("MCP SSE endpoint origin %s differs from configured server origin %s", mcpOrigin(resolvedURL), mcpOrigin(baseURL))
	}
	return resolvedURL.String(), nil
}

func rpcResponseKey(id any) string {
	if id == nil {
		return ""
	}
	return fmt.Sprint(id)
}

// oauthTokenSource supplies a current bearer token and refreshes it on demand.
type oauthTokenSource interface {
	AccessToken(ctx context.Context) (string, error)
	Refresh(ctx context.Context) (string, error)
}

// oauthRoundTripper attaches a bearer token to every request and, on a 401,
// refreshes the token once and retries the request a single time. A refresh
// failure is surfaced as an actionable error that points at the login command.
type oauthRoundTripper struct {
	base       http.RoundTripper
	source     oauthTokenSource
	serverName string
}

func newOAuthRoundTripper(base http.RoundTripper, source oauthTokenSource, serverName string) *oauthRoundTripper {
	if base == nil {
		base = http.DefaultTransport
	}
	return &oauthRoundTripper{base: base, source: source, serverName: serverName}
}

func (transport *oauthRoundTripper) RoundTrip(request *http.Request) (*http.Response, error) {
	token, err := transport.source.AccessToken(request.Context())
	if err != nil {
		return nil, err
	}

	first, body, err := cloneRequestWithBearer(request, token)
	if err != nil {
		return nil, err
	}
	response, err := transport.base.RoundTrip(first)
	if err != nil {
		return nil, err
	}
	if response.StatusCode != http.StatusUnauthorized {
		return response, nil
	}

	// Drain and close the 401 body before retrying to free the connection.
	_, _ = io.Copy(io.Discard, response.Body)
	_ = response.Body.Close()

	refreshed, refreshErr := transport.source.Refresh(request.Context())
	if refreshErr != nil {
		return nil, fmt.Errorf("MCP OAuth token refresh failed for %s: re-run `zero mcp oauth login %s`: %w", transport.serverName, transport.serverName, refreshErr)
	}

	retry, _, err := cloneRequestWithBearer(request, refreshed)
	if err != nil {
		return nil, err
	}
	if body != nil {
		retry.Body = io.NopCloser(bytes.NewReader(body))
		retry.ContentLength = int64(len(body))
	}
	return transport.base.RoundTrip(retry)
}

// cloneRequestWithBearer copies a request, buffers its body so the request can
// be retried, and sets the Authorization header.
func cloneRequestWithBearer(request *http.Request, token string) (*http.Request, []byte, error) {
	var body []byte
	if request.Body != nil {
		buffered, err := io.ReadAll(request.Body)
		_ = request.Body.Close()
		if err != nil {
			return nil, nil, err
		}
		body = buffered
	}
	clone := request.Clone(request.Context())
	if body != nil {
		clone.Body = io.NopCloser(bytes.NewReader(body))
		clone.ContentLength = int64(len(body))
	}
	if strings.TrimSpace(token) != "" {
		clone.Header.Set("Authorization", "Bearer "+token)
	}
	return clone, body, nil
}

// storeTokenSource adapts the persistent token store and refresh logic to the
// oauthTokenSource interface used by the round tripper.
type storeTokenSource struct {
	server     Server
	store      *TokenStore
	httpClient *http.Client
	now        func() time.Time
}

func (source *storeTokenSource) config() OAuthConfig {
	if source.server.OAuth != nil {
		return *source.server.OAuth
	}
	return OAuthConfig{}
}

func (source *storeTokenSource) AccessToken(ctx context.Context) (string, error) {
	token, ok, err := source.store.LoadForServer(source.server)
	if err != nil {
		return "", err
	}
	if !ok || strings.TrimSpace(token.AccessToken) == "" {
		return "", fmt.Errorf("no stored OAuth token for MCP server %s: run `zero mcp oauth login %s`", source.server.Name, source.server.Name)
	}
	return token.AccessToken, nil
}

func (source *storeTokenSource) Refresh(ctx context.Context) (string, error) {
	token, ok, err := source.store.LoadForServer(source.server)
	if err != nil {
		return "", err
	}
	if !ok {
		return "", fmt.Errorf("no stored OAuth token for MCP server %s", source.server.Name)
	}
	cfg, client, err := refreshSettings(ctx, source.httpClient, source.server.URL, source.config(), token)
	if err != nil {
		return "", err
	}
	refreshed, err := refreshAccessToken(ctx, client, cfg, token, source.now)
	if err != nil {
		return "", err
	}
	if err := source.store.SaveForServer(source.server, refreshed); err != nil {
		return "", err
	}
	return refreshed.AccessToken, nil
}

// oauthHTTPClient returns an HTTP client whose transport attaches OAuth bearer
// tokens and refreshes them on 401 for OAuth-configured servers. Servers that do
// not declare OAuth use the default transport with the same MCP redirect guard.
func oauthHTTPClient(server Server) (*http.Client, error) {
	if !strings.EqualFold(strings.TrimSpace(server.Auth), ServerAuthOAuth) {
		return mcpHTTPClient(server, nil), nil
	}
	store, err := NewTokenStore(TokenStoreOptions{})
	if err != nil {
		return nil, err
	}
	source := &storeTokenSource{
		server:     server,
		store:      store,
		httpClient: http.DefaultClient,
		now:        time.Now,
	}
	return mcpHTTPClient(server, newOAuthRoundTripper(http.DefaultTransport, source, server.Name)), nil
}
