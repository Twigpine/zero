package openai

import (
	"context"
	"errors"
	"net"
	"net/http"
	"testing"

	"github.com/Twigpine/zero/internal/zeroruntime"
)

type failingTransport struct{ err error }

func (f failingTransport) RoundTrip(*http.Request) (*http.Response, error) { return nil, f.err }

// The run waits out an outage only for requests the provider reports as never
// sent, so the mark has to survive the trip through the event stream.
func TestStreamErrorSaysWhetherTheRequestWasSent(t *testing.T) {
	for name, tc := range map[string]struct {
		err  error
		want bool
	}{
		"no such host": {&net.DNSError{Err: "no such host", Name: "api.example.com", IsNotFound: true}, true},
		"unreachable":  {&net.OpError{Op: "dial", Net: "tcp", Err: &net.DNSError{Err: "server misbehaving", Name: "api.example.com", IsTemporary: true}}, true},
		"reset":        {errors.New("connection reset by peer"), false},
	} {
		options := Options{APIKey: "test", BaseURL: "https://api.example.com", Model: "test-model", HTTPClient: &http.Client{Transport: failingTransport{tc.err}}}
		t.Run("chat completions/"+name, func(t *testing.T) {
			provider, err := New(options)
			if err != nil {
				t.Fatal(err)
			}
			events, err := provider.StreamCompletion(context.Background(), zeroruntime.CompletionRequest{
				Messages: []zeroruntime.Message{{Role: zeroruntime.MessageRoleUser, Content: "hi"}},
			})
			if err != nil {
				t.Fatal(err)
			}
			collected := zeroruntime.CollectStream(context.Background(), events)
			if collected.Error == "" || collected.ErrorNotSent != tc.want {
				t.Fatalf("error = %q, not sent = %v, want %v", collected.Error, collected.ErrorNotSent, tc.want)
			}
		})
		t.Run("responses/"+name, func(t *testing.T) {
			provider, err := NewCodexProvider(CodexOptions{Options: options})
			if err != nil {
				t.Fatal(err)
			}
			events, err := provider.StreamCompletion(context.Background(), zeroruntime.CompletionRequest{
				Messages: []zeroruntime.Message{{Role: zeroruntime.MessageRoleUser, Content: "hi"}},
			})
			if err != nil {
				t.Fatal(err)
			}
			collected := zeroruntime.CollectStream(context.Background(), events)
			if collected.Error == "" || collected.ErrorNotSent != tc.want {
				t.Fatalf("error = %q, not sent = %v, want %v", collected.Error, collected.ErrorNotSent, tc.want)
			}
		})
	}
}
