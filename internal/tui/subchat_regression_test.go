package tui

import (
	"fmt"
	"regexp"
	"strings"
	"testing"

	tea "charm.land/bubbletea/v2"

	"github.com/Twigpine/zero/internal/sessions"
	"github.com/Twigpine/zero/internal/tools"
)

// The subchat drill-in (viewing a subagent/swarm child session) swaps the
// on-screen transcript to m.subchat.childRows. These tests guard that mouse
// selection resolves against those child rows, plans are never pinned above the
// composer, and selection extends across wheel scrolling.

func TestFooterDoesNotPinPlanDuringSubchat(t *testing.T) {
	m := runningPlanModel(t, 3)
	m.altScreen = true
	m.height = 30
	width := m.chatColumnWidth()

	withoutSubchat := m.footerView(width)
	if strings.Contains(withoutSubchat, "Step number 1 here") {
		t.Fatalf("plan must render in the transcript rather than footer, got:\n%s", withoutSubchat)
	}

	m.subchat.active = true
	m.subchat.childSessionID = "child-1"
	withSubchat := m.footerView(width)
	if strings.Contains(withSubchat, "Step number 1 here") {
		t.Fatalf("plan must not appear in a child-session footer, got:\n%s", withSubchat)
	}
}

func TestTranscriptSelectionInSubchatUsesChildSessionRows(t *testing.T) {
	m := mouseTestModel()
	m.mouseCapture = true
	// Parent transcript has DIFFERENT text than the child session: if selection
	// hit-tests against the wrong (parent) rows, this proves it by either matching
	// nothing or matching the wrong text.
	m.transcript = appendRow(m.transcript, rowUser, "parent transcript text")
	m.subchat.active = true
	m.subchat.childSessionID = "child-1"
	m.subchat.childRows = appendRow(nil, rowUser, "hello world")

	textY := topmostVisibleTranscriptMouseY(t, m)
	updated, _ := m.Update(testMouseClick(tea.MouseLeft, 3, textY))
	m = updated.(model)
	updated, _ = m.Update(testMouseMotion(tea.MouseLeft, 8, textY))
	m = updated.(model)

	if got := m.selectedTranscriptText(); got != "hello" {
		t.Fatalf("selectedTranscriptText() in subchat = %q, want hello (from the CHILD session's rows)", got)
	}
}

func TestTranscriptSelectionExtendsAcrossWheelScroll(t *testing.T) {
	m := mouseTestModel()
	m.mouseCapture = true
	// Enough rows that the transcript overflows the viewport, so a wheel-scroll is
	// a real (non-clamped) scroll. chatScrollOffset=0 anchors to the BOTTOM (newest
	// content, see transcriptViewport.window: start = totalLines-height-offset), so
	// with overflow content the topmost VISIBLE line is not the transcript's first
	// line — topmostVisibleTranscriptMouseY (window-aware) finds it correctly.
	for i := 0; i < 80; i++ {
		m.transcript = appendRow(m.transcript, rowUser, "line content")
	}
	textY := topmostVisibleTranscriptMouseY(t, m)

	updated, _ := m.Update(testMouseClick(tea.MouseLeft, 0, textY))
	m = updated.(model)
	if !m.transcriptSelection.active {
		t.Fatal("selection should be active after a left click on transcript text")
	}
	cursorBefore := m.transcriptSelection.cursor.bodyY
	scrollBefore := m.chatScrollOffset

	// Wheel UP reveals OLDER content above (offset increases -> window.start
	// decreases): re-evaluating the SAME on-screen Y afterward must land on an
	// EARLIER (smaller bodyY) line now that the viewport has shifted, extending the
	// selection upward instead of leaving the cursor pinned to the pre-scroll line.
	updated, _ = m.Update(testMouseWheel(tea.MouseWheelUp, 0, textY))
	m = updated.(model)

	if m.chatScrollOffset == scrollBefore {
		t.Fatal("sanity check failed: wheel-up should have scrolled (80 rows overflow a 30-row terminal)")
	}
	if !m.transcriptSelection.active {
		t.Fatal("selection must survive a wheel-scroll, not be cleared")
	}
	if m.transcriptSelection.cursor.bodyY >= cursorBefore {
		t.Fatalf("selection cursor bodyY = %d, want < %d (it must extend to follow the scroll, not freeze)", m.transcriptSelection.cursor.bodyY, cursorBefore)
	}
}

// topmostVisibleTranscriptMouseY returns the on-screen Y of the topmost currently
// VISIBLE selectable text line — window-aware (unlike firstTranscriptTextMouseY,
// which walks the full unwindowed layout and only lands on-screen when everything
// fits in one viewport). It resolves against transcriptHitTestSource, the same
// subchat-aware source transcriptLineAtMouse uses, so it works for both the parent
// transcript and a subchat child session.
func topmostVisibleTranscriptMouseY(t *testing.T, m model) int {
	t.Helper()
	header, items, width := m.transcriptHitTestSource()
	frame := m.scrollableTranscriptFrame(header, m.footerView(width))
	metrics := measureTranscriptBodyItems(items, m.transcriptBodyHeights)
	window := transcriptViewportForLayout(metrics, frame, m.chatScrollOffset).window()
	layout := layoutVisibleTranscriptBodyItems(items, metrics, window)
	for _, line := range layout.selectable {
		if line.text != "" && !line.toggle {
			return frame.bodyRect.y + (line.bodyY - window.start)
		}
	}
	t.Fatalf("no selectable visible transcript text line found: %#v", layout.selectable)
	return 0
}

// subchatTestModel shows a specialist card with mainRows messages above and
// below it. The session behind the card has 60 messages and a command result.
func subchatTestModel(t *testing.T, mainRows int) model {
	t.Helper()
	const childID = "child-sess-1"
	m := specialistClickTestModel(t, childID)
	card := m.transcript[len(m.transcript)-1]
	m.transcript = nil
	for i := 0; i < mainRows; i++ {
		m.transcript = appendRow(m.transcript, rowUser, fmt.Sprintf("main-%03d", i))
	}
	m.transcript = append(m.transcript, card)
	for i := mainRows; i < 2*mainRows; i++ {
		m.transcript = appendRow(m.transcript, rowUser, fmt.Sprintf("main-%03d", i))
	}
	events := make([]sessions.AppendEventInput, 0, 61)
	for i := 0; i < 60; i++ {
		events = append(events, sessions.AppendEventInput{Type: sessions.EventMessage, Payload: map[string]any{"role": "user", "content": fmt.Sprintf("child-%03d", i)}})
	}
	events = append(events, sessions.AppendEventInput{Type: sessions.EventToolResult, Payload: map[string]any{"toolCallId": "call", "name": "bash", "status": "ok", "output": numberedLines(cardBodyMaxLines + 5)}})
	if _, err := m.sessionStore.AppendEvents(childID, events); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 5 && !strings.Contains(plainRender(t, m.View()), "fix tests"); i++ {
		m = sendToModel(m, testKey(tea.KeyPgUp))
	}
	return m
}

func sendToModel(m model, msgs ...tea.Msg) model {
	for _, msg := range msgs {
		next, _ := m.Update(msg)
		m = next.(model)
	}
	return m
}

// clickLine clicks the first line on screen that match accepts.
func clickLine(t *testing.T, m model, match func(transcriptSelectableLine) bool) model {
	t.Helper()
	frame, window, layout := m.transcriptHitTestLayout()
	for _, line := range layout.selectable {
		if match(line) {
			return sendToModel(m, testMouseClick(tea.MouseLeft, line.textStart, frame.bodyRect.y+line.bodyY-window.start))
		}
	}
	t.Fatalf("no such line on screen:\n%s", plainRender(t, m.View()))
	return m
}

func openSubchat(t *testing.T, m model) model {
	t.Helper()
	m = clickLine(t, m, func(line transcriptSelectableLine) bool { return line.specialistCard })
	if !m.subchat.active {
		t.Fatal("the click did not open the session of the specialist")
	}
	return m
}

// messagesOnScreen names the first and the last numbered message in the view.
func messagesOnScreen(t *testing.T, m model) string {
	t.Helper()
	found := regexp.MustCompile(`(main|child)-\d{3}`).FindAllString(plainRender(t, m.View()), -1)
	if len(found) == 0 {
		t.Fatalf("no message on screen:\n%s", plainRender(t, m.View()))
	}
	return found[0] + " to " + found[len(found)-1]
}

func TestSubchatScrollsToItsFirstMessage(t *testing.T) {
	for name, msg := range map[string]tea.Msg{
		"page up": testKey(tea.KeyPgUp),
		"wheel":   testMouseWheel(tea.MouseWheelUp, 2, 5),
	} {
		m := openSubchat(t, subchatTestModel(t, 0))
		if got := messagesOnScreen(t, m); !strings.HasSuffix(got, "child-059") {
			t.Fatalf("%s: the session opens at %s, want its end", name, got)
		}
		for i := 0; i < 40; i++ {
			m = sendToModel(m, msg)
		}
		if got := messagesOnScreen(t, m); !strings.HasPrefix(got, "child-000") {
			t.Errorf("%s: the first message cannot be reached, on screen: %s", name, got)
		}
	}
}

func TestSubchatAndMainChatKeepTheirPositions(t *testing.T) {
	m := subchatTestModel(t, 30)
	mainBefore := messagesOnScreen(t, m)
	m = sendToModel(openSubchat(t, m), testKey(tea.KeyPgUp))
	childBefore := messagesOnScreen(t, m)

	for i := 60; i < 75; i++ {
		m.transcript = appendRow(m.transcript, rowUser, fmt.Sprintf("main-%03d", i))
	}
	m = sendToModel(m, nil)
	if got := messagesOnScreen(t, m); got != childBefore {
		t.Errorf("new rows in the main chat moved the open session from %s to %s", childBefore, got)
	}

	m = sendToModel(m, testKey(tea.KeyEsc))
	if got := messagesOnScreen(t, m); got != mainBefore {
		t.Errorf("after closing the session the main chat shows %s, want %s", got, mainBefore)
	}
}

func TestSubmissionInSubchatMovesTheMainChatToItsEnd(t *testing.T) {
	for _, input := range []string{"run the tests", "/turns"} {
		m := openSubchat(t, subchatTestModel(t, 30))
		m = sendToModel(m, testKeyText(input), testKey(tea.KeyEnter))
		for i := 60; i < 75; i++ {
			m.transcript = appendRow(m.transcript, rowUser, fmt.Sprintf("main-%03d", i))
		}
		m = sendToModel(m, nil, testKey(tea.KeyEsc))
		if got := messagesOnScreen(t, m); !strings.HasSuffix(got, "main-074") {
			t.Errorf("%s: after closing the session the main chat shows %s, want its end", input, got)
		}
	}
}

func TestDetailedTranscriptAndSubchatKeepTheirPositions(t *testing.T) {
	for _, mainRows := range []int{3, 30} {
		m := subchatTestModel(t, mainRows)
		mainBefore := messagesOnScreen(t, m)
		_, lastMain, _ := strings.Cut(mainBefore, " to ")
		m = sendToModel(openSubchat(t, m), testKey(tea.KeyPgUp), testKey(tea.KeyPgUp), testKey(tea.KeyPgUp))
		childBefore := messagesOnScreen(t, m)

		m = sendToModel(m, testKeyCtrl('o'))
		if got := messagesOnScreen(t, m); !strings.HasSuffix(got, lastMain) {
			t.Fatalf("%d rows: the detailed view shows %s, want the place of the main chat up to %s", 2*mainRows, got, lastMain)
		}
		other := sendToModel(openSubchat(t, m), testKeyCtrl('o'))
		if got := messagesOnScreen(t, other); !strings.HasSuffix(got, "child-059") {
			t.Errorf("%d rows: a session opened from the detailed view shows %s, want its end", 2*mainRows, got)
		}
		m = sendToModel(m, testKeyCtrl('o'))
		if got := messagesOnScreen(t, m); got != childBefore {
			t.Errorf("%d rows: after the detailed view the session shows %s, want %s", 2*mainRows, got, childBefore)
		}
		m = sendToModel(m, testKey(tea.KeyEsc))
		if got := messagesOnScreen(t, m); got != mainBefore {
			t.Errorf("%d rows: after closing the session the main chat shows %s, want %s", 2*mainRows, got, mainBefore)
		}
	}
}

func TestDetailedTranscriptEndsAtTheSameLine(t *testing.T) {
	// Every fifth row is a command result that is longer than its card, so the
	// detailed view has more lines above and below the line that is read.
	long := transcriptRow{kind: rowToolResult, tool: "bash", id: "call", status: tools.StatusOK, detail: numberedLines(cardBodyMaxLines + 20)}
	lastMessage := func(m model) string {
		_, last, _ := strings.Cut(messagesOnScreen(t, m), " to ")
		return last
	}
	m := subchatTestModel(t, 30)
	rows := m.transcript
	m.transcript = nil
	for i, row := range rows {
		m.transcript = append(m.transcript, row)
		if i%5 == 2 {
			card := long
			card.id = fmt.Sprintf("call-%d", i)
			m.transcript = append(m.transcript, card)
		}
	}
	m.chatScrollOffset, m.chatBodyLines = 0, 0
	for i := 0; i < 10 && !strings.Contains(plainRender(t, m.View()), "fix tests"); i++ {
		m = sendToModel(m, testKey(tea.KeyPgUp))
	}
	mainBefore := messagesOnScreen(t, m)
	want := lastMessage(m)

	detailed := sendToModel(m, testKeyCtrl('o'))
	if got := lastMessage(detailed); got != want {
		t.Errorf("the detailed view ends at %s, want %s", got, want)
	}
	for name, key := range map[string]tea.KeyMsg{"Ctrl+O": testKeyCtrl('o'), "Esc": testKey(tea.KeyEsc)} {
		if got := messagesOnScreen(t, sendToModel(detailed, key)); got != mainBefore {
			t.Errorf("after %s in the detailed view the main chat shows %s, want %s", name, got, mainBefore)
		}
	}

	session := openSubchat(t, m)
	sessionBefore := messagesOnScreen(t, session)
	for i := 60; i < 75; i++ {
		session.transcript = appendRow(session.transcript, rowUser, fmt.Sprintf("main-%03d", i))
	}
	session = sendToModel(session, nil, testKeyCtrl('o'))
	if got := lastMessage(session); got != want {
		t.Errorf("over an open session the detailed view ends at %s, want %s", got, want)
	}
	if scrolled := sendToModel(session, testKey(tea.KeyUp)); !scrolled.subchat.active || !scrolled.transcriptDetailed {
		t.Error("the up arrow in the detailed view closed the session behind it")
	}
	for name, key := range map[string]tea.KeyMsg{"Ctrl+O": testKeyCtrl('o'), "Esc": testKey(tea.KeyEsc)} {
		if got := messagesOnScreen(t, sendToModel(session, key)); got != sessionBefore {
			t.Errorf("after %s in the detailed view the session shows %s, want %s", name, got, sessionBefore)
		}
	}
	session = sendToModel(session, testKey(tea.KeyEsc), testKey(tea.KeyEsc))
	if got := messagesOnScreen(t, session); got != mainBefore {
		t.Errorf("after closing the session the main chat shows %s, want %s", got, mainBefore)
	}
}

func TestMainChatKeepsItsPositionWhenTheWidthChangesInSubchat(t *testing.T) {
	m := subchatTestModel(t, 0)
	card := m.transcript[0]
	m.transcript = nil
	for i := 0; i < 60; i++ {
		m.transcript = appendRow(m.transcript, rowUser, fmt.Sprintf("main-%03d", i)+strings.Repeat(" word", 30))
	}
	m.transcript = append(m.transcript, card)
	m = sendToModel(m, testKeyShift(tea.KeyUp))
	before := messagesOnScreen(t, m)
	m = openSubchat(t, m)
	narrow, back := tea.WindowSizeMsg{Width: 50, Height: m.height}, tea.WindowSizeMsg{Width: m.width, Height: m.height}

	if got := messagesOnScreen(t, sendToModel(m, narrow, testKey(tea.KeyEsc))); !strings.HasSuffix(got, "main-059") {
		t.Errorf("after closing the narrow session the main chat shows %s, want its end", got)
	}

	// The saved line count is valid again at the old width.
	for i := 60; i < 75; i++ {
		m.transcript = appendRow(m.transcript, rowUser, fmt.Sprintf("main-%03d", i))
	}
	if got := messagesOnScreen(t, sendToModel(m, narrow, back, testKey(tea.KeyEsc))); got != before {
		t.Errorf("after closing the session at the old width the main chat shows %s, want %s", got, before)
	}
}

func TestSubchatOpenedFromSubchatReturnsToTheMainPosition(t *testing.T) {
	m := subchatTestModel(t, 30)
	before := messagesOnScreen(t, m)
	m = openSubchat(t, m)
	m.subchat.childRows = append(m.subchat.childRows, transcriptRow{kind: rowSpecialist, specialistInfo: &specialistInfo{name: "worker", childSessionID: "child-sess-1", status: specialistCompleted}})
	m = openSubchat(t, sendToModel(m, testKeyShift(tea.KeyUp)))
	m = sendToModel(m, testKey(tea.KeyUp))
	if got := messagesOnScreen(t, m); got != before {
		t.Errorf("after closing the session the main chat shows %s, want %s", got, before)
	}
}

func TestSubchatClickOpensItsOwnCard(t *testing.T) {
	m := openSubchat(t, subchatTestModel(t, 0))
	first := len(m.subchat.childRows) - 1
	// The same card again, so both share one cache entry.
	m.subchat.childRows = append(m.subchat.childRows, m.subchat.childRows[first])
	m.transcript = nil
	for range m.subchat.childRows {
		m.transcript = append(m.transcript, transcriptRow{kind: rowToolResult, tool: "bash", detail: numberedLines(cardBodyMaxLines + 5)})
	}

	m = clickLine(t, m, func(line transcriptSelectableLine) bool { return line.toggle && line.rowIndex == first+1 })

	if m.subchat.childRows[first].expanded || !m.subchat.childRows[first+1].expanded {
		t.Error("the click did not open the card under the mouse")
	}
	if !strings.Contains(plainRender(t, m.View()), "line-016") {
		t.Error("the output of the card is not on screen")
	}
	for index, row := range m.transcript {
		if row.expanded {
			t.Errorf("the click opened row %d of the hidden main chat", index)
		}
	}
}

func TestDetailedTranscriptOverSubchatOpensMainChatRows(t *testing.T) {
	m := openSubchat(t, subchatTestModel(t, 0))
	m.transcript = []transcriptRow{{kind: rowReasoning, text: "a thought\nof two lines"}}
	m = sendToModel(m, testKeyCtrl('o'))

	m = clickLine(t, m, func(line transcriptSelectableLine) bool { return line.toggle })

	if !m.transcript[0].expanded {
		t.Error("the click did not open the thought of the main chat")
	}
}

func TestSelectionInScrolledSubchatCopiesWhatIsMarked(t *testing.T) {
	m := openSubchat(t, subchatTestModel(t, 0))
	for i := 0; i < 3; i++ {
		m = sendToModel(m, testKey(tea.KeyPgUp))
	}
	want, _, _ := strings.Cut(messagesOnScreen(t, m), " ")
	unmarked := viewString(m.View())
	y := topmostVisibleTranscriptMouseY(t, m)

	m = sendToModel(m, testMouseClick(tea.MouseLeft, 0, y), testMouseMotion(tea.MouseLeft, 60, y))

	if got := m.selectedTranscriptText(); got != want {
		t.Errorf("the selection copies %q, want %q", got, want)
	}
	if viewString(m.View()) == unmarked {
		t.Error("the selected text is not marked")
	}
}

func TestSubchatRowsComeFromTheCache(t *testing.T) {
	m := openSubchat(t, subchatTestModel(t, 0))
	_, items, _ := m.transcriptHitTestSource()
	for _, item := range items {
		if !item.heightCacheStable {
			t.Fatalf("row %d is measured again for every frame", item.rowIndex)
		}
	}
	_ = m.View()
	hits, misses := defaultTranscriptBodyRenders.hits, defaultTranscriptBodyRenders.misses
	_ = m.View()
	if defaultTranscriptBodyRenders.misses != misses || defaultTranscriptBodyRenders.hits == hits {
		t.Errorf("a second frame rendered %d rows again and took %d from the cache", defaultTranscriptBodyRenders.misses-misses, defaultTranscriptBodyRenders.hits-hits)
	}
}
