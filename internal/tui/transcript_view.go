package tui

import (
	"fmt"
	"strings"
)

func (m model) toggleDetailedTranscript() model {
	if m.fileView.active {
		m = m.exitFileView()
		m.chatBodyLines = 0 // it counted the lines of the file
	}
	m.clearSuggestions()
	m.picker = nil
	if m.subchat.active && m.transcriptDetailed {
		m.transcriptDetailed = false
		return m.returnToScrollPlace(m.subchat.childPlace)
	}
	// Over an open child session the detailed view still shows the main chat. It
	// opens at the saved place there, and the session gets its own place back.
	mainChat := m
	if m.subchat.active {
		m.subchat.childPlace = m.currentScrollPlace()
		mainChat = m.returnToScrollPlace(m.subchat.parentPlace)
		mainChat.subchat.active = false
		mainChat = mainChat.syncChatScroll()
	}
	m.transcriptDetailed = !m.transcriptDetailed
	return m.scrollToLastLineOf(mainChat)
}

// scrollToLastLineOf scrolls m until it ends at the line at which other ends.
// Both show the rows of the main chat, but a card can have more lines in one of
// them, so the distance from the end of the transcript is not the same.
func (m model) scrollToLastLineOf(other model) model {
	m.chatScrollOffset, m.chatBodyLines = other.chatScrollOffset, other.chatBodyLines
	if other.chatScrollOffset <= 0 {
		return m
	}
	otherBody, otherViewport, ok := other.chatTranscriptLayout()
	if !ok {
		return m
	}
	end := otherViewport.window().end
	var last transcriptBodyItemSpan
	found := false
	for _, span := range otherBody.spans {
		if span.startY >= end {
			break
		}
		if span.rowIndex >= 0 {
			last, found = span, true
		}
	}
	if !found {
		return m
	}
	body, _, _ := m.chatTranscriptLayout()
	for _, span := range body.spans {
		if span.rowIndex != last.rowIndex {
			continue
		}
		lines := end - last.startY
		if lines >= last.height {
			lines += span.height - last.height
		} else {
			lines = minInt(lines, span.height)
		}
		m.chatBodyLines = body.totalLines()
		m.chatScrollOffset = maxInt(0, m.chatBodyLines-span.startY-lines)
		break
	}
	return m
}

// detailedTranscriptView renders the full (uncapped) transcript viewport.
// Tool output that would be truncated in the live view appears in full here.
func (m model) detailedTranscriptView() string {
	width := chatWidth(m.width)
	items := m.transcriptBodyItems(width, "", true)

	header := detailedTranscriptHeader(width) + "\n" + zeroTheme.line.Render(strings.Repeat("-", width))
	footer := m.detailedTranscriptFooter(width)

	if m.altScreen && m.height > 0 {
		return m.scrollableTranscriptItemsView(header, items, footer, width, "")
	}
	// Popup/fallback: render the full body without viewport clipping.
	layout := layoutTranscriptBodyItems(items)
	return header + "\n" + layout.String() + "\n" + footer
}

// detailedTranscriptFooter builds the one-line footer for the detailed transcript
// view: copy status when active, otherwise the key hint with jump-to-bottom cue.
func (m model) detailedTranscriptFooter(width int) string {
	if copyStatus := strings.TrimSpace(m.copyStatus); copyStatus != "" {
		return rightAlignedLine(zeroTheme.ink.Render(copyStatus), width)
	}

	detailKey := labelOr(m.keyBindings.toggleDetailed, "Ctrl+O")
	hint := zeroTheme.faint.Render(fmt.Sprintf("Esc close | %s toggle", detailKey))
	if jt := m.jumpToBottomHint(); jt != "" {
		return fitStyledLine(joinHeaderLine(hint, jt, width), width)
	}
	return fitStyledLine(hint, width)
}

func detailedTranscriptHeader(width int) string {
	title := zeroTheme.ink.Bold(true).Render("Transcript")
	hint := zeroTheme.faint.Render("detailed")
	return fitStyledLine(joinHeaderLine(title, hint, width), width)
}
