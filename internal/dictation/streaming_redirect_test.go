package dictation

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

// A handshake answered with a redirect must not take the key to another server.
func TestStreamingDoesNotFollowARedirectToAnotherServer(t *testing.T) {
	reached := make(chan string, 4)
	other := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		reached <- r.Header.Get("Authorization")
		w.WriteHeader(http.StatusBadRequest)
	}))
	defer other.Close()
	server := httptest.NewServer(http.RedirectHandler(other.URL, http.StatusTemporaryRedirect))
	defer server.Close()

	openAI, err := NewOpenAIRealtimeTranscriber(OpenAIRealtimeConfig{APIKey: "sk-test", BaseURL: server.URL})
	if err != nil {
		t.Fatal(err)
	}
	deepgram, err := NewDeepgramTranscriber(DeepgramConfig{APIKey: "dg-test", BaseURL: server.URL})
	if err != nil {
		t.Fatal(err)
	}
	for name, transcriber := range map[string]Transcriber{"openai": openAI, "deepgram": deepgram} {
		t.Run(name, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			if _, err := transcriber.StreamTranscribe(ctx, make(chan []byte), nil); err == nil || ctx.Err() != nil {
				t.Errorf("error = %v, want the refused handshake", err)
			}
			select {
			case key := <-reached:
				t.Errorf("the other server was reached, with Authorization %q", key)
			default:
			}
		})
	}
}
