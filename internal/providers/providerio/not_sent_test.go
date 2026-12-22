package providerio

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"strings"
	"syscall"
	"testing"
)

func TestNotSentMarksOnlyRequestsThatNeverLeft(t *testing.T) {
	shrinkBackoff(t)
	cases := []struct {
		name string
		err  error
		want bool
	}{
		{"no such host", &net.OpError{Op: "dial", Net: "tcp", Err: &net.DNSError{Err: "no such host", Name: "api.example.com", IsNotFound: true}}, true},
		{"dns timeout", &net.DNSError{Err: "i/o timeout", Name: "api.example.com", IsTimeout: true}, true},
		{"connection refused", wrapDialErrno("dial", syscall.ECONNREFUSED), true},
		{"network unreachable", wrapDialErrno("dial", syscall.ENETUNREACH), true},
		{"connect timeout", &net.OpError{Op: "dial", Net: "tcp", Err: timeoutError{}}, true},
		{"network unreachable on an open connection", wrapDialErrno("read", syscall.ENETUNREACH), false},
		{"read timeout", &net.OpError{Op: "read", Net: "tcp", Err: timeoutError{}}, false},
		{"connection reset", errors.New("connection reset by peer"), false},
		{"EOF", io.EOF, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			client := &http.Client{Transport: roundTripperFunc(func(*http.Request) (*http.Response, error) { return nil, tc.err })}
			response, err := SendWithRetry(context.Background(), client, http.MethodPost, "https://api.example.com/v1", []byte("{}"), nil, 6)
			if response != nil {
				_ = response.Body.Close()
			}
			if err == nil {
				t.Fatal("expected an error")
			}
			if got := NotSent(err); got != tc.want {
				t.Fatalf("NotSent(%v) = %v, want %v", err, got, tc.want)
			}
			if want := `Post "https://api.example.com/v1": ` + tc.err.Error(); err.Error() != want {
				t.Fatalf("error text = %q, want it unchanged: %q", err, want)
			}
			if !errors.Is(err, tc.err) {
				t.Fatalf("error chain lost %v", tc.err)
			}
		})
	}
	if NotSent(nil) {
		t.Fatal("NotSent(nil) must be false")
	}
}

// The server already has the request when it redirects, so a failure to connect
// for the second hop is not marked, whichever way it fails. The redirect stays on
// the same origin because any other is refused before the second connection.
func TestNotSentIsFalseAfterARedirect(t *testing.T) {
	shrinkBackoff(t)
	for name, failure := range map[string]error{
		"refused":      wrapDialErrno("dial", syscall.ECONNREFUSED),
		"no such host": &net.DNSError{Err: "no such host", Name: "api.example.com", IsNotFound: true},
	} {
		t.Run(name, func(t *testing.T) {
			var paths []string
			client := &http.Client{Transport: roundTripperFunc(func(r *http.Request) (*http.Response, error) {
				paths = append(paths, r.URL.Path)
				if r.URL.Path == "/v1" {
					return &http.Response{
						StatusCode: http.StatusTemporaryRedirect,
						Header:     http.Header{"Location": {"/moved"}},
						Body:       http.NoBody,
						Request:    r,
					}, nil
				}
				return nil, failure
			})}
			response, err := SendWithRetry(context.Background(), client, http.MethodPost, "https://api.example.com/v1", []byte("{}"), nil, 6)
			if response != nil {
				_ = response.Body.Close()
			}
			if !errors.Is(err, failure) || NotSent(err) {
				t.Fatalf("err = %v, NotSent = %v, want the failed connection, unmarked", err, NotSent(err))
			}
			if got := strings.Join(paths, " "); got != "/v1 /moved" {
				t.Fatalf("requests = %q, want each hop once", got)
			}
		})
	}
}

// A login that expires during an outage fails in the token refresh, before the
// model request is even built.
func TestSendWithAuthRetryMarksATokenRefreshThatCouldNotConnect(t *testing.T) {
	for _, tc := range []struct {
		name string
		err  error
		want bool
	}{
		{"offline", fmt.Errorf("oauth: token request failed: %w", &net.DNSError{Err: "no such host", Name: "auth.example.com", IsNotFound: true}), true},
		{"refused by the server", errors.New(`oauth: token endpoint error "invalid_grant"`), false},
		{"answer lost", fmt.Errorf("oauth: token request failed: %w", io.ErrUnexpectedEOF), false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			client := &http.Client{Transport: roundTripperFunc(func(*http.Request) (*http.Response, error) {
				t.Error("the model request must not be sent without a credential")
				return nil, errors.New("unexpected request")
			})}
			resolver := func(context.Context, bool) (string, string, bool, error) { return "", "", false, tc.err }
			response, err := SendWithAuthRetry(context.Background(), client, http.MethodPost, "https://api.example.com/v1", []byte("{}"), AuthHeaders{}, resolver, nil, 0)
			if response != nil {
				_ = response.Body.Close()
			}
			if !errors.Is(err, tc.err) || !strings.Contains(err.Error(), tc.err.Error()) {
				t.Fatalf("err = %v, want %v", err, tc.err)
			}
			if got := NotSent(err); got != tc.want {
				t.Fatalf("NotSent = %v, want %v", got, tc.want)
			}
		})
	}
}
