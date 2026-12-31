package usage

import (
	"encoding/json"
	"math"
	"testing"

	"github.com/Twigpine/zero/internal/modelregistry"
	"github.com/Twigpine/zero/internal/sessions"
	"github.com/Twigpine/zero/internal/zeroruntime"
)

func usageEvent(t *testing.T, sessionID string, sequence int, createdAt string, prompt int, completion int) sessions.Event {
	t.Helper()
	payload, err := json.Marshal(map[string]any{
		"promptTokens":     prompt,
		"completionTokens": completion,
		"totalTokens":      prompt + completion,
	})
	if err != nil {
		t.Fatalf("marshal payload: %v", err)
	}
	return sessions.Event{
		SessionID: sessionID,
		Sequence:  sequence,
		Type:      sessions.EventUsage,
		CreatedAt: createdAt,
		Payload:   payload,
	}
}

func TestBuildReportBucketsByDayAndSumsTokens(t *testing.T) {
	registry, err := modelregistry.DefaultRegistry()
	if err != nil {
		t.Fatalf("DefaultRegistry: %v", err)
	}
	events := []sessions.Event{
		usageEvent(t, "s1", 1, "2026-06-01T09:00:00Z", 1000, 200),
		usageEvent(t, "s1", 2, "2026-06-01T11:00:00Z", 500, 100),
		usageEvent(t, "s2", 1, "2026-06-02T09:00:00Z", 2000, 400),
		// Non-UTC offset event: local day is 2026-06-01, but its UTC instant is
		// 2026-06-02T06:30:00Z, so it must bucket under 2026-06-02 (the UTC day),
		// not 2026-06-01.
		usageEvent(t, "s3", 1, "2026-06-01T23:30:00-07:00", 300, 50),
	}
	meta := []sessions.Metadata{
		{SessionID: "s1", ModelID: "gpt-4.1"},
		{SessionID: "s2", ModelID: "gpt-4.1"},
		{SessionID: "s3", ModelID: "gpt-4.1"},
	}

	report, err := BuildReport(events, meta, &registry, 70)
	if err != nil {
		t.Fatalf("BuildReport: %v", err)
	}
	if len(report.Buckets) != 2 {
		t.Fatalf("expected 2 day buckets, got %d", len(report.Buckets))
	}
	if report.Buckets[0].Date != "2026-06-01" || report.Buckets[1].Date != "2026-06-02" {
		t.Fatalf("buckets not sorted by date: %+v", report.Buckets)
	}
	if report.Buckets[0].Requests != 2 || report.Buckets[0].TotalTokens != 1800 {
		t.Fatalf("day-1 aggregation wrong: %+v", report.Buckets[0])
	}
	// Day-2 holds the UTC 2026-06-02 event (2400 tokens) plus the offset event
	// whose UTC day is also 2026-06-02 (350 tokens) = 2 requests, 2750 tokens.
	if report.Buckets[1].Requests != 2 || report.Buckets[1].TotalTokens != 2750 {
		t.Fatalf("day-2 aggregation wrong (offset event must bucket under UTC 2026-06-02): %+v", report.Buckets[1])
	}
	if report.Total.Requests != 4 || report.Total.TotalTokens != 4550 {
		t.Fatalf("totals wrong: %+v", report.Total)
	}
	if !report.LOCEstimated {
		t.Fatalf("expected LOCEstimated=true")
	}
	if report.NetLOC != 70 {
		t.Fatalf("NetLOC = %d, want 70", report.NetLOC)
	}
}

func TestBuildReportReconstructsCostFromMetadataModel(t *testing.T) {
	registry, err := modelregistry.DefaultRegistry()
	if err != nil {
		t.Fatalf("DefaultRegistry: %v", err)
	}
	events := []sessions.Event{
		usageEvent(t, "s1", 1, "2026-06-01T09:00:00Z", 1000, 200),
	}
	meta := []sessions.Metadata{{SessionID: "s1", ModelID: "gpt-4.1"}}

	report, err := BuildReport(events, meta, &registry, 10)
	if err != nil {
		t.Fatalf("BuildReport: %v", err)
	}

	model, err := registry.Require("gpt-4.1")
	if err != nil {
		t.Fatalf("Require: %v", err)
	}
	want, err := modelregistry.CalculateCost(model, zeroruntime.Usage{InputTokens: 1000, OutputTokens: 200})
	if err != nil {
		t.Fatalf("CalculateCost: %v", err)
	}
	if report.Total.TotalCost != want.TotalCost {
		t.Fatalf("reconstructed cost = %v, want %v", report.Total.TotalCost, want.TotalCost)
	}
}

func TestBuildReportPricesFromEventModelWhenPresent(t *testing.T) {
	registry, err := modelregistry.DefaultRegistry()
	if err != nil {
		t.Fatalf("DefaultRegistry: %v", err)
	}
	// An escalation-run event carries its own model. The session metadata has no
	// model id, so cost can only be reconstructed from the event's model — proving
	// the report prefers payload.Model rather than ignoring it.
	payload, err := json.Marshal(map[string]any{
		"promptTokens":     1000,
		"completionTokens": 200,
		"totalTokens":      1200,
		"model":            "gpt-4.1",
	})
	if err != nil {
		t.Fatalf("marshal payload: %v", err)
	}
	events := []sessions.Event{{
		SessionID: "s1",
		Sequence:  1,
		Type:      sessions.EventUsage,
		CreatedAt: "2026-06-01T09:00:00Z",
		Payload:   payload,
	}}
	meta := []sessions.Metadata{{SessionID: "s1", ModelID: ""}} // no session-level model

	report, err := BuildReport(events, meta, &registry, 10)
	if err != nil {
		t.Fatalf("BuildReport: %v", err)
	}
	model, err := registry.Require("gpt-4.1")
	if err != nil {
		t.Fatalf("Require: %v", err)
	}
	want, err := modelregistry.CalculateCost(model, zeroruntime.Usage{InputTokens: 1000, OutputTokens: 200})
	if err != nil {
		t.Fatalf("CalculateCost: %v", err)
	}
	if want.TotalCost <= 0 {
		t.Fatalf("precondition: expected non-zero cost for the event model")
	}
	if report.Total.TotalCost != want.TotalCost {
		t.Fatalf("cost = %v, want %v (must price from the event's model, not the empty session model)", report.Total.TotalCost, want.TotalCost)
	}
}

func TestBuildReportRatiosGuardNetZero(t *testing.T) {
	registry, err := modelregistry.DefaultRegistry()
	if err != nil {
		t.Fatalf("DefaultRegistry: %v", err)
	}
	events := []sessions.Event{usageEvent(t, "s1", 1, "2026-06-01T09:00:00Z", 1000, 200)}
	meta := []sessions.Metadata{{SessionID: "s1", ModelID: "gpt-4.1"}}

	report, err := BuildReport(events, meta, &registry, 0)
	if err != nil {
		t.Fatalf("BuildReport: %v", err)
	}
	if report.TokensPerNetLOC != 0 || report.CostPerNetLOC != 0 {
		t.Fatalf("expected zeroed ratios for net<=0, got tokens=%v cost=%v", report.TokensPerNetLOC, report.CostPerNetLOC)
	}
	if report.NetLOCPositive {
		t.Fatalf("expected NetLOCPositive=false for net=0")
	}

	report, err = BuildReport(events, meta, &registry, 600)
	if err != nil {
		t.Fatalf("BuildReport: %v", err)
	}
	if !report.NetLOCPositive || report.TokensPerNetLOC != 2 {
		t.Fatalf("expected tokens/net = 1200/600 = 2, got %v (positive=%v)", report.TokensPerNetLOC, report.NetLOCPositive)
	}
}

func TestBuildReportPricesFromSessionModelWhenOnlyResolvedModelPresent(t *testing.T) {
	registry, err := modelregistry.DefaultRegistry()
	if err != nil {
		t.Fatalf("DefaultRegistry: %v", err)
	}
	payload, err := json.Marshal(map[string]any{
		"promptTokens":     1000,
		"completionTokens": 200,
		"totalTokens":      1200,
		"resolvedModel":    "deepseek/deepseek-r1:free",
	})
	if err != nil {
		t.Fatalf("marshal payload: %v", err)
	}
	events := []sessions.Event{{
		SessionID: "s1", Sequence: 1, Type: sessions.EventUsage,
		CreatedAt: "2026-06-01T09:00:00Z", Payload: payload,
	}}
	meta := []sessions.Metadata{{SessionID: "s1", ModelID: "gpt-4.1"}}
	report, err := BuildReport(events, meta, &registry, 10)
	if err != nil {
		t.Fatalf("BuildReport: %v", err)
	}
	model, err := registry.Require("gpt-4.1")
	if err != nil {
		t.Fatalf("Require: %v", err)
	}
	want, err := modelregistry.CalculateCost(model, zeroruntime.Usage{InputTokens: 1000, OutputTokens: 200})
	if err != nil {
		t.Fatalf("CalculateCost: %v", err)
	}
	if report.Total.TotalCost != want.TotalCost {
		t.Fatalf("cost = %v, want %v (must price from session model, not resolvedModel)", report.Total.TotalCost, want.TotalCost)
	}
}

func TestBuildReportEscalationModelPrecedenceUnchanged(t *testing.T) {
	registry, err := modelregistry.DefaultRegistry()
	if err != nil {
		t.Fatalf("DefaultRegistry: %v", err)
	}
	payload, err := json.Marshal(map[string]any{
		"promptTokens":     1000,
		"completionTokens": 200,
		"totalTokens":      1200,
		"model":            "gpt-4.1",
		"resolvedModel":    "deepseek/deepseek-r1:free",
	})
	if err != nil {
		t.Fatalf("marshal payload: %v", err)
	}
	events := []sessions.Event{{
		SessionID: "s1", Sequence: 1, Type: sessions.EventUsage,
		CreatedAt: "2026-06-01T09:00:00Z", Payload: payload,
	}}
	meta := []sessions.Metadata{{SessionID: "s1", ModelID: "claude-sonnet-4.5"}}
	report, err := BuildReport(events, meta, &registry, 10)
	if err != nil {
		t.Fatalf("BuildReport: %v", err)
	}
	model, err := registry.Require("gpt-4.1")
	if err != nil {
		t.Fatalf("Require: %v", err)
	}
	want, err := modelregistry.CalculateCost(model, zeroruntime.Usage{InputTokens: 1000, OutputTokens: 200})
	if err != nil {
		t.Fatalf("CalculateCost: %v", err)
	}
	if report.Total.TotalCost != want.TotalCost {
		t.Fatalf("cost = %v, want %v (must price payload.model, not session or resolvedModel)", report.Total.TotalCost, want.TotalCost)
	}
}

func TestBuildReportTotalsIgnoreResolvedModelKey(t *testing.T) {
	registry, err := modelregistry.DefaultRegistry()
	if err != nil {
		t.Fatalf("DefaultRegistry: %v", err)
	}
	base := usageEvent(t, "s1", 1, "2026-06-01T09:00:00Z", 1000, 200)
	withRM, err := json.Marshal(map[string]any{
		"promptTokens":     1000,
		"completionTokens": 200,
		"totalTokens":      1200,
		"resolvedModel":    "deepseek/deepseek-r1:free",
	})
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	eventsWith := []sessions.Event{{SessionID: "s1", Sequence: 1, Type: sessions.EventUsage, CreatedAt: base.CreatedAt, Payload: withRM}}
	eventsWithout := []sessions.Event{base}
	meta := []sessions.Metadata{{SessionID: "s1", ModelID: "gpt-4.1"}}
	plain, err := BuildReport(eventsWithout, meta, &registry, 10)
	if err != nil {
		t.Fatalf("BuildReport plain: %v", err)
	}
	with, err := BuildReport(eventsWith, meta, &registry, 10)
	if err != nil {
		t.Fatalf("BuildReport with resolvedModel: %v", err)
	}
	if plain.Total != with.Total {
		t.Fatalf("totals differ: plain %+v vs with %+v", plain.Total, with.Total)
	}
	if len(plain.Buckets) != len(with.Buckets) {
		t.Fatalf("bucket count %d vs %d", len(plain.Buckets), len(with.Buckets))
	}
	for i := range plain.Buckets {
		if plain.Buckets[i] != with.Buckets[i] {
			t.Fatalf("bucket[%d] plain %+v vs with %+v", i, plain.Buckets[i], with.Buckets[i])
		}
	}
}

func TestBuildReportIgnoresNonUsageEvents(t *testing.T) {
	registry, err := modelregistry.DefaultRegistry()
	if err != nil {
		t.Fatalf("DefaultRegistry: %v", err)
	}
	events := []sessions.Event{
		{SessionID: "s1", Sequence: 1, Type: sessions.EventMessage, CreatedAt: "2026-06-01T09:00:00Z"},
		usageEvent(t, "s1", 2, "2026-06-01T09:30:00Z", 1000, 200),
	}
	meta := []sessions.Metadata{{SessionID: "s1", ModelID: "gpt-4.1"}}

	report, err := BuildReport(events, meta, &registry, 10)
	if err != nil {
		t.Fatalf("BuildReport: %v", err)
	}
	if report.Total.Requests != 1 {
		t.Fatalf("expected non-usage event ignored, got %d requests", report.Total.Requests)
	}
}

// What the ChatGPT login uses has no price per token, whatever the API charges for it.
func TestReportDoesNotPriceTheLogin(t *testing.T) {
	registry, err := modelregistry.DefaultRegistry()
	if err != nil {
		t.Fatal(err)
	}
	record := func(catalogID string) sessions.Event {
		payload, err := json.Marshal(EventUsagePayload(catalogID, zeroruntime.Usage{InputTokens: 100_000}))
		if err != nil {
			t.Fatal(err)
		}
		return sessions.Event{SessionID: "s", Type: sessions.EventUsage, CreatedAt: "2026-12-31T09:00:00Z", Payload: payload}
	}
	for _, test := range []struct {
		name    string
		session string // the provider that the session names
		records []string
		want    float64
	}{
		{"key", "openai", []string{"openai"}, 0.2},
		{"login", "openai-compatible", []string{"chatgpt"}, 0},
		{"switched to a key", "chatgpt", []string{"chatgpt", "openai"}, 0.2},
		{"switched to the login", "openai", []string{"openai", "chatgpt"}, 0.2},
		{"record without a provider after one of the login", "openai-compatible", []string{"chatgpt", ""}, 0},
		{"older record of the login", "chatgpt", []string{""}, 0},
		{"older record of a key", "openai", []string{""}, 0.2},
	} {
		events := []sessions.Event{}
		for _, catalogID := range test.records {
			events = append(events, record(catalogID))
		}
		report, err := BuildReport(events, []sessions.Metadata{{SessionID: "s", ModelID: "gpt-6.2-sol", Provider: test.session}}, &registry, 0)
		if err != nil {
			t.Fatal(err)
		}
		if math.Abs(report.Total.TotalCost-test.want) > 1e-9 || report.Total.InputTokens != 100_000*len(test.records) {
			t.Errorf("%s: %+v, want a cost of %v", test.name, report.Total, test.want)
		}
	}
}
