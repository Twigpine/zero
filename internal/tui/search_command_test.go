package tui

import (
	"context"
	"fmt"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/x/ansi"

	"github.com/Twigpine/zero/internal/sessions"
)

// submitSearch returns the model right after Enter and the search that still
// has to run.
func submitSearch(t *testing.T, m model, query string) (model, tea.Cmd) {
	t.Helper()
	m.input.SetValue("/search " + query)
	updated, cmd := m.Update(testKey(tea.KeyEnter))
	if cmd == nil {
		t.Fatal("the search ran inside Update")
	}
	return updated.(model), cmd
}

func runSearch(t *testing.T, m model, cmd tea.Cmd) model {
	t.Helper()
	if cmd == nil {
		t.Fatal("the search ran inside Update")
	}
	updated, _ := m.Update(execCmd(cmd))
	return updated.(model)
}

func searchTestStore(t *testing.T, contents ...string) *sessions.Store {
	t.Helper()
	store := testSessionStore(t)
	for _, content := range contents {
		session, err := store.Create(sessions.CreateInput{Title: "Stored", Cwd: "repo"})
		if err != nil {
			t.Fatalf("Create returned error: %v", err)
		}
		appendTestEvent(t, store, session.SessionID, sessions.EventMessage, map[string]any{"role": "assistant", "content": content})
	}
	return store
}

func TestSearchCommandShowsThatItIsSearching(t *testing.T) {
	m := newModel(context.Background(), Options{SessionStore: searchTestStore(t, "needle appears here"), AltScreen: true})
	updated, _ := m.Update(tea.WindowSizeMsg{Width: 120, Height: 40})

	waiting, search := submitSearch(t, updated.(model), "needle")
	if view := viewString(waiting.View()); !strings.Contains(view, `Searching local sessions for "needle"`) || strings.Contains(view, "Found 1") {
		t.Fatalf("expected only the searching row before the search ran, got %q", view)
	}

	done := runSearch(t, waiting, search)
	if view := viewString(done.View()); !strings.Contains(view, "needle appears here") || strings.Contains(view, "Searching local sessions") {
		t.Fatalf("expected the result in place of the searching row, got %q", view)
	}
	if len(done.transcript) != len(waiting.transcript) {
		t.Fatalf("expected the result to replace the searching row, got %d rows after %d", len(done.transcript), len(waiting.transcript))
	}
	if !transcriptContains(waiting.transcript, "Searching local sessions") {
		t.Fatal("the result changed rows that a compaction may still read")
	}
}

// printedText runs a command and returns the text of all its messages.
func printedText(cmd tea.Cmd) string {
	if cmd == nil {
		return ""
	}
	msg := cmd()
	// Bubble Tea has no exported type for commands that run one after another.
	commands := reflect.ValueOf(msg)
	if commands.Kind() != reflect.Slice {
		return fmt.Sprintf("%+v", msg)
	}
	var text strings.Builder
	for _, command := range commands.Seq2() {
		text.WriteString(printedText(command.Interface().(tea.Cmd)))
	}
	return text.String()
}

// Without the alternate screen a finished row is printed above the live view, and
// what is printed there cannot be replaced.
func TestSearchPrintsItsResultWithoutTheAlternateScreen(t *testing.T) {
	m := sizedTestModel(120)
	m.sessionStore = searchTestStore(t, "alpha appears here", "beta appears here")
	m, first := submitSearch(t, m, "alpha")
	m, second := submitSearch(t, m, "beta")

	var printed string
	for _, search := range []tea.Cmd{second, first} {
		if printed != "" || m.printInFlight || len(m.flushQueue) > 0 {
			t.Fatalf("a row was printed before its search ended: %q %q", printed, m.flushQueue)
		}
		if view := viewString(m.View()); !strings.Contains(view, "Searching local sessions") {
			t.Fatalf("expected the searching row in the live view, got %q", view)
		}
		updated, print := m.Update(execCmd(search))
		m, printed = updated.(model), printedText(print)
	}
	alpha, beta := strings.Index(printed, "alpha appears here"), strings.Index(printed, "beta appears here")
	if alpha < 0 || beta < alpha || strings.Contains(printed, "Searching local sessions") {
		t.Fatalf("expected both results in the order of the searches, got %q", printed)
	}
	if view := viewString(m.View()); strings.Contains(view, "appears here") {
		t.Fatalf("the printed results are still in the live view: %q", view)
	}
}

func TestSearchCommandsKeepTheirOwnResults(t *testing.T) {
	m := newModel(context.Background(), Options{SessionStore: searchTestStore(t, "alpha appears here", "beta appears here")})
	m, first := submitSearch(t, m, "alpha")
	m, second := submitSearch(t, m, "beta")

	// Both build the missing search indexes at the same time.
	var results [2]tea.Msg
	var running sync.WaitGroup
	for index, search := range []tea.Cmd{first, second} {
		running.Go(func() { results[index] = execCmd(search) })
	}
	running.Wait()

	for _, result := range []tea.Msg{results[1], results[0]} {
		updated, _ := m.Update(result)
		m = updated.(model)
	}
	rows := m.transcript[len(m.transcript)-2:]
	if !strings.Contains(rows[0].text, "alpha appears here") || !strings.Contains(rows[1].text, "beta appears here") {
		t.Fatalf("expected each result in the row of its search, got %q and %q", rows[0].text, rows[1].text)
	}
}

func TestSearchResultIsDroppedWithItsRow(t *testing.T) {
	store := searchTestStore(t, "needle appears here")
	other, err := store.Latest()
	if err != nil || other == nil {
		t.Fatalf("Latest returned %v, %v", other, err)
	}
	for _, command := range []string{"/clear", "/new", "/resume " + other.SessionID} {
		t.Run(command, func(t *testing.T) {
			m, search := submitSearch(t, newModel(context.Background(), Options{SessionStore: store}), "needle")
			m.input.SetValue(command)
			updated, _ := m.Update(testKey(tea.KeyEnter))
			m = updated.(model)
			before := transcriptText(m.transcript)
			if strings.Contains(before, "Searching local sessions") {
				t.Fatalf("expected %s to remove the searching row, got %q", command, before)
			}
			if after := transcriptText(runSearch(t, m, search).transcript); after != before {
				t.Fatalf("expected the late result to be dropped, got %q", after)
			}
		})
	}
}

func TestSearchResultStaysInItsBTWConversation(t *testing.T) {
	m, mainSearch := submitSearch(t, newBTWTestModel(t), "mainquery")
	side, _ := m.handleBTWCommand("")

	side = runSearch(t, side, mainSearch)
	if transcriptContains(side.transcript, "mainquery") {
		t.Fatalf("the result of the main session reached the side conversation: %q", transcriptText(side.transcript))
	}
	side, lateSearch := submitSearch(t, side, "latequery")
	side, sideSearch := submitSearch(t, side, "sidequery")
	side = runSearch(t, side, sideSearch)
	if !transcriptContains(side.transcript, `matched "sidequery"`) {
		t.Fatalf("missing the result in the side conversation: %q", transcriptText(side.transcript))
	}

	m, _ = side.leaveBTW()
	if !transcriptContains(m.transcript, `matched "mainquery"`) {
		t.Fatalf("missing the result that arrived during the side conversation: %q", transcriptText(m.transcript))
	}
	// Both are the second search that their model started.
	m, nextSearch := submitSearch(t, m, "nextquery")
	m = runSearch(t, m, lateSearch)
	if transcriptContains(m.transcript, "latequery") {
		t.Fatalf("the result of the side conversation reached the main session: %q", transcriptText(m.transcript))
	}
	if m = runSearch(t, m, nextSearch); !transcriptContains(m.transcript, `matched "nextquery"`) {
		t.Fatalf("missing the result of the next search: %q", transcriptText(m.transcript))
	}
}

func TestCompactionThatRecordsNothingKeepsTheSearchRow(t *testing.T) {
	for _, order := range []struct {
		name       string
		resultLast bool
	}{{"result first", false}, {"result last", true}} {
		t.Run(order.name, func(t *testing.T) {
			m := newModel(context.Background(), Options{SessionStore: searchTestStore(t, "needle appears here")})
			m, err := m.ensureActiveSession("short session")
			if err != nil {
				t.Fatal(err)
			}
			m, search := submitSearch(t, m, "needle")
			m.input.SetValue("/compact")
			updated, compact := m.Update(testKey(tea.KeyEnter))
			results := []tea.Msg{execCmd(search), execCmd(compact)}
			if order.resultLast {
				slices.Reverse(results)
			}
			for _, result := range results {
				updated, _ = updated.(model).Update(result)
			}
			m = updated.(model)
			if m.lastCompactResult == nil || m.lastCompactResult.Compacted {
				t.Fatalf("expected a compaction without changes, got %#v", m.lastCompactResult)
			}
			if text := transcriptText(m.transcript); !strings.Contains(text, "needle appears here") || strings.Contains(text, "Searching local sessions") {
				t.Fatalf("expected the search result to stay, got %q", text)
			}
		})
	}
}

// searchBetweenAnswers returns a waiting search with 100 lines above it and 100
// lines below it. Its result has more lines than the searching row.
func searchBetweenAnswers(t *testing.T) (model, tea.Cmd) {
	t.Helper()
	store := searchTestStore(t, "needle 1", "needle 2", "needle 3", "needle 4", "needle 5")
	updated, _ := newModel(context.Background(), Options{SessionStore: store, AltScreen: true}).Update(tea.WindowSizeMsg{Width: 120, Height: 30})
	m := updated.(model)
	m.transcript = appendTranscriptRow(m.transcript, transcriptRow{kind: rowSystem, text: strings.ReplaceAll(numberedLines(100), "line", "above")})
	m, search := submitSearch(t, m, "needle")
	m.transcript = appendTranscriptRow(m.transcript, transcriptRow{kind: rowSystem, text: strings.ReplaceAll(numberedLines(100), "line", "below")})
	return m, search
}

// scrollUpTo turns the wheel until the text is on the screen and returns its
// screen line.
func scrollUpTo(t *testing.T, m model, text string) (model, int) {
	t.Helper()
	for range 100 {
		for y, line := range viewLines(viewString(m.View())) {
			if strings.Contains(line, text) {
				return m, y
			}
		}
		updated, _ := m.Update(testMouseWheel(tea.MouseWheelUp, 0, 5))
		m = updated.(model)
	}
	t.Fatalf("%q is not in the transcript", text)
	return m, 0
}

func TestSearchResultDoesNotMoveTheTextBeingRead(t *testing.T) {
	for _, test := range []struct{ name, read string }{
		{"search above the screen", "below-050"},
		{"search on the screen", "above-098"},
		{"search below the screen", "above-050"},
	} {
		t.Run(test.name, func(t *testing.T) {
			m, search := searchBetweenAnswers(t)
			m, line := scrollUpTo(t, m, test.read)
			m = runSearch(t, m, search)
			if !transcriptContains(m.transcript, "Found 5") {
				t.Fatalf("missing the result: %q", transcriptText(m.transcript))
			}
			if got := viewLines(ansi.Strip(viewString(m.View())))[line]; !strings.Contains(got, test.read) {
				t.Fatalf("the screen line with %s now shows %q", test.read, got)
			}
		})
	}
}

func TestSearchResultKeepsTheSelection(t *testing.T) {
	for _, test := range []struct{ name, first, last string }{
		{"below the search", "below-050", "below-052"},
		{"above the search", "above-050", "above-052"},
		{"around the search", "above-099", "below-002"},
	} {
		t.Run(test.name, func(t *testing.T) {
			m, search := searchBetweenAnswers(t)
			m, top := scrollUpTo(t, m, test.first)
			_, bottom := scrollUpTo(t, m, test.last)
			updated, _ := m.Update(testMouseClick(tea.MouseLeft, 0, top))
			updated, _ = updated.(model).Update(testMouseMotion(tea.MouseLeft, 100, bottom))
			m = updated.(model)
			m.hover = hoverTarget{kind: hoverTranscript, bodyY: 150}

			m = runSearch(t, m, search)
			lines := strings.Split(m.selectedTranscriptText(), "\n")
			if first, last := lines[0], lines[len(lines)-1]; !strings.Contains(first, test.first) || !strings.Contains(last, test.last) {
				t.Fatalf("the selection from %s to %s now goes from %q to %q", test.first, test.last, first, last)
			}
			if m.hover.kind != hoverNone {
				t.Fatal("the hover highlight stayed on a line that has another text now")
			}
		})
	}
}
