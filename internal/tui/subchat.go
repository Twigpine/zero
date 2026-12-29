package tui

import (
	"github.com/Twigpine/zero/internal/sessions"
)

// subchatState manages the drill-in view for a specialist's child session.
// When active, the transcript body swaps to show the child session's events
// instead of the parent's. ArrowUp/Esc pops back to the parent view.
type subchatState struct {
	// active is true when the transcript is showing a child session.
	active bool
	// childSessionID is the session being viewed.
	childSessionID string
	// childSessionTitle is the display title for the subchat nav bar.
	childSessionTitle string
	// parentPlace is the place in the main chat, so popping back returns to the
	// same view.
	parentPlace scrollPlace
	// childPlace is the place in the child session while the detailed transcript
	// covers it.
	childPlace scrollPlace
	// childRows are the rehydrated transcript rows from the child session.
	childRows []transcriptRow
}

// scrollPlace is the place where the user left a view that another view covers.
// The offset counts from the end of the view, so syncChatScroll needs the line
// count of that moment to tell which rows arrived later. A line count is only
// valid for the width it was measured at.
type scrollPlace struct {
	offset    int
	bodyLines int
	width     int
}

// currentScrollPlace returns the place in the view on screen.
func (m model) currentScrollPlace() scrollPlace {
	return scrollPlace{offset: m.chatScrollOffset, bodyLines: m.chatBodyLines, width: m.chatColumnWidth()}
}

// returnToScrollPlace moves the view that is shown again to its saved place. If
// the width has changed, only the offset from the end is used.
func (m model) returnToScrollPlace(place scrollPlace) model {
	m.chatScrollOffset, m.chatBodyLines = place.offset, place.bodyLines
	if place.width != m.chatColumnWidth() {
		m.chatBodyLines = 0
	}
	return m
}

// enter loads the child session's events and activates the subchat view.
// It returns an error message string if the session could not be loaded.
func (s *subchatState) enter(store *sessions.Store, childSessionID, title string, parentPlace scrollPlace) string {
	if store == nil || childSessionID == "" {
		return "No session store available."
	}
	events, err := store.ReadEvents(childSessionID)
	if err != nil {
		return "Could not load subagent session: " + err.Error()
	}
	// A card inside a child session opens the next one. The way back still leads
	// to the main chat, so its place stays the saved one.
	if !s.active {
		s.parentPlace = parentPlace
	}
	s.childPlace = scrollPlace{}
	s.active = true
	s.childSessionID = childSessionID
	s.childSessionTitle = title
	s.childRows = transcriptRowsFromSessionEvents(events)
	return ""
}

// exit deactivates the subchat view and returns the saved place in the main chat.
func (s *subchatState) exit() scrollPlace {
	place := s.parentPlace
	s.active = false
	s.childSessionID = ""
	s.childSessionTitle = ""
	s.parentPlace = scrollPlace{}
	s.childPlace = scrollPlace{}
	s.childRows = nil
	return place
}

// renderSubchatNavBar renders the navigation bar shown at the top of the
// subchat view, telling the user how to get back to the main chat.
func renderSubchatNavBar(title string, width int) string {
	nav := "← Back to main chat (ArrowUp/Esc)"
	if title != "" {
		nav += "  ·  " + truncateRunes(title, width-40)
	}
	return zeroTheme.accent.Render(nav)
}
