package mcp

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"sync"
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
	for _, wording := range []string{"session not found", "session expired", "expired session", "invalid session", "no valid session", "unknown session"} {
		if strings.Contains(body, wording) {
			return true
		}
	}
	return false
}

// turnLock is a mutex whose lock gives up when ctx ends, so a cancelled call does
// not wait for the answer to somebody else's.
type turnLock struct {
	once sync.Once
	held chan struct{}
}

func (l *turnLock) lock(ctx context.Context) error {
	l.once.Do(func() { l.held = make(chan struct{}, 1) })
	select {
	case l.held <- struct{}{}:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (l *turnLock) unlock() { <-l.held }

// requestInSession sends a request. If the server no longer knows this client's
// session it opens a new one and sends the request once more. No other call goes
// out in between, so calls that were waiting use the new session.
func (client *networkClient) requestInSession(ctx context.Context, method string, params any, target any) error {
	if err := client.turn.lock(ctx); err != nil {
		return err
	}
	defer client.turn.unlock()
	err := client.request(ctx, method, params, target)
	var lost *sessionLostError
	if !errors.As(err, &lost) {
		return err
	}
	if renewErr := client.renewSession(ctx); renewErr != nil {
		return fmt.Errorf("%w (opening a new session failed: %w)", err, renewErr)
	}
	return client.request(ctx, method, params, target)
}

// renewSession replaces the session with a new one. The caller holds turn.
func (client *networkClient) renewSession(ctx context.Context) error {
	ctx, cancel := context.WithTimeout(ctx, initializeTimeout)
	defer cancel()
	stale := client.sessionID
	// The request that opens a session must not name one.
	client.sessionID = ""
	if err := client.initialize(ctx); err != nil {
		// Keep the old session, so that the next call is refused the same way
		// and tries again. A server that is still starting up may be ready then.
		client.sessionID = stale
		return err
	}
	return nil
}
