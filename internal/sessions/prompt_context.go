package sessions

import (
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"unicode/utf8"
)

const (
	maxPromptContextEvents = 80
	// maxContextLineBytes is how much of an event fits on its one-line form.
	maxContextLineBytes = 500
	// promptContextBytes bounds the whole block. It is what 80 full lines came to
	// when every event was cut to one line, so a long session costs no more than
	// it did; a shorter one spends the room on whole messages.
	promptContextBytes = maxPromptContextEvents * maxContextLineBytes
	// maxContextMessageBytes keeps one pasted file from using all of it.
	maxContextMessageBytes = 16_000
	// minContextMessageBytes is the least room worth giving to a cut message.
	minContextMessageBytes = 1_000
	// minContextTokens is the room that the headings and one line need. With less,
	// contextLeftOut stands for the whole conversation.
	minContextTokens = 200
	contextLeftOut   = "[The earlier conversation is left out here, because it does not fit beside this request.]"
)

// promptContextLines renders the events a continued session starts from. Every
// event gets one line, and when they do not all fit, one line says how many
// earlier ones are missing. The room that is left goes to the full text of
// messages that do not fit on theirs: the /compact summary first, because it
// stands for everything before it, then the user's messages, then the
// assistant's, newest first.
//
// Messages get no more than a quarter of the model's window. A token is about
// four bytes, so that is one byte for each token of the window.
func promptContextLines(events []Event, contextWindow int) []string {
	room := promptContextBytes
	if contextWindow > 0 {
		room = min(room, contextWindow)
	}
	newest := -1
	if index := newestSummary(events); index >= 0 {
		newest = events[index].Sequence
	}
	if eventsContainImportedContext(events) {
		room -= len(importedLabelLine) // whichever events stay, there is room to label them
	}
	events, leftOut := promptContextEvents(events, room)
	lines := make([]string, len(events))
	for i, event := range events {
		lines[i] = contextLine(event)
		room -= len(lines[i])
	}
	for _, wanted := range []string{contextSummary, contextUser, contextAssistant} {
		for i := len(events) - 1; i >= 0; i-- {
			kind, header, text := fullContextText(events[i])
			if kind == contextSummary && events[i].Sequence != newest {
				kind = contextAssistant // an older one must not take the newest one's room
			}
			if kind != wanted {
				continue
			}
			limit := min(maxContextMessageBytes, room+len(lines[i])-len(header))
			if len(text) > limit && limit < minContextMessageBytes {
				continue
			}
			full := header + clipMiddle(text, limit)
			room += len(lines[i]) - len(full)
			lines[i] = full
		}
	}
	if leftOut > 0 {
		// After the summary, so that the unchanged beginning includes it.
		at := 0
		if events[0].Type == EventCompaction {
			at = 1
		}
		lines = slices.Insert(lines, at, fmt.Sprintf("- [%d earlier events are left out here, so this is not the whole conversation]", leftOut))
	}
	if importedContextLabel(events) != "" {
		lines = slices.Insert(lines, 0, importedLabelLine)
	}
	return lines
}

// importedLabelLine is the line that importedContextLabel asks for.
var importedLabelLine = "- " + ImportedBoundaryText("")

// newestSummary returns the index of the summary that stands for everything
// before it, or -1. A compacted session is read with its newest summary first,
// see RehydrateEvents, and an older one can follow among the events that were
// recent when the newest was written. In a raw log the newest is the last one.
func newestSummary(events []Event) int {
	newest := -1
	for index, event := range events {
		if event.Type != EventCompaction {
			continue
		}
		if _, err := decodeCompactionPayload(event); err != nil {
			continue
		}
		if index == 0 {
			return 0
		}
		newest = index
	}
	return newest
}

// summarySize is how much of room to set aside for a summary: its whole text, up
// to what one message may take and up to half of the room.
func summarySize(event Event, room int) int {
	_, header, text := fullContextText(event)
	if text == "" {
		return len(contextLine(event))
	}
	return len(header) + min(len(text), maxContextMessageBytes, room/2)
}

const (
	contextSummary   = "summary"
	contextUser      = "user"
	contextAssistant = "assistant"
)

func contextLine(event Event) string {
	payload := any(event.Payload)
	if event.Type == EventMessage {
		payload = messageContextPayload(event.Payload)
	}
	return fmt.Sprintf("- #%d %s: %s", event.Sequence, event.Type, summarizePayload(payload))
}

// fullContextText returns the text of a message or summary that its one-line form
// cuts or flattens, and a header that says whose it is. kind is empty for
// anything else.
//
// The text is indented under its header. A message can quote the headings of this
// block, and only a line that starts in the first column is one.
func fullContextText(event Event) (kind, header, text string) {
	var payload map[string]any
	if json.Unmarshal(event.Payload, &payload) != nil {
		return "", "", ""
	}
	switch event.Type {
	case EventCompaction:
		kind = contextSummary
		text, _ = payload["summary"].(string)
		header = fmt.Sprintf("- #%d %s:", event.Sequence, event.Type)
	case EventMessage:
		kind, _ = payload["role"].(string)
		if kind != contextUser && kind != contextAssistant {
			return "", "", ""
		}
		if message, ok := messageContextPayload(event.Payload).(map[string]any); ok {
			payload = message
		}
		text, _ = payload["content"].(string)
		// Whatever else the payload says stays with the message, such as that it
		// came from another session.
		delete(payload, "content")
		header = fmt.Sprintf("- #%d %s (%s):", event.Sequence, event.Type, summarizePayload(payload))
	}
	text = strings.TrimSpace(strings.NewReplacer("\r\n", "\n", "\r", "\n").Replace(text))
	if len(text) <= maxContextLineBytes && !strings.Contains(text, "\n") {
		return "", "", ""
	}
	return kind, header, "\n  " + strings.ReplaceAll(text, "\n", "\n  ")
}

// clipMiddle shortens text to about limit bytes by cutting the middle, since
// both the start and the end of a message tend to matter.
func clipMiddle(text string, limit int) string {
	if len(text) <= limit {
		return text
	}
	head := truncateUTF8(text, limit/2)
	tail := len(text) - (limit - limit/2)
	for tail < len(text) && !utf8.RuneStart(text[tail]) {
		tail++
	}
	return fmt.Sprintf("%s\n  [... %d bytes left out ...]\n  %s", head, tail-len(head), text[tail:])
}
