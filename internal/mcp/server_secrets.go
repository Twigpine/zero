package mcp

import (
	"bytes"
	"encoding/json"
	"errors"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"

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
		for _, form := range []string{value, unquoted(string(inJSON)), unquoted(strconv.Quote(value)), withoutColors(value)} {
			if form != "" && !slices.Contains(secrets, form) {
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
	plain := withoutColors(hidden)
	if replaced := secrets.replace(plain); replaced != plain {
		return replaced
	}
	return hidden
}

// withoutColors drops terminal sequences and control characters, but keeps lines.
func withoutColors(text string) string {
	return strings.Map(func(r rune) rune {
		if r != '\n' && r != '\t' && unicode.In(r, unicode.Cc, unicode.Cf) {
			return -1
		}
		return r
	}, terminalSequence.ReplaceAllString(text, ""))
}

func (secrets serverSecrets) replace(text string) string {
	for _, secret := range secrets {
		text = strings.ReplaceAll(text, secret, redaction.RedactedSecret)
	}
	return secrets.replaceEscaped(text)
}

// maxEscapeLevels is how often JSON inside a JSON string is read without escapes.
const maxEscapeLevels = 3

// replaceEscaped finds the values also where text writes them with JSON escapes,
// as in "pass\u0077ord". Everything else stays as it was written.
func (secrets serverSecrets) replaceEscaped(text string) string {
	if len(secrets) == 0 {
		return text
	}
	for level := 1; level <= maxEscapeLevels; level++ {
		// As in hide, first as it is, then without colors.
		for _, colors := range []bool{true, false} {
			plain := text
			var starts []int // where in text each byte of plain comes from
			for range level {
				if !strings.Contains(plain, `\`) {
					return text
				}
				plain, starts = withoutEscapes(plain, starts)
			}
			if !colors {
				plain, starts = withoutColorsFrom(plain, starts)
			}
			text = secrets.replaceFrom(text, plain, starts)
		}
	}
	return text
}

// replaceFrom replaces in text what is found in plain, which was read from it.
func (secrets serverSecrets) replaceFrom(text, plain string, starts []int) string {
	var clean strings.Builder
	copied := 0
	for at := 0; at < len(plain); {
		size := 0
		for _, secret := range secrets { // the longest is first
			if strings.HasPrefix(plain[at:], secret) {
				size = len(secret)
				break
			}
		}
		if size == 0 {
			at++
			continue
		}
		clean.WriteString(text[copied:starts[at]] + redaction.RedactedSecret)
		at += size
		copied = starts[at]
	}
	return clean.String() + text[copied:]
}

// withoutEscapes reads the JSON escapes in text, which need not be valid JSON.
// The result has one start more than bytes, for the end of the text.
func withoutEscapes(text string, from []int) (string, []int) {
	plain := make([]byte, 0, len(text))
	starts := make([]int, 0, len(text)+1)
	for at := 0; at < len(text); {
		char, size := text[at:at+1], 1
		if char == `\` {
			escape := jsonEscape.FindString(text[at:min(len(text), at+12)])
			if escape != "" && json.Unmarshal([]byte(`"`+escape+`"`), &char) == nil {
				size = len(escape)
			}
		}
		start := at
		if from != nil {
			start = from[at]
		}
		for range len(char) {
			starts = append(starts, start)
		}
		plain = append(plain, char...)
		at += size
	}
	end := len(text)
	if from != nil {
		end = from[len(text)]
	}
	return string(plain), append(starts, end)
}

// withoutColorsFrom is withoutColors for text with the starts of its bytes.
func withoutColorsFrom(text string, from []int) (string, []int) {
	plain := make([]byte, 0, len(text))
	starts := make([]int, 0, len(from))
	keep := func(begin, end int) {
		for at, r := range text[begin:end] {
			size := utf8.RuneLen(r)
			if r == utf8.RuneError {
				_, size = utf8.DecodeRuneInString(text[begin+at : end])
			}
			if r != '\n' && r != '\t' && unicode.In(r, unicode.Cc, unicode.Cf) {
				continue
			}
			plain = append(plain, text[begin+at:begin+at+size]...)
			starts = append(starts, from[begin+at:begin+at+size]...)
		}
	}
	done := 0
	for _, color := range terminalSequence.FindAllStringIndex(text, -1) {
		keep(done, color[0])
		done = color[1]
	}
	keep(done, len(text))
	return string(plain), append(starts, from[len(text)])
}

// jsonEscape matches one escape, or the two that together write one character.
var jsonEscape = regexp.MustCompile(`^\\(?:u[dD][89abAB][0-9a-fA-F]{2}\\u[dD][c-fC-F][0-9a-fA-F]{2}|u[0-9a-fA-F]{4}|["\\/bfnrt])`)

// cutSequence matches the start of a terminal sequence at the end of a text.
var cutSequence = regexp.MustCompile(`\x1b(?:\[[0-?]*[ -/]*)?$`)

// cutEscape matches the start of a JSON escape at the end of a text, or the first
// half of a pair.
var cutEscape = regexp.MustCompile(`(?:^|[^\\])(?:\\\\)*(\\(?:u[0-9a-fA-F]{0,3})?|\\u[dD][89abAB][0-9a-fA-F]{2}(?:\\(?:u[0-9a-fA-F]{0,3})?)?)$`)

// reading is a text without its escapes, and where in the text each byte of it
// comes from.
type reading struct {
	plain  string
	starts []int
}

// hideCut is hide for text that was cut off, which can end in a part of a value.
// That part goes first, unless the text ends in a longer complete value: a
// shorter value inside the part would otherwise be replaced and break it up.
func (secrets serverSecrets) hideCut(text string) string {
	for text != "" {
		if r, size := utf8.DecodeLastRuneInString(text); r != utf8.RuneError || size != 1 {
			break
		}
		text = text[:len(text)-1] // a part of a character
	}
	text = withoutColors(cutSequence.ReplaceAllString(text, ""))
	readings := cutReadings(text)
	for end := len(text); ; {
		whole, part := end, end // where they begin
		for index := range readings {
			read := &readings[index]
			for read.plain != "" && read.starts[len(read.plain)-1] >= end {
				read.plain = read.plain[:len(read.plain)-1]
			}
			for _, secret := range secrets {
				if strings.HasSuffix(read.plain, secret) {
					whole = min(whole, read.starts[len(read.plain)-len(secret)])
				}
				for size := min(len(secret)-1, len(read.plain)); size > 0; size-- {
					if strings.HasSuffix(read.plain, secret[:size]) {
						part = min(part, read.starts[len(read.plain)-size])
						break
					}
				}
			}
		}
		if whole <= part {
			return secrets.hide(text[:end])
		}
		end = part
	}
}

// cutReadings returns text as it is and as replaceEscaped reads it. An escape or a
// terminal sequence that was cut off says nothing yet, so it is left out.
func cutReadings(text string) []reading {
	starts := make([]int, len(text)+1)
	for at := range starts {
		starts[at] = at
	}
	plain := text
	readings := []reading{{plain, starts}}
	for level := 1; level <= maxEscapeLevels && strings.Contains(plain, `\`); level++ {
		if cut := cutEscape.FindStringSubmatchIndex(plain); cut != nil {
			plain, starts = plain[:cut[2]], starts[:cut[2]+1]
		}
		plain, starts = withoutEscapes(plain, starts)
		if cut := cutSequence.FindStringIndex(plain); cut != nil {
			plain, starts = plain[:cut[0]], starts[:cut[0]+1]
		}
		uncolored, from := withoutColorsFrom(plain, starts)
		readings = append(readings, reading{plain, starts}, reading{uncolored, from})
	}
	return readings
}

// hideTools removes the values from the descriptions and defaults in a tool list.
// Names and allowed values are sent back to the server, so they stay as they are.
func (secrets serverSecrets) hideTools(listed []RemoteTool) {
	if len(secrets) == 0 {
		return
	}
	for index := range listed {
		listed[index].Description = secrets.hide(listed[index].Description)
		secrets.hideInSchema(listed[index].InputSchema)
	}
}

func (secrets serverSecrets) hideInSchema(schema map[string]any) {
	for key, item := range schema {
		switch key {
		case "description", "title":
			if text, ok := item.(string); ok {
				schema[key] = secrets.hide(text)
			}
		case "default":
			// The model sends a default back, so a hidden one would be a wrong value.
			if secrets.in(item) {
				delete(schema, key)
			}
		case "enum", "const", "examples":
		case "properties", "patternProperties", "$defs", "definitions":
			named, _ := item.(map[string]any) // the keys are names, not keywords
			for _, child := range named {
				if child, ok := child.(map[string]any); ok {
					secrets.hideInSchema(child)
				}
			}
		default:
			switch item := item.(type) {
			case map[string]any:
				secrets.hideInSchema(item)
			case []any:
				for _, child := range item {
					if child, ok := child.(map[string]any); ok {
						secrets.hideInSchema(child)
					}
				}
			}
		}
	}
}

// in reports whether a decoded JSON value contains one of the values.
func (secrets serverSecrets) in(value any) bool {
	switch value := value.(type) {
	case string:
		return secrets.hide(value) != value
	case float64:
		// A long number is rounded, so its digits are not those of the value.
		return secrets.in(strconv.FormatFloat(value, 'f', -1, 64)) || slices.ContainsFunc(secrets, func(secret string) bool {
			number, err := strconv.ParseFloat(secret, 64)
			return err == nil && number == value
		})
	case []any:
		return slices.ContainsFunc(value, secrets.in)
	case map[string]any:
		for key, item := range value {
			if secrets.in(key) || secrets.in(item) {
				return true
			}
		}
	}
	return false
}

// hideResult removes the values from everything a tool result can show.
func (secrets serverSecrets) hideResult(result CallToolResult) CallToolResult {
	if len(secrets) == 0 {
		return result
	}
	changed := false
	hide := func(text string) string {
		hidden := secrets.hide(text)
		changed = changed || hidden != text
		return hidden
	}
	content := slices.Clone(result.Content)
	for index := range content {
		item := &content[index]
		item.Text = hide(item.Text)
		item.MimeType = hide(item.MimeType)
		switch item.Type {
		case "text", "image", "audio", "resource", "resource_link":
		default:
			item.Type = hide(item.Type) // shown when it is unknown
		}
		item.URI = hideJSON(item.URI, hide)
		item.Name = hideJSON(item.Name, hide)
		item.Resource = hideJSON(item.Resource, hide, "uri", "mimeType", "text", "blob")
	}
	result.Content = content
	result.redacted, changed = changed, false
	result.StructuredContent = hideJSON(result.StructuredContent, hide)
	result.structuredRedacted = changed
	return result
}

// hideJSON decodes raw first, because one string can be written in many ways. The
// names in keep are part of the protocol and stay as keys of the outer object.
func hideJSON(raw json.RawMessage, hide func(string) string, keep ...string) json.RawMessage {
	if len(raw) == 0 {
		return raw
	}
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.UseNumber()
	var value any
	if err := decoder.Decode(&value); err != nil {
		return nil
	}
	hidden, err := json.Marshal(hideValue(value, hide, keep...))
	if err != nil {
		return nil
	}
	return hidden
}

func hideValue(value any, hide func(string) string, keep ...string) any {
	switch value := value.(type) {
	case string:
		return hide(value)
	case json.Number:
		if text := value.String(); hide(text) != text {
			return redaction.RedactedSecret
		}
	case []any:
		for index := range value {
			value[index] = hideValue(value[index], hide)
		}
	case map[string]any:
		hidden := make(map[string]any, len(value))
		for key, item := range value {
			if !slices.Contains(keep, key) {
				key = hide(key)
			}
			hidden[key] = hideValue(item, hide)
		}
		return hidden
	}
	return value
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

// hiddenError does not unwrap to err, which still has the values in its text.
type hiddenError struct {
	text string
	err  error
}

func (e *hiddenError) Error() string        { return e.text }
func (e *hiddenError) Is(target error) bool { return errors.Is(e.err, target) }
