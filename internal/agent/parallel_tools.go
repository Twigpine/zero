package agent

import (
	"context"
	"strings"
	"sync"

	"github.com/Twigpine/zero/internal/sandbox"
	"github.com/Twigpine/zero/internal/tools"
)

// Parallel read-ahead for tool batches. When a turn requests several
// independent lookups (read_file + grep + glob is the common shape), executing
// them one after another serializes pure I/O waits. A consecutive run of
// capability-safe read-only calls is executed concurrently instead; results are
// then consumed in the original call order, so guard counters, message
// ordering, abort semantics, and the surface's call/result event pairing match
// sequential execution.
//
// What can differ is how many calls RAN. A run executes before the guard
// consumes its first result, so a halt on an earlier call can leave up to
// maxParallelReadTools-1 siblings already executed. The guard bounds count
// consumed results, not executions, and the extra executions are reads by the
// eligibility rule below; closeOutRemaining records them without feeding the
// guard. Reported by @jatmn.
//
// Runs never span a mutating call: a
// read that follows a write must observe the write, so eligibility is decided
// per consecutive run, not per batch.
//
// Eligibility uses the PR5 tool-effect contract (tools.CapabilitiesOf):
//
//	Effect == ReadOnly
//	AND ThreadSafe == true
//	AND auto-allowed (no interactive permission prompt on the hot path)
//	    (for a shell command: allowed by the run's mode, a grant or the sandbox)
//	AND no resource-key conflict with an earlier call in the same concurrent window
//
// The contract is asked per call (tools.CapabilitiesForCall), because a shell
// command is a read or a write depending on what it says.
//
// Unknown, mutators, interactive tools, and non-thread-safe reads stay
// sequential. Empty resource keys do not conflict (ThreadSafe is the safety
// gate); shared non-empty keys force a batch boundary.

// maxParallelReadTools bounds concurrent read-only tool executions in a turn.
const maxParallelReadTools = 8

// precomputedToolResult is one parallel read-ahead execution, keyed back to
// its batch index by the caller.
type precomputedToolResult struct {
	result   ToolResult
	abortErr error
	// completed records whether this call PRODUCED a result, which is a
	// different question from whether it asks the enclosing run to stop.
	//
	// A cancelled permission request is both: executeToolCall builds the
	// cancellation result, with its call ID, its message and its denial category,
	// and returns it together with ErrPermissionApprovalCanceled. Reading the
	// error as "never started" throws that result away, and the transcript then
	// denies that permission handling happened at all.
	completed bool
	// permissions are the permission events of the call. They are passed on when
	// the result is consumed, so they come between the call and its result.
	permissions []PermissionEvent
}

// parallelSafeToolCall reports whether call may run concurrently with its
// neighbors under the PR5 capability contract. Loop-intercepted tools
// (ask_user, request_permissions) and tool_search (mutates the deferred-tool
// set) always stay sequential.
func parallelSafeToolCall(registry *tools.Registry, call ToolCall, options Options) bool {
	switch call.Name {
	case "ask_user", tools.RequestPermissionsToolName, tools.ToolSearchToolName:
		return false
	}
	tool, found := registry.Get(call.Name)
	if !found {
		return false
	}
	args, ok := decodeCallArgs(call)
	if !ok {
		return false
	}
	caps := tools.CapabilitiesForCall(tool, args)
	// Fail-closed: only audited concurrent-safe pure reads.
	if caps.Effect != tools.EffectReadOnly || !caps.ThreadSafe {
		return false
	}
	if isShellCommandTool(call.Name) {
		return shellCallRunsUnasked(tool, call, args, options)
	}
	return effectivePermission(tool, args) == tools.PermissionAllow
}

// shellCallRunsUnasked reports whether executeToolCall runs a shell call without
// asking and with the sandbox permissions it has. Hooks on shell commands see
// one command end before the next one starts, so with such a hook the calls stay
// sequential.
func shellCallRunsUnasked(tool tools.Tool, call ToolCall, args map[string]any, options Options) bool {
	if options.Hooks.WatchesTool(call.Name) {
		return false
	}
	permissionMode := NormalizePermissionMode(options.PermissionMode)
	fullAuto := permissionMode == PermissionModeFullAuto
	if options.Sandbox == nil {
		return fullAuto
	}
	// An approved prefix takes the command out of the sandbox.
	if _, approved, _ := matchCommandPrefix(call.Name, args, options); approved && !fullAuto {
		return false
	}
	decision := options.Sandbox.Evaluate(context.Background(), sandboxRequest(call.Name, tool, args, fullAuto, permissionMode, options))
	return decision.Action == sandbox.ActionAllow && (fullAuto || decision.AutoAllowed || decision.GrantMatched)
}

// decodeCallArgs decodes tool call JSON arguments. Returns false on malformed
// input so the call stays sequential (never panics into the parallel path).
func decodeCallArgs(call ToolCall) (map[string]any, bool) {
	args := map[string]any{}
	if call.Arguments == "" {
		return args, true
	}
	if err := decodeToolArguments(call.Arguments, &args); err != nil {
		return nil, false
	}
	return args, true
}

// resourceKeysForCall returns the conflict keys for a call, or nil when the
// tool has no ResourceKeys function / no keys for these args.
func resourceKeysForCall(registry *tools.Registry, call ToolCall) []string {
	tool, found := registry.Get(call.Name)
	if !found {
		return nil
	}
	args, ok := decodeCallArgs(call)
	if !ok {
		return nil
	}
	caps := tools.CapabilitiesForCall(tool, args)
	if caps.ResourceKeys == nil {
		return nil
	}
	return caps.ResourceKeys(args)
}

// resourceKeysConflict reports whether two key sets share any non-empty key.
// Empty key sets never conflict: ThreadSafe is the eligibility gate; keys only
// refine conflict detection among tools that declare specific resources.
func resourceKeysConflict(a, b []string) bool {
	if len(a) == 0 || len(b) == 0 {
		return false
	}
	seen := make(map[string]struct{}, len(a))
	for _, key := range a {
		if key == "" {
			continue
		}
		seen[key] = struct{}{}
	}
	for _, key := range b {
		if key == "" {
			continue
		}
		if _, ok := seen[key]; ok {
			return true
		}
	}
	return false
}

// extendParallelRun returns the exclusive end index of a consecutive parallel-
// safe run starting at start. The run stops before the first call that is not
// parallel-safe or that conflicts on resource keys with any earlier call in
// the same window (so two read_file calls on the same path stay sequential).
func extendParallelRun(registry *tools.Registry, calls []ToolCall, start int, options Options) int {
	if start >= len(calls) || !parallelSafeToolCall(registry, calls[start], options) {
		return start
	}
	end := start + 1
	keysWindow := [][]string{resourceKeysForCall(registry, calls[start])}
	for end < len(calls) {
		if !parallelSafeToolCall(registry, calls[end], options) {
			break
		}
		nextKeys := resourceKeysForCall(registry, calls[end])
		conflict := false
		for _, prev := range keysWindow {
			if resourceKeysConflict(prev, nextKeys) {
				conflict = true
				break
			}
		}
		if conflict {
			break
		}
		keysWindow = append(keysWindow, nextKeys)
		end++
	}
	return end
}

// executeParallelReadBatch runs calls[start:end] concurrently (bounded by
// maxParallelReadTools) and returns results indexed relative to start. The
// execution-side callbacks that can fire inside executeToolCall never run at the
// same time (the pre-batch serial loop never had two in flight at once). A
// permission prompt (a sandbox preflight can demand one even for an auto-allowed
// read) must never appear twice at once on an interactive front-end, so prompts
// wait behind a mutex. OnPermission event handlers append to shared
// session-recording state without their own locking, so the events are returned
// with the result, for the loop to pass on in the order of the calls.
func executeParallelReadBatch(ctx context.Context, registry *tools.Registry, calls []ToolCall, start, end int, permissionMode PermissionMode, options Options) []precomputedToolResult {
	batchOptions := options
	var callbackMutex sync.Mutex
	if options.OnPermissionRequest != nil {
		inner := options.OnPermissionRequest
		batchOptions.OnPermissionRequest = func(ctx context.Context, request PermissionRequest) (PermissionDecision, error) {
			callbackMutex.Lock()
			defer callbackMutex.Unlock()
			return inner(ctx, request)
		}
	}

	results := make([]precomputedToolResult, end-start)
	semaphore := make(chan struct{}, maxParallelReadTools)
	var waitGroup sync.WaitGroup
	for index := start; index < end; index++ {
		semaphore <- struct{}{}
		// The run was cancelled while this call waited for its turn, so it never
		// starts, like a call behind a cancelled one outside of a batch.
		if index > start && ctx.Err() != nil {
			results[index-start].abortErr = ctx.Err()
			<-semaphore
			continue
		}
		waitGroup.Add(1)
		go func(index int) {
			defer waitGroup.Done()
			defer func() { <-semaphore }()
			var permissions []PermissionEvent
			callOptions := batchOptions
			if options.OnPermission != nil {
				callOptions.OnPermission = func(event PermissionEvent) {
					permissions = append(permissions, event)
				}
			}
			result, abortErr := executeToolCall(ctx, registry, calls[index], permissionMode, callOptions)
			// Recorded HERE, where both halves are in hand, rather than inferred later
			// from the error. A populated call ID is what every path that produced a
			// result sets and what a context cancellation before execution leaves
			// empty.
			results[index-start] = precomputedToolResult{
				result:      result,
				abortErr:    abortErr,
				completed:   strings.TrimSpace(result.ToolCallID) != "",
				permissions: permissions,
			}
		}(index)
	}
	waitGroup.Wait()
	return results
}
