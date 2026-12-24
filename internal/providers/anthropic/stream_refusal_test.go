package anthropic

import (
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/Twigpine/zero/internal/zeroruntime"
)

const (
	messageStart = `{"type":"message_start","message":{"usage":{"input_tokens":12,"output_tokens":1}}}`
	ping         = `{"type":"ping"}`
	textStart    = `{"type":"content_block_start","index":0,"content_block":{"type":"text","text":""}}`
	textDelta    = `{"type":"content_block_delta","index":0,"delta":{"type":"text_delta","text":"answer"}}`
	overloaded   = `{"type":"error","error":{"type":"overloaded_error","message":"refused"}}`
	rateLimited  = `{"type":"error","error":{"type":"rate_limit_error","message":"refused"}}`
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
			writeSSEEvent(w, "", payload)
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
		"overloaded":                 {overloaded},
		"overloaded after the start": {messageStart, ping, overloaded},
		"rate limit":                 {rateLimited},
		"rate limit with a code":     {`{"type":"error","error":{"type":"rate_limit_error","code":1302,"message":"refused"}}`},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			collected, requests := streamTurns(t, refused, refused, []string{messageStart, textStart, textDelta})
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
		"after text":                 {messageStart, textStart, textDelta, overloaded},
		"after an empty block":       {messageStart, textStart, overloaded},
		"after text without a start": {textDelta, overloaded},
		"after thinking":             {messageStart, `{"type":"content_block_start","index":0,"content_block":{"type":"thinking"}}`, rateLimited},
		"after a tool call":          {messageStart, `{"type":"content_block_start","index":0,"content_block":{"type":"tool_use","id":"toolu_1","name":"grep"}}`, overloaded},
		"after a dropped tool call":  {messageStart, `{"type":"content_block_start","index":0,"content_block":{"type":"tool_use"}}`, overloaded},
		"after an empty answer":      {messageStart, `{"type":"message_delta","delta":{"stop_reason":"end_turn"},"usage":{"output_tokens":3}}`, overloaded},
		"api_error":                  {messageStart, `{"type":"error","error":{"type":"api_error","message":"refused"}}`},
		"used up quota":              {`{"type":"error","error":{"type":"rate_limit_error","code":"insufficient_quota","message":"refused"}}`},
		"used up quota as the type":  {`{"type":"error","error":{"type":"exceeded_current_quota_error","message":"refused"}}`},
		"without a type":             {`{"type":"error"}`},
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

// A repeat starts with the corrected request. The first one would be refused again, and
// the header for block_binding would go with a request that does not have the setting.
func TestRepeatKeepsTheCorrectedRequest(t *testing.T) {
	t.Parallel()
	bodies, betas, refused := []string{}, []string{}, false
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		data, _ := io.ReadAll(r.Body)
		body := string(data)
		bodies, betas = append(bodies, body), append(betas, r.Header.Get(betaHeader))
		switch {
		case strings.Contains(body, `"type":"enabled"`):
			http.Error(w, `{"error":{"message":"thinking.type.enabled is not supported for this model"}}`, http.StatusBadRequest)
		case !strings.Contains(body, "block_binding"):
			http.Error(w, `{"error":{"message":"The block is bound to a different conversation."}}`, http.StatusBadRequest)
		case strings.Contains(body, `"max_tokens":64000`):
			http.Error(w, `{"error":{"message":"max_tokens is too large"}}`, http.StatusBadRequest)
		case !refused:
			refused = true
			writeSSEEvent(w, "", overloaded)
		default:
			writeSSEEvent(w, "", textStart)
			writeSSEEvent(w, "", textDelta)
		}
	}))
	defer server.Close()
	provider, err := New(Options{BaseURL: server.URL, Model: "team-default", MaxTokens: 64_000, MaxTokensListed: true})
	if err != nil {
		t.Fatal(err)
	}
	request := validRequest()
	request.ReasoningEffort = "high"
	stream, err := provider.StreamCompletion(t.Context(), request)
	if err != nil {
		t.Fatal(err)
	}
	if collected := zeroruntime.CollectStream(t.Context(), stream); collected.Text != "answer" || collected.Error != "" {
		t.Errorf("text = %q, error = %q, want the answer", collected.Text, collected.Error)
	}
	if len(bodies) != 5 || bodies[4] != bodies[3] {
		t.Errorf("sent %q, want three corrections and the last request twice", bodies)
	}
	if want := []string{"", "", bindingBeta, bindingBeta, bindingBeta}; !slices.Equal(betas, want) {
		t.Errorf("beta headers = %q, want %q", betas, want)
	}
}
