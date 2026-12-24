package mcp

import (
	"sort"
	"strings"

	"github.com/Twigpine/zero/internal/redaction"
)

// serverSecrets holds the credential values one server was started with. The
// general redaction knows the shape of common keys, but not an arbitrary
// passphrase, so what the server prints is also searched for these.
type serverSecrets []string

func newServerSecrets(resolved map[string]string) serverSecrets {
	var secrets serverSecrets
	for _, value := range resolved {
		// A server may print the value without the spaces around it.
		if value = strings.TrimSpace(value); value != "" {
			secrets = append(secrets, value)
		}
	}
	// The longest first, in case one value is a part of another.
	sort.Slice(secrets, func(i, j int) bool { return len(secrets[i]) > len(secrets[j]) })
	return secrets
}

func (secrets serverSecrets) hide(text string) string {
	for _, secret := range secrets {
		text = strings.ReplaceAll(text, secret, redaction.RedactedSecret)
	}
	return text
}

// hideCut is hide for text that was cut off, which can end in a part of a value.
func (secrets serverSecrets) hideCut(text string) string {
	text = secrets.hide(text)
	cut := 0
	for _, secret := range secrets {
		for size := min(len(secret)-1, len(text)); size > cut; size-- {
			if strings.HasSuffix(text, secret[:size]) {
				cut = size
			}
		}
	}
	return text[:len(text)-cut]
}

// hideError returns err with the values removed from its text. It still matches
// what err matches.
func (secrets serverSecrets) hideError(err error) error {
	if err == nil {
		return nil
	}
	text := err.Error()
	if hidden := secrets.hide(text); hidden != text {
		return &hiddenError{text: hidden, err: err}
	}
	return err
}

type hiddenError struct {
	text string
	err  error
}

func (e *hiddenError) Error() string { return e.text }
func (e *hiddenError) Unwrap() error { return e.err }
