package providerio

import (
	"net/http"
	"slices"
	"strings"
	"testing"
)

func TestRedactDoesNotMangleHelpText(t *testing.T) {
	// AUDIT-H7: the Bearer heuristic must only scrub token-shaped words, not ordinary
	// help text like "use Bearer authentication".
	for _, in := range []string{
		"Incorrect API key provided. Use Bearer authentication with your key.",
		"Send the token as a Bearer token in the Authorization header.",
	} {
		if got := Redact(in); got != in {
			t.Errorf("Redact mangled help text:\n in:  %q\n got: %q", in, got)
		}
	}
	// A real bearer token IS redacted.
	got := Redact("Authorization: Bearer sk-proj-abcdef0123456789ABCDEF")
	if strings.Contains(got, "sk-proj-abcdef0123456789ABCDEF") {
		t.Errorf("Redact failed to scrub a real bearer token: %q", got)
	}
	if !strings.Contains(got, "[REDACTED]") {
		t.Errorf("expected [REDACTED] for a real token, got %q", got)
	}
	// An explicit secret is always scrubbed, even one with repeated spaces.
	if got := Redact("key=topsecretvalue", "topsecretvalue"); strings.Contains(got, "topsecretvalue") {
		t.Errorf("explicit secret not redacted: %q", got)
	}
	if got := Redact("key=top  secretvalue", "top  secretvalue"); strings.Contains(got, "secretvalue") {
		t.Errorf("explicit secret with repeated spaces not redacted: %q", got)
	}
}

// An OAuth token is not in the configured set, so only the word "Bearer" gives it
// away. A configured value that also occurs inside the token, or inside that
// word, must not stop the token from being recognized.
func TestRedactMasksBearerTokenContainingAConfiguredValue(t *testing.T) {
	const token = "abcdefghijk12345"
	for _, configured := range []string{"1", "abc", "345", "ghijk1", "Bearer", token} {
		got := Redact("upstream rejected Bearer "+token+", so "+token+" expired, retry later", configured)
		visible := strings.ReplaceAll(got, "[REDACTED]", "")
		for _, fragment := range []string{"defgh", "2345", "abcde"} {
			if strings.Contains(visible, fragment) {
				t.Errorf("configured %q: token fragment %q survived in %q", configured, fragment, got)
			}
		}
		if !strings.HasPrefix(got, "upstream rejected ") || !strings.HasSuffix(got, "retry later") {
			t.Errorf("configured %q: ordinary words lost in %q", configured, got)
		}
	}
}

// The cost of masking grows with the number of values times their occurrences,
// so a repeated token must be searched for only once.
func TestRedactSearchesForARepeatedBearerTokenOnce(t *testing.T) {
	const first, second = "abcdefghijk12345", "zyxwvutsrqp98765"
	message := strings.Repeat("Bearer "+first+", ", 2000) + "Bearer: " + second
	if got, want := bearerTokens(message), []string{first, second}; !slices.Equal(got, want) {
		t.Fatalf("bearerTokens returned %d tokens, want %q", len(got), want)
	}
	if got, want := Redact(message), strings.Repeat("Bearer [REDACTED], ", 2000)+"Bearer: [REDACTED]"; got != want {
		t.Errorf("a repeated token was not masked everywhere: %.200q", got)
	}
}

func TestClassifiedErrorCuratesAuthFailure(t *testing.T) {
	// AUDIT-H7: 401/403 must lead with an actionable instruction,
	// not the raw upstream dashboard blurb.
	msg := ClassifiedError(http.StatusUnauthorized, "Incorrect API key provided: sk-bad. Visit https://platform.openai.com/account/api-keys", "sk-bad")
	if !strings.Contains(msg, "zero setup") || !strings.Contains(msg, "zero auth openrouter") {
		t.Errorf("401 message should point at setup/provider-specific auth, got %q", msg)
	}
	if !strings.HasPrefix(msg, "auth error:") {
		t.Errorf("401 message should lead with 'auth error:', got %q", msg)
	}
	if strings.Contains(msg, "sk-bad") {
		t.Errorf("401 message leaked the key: %q", msg)
	}
	// 403 also curated.
	if got := ClassifiedError(http.StatusForbidden, "forbidden"); !strings.Contains(got, "zero setup") {
		t.Errorf("403 should also be curated, got %q", got)
	}
}

func TestCredentialValues(t *testing.T) {
	values := CredentialValues(" sk-key ", "Token abc", map[string]string{
		"X-Api-Key":           "k1",
		"Proxy-Authorization": "Basic dXNlcjpwYXNz",
		"X-Upstream":          "Bearer 0123456789abcdef",
		"X-Title":             "Zero Assistant",
		"X-Integration":       "zero",
		"X-Client-Secret":     "s1",
		"X-Auth":              "a1",
		"X-Token-Id":          "t1",
		"X-Empty-Token":       " ",
	})
	slices.Sort(values)
	want := []string{
		"", "0123456789abcdef", "Basic dXNlcjpwYXNz", "Bearer 0123456789abcdef", "Token abc",
		"Zero Assistant", "a1", "abc", "dXNlcjpwYXNz", "k1", "s1", "sk-key", "t1",
	}
	if !slices.Equal(values, want) {
		t.Fatalf("CredentialValues = %q, want %q", values, want)
	}
	const help = "Zero is non-zero exit; run `zero setup`"
	if got := Redact(help, values...); got != help {
		t.Errorf("Redact masked ordinary words: %q", got)
	}
}
