package sessions

import (
	"errors"
	"fmt"
	"io/fs"
	"strings"
)

// DeleteRefusal says why Delete left a session alone. The values are part of the
// JSON output of zero sessions delete.
type DeleteRefusal string

const (
	DeleteRefusedNotFound DeleteRefusal = "not_found"
	DeleteRefusedOpen     DeleteRefusal = "open"
	DeleteRefusedChildren DeleteRefusal = "has_children"
)

// DeleteReport says what Delete did, or in a dry run what it would do.
type DeleteReport struct {
	SessionID string `json:"sessionId"`
	Title     string `json:"title,omitempty"`
	DryRun    bool   `json:"dryRun"`
	// Deleted says the session is gone, or in a dry run that it would be.
	Deleted bool  `json:"deleted"`
	Bytes   int64 `json:"bytes"`
	// Refused is set when the session was left alone on purpose.
	Refused DeleteRefusal `json:"refused,omitempty"`
}

// Delete removes one session, however recent. It refuses a session that a
// process has open and one that another session was created from, under the locks
// Prune uses. An error with Deleted set means that the session is gone and some
// of its files are not.
//
// Prune has a minimum age because a Zero from before leases is invisible to it.
// Delete has none: the user named the session.
func (store *Store) Delete(sessionID string, dryRun bool) (DeleteReport, error) {
	sessionID = strings.TrimSpace(sessionID)
	report := DeleteReport{SessionID: sessionID, DryRun: dryRun}
	if !ValidSessionID(sessionID) {
		return report, fmt.Errorf("invalid zero session id %q", sessionID)
	}
	// First, because taking the lease would create a lease file in a directory
	// that has no session in it.
	session, err := store.readMetadata(sessionID)
	if errors.Is(err, fs.ErrNotExist) {
		report.Refused = DeleteRefusedNotFound
		return report, nil
	}
	if err != nil {
		return report, err
	}
	report.Title = session.Title
	report.Bytes = store.sessionBytes(sessionID)

	deleted, kept, err := store.removeSession(sessionID, nil, dryRun, nil)
	report.Deleted = deleted
	switch {
	case !deleted && (errors.Is(err, errSessionDisappeared) || errors.Is(err, fs.ErrNotExist)):
		report.Refused = DeleteRefusedNotFound
		return report, nil
	case kept == PruneKeptOpen:
		report.Refused = DeleteRefusedOpen
	case kept == PruneKeptParent:
		report.Refused = DeleteRefusedChildren
	}
	return report, err
}
