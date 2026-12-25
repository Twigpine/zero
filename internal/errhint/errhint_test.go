package errhint

import (
	"errors"
	"strings"
	"testing"
)

func TestClassify(t *testing.T) {
	cases := []struct {
		name string
		msg  string
		want Category
	}{
		{"nil-ish empty", "", Unknown},
		{"providerio auth prefix", "auth error: your API key is missing or invalid — run `zero auth`", Auth},
		{"raw 401", "provider request error: 401 Unauthorized", Auth},
		{"invalid api key", "provider request error: invalid_api_key: incorrect key provided", Auth},
		{"rate limit prefix", "rate limit error: 429 too many requests", RateLimit},
		{"local RPM", `rate limit error: local RPM limit for "gpt-4.1" (2 requests/60s); retry in 12s`, LocalRPM},
		{"overloaded", "provider error: model is overloaded, please retry", RateLimit},
		{"resource exhausted gemini", "provider stream error: rpc error: code = ResourceExhausted desc = quota exceeded", RateLimit},
		{"context length openai", "provider request error: this model's maximum context length is 128000 tokens", ContextOverflow},
		{"context_length_exceeded", "provider request error: context_length_exceeded", ContextOverflow},
		{"token count over the maximum", "provider request error: The input token count (1196265) exceeds the maximum number of tokens allowed (1048576).", ContextOverflow},
		{"token count that ends like a status code", "provider request error: maximum context length is 128,000 tokens, but you requested 131,429", ContextOverflow},
		{"throttled tokens", "provider error: Too many tokens, please wait before trying again.", RateLimit},
		{"tokens per minute by status", "provider error: Upstream error 429: too many tokens", RateLimit},
		{"status 429 for a prompt that is too long", "provider error: Upstream error 429: too many tokens, the maximum context length is 128000", ContextOverflow},
		{"too many tokens without a status", "provider error: too many tokens in the prompt", ContextOverflow},
		{"too many tokens with a count that ends like a status code", "provider error: too many tokens: 131,429 > 128,000", ContextOverflow},
		{"too many tokens with a count that starts like a status code", "provider error: too many tokens: 429,131 > 128,000", ContextOverflow},
		{"too many tokens with a count that is a status code", "provider error: too many tokens: 429 over the limit of 128,000", ContextOverflow},
		{"too many tokens after a count that is a status code", "provider error: 429 input tokens; too many tokens", ContextOverflow},
		{"too many tokens before a count that is a status code", "provider error: too many tokens, error: 429 tokens over the limit", ContextOverflow},
		{"too many tokens after a sentence with the count", "provider error: input has 429 tokens; too many tokens (limit 256)", ContextOverflow},
		{"too many tokens before a count with a comma", "provider error: too many tokens: error 429,131 > 128,000", ContextOverflow},
		{"tokens per minute with an HTTP/1.1 status", "provider error: too many tokens (HTTP/1.1 429)", RateLimit},
		{"tokens per minute with an HTTP/2 status", "provider error: too many tokens: HTTP/2 429", RateLimit},
		{"tokens per minute right after the status", "provider error: 429 too many tokens", RateLimit},
		{"tokens per minute with the status at the end", "provider error: too many tokens (status code: 429)", RateLimit},
		{"tokens per minute with only the number at the end", "provider error: too many tokens (429)", RateLimit},
		{"quota in tokens", "provider error: Quota exceeded: too many tokens per minute", RateLimit},
		{"overloaded with a context window", "provider error: the servers for the 1M context window are overloaded", RateLimit},
		{"login without a context window", "provider error: Unauthorized: this key cannot use the 1M context window", Auth},
		{"plan without a long context window", "auth error: your API key is missing or invalid (provider said: the 1M context window is not part of your plan)", Auth},
		{"model not found", "provider request error: 404 the model `gpt-9` does not exist", ModelNotFound},
		{"unknown model", "provider request error: unknown model: sonnet-99", ModelNotFound},
		{"dns failure", "provider stream error: Post \"https://api...\": dial tcp: lookup api.foo.com: no such host", Connectivity},
		{"connection refused", "provider stream error: dial tcp 127.0.0.1:443: connection refused", Connectivity},
		{"deadline", "provider stream error: context deadline exceeded (Client.Timeout exceeded)", Connectivity},
		{"web page instead of an answer", "provider stream error: the server did not answer with an event stream but with a web page. Check the base URL. It sent: <html><script>setTimeout(load)</script> API key, rate limit, maximum context length", Unknown},
		{"provider-marked but no sub-signature", "provider error: something totally unexpected happened", Unknown},

		// An incidental number that merely contains a status-code digit run must NOT
		// be mis-bucketed (digit-boundary check), even behind a provider marker.
		{"incidental latency number", "provider error: request completed in 4290ms then failed", Unknown},
		{"incidental request id", "provider error: request id 14015 failed unexpectedly", Unknown},
		{"standalone 401 still auth", "provider request error: got 401 from upstream", Auth},
		{"standalone 429 still rate limit", "provider error: 429 returned", RateLimit},

		// Local (non-provider) failures must NOT be classified — no provider marker,
		// so no bogus recovery hint attaches to them.
		{"local fs permission denied", "open /etc/shadow: permission denied", Unknown},
		{"local file missing", "stat foo.go: no such file or directory", Unknown},
		{"local model config typo", "unknown model: sonnet-99", Unknown},
		{"tool timeout local", "tool bash timed out after 600s", Unknown},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := Classify(errors.New(tc.msg)); got != tc.want {
				t.Fatalf("Classify(%q) = %v, want %v", tc.msg, got, tc.want)
			}
		})
	}
}

func TestClassifyNil(t *testing.T) {
	if got := Classify(nil); got != Unknown {
		t.Fatalf("Classify(nil) = %v, want Unknown", got)
	}
}

// Context-overflow must win over the connectivity "timeout" catch-all: a message
// mentioning both "context length" and a timeout is an overflow, not a network
// problem.
func TestContextOverflowBeatsConnectivity(t *testing.T) {
	err := errors.New("provider request error: maximum context length exceeded; request timeout")
	if got := Classify(err); got != ContextOverflow {
		t.Fatalf("Classify = %v, want ContextOverflow", got)
	}
}

func TestHintsPresentForKnownCategories(t *testing.T) {
	known := []error{
		errors.New("auth error: bad key"),
		errors.New("rate limit error: 429"),
		errors.New("provider stream error: dial tcp: no such host"),
		errors.New("provider request error: model does not exist"),
		errors.New("provider request error: maximum context length is 128000 tokens"),
	}
	for _, err := range known {
		if h := TUIHint(err); strings.TrimSpace(h) == "" {
			t.Fatalf("TUIHint(%q) empty, want a hint", err)
		}
		if h := CLIHint(err); strings.TrimSpace(h) == "" {
			t.Fatalf("CLIHint(%q) empty, want a hint", err)
		}
	}
	// Unknown yields no hint on either surface.
	unknown := errors.New("provider error: mystery")
	if h := TUIHint(unknown); h != "" {
		t.Fatalf("TUIHint(unknown) = %q, want empty", h)
	}
	if h := CLIHint(unknown); h != "" {
		t.Fatalf("CLIHint(unknown) = %q, want empty", h)
	}
}

// A ChatGPT login has no API key, so its hint must not ask for one.
func TestHintsForAChatGPTLogin(t *testing.T) {
	err := errors.New("auth error: ChatGPT did not accept your sign-in. Run `zero auth chatgpt` to sign in again, then retry.")
	for _, tc := range []struct{ name, hint, want string }{
		{"TUI", TUIHint(err), "/provider"},
		{"CLI", CLIHint(err), "`zero auth chatgpt`"},
	} {
		if !strings.Contains(tc.hint, tc.want) || strings.Contains(tc.hint, "API key") {
			t.Errorf("%s hint = %q, want it to name %s and no API key", tc.name, tc.hint, tc.want)
		}
	}
}

func TestQuotaSpent(t *testing.T) {
	for message, want := range map[string]bool{
		"rate limit error: You exceeded your current quota, please check your plan and billing details.":                        true,
		"rate limit error: The usage limit has been reached":                                                                    true,
		"rate limit error: usage_limit_reached":                                                                                 true,
		"rate limit error: project_spend_limit_exceeded":                                                                        true,
		"rate limit error: rate_limit_exceeded":                                                                                 false,
		"provider request error: Your credit balance is too low to access the Anthropic API.":                                   true,
		"rate limit error: You exceeded your current quota, please check your plan and billing details. Please retry in 31.2s.": false,
		"rate limit error: too many requests":                                                                                   false,
		"rate limit error: Overloaded":                                                                                          false,
		"tool failed: usage limit":                                                                                              false,
	} {
		if got := QuotaSpent(message); got != want {
			t.Errorf("QuotaSpent(%q) = %v, want %v", message, got, want)
		}
	}
}
