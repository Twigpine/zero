package mcp

import (
	"fmt"
	"regexp"
	"strings"
	"sync/atomic"
	"unicode"

	"github.com/Twigpine/zero/internal/redaction"
)

const (
	// maxStrayLineScan bounds the part of a stray line that is searched for secrets.
	maxStrayLineScan = 16 * 1024
	// maxStrayLineShown bounds, in characters, what an error text shows of it.
	maxStrayLineShown = 200
)

// strayLine keeps the first line a server printed that is not a message, ready
// to be shown. A command that is no MCP server often says there what is wrong.
type strayLine struct {
	text atomic.Pointer[string]
}

type strayLineContextKey struct{}

func (stray *strayLine) keep(line string) {
	if stray.text.Load() != nil {
		return
	}
	if text := showableLine(line); text != "" {
		stray.text.Store(&text)
	}
}

// explain adds the kept line to the error that ended a connect.
func (stray *strayLine) explain(err error) error {
	if text := stray.text.Load(); text != nil {
		return fmt.Errorf("%w (the server printed \"%s\", which is not an MCP message)", err, *text)
	}
	return err
}

// terminalSequence matches colors, cursor movement, titles and links. A general
// stripper also takes the character after a lone escape byte, and that can be
// the first one of a secret, which is then no longer recognized.
var terminalSequence = regexp.MustCompile(`\x1b\[(?:[0-?]+[ -/]*[@-~]|[HJKm])|\x1b\][^\x07\x1b]*(?:\x07|\x1b\\)?|\x1b\(B`)

// showableLine returns the start of line without control characters and secrets,
// or "" when nothing can be shown.
func showableLine(line string) string {
	cut := len(line) > maxStrayLineScan
	if cut {
		line = line[:maxStrayLineScan]
	}
	line = terminalSequence.ReplaceAllString(line, "\x00")
	shown := strings.TrimSpace(redaction.RedactString(withoutControls(line), redaction.Options{}))
	// Without the control characters a secret can stick to the word before it and
	// go unnoticed.
	apart := strings.TrimSpace(withoutControls(redaction.RedactString(line, redaction.Options{})))
	if apart != shown && strings.Contains(apart, redaction.RedactedSecret) {
		return ""
	}
	if runes := []rune(shown); len(runes) > maxStrayLineShown {
		return string(runes[:maxStrayLineShown]) + "..."
	}
	if cut {
		// The end of the scanned part can be half of a secret.
		return ""
	}
	return shown
}

func withoutControls(text string) string {
	return strings.Map(func(r rune) rune {
		switch {
		case r == '\t':
			return ' '
		case unicode.In(r, unicode.Cc, unicode.Cf):
			return -1
		}
		return r
	}, text)
}
