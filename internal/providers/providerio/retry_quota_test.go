package providerio

import (
	"context"
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/Twigpine/zero/internal/zeroruntime"
)

// A 429 about a used up quota does not go away, so it must be reported at once. Every
// other 429 is still waited for, and the caller can read the whole body either way.
func TestSendWithRetryDoesNotWaitForAUsedUpQuota(t *testing.T) {
	shrinkBackoff(t)
	const openAI, alibaba = "https://api.openai.com/v1", "https://dashscope-intl.aliyuncs.com/compatible-mode/v1"
	long := strings.Repeat("x", 100*1024)
	for name, tc := range map[string]struct {
		url, body string
		requests  int
	}{
		"quota code":            {openAI, `{"error":{"code":"insufficient_quota","message":"quota"}}`, 1},
		"quota type":            {openAI, `{"error":{"code":"credit_balance_exhausted","type":"insufficient_quota"}}`, 1},
		"spend limit":           {openAI, `{"error":{"code":"project_spend_limit_exceeded"}}`, 1},
		"plan":                  {openAI, `{"error":{"type":"usage_limit_reached"}}`, 1},
		"Moonshot balance":      {"https://api.moonshot.ai/v1", `{"error":{"type":"exceeded_current_quota_error"}}`, 1},
		"Alibaba tokens":        {alibaba, `{"error":{"code":"insufficient_quota","type":"insufficient_quota"}}`, 3},
		"rate limit":            {openAI, `{"error":{"code":"rate_limit_exceeded","type":"tokens","message":"quota per minute"}}`, 3},
		"status as the code":    {openAI, `{"error":{"code":429,"status":"RESOURCE_EXHAUSTED","message":"exceeded your current quota"}}`, 3},
		"no JSON, a large page": {openAI, long, 3},
		"empty":                 {openAI, "", 3},
	} {
		t.Run(name, func(t *testing.T) {
			requests := 0
			client := &http.Client{Transport: roundTripperFunc(func(r *http.Request) (*http.Response, error) {
				requests++
				return &http.Response{StatusCode: http.StatusTooManyRequests, Body: io.NopCloser(strings.NewReader(tc.body)), Request: r}, nil
			})}
			response, err := SendWithRetry(context.Background(), client, http.MethodPost, tc.url, []byte("{}"), nil, 3)
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = response.Body.Close() }()
			if requests != tc.requests {
				t.Errorf("%d requests, want %d", requests, tc.requests)
			}
			if body, err := io.ReadAll(response.Body); err != nil || string(body) != tc.body {
				t.Errorf("read %d bytes of the body, error %v, want all %d", len(body), err, len(tc.body))
			}
		})
	}
}

type readerFunc func([]byte) (int, error)

func (read readerFunc) Read(p []byte) (int, error) { return read(p) }

// A server can keep the connection open after the error. Waiting for the end of the
// body would hold up the retry for as long as it does.
func TestSendWithRetryReadsOnlyTheErrorBeforeARetry(t *testing.T) {
	shrinkBackoff(t)
	requests := 0
	client := &http.Client{Transport: roundTripperFunc(func(r *http.Request) (*http.Response, error) {
		if requests++; requests > 1 {
			return &http.Response{StatusCode: http.StatusOK, Body: http.NoBody, Request: r}, nil
		}
		body := io.MultiReader(strings.NewReader(`{"error":{"code":"rate_limit_exceeded"}}`), readerFunc(func([]byte) (int, error) {
			t.Error("read on after the end of the error")
			return 0, io.EOF
		}))
		return &http.Response{StatusCode: http.StatusTooManyRequests, Body: io.NopCloser(body), Request: r}, nil
	})}
	response, err := SendWithRetry(context.Background(), client, http.MethodPost, "https://api.openai.com/v1", []byte("{}"), nil, 3)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = response.Body.Close() }()
	if response.StatusCode != http.StatusOK || requests != 2 {
		t.Errorf("status %d after %d requests, want 200 after 2", response.StatusCode, requests)
	}
}

// The caller sees the refusal that it cancelled the wait for, not a further attempt.
func TestRetryRefusedStopsWhenCancelled(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	events := make(chan zeroruntime.StreamEvent, 1)
	calls := 0
	RetryRefused(ctx, events, func(int) *zeroruntime.StreamEvent {
		calls++
		cancel()
		return &zeroruntime.StreamEvent{Type: zeroruntime.StreamEventError, Error: "refused"}
	})
	if calls != 1 || len(events) != 1 || (<-events).Error != "refused" {
		t.Errorf("%d attempts after the run was cancelled, want 1 and its error", calls)
	}
}

// Without this, every refusal inside a stream would allow a full round of refusals by
// status.
func TestRetryRefusedLeavesFewerAttemptsForTheStatus(t *testing.T) {
	shrinkBackoff(t)
	events := make(chan zeroruntime.StreamEvent, 1)
	var attempts []int
	RetryRefused(context.Background(), events, func(left int) *zeroruntime.StreamEvent {
		attempts = append(attempts, left)
		return &zeroruntime.StreamEvent{Type: zeroruntime.StreamEventError, Error: "refused"}
	})
	if len(attempts) != defaultMaxRetryAttempts || attempts[0] != defaultMaxRetryAttempts || attempts[len(attempts)-1] != 1 || len(events) != 1 {
		t.Errorf("attempts left = %v with %d errors, want 6 down to 1 and one error", attempts, len(events))
	}
}
