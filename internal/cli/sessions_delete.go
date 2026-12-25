package cli

import (
	"fmt"
	"io"
	"strings"

	"github.com/Twigpine/zero/internal/redaction"
	"github.com/Twigpine/zero/internal/sessions"
)

// runSessionsDelete removes one session. With --json a refusal is reported on
// stdout too, so that a caller can tell the reasons apart.
func runSessionsDelete(store *sessions.Store, sessionID string, options sessionCommandOptions, stdout io.Writer, stderr io.Writer) int {
	report, err := store.Delete(sessionID, options.dryRun)
	if options.json && (err == nil || report.Deleted) {
		if err := writePrettyJSON(stdout, redaction.RedactValue(report, redaction.Options{})); err != nil {
			return exitCrash
		}
	}
	if err != nil {
		if report.Deleted {
			return writeAppError(stderr, redact(fmt.Sprintf("session %s was deleted, but some of its files are left; delete it again to remove them: %v", report.SessionID, err)), exitCrash)
		}
		return writeSessionCommandError(stderr, err)
	}
	id := redact(report.SessionID)
	switch report.Refused {
	case "":
	case sessions.DeleteRefusedNotFound:
		return writeExecUsageError(stderr, fmt.Sprintf("Zero session %s not found", id))
	case sessions.DeleteRefusedOpen:
		return writeAppError(stderr, fmt.Sprintf("session %s is open in a Zero process; close it there and try again", id), exitCrash)
	case sessions.DeleteRefusedChildren:
		return writeAppError(stderr, fmt.Sprintf("other sessions were created from session %s; delete those first: %s", id, redact(strings.Join(report.Children, ", "))), exitCrash)
	default:
		return writeAppError(stderr, fmt.Sprintf("session %s was not deleted: %s", id, report.Refused), exitCrash)
	}
	if options.json {
		return exitSuccess
	}
	line := fmt.Sprintf("Deleted session %s (%s)\n", id, formatPruneBytes(report.Bytes))
	if report.DryRun {
		line = fmt.Sprintf("Would delete session %s (%s)\nDry run: nothing was removed.\n", id, formatPruneBytes(report.Bytes))
	}
	if _, err := io.WriteString(stdout, line); err != nil {
		return exitCrash
	}
	return exitSuccess
}
