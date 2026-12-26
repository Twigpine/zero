package cli

import (
	"bytes"
	"encoding/json"
	"testing"
	"time"

	"github.com/Twigpine/zero/internal/sessions"
	"github.com/Twigpine/zero/internal/usage"
)

type usageSeed struct {
	at      string
	session string
	payload map[string]any
}

func ownUsage(prompt int, completion int) map[string]any {
	return map[string]any{"promptTokens": prompt, "completionTokens": completion, "totalTokens": prompt + completion}
}

func rollupUsage(child string, runID string, requests int, prompt int, completion int) map[string]any {
	payload := ownUsage(prompt, completion)
	payload["source"] = "specialist"
	payload["childSessionId"] = child
	payload["taskId"] = child
	payload["runId"] = runID
	payload["usageEvents"] = requests
	return payload
}

func usageReportFor(t *testing.T, childSessions []string, seeds []usageSeed, args ...string) usage.Report {
	t.Helper()
	now := time.Date(2026, 6, 1, 9, 0, 0, 0, time.UTC)
	store := sessions.NewStore(sessions.StoreOptions{RootDir: t.TempDir(), Now: func() time.Time { return now }})
	if _, err := store.Create(sessions.CreateInput{SessionID: "parent", ModelID: "gpt-4.1"}); err != nil {
		t.Fatalf("Create parent: %v", err)
	}
	for _, child := range childSessions {
		if _, err := store.Create(sessions.CreateInput{SessionID: child, SessionKind: sessions.SessionKindChild, ParentSessionID: "parent", ModelID: "gpt-4.1"}); err != nil {
			t.Fatalf("Create %s: %v", child, err)
		}
	}
	for _, seed := range seeds {
		at, err := time.Parse(time.RFC3339, seed.at)
		if err != nil {
			t.Fatalf("parse time: %v", err)
		}
		now = at
		if _, err := store.AppendEvent(seed.session, sessions.AppendEventInput{Type: sessions.EventUsage, Payload: seed.payload}); err != nil {
			t.Fatalf("AppendEvent: %v", err)
		}
	}
	var stdout, stderr bytes.Buffer
	exitCode := runWithDeps(append([]string{"usage", "report", "--json"}, args...), &stdout, &stderr, appDeps{
		newSessionStore: func() *sessions.Store { return store },
		inspectChanges:  stubInspectChanges(""),
	})
	if exitCode != exitSuccess {
		t.Fatalf("exit = %d: %s", exitCode, stderr.String())
	}
	var report usage.Report
	if err := json.Unmarshal(stdout.Bytes(), &report); err != nil {
		t.Fatalf("decode report: %v\n%s", err, stdout.String())
	}
	return report
}

func TestRunUsageCountsSpecialistTokensOnce(t *testing.T) {
	const day1, day2 = "2026-06-01T23:59:00Z", "2026-06-02T00:01:00Z"
	// One main request, then a specialist run of two requests that ends after
	// midnight, then a second run of the same specialist session.
	seeds := []usageSeed{
		{day1, "parent", ownUsage(900, 100)},
		{day1, "child", ownUsage(1800, 200)},
		{day1, "child", ownUsage(2700, 300)},
		{day2, "parent", rollupUsage("child", "run1", 2, 4500, 500)},
		{day2, "child", ownUsage(3600, 400)},
		{day2, "parent", rollupUsage("child", "run2", 1, 3600, 400)},
	}
	tests := []struct {
		name         string
		children     []string
		seeds        []usageSeed
		args         []string
		wantTokens   int
		wantRequests int
	}{
		{"all sessions", []string{"child"}, seeds, nil, 10000, 4},
		{"parent only keeps the rollups", []string{"child"}, seeds, []string{"--session", "parent"}, 10000, 4},
		{"child only", []string{"child"}, seeds, []string{"--session", "child"}, 9000, 3},
		{"since the second day", []string{"child"}, seeds, []string{"--since", "2026-06-02"}, 4000, 1},
		{"child session is gone", nil, []usageSeed{seeds[0], seeds[3], seeds[5]}, nil, 10000, 4},
		{"child without usage of its own", []string{"child"}, []usageSeed{seeds[0], seeds[3]}, nil, 6000, 3},
		{
			"specialist started by a specialist", []string{"child", "grandchild"},
			[]usageSeed{
				{day1, "grandchild", ownUsage(900, 100)},
				{day1, "child", rollupUsage("grandchild", "run1", 1, 900, 100)},
				{day1, "child", ownUsage(1800, 200)},
				{day1, "parent", rollupUsage("child", "run2", 1, 1800, 200)},
			},
			nil, 3000, 2,
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			report := usageReportFor(t, tc.children, tc.seeds, tc.args...)
			if report.Total.TotalTokens != tc.wantTokens || report.Total.Requests != tc.wantRequests {
				t.Fatalf("total = %d tokens in %d requests, want %d in %d", report.Total.TotalTokens, report.Total.Requests, tc.wantTokens, tc.wantRequests)
			}
			tokens, requests := 0, 0
			for _, bucket := range report.Buckets {
				tokens += bucket.TotalTokens
				requests += bucket.Requests
			}
			if tokens != tc.wantTokens || requests != tc.wantRequests {
				t.Fatalf("day rows add up to %d tokens in %d requests, want %d in %d", tokens, requests, tc.wantTokens, tc.wantRequests)
			}
		})
	}
}
