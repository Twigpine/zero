package mcp

import (
	"encoding/json"
	"slices"
	"sort"
	"strconv"
	"strings"
	"unicode"

	"github.com/Twigpine/zero/internal/redaction"
)

// serverSecrets holds the credential values one server was started with. The
// general redaction knows the shape of common keys, but not an arbitrary
// passphrase, so what the server prints is also searched for these.
type serverSecrets []string

func newServerSecrets(resolved map[string]string) serverSecrets {
	var secrets serverSecrets
	add := func(value string) {
		// A server may print the value without the spaces around it, or quoted.
		value = strings.TrimSpace(value)
		if value == "" {
			return
		}
		inJSON, _ := json.Marshal(value)
		for _, form := range []string{value, unquoted(string(inJSON)), unquoted(strconv.Quote(value))} {
			if !slices.Contains(secrets, form) {
				secrets = append(secrets, form)
			}
		}
	}
	for _, value := range resolved {
		add(value)
		// What the server prints is partly read line by line. A very short line
		// would take ordinary words out of every message.
		for _, line := range strings.FieldsFunc(value, func(r rune) bool { return r == '\n' || r == '\r' }) {
			if len(strings.TrimSpace(line)) >= minSecretLine {
				add(line)
			}
		}
	}
	// The longest first, in case one value is a part of another.
	sort.Slice(secrets, func(i, j int) bool { return len(secrets[i]) > len(secrets[j]) })
	return secrets
}

const minSecretLine = 6

func unquoted(text string) string { return text[1 : len(text)-1] }

// hide replaces the values in text. A value with colors or control characters in
// it is only found without those, and then all of them are left out.
func (secrets serverSecrets) hide(text string) string {
	hidden := secrets.replace(text)
	if len(secrets) == 0 {
		return hidden
	}
	plain := strings.Map(func(r rune) rune {
		if r != '\n' && r != '\t' && unicode.In(r, unicode.Cc, unicode.Cf) {
			return -1
		}
		return r
	}, terminalSequence.ReplaceAllString(hidden, ""))
	if replaced := secrets.replace(plain); replaced != plain {
		return replaced
	}
	return hidden
}

func (secrets serverSecrets) replace(text string) string {
	for _, secret := range secrets {
		text = strings.ReplaceAll(text, secret, redaction.RedactedSecret)
	}
	return text
}

// hideCut is hide for text that was cut off, which can end in a part of a value.
// That part goes first, unless the text ends in a longer complete value: a
// shorter value inside the part would otherwise be replaced and break it up.
func (secrets serverSecrets) hideCut(text string) string {
	for {
		whole, part := 0, 0
		for _, secret := range secrets {
			if strings.HasSuffix(text, secret) {
				whole = max(whole, len(secret))
			}
			for size := min(len(secret)-1, len(text)); size > part; size-- {
				if strings.HasSuffix(text, secret[:size]) {
					part = size
				}
			}
		}
		if part <= whole {
			return secrets.hide(text)
		}
		text = text[:len(text)-part]
	}
}

// hideFailure removes the values from a tool result that reports a failure. The
// result of a working tool is what the user asked for and stays as it is.
func (secrets serverSecrets) hideFailure(result CallToolResult) CallToolResult {
	if !result.IsError || len(secrets) == 0 {
		return result
	}
	content := slices.Clone(result.Content)
	for index := range content {
		content[index].Text = secrets.hide(content[index].Text)
		if resource := content[index].Resource; resource != nil {
			content[index].Resource = json.RawMessage(secrets.replace(string(resource)))
		}
	}
	result.Content = content
	if result.StructuredContent != nil {
		result.StructuredContent = json.RawMessage(secrets.replace(string(result.StructuredContent)))
	}
	return result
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
