package gemini

import (
	"net/http"
	"testing"

	"github.com/Twigpine/zero/internal/providers/providerio"
	"github.com/Twigpine/zero/internal/zeroruntime"
)

func init() {
	providerio.ShrinkBackoffForTest()
}

const (
	usageOnly   = `{"usageMetadata":{"promptTokenCount":12}}`
	textPart    = `{"candidates":[{"content":{"parts":[{"text":"answer"}]}}]}`
	overloaded  = `{"error":{"code":503,"message":"refused","status":"UNAVAILABLE"}}`
	minuteLimit = `{"error":{"code":429,"message":"refused","status":"RESOURCE_EXHAUSTED","details":[{"@type":"type.googleapis.com/google.rpc.QuotaFailure","violations":[{"quotaId":"GenerateRequestsPerMinutePerProjectPerModel-FreeTier"}]}]}}`
	dayLimit    = `{"error":{"code":429,"message":"refused","status":"RESOURCE_EXHAUSTED","details":[{"@type":"type.googleapis.com/google.rpc.QuotaFailure","violations":[{"quotaId":"GenerateRequestsPerDayPerProjectPerModel-FreeTier"}]}]}}`
	dayEscaped  = `{"error":{"code":429,"message":"refused","status":"RESOURCE_EXHAUSTED","details":[{"@type":"type.googleapis.com/google.rpc.QuotaFailure","violations":[{"quotaId":"GenerateRequestsPer\u0044ayPerProjectPerModel-FreeTier"}]}]}}`
)

// streamTurns answers the n-th request with the n-th list of payloads, and every later
// one with the last list. An empty list stands for status 503. It returns what the run
// sees and the number of requests.
func streamTurns(t *testing.T, turns ...[]string) (zeroruntime.CollectedStream, int) {
	t.Helper()
	requests := 0
	provider := newTestProvider(t, func(w http.ResponseWriter, _ *http.Request) {
		turn := turns[min(requests, len(turns)-1)]
		requests++
		if len(turn) == 0 {
			http.Error(w, "refused", http.StatusServiceUnavailable)
		}
		for _, payload := range turn {
			writeSSE(w, payload)
		}
	})
	stream, err := provider.StreamCompletion(t.Context(), validRequest())
	if err != nil {
		t.Fatalf("StreamCompletion: %v", err)
	}
	return zeroruntime.CollectStream(t.Context(), stream), requests
}

// A server that has already sent status 200 can only report inside the stream that it
// is busy. The request has to wait for that as it waits for the same HTTP status.
func TestStreamWaitsWhenTheServerRefusesInsideTheStream(t *testing.T) {
	t.Parallel()
	for name, refused := range map[string][]string{
		"overloaded":             {overloaded},
		"overloaded after usage": {usageOnly, overloaded},
		"limit per minute":       {minuteLimit},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			collected, requests := streamTurns(t, refused, refused, []string{textPart})
			if collected.Text != "answer" || collected.Error != "" || requests != 3 {
				t.Errorf("text = %q, error = %q after %d requests, want the answer to the third", collected.Text, collected.Error, requests)
			}
			// It gives up after as many requests as for the HTTP status, also when the
			// server uses both ways.
			for _, turns := range [][][]string{{refused}, {refused, nil}, {nil, refused}, {nil, nil, nil, nil, nil, refused}} {
				collected, requests = streamTurns(t, turns...)
				if collected.Error != "rate limit error: refused" || requests != 6 {
					t.Errorf("error = %q after %d requests, want a rate limit after 6", collected.Error, requests)
				}
			}
		})
	}
}

func TestStreamIsNotRepeatedAfterAnError(t *testing.T) {
	t.Parallel()
	for name, turn := range map[string][]string{
		"after text":                {textPart, overloaded},
		"after hidden thinking":     {`{"candidates":[{"content":{"parts":[{"text":"hm","thought":true}]}}]}`, overloaded},
		"after a dropped tool call": {`{"candidates":[{"content":{"parts":[{"functionCall":{}}]}}]}`, overloaded},
		"after a top-level call":    {`{"functionCalls":[{"name":"grep","args":{}}]}`, overloaded},
		"limit per day":             {dayLimit},
		"limit per day, escaped":    {dayEscaped},
		"internal error":            {`{"error":{"code":500,"message":"refused","status":"INTERNAL"}}`},
		"without a code":            {`{"error":{"message":"refused"}}`},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			collected, requests := streamTurns(t, turn)
			if collected.Error == "" || requests != 1 {
				t.Errorf("error = %q after %d requests, want an error after the first", collected.Error, requests)
			}
		})
	}
}
