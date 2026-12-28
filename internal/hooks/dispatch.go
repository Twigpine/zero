package hooks

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"slices"
	"strings"
	"time"

	"github.com/Twigpine/zero/internal/execution"
	"github.com/Twigpine/zero/internal/sandbox"
)

// defaultHookTimeout bounds a single hook command so a hung or slow hook cannot
// stall the agent indefinitely.
const defaultHookTimeout = 30 * time.Second

// DispatchInput describes one lifecycle point at which hooks may run.
type DispatchInput struct {
	Event      Event
	ToolName   string // for beforeTool/afterTool matching
	ToolCallID string
	// Payload is serialized to JSON and written to each hook command's stdin so a
	// hook can inspect the tool call, its result, or session context.
	Payload any
}

// DispatchOutcome reports what happened for one Dispatch call.
type DispatchOutcome struct {
	Ran       int    // hooks that executed
	Blocked   bool   // a blocking-event hook exited non-zero, vetoing the action
	BlockedBy string // ID of the hook that blocked (empty unless Blocked)
	Reason    string // the blocking hook's stderr/stdout, for surfacing to the model
	// Messages collects the output (stdout, else stderr) of each hook that
	// produced any, in run order. afterTool validators use this to feed results
	// (e.g. a formatter diff or vet warning) back to the model on the tool result.
	//
	// PRESENTATION TEXT, NOT A NOTICE CHANNEL, and it no longer carries notices at
	// all. hookMessage used to fold them in so afterTool got both on one line;
	// that made the disclosure arrive twice once the typed slice was composed by
	// every surface. Enforcement disclosures are on Notices, for both hook phases.
	// A caller that only wants to know what the sandbox did must read that:
	// delivering this slice would put every successful hook's routine logging into
	// the model's context.
	Messages []string
	// Notices carries only the enforcement disclosures, one entry per notice, in
	// run order across every hook that ran.
	//
	// Separate from Messages because they answer different questions and have
	// different audiences. A notice says the hook ran under a weakened token,
	// which the model and the operator both need; the hook's own output is for
	// afterTool validators that asked to be heard. Appended as each hook runs,
	// rather than read off the final result, so a disclosure from a hook that
	// already ran survives a later hook's veto ending the chain.
	Notices []string
}

type commandResult struct {
	ExitCode int
	Stdout   string
	Stderr   string
	Err      error // set when the command could not be executed (not a non-zero exit)
	TimedOut bool  // the hook started but its deadline/cancellation fired before it returned
	// Notices carries the enforcement disclosures the execution runner attached.
	//
	// Same reason as the plugin path: the generic execution contract is not
	// transport-only. Enforcement.Notices says what the sandbox actually did, and
	// a projection that keeps only stdout, stderr and an exit code drops it, so a
	// hook ran under a weakened token with nothing said about it.
	Notices []string
}

// commandRunner executes one hook command. It is injectable so the dispatch
// logic can be tested without spawning processes.
type commandRunner func(ctx context.Context, command string, args []string, stdin []byte, cwd string, env []string) commandResult

// DispatcherOptions configures a Dispatcher. ConfigError is set when
// hooks.json exists but could not be loaded; Dispatch blocks beforeTool rather
// than running with an unknown policy.
type DispatcherOptions struct {
	Config      Config
	ConfigError string            // set when hooks.json exists but could not be loaded
	Audit       *AuditStore       // optional; when set, every run is recorded
	Cwd         string            // working directory for hook commands
	Env         []string          // extra environment entries appended to the process env
	Timeout     time.Duration     // per-command timeout (defaults to defaultHookTimeout)
	Execution   *execution.Runner // routes hook subprocesses through sandbox policy
	now         func() time.Time
	run         commandRunner
}

// Dispatcher selects and runs the hooks configured for a lifecycle event,
// recording each run to the audit store. A beforeTool hook that exits non-zero
// blocks the tool; hooks for other events are advisory (failures are recorded
// but do not interrupt the run).
type Dispatcher struct {
	config      Config
	configError string
	audit       *AuditStore
	cwd         string
	env         []string
	timeout     time.Duration
	now         func() time.Time
	run         commandRunner
}

// NewDispatcher builds a Dispatcher. A zero/empty config yields a dispatcher that
// runs nothing, so callers can always construct one unconditionally.
func NewDispatcher(options DispatcherOptions) *Dispatcher {
	timeout := options.Timeout
	if timeout <= 0 {
		timeout = defaultHookTimeout
	}
	now := options.now
	if now == nil {
		now = time.Now
	}
	run := options.run
	if run == nil {
		if options.Execution != nil {
			run = executionCommandRunner(options.Execution)
		} else {
			run = execCommandRunner
		}
	}
	return &Dispatcher{
		config:      options.Config,
		configError: options.ConfigError,
		audit:       options.Audit,
		cwd:         options.Cwd,
		env:         options.Env,
		timeout:     timeout,
		now:         now,
		run:         run,
	}
}

func executionCommandRunner(runner *execution.Runner) commandRunner {
	return func(ctx context.Context, command string, args []string, stdin []byte, cwd string, env []string) commandResult {
		result := runner.ExecuteCaptured(ctx, execution.CapturedRequest{
			Request: execution.Request{
				Origin:           execution.OriginHook,
				Mode:             execution.ModeCaptured,
				Command:          execution.Command{Name: command, Args: append([]string(nil), args...), Env: env},
				WorkingDirectory: cwd,
				WorkspaceRoots:   []string{cwd},
				Approval:         execution.ApprovalContext{PolicyVersion: execution.PolicyVersion},
			},
			Stdin: stdin,
		})
		exitCode := -1
		if result.Outcome.Exit != nil {
			exitCode = result.Outcome.Exit.Code
		}
		stderr := result.Stderr
		if stderr == "" && result.Outcome.Denial != nil {
			stderr = result.Outcome.Denial.Reason
		}
		commandErr := error(nil)
		switch result.Outcome.Kind {
		case execution.OutcomeSandboxSetupFailure, execution.OutcomeExecutableNotFound:
			commandErr = result.Err
		}
		return commandResult{
			ExitCode: exitCode,
			Stdout:   result.Stdout,
			Stderr:   stderr,
			Err:      commandErr,
			TimedOut: result.Outcome.Kind == execution.OutcomeTimedOut,
			// One shared decision: see Outcome.AppliedEnforcementNotices. A setup
			// failure or a missing executable launched no hook child, so the notice
			// would describe a token trade nobody made.
			Notices: result.Outcome.AppliedEnforcementNotices(),
		}
	}
}

// blocksOn reports whether a non-zero exit for this event should veto the action.
// Only beforeTool gates the tool; other events are observational.
func blocksOn(event Event) bool {
	return event == EventBeforeTool
}

// HasHooks reports whether any hook can run.
func (dispatcher *Dispatcher) HasHooks() bool {
	if dispatcher == nil || !dispatcher.config.Enabled {
		return false
	}
	return slices.ContainsFunc(dispatcher.config.Hooks, func(hook Definition) bool { return hook.Enabled })
}

// WatchesTool reports whether a hook runs before or after calls of the tool.
func (dispatcher *Dispatcher) WatchesTool(toolName string) bool {
	if dispatcher == nil {
		return false
	}
	for _, event := range []Event{EventBeforeTool, EventAfterTool} {
		if len(Select(dispatcher.config, SelectInput{Event: event, ToolName: toolName})) > 0 {
			return true
		}
	}
	return false
}

// Dispatch runs every enabled hook configured for the input event (and matcher,
// for tool events). It returns once all hooks have run, or early if a blocking
// hook vetoes the action.
func (dispatcher *Dispatcher) Dispatch(ctx context.Context, input DispatchInput) DispatchOutcome {
	outcome := DispatchOutcome{}
	if dispatcher == nil {
		return outcome
	}
	if dispatcher.configError != "" {
		// The config file exists but could not be read or parsed. The policy it
		// contained is unknown; block a blocking event rather than selecting from
		// an empty/partial config. Advisory events can still run the valid layers.
		if blocksOn(input.Event) {
			outcome.Blocked = true
			outcome.BlockedBy = "hook-config"
			outcome.Reason = "hook config could not be loaded: " + dispatcher.configError
			return outcome
		}
	}
	selected := Select(dispatcher.config, SelectInput{Event: input.Event, ToolName: input.ToolName})
	if len(selected) == 0 {
		return outcome
	}

	payload, err := json.Marshal(input.Payload)
	if err != nil {
		payload = nil
	}

	for _, hook := range selected {
		command := Command{Command: hook.Command, Args: hook.Args}
		dispatcher.recordStarted(hook, input, command)

		started := dispatcher.now()
		result := dispatcher.runWithTimeout(ctx, hook, payload)
		durationMs := int(dispatcher.now().Sub(started) / time.Millisecond)
		outcome.Ran++

		status, blocked := classifyResult(input.Event, result)
		dispatcher.recordCompleted(hook, input, status, result, durationMs)

		if message := hookMessage(result); message != "" {
			outcome.Messages = append(outcome.Messages, message)
		}
		// Appended per hook rather than read off the final result, so hook A's
		// disclosure is not lost when hook B stops the chain. A notice describes
		// something that ALREADY happened.
		for _, notice := range result.Notices {
			if strings.TrimSpace(notice) != "" {
				outcome.Notices = append(outcome.Notices, notice)
			}
		}

		if blocked {
			outcome.Blocked = true
			outcome.BlockedBy = hook.ID
			outcome.Reason = blockCause(result)
			// Stop on the first veto: the action is already denied.
			return outcome
		}
	}
	return outcome
}

func (dispatcher *Dispatcher) runWithTimeout(ctx context.Context, hook Definition, stdin []byte) commandResult {
	runCtx, cancel := context.WithTimeout(ctx, dispatcher.timeout)
	defer cancel()
	env := sandbox.ScrubSensitiveEnv(append(os.Environ(), dispatcher.env...))
	result := dispatcher.run(runCtx, hook.Command, hook.Args, stdin, dispatcher.cwd, env)
	// A deadline or cancellation that fired while the hook was running is distinct
	// from a launch failure: the hook DID start, we just never got its verdict.
	// classifyResult must fail CLOSED on this for a blocking event — a hung policy
	// hook cannot be allowed to wave the tool through.
	if runCtx.Err() != nil {
		result.TimedOut = true
	}
	return result
}

// classifyResult maps a command result to an audit status and whether it vetoes
// the action. A command that ran and exited non-zero blocks a beforeTool hook; a
// command that could not be executed at all is an error but never blocks (a
// missing hook binary must not wedge every tool call).
func classifyResult(event Event, result commandResult) (AuditStatus, bool) {
	// A hook that started but was killed by its deadline (or a cancellation) never
	// returned a verdict. For a blocking event we must fail CLOSED and veto: a
	// hung beforeTool policy hook cannot be treated as approval.
	if result.TimedOut {
		if blocksOn(event) {
			return AuditBlocked, true
		}
		return AuditError, false
	}
	if result.Err != nil {
		if blocksOn(event) {
			return AuditBlocked, true
		}
		return AuditError, false
	}
	if result.ExitCode != 0 {
		if blocksOn(event) {
			return AuditBlocked, true
		}
		return AuditError, false
	}
	return AuditCompleted, false
}

// hookMessage returns the output worth surfacing from a hook run: stdout when
// present, else stderr. Empty when the hook produced no output.
// STDOUT OR STDERR, AND NOTHING ELSE. The enforcement notices used to be
// prepended here as well, so that afterTool got the disclosure and its own output
// on one line. That was the only delivery available when this was written, and it
// is not any more: the notices travel typed on DispatchOutcome.Notices, and the
// agent loop merges them into ToolResult.EnforcementNotices for beforeTool and
// afterTool alike.
//
// Keeping the fold as well made the same disclosure arrive twice, once from the
// typed slice that every surface composes and once inside the hook feedback block
// in the body. The two writers carry the identical fixed string, so the model saw
// it doubled and a bash or exec card showed it in both the furniture and the body.
// One owner per fact, and for a notice that owner is the typed slice.
func hookMessage(result commandResult) string {
	message := strings.TrimSpace(result.Stdout)
	if message == "" {
		message = strings.TrimSpace(result.Stderr)
	}
	return message
}

// blockCause explains a veto in the hook's own words, and says nothing about
// enforcement.
//
// THE SAME RULE AS hookMessage. The blocking hook's notices used to be folded in
// here as well, from before the typed slice existed, and Dispatch had already
// appended them to DispatchOutcome.Notices, so a hook that vetoed while running
// without write confinement put one disclosure on two channels. The one consumer
// made up for it by dropping every notice whose text appeared anywhere in the
// reason, which also dropped an EARLIER hook's disclosure whenever the blocking
// hook's output happened to quote it. The notice now travels on the typed slice
// only, whichever hook in the chain produced it. Reported by CodeRabbit.
func blockCause(result commandResult) string {
	if result.TimedOut {
		if trimmed := strings.TrimSpace(result.Stderr); trimmed != "" {
			return "hook timed out: " + trimmed
		}
		return "hook timed out before returning a verdict"
	}
	for _, candidate := range []string{result.Stderr, result.Stdout} {
		if trimmed := strings.TrimSpace(candidate); trimmed != "" {
			return trimmed
		}
	}
	return "hook exited non-zero"
}

func (dispatcher *Dispatcher) recordStarted(hook Definition, input DispatchInput, command Command) {
	if dispatcher.audit == nil {
		return
	}
	_, _ = dispatcher.audit.AppendStarted(AppendStartedInput{
		HookID:     hook.ID,
		Event:      input.Event,
		Matcher:    hook.Matcher,
		ToolCallID: input.ToolCallID,
		Commands:   []AuditCommand{command},
	})
}

func (dispatcher *Dispatcher) recordCompleted(hook Definition, input DispatchInput, status AuditStatus, result commandResult, durationMs int) {
	if dispatcher.audit == nil {
		return
	}
	_, _ = dispatcher.audit.AppendCompleted(AppendCompletedInput{
		HookID:     hook.ID,
		Event:      input.Event,
		Matcher:    hook.Matcher,
		ToolCallID: input.ToolCallID,
		Status:     status,
		Results: []AuditResult{{
			ExitCode: result.ExitCode,
			Stdout:   result.Stdout,
			Stderr:   result.Stderr,
			// The notice is not in stdout or stderr by design, so the durable record
			// has to carry it or the fact ends with the dispatch result.
			EnforcementNotices: append([]string(nil), result.Notices...),
		}},
		DurationMs: durationMs,
	})
}

// execCommandRunner runs a hook command directly (no shell), feeding the JSON
// payload on stdin and capturing stdout/stderr. A non-zero exit is reported via
// ExitCode (not Err); Err is reserved for commands that could not be launched.
func execCommandRunner(ctx context.Context, command string, args []string, stdin []byte, cwd string, env []string) commandResult {
	cmd := exec.CommandContext(ctx, command, args...)
	cmd.Dir = cwd
	cmd.Env = env
	if len(stdin) > 0 {
		cmd.Stdin = bytes.NewReader(stdin)
	}
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	err := execution.RunCommand(ctx, cmd)
	result := commandResult{Stdout: stdout.String(), Stderr: stderr.String()}
	if err == nil {
		return result
	}
	if exitErr, ok := execution.AsPureExitError(err); ok {
		result.ExitCode = exitErr.ExitCode()
		return result
	}
	// Could not launch (binary missing, timeout, etc.).
	result.ExitCode = -1
	result.Err = err
	return result
}
