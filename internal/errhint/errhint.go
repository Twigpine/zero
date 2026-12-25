// Package errhint classifies provider/model failures into a few user-actionable
// categories and turns them into a one-line "next step" hint.
//
// Provider errors already arrive with a classified string prefix from
// providerio.ClassifiedError ("auth error:", "rate limit error:", …); lower-level
// failures (DNS, TLS, timeouts, context-length) arrive as raw driver or library
// messages. Classify matches both so the interactive error row (TUI) and the
// `zero exec` provider-error path (CLI) can append one concrete next step instead
// of dumping an identical red blob for every failure mode.
package errhint

import (
	"regexp"
	"strings"
)

// Category buckets a provider/model failure into a small set of classes that each
// map to a distinct recovery action.
type Category int

const (
	// Unknown means the error didn't match any known signature; callers should
	// emit no hint rather than guess.
	Unknown Category = iota
	Auth
	RateLimit
	Connectivity
	ModelNotFound
	ContextOverflow
	LocalRPM
)

// providerMarkers are the prefixes the provider layer attaches to every
// provider-originated failure: providerio.ClassifiedError emits "auth error:",
// "rate limit error:", "provider error:", and "provider request error:", and the
// streaming paths wrap transport/decoding failures as "provider stream error:".
// A UI surface's error can also be a *local* failure (a tool's "permission
// denied", a "file does not exist", a config error), so Classify only proceeds
// past this gate for messages that are recognizably from the provider — otherwise
// a broad substring like "does not exist" would attach a bogus /model hint to an
// unrelated local error.
var providerMarkers = []string{
	"auth error:",
	"rate limit error:",
	"provider error:",
	"provider request error:",
	"provider stream error:",
}

// authTexts and throttleTexts are the ways providers say that they refused a login
// or that they are busy.
var (
	authTexts     = []string{"auth error:", "unauthorized", "api key", "api_key", "authentication", "permission denied", "forbidden"}
	throttleTexts = []string{"rate limit", "rate_limit", "too many requests", "quota", "resource_exhausted", "overloaded"}
)

// contextLimitTexts are the ways providers say that a prompt does not fit the
// model. TestRunCompactsOnDocumentedContextErrors in internal/agent names the source
// of the provider-specific ones.
var contextLimitTexts = []string{
	"context length",
	"context window",
	"context_length_exceeded",
	"maximum context",
	"context limit",
	"prompt is too long",
	"reduce the length of the messages",
	"input is too long",
	"input token length too long",
	"exceeded model token limit",
	"exceeds the available context size",
	"context size has been exceeded",
	"prompt too long",
	"maximum prompt length",
	"range of input length should be",
	"must be smaller than max_model_seq_len",
}

// NotAStream begins the error about an answer that is not an event stream. What the
// server sent follows it.
const NotAStream = "the server did not answer with an event stream"

// IsNotAStream reports whether a provider error quotes such an answer. That can be a
// web page about anything, so its words must not decide what happens next.
func IsNotAStream(message string) bool {
	return strings.Contains(message, NotAStream)
}

var (
	// "status code: 429", "HTTP/1.1 429", "(429)"
	namedStatus429 = regexp.MustCompile(`(status|code|error|http(/\d(\.\d)?)?)\W{0,4}429\b|\(429\)`)
	// "429 tokens", "429 input tokens", "429,131"
	tokenCount = regexp.MustCompile(`\b429(\s+\w+)?\s+tokens?\b|\d+(,\d{3})+\b`)
)

// IsContextLimit reports whether a provider error says that the prompt does not
// fit the model. Compaction, the retries and the hints all ask this one function.
//
// An error about a login or a rate limit is not one, whatever else it says. A rate
// limit can read almost the same: "Too many tokens, please wait before trying
// again."
func IsContextLimit(message string) bool {
	m := strings.ToLower(message)
	if IsNotAStream(m) || containsAny(m, authTexts...) || containsAny(m, throttleTexts...) || strings.Contains(m, "please wait") {
		return false
	}
	if containsAny(m, contextLimitTexts...) {
		return true
	}
	// This one alone can mean the prompt or the tokens per minute. A status 429 next to
	// it says which. The number can also be how many tokens there are. After these words it
	// is, unless it is called a status.
	before, after, found := strings.Cut(tokenCount.ReplaceAllString(m, "count"), "too many tokens")
	if found && !containsStatusCode(before, "429") && !namedStatus429.MatchString(after) {
		return true
	}
	// "The input token count (1196265) exceeds the maximum number of tokens allowed
	// (1048576)." An image, the number of tools and the requested output can exceed
	// a maximum too, and a shorter conversation does not help with those. It does
	// help when the request has too many bytes.
	return strings.Contains(m, "exceeds the maximum") &&
		containsAny(m, "token", "input length", "prompt length", "number of bytes",
			"request exceeds the maximum size", "request size", "request body") &&
		!containsAny(m, "image", "output token", "completion token", "max_tokens", "max_new_tokens",
			"max_output_tokens", "max_completion_tokens", "maxoutputtokens")
}

// QuotaSpent reports whether a provider error says that the credit, the plan or a
// spend limit is used up, which waiting a minute does not change. Gemini also names
// the quota and the plan for a limit per minute, but then says when to try again.
func QuotaSpent(message string) bool {
	m := strings.ToLower(message)
	// Some errors carry only a code, such as usage_limit_reached.
	return containsAny(m, providerMarkers...) &&
		containsAny(strings.ReplaceAll(m, "_", " "), "exceeded your current quota", "exceeded current quota", "insufficient quota",
			"usage limit", "spend limit", "credit balance", "insufficient balance", "billing not active") &&
		!containsAny(m, "retry in", "try again in")
}

// Classify buckets err by scanning its message for known signatures. It is a
// deliberately conservative string heuristic — the provider layer has already
// discarded the numeric HTTP status by the time the error reaches a UI surface,
// so the message is all we have. It first gates on a provider-origin marker (see
// providerMarkers) so local failures never draw a provider hint, then sub-classifies.
// Order matters: more specific signatures are tested before broader ones (e.g.
// "context length" as overflow before the generic "timeout" as connectivity, and
// before the status codes, which only say how the request was refused).
func Classify(err error) Category {
	if err == nil {
		return Unknown
	}
	m := strings.ToLower(err.Error())
	if !containsAny(m, providerMarkers...) || IsNotAStream(m) {
		return Unknown
	}
	switch {
	case strings.Contains(m, "rate limit error: local rpm limit for"):
		return LocalRPM
	case IsContextLimit(m):
		return ContextOverflow
	case containsAny(m, authTexts...) || containsStatusCode(m, "401", "403"):
		return Auth
	case containsAny(m, throttleTexts...) || strings.Contains(m, "too many tokens") || containsStatusCode(m, "429", "529"):
		return RateLimit
	case containsAny(m, "model not found", "model_not_found", "does not exist", "unknown model",
		"no such model", "unsupported model", "invalid model", "model is not"):
		return ModelNotFound
	case containsAny(m, "dial tcp", "no such host", "connection refused", "network is unreachable",
		"i/o timeout", "context deadline exceeded", "tls handshake", "connection reset",
		"unexpected eof", "lookup ", "timeout"):
		return Connectivity
	default:
		return Unknown
	}
}

// TUIHint returns a one-line hint referencing interactive slash commands, or ""
// when the category is Unknown. Meant to sit under the raw error in the live
// error row.
func TUIHint(err error) string {
	switch Classify(err) {
	case Auth:
		if namesChatGPTSignIn(err) {
			return "ChatGPT sign-in rejected: run /provider to sign in again"
		}
		return "API key rejected — run /provider to re-check your credentials"
	case RateLimit:
		return "Rate limited — wait a moment, or switch model with /model"
	case LocalRPM:
		return "Local modelRPM cap reached — wait for the window to expire, or switch model with /model"
	case Connectivity:
		return "Can't reach the provider — run /doctor --connectivity"
	case ModelNotFound:
		return "Model unavailable — pick another with /model"
	case ContextOverflow:
		return "Context window full — run /compact to free space"
	default:
		return ""
	}
}

// CLIHint returns a one-line hint referencing `zero …` subcommands, or "" when the
// category is Unknown. Meant for the non-interactive `zero exec` error path, where
// slash commands don't apply.
func CLIHint(err error) string {
	switch Classify(err) {
	case Auth:
		if namesChatGPTSignIn(err) {
			return "ChatGPT sign-in rejected: run `zero auth chatgpt` to sign in again"
		}
		return "API key rejected — run `zero setup`, `zero auth openrouter` for OpenRouter, or set the provider's API key"
	case RateLimit:
		return "Rate limited — wait a moment, or switch model with --model"
	case LocalRPM:
		return "Local modelRPM cap reached — wait for the window to expire, or switch model with --model"
	case Connectivity:
		return "Can't reach the provider — run `zero doctor`"
	case ModelNotFound:
		return "Model unavailable — run `zero doctor` or pick another with --model"
	case ContextOverflow:
		return "Context window full — shorten the prompt or start a fresh session"
	default:
		return ""
	}
}

// namesChatGPTSignIn reports whether an error of the class Auth is about a ChatGPT
// login. There is no API key to check then.
func namesChatGPTSignIn(err error) bool {
	return strings.Contains(err.Error(), "zero auth chatgpt")
}

func containsAny(haystack string, needles ...string) bool {
	for _, n := range needles {
		if strings.Contains(haystack, n) {
			return true
		}
	}
	return false
}

// containsStatusCode reports whether haystack contains any of the given HTTP
// status codes as a standalone number — not embedded in a longer digit run like
// "completed in 4290ms" or "request id 14015" — so an incidental number can't be
// mis-bucketed as an auth/rate-limit failure.
func containsStatusCode(haystack string, codes ...string) bool {
	return HasStatusCode(haystack, codes...)
}

// HasStatusCode reports whether haystack contains any of the given HTTP status
// codes as a standalone number — not embedded in a longer digit run like
// "completed in 4290ms" or "request id 14015". Exported so other packages (e.g.
// the reconnect classifier) can gate on a status code without re-implementing
// the digit-boundary check. A comma does not end a number that goes on with a digit, as
// in 131,429.
func HasStatusCode(haystack string, codes ...string) bool {
	for _, code := range codes {
		for from := 0; ; {
			rel := strings.Index(haystack[from:], code)
			if rel < 0 {
				break
			}
			pos := from + rel
			before := strings.TrimSuffix(haystack[:pos], ",")
			after := strings.TrimPrefix(haystack[pos+len(code):], ",")
			beforeOK := before == "" || !isASCIIDigit(before[len(before)-1])
			afterOK := after == "" || !isASCIIDigit(after[0])
			if beforeOK && afterOK {
				return true
			}
			from = pos + 1
		}
	}
	return false
}

func isASCIIDigit(b byte) bool {
	return b >= '0' && b <= '9'
}
