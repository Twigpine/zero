package tui

import (
	"encoding/json"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/Twigpine/zero/internal/sessions"
)

// session-1 runs more than once, as it does when a Task call resumes a specialist.
// Each card shows its own run and the time that this run took.
func TestFinishedSpecialistCardsShowTheirOwnRun(t *testing.T) {
	start := time.Date(2026, 12, 24, 1, 0, 0, 0, time.UTC)
	check := func(t *testing.T, m model, want ...string) {
		t.Helper()
		cards := []string{}
		for _, line := range strings.Split(plainRender(t, m.transcriptView()), "\n") {
			if line = strings.TrimSpace(line); strings.HasPrefix(line, "│ ✓") || strings.HasPrefix(line, "│ ✗") {
				cards = append(cards, strings.TrimSpace(strings.TrimPrefix(line, "│")))
			}
		}
		if !slices.Equal(cards, want) {
			t.Errorf("cards = %q, want %q", cards, want)
		}
	}
	t.Run("run", func(t *testing.T) {
		m := sidebarTestModel()
		m.activeRunID = 1
		now := start
		m.now = func() time.Time { return now }
		for _, step := range []struct {
			after time.Duration
			msg   any
		}{
			{0, specialistStartMsg{runID: 1, name: "worker", description: "fix the parser", childSessionID: "call-1"}},
			{0, specialistStartMsg{runID: 1, name: "explorer", description: "find the callers", childSessionID: "call-2"}},
			{10 * time.Second, specialistCompleteMsg{runID: 1, toolCallID: "call-1", childSessionID: "session-1", status: specialistCompleted}},
			{8 * time.Second, specialistCompleteMsg{runID: 1, toolCallID: "call-2", childSessionID: "session-2", status: specialistError, errorMsg: "no such model"}},
			{0, specialistStartMsg{runID: 1, name: "worker", description: "write the tests", childSessionID: "call-3"}},
			{45 * time.Second, specialistCompleteMsg{runID: 1, toolCallID: "call-3", childSessionID: "session-1", status: specialistError, errorMsg: "stopped"}},
		} {
			now = now.Add(step.after)
			updated, _ := m.Update(step.msg)
			m = updated.(model)
		}
		check(t, m, "✓ worker · fix the parser · 10s", "✗ explorer · find the callers · 18s", "✗ worker · write the tests · 45s")
	})
	t.Run("stored session and fork", func(t *testing.T) {
		now := start
		store := sessions.NewStore(sessions.StoreOptions{RootDir: t.TempDir(), Now: func() time.Time { return now }})
		if _, err := store.Create(sessions.CreateInput{SessionID: "parent"}); err != nil {
			t.Fatal(err)
		}
		background := false
		add := func(sessionID string, after time.Duration, kind sessions.EventType, child, name, description, status string) {
			t.Helper()
			now = now.Add(after)
			payload := map[string]any{"childSessionId": child, "specialist": name, "description": description, "background": background}
			if status != "" {
				payload["status"] = status
			}
			if _, err := store.AppendEvent(sessionID, sessions.AppendEventInput{Type: kind, Payload: payload}); err != nil {
				t.Fatal(err)
			}
		}
		checkStored := func(sessionID string, want ...string) {
			t.Helper()
			events, err := store.ReadEvents(sessionID)
			if err != nil {
				t.Fatal(err)
			}
			m := sidebarTestModel()
			m.transcript = append(m.transcript, transcriptRowsFromSessionEvents(events)...)
			check(t, m, want...)
		}
		const begin, end = sessions.EventSpecialistStart, sessions.EventSpecialistStop
		add("parent", 0, begin, "session-1", "worker", "fix the parser", "")
		add("parent", 125*time.Second, end, "session-1", "worker", "fix the parser", "success")
		add("parent", 0, end, "session-2", "explorer", "find the callers", "error")
		add("parent", 0, begin, "session-3", "explorer", "read the log", "")
		// The third run of session-1 starts and ends while the second still runs.
		add("parent", time.Hour, begin, "session-1", "worker", "write the tests", "")
		add("parent", 10*time.Second, begin, "session-1", "worker", "write the docs", "")
		add("parent", 7*time.Second, end, "session-1", "worker", "write the docs", "success")
		add("parent", 3*time.Second, end, "session-1", "worker", "write the tests", "success")
		// session-4 is resumed while its first run is in the background, and that run ends first.
		background = true
		add("parent", 0, begin, "session-4", "worker", "index the code", "")
		background = false
		add("parent", time.Minute, begin, "session-4", "worker", "add the links", "")
		background = true
		add("parent", 10*time.Second, end, "session-4", "worker", "index the code", "success")
		background = false
		add("parent", 5*time.Second, end, "session-4", "worker", "add the links", "success")
		checkStored("parent", "✓ worker · fix the parser · 2m5s", "✗ explorer · find the callers", "✗ explorer · read the log",
			"✓ worker · write the tests · 20s", "✓ worker · write the docs · 7s",
			"✓ worker · index the code · 1m10s", "✓ worker · add the links · 15s")

		// A fork gives all copied events the time of the fork.
		now = now.Add(time.Hour)
		if _, err := store.Fork("parent", sessions.ForkInput{SessionID: "fork"}); err != nil {
			t.Fatal(err)
		}
		add("fork", 0, begin, "session-1", "worker", "check the docs", "")
		add("fork", 5*time.Second, end, "session-1", "worker", "check the docs", "success")
		checkStored("fork", "✓ worker · fix the parser", "✗ explorer · find the callers", "✗ explorer · read the log",
			"✓ worker · write the tests", "✓ worker · write the docs", "✓ worker · index the code", "✓ worker · add the links",
			"✓ worker · check the docs · 5s")
	})
}

// A failed specialist shows the exit code of its run, and none when there is
// none.
func TestFailedSpecialistCardShowsItsExitCode(t *testing.T) {
	labels := func(m model) []string {
		t.Helper()
		got := []string{}
		for _, line := range strings.Split(plainRender(t, m.transcriptView()), "\n") {
			if _, label, ok := strings.Cut(line, "│   error"); ok {
				label, _, _ = strings.Cut("error"+label, " ·")
				got = append(got, label)
			}
		}
		return got
	}
	want := []string{"error (exit code 7)", "error"}

	run := sidebarTestModel()
	run.activeRunID = 1
	for _, msg := range []any{
		specialistStartMsg{runID: 1, name: "worker", description: "fix the parser", childSessionID: "call-1"},
		specialistCompleteMsg{runID: 1, toolCallID: "call-1", childSessionID: "session-1", status: specialistError, exitCode: 7, errorMsg: "stopped"},
		specialistStartMsg{runID: 1, name: "explorer", description: "read the log", childSessionID: "call-2"},
		specialistCompleteMsg{runID: 1, toolCallID: "call-2", status: specialistError, errorMsg: "no such model"},
	} {
		updated, _ := run.Update(msg)
		run = updated.(model)
	}
	if got := labels(run); !slices.Equal(got, want) {
		t.Errorf("run: labels = %q, want %q", got, want)
	}

	stored := sidebarTestModel()
	events := []sessions.Event{}
	for _, payload := range []string{
		`{"childSessionId":"session-1","specialist":"worker","status":"error","exitCode":7}`,
		`{"childSessionId":"session-2","specialist":"explorer","status":"error","exitCode":-1}`,
	} {
		events = append(events, sessions.Event{Type: sessions.EventSpecialistStop, Payload: json.RawMessage(payload)})
	}
	stored.transcript = append(stored.transcript, transcriptRowsFromSessionEvents(events)...)
	if got := labels(stored); !slices.Equal(got, want) {
		t.Errorf("stored session: labels = %q, want %q", got, want)
	}
}

func TestSpecialistTrackerStartAndComplete(t *testing.T) {
	var tracker specialistTracker
	now := time.Date(2026, 6, 18, 12, 0, 0, 0, time.UTC)

	tracker.start("worker", "fix oauth tests", "session-123", now)

	all := tracker.all()
	if len(all) != 1 {
		t.Fatalf("expected 1 specialist, got %d", len(all))
	}
	if all[0].name != "worker" {
		t.Errorf("name = %q, want worker", all[0].name)
	}
	if all[0].status != specialistRunning {
		t.Errorf("status = %v, want specialistRunning", all[0].status)
	}
	if !tracker.hasRunning() {
		t.Error("tracker should have running specialist")
	}

	tracker.complete("session-123", specialistCompleted, 0, "", now.Add(45*time.Second))

	info, ok := tracker.getBySessionID("session-123")
	if !ok {
		t.Fatal("specialist not found after complete")
	}
	if info.status != specialistCompleted {
		t.Errorf("status = %v, want specialistCompleted", info.status)
	}
	if tracker.hasRunning() {
		t.Error("tracker should not have running specialist after completion")
	}
}

func TestSpecialistTrackerIncrementToolCount(t *testing.T) {
	var tracker specialistTracker
	now := time.Now()

	tracker.start("worker", "task", "s1", now)
	tracker.incrementToolCount("s1")
	tracker.incrementToolCount("s1")
	tracker.incrementToolCount("s1")

	info, _ := tracker.getBySessionID("s1")
	if info.toolCount != 3 {
		t.Errorf("toolCount = %d, want 3", info.toolCount)
	}
}

func TestSpecialistTrackerAddTokens(t *testing.T) {
	var tracker specialistTracker
	now := time.Now()

	tracker.start("worker", "task", "s1", now)
	tracker.addTokens("s1", 1000)
	tracker.addTokens("s1", 500)

	info, _ := tracker.getBySessionID("s1")
	if info.tokenCount != 1500 {
		t.Errorf("tokenCount = %d, want 1500", info.tokenCount)
	}
}

func TestSpecialistTrackerClear(t *testing.T) {
	var tracker specialistTracker
	tracker.start("worker", "task", "s1", time.Now())
	tracker.clear()

	if len(tracker.all()) != 0 {
		t.Error("tracker should be empty after clear")
	}
}

func TestSpecialistTrackerDuplicateStart(t *testing.T) {
	var tracker specialistTracker
	now := time.Now()

	tracker.start("worker", "task1", "s1", now)
	tracker.start("worker", "task2", "s1", now.Add(5*time.Second))

	all := tracker.all()
	if len(all) != 1 {
		t.Errorf("duplicate start should update, not add: got %d", len(all))
	}
	if all[0].description != "task2" {
		t.Errorf("description = %q, want task2", all[0].description)
	}
}

func TestSpecialistStatusString(t *testing.T) {
	tests := []struct {
		status specialistStatus
		want   string
	}{
		{specialistRunning, "running"},
		{specialistCompleted, "completed"},
		{specialistError, "error"},
	}
	for _, tt := range tests {
		if got := specialistStatusString(tt.status); got != tt.want {
			t.Errorf("specialistStatusString(%v) = %q, want %q", tt.status, got, tt.want)
		}
	}
}

func TestParseSpecialistStatus(t *testing.T) {
	tests := []struct {
		input string
		want  specialistStatus
	}{
		{"running", specialistRunning},
		{"completed", specialistCompleted},
		{"error", specialistError},
		{"unknown", specialistError},
		{"", specialistError},
	}
	for _, tt := range tests {
		if got := parseSpecialistStatus(tt.input); got != tt.want {
			t.Errorf("parseSpecialistStatus(%q) = %v, want %v", tt.input, got, tt.want)
		}
	}
}

func TestFormatTokenCount(t *testing.T) {
	tests := []struct {
		input int
		want  string
	}{
		{0, "0"},
		{100, "100"},
		{1000, "1,000"},
		{1840, "1,840"},
		{5210, "5,210"},
		{1000000, "1,000,000"},
	}
	for _, tt := range tests {
		if got := formatTokenCount(tt.input); got != tt.want {
			t.Errorf("formatTokenCount(%d) = %q, want %q", tt.input, got, tt.want)
		}
	}
}

func TestFormatSpecialistElapsed(t *testing.T) {
	tests := []struct {
		d    time.Duration
		want string
	}{
		{0, "1s"},
		{5 * time.Second, "5s"},
		{59 * time.Second, "59s"},
		{60 * time.Second, "1m"},
		{65 * time.Second, "1m5s"},
		{125 * time.Second, "2m5s"},
	}
	for _, tt := range tests {
		if got := formatSpecialistElapsed(tt.d); got != tt.want {
			t.Errorf("formatSpecialistElapsed(%v) = %q, want %q", tt.d, got, tt.want)
		}
	}
}

func TestRenderSpecialistCard(t *testing.T) {
	m := newModel(t.Context(), Options{ModelName: "gpt-4"})
	m.width = 80
	now := time.Date(2026, 6, 18, 12, 0, 0, 0, time.UTC)
	m.now = func() time.Time { return now.Add(18 * time.Second) }

	info := specialistInfo{
		name:           "worker",
		description:    "fix oauth tests",
		childSessionID: "s1",
		status:         specialistRunning,
		startedAt:      now,
		toolCount:      3,
		tokenCount:     1840,
	}

	got := m.renderSpecialistCard(info, 80)
	if got == "" {
		t.Fatal("expected non-empty specialist card")
	}
	plain := ansiPattern.ReplaceAllString(got, "")
	// Left-rule: every line starts with │.
	for _, line := range strings.Split(plain, "\n") {
		if !strings.HasPrefix(line, "│") {
			t.Errorf("card line %q should start with │ (left-rule)", line)
		}
	}
	// No rounded border characters.
	for _, ch := range "╭╮╰╯" {
		if strings.ContainsRune(plain, ch) {
			t.Errorf("card must not contain rounded border %q", ch)
		}
	}
	// No hint line.
	if strings.Contains(plain, "[Enter]") || strings.Contains(plain, "view subchat") {
		t.Error("card must not contain the old [Enter] view subchat hint")
	}
	// Content present.
	if !strings.Contains(plain, "worker") {
		t.Error("card should contain specialist name")
	}
}

func TestRenderSpecialistCardOmitsZeroTokens(t *testing.T) {
	// Until usage is bridged from the child, tokenCount stays 0; the card must show
	// the (now-wired) tool-call count without advertising a misleading "0 tokens" (M18).
	m := newModel(t.Context(), Options{ModelName: "gpt-4"})
	m.width = 80
	now := time.Date(2026, 6, 18, 12, 0, 0, 0, time.UTC)
	m.now = func() time.Time { return now.Add(5 * time.Second) }

	info := specialistInfo{
		name:           "worker",
		description:    "do work",
		childSessionID: "s1",
		status:         specialistRunning,
		startedAt:      now,
		toolCount:      2,
		tokenCount:     0,
	}
	plain := ansiPattern.ReplaceAllString(m.renderSpecialistCard(info, 80), "")
	if !strings.Contains(plain, "2 tool calls") {
		t.Errorf("card should show the wired tool-call count, got:\n%s", plain)
	}
	if strings.Contains(plain, "tokens") {
		t.Errorf("card must omit the token segment when tokenCount is 0, got:\n%s", plain)
	}
}

func TestSpecialistTrackerIncrementToolCountByCallID(t *testing.T) {
	// The progress handler increments by the tool-call id while the entry is still
	// keyed by it (before completion reconciles it to the session id) (M18).
	var tracker specialistTracker
	tracker.start("worker", "desc", "call-1", time.Now())
	tracker.incrementToolCount("call-1")
	tracker.incrementToolCount("call-1")
	info, ok := tracker.getBySessionID("call-1")
	if !ok || info.toolCount != 2 {
		t.Fatalf("toolCount via call id = %d (found=%v), want 2", info.toolCount, ok)
	}
}

func TestParseTaskCallArgs(t *testing.T) {
	name, desc := parseTaskCallArgs(`{"name":"worker","description":"fix tests"}`)
	if name != "worker" {
		t.Errorf("name = %q, want worker", name)
	}
	if desc != "fix tests" {
		t.Errorf("description = %q, want 'fix tests'", desc)
	}

	// Fall back to prompt when description is missing
	name2, desc2 := parseTaskCallArgs(`{"name":"explorer","prompt":"map the codebase"}`)
	if name2 != "explorer" {
		t.Errorf("name = %q, want explorer", name2)
	}
	if desc2 != "map the codebase" {
		t.Errorf("description = %q, want 'map the codebase'", desc2)
	}
}

func TestRenderLeftRuleCard(t *testing.T) {
	lines := []string{"header line", "body line"}
	got := renderLeftRuleCard(40, lines, zeroTheme.accent)
	if got == "" {
		t.Fatal("expected non-empty left-rule card")
	}
	plain := ansiPattern.ReplaceAllString(got, "")
	// Left rule present on every line.
	for _, line := range strings.Split(plain, "\n") {
		if !strings.HasPrefix(line, "│") {
			t.Errorf("line %q should start with left rule │", line)
		}
	}
	// No rounded border characters.
	for _, ch := range "╭╮╰╯" {
		if strings.ContainsRune(plain, ch) {
			t.Errorf("left-rule card must not contain %q", ch)
		}
	}
	// Two input lines → two output lines.
	if len(strings.Split(plain, "\n")) != 2 {
		t.Errorf("expected 2 lines, got %d", len(strings.Split(plain, "\n")))
	}
}

func TestRenderSpecialistSummary(t *testing.T) {
	// Empty → no output.
	if got := renderSpecialistSummary(nil, "⠙"); got != "" {
		t.Errorf("empty specialists should produce empty string, got %q", got)
	}

	specialists := []specialistInfo{
		{status: specialistRunning, tokenCount: 1840},
		{status: specialistCompleted, tokenCount: 5210},
	}
	got := renderSpecialistSummary(specialists, "⠙")
	if got == "" {
		t.Fatal("expected non-empty summary for 2 specialists")
	}
	if !strings.Contains(got, "2 specialists") {
		t.Errorf("summary should contain total count, got %q", got)
	}
	if !strings.Contains(got, "1 running") {
		t.Errorf("summary should contain running count, got %q", got)
	}
	if !strings.Contains(got, "1 done") {
		t.Errorf("summary should contain completed count, got %q", got)
	}
	if !strings.Contains(got, "7,050") {
		t.Errorf("summary should contain total tokens, got %q", got)
	}
	// No errors → no error segment.
	if strings.Contains(got, "error") {
		t.Errorf("summary should omit errors when zero, got %q", got)
	}

	// With an error.
	specialists = append(specialists, specialistInfo{status: specialistError, tokenCount: 100})
	got = renderSpecialistSummary(specialists, "⠙")
	if !strings.Contains(got, "1 error") {
		t.Errorf("summary should contain error count, got %q", got)
	}

	// Pluralization: two errored specialists → "2 errors", not "2 error".
	specialists = append(specialists, specialistInfo{status: specialistError, tokenCount: 50})
	got = renderSpecialistSummary(specialists, "⠙")
	if !strings.Contains(got, "2 errors") {
		t.Errorf("summary should pluralize errors, got %q", got)
	}
	if strings.Contains(got, "2 error\n") || strings.Contains(got, "2 error\t") ||
		strings.HasSuffix(got, "2 error") || strings.Contains(got, "2 error·") ||
		strings.Contains(got, "2 error ") {
		t.Errorf("summary should not contain singular '2 error', got %q", got)
	}
}

func TestRenderSpecialistCardWithProgress(t *testing.T) {
	m := newModel(t.Context(), Options{ModelName: "gpt-4"})
	m.width = 80
	now := time.Date(2026, 6, 18, 12, 0, 0, 0, time.UTC)
	m.now = func() time.Time { return now.Add(18 * time.Second) }

	info := specialistInfo{
		name:           "worker",
		description:    "fix tests",
		childSessionID: "s1",
		status:         specialistRunning,
		startedAt:      now,
		toolCount:      3,
		tokenCount:     1840,
		currentTool:    "read_file",
		currentDetail:  "internal/tui/model.go",
	}

	got := m.renderSpecialistCard(info, 80)
	if got == "" {
		t.Fatal("expected non-empty card")
	}
	plain := ansiPattern.ReplaceAllString(got, "")
	if !strings.Contains(plain, "↳ read_file") {
		t.Errorf("card should contain progress line with tool name, got:\n%s", plain)
	}
	if !strings.Contains(plain, "internal/tui/model.go") {
		t.Errorf("card should contain progress detail, got:\n%s", plain)
	}
}
