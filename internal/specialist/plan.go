package specialist

import (
	"fmt"
	"math"
	"regexp"
	"strconv"
	"strings"
)

const (
	maxPlanTasks        = 32
	maxPlanParallel     = 8
	defaultPlanParallel = 4
	maxTaskRetries      = 3
	defaultPlanAgent    = "explorer"
)

var planTaskIDPattern = regexp.MustCompile(`^[a-z0-9][a-z0-9_-]{0,39}$`)

// plan is a dependency graph of specialist tasks. parsePlan is the only way to
// build one, so a plan that reaches the runner has unique ids, known
// dependencies and no cycle.
type plan struct {
	tasks       []planTask
	maxParallel int
	// maxTokens is shared by every task. Zero means no limit.
	maxTokens int
}

type planTask struct {
	id        string
	agent     string
	prompt    string
	dependsOn []string
	// model and effort replace the specialist's own. Empty keeps them.
	model  string
	effort string
	// retries is how many more times a read-only task may run after a failure.
	retries int
}

func parsePlan(args map[string]any) (plan, error) {
	if err := rejectUnknownKeys("orchestrate", args, "tasks", "max_parallel", "max_tokens"); err != nil {
		return plan{}, err
	}
	maxParallel, err := planInt(args, "max_parallel", defaultPlanParallel, 1)
	if err != nil {
		return plan{}, err
	}
	if maxParallel > maxPlanParallel {
		return plan{}, fmt.Errorf("max_parallel must be at most %d", maxPlanParallel)
	}
	maxTokens, err := planInt(args, "max_tokens", 0, 1)
	if err != nil {
		return plan{}, err
	}
	raw, ok := args["tasks"].([]any)
	if !ok || len(raw) == 0 {
		return plan{}, fmt.Errorf("tasks must be a non-empty array")
	}
	if len(raw) > maxPlanTasks {
		return plan{}, fmt.Errorf("a plan can have at most %d tasks, got %d", maxPlanTasks, len(raw))
	}
	parsed := plan{maxParallel: maxParallel, maxTokens: maxTokens}
	for index, value := range raw {
		task, err := parsePlanTask(value)
		if err != nil {
			return plan{}, fmt.Errorf("task %d: %w", index+1, err)
		}
		parsed.tasks = append(parsed.tasks, task)
	}
	if err := parsed.checkGraph(); err != nil {
		return plan{}, err
	}
	return parsed, nil
}

func parsePlanTask(value any) (planTask, error) {
	fields, ok := value.(map[string]any)
	if !ok {
		return planTask{}, fmt.Errorf("must be an object")
	}
	// A misspelled depends_on would otherwise run the task too early.
	if err := rejectUnknownKeys("task", fields, "id", "agent", "prompt", "depends_on", "model", "effort", "retries"); err != nil {
		return planTask{}, err
	}
	var task planTask
	for key, target := range map[string]*string{
		"id": &task.id, "agent": &task.agent, "prompt": &task.prompt, "model": &task.model, "effort": &task.effort,
	} {
		text, err := optionalTaskString(fields, key)
		if err != nil {
			return planTask{}, err
		}
		*target = strings.TrimSpace(text)
	}
	if !planTaskIDPattern.MatchString(task.id) {
		return planTask{}, fmt.Errorf("id %q must be 1 to 40 lowercase letters, numbers, dashes or underscores", task.id)
	}
	if task.prompt == "" {
		return planTask{}, fmt.Errorf("%q requires a prompt", task.id)
	}
	if task.agent == "" {
		task.agent = defaultPlanAgent
	}
	retries, err := planInt(fields, "retries", 0, 0)
	if err != nil {
		return planTask{}, fmt.Errorf("%q: %w", task.id, err)
	}
	if retries > maxTaskRetries {
		return planTask{}, fmt.Errorf("%q: retries must be at most %d", task.id, maxTaskRetries)
	}
	task.retries = retries
	rawDeps, present := fields["depends_on"]
	if !present {
		return task, nil
	}
	deps, ok := rawDeps.([]any)
	if !ok {
		return planTask{}, fmt.Errorf("%q: depends_on must be an array of task ids", task.id)
	}
	for _, rawDep := range deps {
		dep, ok := rawDep.(string)
		if !ok {
			return planTask{}, fmt.Errorf("%q: depends_on must be an array of task ids", task.id)
		}
		task.dependsOn = append(task.dependsOn, strings.TrimSpace(dep))
	}
	return task, nil
}

func (p plan) checkGraph() error {
	known := map[string]bool{}
	for _, task := range p.tasks {
		if known[task.id] {
			return fmt.Errorf("task id %q is used more than once", task.id)
		}
		known[task.id] = true
	}
	for _, task := range p.tasks {
		for _, dep := range task.dependsOn {
			if !known[dep] {
				return fmt.Errorf("task %q depends on unknown task %q", task.id, dep)
			}
		}
	}
	// Remove tasks whose dependencies are gone until nothing changes. What is
	// left waits on itself.
	placed := map[string]bool{}
	for progress := true; progress; {
		progress = false
		for _, task := range p.tasks {
			if !placed[task.id] && allIn(placed, task.dependsOn) {
				placed[task.id] = true
				progress = true
			}
		}
	}
	var stuck []string
	for _, task := range p.tasks {
		if !placed[task.id] {
			stuck = append(stuck, task.id)
		}
	}
	if len(stuck) > 0 {
		return fmt.Errorf("these tasks wait on each other: %s", strings.Join(stuck, ", "))
	}
	return nil
}

func allIn(set map[string]bool, ids []string) bool {
	for _, id := range ids {
		if !set[id] {
			return false
		}
	}
	return true
}

func rejectUnknownKeys(what string, fields map[string]any, allowed ...string) error {
	known := map[string]bool{}
	for _, key := range allowed {
		known[key] = true
	}
	for key := range fields {
		if !known[key] {
			return fmt.Errorf("%s has unknown field %q (allowed: %s)", what, key, strings.Join(allowed, ", "))
		}
	}
	return nil
}

// planInt reads a whole number of at least least. Models send numbers as strings often
// enough that those are accepted too; a fraction is refused, not rounded.
func planInt(args map[string]any, key string, fallback, least int) (int, error) {
	value, present := args[key]
	if !present || value == nil {
		return fallback, nil
	}
	number := 0
	valid := false
	switch typed := value.(type) {
	case int:
		number, valid = typed, true
	case float64:
		if typed == math.Trunc(typed) && math.Abs(typed) <= math.MaxInt32 {
			number, valid = int(typed), true
		}
	case string:
		parsed, err := strconv.ParseInt(strings.TrimSpace(typed), 10, 32)
		number, valid = int(parsed), err == nil
	}
	if !valid || number < least {
		return 0, fmt.Errorf("%s must be a whole number of at least %d", key, least)
	}
	return number, nil
}
