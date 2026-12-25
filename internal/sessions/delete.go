package sessions

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"slices"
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
	// Children are the sessions that were created from this one, of every kind,
	// when they are why it was refused.
	Children []string `json:"children,omitempty"`
}

// Delete removes one session, however recent. It refuses a session that a
// process has open and one that another session was created from, under the locks
// Prune uses. An error with Deleted set means that the session is gone and some
// of its files are not. Deleting it again goes on with those.
//
// Prune has a minimum age because a Zero from before leases is invisible to it.
// Delete has none: the user named the session.
func (store *Store) Delete(sessionID string, dryRun bool) (DeleteReport, error) {
	sessionID = strings.TrimSpace(sessionID)
	report := DeleteReport{SessionID: sessionID, DryRun: dryRun}
	if !ValidSessionID(sessionID) {
		return report, fmt.Errorf("invalid zero session id %q", sessionID)
	}
	// Looked up by its exact name, as List does. A path would also open "ABC" for
	// a session "abc" on macOS and Windows, whose children name "abc", and it would
	// follow a link to a folder outside the store.
	entries, err := os.ReadDir(store.RootDir)
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return report, fmt.Errorf("look for zero session %s: %w", sessionID, err)
	}
	if !slices.ContainsFunc(entries, func(entry fs.DirEntry) bool { return entry.Name() == sessionID && entry.IsDir() }) {
		report.Refused = DeleteRefusedNotFound
		return report, nil
	}
	// Before the lease, because taking it would create a lease file in a directory
	// that has no session in it.
	session, err := store.readMetadata(sessionID)
	if errors.Is(err, fs.ErrNotExist) {
		session, err = store.readRemovedMetadata(sessionID)
	}
	if errors.Is(err, fs.ErrNotExist) {
		report.Refused = DeleteRefusedNotFound
		return report, nil
	}
	if err != nil {
		return report, err
	}
	report.Title = session.Title
	report.Bytes = store.sessionBytes(sessionID)

	// The search for children runs under the locks. What it reads goes into seen,
	// so that removeSession does not read it a second time.
	seen := map[string]Metadata{}
	var children []string
	var childrenErr error
	deleted, kept, err := store.removeSession(sessionID, seen, dryRun, func(Metadata) string {
		children, childrenErr = store.childrenOf(sessionID, seen)
		if childrenErr != nil || len(children) > 0 {
			return PruneKeptParent
		}
		return ""
	})
	report.Deleted = deleted
	switch {
	case childrenErr != nil:
		return report, childrenErr
	case !deleted && (errors.Is(err, errSessionDisappeared) || errors.Is(err, fs.ErrNotExist)):
		report.Refused = DeleteRefusedNotFound
		return report, nil
	case kept == PruneKeptOpen:
		report.Refused = DeleteRefusedOpen
	case kept == PruneKeptParent:
		report.Refused = DeleteRefusedChildren
		report.Children = children
	}
	return report, err
}

// childrenOf lists the sessions that name sessionID as their parent and puts
// every session it reads into seen. One that cannot be read is an error: it may
// be a child, and its parent would be gone for good once it is readable again.
func (store *Store) childrenOf(sessionID string, seen map[string]Metadata) ([]string, error) {
	entries, err := os.ReadDir(store.RootDir)
	if err != nil {
		return nil, fmt.Errorf("look for sessions created from %s: %w", sessionID, err)
	}
	var children []string
	for _, entry := range entries {
		id := entry.Name()
		if !entry.IsDir() || !ValidSessionID(id) || id == sessionID {
			continue
		}
		session, err := store.readMetadata(id)
		if errors.Is(err, fs.ErrNotExist) {
			continue // not a session
		}
		if err != nil {
			return nil, fmt.Errorf("cannot tell whether session %s was created from %s: %w", id, sessionID, err)
		}
		seen[id] = session
		if session.ParentSessionID == sessionID {
			children = append(children, id)
		}
	}
	return children, nil
}
