package mcp

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/Twigpine/zero/internal/config"
	"github.com/Twigpine/zero/internal/execution"
	"github.com/Twigpine/zero/internal/tools"
)

// defaultConnectTimeout bounds how long startup waits for ONE MCP server to
// connect and list its tools. A server that exceeds it is abandoned and skipped
// so a slow or unreachable server (e.g. a hosted endpoint blocked by the local
// network) cannot delay the first model response. Servers connect concurrently,
// so total startup cost is the slowest reachable server, not the sum.
const defaultConnectTimeout = 8 * time.Second

// defaultToolTimeout bounds one MCP tool call when the server's config sets no
// limit of its own. Without a bound, a server that accepts a call and never
// answers holds the run until the user interrupts it, and a headless run
// forever.
const defaultToolTimeout = 5 * time.Minute

type RegisterOptions struct {
	PermissionStore *PermissionStore
	Autonomy        PermissionAutonomy
	// AdvertiseInAuto exposes prompt-gated MCP tools to model surfaces whose
	// default mode is auto while preserving the execution-time prompt.
	AdvertiseInAuto bool
	ClientFactory   func(context.Context, Server) (ToolClient, error)
	// ConnectTimeout bounds the per-server connect+list at startup. Zero uses
	// defaultConnectTimeout.
	ConnectTimeout time.Duration
	Execution      *execution.Runner
	WorkspaceRoot  string
	// SecretValues reports the credential material that exists right now, which
	// is the token store's CredentialMaterial, and is sampled BEFORE the connect
	// phase so every skipped entry can record the context that made its error
	// safe to display. See SkippedServer.Credentials.
	// Optional: nil records no context and claims nothing.
	SecretValues func() []string
	// SkipDefault reports whether a built-in server may be left unconnected
	// because the run can neither show nor call its tools. It gets a tool as the
	// server would register it and the prefix that all its tool names share. It
	// is only asked about a server the user did not configure, and only while no
	// approval for any server is stored.
	SkipDefault func(example tools.Tool, namePrefix string) bool
}

// SkippedServer records an MCP server that was not registered because it could
// not be reached or its tools could not be validated. Registration is
// best-effort per server: one unreachable server is skipped (and reported here)
// rather than aborting startup or disabling the others.
type SkippedServer struct {
	Name string
	Err  error
	// UnconfiguredDefault mirrors Server.UnconfiguredDefault: true when this
	// server is an out-of-the-box default the user never configured, so a
	// caller can skip warning loudly about it.
	UnconfiguredDefault bool
	// Credentials fingerprints the credential material that existed when Err was
	// produced.
	//
	// THE CONTEXT THAT MAKES AN ERROR SAFE HAS TO BE RECORDED WHERE THE ERROR IS.
	// Err is the RAW failure and is redacted at display time against whatever the
	// token store holds then, so a consumer needs to know whether that set is
	// still the one that was hiding the credential. Sampling it at the consumer
	// instead is too late: startup registers here and the interactive surface is
	// built seconds later, after plugin activation and the rest of startup, and a
	// refresh, a logout, or another process can rotate the store in between. The
	// consumer would then compare the current set against itself, find no change,
	// and print an error containing a bearer that no longer exists anywhere in the
	// candidate set.
	//
	// Empty means no context was recorded, which is a claim of nothing rather than
	// a claim that nothing changed.
	Credentials string
}

type Runtime struct {
	clients []ToolClient
	// cancels releases the per-server connect contexts of the clients we KEPT.
	// A stdio server's subprocess is tied to its context, so the context must
	// stay live for the session and be cancelled only at Close (after the client
	// is closed). Same length/order as clients is not required.
	cancels []context.CancelFunc
	skipped []SkippedServer
	once    sync.Once
	err     error
}

// Skipped returns the servers that were skipped during registration (unreachable
// or invalid), so the caller can warn the user without failing the launch.
func (runtime *Runtime) Skipped() []SkippedServer {
	if runtime == nil {
		return nil
	}
	return runtime.skipped
}

var unsafeToolNameChars = regexp.MustCompile(`[^A-Za-z0-9_]+`)

func RegisterTools(ctx context.Context, registry *tools.Registry, cfg config.MCPConfig, options RegisterOptions) (*Runtime, error) {
	if registry == nil {
		return nil, fmt.Errorf("MCP tool registry is required")
	}
	servers, err := NormalizeConfig(cfg)
	if err != nil {
		return nil, err
	}
	if options.SkipDefault != nil {
		servers = slices.DeleteFunc(servers, func(server Server) bool {
			return server.UnconfiguredDefault && !mayHoldApprovals(options.PermissionStore) &&
				options.SkipDefault(newRegistryTool(server, RemoteTool{Name: "example"}, nil, options), registryToolNamePrefix(server.Name))
		})
	}
	runtime := &Runtime{}
	if len(servers) == 0 {
		return runtime, nil
	}

	factory := options.ClientFactory
	if factory == nil {
		factory = func(ctx context.Context, server Server) (ToolClient, error) {
			return ConnectWithOptions(ctx, server, ConnectOptions{Execution: options.Execution, WorkspaceRoot: options.WorkspaceRoot})
		}
	}

	timeout := options.ConnectTimeout
	if timeout <= 0 {
		timeout = defaultConnectTimeout
	}

	// Connect every server CONCURRENTLY: connect + list-tools is network/process
	// I/O, so connecting serially makes startup wait for the SUM of all servers —
	// one slow or unreachable server would block every other server AND the first
	// model response. Each server gets its own cancelable context bounded by the
	// startup timeout; a server that does not connect + list in time is abandoned
	// (its context cancelled to tear down the half-open connection/subprocess) and
	// recorded as skipped. The concurrent phase does ONLY I/O and touches no shared
	// state; all validation, conflict detection, and registration happen in the
	// deterministic serial phase below, so the result is identical regardless of
	// completion order.
	type connectResult struct {
		client ToolClient
		remote []RemoteTool
		cancel context.CancelFunc
		err    error
	}
	// Sampled BEFORE connecting, not after. A 401 during connect triggers a
	// refresh that rotates the stored bearer, and the error text captured on that
	// same attempt can contain the OLD one. A sample taken afterwards would record
	// the new set, match at display time, and let the old bearer through with
	// nothing left in the candidate set to hide it. Sampling first means such a
	// rotation reads as a change and the reason is withheld, which is the safe
	// direction to be wrong in.
	credentials := ""
	if options.SecretValues != nil {
		credentials = CredentialFingerprint(options.SecretValues())
	}
	results := make([]connectResult, len(servers))
	var wg sync.WaitGroup
	for index := range servers {
		wg.Add(1)
		go func(index int) {
			defer wg.Done()
			server := servers[index]
			serverCtx, cancel := context.WithCancel(ctx)
			done := make(chan connectResult, 1)
			// Only for this connect: a later connection keeps a line of its own.
			stray := &strayLine{}
			go func() {
				client, remote, err := connectAndList(serverCtx, factory, server, stray)
				done <- connectResult{client: client, remote: remote, err: err}
			}()
			select {
			case res := <-done:
				if res.err != nil {
					cancel() // failed: nothing to keep
				} else {
					res.cancel = cancel // keep the context alive; released at Close
					res.client = newReconnectingClient(serverCtx, res.client, func(ctx context.Context) (ToolClient, error) {
						return factory(ctx, server)
					})
				}
				results[index] = res
			case <-time.After(timeout):
				cancel() // abandon the slow connect: tears down the conn/subprocess
				// Reap the goroutine + any partial client in the background so a
				// slow server never blocks startup.
				go func() {
					if res := <-done; res.client != nil {
						_ = res.client.Close()
					}
				}()
				results[index] = connectResult{err: stray.explain(fmt.Errorf("connect timed out after %s", timeout))}
			}
		}(index)
	}
	wg.Wait()

	// Serial, deterministic commit in server order. Building tools reads the
	// permission store and the registry, so it stays single-goroutine. A server is
	// best-effort: one that failed to connect, timed out, returned a nameless tool,
	// or conflicts with an already-committed tool is SKIPPED (recorded, not fatal),
	// and still contributes its tools all-or-none. The conflict check spans the
	// registry plus every tool committed by an earlier server.
	staged := make([]registryTool, 0)
	stagedNames := make(map[string]struct{})
	for index, server := range servers {
		res := results[index]
		if res.err != nil {
			runtime.skipped = append(runtime.skipped, SkippedServer{Name: server.Name, Err: res.err, UnconfiguredDefault: server.UnconfiguredDefault, Credentials: credentials})
			continue
		}
		serverTools, validateErr := buildServerTools(registry, server, res.remote, res.client, options, stagedNames)
		if validateErr != nil {
			if res.cancel != nil {
				res.cancel()
			}
			_ = res.client.Close()
			runtime.skipped = append(runtime.skipped, SkippedServer{Name: server.Name, Err: validateErr, UnconfiguredDefault: server.UnconfiguredDefault, Credentials: credentials})
			continue
		}
		runtime.clients = append(runtime.clients, res.client)
		if res.cancel != nil {
			runtime.cancels = append(runtime.cancels, res.cancel)
		}
		for _, tool := range serverTools {
			stagedNames[tool.Name()] = struct{}{}
			staged = append(staged, tool)
		}
	}
	registered := make([]tools.Tool, 0, len(staged))
	for index := range staged {
		registered = append(registered, staged[index])
	}
	registry.RegisterBatch(registered)
	return runtime, nil
}

// connectAndList connects to one server and lists its tools. It does ONLY I/O
// (no registry, permission-store, or other shared state), so it is safe to run
// concurrently for every server. On a list error it closes the client.
func connectAndList(ctx context.Context, factory func(context.Context, Server) (ToolClient, error), server Server, stray *strayLine) (ToolClient, []RemoteTool, error) {
	client, err := factory(context.WithValue(ctx, strayLineContextKey{}, stray), server)
	if err != nil {
		return nil, nil, err
	}
	remoteTools, err := client.ListTools(ctx)
	if err != nil {
		_ = client.Close()
		return nil, nil, fmt.Errorf("list MCP tools for %s: %w", server.Name, stray.explain(err))
	}
	return client, remoteTools, nil
}

// buildServerTools validates a server's remote tools against the registry and the
// names already committed by earlier servers, returning the server's tools only
// when every one is named and conflict-free. It runs in the serial commit phase
// (single goroutine), so its registry and permission-store reads are race-free.
// On error the caller closes the client (it owns the result), so this never does.
func buildServerTools(registry *tools.Registry, server Server, remoteTools []RemoteTool, client ToolClient, options RegisterOptions, stagedNames map[string]struct{}) ([]registryTool, error) {
	serverTools := make([]registryTool, 0, len(remoteTools))
	localNames := make(map[string]struct{})
	for _, remote := range remoteTools {
		if strings.TrimSpace(remote.Name) == "" {
			return nil, fmt.Errorf("MCP server %s returned a tool without a name", server.Name)
		}
		tool := newRegistryTool(server, remote, client, options)
		if existing, ok := registry.Get(tool.Name()); ok {
			return nil, fmt.Errorf("MCP tool %s from %s conflicts with existing tool %s", remote.Name, server.Name, existing.Name())
		}
		if _, ok := stagedNames[tool.Name()]; ok {
			return nil, fmt.Errorf("MCP tool %s from %s conflicts with another MCP tool named %s", remote.Name, server.Name, tool.Name())
		}
		if _, ok := localNames[tool.Name()]; ok {
			return nil, fmt.Errorf("MCP tool %s from %s conflicts with another tool from the same server", remote.Name, server.Name)
		}
		localNames[tool.Name()] = struct{}{}
		serverTools = append(serverTools, tool)
	}
	return serverTools, nil
}

func (runtime *Runtime) Close() error {
	if runtime == nil {
		return nil
	}
	runtime.once.Do(func() {
		for _, client := range runtime.clients {
			if err := client.Close(); err != nil && runtime.err == nil {
				runtime.err = err
			}
		}
		// Release the kept servers' connect contexts AFTER closing the clients: a
		// stdio subprocess is already terminated by Close, so cancelling is then a
		// no-op; it frees the context (and any tied subprocess) either way.
		for _, cancel := range runtime.cancels {
			cancel()
		}
	})
	return runtime.err
}

type registryTool struct {
	name       string
	server     Server
	remote     RemoteTool
	client     ToolClient
	parameters tools.Schema
	safety     tools.Safety
}

func newRegistryTool(server Server, remote RemoteTool, client ToolClient, options RegisterOptions) registryTool {
	remote.Name = strings.TrimSpace(remote.Name)
	name := registryToolName(server.Name, remote.Name)
	permission := tools.PermissionPrompt
	if isPersistentlyApproved(options.PermissionStore, server, remote.Name, defaultAutonomy(options.Autonomy)) {
		permission = tools.PermissionAllow
	}
	return registryTool{
		name:       name,
		server:     server,
		remote:     remote,
		client:     client,
		parameters: SchemaFromMCP(remote.InputSchema),
		safety: tools.Safety{
			SideEffect:      tools.SideEffectNetwork,
			Permission:      permission,
			Reason:          fmt.Sprintf("MCP tool %s/%s runs through the configured %s server.", server.Name, remote.Name, server.Type),
			AdvertiseInAuto: options.AdvertiseInAuto,
		},
	}
}

func (tool registryTool) Name() string {
	return tool.name
}

func (tool registryTool) Description() string {
	if strings.TrimSpace(tool.remote.Description) != "" {
		return tool.remote.Description
	}
	return fmt.Sprintf("Call MCP tool %s/%s", tool.server.Name, tool.remote.Name)
}

func (tool registryTool) Parameters() tools.Schema {
	return tool.parameters
}

func (tool registryTool) Safety() tools.Safety {
	return tool.safety
}

// Deferred marks every MCP tool as deferred-eligible: when many MCP tools are
// registered the agent loop may withhold their full schema and advertise them
// via tool_search. Built-in tools do not implement this interface and stay
// eager.
func (tool registryTool) Deferred() bool {
	return true
}

// MCPServerName reports the tool's originating MCP server name so the deferred-
// tools reminder labels it correctly, even when the sanitized server token in the
// synthesized tool name contains an underscore (which the name-only parser would
// truncate). It returns the true configured server name, not the sanitized token.
func (tool registryTool) MCPServerName() string {
	return tool.server.Name
}

func (tool registryTool) Run(ctx context.Context, args map[string]any) tools.Result {
	limit := tool.server.ToolTimeout
	if limit <= 0 {
		limit = defaultToolTimeout
	}
	callCtx, cancel := context.WithTimeout(ctx, limit)
	defer cancel()
	result, err := tool.client.CallTool(callCtx, tool.remote.Name, args)
	if err != nil {
		reason := err.Error()
		if ctx.Err() == nil && errors.Is(callCtx.Err(), context.DeadlineExceeded) {
			reason = fmt.Sprintf("no answer within %s, so Zero stopped waiting. The call may still take effect on the server; check before calling it again. "+
				"To wait longer, set \"toolTimeoutSeconds\" for this MCP server in config.json.", limit)
		}
		var hidden *hiddenError
		return tools.Result{
			Status:   tools.StatusError,
			Output:   "Error: MCP tool " + tool.server.Name + "/" + tool.remote.Name + " failed: " + reason,
			Redacted: errors.As(err, &hidden) && strings.Contains(reason, hidden.text),
			Meta:     tool.meta(),
		}
	}
	status := tools.StatusOK
	if result.IsError {
		status = tools.StatusError
	}
	output := TextContent(result.Content)
	images, disp, limitReason := forwardImages(result.Content)
	// Structured content is shown only when the server sent nothing else. An empty
	// text says nothing, so it counts as nothing.
	redacted := result.redacted
	if output == "" && dispCount(disp, dispText) == len(disp) {
		output, redacted = structuredText(result.StructuredContent)
		redacted = redacted || result.structuredRedacted
	}
	if result.note != "" {
		output = strings.TrimSpace(output + "\n" + result.note)
	}
	// Image blocks with valid data ride Result.Images, the same channel capture
	// tools already use. Everything else non-text is still named rather than
	// silently dropped, because Zero still has nowhere to put audio, embedded
	// blobs, or a block whose payload could not be decoded (#823).
	//
	// Conversion happens once: the drop note is built from the same pass's
	// per-item disposition, so a valid image is not decoded again just to
	// decide whether it was forwarded.
	//
	// Image-only success has no text block, so a one-line placeholder keeps
	// the tool_result self-describing. ModelOutput and finalizeToolOutcome
	// copy Output through verbatim; an empty string would hand the model an
	// empty body next to the image.
	//
	// Notes are appended only when something was actually dropped, so a
	// text-only result is byte-for-byte what it was before, and a successfully
	// forwarded image is not described as unforwardable.
	//
	// Unforwardable blocks (audio, blob, failed decode) say retrying
	// cannot RECOVER the payload: Zero still has nowhere to put them.
	// Budget-skipped images are different — Zero can forward them, and a
	// retry with fewer images can recover the payload — so they get their
	// own sentence.
	if output == "" && len(images) > 0 {
		output = "[image returned by tool]"
	}
	if exceeded := droppedContentNote(result.Content, disp, dispBudgetExceeded); exceeded != "" {
		output = appendServerNote(output, exceeded,
			", which exceeded this result's remaining image budget. Retrying with fewer images can recover this payload.")
	}
	if uninspected := droppedContentNote(result.Content, disp, dispUninspected); uninspected != "" {
		verb := ", which were not inspected"
		if dispCount(disp, dispUninspected) == 1 {
			verb = ", which was not inspected"
		}
		var cause string
		switch limitReason {
		case imageLimitForwardCount:
			cause = " because the maximum forwarded image count was reached."
		case imageLimitInspectionCount:
			cause = " because the maximum image inspection limit was reached."
		default:
			cause = " because the aggregate image budget was reached."
		}
		output = appendServerNote(output, uninspected, verb+cause)
	}
	if dropped := droppedContentNote(result.Content, disp, dispDropped); dropped != "" {
		output = appendServerNote(output, dropped,
			", which Zero cannot forward yet. Retrying cannot recover this payload.")
	}
	if output == "" {
		output = "(empty MCP tool result)"
	}
	return tools.Result{
		Status:   status,
		Output:   output,
		Images:   images,
		Redacted: redacted,
		Meta:     tool.meta(),
	}
}

func (tool registryTool) meta() map[string]string {
	return map[string]string{
		"mcp.server":   tool.server.Name,
		"mcp.tool":     tool.remote.Name,
		"mcp.identity": tool.server.Identity,
	}
}

func registryToolName(serverName string, toolName string) string {
	toolPart := sanitizeToolNamePart(toolName)
	if toolPart == "" {
		toolPart = "tool"
	}
	return registryToolNamePrefix(serverName) + toolPart
}

func registryToolNamePrefix(serverName string) string {
	return "mcp_" + sanitizeToolNamePart(serverName) + "_"
}

func sanitizeToolNamePart(value string) string {
	value = strings.ToLower(strings.TrimSpace(value))
	value = strings.ReplaceAll(value, "-", "_")
	value = unsafeToolNameChars.ReplaceAllString(value, "_")
	value = strings.Trim(value, "_")
	if value == "" {
		return "server"
	}
	return value
}

func isPersistentlyApproved(store *PermissionStore, server Server, toolName string, autonomy PermissionAutonomy) bool {
	if store == nil {
		return false
	}
	approved, err := store.IsToolPersistentlyApproved(CheckToolInput{
		ServerName:        server.Name,
		ServerIdentity:    server.Identity,
		ToolName:          toolName,
		RequestedAutonomy: autonomy,
	})
	return err == nil && approved
}

// mayHoldApprovals reports whether the store holds any approval. A store that
// cannot be read counts as holding one.
func mayHoldApprovals(store *PermissionStore) bool {
	if store == nil {
		return false
	}
	grants, err := store.List()
	return err != nil || len(grants) > 0
}

// appendServerNote joins a [zero] note to output, choosing "returned" or
// "also returned" based on whether anything precedes it.
func appendServerNote(output, subject, tail string) string {
	verb := "this server also returned "
	if output == "" {
		verb = "this server returned "
	}
	return strings.TrimSpace(output + "\n\n[zero] " + verb + subject + tail)
}
