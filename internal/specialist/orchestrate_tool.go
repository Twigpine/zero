package specialist

import (
	"context"
	"fmt"
	"strings"
	"sync"

	"github.com/Twigpine/zero/internal/streamjson"
	"github.com/Twigpine/zero/internal/tools"
)

const OrchestrateToolName = "orchestrate"

// PlanTaskMetaKey marks the progress events of a plan's tasks with the task id.
// The events of one call come from several children, told apart by SessionID.
const PlanTaskMetaKey = "plan_task"

// maxPlanReportChars is shared by the reports of all tasks in the final result.
const maxPlanReportChars = 48_000

type OrchestrateTool struct {
	executor Executor
}

func NewOrchestrateTool(executor Executor) *OrchestrateTool {
	return &OrchestrateTool{executor: executor}
}

// BindCall returns the tool for one call. It reads the specialist files once, so
// the plan that runs is the plan that was allowed.
func (tool *OrchestrateTool) BindCall() tools.Tool {
	bound := *tool
	load := bound.executor.Load
	if load == nil {
		load = Load
	}
	options := bound.executor.LoadOptions
	loaded := sync.OnceValues(func() (LoadResult, error) { return load(options) })
	bound.executor.Load = func(LoadOptions) (LoadResult, error) { return loaded() }
	return &bound
}

func (tool *OrchestrateTool) Name() string { return OrchestrateToolName }

func (tool *OrchestrateTool) Description() string {
	return "Run a plan of specialist tasks. Tasks without dependencies run side by side; a task listed in depends_on finishes first and its report is passed on. " +
		"Read-only specialists run in parallel. Specialists that can edit or run commands run one at a time in the workspace. " +
		"Returns the report of every task."
}

func (tool *OrchestrateTool) Parameters() tools.Schema {
	zero, one, parallel, tasks, retries := 0, 1, maxPlanParallel, 1, maxTaskRetries
	return tools.Schema{
		Type: "object",
		Properties: map[string]tools.PropertySchema{
			"tasks": {
				Type:        "array",
				Description: fmt.Sprintf("The tasks of the plan, at most %d.", maxPlanTasks),
				MinItems:    &tasks,
				Items: &tools.PropertySchema{
					Type: "object",
					Properties: map[string]tools.PropertySchema{
						"id":         {Type: "string", Description: "Short unique id, such as find-callers."},
						"agent":      {Type: "string", Description: "Specialist name, such as explorer, code-review or worker.", Default: defaultPlanAgent},
						"prompt":     {Type: "string", Description: "Complete instructions. The specialist does not see this conversation."},
						"depends_on": {Type: "array", Description: "Ids of tasks that must complete first.", Items: &tools.PropertySchema{Type: "string"}},
						"model":      {Type: "string", Description: "Model for this task. Set it only when the user asked for a particular model."},
						"effort":     {Type: "string", Description: "Reasoning effort for this task, such as low for a simple search or high for a hard review. Omit to keep the usual one."},
						"retries":    {Type: "integer", Description: "Extra attempts if the task fails. Read-only specialists only.", Default: 0, Minimum: &zero, Maximum: &retries},
					},
					Required: []string{"id", "prompt"},
				},
			},
			"max_parallel": {Type: "integer", Description: "Most read-only tasks to run at once.", Default: defaultPlanParallel, Minimum: &one, Maximum: &parallel},
			"max_tokens":   {Type: "integer", Description: "Token budget shared by all tasks. Once it is spent no new task starts. Omit for no limit.", Minimum: &one},
		},
		Required:             []string{"tasks"},
		AdditionalProperties: false,
	}
}

func (tool *OrchestrateTool) Safety() tools.Safety {
	return tools.Safety{
		SideEffect:      tools.SideEffectShell,
		Permission:      tools.PermissionPrompt,
		Reason:          "Runs several Zero specialist sub-agent processes.",
		AdvertiseInAuto: true,
	}
}

// PermissionForArgs allows a plan outright when every task uses a read-only
// specialist, the same rule Task applies to one. For any other plan the sandbox
// decides, as it does for a shell command: it allows the plan while it is active
// and asks otherwise.
func (tool *OrchestrateTool) PermissionForArgs(args map[string]any) tools.Permission {
	parsed, err := parsePlan(args)
	if err != nil {
		return tools.PermissionPrompt
	}
	for _, task := range parsed.tasks {
		if !tool.executor.IsReadOnlySpecialist(task.agent) {
			return tools.PermissionPrompt
		}
	}
	return tools.PermissionAllow
}

// PermissionNotice names what an approval covers.
func (tool *OrchestrateTool) PermissionNotice(args map[string]any) string {
	parsed, err := parsePlan(args)
	if err != nil {
		return ""
	}
	var writers []string
	project := false
	for _, task := range parsed.tasks {
		manifest, err := tool.executor.loadManifest(task.agent)
		if err != nil {
			continue
		}
		if !manifestIsReadOnly(manifest) {
			writers = append(writers, fmt.Sprintf("%s (%s)", task.id, task.agent))
		}
		project = project || manifest.UsesProject()
	}
	var notices []string
	if len(writers) > 0 {
		notices = append(notices, "These tasks can edit files or run commands in the workspace: "+strings.Join(writers, ", ")+".")
	}
	if project {
		notices = append(notices, "This plan uses project instructions from .zero/specialists.")
	}
	return strings.Join(notices, " ")
}

func (tool *OrchestrateTool) Run(ctx context.Context, args map[string]any) tools.Result {
	return tool.RunWithOptions(ctx, args, tools.RunOptions{})
}

func (tool *OrchestrateTool) RunWithOptions(ctx context.Context, args map[string]any, options tools.RunOptions) tools.Result {
	parsed, err := parsePlan(args)
	if err != nil {
		return taskError(err)
	}
	// Resolve every specialist once, before any work. The whole plan uses these
	// definitions, so a file that changes meanwhile, perhaps by one of the tasks,
	// cannot turn a task that counts as read-only into one that writes.
	manifests, readOnly := map[string]Manifest{}, map[string]bool{}
	for _, task := range parsed.tasks {
		manifest, err := tool.executor.loadManifest(task.agent)
		if err != nil {
			return taskError(fmt.Errorf("task %q: %w", task.id, err))
		}
		if manifest, err = withModel(manifest, task.model, task.effort); err != nil {
			return taskError(fmt.Errorf("task %q: %w", task.id, err))
		}
		if manifest, err = withToolFilters(manifest, options.EnabledTools, options.DisabledTools); err != nil {
			return taskError(fmt.Errorf("task %q: %w", task.id, err))
		}
		manifests[task.id], readOnly[task.id] = manifest, manifestIsReadOnly(manifest)
		if task.retries > 0 && !readOnly[task.id] {
			return taskError(fmt.Errorf("task %q: only a read-only specialist can have retries, because a second attempt would start on top of the first one's changes", task.id))
		}
	}

	budget := &tokenBudget{limit: parsed.maxTokens}
	runner := planRunner{
		plan:     parsed,
		readOnly: func(task planTask) bool { return readOnly[task.id] },
		budget:   budget,
		run: func(ctx context.Context, task planTask, prompt string, progress func(streamjson.Event)) (ExecResult, error) {
			return tool.runTask(ctx, task, manifests[task.id], prompt, !readOnly[task.id], options, progress)
		},
	}
	return planResult(runner.execute(ctx), budget.total())
}

func (tool *OrchestrateTool) runTask(ctx context.Context, task planTask, manifest Manifest, prompt string, writes bool, options tools.RunOptions, progress func(streamjson.Event)) (ExecResult, error) {
	report := newPlanProgress(task, options.Progress)
	result, err := tool.executor.Run(ctx, TaskParameters{
		Name:        task.agent,
		Prompt:      prompt,
		Description: task.id,
		Manifest:    &manifest,
	}, TaskRunOptions{
		ToolCallID:            options.ToolCallID,
		ParentSessionID:       options.SessionID,
		ParentModel:           options.Model,
		ParentReasoningEffort: options.ReasoningEffort,
		CurrentDepth:          options.Depth,
		Cwd:                   options.Cwd,
		PermissionMode:        options.PermissionMode,
		// Edits and sandboxed commands in the workspace, which is what this session
		// may do itself. The child has nobody to ask for more.
		MemberAutonomy: writes,
		EnabledTools:   options.EnabledTools,
		DisabledTools:  options.DisabledTools,
		Progress: func(event streamjson.Event) {
			progress(event)
			report.forward(event)
		},
	})
	report.finish(result, err)
	return result, err
}

// planProgress passes a child's start, tool calls, usage and end to the caller. One
// child's events arrive in order on the goroutine that runs it.
type planProgress struct {
	task      planTask
	send      func(streamjson.Event)
	sessionID string
}

func newPlanProgress(task planTask, send func(streamjson.Event)) *planProgress {
	return &planProgress{task: task, send: send}
}

func (p *planProgress) forward(event streamjson.Event) {
	if p.send == nil {
		return
	}
	switch event.Type {
	case streamjson.EventRunStart:
		// Only this event names the child's session.
		p.sessionID = event.SessionID
		p.emit(streamjson.Event{Type: streamjson.EventRunStart, Name: p.task.agent})
	case streamjson.EventToolCall, streamjson.EventUsage:
		p.emit(event)
	}
}

func (p *planProgress) finish(result ExecResult, err error) {
	if p.send == nil {
		return
	}
	event := streamjson.Event{Type: streamjson.EventRunEnd, Status: "completed"}
	if err != nil {
		event.Status, event.Message = "error", err.Error()
	} else if result.Result.Status != tools.StatusOK {
		event.Status, event.Message = "error", result.Result.Output
	}
	p.emit(event)
}

func (p *planProgress) emit(event streamjson.Event) {
	if p.sessionID == "" {
		return
	}
	event.SessionID = p.sessionID
	event.Meta = map[string]string{PlanTaskMetaKey: p.task.id}
	p.send(event)
}

// planResult reports every task. Unless all of them completed the result is an
// error, so a partial plan is never read as a finished one.
func planResult(outcomes []planOutcome, tokens int) tools.Result {
	completed := 0
	for _, outcome := range outcomes {
		if outcome.status == planCompleted {
			completed++
		}
	}
	var b strings.Builder
	fmt.Fprintf(&b, "%d of %d tasks completed. Tokens used: %d.", completed, len(outcomes), tokens)
	for _, outcome := range outcomes {
		fmt.Fprintf(&b, "\n\n## %s (%s): %s\n", outcome.task.id, outcome.task.agent, outcome.status)
		if outcome.attempts > 1 {
			fmt.Fprintf(&b, "attempts: %d\n", outcome.attempts)
		}
		if outcome.sessionID != "" {
			fmt.Fprintf(&b, "session_id: %s\n", outcome.sessionID)
		}
		// A report can claim a check that never ran. A failed one names its tools itself.
		if outcome.status == planCompleted {
			used := "none"
			if len(outcome.tools) > 0 {
				used = strings.Join(outcome.tools, ", ")
			}
			fmt.Fprintf(&b, "tools used: %s\n", used)
		}
		b.WriteString(clipReport(outcome.output, maxPlanReportChars/len(outcomes)))
	}
	status := tools.StatusOK
	if completed != len(outcomes) {
		status = tools.StatusError
	}
	return tools.Result{Status: status, Output: b.String()}
}
