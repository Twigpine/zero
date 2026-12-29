package providerio

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"html"
	"io"
	"math"
	"net/http"
	"net/url"
	"os"
	"regexp"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode"

	"github.com/Twigpine/zero/internal/errhint"
	"github.com/Twigpine/zero/internal/redaction"
	"github.com/Twigpine/zero/internal/trace"
	"github.com/Twigpine/zero/internal/zeroruntime"
)

const maxSSELineBytes = 16 * 1024 * 1024

const (
	// maxForeignText is how much is kept of an answer that is not an event stream.
	maxForeignText = 64 * 1024
	// maxForeignQuote is how many characters of it an error shows.
	maxForeignQuote = 300
)

// ErrStreamIdle reports that a streaming upstream stopped sending data without
// closing the connection. Callers surface it as an idle-timeout error.
var ErrStreamIdle = errors.New("idle timeout (upstream stopped sending data)")

// ErrStreamStalled reports that a streaming upstream kept the connection alive
// (SSE keep-alives reset the idle watchdog, so it never fired) but produced no
// actual output for ContentStallTimeout(idle). Without this an upstream that
// heartbeats-but-stalls — observed on chatgpt/gpt-5.x and ollama reasoning
// models — would hang the agent indefinitely.
var ErrStreamStalled = errors.New("stream stalled (upstream kept the connection alive but produced no output)")

// StreamTimeoutMessage returns the human-readable detail for a stream-timeout
// error (ErrStreamIdle or ErrStreamStalled), given the configured idle timeout.
// Callers prepend their own "provider stream error: " prefix. A stalled stream
// gets a distinct, actionable message — it did NOT stop sending data (keep-alives
// kept arriving); it just produced no output, which usually means the model is
// stuck or very slow.
func StreamTimeoutMessage(err error, idleTimeout time.Duration) string {
	if errors.Is(err, ErrStreamStalled) {
		return fmt.Sprintf("no output for %s (the model kept the connection alive but produced nothing — it may be stuck; try a faster model or lower reasoning effort)", ContentStallTimeout(idleTimeout))
	}
	return fmt.Sprintf("idle timeout after %s (upstream stopped sending data)", idleTimeout)
}

// DefaultStreamIdleTimeout is the single source of truth for how long every
// provider waits on a silent stream before aborting it. The watchdog only fires
// on genuine silence — SSE keep-alive comments reset it (see
// ScanSSEDataWithContext) — so this needs to be generous enough for slow cloud
// and reasoning backends that pause for minutes without heartbeating, while
// still bounding a truly hung connection. 90s was too aggressive and killed
// healthy long generations; 5 minutes is the floor a real stall must cross.
// Override globally with ZERO_STREAM_IDLE_TIMEOUT.
const DefaultStreamIdleTimeout = 5 * time.Minute

// ContentStallTimeout bounds a heartbeat-but-no-output stream: keep-alives reset
// the idle watchdog (a heartbeating upstream is not "dead"), but if NO real data
// line arrives for this long the stream is aborted (ErrStreamStalled). Scaled
// above idleTimeout (so a slow-but-producing request that emits data between
// heartbeats is never killed — the watchdog only ever fires when NOTHING real
// arrives), but only 1.2× rather than the old 2×: a genuine heartbeat-pause
// stall on chatgpt/gpt-5.x rarely recovers, so a ~10-minute dead wait (at the 5m
// idle default) was a terrible UX for a doomed turn. At the default idle this is
// 6 minutes; it still scales with ZERO_STREAM_IDLE_TIMEOUT. A returned value <= 0
// (idle watchdog disabled) leaves the content watchdog off too.
func ContentStallTimeout(idleTimeout time.Duration) time.Duration {
	if idleTimeout <= 0 {
		return 0
	}
	// 1.2× computed as idle + idle/5 (not idle*6/5), plus a clamp: a
	// pathologically large ZERO_STREAM_IDLE_TIMEOUT could make idle*6 overflow
	// int64 and wrap to a NEGATIVE duration, which would arm the content timer
	// to fire immediately and abort every stream. Clamping to the max duration
	// on overflow just means "effectively no content watchdog" — the sane
	// result for an absurd idle timeout.
	extra := idleTimeout / 5
	if idleTimeout > math.MaxInt64-extra {
		return math.MaxInt64
	}
	return idleTimeout + extra
}

// streamIdleTimeoutEnv is the global override for the stream idle timeout. It
// accepts a Go duration ("5m", "300s", "90s") or a bare number of seconds
// ("300"). A value of "0", "off", "none", or "disabled" turns the watchdog off
// entirely (streams may then hang until the HTTP/transport layer gives up).
const streamIdleTimeoutEnv = "ZERO_STREAM_IDLE_TIMEOUT"

// bareSecondsDuration converts a positive second count into a time.Duration.
// time.Duration is int64 nanoseconds, so a count that passes strconv.Atoi can
// still overflow when multiplied by time.Second and wrap to 0, which would
// disable a timeout that should have stayed at its default. ok is false when
// the product does not fit.
func bareSecondsDuration(secs int) (time.Duration, bool) {
	if secs <= 0 {
		return 0, false
	}
	const maxSecs = int64(math.MaxInt64) / int64(time.Second)
	if int64(secs) > maxSecs {
		return 0, false
	}
	return time.Duration(secs) * time.Second, true
}

// ResolveStreamIdleTimeout selects the effective stream idle timeout. Precedence:
// an explicit positive option (e.g. set by a test) wins; otherwise the
// ZERO_STREAM_IDLE_TIMEOUT env override if set and valid; otherwise
// DefaultStreamIdleTimeout. A returned value <= 0 disables the idle watchdog.
func ResolveStreamIdleTimeout(option time.Duration) time.Duration {
	if option > 0 {
		return option
	}
	if raw := strings.TrimSpace(os.Getenv(streamIdleTimeoutEnv)); raw != "" {
		switch strings.ToLower(raw) {
		case "0", "off", "none", "disabled":
			return 0
		}
		if d, err := time.ParseDuration(raw); err == nil && d > 0 {
			return d
		}
		if secs, err := strconv.Atoi(raw); err == nil {
			if d, ok := bareSecondsDuration(secs); ok {
				return d
			}
		}
		// Unparseable / non-positive / overflow: fall through to the default
		// rather than silently disabling the watchdog.
	}
	return DefaultStreamIdleTimeout
}

// DefaultResponseHeaderTimeout is how long the shared HTTP transport waits for
// a response header after the request is written. 120s, not 60s: a slow cloud
// proxy (e.g. ollama `*:cloud`) can withhold its 200 response header until the
// upstream model emits a first token, so a 60s cap risked aborting a
// legitimately-slow-but-alive request. 120s still bounds a truly dead reused
// connection (which never responds) while tolerating slow header delivery; slow
// first tokens after the header are covered by the idle + content-stall
// watchdogs.
const DefaultResponseHeaderTimeout = 120 * time.Second

// responseHeaderTimeoutEnv is the global override for the response header
// timeout. It accepts the same forms as ZERO_STREAM_IDLE_TIMEOUT: a Go duration
// ("5m", "300s", "90s") or a bare number of seconds ("300"). A value of "0",
// "off", "none", or "disabled" removes the limit entirely (a connection that
// never answers may then wait until the request context ends). Useful when a
// local model server needs longer than DefaultResponseHeaderTimeout to produce
// the first byte, for example a cold model load on a throttled Ollama.
const responseHeaderTimeoutEnv = "ZERO_RESPONSE_HEADER_TIMEOUT"

// ResolveResponseHeaderTimeout selects the effective response header timeout:
// the ZERO_RESPONSE_HEADER_TIMEOUT env override if set and valid, otherwise
// DefaultResponseHeaderTimeout. A returned value <= 0 means no limit.
func ResolveResponseHeaderTimeout() time.Duration {
	if raw := strings.TrimSpace(os.Getenv(responseHeaderTimeoutEnv)); raw != "" {
		switch strings.ToLower(raw) {
		case "0", "off", "none", "disabled":
			return 0
		}
		if d, err := time.ParseDuration(raw); err == nil && d > 0 {
			return d
		}
		if secs, err := strconv.Atoi(raw); err == nil {
			if d, ok := bareSecondsDuration(secs); ok {
				return d
			}
		}
		// Unparseable / non-positive / overflow: fall through to the default
		// rather than silently removing the limit.
	}
	return DefaultResponseHeaderTimeout
}

// NormalizeBaseURL trims trailing slashes and validates an HTTP API base URL.
func NormalizeBaseURL(baseURL string, defaultBaseURL string, label string) (string, error) {
	baseURL = strings.TrimSpace(baseURL)
	if baseURL == "" {
		baseURL = defaultBaseURL
	}
	baseURL = strings.TrimRight(baseURL, "/")
	if _, err := url.ParseRequestURI(baseURL); err != nil {
		return "", fmt.Errorf("invalid %s base URL: %w", label, err)
	}
	return baseURL, nil
}

// sharedHTTPClients holds one stall-hardened client per resolved response-header
// timeout. The timeout is read when HTTPClient is called, not at package init:
// a test (or a process that sets ZERO_RESPONSE_HEADER_TIMEOUT before building
// a provider) must see that value on the transport it actually dials. The
// transport field is never rewritten after creation, so concurrent requests
// keep the conn pool of the timeout they resolved.
var sharedHTTPClients = struct {
	mu        sync.Mutex
	byTimeout map[time.Duration]*http.Client
}{}

// stallHardenedClient builds the client used when a provider supplies none.
// It tunes the default transport to defeat the stale-pooled-connection hang: Go
// keeps idle keep-alive connections in a pool, and a later request can reuse one
// the server/NAT has silently dropped. Because the model call is a POST (non-
// idempotent), Go will NOT auto-retry it on a fresh connection — so it blocks
// forever waiting for a response that never arrives. This is provider-agnostic
// (every provider shares the default transport), which is why it reproduced on
// BOTH chatgpt and ollama, and it surfaces on macOS far more than Linux because
// macOS keeps dead pooled connections around longer.
//
//   - ResponseHeaderTimeout bounds the gap between finishing the request and the
//     first response header, so a reused-dead connection fails fast (then the
//     reconnect path re-dials) instead of hanging. It does NOT bound streaming
//     after the 200 header arrives, so slow first tokens / long reasoning are
//     unaffected (the stream-idle + content watchdogs cover that).
//   - IdleConnTimeout is shortened so a connection that went idle across a pause
//     is closed (and re-dialed fresh) rather than reused after it has gone stale.
//   - DisableKeepAlives on darwin only: ResponseHeaderTimeout/IdleConnTimeout
//     above catch a reused connection that's fully dead (never responds) or
//     idle past the timeout, but not one that's alive-but-severely-degraded —
//     e.g. reused shortly after a prior request on the same host (well within
//     30s, common across quick retries of the same turn), where it still
//     delivers real bytes, just at a crippled rate, resetting Zero's stream
//     idle/content-stall watchdogs (which only fire on true silence) without
//     ever recovering. That degraded-not-dead case is indistinguishable from
//     genuine backend slowness from inside the stream, so the only reliable
//     fix is removing pooling from the equation entirely on the one platform
//     where this class of bug has actually reproduced. A fresh TCP+TLS
//     handshake per request costs low tens of milliseconds — negligible next
//     to the minutes-long stalls this avoids — and this doesn't touch
//     Linux/Windows, where the underlying OS doesn't keep dead/degraded
//     pooled connections around as long.
func stallHardenedClient(headerTimeout time.Duration) *http.Client {
	transport := http.DefaultTransport.(*http.Transport).Clone()
	// DefaultResponseHeaderTimeout (120s) unless ZERO_RESPONSE_HEADER_TIMEOUT
	// overrides it; see the constant for why the default is 120s and not 60s.
	transport.ResponseHeaderTimeout = headerTimeout
	transport.IdleConnTimeout = 30 * time.Second
	// Periodically close idle connections to prevent stale HTTP/2
	// connections from causing PROTOCOL_ERROR on the next request.
	// OpenRouter (and other HTTP/2 backends) can silently RST or
	// GOAWAY a connection that has been idle in the pool; the next
	// request over that connection gets a PROTOCOL_ERROR. Closing
	// idle connections every 30s forces a fresh dial so the error
	// window is bounded to ~30s while reuse still benefits healthy
	// connections. No-op on darwin where DisableKeepAlives already
	// prevents pooling.
	if runtime.GOOS != "darwin" {
		startIdleConnCloser(transport, defaultIdleConnCloseInterval)
	}
	transport.DisableKeepAlives = runtime.GOOS == "darwin"
	return &http.Client{Transport: transport}
}

func sharedStallClient() *http.Client {
	timeout := ResolveResponseHeaderTimeout()
	sharedHTTPClients.mu.Lock()
	defer sharedHTTPClients.mu.Unlock()
	if sharedHTTPClients.byTimeout == nil {
		sharedHTTPClients.byTimeout = make(map[time.Duration]*http.Client)
	}
	if client := sharedHTTPClients.byTimeout[timeout]; client != nil {
		return client
	}
	client := stallHardenedClient(timeout)
	sharedHTTPClients.byTimeout[timeout] = client
	return client
}

const defaultIdleConnCloseInterval = 30 * time.Second

// startIdleConnCloser launches a background goroutine that periodically closes
// idle keep-alive connections on transport until the returned stop function is
// invoked.
func startIdleConnCloser(transport *http.Transport, interval time.Duration) func() {
	if interval <= 0 || transport == nil {
		return func() {}
	}
	ticker := time.NewTicker(interval)
	done := make(chan struct{})
	go func() {
		defer ticker.Stop()
		for {
			select {
			case <-done:
				return
			case <-ticker.C:
				transport.CloseIdleConnections()
			}
		}
	}()
	return func() {
		select {
		case <-done:
		default:
			close(done)
		}
	}
}

// HTTPClient returns the configured client or the shared, stall-hardened default.
func HTTPClient(client *http.Client) *http.Client {
	if client != nil {
		return client
	}
	return sharedStallClient()
}

// SendEvent writes a provider event without blocking cancellation cleanup.
func SendEvent(ctx context.Context, events chan<- zeroruntime.StreamEvent, event zeroruntime.StreamEvent) {
	select {
	case <-ctx.Done():
		if event.Type == zeroruntime.StreamEventError {
			select {
			case events <- event:
			default:
			}
		}
	case events <- event:
	}
}

// scanSSEPayloads accumulates SSE "data:" lines into payloads (joined across
// continuation lines, flushed on a blank line or EOF) and forwards each to
// handle. It is the shared core of ScanSSEData and the idle-aware variant.
// onComment (optional) fires for ":"-prefixed comment lines — SSE keep-alive
// heartbeats (e.g. OpenRouter's ": OPENROUTER PROCESSING") that carry no data
// but prove the upstream is alive; returning false stops the scan.
// A body that has other text and no data line is a foreignAnswerError, except for an
// error as plain JSON, which handle gets like an error inside the stream.
func scanSSEPayloads(scanner *bufio.Scanner, handle func(data string) bool, onComment func() bool) error {
	dataLines := []string{}
	sawData := false
	var foreign strings.Builder
	flush := func() bool {
		if len(dataLines) == 0 {
			return true
		}
		data := strings.TrimSpace(strings.Join(dataLines, "\n"))
		dataLines = dataLines[:0]
		if data == "" || data == "[DONE]" {
			return true
		}
		return handle(data)
	}

	for scanner.Scan() {
		line := strings.TrimRight(scanner.Text(), "\r")
		if line == "" {
			if !flush() {
				return nil
			}
			continue
		}
		if strings.HasPrefix(line, ":") {
			if onComment != nil && !onComment() {
				return nil
			}
			continue
		}
		if strings.HasPrefix(line, "data:") {
			sawData = true
			dataLines = append(dataLines, strings.TrimLeft(strings.TrimPrefix(line, "data:"), " \t"))
			continue
		}
		switch field, _, _ := strings.Cut(line, ":"); field {
		case "data", "event", "id", "retry":
		default:
			if room := maxForeignText - foreign.Len(); !sawData && room > 0 {
				foreign.WriteString(line[:min(len(line), room)])
				foreign.WriteByte('\n')
			}
		}
	}
	if err := scanner.Err(); err != nil {
		return err
	}
	if text := withoutControls(foreign.String()); !sawData && strings.TrimSpace(text) != "" {
		if payload := errorPayload(text); payload != "" {
			handle(payload)
			return nil
		}
		return &foreignAnswerError{text: readable(text)}
	}
	flush()
	return nil
}

// errorPayload returns the error of a JSON body in a form that every provider format
// takes for an error inside the stream, or "" when the body has none. An error without
// a message of its own gets the whole body as the message.
func errorPayload(text string) string {
	var body struct {
		Error any `json:"error"`
	}
	if json.Unmarshal([]byte(text), &body) != nil {
		return ""
	}
	message, _ := body.Error.(string)
	detail, isObject := body.Error.(map[string]any)
	if isObject {
		message, _ = detail["message"].(string)
		if strings.TrimSpace(message) == "" {
			message = readable(text)
		}
	} else {
		detail = map[string]any{}
	}
	if strings.TrimSpace(message) == "" {
		return ""
	}
	detail["message"] = withoutControls(message)
	payload, _ := json.Marshal(map[string]any{"type": "error", "error": detail})
	return string(payload)
}

// foreignAnswerError reports an answer that is not an event stream, such as a web
// page. text can repeat a credential, so only ScanErrorMessage shows it.
type foreignAnswerError struct{ text string }

func (err *foreignAnswerError) Error() string { return errhint.NotAStream }

var jsonEscapes = regexp.MustCompile(`(?:\\u[0-9a-fA-F]{4}|\\["\\/bfnrt])+`)

// readable decodes the escapes of JSON and HTML in text and removes its control
// characters. A credential written with them would not be recognized. Without a
// quote there is no JSON, and a backslash is more likely part of a Windows path.
func readable(text string) string {
	if strings.Contains(text, `"`) {
		text = jsonEscapes.ReplaceAllStringFunc(text, func(run string) string {
			_ = json.Unmarshal([]byte(`"`+run+`"`), &run)
			return run
		})
	}
	return withoutControls(html.UnescapeString(text))
}

// withoutControls removes control and format characters. Between the characters of a
// credential they would keep it from being recognized.
func withoutControls(text string) string {
	return strings.Map(func(r rune) rune {
		if r != '\t' && r != '\n' && r != '\r' && (unicode.IsControl(r) || unicode.Is(unicode.Cf, r)) {
			return -1
		}
		return r
	}, text)
}

// IsWebPage reports whether body is HTML. A server answers with a page when the base
// URL lacks the path of its API.
func IsWebPage(body string) bool {
	body = strings.TrimPrefix(body, "\ufeff")
	return strings.HasPrefix(http.DetectContentType([]byte(body)), "text/html")
}

// ScanErrorMessage returns the message for an error of ScanSSEDataWithContext, with
// credentials masked by redact. It quotes the beginning of an answer that is not an
// event stream. That is cut after redact ran, which does not know a part of a
// credential.
func ScanErrorMessage(err error, redact func(string) string) string {
	var foreign *foreignAnswerError
	if !errors.As(err, &foreign) {
		return redact("provider stream error: " + err.Error())
	}
	reason := errhint.NotAStream
	if IsWebPage(foreign.text) {
		reason += " but with a web page. Check the base URL"
	}
	quote := []rune(redact(foreign.text))
	if len(quote) > maxForeignQuote {
		quote = append(quote[:maxForeignQuote], '…')
	}
	return "provider stream error: " + reason + ". It sent: " + string(quote)
}

// ScanSSEDataWithContext parses SSE data payloads while enforcing an idle
// timeout and honoring ctx cancellation. The blocking scan runs on a goroutine
// that forwards each completed payload over a buffered channel; this consumer
// selects on ctx.Done, the idle timer, and incoming payloads. When the upstream
// goes silent for idleTimeout, cancel is invoked to abort the in-flight request
// (unblocking the reader) and ErrStreamIdle is returned. On ctx cancellation
// ctx.Err() is returned. A non-positive idleTimeout disables the watchdog.
// ScanErrorMessage turns the other errors into the text to show.
func ScanSSEDataWithContext(
	ctx context.Context,
	cancel context.CancelFunc,
	reader io.Reader,
	idleTimeout time.Duration,
	handle func(data string) bool,
) error {
	scanner := bufio.NewScanner(reader)
	scanner.Buffer(make([]byte, 0, 4096), maxSSELineBytes)

	type payload struct {
		data      string
		keepAlive bool
	}
	payloads := make(chan payload)
	scanDone := make(chan error, 1)

	go func() {
		scanDone <- scanSSEPayloads(scanner, func(data string) bool {
			select {
			case payloads <- payload{data: data}:
				return true
			case <-ctx.Done():
				return false
			}
		}, func() bool {
			// Comment keep-alives carry no payload but must feed the idle
			// watchdog: a heartbeating upstream is NOT idle, and aborting it
			// killed healthy long-running requests. The marker is forwarded to
			// the consumer goroutine because the timer is not safe to reset
			// from this one.
			select {
			case payloads <- payload{keepAlive: true}:
				return true
			case <-ctx.Done():
				return false
			}
		})
		close(payloads)
	}()

	// The idle watchdog is optional. When idleTimeout <= 0 it is disabled, but we
	// STILL run the goroutine + select loop so ctx cancellation is always honored
	// (a nil idleC channel simply never fires in the select).
	var idleC, contentC <-chan time.Time
	resetIdle := func() {}
	resetContent := func() {}
	if idleTimeout > 0 {
		// reset drains the timer's channel if it already fired before re-arming, so
		// a stale tick can't trip the watchdog after activity resumed.
		reset := func(t *time.Timer, d time.Duration) func() {
			return func() {
				if !t.Stop() {
					select {
					case <-t.C:
					default:
					}
				}
				t.Reset(d)
			}
		}
		idle := time.NewTimer(idleTimeout)
		defer idle.Stop()
		idleC = idle.C
		resetIdle = reset(idle, idleTimeout)

		// Content watchdog: only real data lines reset it (keep-alives do not), so a
		// stream that heartbeats without producing output is bounded instead of
		// hanging forever.
		contentTimeout := ContentStallTimeout(idleTimeout)
		content := time.NewTimer(contentTimeout)
		defer content.Stop()
		contentC = content.C
		resetContent = reset(content, contentTimeout)
	}

	for {
		select {
		case <-ctx.Done():
			// Abort the in-flight request so the reader goroutine unblocks and
			// exits on its own; do not wait for it (it may be parked in a read
			// that only the request-context cancel can interrupt).
			cancel()
			return ctx.Err()
		case <-idleC:
			// Upstream went silent without closing. Abort the read and surface
			// a timeout instead of blocking the agent forever.
			cancel()
			return ErrStreamIdle
		case <-contentC:
			// Upstream kept heartbeating (idle watchdog never fired) but produced
			// no output for the content window. Treat as stalled and abort rather
			// than hanging forever.
			cancel()
			return ErrStreamStalled
		case item, ok := <-payloads:
			if !ok {
				// Reader finished: deliver its terminal status (EOF -> nil,
				// scanner error, or ctx cancel observed inside the goroutine).
				if err := <-scanDone; err != nil {
					return err
				}
				if err := ctx.Err(); err != nil {
					return err
				}
				return nil
			}
			resetIdle()
			if item.keepAlive {
				// A heartbeat keeps the connection "alive" (idle watchdog) but is
				// NOT output, so it must not reset the content watchdog.
				continue
			}
			resetContent()
			if !handle(item.data) {
				// The provider asked to stop (e.g. it already emitted an error
				// for this payload). Abort the read and end like ScanSSEData:
				// return nil so callers fall through to their post-scan checks.
				// Do not stamp FirstToken — this payload was not accepted model
				// output, so counting it as first-token time would be misleading.
				cancel()
				return nil
			}
			// First accepted non-keepalive payload = first real model output. Stamp
			// once; later real payloads are no-ops. nil recorder (untraced run) is a
			// no-op.
			trace.FromContext(ctx).StampFirstToken()
		}
	}
}

// ClassifiedError normalizes provider HTTP/stream errors and redacts secrets.
func ClassifiedError(statusCode int, message string, secrets ...string) string {
	switch statusCode {
	case http.StatusUnauthorized, http.StatusForbidden:
		// Lead with an actionable instruction rather than the raw upstream auth blurb
		// (which often points the user at the wrong provider's dashboard URL). Keep a
		// redacted, one-line upstream detail for context — never the raw body. (AUDIT-H7)
		curated := "auth error: your API key is missing or invalid — run `zero setup`, `zero auth openrouter` for OpenRouter, or set the provider's API key, then retry."
		if detail := strings.TrimSpace(Redact(message, secrets...)); detail != "" {
			return curated + " (provider said: " + detail + ")"
		}
		return curated
	case http.StatusTooManyRequests, http.StatusServiceUnavailable, 529:
		return Redact("rate limit error: "+message, secrets...)
	default:
		prefix := "provider error: "
		if statusCode >= http.StatusBadRequest && statusCode < http.StatusInternalServerError {
			prefix = "provider request error: "
		}
		return Redact(prefix+message, secrets...)
	}
}

// tokenShape matches a long credential-like token (API key / JWT) so the Bearer
// heuristic in Redact only scrubs an actual token, not ordinary words.
var tokenShape = regexp.MustCompile(`^[A-Za-z0-9._\-]{16,}$`)

// tokenPunctuation is what a sentence may put around a token.
const tokenPunctuation = ".,;:\"'`)("

// looksLikeToken reports whether w is credential-shaped: long, token-charset, and
// either very long or containing a digit (so "Bearer authentication" / "Bearer
// token" in upstream help text is not mangled, while real keys/JWTs are redacted).
func looksLikeToken(w string) bool {
	w = strings.Trim(w, tokenPunctuation)
	if !tokenShape.MatchString(w) {
		return false
	}
	if len(w) >= 24 {
		return true
	}
	return strings.ContainsAny(w, "0123456789")
}

// minHeaderSecretLength is the shortest custom header value treated as a
// credential when the header's name does not suggest one. Built-in headers carry
// values as short as "zero", and masking those would garble ordinary messages.
const minHeaderSecretLength = 8

// CredentialValues returns the configured values an error must not repeat: the
// API key, the auth header value and the custom header values. A server may
// quote only the token of a value such as "Token abc", so the part after the
// scheme is listed too.
func CredentialValues(apiKey, authHeaderValue string, customHeaders map[string]string) []string {
	values := []string{strings.TrimSpace(apiKey)}
	add := func(value string, credential bool) {
		value = strings.TrimSpace(value)
		if credential || len(value) >= minHeaderSecretLength {
			values = append(values, value)
		}
		if fields := strings.Fields(value); len(fields) == 2 && (credential || looksLikeToken(fields[1])) {
			values = append(values, fields[1])
		}
	}
	add(authHeaderValue, true)
	for name, value := range customHeaders {
		add(value, credentialHeaderName(name))
	}
	return values
}

// HasCredential reports whether a profile sets a credential of its own, as an API key, an
// auth header or a custom header with the name of one.
func HasCredential(apiKey, authHeaderValue string, customHeaders map[string]string) bool {
	if strings.TrimSpace(apiKey) != "" || strings.TrimSpace(authHeaderValue) != "" {
		return true
	}
	for name, value := range customHeaders {
		if strings.TrimSpace(value) != "" && credentialHeaderName(name) {
			return true
		}
	}
	return false
}

func credentialHeaderName(name string) bool {
	if redaction.IsSensitiveKey(name, redaction.Options{}) {
		return true
	}
	name = strings.ToLower(name)
	return strings.Contains(name, "auth") || strings.Contains(name, "key") || strings.Contains(name, "token")
}

// bearerTokens returns each distinct token that follows the word "Bearer" in
// message. A server can repeat one token thousands of times in an error body,
// and searching for it once is enough to mask every occurrence.
func bearerTokens(message string) []string {
	var tokens []string
	seen := map[string]bool{}
	// The message can be JSON or HTML, where a quote or a bracket ends a word.
	words := strings.FieldsFunc(message, func(r rune) bool {
		return unicode.IsSpace(r) || strings.ContainsRune("\"'`(){}[]<>", r)
	})
	for index := 0; index < len(words)-1; index++ {
		// Only redact the word after "Bearer" when it is actually token-shaped, so the
		// provider's own help text ("use Bearer authentication", "Bearer token") is no
		// longer corrupted into "authorization [REDACTED]". (AUDIT-H7)
		if !strings.EqualFold(strings.TrimRight(words[index], ":"), "Bearer") || !looksLikeToken(words[index+1]) {
			continue
		}
		if token := strings.Trim(words[index+1], tokenPunctuation); !seen[token] {
			seen[token] = true
			tokens = append(tokens, token)
		}
	}
	return tokens
}

// Redact removes known API-key and bearer-token forms from provider messages.
func Redact(message string, secrets ...string) string {
	// Mask the bearer tokens together with the configured values. Masking the
	// values first would break up a token that contains a short one, and the
	// rest of it would no longer look like a token.
	message = redaction.RedactSecretValues(message, append(bearerTokens(message), secrets...)...)
	return strings.Join(strings.Fields(message), " ")
}

// upstreamFailureMarkers are transport-level failures that mean a request never
// reached the model: the server the client connected to could not establish a
// connection to its upstream. They distinguish a connectivity problem (outside
// the agent's control) from the model rejecting the request.
var upstreamFailureMarkers = []string{
	"TLS handshake timeout",
	"context deadline exceeded",
	"connection refused",
	"no such host",
	"network is unreachable",
	"i/o timeout",
}

// UpstreamUnreachable detects a provider error that is really a connectivity
// failure to an upstream host rather than a model/request error, and rewrites it
// into a clear, actionable message. The common case is a local Ollama daemon
// serving a "-cloud" model: it answers on localhost but returns HTTP 502 because
// it cannot reach its own cloud backend, surfacing an opaque proxied string like
// `Post "https://ollama.com:443/...": net/http: TLS handshake timeout`. It
// matches only when both a transport failure marker and a concrete host are
// present, so the agent's own request-deadline cancellations are left untouched.
// Non-matching messages are returned unchanged with false.
func UpstreamUnreachable(message string) (string, bool) {
	reason := ""
	for _, marker := range upstreamFailureMarkers {
		if strings.Contains(message, marker) {
			reason = marker
			break
		}
	}
	host := upstreamHost(message)
	if reason == "" || host == "" {
		return message, false
	}

	return "upstream unreachable: the model server could not connect to " + host +
		" (" + reason + "). The request never reached the model — this is a network failure " +
		"between the model server and its upstream, not a model error. Verify the host is " +
		"reachable from the machine running the model server (DNS/proxy/VPN/firewall); a local " +
		"daemon proxying a cloud model — e.g. an Ollama daemon serving a \"-cloud\" model — must " +
		"itself be able to reach the internet.", true
}

// upstreamHost extracts the unreachable host from a Go transport error. It
// handles the two shapes these errors take: a quoted request URL
// (`... "https://host:port/path": ...`) and a raw dial target
// (`dial tcp host:port: ...`). The URL form is preferred when both are present.
// It returns "" when neither yields a host.
func upstreamHost(message string) string {
	if index := strings.Index(message, "\"http"); index >= 0 {
		rest := message[index+1:]
		if end := strings.IndexByte(rest, '"'); end >= 0 {
			if parsed, err := url.Parse(rest[:end]); err == nil && parsed.Host != "" {
				return parsed.Host
			}
		}
	}
	const dialPrefix = "dial tcp "
	if index := strings.Index(message, dialPrefix); index >= 0 {
		rest := message[index+len(dialPrefix):]
		if end := strings.Index(rest, ": "); end >= 0 {
			rest = rest[:end]
		}
		if host := strings.TrimSpace(rest); host != "" && !strings.Contains(host, " ") {
			return host
		}
	}
	return ""
}

// PositiveOrDefault validates optional max token settings.
func PositiveOrDefault(value int, fallback int, label string) (int, error) {
	if value == 0 {
		return fallback, nil
	}
	if value < 0 {
		return 0, fmt.Errorf("%s must be a positive integer", label)
	}
	return value, nil
}
