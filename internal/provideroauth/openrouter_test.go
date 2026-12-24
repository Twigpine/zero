package provideroauth

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/Twigpine/zero/internal/oauth"
)

// simulateBrowser returns an OpenBrowser func that authorizes by GETting the
// callback_url with the given code (or no code), mimicking OpenRouter's redirect.
// It also asserts the PKCE params are present on the authorize URL.
func simulateBrowser(t *testing.T, code string) func(string) error {
	t.Helper()
	return func(authURL string) error {
		u, err := url.Parse(authURL)
		if err != nil {
			return err
		}
		q := u.Query()
		if q.Get("code_challenge") == "" || q.Get("code_challenge_method") != "S256" {
			t.Fatalf("authorize URL missing PKCE: %s", authURL)
		}
		cb := q.Get("callback_url")
		if cb == "" {
			t.Fatalf("authorize URL missing callback_url: %s", authURL)
		}
		values := url.Values{"state": {q.Get("state")}}
		if code != "" {
			values.Set("code", code)
		}
		target := cb + "?" + values.Encode()
		resp, err := http.Get(target) //nolint:noctx // test loopback
		if err != nil {
			return err
		}
		_ = resp.Body.Close()
		return nil
	}
}

func TestOpenRouterLoginMintsKey(t *testing.T) {
	var gotCode, gotVerifier, gotMethod string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/v1/auth/keys" || r.Method != http.MethodPost {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		var body map[string]string
		_ = json.NewDecoder(io.LimitReader(r.Body, 1<<16)).Decode(&body)
		gotCode, gotVerifier, gotMethod = body["code"], body["code_verifier"], body["code_challenge_method"]
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]string{"key": "sk-or-mock-123"})
	}))
	defer srv.Close()

	key, err := OpenRouterLogin(context.Background(), OpenRouterOptions{
		BaseURL:     srv.URL,
		HTTPClient:  srv.Client(),
		OpenBrowser: simulateBrowser(t, "TESTCODE"),
	})
	if err != nil {
		t.Fatalf("OpenRouterLogin: %v", err)
	}
	if key != "sk-or-mock-123" {
		t.Fatalf("key = %q, want sk-or-mock-123", key)
	}
	if gotCode != "TESTCODE" || gotVerifier == "" || gotMethod != "S256" {
		t.Fatalf("exchange body: code=%q verifier=%q method=%q", gotCode, gotVerifier, gotMethod)
	}
}

func TestOpenRouterLoginMissingCodeErrors(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusNotFound)
	}))
	defer srv.Close()
	_, err := OpenRouterLogin(context.Background(), OpenRouterOptions{
		BaseURL:     srv.URL,
		HTTPClient:  srv.Client(),
		OpenBrowser: simulateBrowser(t, ""), // callback with no code
	})
	if err == nil {
		t.Fatal("a callback without a code should error")
	}
}

func TestOpenRouterLoginExchangeFailureErrors(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusForbidden) // exchange rejected
	}))
	defer srv.Close()
	_, err := OpenRouterLogin(context.Background(), OpenRouterOptions{
		BaseURL:     srv.URL,
		HTTPClient:  srv.Client(),
		OpenBrowser: simulateBrowser(t, "C"),
	})
	if err == nil {
		t.Fatal("a non-2xx exchange should error")
	}
}

func TestOpenRouterLoginEmptyKeyErrors(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"key":""}`)
	}))
	defer srv.Close()
	_, err := OpenRouterLogin(context.Background(), OpenRouterOptions{
		BaseURL:     srv.URL,
		HTTPClient:  srv.Client(),
		OpenBrowser: simulateBrowser(t, "C"),
	})
	if err == nil || !strings.Contains(err.Error(), "empty key") {
		t.Fatalf("empty key should error, got %v", err)
	}
}

func TestOpenRouterLoginBrowserErrorPropagates(t *testing.T) {
	_, err := OpenRouterLogin(context.Background(), OpenRouterOptions{
		BaseURL:     "http://127.0.0.1:1",
		OpenBrowser: func(string) error { return errors.New("no browser") },
	})
	if err == nil {
		t.Fatal("a browser-open failure should propagate")
	}
}

// A CLIENT STALLED MID-HEADER MUST NOT OUTLIVE THE LOGIN (#1028). Same defect
// as MCP's Login: a bare http.Server ended by Shutdown alone, which leaves a
// connection that has sent part of a request header open after the flow ends.
// The stalled client is dialled before the real callback, so Serve has
// accepted it by the time the login can complete; no sleep is involved.
func TestOpenRouterLoginDoesNotLeaveAStalledCallbackClientOpen(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]string{"key": "sk-or-mock-123"})
	}))
	defer srv.Close()

	var stalled net.Conn
	open := func(authURL string) error {
		u, err := url.Parse(authURL)
		if err != nil {
			return err
		}
		cb, err := url.Parse(u.Query().Get("callback_url"))
		if err != nil {
			return err
		}
		stalled, err = net.Dial("tcp", cb.Host)
		if err != nil {
			return err
		}
		if _, err := fmt.Fprintf(stalled, "GET /callback HTTP/1.1\r\nHost: %s\r\nX-Stall:", cb.Host); err != nil {
			return err
		}
		return simulateBrowser(t, "TESTCODE")(authURL)
	}

	if _, err := OpenRouterLogin(context.Background(), OpenRouterOptions{
		BaseURL: srv.URL, HTTPClient: srv.Client(), OpenBrowser: open,
	}); err != nil {
		t.Fatalf("OpenRouterLogin: %v", err)
	}
	if stalled == nil {
		t.Fatal("SETUP INVALID: the stalled client never connected, so this proves nothing")
	}
	defer stalled.Close()

	_ = stalled.SetReadDeadline(time.Now().Add(2 * time.Second))
	var one [1]byte
	_, err := stalled.Read(one[:])
	var netErr net.Error
	if errors.As(err, &netErr) && netErr.Timeout() {
		t.Fatal("the stalled callback client was still connected after OpenRouterLogin returned")
	}
	if err == nil {
		t.Fatal("the stalled callback client received data instead of being closed")
	}
}

func TestOpenRouterLoginRejectsUnboundCallbacks(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body struct{ Code string }
		if json.NewDecoder(r.Body).Decode(&body) != nil || body.Code != "approved" {
			t.Error("exchanged an unverified code")
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		_, _ = io.WriteString(w, `{"key":"fixture"}`)
	}))
	defer srv.Close()

	var previous string
	for range 2 {
		open := func(authURL string) error {
			u, err := url.Parse(authURL)
			if err != nil {
				return err
			}
			q := u.Query()
			state := q.Get("state")
			if state == "" || state == previous || state == q.Get("code_challenge") {
				t.Error("expected a fresh, independent state on the authorization URL")
			}
			previous = state
			cb := q.Get("callback_url")
			for _, invalid := range []url.Values{
				{"code": {"other"}},
				{"state": {"wrong"}, "code": {"other"}},
				{"state": {state, "wrong"}, "code": {"other"}},
				{"state": {state}, "code": {"other", "ambiguous"}},
				{"state": {"wrong"}},
			} {
				resp, err := srv.Client().Get(cb + "?" + invalid.Encode())
				if err != nil {
					return err
				}
				_ = resp.Body.Close()
				if resp.StatusCode != http.StatusBadRequest {
					t.Errorf("invalid callback returned HTTP %d", resp.StatusCode)
				}
			}
			post, err := srv.Client().Post(cb+"?"+url.Values{"state": {state}, "code": {"other"}}.Encode(), "text/plain", nil)
			if err != nil {
				return err
			}
			_ = post.Body.Close()
			if post.StatusCode != http.StatusMethodNotAllowed {
				t.Errorf("unexpected POST callback status %d", post.StatusCode)
			}
			return simulateBrowser(t, "approved")(authURL)
		}
		key, err := OpenRouterLogin(t.Context(), OpenRouterOptions{
			BaseURL: srv.URL, HTTPClient: srv.Client(), OpenBrowser: open, Timeout: 5 * time.Second,
		})
		if err != nil || key != "fixture" {
			t.Fatalf("valid callback after unrelated requests failed: %v", err)
		}
	}
}

func TestOpenRouterExchangeRefusesRedirects(t *testing.T) {
	for _, status := range []int{http.StatusFound, http.StatusTemporaryRedirect, http.StatusPermanentRedirect} {
		t.Run(http.StatusText(status), func(t *testing.T) {
			target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				t.Error("key exchange contacted the redirect target")
				_, _ = io.WriteString(w, `{"key":"unexpected"}`)
			}))
			defer target.Close()
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				http.Redirect(w, r, target.URL+"?sensitive=fixture", status)
			}))
			defer srv.Close()
			client := srv.Client()
			key, err := openRouterExchange(t.Context(), client, srv.URL, "code", "verifier")
			if key != "" || !errors.Is(err, oauth.ErrUnsafeRedirect) {
				t.Error("expected a refused redirect without a key")
			} else if strings.Contains(err.Error(), "fixture") {
				t.Error("redirect error revealed the target query")
			}
			if client.CheckRedirect != nil {
				t.Error("exchange changed the caller's redirect policy")
			}
		})
	}
}
