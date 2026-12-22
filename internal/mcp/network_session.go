package mcp

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"
)

const sessionHeader = "Mcp-Session-Id"

// sessionLostError marks an HTTP answer that says the server does not know the
// session a request named, typically because the server restarted. The server
// refused the request without running it, so it can be sent again.
type sessionLostError struct{ err error }

func (e *sessionLostError) Error() string { return e.err.Error() }
func (e *sessionLostError) Unwrap() error { return e.err }

// markSessionLost wraps err when response refuses the session its request named.
// The specification asks for 404. Some servers answer 400 and say so in the
// body, so that is accepted too. The wording has to be about the session itself:
// a new session throws away what the server kept for the old one.
func markSessionLost(err error, response *http.Response, body string) error {
	if response.Request == nil || response.Request.Header.Get(sessionHeader) == "" {
		return err
	}
	if response.StatusCode == http.StatusNotFound ||
		(response.StatusCode == http.StatusBadRequest && refusesSession(body)) {
		return &sessionLostError{err: err}
	}
	return err
}

func refusesSession(body string) bool {
	body = strings.ToLower(body)
	for _, wording := range []string{"session id", "session-id", "session not found", "session expired", "invalid session", "unknown session"} {
		if strings.Contains(body, wording) {
			return true
		}
	}
	return false
}

// requestInSession sends a request. If the server no longer knows this client's
// session it opens a new one and sends the request once more.
func (client *networkClient) requestInSession(ctx context.Context, method string, params any, target any) error {
	session, err := client.requestWithSession(ctx, method, params, target)
	var lost *sessionLostError
	if !errors.As(err, &lost) {
		return err
	}
	if renewErr := client.renewSession(ctx, session); renewErr != nil {
		return fmt.Errorf("%w (opening a new session failed: %w)", err, renewErr)
	}
	_, err = client.requestWithSession(ctx, method, params, target)
	return err
}

// requestWithSession sends a request and returns the session it was sent in.
func (client *networkClient) requestWithSession(ctx context.Context, method string, params any, target any) (string, error) {
	// Held for the whole request, so that no request goes out while
	// renewSession is between sessions.
	client.sessionMu.RLock()
	defer client.sessionMu.RUnlock()
	session := client.currentSession()
	return session, client.request(ctx, method, params, target)
}

// renewSession replaces the stale session with a new one. When several requests
// find the same session gone, only the first opens a new one.
func (client *networkClient) renewSession(ctx context.Context, stale string) error {
	client.sessionMu.Lock()
	defer client.sessionMu.Unlock()
	if client.currentSession() != stale {
		return nil
	}
	ctx, cancel := context.WithTimeout(ctx, initializeTimeout)
	defer cancel()
	// The request that opens a session must not name one.
	client.setSession("")
	if err := client.initialize(ctx); err != nil {
		// Keep the old session, so that the next call is refused the same way
		// and tries again. A server that is still starting up may be ready then.
		client.setSession(stale)
		return err
	}
	return nil
}

func (client *networkClient) currentSession() string {
	client.mu.Lock()
	defer client.mu.Unlock()
	return client.sessionID
}

func (client *networkClient) setSession(session string) {
	client.mu.Lock()
	defer client.mu.Unlock()
	client.sessionID = session
}
