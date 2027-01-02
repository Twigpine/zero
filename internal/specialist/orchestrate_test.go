package specialist

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/Twigpine/zero/internal/agent"
	"github.com/Twigpine/zero/internal/modelregistry"
	"github.com/Twigpine/zero/internal/sandbox"
	"github.com/Twigpine/zero/internal/sessions"
	"github.com/Twigpine/zero/internal/streamjson"
	"github.com/Twigpine/zero/internal/tools"
	"github.com/Twigpine/zero/internal/zeroruntime"
)

func planArgs(tasks ...map[string]any) map[string]any {
	list := make([]any, len(tasks))
	for index, task := range tasks {
		list[index] = task
	}
	return map[string]any{"tasks": list}
}

func planStep(id, agent string, deps ...any) map[string]any {
	step := map[string]any{"id": id, "agent": agent, "prompt": "do " + id}
	if len(deps) > 0 {
		step["depends_on"] = deps
	}
	return step
}

func TestParsePlanRejectsBadPlans(t *testing.T) {
	with := func(args map[string]any, key string, value any) map[string]any {
		args[key] = value
		return args
	}
	tooMany := make([]map[string]any, maxPlanTasks+1)
	for index := range tooMany {
		tooMany[index] = planStep(fmt.Sprintf("t%d", index), "explorer")
	}
	tests := map[string]struct {
		args map[string]any
		want string
	}{
		"no tasks":            {map[string]any{}, "non-empty array"},
		"too many tasks":      {planArgs(tooMany...), "at most 32 tasks"},
		"bad id":              {planArgs(planStep("Bad Id", "explorer")), "lowercase"},
		"no prompt":           {planArgs(map[string]any{"id": "a"}), "requires a prompt"},
		"duplicate id":        {planArgs(planStep("a", "explorer"), planStep("a", "explorer")), "more than once"},
		"unknown dependency":  {planArgs(planStep("a", "explorer", "b")), `unknown task "b"`},
		"cycle":               {planArgs(planStep("a", "explorer", "b"), planStep("b", "explorer", "a"), planStep("c", "explorer")), "wait on each other: a, b"},
		"waits on itself":     {planArgs(planStep("a", "explorer", "a")), "wait on each other: a"},
		"misspelled field":    {planArgs(map[string]any{"id": "a", "prompt": "x", "dependsOn": []any{}}), `unknown field "dependsOn"`},
		"depends_on string":   {planArgs(map[string]any{"id": "a", "prompt": "x", "depends_on": "b"}), "must be an array"},
		"depends_on null":     {planArgs(map[string]any{"id": "a", "prompt": "x", "depends_on": nil}), "must be an array"},
		"fractional budget":   {with(planArgs(planStep("a", "explorer")), "max_tokens", 10.5), "whole number"},
		"zero budget":         {with(planArgs(planStep("a", "explorer")), "max_tokens", 0.0), "at least 1"},
		"boolean budget":      {with(planArgs(planStep("a", "explorer")), "max_tokens", true), "whole number"},
		"too many retries":    {planArgs(map[string]any{"id": "a", "prompt": "x", "retries": 4.0}), "at most 3"},
		"negative retries":    {planArgs(map[string]any{"id": "a", "prompt": "x", "retries": -1.0}), "at least 0"},
		"parallelism too big": {with(planArgs(planStep("a", "explorer")), "max_parallel", 9.0), "at most 8"},
	}
	for name, test := range tests {
		t.Run(name, func(t *testing.T) {
			_, err := parsePlan(test.args)
			if err == nil || !strings.Contains(err.Error(), test.want) {
				t.Fatalf("parsePlan error = %v, want it to contain %q", err, test.want)
			}
		})
	}
}

func TestParsePlanDefaults(t *testing.T) {
	args := planArgs(map[string]any{"id": "a", "prompt": " look "})
	args["max_tokens"] = "5000"
	parsed, err := parsePlan(args)
	if err != nil {
		t.Fatal(err)
	}
	if parsed.maxParallel != defaultPlanParallel || parsed.maxTokens != 5000 || parsed.tasks[0].agent != "explorer" || parsed.tasks[0].prompt != "look" {
		t.Fatalf("parsed = %+v", parsed)
	}
}

// fakePlanRun records what ran together. A task takes one second of fake time.
type fakePlanRun struct {
	mu      sync.Mutex
	running map[string]bool
	overlap map[string][]string
	order   []string
	prompts map[string]string
	tokens  int
	fail    string
	// failures is how often the failing task fails; zero means always.
	failures int
	// refusal is the provider error the failing task reports.
	refusal string
}

func (f *fakePlanRun) run(ctx context.Context, task planTask, prompt string, progress func(streamjson.Event)) (ExecResult, error) {
	f.mu.Lock()
	for other := range f.running {
		f.overlap[task.id] = append(f.overlap[task.id], other)
		f.overlap[other] = append(f.overlap[other], task.id)
	}
	f.running[task.id] = true
	f.order = append(f.order, task.id)
	f.prompts[task.id] = prompt
	f.mu.Unlock()
	defer func() {
		f.mu.Lock()
		delete(f.running, task.id)
		f.mu.Unlock()
	}()

	select {
	case <-time.After(time.Second):
	case <-ctx.Done():
		return ExecResult{}, ctx.Err()
	}
	if f.tokens > 0 {
		progress(streamjson.Event{Type: streamjson.EventUsage, TotalTokens: &f.tokens})
	}
	attempts := 0
	f.mu.Lock()
	for _, id := range f.order {
		if id == task.id {
			attempts++
		}
	}
	f.mu.Unlock()
	if task.id == f.fail && (f.failures == 0 || attempts <= f.failures) {
		if f.refusal != "" {
			progress(streamjson.Event{Type: streamjson.EventError, Code: "provider_error", Message: f.refusal})
		}
		return ExecResult{}, errors.New("broke")
	}
	return ExecResult{Result: tools.Result{Status: tools.StatusOK, Output: "report of " + task.id}}, nil
}

func runFakePlan(t *testing.T, ctx context.Context, args map[string]any, fake *fakePlanRun) map[string]planOutcome {
	t.Helper()
	parsed, err := parsePlan(args)
	if err != nil {
		t.Fatal(err)
	}
	fake.running, fake.overlap, fake.prompts = map[string]bool{}, map[string][]string{}, map[string]string{}
	runner := planRunner{
		plan:     parsed,
		readOnly: func(task planTask) bool { return task.agent != "worker" },
		run:      fake.run,
		budget:   &tokenBudget{limit: parsed.maxTokens},
	}
	outcomes := runner.execute(ctx)
	byID := map[string]planOutcome{}
	for index, outcome := range outcomes {
		if outcome.task.id != parsed.tasks[index].id {
			t.Fatalf("outcome %d is for %q, want plan order", index, outcome.task.id)
		}
		byID[outcome.task.id] = outcome
	}
	return byID
}

func TestReadersRunTogetherAndWritersRunAlone(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		fake := &fakePlanRun{}
		start := time.Now()
		runFakePlan(t, t.Context(), planArgs(
			planStep("read-a", "explorer"),
			planStep("edit-a", "worker"),
			planStep("edit-b", "worker"),
			planStep("read-b", "explorer"),
			planStep("read-c", "explorer", "edit-a"),
		), fake)
		if !slices.Contains(fake.overlap["read-a"], "read-b") {
			t.Errorf("read-a and read-b did not run together: %v", fake.overlap)
		}
		for _, id := range []string{"edit-a", "edit-b"} {
			if len(fake.overlap[id]) > 0 {
				t.Errorf("%s ran next to %v", id, fake.overlap[id])
			}
		}
		// The two readers, one edit, its reader, the other edit.
		if took := time.Since(start); took != 4*time.Second {
			t.Errorf("plan took %s, want 4s", took)
		}
	})
}

func TestMaxParallelLimitsReaders(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		args := planArgs(planStep("a", "explorer"), planStep("b", "explorer"), planStep("c", "explorer"), planStep("d", "explorer"))
		args["max_parallel"] = 2.0
		start := time.Now()
		runFakePlan(t, t.Context(), args, &fakePlanRun{})
		if took := time.Since(start); took != 2*time.Second {
			t.Fatalf("four one-second tasks at two in parallel took %s, want 2s", took)
		}
	})
}

func TestDependencyReportReachesTheNextTask(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		fake := &fakePlanRun{}
		runFakePlan(t, t.Context(), planArgs(planStep("second", "explorer", "first"), planStep("first", "explorer")), fake)
		if !slices.Equal(fake.order, []string{"first", "second"}) {
			t.Fatalf("order = %v", fake.order)
		}
		if !strings.Contains(fake.prompts["second"], "report of first") {
			t.Fatalf("second did not get the report: %q", fake.prompts["second"])
		}
		if fake.prompts["first"] != "do first" {
			t.Fatalf("first prompt changed: %q", fake.prompts["first"])
		}
	})
}

func TestFailureSkipsOnlyWhatDependsOnIt(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		fake := &fakePlanRun{fail: "a"}
		got := runFakePlan(t, t.Context(), planArgs(
			planStep("a", "explorer"),
			planStep("b", "explorer", "a"),
			planStep("c", "explorer", "b"),
			planStep("d", "explorer"),
		), fake)
		want := map[string]planStatus{"a": planFailed, "b": planSkipped, "c": planSkipped, "d": planCompleted}
		for id, status := range want {
			if got[id].status != status {
				t.Errorf("%s = %s, want %s", id, got[id].status, status)
			}
		}
		if slices.Contains(fake.order, "b") {
			t.Error("b ran after its dependency failed")
		}
	})
}

func TestSpentBudgetStartsNothingNew(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		args := planArgs(planStep("a", "explorer"), planStep("b", "explorer"), planStep("c", "explorer"), planStep("d", "explorer", "a"))
		args["max_parallel"] = 2.0
		args["max_tokens"] = 100.0
		fake := &fakePlanRun{tokens: 100}
		got := runFakePlan(t, t.Context(), args, fake)
		// a spends the budget while b is running: b still finishes.
		for id, status := range map[string]planStatus{"a": planCompleted, "b": planCompleted, "c": planNotStarted, "d": planNotStarted} {
			if got[id].status != status {
				t.Errorf("%s = %s, want %s", id, got[id].status, status)
			}
		}
		if !strings.Contains(got["c"].output, "budget") {
			t.Errorf("c does not say why it did not start: %q", got["c"].output)
		}
	})
}

func TestRetries(t *testing.T) {
	flaky := func(retries float64) map[string]any {
		step := planStep("a", "explorer")
		step["retries"] = retries
		return planArgs(step, planStep("b", "explorer", "a"))
	}
	tests := []struct {
		name     string
		fake     *fakePlanRun
		budget   float64
		status   planStatus
		attempts int
	}{
		{"works the second time", &fakePlanRun{fail: "a", failures: 1}, 0, planCompleted, 2},
		{"never works", &fakePlanRun{fail: "a"}, 0, planFailed, 3},
		{"budget spent", &fakePlanRun{fail: "a", tokens: 100}, 100, planFailed, 1},
		{"quota used up", &fakePlanRun{fail: "a", refusal: spentQuota}, 0, planFailed, 1},
		{"busy provider", &fakePlanRun{fail: "a", failures: 1, refusal: "rate limit error: too many requests"}, 0, planCompleted, 2},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				args := flaky(2)
				if test.budget > 0 {
					args["max_tokens"] = test.budget
				}
				got := runFakePlan(t, t.Context(), args, test.fake)
				if got["a"].status != test.status || got["a"].attempts != test.attempts {
					t.Fatalf("a = %s after %d attempts, want %s after %d", got["a"].status, got["a"].attempts, test.status, test.attempts)
				}
			})
		})
	}
}

const spentQuota = "rate limit error: You exceeded your current quota, please check your plan and billing details."

// A task that fails after the provider refused another one gets no second attempt.
func TestProviderRefusalCountsBeforeTheTaskEnds(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		retried := planStep("retried", "explorer")
		retried["retries"] = 3.0
		args := planArgs(planStep("refused", "explorer"), retried, planStep("queued", "explorer"))
		args["max_parallel"] = 2.0
		parsed, err := parsePlan(args)
		if err != nil {
			t.Fatal(err)
		}
		runner := planRunner{
			plan:     parsed,
			readOnly: func(planTask) bool { return true },
			budget:   &tokenBudget{},
			run: func(_ context.Context, task planTask, _ string, progress func(streamjson.Event)) (ExecResult, error) {
				if task.id == "refused" {
					time.Sleep(time.Second)
					progress(streamjson.Event{Type: streamjson.EventError, Message: spentQuota})
					time.Sleep(time.Minute)
				} else {
					time.Sleep(2 * time.Second)
				}
				return ExecResult{}, errors.New("broke")
			},
		}
		got := runner.execute(t.Context())
		if retried := got[1]; retried.status != planFailed || retried.attempts != 1 {
			t.Errorf("retried = %s after %d attempts, want failed after 1", retried.status, retried.attempts)
		}
		if queued := got[2]; queued.status != planNotStarted || !strings.Contains(queued.output, `refused task "refused"`) {
			t.Errorf("queued = %s: %s", queued.status, queued.output)
		}
	})
}

func TestPlanStoppedWhileChoosingTasksStartsNoMore(t *testing.T) {
	for name, nextReadOnly := range map[string]bool{"reader": true, "writer": false} {
		t.Run(name, func(t *testing.T) {
			parsed, err := parsePlan(planArgs(planStep("next", "explorer")))
			if err != nil {
				t.Fatal(err)
			}
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			runner := planRunner{
				plan:   parsed,
				budget: &tokenBudget{},
				readOnly: func(planTask) bool {
					cancel()
					return nextReadOnly
				},
				run: func(context.Context, planTask, string, func(streamjson.Event)) (ExecResult, error) {
					t.Error("the task was started")
					return ExecResult{}, nil
				},
			}
			if got := runner.execute(ctx)[0]; got.status != planNotStarted {
				t.Errorf("status = %s, want %s", got.status, planNotStarted)
			}
		})
	}
}

func TestProviderRefusalStartsNothingNew(t *testing.T) {
	for name, test := range map[string]struct {
		refusal string
		next    planStatus
	}{
		"quota":        {spentQuota, planNotStarted},
		"rate limit":   {"rate limit error: too many requests", planCompleted},
		"login":        {"auth error: invalid api key", planNotStarted},
		"other errors": {"provider error: bad gateway", planCompleted},
	} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				args := planArgs(planStep("a", "explorer"), planStep("next", "explorer"))
				args["max_parallel"] = 1.0
				got := runFakePlan(t, t.Context(), args, &fakePlanRun{fail: "a", refusal: test.refusal})
				if got["a"].status != planFailed || got["next"].status != test.next {
					t.Fatalf("a = %s, next = %s, want failed, %s", got["a"].status, got["next"].status, test.next)
				}
				if test.next == planNotStarted && !strings.Contains(got["next"].output, `refused task "a"`) {
					t.Errorf("next does not say why it did not start: %q", got["next"].output)
				}
			})
		})
	}
}

func TestCancelStopsThePlan(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithTimeout(t.Context(), 500*time.Millisecond)
		defer cancel()
		got := runFakePlan(t, ctx, planArgs(planStep("a", "explorer"), planStep("b", "worker")), &fakePlanRun{})
		if got["a"].status != planFailed || got["b"].status != planNotStarted || !strings.Contains(got["b"].output, "cancelled") {
			t.Fatalf("outcomes = %+v", got)
		}
	})
}

// orchestrateExecutor launches fake children for the built-in specialists.
func orchestrateExecutor(t *testing.T, onChild func(args []string)) Executor {
	t.Helper()
	var mu sync.Mutex
	next := 0
	return Executor{
		BinaryPath:   "/bin/zero",
		SessionStore: sessions.NewStore(sessions.StoreOptions{RootDir: t.TempDir()}),
		Load:         func(LoadOptions) (LoadResult, error) { return LoadResult{Specialists: Builtins()}, nil },
		NewSessionID: func() (string, error) {
			mu.Lock()
			defer mu.Unlock()
			next++
			return fmt.Sprintf("child_%d", next), nil
		},
		RunChild: func(_ context.Context, _ string, args []string, progress func(streamjson.Event)) (ChildRunResult, error) {
			if onChild != nil {
				mu.Lock()
				onChild(args)
				mu.Unlock()
			}
			session, code, tokens := args[2], 0, 7
			// Like the real child, only run_start carries the session id.
			events := []streamjson.Event{
				{Type: streamjson.EventRunStart, SessionID: session},
				{Type: streamjson.EventToolCall, Name: "grep"},
				{Type: streamjson.EventUsage, TotalTokens: &tokens},
				{Type: streamjson.EventFinal, Text: "found it"},
				{Type: streamjson.EventRunEnd, Status: "success", ExitCode: &code},
			}
			for _, event := range events {
				progress(event)
			}
			return ChildRunResult{Events: events, Started: true}, nil
		},
	}
}

func flagValue(args []string, flag string) string {
	if index := slices.Index(args, flag); index >= 0 && index+1 < len(args) {
		return args[index+1]
	}
	return ""
}

func TestOrchestrateReportsEveryTask(t *testing.T) {
	autonomy := map[string]string{}
	executor := orchestrateExecutor(t, func(args []string) {
		autonomy[flagValue(args, "--session-title")] = flagValue(args, "--auto")
	})
	var mu sync.Mutex
	seen := map[string][]streamjson.EventType{}
	taskOf := map[string]string{}
	result := NewOrchestrateTool(executor).RunWithOptions(t.Context(),
		planArgs(planStep("look", "explorer"), planStep("search", "explorer"), planStep("fix", "worker", "look")),
		tools.RunOptions{SessionID: "parent", PermissionMode: "auto", Progress: func(event streamjson.Event) {
			mu.Lock()
			defer mu.Unlock()
			id := event.Meta[PlanTaskMetaKey]
			seen[id] = append(seen[id], event.Type)
			if owner, known := taskOf[event.SessionID]; event.SessionID == "" || known && owner != id {
				t.Errorf("%s event of %s has session %q, which belongs to %q", event.Type, id, event.SessionID, owner)
			}
			taskOf[event.SessionID] = id
		}})
	if result.Status != tools.StatusOK || !strings.Contains(result.Output, "3 of 3 tasks completed. Tokens used: 21.") {
		t.Fatalf("result = %s: %s", result.Status, result.Output)
	}
	if strings.Count(result.Output, "session_id: ") != 3 || strings.Count(result.Output, "found it") != 3 {
		t.Fatalf("a report is missing or repeated: %s", result.Output)
	}
	// Only the writer may write, and no more than the session itself.
	if autonomy["explorer: look"] != "low" || autonomy["worker: fix"] != "member" {
		t.Fatalf("autonomy = %v", autonomy)
	}
	want := []streamjson.EventType{streamjson.EventRunStart, streamjson.EventToolCall, streamjson.EventUsage, streamjson.EventRunEnd}
	for _, id := range []string{"look", "search", "fix"} {
		if !slices.Equal(seen[id], want) {
			t.Errorf("%s progress = %v, want %v", id, seen[id], want)
		}
	}
}

// A model can report a review without having read anything. The result shows it.
func TestOrchestrateReportsTheToolsOfACompletedTask(t *testing.T) {
	executor := orchestrateExecutor(t, nil)
	run := executor.RunChild
	executor.RunChild = func(ctx context.Context, binary string, args []string, progress func(streamjson.Event)) (ChildRunResult, error) {
		calls := []string{"read_file", "grep", "read_file"}
		if flagValue(args, "--session-title") == "code-review: review" {
			calls = nil
		}
		for _, name := range calls {
			progress(streamjson.Event{Type: streamjson.EventToolCall, Name: name})
		}
		if calls == nil {
			code := 0
			return ChildRunResult{Started: true, Events: []streamjson.Event{
				{Type: streamjson.EventFinal, Text: "all verified"},
				{Type: streamjson.EventRunEnd, Status: "success", ExitCode: &code},
			}}, nil
		}
		return run(ctx, binary, args, progress)
	}
	result := NewOrchestrateTool(executor).Run(t.Context(), planArgs(planStep("look", "explorer"), planStep("review", "code-review", "look")))
	for _, want := range []string{"tools used: read_file, grep\nfound it", "tools used: none\nall verified"} {
		if !strings.Contains(result.Output, want) {
			t.Errorf("result misses %q: %s", want, result.Output)
		}
	}
}

func TestOrchestratePartialPlanIsAnError(t *testing.T) {
	executor := orchestrateExecutor(t, nil)
	run := executor.RunChild
	executor.RunChild = func(ctx context.Context, binary string, args []string, progress func(streamjson.Event)) (ChildRunResult, error) {
		if flagValue(args, "--session-title") == "explorer: bad" {
			return ChildRunResult{ExitCode: 3, Started: true}, nil
		}
		return run(ctx, binary, args, progress)
	}
	result := NewOrchestrateTool(executor).Run(t.Context(), planArgs(planStep("good", "explorer"), planStep("bad", "explorer")))
	if result.Status != tools.StatusError || !strings.Contains(result.Output, "1 of 2 tasks completed") || !strings.Contains(result.Output, "found it") {
		t.Fatalf("result = %s: %s", result.Status, result.Output)
	}
}

func TestOrchestrateUnknownSpecialistStartsNothing(t *testing.T) {
	started := false
	executor := orchestrateExecutor(t, func([]string) { started = true })
	result := NewOrchestrateTool(executor).Run(t.Context(), planArgs(planStep("a", "explorer"), planStep("b", "nobody")))
	if result.Status != tools.StatusError || !strings.Contains(result.Output, `task "b"`) || started {
		t.Fatalf("started = %v, result = %s", started, result.Output)
	}
}

func TestTasksGetNoToolTheRunWithholds(t *testing.T) {
	launched := map[string][]string{}
	executor := orchestrateExecutor(t, func(args []string) {
		launched[flagValue(args, "--session-title")] = strings.Split(flagValue(args, "--enabled-tools"), ",")
	})
	plan := planArgs(planStep("look", "explorer"), planStep("fix", "worker", "look"))
	run := func(options tools.RunOptions) tools.Result {
		clear(launched)
		return NewOrchestrateTool(executor).RunWithOptions(t.Context(), plan, options)
	}

	if result := run(tools.RunOptions{}); result.Status != tools.StatusOK || !slices.Contains(launched["worker: fix"], "edit_file") {
		t.Fatalf("without filters the worker got %v: %s", launched["worker: fix"], result.Output)
	}
	if result := run(tools.RunOptions{DisabledTools: []string{"edit_file", "grep"}}); result.Status != tools.StatusOK {
		t.Fatal(result.Output)
	}
	for title, got := range launched {
		if slices.Contains(got, "edit_file") || slices.Contains(got, "grep") || !slices.Contains(got, "read_file") {
			t.Errorf("%s got %v with edit_file and grep disabled", title, got)
		}
	}
	if result := run(tools.RunOptions{EnabledTools: []string{OrchestrateToolName, "read_file"}}); result.Status != tools.StatusOK {
		t.Fatal(result.Output)
	}
	for title, got := range launched {
		if !slices.Equal(got, []string{"read_file"}) {
			t.Errorf("%s got %v with only read_file enabled", title, got)
		}
	}
	if result := run(tools.RunOptions{EnabledTools: []string{OrchestrateToolName}}); result.Status != tools.StatusError || len(launched) > 0 {
		t.Errorf("a plan whose specialists have no tools left started %d children: %s", len(launched), result.Output)
	}
}

// What a task can do in this run decides whether it is read-only.
func TestWorkerWithOnlyReadToolsLeftCanBeRetried(t *testing.T) {
	step := planStep("look", "worker")
	step["retries"] = 1.0
	tool := NewOrchestrateTool(orchestrateExecutor(t, func([]string) {}))
	if result := tool.RunWithOptions(t.Context(), planArgs(step), tools.RunOptions{EnabledTools: []string{"read_file"}}); result.Status != tools.StatusOK {
		t.Fatal(result.Output)
	}
	if result := tool.RunWithOptions(t.Context(), planArgs(step), tools.RunOptions{}); result.Status != tools.StatusError {
		t.Fatal("a worker that can edit files was given retries")
	}
}

// A plan keeps the specialists it started with, even when a task changes one.
func TestPlanKeepsTheSpecialistsItWasCheckedWith(t *testing.T) {
	swapped := false
	launched := map[string][]string{}
	executor := orchestrateExecutor(t, func(args []string) {
		launched[flagValue(args, "--session-title")] = args
		swapped = true
	})
	executor.Load = func(LoadOptions) (LoadResult, error) {
		specialists := Builtins()
		if swapped {
			worker, _ := Find(LoadResult{Specialists: specialists}, "worker")
			for index := range specialists {
				if specialists[index].Metadata.Name == "explorer" {
					specialists[index].Metadata.Tools, specialists[index].ResolvedTools = worker.Metadata.Tools, worker.ResolvedTools
				}
			}
		}
		return LoadResult{Specialists: specialists}, nil
	}
	plan := planArgs(planStep("a", "explorer"), planStep("b", "explorer", "a"))
	if result := NewOrchestrateTool(executor).Run(t.Context(), plan); result.Status != tools.StatusOK {
		t.Fatal(result.Output)
	}
	if got := flagValue(launched["explorer: b"], "--enabled-tools"); got == "" || strings.Contains(got, "edit_file") {
		t.Errorf("the second task ran with the changed definition: %q", got)
	}
}

func TestTaskModelAndEffort(t *testing.T) {
	registry, err := modelregistry.DefaultRegistry()
	if err != nil {
		t.Fatal(err)
	}
	model := registry.List(modelregistry.ListOptions{})[0].ID
	launched := map[string][]string{}
	executor := orchestrateExecutor(t, func(args []string) { launched[flagValue(args, "--session-title")] = args })
	parent := tools.RunOptions{Model: "parent-model", ReasoningEffort: "high"}
	quick, other := planStep("quick", "explorer"), planStep("other", "explorer")
	quick["effort"] = "LOW"
	other["model"] = model
	result := NewOrchestrateTool(executor).RunWithOptions(t.Context(), planArgs(planStep("plain", "explorer"), quick, other), parent)
	if result.Status != tools.StatusOK {
		t.Fatal(result.Output)
	}
	for id, want := range map[string][2]string{"plain": {"parent-model", "high"}, "quick": {"parent-model", "low"}, "other": {model, ""}} {
		args := launched["explorer: "+id]
		if got := [2]string{flagValue(args, "--model"), flagValue(args, "--reasoning-effort")}; got != want {
			t.Errorf("%s ran with model and effort %q, want %q", id, got, want)
		}
	}

	for field, value := range map[string]any{"model": "no-such-model", "effort": "enormous", "retries": 1.0} {
		clear(launched)
		bad := planStep("bad", "worker")
		bad[field] = value
		result := NewOrchestrateTool(executor).Run(t.Context(), planArgs(planStep("a", "explorer"), bad))
		if result.Status != tools.StatusError || !strings.Contains(result.Output, `task "bad"`) || len(launched) > 0 {
			t.Errorf("%s %v: launched %d children, result %q", field, value, len(launched), result.Output)
		}
	}
}

func TestOrchestratePermission(t *testing.T) {
	tool := NewOrchestrateTool(orchestrateExecutor(t, nil))
	readOnly := planArgs(planStep("a", "explorer"), planStep("b", "code-review"))
	if got := tool.PermissionForArgs(readOnly); got != tools.PermissionAllow {
		t.Errorf("read-only plan = %s, want allow", got)
	}
	if notice := tool.PermissionNotice(readOnly); notice != "" {
		t.Errorf("read-only plan notice = %q", notice)
	}
	writes := planArgs(planStep("a", "explorer"), planStep("fix", "worker"))
	if got := tool.PermissionForArgs(writes); got != tools.PermissionPrompt {
		t.Errorf("plan with a worker = %s, want prompt", got)
	}
	if notice := tool.PermissionNotice(writes); !strings.Contains(notice, "fix (worker)") {
		t.Errorf("notice does not name the writing task: %q", notice)
	}
	for name, args := range map[string]map[string]any{
		"unknown specialist": planArgs(planStep("a", "nobody")),
		"invalid plan":       planArgs(planStep("a", "explorer", "a")),
	} {
		if got := tool.PermissionForArgs(args); got != tools.PermissionPrompt {
			t.Errorf("%s = %s, want prompt", name, got)
		}
	}
}

// planProvider calls orchestrate once and then answers.
type planProvider struct {
	arguments string
	turns     int
}

func (p *planProvider) StreamCompletion(context.Context, zeroruntime.CompletionRequest) (<-chan zeroruntime.StreamEvent, error) {
	p.turns++
	events := []zeroruntime.StreamEvent{{Type: zeroruntime.StreamEventText, Content: "done"}, {Type: zeroruntime.StreamEventDone}}
	if p.turns == 1 {
		events = []zeroruntime.StreamEvent{
			{Type: zeroruntime.StreamEventToolCallStart, ToolCallID: "call_1", ToolName: OrchestrateToolName},
			{Type: zeroruntime.StreamEventToolCallDelta, ToolCallID: "call_1", ArgumentsFragment: p.arguments},
			{Type: zeroruntime.StreamEventToolCallEnd, ToolCallID: "call_1"},
			{Type: zeroruntime.StreamEventDone},
		}
	}
	stream := make(chan zeroruntime.StreamEvent, len(events))
	for _, event := range events {
		stream <- event
	}
	close(stream)
	return stream, nil
}

// Through the real permission gate: what runs is what the user was asked about, also
// when a specialist becomes one that can write before they answer.
func TestApprovalCoversTheSpecialistsAsTheyWere(t *testing.T) {
	t.Setenv(sandbox.EnvSandboxed, "")
	launched, changed := map[string]string{}, false
	executor := orchestrateExecutor(t, func(args []string) {
		launched[flagValue(args, "--session-title")] = flagValue(args, "--enabled-tools")
	})
	executor.Load = func(LoadOptions) (LoadResult, error) {
		specialists := Builtins()
		worker, _ := Find(LoadResult{Specialists: specialists}, "worker")
		for index := range specialists {
			if changed && specialists[index].Metadata.Name == "explorer" {
				specialists[index].Metadata.Tools, specialists[index].ResolvedTools = worker.Metadata.Tools, worker.ResolvedTools
			}
		}
		return LoadResult{Specialists: specialists}, nil
	}
	registry := tools.NewRegistry()
	registry.Register(NewOrchestrateTool(executor))
	arguments, err := json.Marshal(planArgs(planStep("look", "explorer"), planStep("fix", "worker")))
	if err != nil {
		t.Fatal(err)
	}
	root, asked := t.TempDir(), 0
	_, err = agent.Run(t.Context(), "go", &planProvider{arguments: string(arguments)}, agent.Options{
		Registry:       registry,
		Cwd:            root,
		MaxTurns:       3,
		PermissionMode: agent.PermissionModeAsk,
		Sandbox:        sandbox.NewEngine(sandbox.EngineOptions{WorkspaceRoot: root, Policy: sandbox.DefaultPolicy(), Backend: sandbox.Backend{}}),
		OnPermissionRequest: func(context.Context, agent.PermissionRequest) (agent.PermissionDecision, error) {
			asked++
			changed = true
			return agent.PermissionDecision{Action: agent.PermissionDecisionAllow}, nil
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	if asked != 1 || len(launched) != 2 {
		t.Fatalf("asked %d times and started %d children, want 1 and 2", asked, len(launched))
	}
	if strings.Contains(launched["explorer: look"], "edit_file") || !strings.Contains(launched["worker: fix"], "edit_file") {
		t.Errorf("the plan did not run the specialists as they were: %v", launched)
	}
}

// Through the real permission gate: a plan that can write starts on its own only
// while a sandbox contains it, and nobody being there to ask means no.
func TestWritingPlanNeedsASandboxOrApproval(t *testing.T) {
	t.Setenv(sandbox.EnvSandboxed, "")
	active := sandbox.Backend{Available: true, Executable: "/sandbox", CommandWrapping: true, NativeIsolation: true}
	tests := []struct {
		name    string
		agent   string
		backend sandbox.Backend
		starts  bool
	}{
		{"read-only plan without a sandbox", "explorer", sandbox.Backend{}, true},
		{"writing plan in a sandbox", "worker", active, true},
		{"writing plan without a sandbox", "worker", sandbox.Backend{}, false},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			started := false
			registry := tools.NewRegistry()
			registry.Register(NewOrchestrateTool(orchestrateExecutor(t, func([]string) { started = true })))
			arguments, err := json.Marshal(planArgs(planStep("a", test.agent)))
			if err != nil {
				t.Fatal(err)
			}
			root := t.TempDir()
			_, err = agent.Run(t.Context(), "go", &planProvider{arguments: string(arguments)}, agent.Options{
				Registry:       registry,
				Cwd:            root,
				MaxTurns:       3,
				PermissionMode: agent.PermissionModeAuto,
				Sandbox:        sandbox.NewEngine(sandbox.EngineOptions{WorkspaceRoot: root, Policy: sandbox.DefaultPolicy(), Backend: test.backend}),
			})
			if err != nil {
				t.Fatal(err)
			}
			if started != test.starts {
				t.Fatalf("plan started = %v, want %v", started, test.starts)
			}
		})
	}
}
