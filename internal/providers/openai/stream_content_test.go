package openai

import (
	"net/http"
	"reflect"
	"strings"
	"testing"

	"github.com/Twigpine/zero/internal/zeroruntime"
)

// Mistral's reasoning models stream content as a list of chunks while they think, as
// one list with the last thought and the first text when they change over, and as a
// plain string after that.
func TestStreamCompletionReadsContentChunks(t *testing.T) {
	t.Parallel()
	thinking := func(text string) string {
		return `{"type":"thinking","thinking":[{"type":"text","text":"` + text + `"}],"closed":false}`
	}
	for name, tc := range map[string]struct {
		contents []string
		want     []zeroruntime.StreamEvent
	}{
		"thinking, change-over, answer": {
			contents: []string{`""`, `[` + thinking("Let me ") + `]`, `[` + thinking("see.") + `,{"type":"text","text":"It "}]`, `"is 4."`},
			want: []zeroruntime.StreamEvent{
				{Type: zeroruntime.StreamEventReasoning, Content: "Let me "},
				{Type: zeroruntime.StreamEventReasoning, Content: "see."},
				{Type: zeroruntime.StreamEventText, Content: "It "},
				{Type: zeroruntime.StreamEventText, Content: "is 4."},
			},
		},
		"thinking as a string": {
			contents: []string{`[{"type":"thinking","thinking":"hm"}]`},
			want:     []zeroruntime.StreamEvent{{Type: zeroruntime.StreamEventReasoning, Content: "hm"}},
		},
		"other chunks and null": {
			contents: []string{`null`, `[]`, `[{"type":"reference","reference_ids":[1]},{"type":"new","text":{},"thinking":{}},{"type":"text","text":"ok"}]`},
			want:     []zeroruntime.StreamEvent{{Type: zeroruntime.StreamEventText, Content: "ok"}},
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			provider := newTestProvider(t, func(w http.ResponseWriter, r *http.Request) {
				for _, content := range tc.contents {
					writeSSE(w, `{"choices":[{"index":0,"delta":{"content":`+content+`}}]}`)
				}
				writeSSE(w, `{"choices":[{"index":0,"delta":{"content":""},"finish_reason":"stop"}]}`)
				writeSSE(w, `[DONE]`)
			})
			want := append(tc.want, zeroruntime.StreamEvent{Type: zeroruntime.StreamEventDone})
			if events := collectProviderEvents(t, provider); !reflect.DeepEqual(events, want) {
				t.Fatalf("events = %+v\nwant %+v", events, want)
			}
		})
	}
}

func TestStreamCompletionStillRejectsContentOfAnotherType(t *testing.T) {
	t.Parallel()
	provider := newTestProvider(t, func(w http.ResponseWriter, r *http.Request) {
		writeSSE(w, `{"choices":[{"delta":{"content":5}}]}`)
	})
	events := collectProviderEvents(t, provider)
	if len(events) != 1 || events[0].Type != zeroruntime.StreamEventError || !strings.Contains(events[0].Error, "malformed JSON") {
		t.Fatalf("events = %+v, want one malformed JSON error", events)
	}
}
