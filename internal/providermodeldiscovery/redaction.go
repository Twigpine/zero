package providermodeldiscovery

import (
	"errors"
	"fmt"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/Twigpine/zero/internal/redaction"
	"github.com/charmbracelet/x/ansi"
)

// errWithheldDiscoveryDetails replaces an error whose terminal escapes would
// display a damaged copy of a credential that redaction can no longer match.
var errWithheldDiscoveryDetails = errors.New("model discovery failed; error details withheld because they may contain a credential")

// redactionSentinel marks each redacted span so the displayed and raw readings
// can be compared. Its NUL bytes cannot survive either reading's control strip.
const redactionSentinel = "\x00redacted\x00"

// RedactError normalizes terminal error text before matching credentials so
// invisible characters cannot split a secret across literal redaction matches.
// Discovery callers and the TUI share this boundary, including injected errors.
func RedactError(err error, secrets ...string) error {
	if err == nil {
		return nil
	}
	message := withoutInvisibleRunes(err.Error())
	// A secret may have such a rune itself, and the message has lost it.
	visible := make([]string, len(secrets))
	for i, secret := range secrets {
		visible[i] = withoutInvisibleRunes(secret)
	}
	secrets = visible
	displayed := displayedErrorText(message)
	// ANSI stripping consumes a sequence's final byte, and any letter is a valid
	// final byte, so the display can hold a credential missing one character.
	// A second reading keeps those bytes; if it matches a secret the display
	// does not, the display shows a damaged copy and the whole text is withheld.
	options := redaction.Options{ExtraSecretValues: secrets, Replacement: redactionSentinel}
	shown := strings.Count(redaction.RedactString(displayed, options), redactionSentinel)
	for _, keepParameters := range []bool{true, false} {
		raw, offsets := rawErrorText(message, keepParameters)
		// The totals can agree although the matches differ, when another secret, or
		// another copy of the same one, is only in the display. So each match is
		// also checked where it stands.
		if strings.Count(redaction.RedactString(raw, options), redactionSentinel) > shown ||
			damagesSecret(message, raw, offsets, secrets) {
			return errWithheldDiscoveryDetails
		}
	}
	return fmt.Errorf("%s", redaction.RedactString(displayed, redaction.Options{ExtraSecretValues: secrets}))
}

// damagesSecret reports whether the display loses a part of a secret that raw
// holds. offsets has the position in message of each byte of raw.
func damagesSecret(message, raw string, offsets []int, secrets []string) bool {
	for _, secret := range secrets {
		if strings.TrimSpace(secret) == "" {
			continue
		}
		for start := 0; ; start++ {
			at := strings.Index(raw[start:], secret)
			if at < 0 {
				break
			}
			start += at
			// The text in front decides what an escape sequence consumes, so the
			// display of all of it up to here has to end with the whole secret.
			to := offsets[start+len(secret)-1] + 1
			if !strings.HasSuffix(displayedErrorText(message[:to]), secret) {
				return true
			}
		}
	}
	return false
}

// invisibleRune reports runes that render as nothing, so they would split a
// secret without leaving a visible gap. Tab and line breaks stay because they
// render as a break.
func invisibleRune(r rune) bool {
	return unicode.Is(unicode.Cf, r) ||
		unicode.Is(unicode.Other_Default_Ignorable_Code_Point, r) ||
		unicode.Is(unicode.Variation_Selector, r)
}

func withoutInvisibleRunes(s string) string {
	return strings.Map(func(r rune) rune {
		if invisibleRune(r) {
			return -1
		}
		return r
	}, s)
}

// displayedErrorText strips terminal sequences the way a terminal renders them.
func displayedErrorText(message string) string {
	var terminal strings.Builder
	for i := 0; i < len(message); i++ {
		// Preserve CSI and terminal string introducers for ANSI stripping. Treat
		// other ESC bytes as lone controls, rather than consuming the next letter
		// of a credential as a two-byte terminal command.
		if message[i] == '\x1b' && (i+1 == len(message) || !strings.ContainsRune("[]PX^_\\", rune(message[i+1]))) {
			continue
		}
		terminal.WriteByte(message[i])
	}
	return stripControls(ansi.Strip(terminal.String()))
}

// rawErrorText drops escape introducers, string terminators and other
// controls, keeping the text a terminal sequence would consume. A CSI
// parameter such as the 9 in ESC [ 9 n can belong to the sequence or to the
// secret, so callers read the text both with and without CSI parameter bytes.
// offsets has the position in message of each byte of the text.
func rawErrorText(message string, keepParameters bool) (text string, offsets []int) {
	var raw strings.Builder
	for i := 0; i < len(message); i++ {
		if message[i] != '\x1b' {
			char, size := utf8.DecodeRuneInString(message[i:])
			if !droppedControl(char) {
				raw.WriteString(message[i : i+size])
				for offset := i; offset < i+size; offset++ {
					offsets = append(offsets, offset)
				}
			}
			i += size - 1
			continue
		}
		// An OSC string may end with BEL or ST. Drop both bytes of ST so
		// its backslash cannot split a credential that starts inside the OSC.
		if i+1 < len(message) && (message[i+1] == ']' || message[i+1] == '\\') {
			i++
		} else if i+1 < len(message) && message[i+1] == '[' {
			i++
			// Parameter (0x30-0x3F) and intermediate (0x20-0x2F) bytes precede
			// the final byte that ANSI stripping also consumes.
			for !keepParameters && i+1 < len(message) && message[i+1] >= 0x20 && message[i+1] <= 0x3f {
				i++
			}
		}
	}
	return raw.String(), offsets
}

func stripControls(s string) string {
	return strings.Map(func(r rune) rune {
		if droppedControl(r) {
			return -1
		}
		return r
	}, s)
}

func droppedControl(r rune) bool {
	return r != '\n' && r != '\r' && r != '\t' && (unicode.IsControl(r) || invisibleRune(r))
}
