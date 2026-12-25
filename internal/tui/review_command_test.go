package tui

import (
	"context"
	"slices"
	"strings"
	"testing"

	"github.com/Twigpine/zero/internal/skills"
)

func typedSuggestions(m model, token string) []string {
	var names []string
	for _, suggestion := range m.matchCommandSuggestions(token) {
		names = append(names, suggestion.Name)
	}
	return names
}

func TestReviewCommand(t *testing.T) {
	m := newModel(context.Background(), Options{Cwd: t.TempDir()})
	if names := typedSuggestions(m, "/rev"); !slices.Equal(names, []string{"/review"}) {
		t.Errorf("suggestions: %v", names)
	}
	if !strings.Contains(formatGroupedCommandHelp(), reviewCommandUsage) {
		t.Error("/help does not list /review")
	}
	next := submitInput(t, m, "/review")
	if !transcriptContains(next.transcript, "uncommitted changes") || !transcriptContains(next.transcript, "do not edit files") {
		t.Errorf("no review of the uncommitted changes: %#v", next.transcript)
	}
	next = submitInput(t, m, "/review release/1.2 only the parser")
	if !transcriptContains(next.transcript, "asks for: release/1.2 only the parser") {
		t.Errorf("no review of the target: %#v", next.transcript)
	}
}

func TestReviewWaitsForTheRun(t *testing.T) {
	m := newModel(context.Background(), Options{Cwd: t.TempDir()})
	m.pending = true
	next, _, handled := m.handleReviewCommand("/review main")
	if !handled || !strings.Contains(next.queuedMessage, "asks for: main") {
		t.Errorf("handled %v, queued %q", handled, next.queuedMessage)
	}
}

// People already have a /review of their own, and it must stay the one that runs.
func TestOwnReviewCommandWins(t *testing.T) {
	root := t.TempDir()
	writeUserCommand(t, root, "review.md", "My own checklist.")
	for name, m := range map[string]model{
		"custom command": newModel(context.Background(), Options{Cwd: root}),
		"skill":          newSkillTestModel(t, skills.Skill{Name: "Review", Content: "My own checklist."}),
	} {
		if names := typedSuggestions(m, "/review"); !slices.Equal(names, []string{"/review"}) {
			t.Errorf("%s: suggestions: %v", name, names)
		}
		next := submitInput(t, m, "/review")
		if !transcriptContains(next.transcript, "My own checklist.") || transcriptContains(next.transcript, "uncommitted changes") {
			t.Errorf("%s: %#v", name, next.transcript)
		}
	}
}

func TestEmptyOwnReviewCommandDoesNotStartTheBuiltin(t *testing.T) {
	root := t.TempDir()
	writeUserCommand(t, root, "review.md", "$ARGUMENTS")
	m := newModel(context.Background(), Options{Cwd: root})
	next := submitInput(t, m, "/review")
	if transcriptContains(next.transcript, "uncommitted changes") || !transcriptContains(next.transcript, "unknown command: /review") {
		t.Errorf("%#v", next.transcript)
	}
}
